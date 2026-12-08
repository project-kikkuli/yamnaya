package disk

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/host/tmux/tmuxtest"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

// holding is a process holding each of paths.
func holding(paths ...string) Holds {
	var h Holds
	for _, p := range paths {
		h = append(h, Hold{p, "a process works in " + p})
	}
	return h
}

func TestAPaneOrAProcessWhoseCwdCannotBeReadHoldsWhatItPointsInto(t *testing.T) {
	const wt = "/repos/demo-wt-feature"
	for _, c := range []struct {
		name  string
		procs []proc.Proc
		cwds  map[int]string
		panes []Pane
		why   string
	}{
		{"a pane of another tmux server works inside", nil, nil,
			[]Pane{{Socket: "/tmp/tmux-501/default", ID: "%3", TTY: "/dev/ttys004", PID: 10, Path: wt + "/src"}}, "tmux pane %3 on /tmp/tmux-501/default works in"},
		{"a root shell in a pane, its pane path unreadable, its pane's shell inside",
			[]proc.Proc{{PID: 11, PPID: 10, TTY: "/dev/ttys004", Args: []string{"bash"}}}, map[int]string{10: wt},
			[]Pane{{Socket: "/tmp/tmux-501/default", ID: "%3", TTY: "/dev/ttys004", PID: 10}}, "process 11 (bash), whose cwd cannot be read, runs in tmux pane %3"},
		{"a process whose cwd cannot be read names a file inside", []proc.Proc{{PID: 12, Args: []string{"vim", wt + "/main.go"}}}, nil, nil,
			"process 12 (vim), whose cwd cannot be read, names " + wt + "/main.go"},
		{"a process works inside", []proc.Proc{{PID: 13, Args: []string{"make"}}}, map[int]string{13: wt}, nil, "process 13 (make) works in " + wt},
		{"a process whose cwd cannot be read on a terminal no pane has", []proc.Proc{{PID: 14, TTY: "/dev/ttys009", Args: []string{"-zsh"}}}, nil,
			[]Pane{{Socket: "/tmp/tmux-501/default", ID: "%3", TTY: "/dev/ttys004", PID: 10, Path: "/elsewhere"}}, ""},
		{"a pane works beside it under a like name", nil, nil, []Pane{{ID: "%1", Path: wt + "2"}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := holdsOf(c.procs, func(pid int) string { return c.cwds[pid] }, func(int) []string { return nil }, c.panes)
			got, ok := h.Under(wt)
			if ok != (c.why != "") || !strings.Contains(got.Why, c.why) {
				t.Fatalf("hold %+v (%v), want one saying %q in %+v", got, ok, c.why, h)
			}
		})
	}
}

func TestPanesReadsEveryTmuxServerOfTheUserAndPassesOverDeadSockets(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "ymp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	t.Setenv("TMUX_TMPDIR", tmp)
	work := t.TempDir()
	sock := tmuxtest.Socket(t)
	if out, err := exec.Command("tmux", "-L", sock, "-f", "/dev/null", "new-session", "-d", "-c", work, "sh", "-c", `tmux wait-for -S ready; exec sleep 600`).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := exec.Command("tmux", "-L", sock, "wait-for", "ready").CombinedOutput(); err != nil {
		t.Fatalf("pane readiness: %v %s", err, out)
	}
	dead := filepath.Join(TmuxDir(), "gone")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: dead, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	panes, err := Panes()
	if err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(work)
	if len(panes) != 1 || panes[0].Path != real && panes[0].Path != work || panes[0].TTY == "" || panes[0].PID == 0 {
		t.Fatalf("panes %+v, want one at %s", panes, work)
	}
}
