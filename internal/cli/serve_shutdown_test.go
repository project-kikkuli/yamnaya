package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/host/tmux"
	"github.com/project-kikkuli/yamnaya/internal/host/tmux/tmuxtest"
)

func TestStoppingTheControlDaemonLeavesItsExistingAgentRunning(t *testing.T) {
	socket := tmuxtest.Socket(t)
	base := t.TempDir()
	state := filepath.Join(base, "state")
	conf := filepath.Join(base, "tmux.conf")
	if err := os.WriteFile(conf, []byte(tmux.ServerConf), 0600); err != nil {
		t.Fatal(err)
	}
	srv := &tmux.Host{Socket: socket, Kind: tmux.Server}
	pane, err := srv.Start(conf, "independent-agent", base, []string{"sleep", "60"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "serve", "--discover=false", "--interval=50ms", "--briefs=")
	cmd.Env = append(os.Environ(), testRun+"=1", "YAMNAYA_STATE_DIR="+state, "YAMNAYA_YM_SOCKET="+socket, "YAMNAYA_NO_SERVE=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { cmd.Process.Kill() })
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("daemon exited before heartbeat: %v", err)
		default:
		}
		raw, _ := os.ReadFile(filepath.Join(state, "work-service.json"))
		var heartbeat struct {
			PID int `json:"pid"`
		}
		if json.Unmarshal(raw, &heartbeat) == nil && heartbeat.PID == cmd.Process.Pid {
			break
		}
		if holder, _ := os.ReadFile(filepath.Join(state, "work-service.lock")); len(holder) > 0 && string(holder) != strconv.Itoa(cmd.Process.Pid) {
			t.Fatalf("the serve lock names pid %s, not the serve holding it, %d", holder, cmd.Process.Pid)
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon did not reach reconciliation")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("daemon shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop")
	}
	if holder, err := os.ReadFile(filepath.Join(state, "work-service.lock")); err != nil || len(holder) > 0 {
		t.Fatalf("the serve that stopped still names %q in its lock: %v", holder, err)
	}
	current, err := srv.Pane("independent-agent")
	if err != nil || current.Dead || current.PID != pane.PID || syscall.Kill(pane.PID, 0) != nil {
		t.Fatalf("daemon shutdown ended the agent: original %+v, current %+v, %v", pane, current, err)
	}
}

func TestAServeWhosePassWaitsOnASlowCommandStillHeartbeatsAndStopsOnSIGTERM(t *testing.T) {
	state := t.TempDir()
	cmd := exec.Command(os.Args[0], "serve", "--discover=false", "--interval=50ms", "--briefs=")
	cmd.Env = append(os.Environ(), testRun+"=1", stalledPass+"=1", "YAMNAYA_STATE_DIR="+state, "YAMNAYA_NO_SERVE=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { cmd.Process.Kill() })
	beats := map[string]bool{}
	for deadline := time.Now().Add(10 * time.Second); len(beats) < 3; time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-done:
			t.Fatalf("serve exited mid-pass: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("serve stuck in a pass wrote %d heartbeats, want 3", len(beats))
		}
		raw, _ := os.ReadFile(filepath.Join(state, "work-service.json"))
		var beat struct {
			PID       int    `json:"pid"`
			At        string `json:"at"`
			PassSince string `json:"pass_since"`
		}
		if json.Unmarshal(raw, &beat) == nil && beat.PID == cmd.Process.Pid && beat.PassSince != "" {
			beats[beat.At] = true
		}
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve shutdown mid-pass: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve ignored SIGTERM while its pass waited on a command")
	}
}
