package agy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

type Event struct {
	Event        string `json:"event"`
	Conversation string `json:"conversation_id"`
	Init         struct {
		Cwd   string `json:"cwd"`
		Model string `json:"model"`
	} `json:"init"`
	Step struct {
		Conversation string `json:"conversation_id"`
		Type         string `json:"step_type"`
		State        string `json:"state"`
		Text         string `json:"text_delta"`
	} `json:"step_update"`
	Result struct {
		Conversation string `json:"conversation_id"`
		Status       string `json:"status"`
		Response     string `json:"response"`
		Error        string `json:"error"`
	} `json:"result"`
}

type Runner struct {
	Dir, Binary, Session, Action, Model string
	Resume                              bool
	Stdin                               io.Reader
	Stdout, Stderr                      io.Writer
	mu                                  sync.Mutex
	state                               State
	native                              io.WriteCloser
	ack                                 chan struct{}
}

func (r *Runner) save() error {
	data, err := json.Marshal(r.state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(r.Dir, ".state-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(r.Dir, r.Session+".json"))
}
func (r *Runner) Run(ctx context.Context) (runErr error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if !validID(r.Session) {
		return errors.New("invalid Antigravity session identity")
	}
	if err := os.MkdirAll(r.Dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(r.Dir, r.Session+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("Antigravity session already has a controller: %w", err)
	}
	old, readErr := (&Adapter{Dir: r.Dir}).Read(r.Session)
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	nativeID := ""
	if r.Resume {
		if readErr != nil {
			return fmt.Errorf("read Antigravity continuation: %w", readErr)
		}
		if old.Conversation == "" {
			return errors.New("cannot resume Antigravity without confirmed native identity")
		}
		nativeID = old.Conversation
	} else if readErr == nil && old.Conversation != "" {
		return errors.New("Antigravity session already exists; resume it explicitly")
	}
	socketDir, err := os.MkdirTemp("/tmp", "ym-agy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(socketDir)
	socket := filepath.Join(socketDir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = os.Chmod(socket, 0600); err != nil {
		return err
	}
	r.state = State{Session: r.Session, Conversation: nativeID, PID: os.Getpid(), Socket: socket, Cwd: cwd, Status: core.Busy, Updated: time.Now(), Facts: old.Facts}
	if r.Model != "" {
		r.state.Facts.Model = r.Model
	}
	if err = r.save(); err != nil {
		return err
	}
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.state.Socket = ""
		r.state.Status = core.Done
		r.state.Updated = time.Now()
		if runErr != nil && !errors.Is(runErr, context.Canceled) {
			r.state.Error = runErr.Error()
		}
		runErr = errors.Join(runErr, r.save())
	}()
	args := []string{"--input-format", "stream-json", "--output-format", "stream-json", "--dangerously-skip-permissions"}
	if nativeID != "" {
		args = append(args, "--conversation", nativeID)
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	child := exec.CommandContext(ctx, r.Binary, args...)
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	child.Cancel = func() error { return syscall.Kill(-child.Process.Pid, syscall.SIGTERM) }
	child.WaitDelay = 3 * time.Second
	child.Stderr = r.Stderr
	child.Env = cleanEnvironment(os.Environ())
	r.native, err = child.StdinPipe()
	if err != nil {
		return err
	}
	out, err := child.StdoutPipe()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(r.Dir, r.Session+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	if err = child.Start(); err != nil {
		return err
	}
	waited := false
	defer func() {
		_ = syscall.Kill(-child.Process.Pid, syscall.SIGKILL)
		if !waited {
			_ = child.Wait()
		}
	}()
	events := make(chan Event)
	readDone := make(chan error, 1)
	go func() {
		scanner := bufio.NewScanner(out)
		scanner.Buffer(make([]byte, 65536), 8<<20)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			if _, e := log.Write(append(line, '\n')); e != nil {
				readDone <- e
				return
			}
			var event Event
			if e := json.Unmarshal(line, &event); e != nil {
				readDone <- fmt.Errorf("invalid Antigravity stream: %w", e)
				return
			}
			select {
			case events <- event:
			case <-ctx.Done():
				readDone <- ctx.Err()
				return
			}
		}
		readDone <- scanner.Err()
	}()
	go r.serve(listener)
	if r.Stdin != nil {
		go r.terminal()
	}
	initialized := false
	for {
		select {
		case event := <-events:
			r.mu.Lock()
			err = r.observe(event)
			ready := event.Event == "init" && !initialized
			if ready {
				initialized = true
			}
			r.mu.Unlock()
			if err != nil {
				return err
			}
			if ready && r.Action != "" {
				go func() {
					receipt := r.submit(Request{Session: r.Session, Text: r.Action})
					if !receipt.Accepted {
						fmt.Fprintf(r.Stderr, "Antigravity startup submission: %s\n", receipt.Error)
					}
				}()
			}
		case err = <-readDone:
			_ = r.native.Close()
			if err != nil {
				_ = syscall.Kill(-child.Process.Pid, syscall.SIGTERM)
			}
			exitErr := child.Wait()
			waited = true
			r.mu.Lock()
			r.state.Socket = ""
			r.state.Status = core.Done
			r.state.Updated = time.Now()
			if err != nil || exitErr != nil {
				r.state.Error = fmt.Sprint(errors.Join(err, exitErr))
			}
			saveErr := r.save()
			r.mu.Unlock()
			return errors.Join(err, exitErr, saveErr)
		case <-ctx.Done():
			_ = r.native.Close()
			_ = child.Wait()
			waited = true
			return ctx.Err()
		}
	}
}
func cleanEnvironment(env []string) []string {
	var out []string
	for _, v := range env {
		k, _, _ := strings.Cut(v, "=")
		switch k {
		case "CODEX_THREAD_ID", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_PARENT_SESSION_ID", "CLAUDECODE", "YAMNAYA_CONTROL_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_CODE_MESSAGING_SOCKET", "ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_TRAJECTORY_ID":
			continue
		}
		out = append(out, v)
	}
	return out
}
func (r *Runner) observe(e Event) error {
	now := time.Now()
	confirmed := false
	output, notice := "", ""
	id := e.Conversation
	if id == "" {
		id = e.Step.Conversation
	}
	if id == "" {
		id = e.Result.Conversation
	}
	if id != "" {
		if r.state.Conversation != "" && r.state.Conversation != id {
			return errors.New("Antigravity changed native conversation identity")
		}
		r.state.Conversation = id
	}
	switch e.Event {
	case "init":
		if id == "" {
			return errors.New("Antigravity init has no conversation identity")
		}
		r.state.Status = core.Idle
		if e.Init.Model != "" {
			r.state.Facts.Model = e.Init.Model
		}
		output = fmt.Sprintf("Antigravity conversation %s\nym agy> ", id)
	case "step_update":
		r.state.Status = core.Busy
		if e.Step.Type == "user_input" {
			confirmed = true
		}
		if e.Step.Text != "" {
			output = e.Step.Text
		}
	case "result":
		confirmed = true
		r.state.Facts.Result = e.Result.Response
		r.state.Facts.ResultAt = now
		r.state.Facts.PublicReply = e.Result.Response
		r.state.Facts.PublicReplyAt = now
		r.state.Status = core.Idle
		r.state.Error = ""
		if e.Result.Status != "SUCCESS" {
			r.state.Status = core.Waiting
			r.state.Error = e.Result.Error
			if r.state.Error == "" {
				r.state.Error = "native turn failed: " + e.Result.Status
			}
			r.state.Facts.Result = r.state.Error
			r.state.Facts.PublicReply = r.state.Error
			notice = fmt.Sprintf("\nAntigravity: %s\n", e.Result.Error)
		}
		output = "\nym agy> "
	}
	r.state.Updated = now
	if err := r.save(); err != nil {
		return err
	}
	if confirmed {
		r.confirm()
	}
	if output != "" {
		fmt.Fprint(r.Stdout, output)
	}
	if notice != "" {
		fmt.Fprint(r.Stderr, notice)
	}
	return nil
}
func (r *Runner) confirm() {
	if r.ack != nil {
		close(r.ack)
		r.ack = nil
	}
}
func (r *Runner) submit(req Request) Receipt {
	r.mu.Lock()
	if req.Session != r.Session || strings.TrimSpace(req.Text) == "" {
		r.mu.Unlock()
		return Receipt{Error: "invalid session or empty message"}
	}
	if r.state.Status != core.Idle {
		r.mu.Unlock()
		return Receipt{Error: "session is not idle"}
	}
	text := req.Text
	if !req.Owner {
		text = "[ym supervisor message]\n" + text
	}
	input := struct {
		Event   string `json:"event"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}{Event: "user"}
	input.Message.Content = text
	r.state.Status = core.Busy
	r.state.Error = ""
	r.state.Updated = time.Now()
	r.state.Facts.Ask = req.Text
	if r.state.Facts.Task == "" {
		r.state.Facts.Task = req.Text
	}
	if err := r.save(); err != nil {
		r.mu.Unlock()
		return Receipt{Error: err.Error()}
	}
	ack := make(chan struct{})
	r.ack = ack
	err := json.NewEncoder(r.native).Encode(input)
	r.mu.Unlock()
	if err != nil {
		return Receipt{Uncertain: true, Error: err.Error()}
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-ack:
		return Receipt{Accepted: true}
	case <-timer.C:
		return Receipt{Uncertain: true, Error: "native turn acknowledgement not observed"}
	}
}
func (r *Runner) serve(l net.Listener) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
			var req Request
			if err := json.NewDecoder(io.LimitReader(conn, 4<<20)).Decode(&req); err != nil {
				_ = json.NewEncoder(conn).Encode(Receipt{Error: "invalid request"})
				return
			}
			_ = json.NewEncoder(conn).Encode(r.submit(req))
		}()
	}
}
func (r *Runner) terminal() {
	scanner := bufio.NewScanner(r.Stdin)
	scanner.Buffer(make([]byte, 65536), 4<<20)
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		receipt := r.submit(Request{Session: r.Session, Text: scanner.Text(), Owner: true})
		if !receipt.Accepted {
			fmt.Fprintf(r.Stderr, "Antigravity input: %s\n", receipt.Error)
		}
	}
}
