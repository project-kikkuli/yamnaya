package agy

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

type notices struct {
	mu     sync.Mutex
	out    strings.Builder
	prompt chan struct{}
}

func (w *notices) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.out.Write(p)
	if strings.Contains(string(p), "ym agy>") {
		select {
		case w.prompt <- struct{}{}:
		default:
		}
	}
	return len(p), nil
}
func waitPrompt(t *testing.T, w *notices) {
	t.Helper()
	select {
	case <-w.prompt:
	case <-time.After(5 * time.Second):
		t.Fatal("native output never became ready")
	}
}
func fakeAgy(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestManagedConversationDeliversAndResumesNativeTurns(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "provider failure"}[failure], func(t *testing.T) {
			native := fakeAgy(t, `printf '%s\n' '{"event":"init","conversation_id":"native-123","init":{"model":"gemini-neon"}}'
while IFS= read -r message; do
 printf '%s\n' '{"event":"step_update","step_update":{"conversation_id":"native-123","step_type":"user_input","state":"DONE"}}'
`+map[bool]string{false: `printf '%s\n' '{"event":"result","result":{"conversation_id":"native-123","status":"SUCCESS","response":"finished work"}}'`, true: `printf '%s\n' '{"event":"result","result":{"conversation_id":"native-123","status":"ERROR","error":"quota exhausted"}}'`}[failure]+"\ndone\n")
			dir := t.TempDir()
			w := &notices{prompt: make(chan struct{}, 5)}
			r := &Runner{Dir: dir, Binary: native, Session: "managed-1", Stdout: w, Stderr: io.Discard}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- r.Run(ctx) }()
			defer cancel()
			waitPrompt(t, w)
			a := &Adapter{Dir: dir}
			p := proc.Proc{PID: os.Getpid(), TTY: "/dev/pts/1", Args: []string{"ym", "control", "agy", "--session", "managed-1"}}
			sessions := a.Discover([]proc.Proc{p})
			if len(sessions) != 1 || sessions[0].Status != core.Idle {
				t.Fatalf("discovery: %+v", sessions)
			}
			if err := a.Message(sessions[0], "do the work", false); err != nil {
				t.Fatal(err)
			}
			waitPrompt(t, w)
			r.mu.Lock()
			r.mu.Unlock()
			st, err := a.Read("managed-1")
			if err != nil {
				t.Fatal(err)
			}
			if st.Conversation != "native-123" || st.Facts.Ask != "do the work" {
				t.Fatalf("state lost identity or assignment: %+v", st)
			}
			if failure {
				if st.Status != core.Waiting || st.Error != "quota exhausted" {
					t.Fatalf("failure disappeared: %+v", st)
				}
			} else if st.Status != core.Idle || st.Facts.Result != "finished work" {
				t.Fatalf("result missing: %+v", st)
			}
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("controller did not exit")
			}
			native = fakeAgy(t, `case "$*" in *"--conversation native-123"*) ;; *) exit 6;; esac
printf '%s\n' '{"event":"init","conversation_id":"native-123"}'
while IFS= read -r message; do :; done
`)
			r = &Runner{Dir: dir, Binary: native, Session: "managed-1", Resume: true, Stdout: w, Stderr: io.Discard}
			ctx, cancel = context.WithCancel(context.Background())
			defer cancel()
			go func() { done <- r.Run(ctx) }()
			waitPrompt(t, w)
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("resumed controller did not exit")
			}
		})
	}
}

func TestNativeFailuresNeverBecomeSuccessfulOrNewConversations(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		resume           bool
	}{
		{"bad output", "printf 'not-json\\n'\n", "invalid Antigravity stream", false},
		{"missing identity", `printf '%s\n' '{"event":"init"}'` + "\n", "no conversation identity", false},
		{"missing continuation", "exit 0\n", "read Antigravity continuation", true},
		{"changed conversation", `printf '%s\n' '{"event":"init","conversation_id":"first"}' '{"event":"result","result":{"conversation_id":"second","status":"SUCCESS"}}'` + "\n", "changed native conversation identity", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			r := Runner{Dir: t.TempDir(), Binary: fakeAgy(t, tc.body), Session: "failure", Resume: tc.resume, Stdout: io.Discard, Stderr: io.Discard}
			err := r.Run(ctx)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}

func TestBusyOrWrongSessionCannotQueueAnotherNativeTurn(t *testing.T) {
	for _, tc := range []struct {
		status core.Status
		id     string
	}{{core.Busy, "s"}, {core.Idle, "other"}, {core.Waiting, "s"}} {
		r := Runner{Session: "s", state: State{Status: tc.status}}
		receipt := r.submit(Request{Session: tc.id, Text: "duplicate"})
		if receipt.Accepted || receipt.Uncertain || receipt.Error == "" {
			t.Fatalf("unexpected receipt: %+v", receipt)
		}
	}
}
