package disk

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/proc"
)

// Hold is a path something live holds, and what holds it.
type Hold struct {
	Path string
	Why  string
}

// Holds are paths live things hold.
type Holds []Hold

// Paths are the held paths alone.
func (h Holds) Paths() []string {
	out := make([]string, len(h))
	for i, x := range h {
		out[i] = x.Path
	}
	return out
}

// Under is the first hold at or under path, and whether there is one.
func (h Holds) Under(path string) (Hold, bool) {
	for _, x := range h {
		if x.Path == path || strings.HasPrefix(x.Path, path+string(filepath.Separator)) {
			return x, true
		}
	}
	return Hold{}, false
}

// Pane is one tmux pane of any server this user runs.
type Pane struct {
	Socket string
	ID     string
	TTY    string
	PID    int
	// Path is the pane's current path as tmux reads it, "" when tmux cannot read its foreground process's cwd.
	Path string
}

// Holders are the paths every live process and tmux pane holds: a process's working directory, open files and absolute arguments, and
// each pane's current path. A process whose cwd cannot be read holds its pane's paths.
func Holders() (Holds, error) {
	procs, err := proc.List()
	if err != nil {
		return nil, err
	}
	panes, err := Panes()
	if err != nil {
		return nil, err
	}
	return holdsOf(procs, proc.Cwd, proc.Files, panes), nil
}

func holdsOf(procs []proc.Proc, cwd func(int) string, files func(int) []string, panes []Pane) Holds {
	var out Holds
	for _, pn := range panes {
		if pn.Path != "" {
			out = append(out, Hold{pn.Path, fmt.Sprintf("tmux pane %s on %s works in %s", pn.ID, pn.Socket, pn.Path)})
		}
	}
	for _, p := range procs {
		who := fmt.Sprintf("process %d (%s)", p.PID, p.Command())
		d := cwd(p.PID)
		if d != "" {
			out = append(out, Hold{d, who + " works in " + d})
		} else {
			who += ", whose cwd cannot be read,"
			for _, pn := range panes {
				if p.TTY == "" || pn.TTY != p.TTY {
					continue
				}
				for _, at := range []string{pn.Path, cwd(pn.PID)} {
					if at != "" {
						out = append(out, Hold{at, fmt.Sprintf("%s runs in tmux pane %s on %s at %s", who, pn.ID, pn.Socket, at)})
					}
				}
			}
		}
		for _, f := range files(p.PID) {
			out = append(out, Hold{f, who + " holds " + f + " open"})
		}
		for _, a := range p.Args {
			if _, after, ok := strings.Cut(a, "/"); ok {
				out = append(out, Hold{"/" + after, who + " names /" + after + " in its arguments"})
			}
		}
	}
	return out
}

// Mapped are the files every live process maps into memory, as an emulator maps a snapshot's RAM after closing it.
func Mapped() (Holds, error) {
	procs, err := proc.List()
	if err != nil {
		return nil, err
	}
	return mapsOf(procs, proc.Mapped), nil
}

func mapsOf(procs []proc.Proc, mapped func(int) []string) Holds {
	var out Holds
	for _, p := range procs {
		for _, f := range mapped(p.PID) {
			out = append(out, Hold{f, fmt.Sprintf("process %d (%s) maps %s", p.PID, p.Command(), f)})
		}
	}
	return out
}

// TmuxDir is where tmux keeps this user's server sockets.
func TmuxDir() string {
	return filepath.Join(cmp.Or(os.Getenv("TMUX_TMPDIR"), "/tmp"), fmt.Sprintf("tmux-%d", os.Getuid()))
}

// Panes are the panes of every tmux server listening in TmuxDir, ym's own and the user's. A socket no server listens on has none.
func Panes() ([]Pane, error) {
	return panesIn(TmuxDir())
}

func panesIn(dir string) ([]Pane, error) {
	socks, _ := filepath.Glob(filepath.Join(dir, "*"))
	var live []string
	for _, s := range socks {
		if fi, err := os.Lstat(s); err != nil || fi.Mode()&fs.ModeSocket == 0 {
			continue
		}
		c, err := net.DialTimeout("unix", s, time.Second)
		if err != nil {
			if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) {
				continue
			}
			return nil, fmt.Errorf("tmux server at %s: %w", s, err)
		}
		c.Close()
		live = append(live, s)
	}
	if len(live) == 0 {
		return nil, nil
	}
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		return nil, fmt.Errorf("tmux servers listen in %s but tmux is not on PATH", dir)
	}
	var out []Pane
	for _, s := range live {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		raw, err := exec.CommandContext(ctx, tmux, "-S", s, "list-panes", "-a", "-F", "#{pane_id}\t#{pane_tty}\t#{pane_pid}\t#{pane_current_path}").Output()
		cancel()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
			}
			return nil, fmt.Errorf("tmux list-panes on %s: %w", s, err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			f := strings.SplitN(line, "\t", 4)
			if len(f) < 4 {
				continue
			}
			pid, _ := strconv.Atoi(f[2])
			out = append(out, Pane{Socket: s, ID: f[0], TTY: f[1], PID: pid, Path: f[3]})
		}
	}
	return out, nil
}
