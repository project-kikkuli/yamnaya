package tmux

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"golang.org/x/sys/unix"
)

// Server is the tmux server ym owns for the sessions it launches; it never touches any other server.
const Server = "ym"

// ServerConf is ym's own server config: panes stay after their agent exits so ym can tell and revive them, what an agent
// copies or links reaches the terminal attached to it through each tmux on the way, and a right-click on a web link asks
// the ym that attached the client to open it, naming the client's cell clicked, counting from 1.
var ServerConf = `set -g remain-on-exit on
set -g history-limit 50000
set -g escape-time 10
set -g focus-events on
set -g mouse on
set -s set-clipboard on
set -g allow-passthrough on
set -s terminal-features[0] "xterm*:clipboard:ccolour:cstyle:focus:title:hyperlinks"
set -s terminal-features[1] "screen*:clipboard:ccolour:cstyle:focus:title:hyperlinks"
set -s terminal-features[2] "tmux*:clipboard:ccolour:cstyle:focus:title:hyperlinks"
set -s terminal-features[3] "rxvt*:ignorefkeys"
` + rightClick(`printf "\033Ptmux;\033\033]7477;open;%s;%s;%s\007\033\134" #{e|+:#{mouse_x},#{e|+:#{pane_left},1}} #{e|+:#{mouse_y},#{e|+:#{pane_top},1}} #{q:mouse_hyperlink} > #{pane_tty}`) + `set -g status-left "ym #S "
set -g status-left-length 60
set -g status-right "C-b d: back to the board "
`

// Conf is the config ym writes for its server on this machine: ServerConf, and on macOS every copy also goes to the
// pasteboard, since Terminal.app ignores the escape sequence tmux sets the terminal's clipboard with, and a right-clicked
// link opens in the browser, since Terminal.app neither renders OSC 8 links nor gets Cmd-click while tmux takes the mouse.
func Conf() string {
	if runtime.GOOS != "darwin" {
		return ServerConf
	}
	bin, err := exec.LookPath("tmux")
	if err != nil {
		bin = "tmux"
	}
	return ServerConf + fmt.Sprintf(`set -s copy-command "/usr/bin/pbcopy"
set-hook -g pane-set-clipboard 'run-shell -b "%s save-buffer - | /usr/bin/pbcopy"'
`, bin) + rightClick("/usr/bin/open #{q:mouse_hyperlink}")
}

func rightClick(run string) string {
	return `bind -n MouseDown3Pane if -F "#{||:#{m:http://*,#{mouse_hyperlink}},#{m:https://*,#{mouse_hyperlink}}}" { run-shell -b '` + run +
		`' } { if -F "#{||:#{mouse_any_flag},#{pane_in_mode}}" { select-pane -t=; send -M } }
`
}

// Reload applies conf to the server when it is up, so a config ym changed reaches sessions already running.
func (h *Host) Reload(conf string) error {
	if _, err := h.run("source-file", conf); err != nil && !gone(err) {
		return err
	}
	return nil
}

// NewServer is the host for ym's own server, named by $YAMNAYA_YM_SOCKET or Server.
func NewServer() *Host {
	sock := os.Getenv("YAMNAYA_YM_SOCKET")
	if sock == "" {
		sock = Server
	}
	return &Host{Socket: sock, Self: os.Getenv("TMUX_PANE"), Kind: Server}
}

// SessionName is a tmux-safe session name for a launch key.
func SessionName(key string) string {
	return strings.NewReplacer(".", "-", ":", "-", " ", "-").Replace(key)
}

// agentEnv drops the variables a running agent sets for its own children, so agents ym starts never think they are nested.
// AgentEnv is env without what marks a process as running inside an agent's session: its tmux client and pane, and Claude
// Code's and Codex's session variables.
func AgentEnv(env []string) []string { return agentEnv(env) }

func agentEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case k == "TMUX", k == "TMUX_PANE", k == "CLAUDECODE", k == "AI_AGENT", k == "CLAUDE_PID", k == "CLAUDE_EFFORT":
		case strings.HasPrefix(k, "CLAUDE_CODE_"):
		case strings.HasPrefix(k, "CODEX_") && k != "CODEX_HOME":
		default:
			out = append(out, kv)
		}
	}
	return out
}

