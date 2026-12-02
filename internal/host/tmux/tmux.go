// Package tmux finds, focuses and types into tmux panes. It changes no layout but the split it opens beside ym's own pane.
package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

const Name = "tmux"

type Host struct {
	// Socket selects a tmux server by -L name; "" is the default server.
	Socket string
	// Self is the tmux pane ym itself runs in, from $TMUX_PANE.
	Self string
	// Kind names the host on handles; "" is Name.
	Kind string

	mu       sync.Mutex
	panes    map[string]pane
	sessions map[string]Pane
	at       time.Time
	// stamp is the latest terminal fingerprint, listed the one the table was read at, moved when stamp last changed.
	stamp, listed uint64
	stamped       bool
	moved         time.Time
}

func New() *Host {
	return &Host{Socket: os.Getenv("YAMNAYA_TMUX_SOCKET"), Self: os.Getenv("TMUX_PANE")}
}

func (h *Host) Name() string {
	if h.Kind != "" {
		return h.Kind
	}
	return Name
}

func (h *Host) socketName() string {
	if h.Socket != "" {
		return h.Socket
	}
	return "default"
}

// socketOf is the server name in a $TMUX value, the base of its socket path.
func socketOf(tmuxEnv string) string {
	path, _, _ := strings.Cut(tmuxEnv, ",")
	if path == "" {
		return ""
	}
	return filepath.Base(path)
}

// inside reports whether ym itself runs in this host's server.
func (h *Host) inside() bool { return socketOf(os.Getenv("TMUX")) == h.socketName() }

type pane struct {
	id, target, session string
}

// tmuxAnswer bounds how long ym waits on one tmux command. A tmux server that spins without answering, as a test server once did
// for hours, makes the command fail as tmux not answering instead of hanging its caller.
const tmuxAnswer = 30 * time.Second

func (h *Host) run(args ...string) (string, error) {
	verb := args[0]
	if h.Socket != "" || (os.Getenv("TMUX") != "" && !h.inside()) {
		args = append([]string{"-L", h.socketName()}, args...)
	}
	// -u keeps tmux from turning the tabs in -F output into underscores when this process has no UTF-8 locale, as under launchd.
	ctx, cancel := context.WithTimeout(context.Background(), tmuxAnswer)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", append([]string{"-u"}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", &runError{server: h.socketName(), verb: verb, err: err, stderr: strings.TrimSpace(errb.String())}
	}
	return strings.TrimRight(out.String(), "\n"), nil
}

type runError struct {
	server, verb string
	err          error
	stderr       string
}

func (e *runError) Error() string {
	if e.stderr == "" {
		return fmt.Sprintf("tmux -L %s %s: %v", e.server, e.verb, e.err)
	}
	return fmt.Sprintf("tmux -L %s %s: %v: %s", e.server, e.verb, e.err, e.stderr)
}

func (e *runError) Unwrap() error { return e.err }

// absent reports whether tmux's message says the session or pane it was asked about, or the whole server, does not exist; a server ending
// after its last session went says it has no current target.
func absent(text string) bool {
	return strings.HasPrefix(text, "can't find session:") || strings.HasPrefix(text, "can't find pane:") || strings.HasPrefix(text, "can't find window:") || strings.HasPrefix(text, "no server running on ") || text == "no current target" ||
		strings.HasPrefix(text, "error connecting to ") && strings.HasSuffix(text, "(No such file or directory)")
}

// ending reports whether err is tmux losing its server mid-answer, as when the server ends while a client asks it something.
func ending(err error) bool {
	var re *runError
	return errors.As(err, &re) && (re.stderr == "server exited unexpectedly" || re.stderr == "lost server")
}

// gone reports whether err is tmux saying the session or server does not exist, rather than tmux failing to answer.
func gone(err error) bool {
	var re *runError
	return errors.As(err, &re) && absent(re.stderr)
}

// table reads every pane once: live panes by terminal, and the first pane of each session by session name. A server that is
// not running has no panes; any other failure to list them is an error and leaves nothing cached, never an empty table.
func (h *Host) table() (map[string]pane, map[string]Pane, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.panes != nil && (time.Since(h.at) < 500*time.Millisecond || h.quiet()) {
		return h.panes, h.sessions, nil
	}
	at, listed := time.Now(), h.stamp
	list := func() (string, error) {
		return h.run("list-panes", "-a", "-F", "#{pane_tty}\t#{pane_id}\t#{session_name}:#{window_index}.#{pane_index}\t#{session_name}\t"+paneFormat)
	}
	out, err := list()
	if ending(err) {
		// As in Pane: asked again, the server says whether it is still there.
		out, err = list()
	}
	if err != nil && !gone(err) {
		h.panes, h.sessions = nil, nil
		return map[string]pane{}, map[string]Pane{}, err
	}
	h.panes, h.sessions, h.at, h.listed = map[string]pane{}, map[string]Pane{}, at, listed
	if err != nil {
		return h.panes, h.sessions, nil
	}
	reap := false
	defer func() {
		if reap {
			h.reap()
		}
	}()
	for _, line := range strings.Split(out, "\n") {
		f := strings.SplitN(line, "\t", 5)
		if len(f) != 5 {
			continue
		}
		if p, err := parsePane(f[3], f[4]); err == nil {
			reap = reap || p.unreaped
			if _, seen := h.sessions[f[3]]; !seen {
				h.sessions[f[3]] = p
			}
			if _, seen := h.panes[f[0]]; !p.Dead && !seen {
				h.panes[f[0]] = pane{id: f[1], target: f[2], session: f[3]}
			}
		}
	}
	return h.panes, h.sessions, nil
}

