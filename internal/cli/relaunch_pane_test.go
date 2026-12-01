package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/harness/claude"
	"github.com/project-kikkuli/yamnaya/internal/host/tmux"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

func TestARelaunchGoesByTheAgentInThePaneNotByThePane(t *testing.T) {
	isolate(t, func(t *testing.T) {
		if _, err := exec.LookPath("tmux"); err != nil {
			t.Skip("tmux not installed")
		}
		for _, c := range []struct {
			name    string
			pane    []string
			landed  bool
			running bool
		}{
			{"the agent exited and a launcher keeps the pane up", []string{"/bin/sh", "-c", "sleep 300"}, false, false},
			{"the agent exited, was landed, and its pane is still up", []string{"/bin/sh", "-c", "sleep 300"}, true, false},
			{"the agent still runs in a pane the board counted gone", []string{"/bin/bash", "-c", "exec -a claude sleep 300"}, true, true},
		} {
			t.Run(c.name, func(t *testing.T) {
				ran := fakeAgent(t)
				base, _ := filepath.EvalSymlinks(t.TempDir())
				git(t, base, "init", "-q", "--bare", "-b", "main", "origin.git")
				git(t, base, "clone", "-q", filepath.Join(base, "origin.git"), "repo")
				repo := filepath.Join(base, "repo")
				git(t, repo, "commit", "-q", "--allow-empty", "-m", "root")
				git(t, repo, "push", "-q", "origin", "main")
				wt := launch.WorktreePath(repo, "mgr1")
				git(t, repo, "worktree", "add", "-q", "-b", "mgr1", wt)
				l := testLauncher(t, base)
				l.core.Harnesses, l.core.Procs = []core.Harness{claude.New()}, proc.List
				putConversationFor(t, "s1")
				rec := launch.Record{Key: "repo-wt-mgr1", Harness: "claude", Session: "s1", Prompt: "own the goal", Started: time.Now(),
					Head: launch.Head(wt), Worktree: launch.Worktree{Path: wt, Branch: "mgr1", GitDir: filepath.Join(repo, ".git")}}
				if c.landed {
					rec.Killed, rec.Landed = time.Now(), time.Now()
				}
				if err := l.records.Save(rec); err != nil {
					t.Fatal(err)
				}
				if _, err := l.srv.Start(l.conf, tmux.SessionName(rec.Key), wt, c.pane); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { l.srv.Kill(tmux.SessionName(rec.Key)) })
				time.Sleep(300 * time.Millisecond)

				_, _, err := l.Resume("s1", "you stopped", "")
				if c.running {
					if !errors.Is(err, core.ErrRunning) {
						t.Fatalf("resume of a running agent: %v, want it refused as running", err)
					}
					time.Sleep(500 * time.Millisecond)
					if _, statErr := os.Stat(ran); statErr == nil {
						t.Fatal("a second agent started beside the running one")
					}
					if kept, _ := l.records.Find(rec.Key); kept.IsLanded() || !kept.Killed.IsZero() {
						t.Fatalf("record %+v still says the running agent ended", kept)
					}
					return
				}
				if err != nil {
					t.Fatalf("resume of a pane with no agent: %v", err)
				}
				if got := resumed(t, ran); !strings.Contains(got, "--resume s1") {
					t.Fatalf("relaunched %q, want s1 resumed", got)
				}
			})
		}
	})
}