func (h *Host) command(args ...string) *exec.Cmd {
	cmd := exec.Command("tmux", append([]string{"-u", "-L", h.socketName()}, args...)...)
	cmd.Env = agentEnv(os.Environ())
	return cmd
}

// answer runs a tmux command on this server and returns what it printed; a server that does not answer within tmuxAnswer is an
// error, never a wait without end.
func (h *Host) answer(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxAnswer)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tmux", append([]string{"-u", "-L", h.socketName()}, args...)...)
	cmd.Env = agentEnv(os.Environ())
	return cmd.CombinedOutput()
}

// Pane is the one pane of a launched session.
type Pane struct {
	Session string
	ID      string
	TTY     string
	Dead    bool
	Status  int
	Signal  string
	PID     int
	// unreaped is set while the pane's terminal has closed but tmux has not collected how its process ended.
	unreaped bool
}

const paneFormat = "#{pane_id}\t#{pane_tty}\t#{pane_dead}\t#{pane_dead_status}\t#{pane_pid}\t#{pane_dead_signal}"

// Start runs argv in a new detached session named name with cwd, starting the server from conf when it is down.
func (h *Host) Start(conf, name, cwd string, argv []string) (Pane, error) {
	script, err := scripted(argv)
	if err != nil {
		return Pane{}, err
	}
	args := []string{"-f", conf, "new-session", "-d", "-P", "-F", paneFormat, "-s", name, "-c", cwd, "-x", "200", "-y", "50"}
	out, err := h.answer(append(args, script...)...)
	if err != nil {
		return Pane{}, fmt.Errorf("tmux -L %s new-session %s: %w: %s", h.socketName(), name, err, strings.TrimSpace(string(out)))
	}
	h.forget()
	if p, err := parsePane(name, strings.TrimRight(string(out), "\n")); err == nil {
		return p, nil
	}
	// A loaded host can end the tmux client before it writes all of -P's line, though the session started.
	return h.Pane(name)
}