// settle is how long after a terminal process changes the pane table is still reread, while tmux catches up with it.
const settle = 2 * time.Second

// recheck bounds how long a table read while terminals stayed the same is kept, for renames and moves that change no process.
const recheck = 10 * time.Second

// quiet reports whether no terminal process changed since the table was read; h.mu is held.
func (h *Host) quiet() bool {
	return h.stamped && h.listed == h.stamp && time.Since(h.moved) >= settle && time.Since(h.at) < recheck
}

// Terminals records the fingerprint of the processes on terminals; the pane table is reread only after it changes.
func (h *Host) Terminals(stamp uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.stamped || stamp != h.stamp {
		h.stamp, h.stamped, h.moved = stamp, true, time.Now()
	}
}

// forget drops the cached pane table after ym changes the server's panes.
func (h *Host) forget() {
	h.mu.Lock()
	h.panes, h.sessions = nil, nil
	h.mu.Unlock()
}

// Locate finds the pane on tty from a pane table cached for a moment, so one board refresh runs tmux once; an error means tmux
// could not say, never that no pane is there.
func (h *Host) Locate(tty string) (core.Handle, bool, error) {
	panes, _, err := h.table()
	if err != nil {
		return core.Handle{}, false, err
	}
	p, ok := panes[tty]
	if !ok {
		return core.Handle{}, false, nil
	}
	return core.Handle{Host: h.Name(), ID: p.id, Label: p.target}, true, nil
}

// Ours reports whether this is ym's own server, whose sessions ym runs.
func (h *Host) Ours() bool { return h.Kind == Server }

// Focus jumps ym's own tmux client to the pane. Outside this server it shows the pane in the server's window and returns the
// tty of the client that last used its session, so that terminal comes forward; ym's own server attaches instead.
func (h *Host) Focus(hd core.Handle) (string, error) {
	if h.Self != "" && h.inside() {
		_, err := h.run("switch-client", "-t", hd.ID, ";", "select-window", "-t", hd.ID, ";", "select-pane", "-t", hd.ID)
		return "", err
	}
	if h.Ours() {
		return "", core.ErrNoHost
	}
	out, err := h.run("select-window", "-t", hd.ID, ";", "select-pane", "-t", hd.ID, ";", "list-clients", "-t", hd.ID, "-F", "#{client_activity}\t#{client_tty}")
	if err != nil {
		return "", err
	}
	tty, last := "", 0
	for _, line := range strings.Split(out, "\n") {
		at, t, ok := strings.Cut(line, "\t")
		if n, _ := strconv.Atoi(at); ok && (tty == "" || n > last) {
			tty, last = t, n
		}
	}
	if tty == "" {
		return "", core.ErrNoHost
	}
	return tty, nil
}

// Split shows hd in a new pane beside ym's own through a session of its own that links hd's window, so no other client's window
// moves. The split closes when its client detaches, even in a server that keeps exited panes.
func (h *Host) Split(hd core.Handle) error {
	if h.Self == "" || os.Getenv("TMUX") == "" {
		return core.ErrNoHost
	}
	if _, err := h.run("display-message", "-p", "-t", hd.ID, "#{session_name}"); err != nil {
		return err
	}
	// A window tmux closes while its process is still starting can leave that process running for good, as a grouped
	// new-session's throwaway login shell did; the session's first window runs true, which ends by itself, and holds hd's window.
	const attach = `trap : HUP; tmux -L "$1" new-session -d -s "$2" -n ym-hold /usr/bin/true ym-hold \; set-option -w -t "=$2:ym-hold" remain-on-exit off \; link-window -s "$3" -t "=$2:" &&
tmux -L "$1" attach-session -t "=$2" \; select-window -t "$3" \; select-pane -t "$3"; tmux -L "$1" kill-session -t "=$2"`
	split := fmt.Sprintf("ym-split-%d", time.Now().UnixNano())
	args := []string{"split-window", "-h", "-t", h.Self, "-e", "TMUX=", "sh", "-c", attach, "ym-split", h.socketName(), split, hd.ID,
		";", "set-option", "-p", "remain-on-exit", "off"}
	ctx, cancel := context.WithTimeout(context.Background(), tmuxAnswer)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "tmux", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("tmux split-window: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Paste pastes text as one bracketed paste, so neither harness reads fast input as a paste burst or a typed Enter.
func (h *Host) Paste(hd core.Handle, text string) error {
	buf := fmt.Sprintf("ym-%d-%d", os.Getpid(), time.Now().UnixNano())
	_, err := h.run("set-buffer", "-b", buf, "--", text, ";", "paste-buffer", "-p", "-d", "-b", buf, "-t", hd.ID)
	return err
}

func (h *Host) Enter(hd core.Handle) error {
	_, err := h.run("send-keys", "-t", hd.ID, "Enter")
	return err
}

func (h *Host) Screen(hd core.Handle) (string, error) {
	return h.run("capture-pane", "-p", "-t", hd.ID)
}
