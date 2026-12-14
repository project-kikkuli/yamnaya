package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

type refusedLaunches struct{ core.Launches }

func (refusedLaunches) Start(core.NewLaunch) (core.Started, error) {
	return core.Started{}, errors.New("no room here")
}
func (refusedLaunches) Dormant() []core.Dormant   { return nil }
func (refusedLaunches) Launched() []core.Launched { return nil }

func TestLaunchCommandsStartOnTheHostTheyName(t *testing.T) {
	isolate(t, func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			target string
			queued bool
			args   func(id string) []string
		}{
			{name: "new on the board's launch target", target: "box", args: func(string) []string { return []string{"new", "fix it"} }},
			{name: "new with --host", args: func(string) []string { return []string{"new", "--host", "box", "fix it"} }},
			{name: "new with --host over the launch target", target: "other", args: func(string) []string { return []string{"new", "--host", "box", "fix it"} }},
			{name: "launch move of a blocked request", queued: true, args: func(id string) []string { return []string{"launch", "move", id, "--host", "box"} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("YAMNAYA_NO_SERVE", "1")
				dir := t.TempDir()
				t.Setenv("YAMNAYA_STATE_DIR", dir)
				log := filepath.Join(dir, "ssh.log")
				stub := filepath.Join(dir, "ssh")
				if err := os.WriteFile(stub, []byte("#!/bin/sh\necho \"$*\" >> "+log+"\necho started\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("YAMNAYA_SSH_BIN", stub)
				was := startService
				startService = func() error { return nil }
				defer func() { startService = was }()
				st, err := core.OpenStore(filepath.Join(dir, "ym.db"))
				if err != nil {
					t.Fatal(err)
				}
				for _, h := range []string{"box", "other"} {
					if err := st.RecordHost(h, time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				if tc.target != "" {
					if err := st.SetLaunchTarget(tc.target); err != nil {
						t.Fatal(err)
					}
				}
				var id string
				if tc.queued {
					k := &core.Core{Store: st, StateDir: dir, Procs: func() ([]proc.Proc, error) { return nil, nil }, Launches: refusedLaunches{}}
					if _, err := k.StartNew(core.NewLaunch{Repo: dir, Prompt: "fix it", Harness: "claude", Source: "queued-work"}); err == nil {
						t.Fatal("the refusing launcher started the request")
					}
					pending, err := st.PendingLaunches()
					if err != nil || len(pending) != 1 {
						t.Fatalf("pending launches %+v, %v", pending, err)
					}
					id = pending[0].ID
				}
				st.Close()
				root := NewRoot()
				var out bytes.Buffer
				root.SetOut(&out)
				root.SetErr(&out)
				root.SetArgs(tc.args(id))
				if err := root.Execute(); err != nil {
					t.Fatalf("ym %v: %v\n%s", tc.args(id), err, out.String())
				}
				ran, _ := os.ReadFile(log)
				if !strings.Contains(string(ran), "new --host box") {
					t.Fatalf("ym %v ran over ssh %q, want ym new --host box there", tc.args(id), ran)
				}
				if strings.Contains(string(ran), "new --host other") {
					t.Fatalf("ym %v also launched on the launch target: %q", tc.args(id), ran)
				}
			})
		}
	})
}