// Respawn restarts a session's pane with argv in cwd, killing whatever still runs there.
func (h *Host) Respawn(name, cwd string, argv []string) error {
	defer h.forget()
	p, err := h.Pane(name)
	if err != nil {
		return err
	}
	script, err := scripted(argv)
	if err != nil {
		return err
	}
	out, err := h.answer(append([]string{"respawn-pane", "-k", "-t", p.ID, "-c", cwd}, script...)...)
	if err != nil {
		return fmt.Errorf("tmux respawn-pane %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// scripted runs argv from a script that deletes itself and execs it: tmux carries a command to its server in one message of at
// most 16KiB, which an agent's long prompt overflows.
const taskpolicy = "/usr/sbin/taskpolicy"

func scripted(argv []string) ([]string, error) {
	f, err := os.CreateTemp("", "ym-start-*.sh")
	if err != nil {
		return nil, err
	}
	var sb strings.Builder
	sb.WriteString("rm -f \"$0\"\nexec")
	if _, err := os.Stat(taskpolicy); err == nil {
		// Every agent and all it spawns run at utility QoS, which no descendant can lift, so the owner's foreground work stays fast.
		sb.WriteString(" " + taskpolicy + " -c utility")
	}
	for _, a := range argv {
		sb.WriteString(" '" + strings.ReplaceAll(a, "'", `'\''`) + "'")
	}
	sb.WriteString("\n")
	if _, err := f.WriteString(sb.String()); err != nil {
		f.Close()
		return nil, err
	}
	return []string{"/bin/sh", f.Name()}, f.Close()
}

// Capture is the visible text of session name's pane.
func (h *Host) Capture(name string) (string, error) {
	p, err := h.Pane(name)
	if err != nil {
		return "", err
	}
	return h.run("capture-pane", "-p", "-t", p.ID)
}

// Pane reads the pane of session name, its first, which ym started, whichever window the session shows; ErrNotFound when tmux
// says the session or its server is gone, any other error when tmux could not say.
func (h *Host) Pane(name string) (Pane, error) {
	out, err := h.run("list-panes", "-s", "-t", "="+name, "-F", paneFormat)
	if ending(err) {
		// The server was ending, its last session just gone, as tmux answered; asked again, it says whether it is still there.
		out, err = h.run("list-panes", "-s", "-t", "="+name, "-F", paneFormat)
	}
	if gone(err) {
		return Pane{}, fmt.Errorf("%s: %w", name, core.ErrNotFound)
	}
	if err != nil {
		return Pane{}, err
	}
	p, err := parsePane(name, out)
	if p.unreaped {
		h.reap()
	}
	return p, err
}

// reap has the server collect the processes of its exited panes. tmux sometimes misses a pane's SIGCHLD and leaves the process
// a zombie, its exit unknown, until another child ends; a SIGCHLD of ym's own, harmless to any process, has it look again.
func (h *Host) reap() {
	out, err := h.run("display-message", "-p", "#{pid}")
	if pid, perr := strconv.Atoi(strings.TrimSpace(out)); err == nil && perr == nil && pid > 1 {
		syscall.Kill(pid, syscall.SIGCHLD)
	}
}

// Panes is the first pane of every session on the server, by session name; none when the server is down, an error when tmux
// could not list them.
func (h *Host) Panes() (map[string]Pane, error) {
	_, sessions, err := h.table()
	return maps.Clone(sessions), err
}

func parsePane(name, out string) (Pane, error) {
	f := strings.Split(strings.Split(out, "\n")[0], "\t")
	if len(f) != 6 {
		return Pane{}, fmt.Errorf("tmux pane %s: unexpected %q", name, out)
	}
	status, _ := strconv.Atoi(f[3])
	pid, _ := strconv.Atoi(f[4])
	signal := f[5]
	if n, err := strconv.Atoi(signal); err == nil {
		if name := unix.SignalName(syscall.Signal(n)); name != "" {
			signal = strings.ToLower(strings.TrimPrefix(name, "SIG"))
		}
	}
	// tmux marks a pane dead when its terminal closes, before it reaps the process; until it has, the exit is not known yet.
	unreaped := f[2] == "1" && f[3] == "" && f[5] == ""
	return Pane{Session: name, ID: f[0], TTY: f[1], Dead: f[2] == "1" && !unreaped, Status: status, Signal: signal, PID: pid, unreaped: unreaped}, nil
}

// Kill ends session name; a session that is already gone is not an error.
func (h *Host) Kill(name string) error {
	defer h.forget()
	out, err := h.answer("kill-session", "-t", "="+name)
	if err == nil {
		return nil
	}
	text := strings.TrimSpace(string(out))
	if absent(text) {
		return nil
	}
	return fmt.Errorf("tmux kill-session %s: %w: %s", name, err, text)
}

// KillServer ends the server and every agent running in it; a server that is not running is not an error.
func (h *Host) KillServer() error {
	defer h.forget()
	out, err := h.answer("kill-server")
	if text := strings.TrimSpace(string(out)); err != nil && !absent(text) {
		return fmt.Errorf("tmux kill-server: %w: %s", err, text)
	}
	return nil
}

// Attach is the command that shows the session holding hd in the caller's terminal, on hd's pane, until the owner detaches.
// Inside this server, Focus switches the client instead, so Attach is nil there.
func (h *Host) Attach(hd core.Handle) (*exec.Cmd, error) {
	if h.Kind != Server || h.inside() {
		return nil, nil
	}
	if _, err := h.run("display-message", "-p", "-t", hd.ID, "#{session_name}"); err != nil {
		return nil, err
	}
	cmd := h.command("attach-session", "-t", hd.ID)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd, nil
}

// Running is the pid of the program in pane id; ok is false once the pane is gone or its program exited, and err is set when
// tmux could not say.
func (h *Host) Running(id string) (pid int, ok bool, err error) {
	out, err := h.run("display-message", "-p", "-t", id, "#{pane_dead} #{pane_pid}")
	if gone(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	dead, p, _ := strings.Cut(out, " ")
	if dead != "0" {
		return 0, false, nil
	}
	pid, err = strconv.Atoi(p)
	return pid, err == nil, nil
}

// Keys presses keys in pane id.
func (h *Host) Keys(id string, keys ...string) error {
	_, err := h.run(append([]string{"send-keys", "-t", id}, keys...)...)
	return err
}
