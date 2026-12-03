package pressure

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestProcessesTellWhichProcessesCanBeReniced(t *testing.T) {
	zombie := exec.Command("/usr/bin/true")
	if err := zombie.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { zombie.Wait() })
	awaitZombie(t, zombie.Process.Pid)
	procs, err := Processes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byPID := map[int]Process{}
	for _, p := range procs {
		byPID[p.PID] = p
	}
	for _, c := range []struct {
		name      string
		pid       int
		niceable  bool
		hasMemory bool
	}{
		{"this test", os.Getpid(), true, true},
		{"an exited child not yet reaped", zombie.Process.Pid, false, false},
		{"launchd, run by root", 1, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, ok := byPID[c.pid]
			if !ok {
				t.Fatalf("pid %d not listed", c.pid)
			}
			if p.NiceUnavailable == c.niceable || (p.Memory > 0) != c.hasMemory || p.Started == 0 {
				t.Fatalf("%+v: want niceable %t, memory %t, a start time", p, c.niceable, c.hasMemory)
			}
		})
	}
	if self := byPID[os.Getpid()]; self.PPID != os.Getppid() || self.Command == "" {
		t.Fatalf("%+v: want this test's parent and command", self)
	}
}

func TestRenicingAProcessThatIsGoneOrExitingSaysItIsDone(t *testing.T) {
	for _, c := range []struct {
		name string
		reap bool
	}{
		{"exited, not yet reaped", false},
		{"exited and reaped", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command("/bin/sleep", "60")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			start, err := started(cmd.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Process.Kill()
			awaitZombie(t, cmd.Process.Pid)
			if c.reap {
				cmd.Wait()
			}
			t.Cleanup(func() { cmd.Wait() })
			err = SetNice(Process{PID: cmd.Process.Pid, Started: start}, Nice)
			if !errors.Is(err, os.ErrProcessDone) {
				t.Fatalf("renice: %v, want os.ErrProcessDone", err)
			}
		})
	}
}

func awaitZombie(t *testing.T, pid int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if k, err := unix.SysctlKinfoProc("kern.proc.pid", pid); err == nil && k.Proc.P_stat == statZombie {
			return
		}
	}
	t.Fatalf("pid %d never exited", pid)
}

func TestProcessorShareCoversTheTimeSinceTheLastListing(t *testing.T) {
	at := time.Unix(1000, 0)
	for _, c := range []struct {
		name string
		prev cpuMark
		cur  cpuMark
		want float64
	}{
		{"first listing averages since start", cpuMark{}, cpuMark{started: 900, used: 50 * time.Second, at: at}, 50},
		{"later listings measure since the last", cpuMark{started: 900, used: 50 * time.Second, at: at.Add(-5 * time.Second)}, cpuMark{started: 900, used: 60 * time.Second, at: at}, 200},
		{"a reused pid starts over", cpuMark{started: 800, used: 500 * time.Second, at: at.Add(-5 * time.Second)}, cpuMark{started: 990, used: 5 * time.Second, at: at}, 50},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := percent(c.prev, c.cur, time.Unix(c.cur.started, 0)); got != c.want {
				t.Fatalf("got %v%%, want %v%%", got, c.want)
			}
		})
	}
}
