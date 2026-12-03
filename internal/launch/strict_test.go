package launch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAStrictGCReapsOnlyCleanPushedWorktreesNothingHolds(t *testing.T) {
	push := func(t *testing.T, repo, wt string) { run(t, wt, "git", "push", "-q", "origin", "HEAD:feature") }
	nothing := func(t *testing.T, repo, wt string) {}
	for _, c := range []struct {
		name   string
		setup  func(t *testing.T, repo, wt string)
		inside bool
		record bool
		goal   bool
		keep   string
	}{
		{"pushed, touched just now", push, false, false, false, ""},
		{"a commit only a merged pull request holds", nothing, false, false, false, KeepLocal},
		{"pushed, then its remote branch deleted", func(t *testing.T, repo, wt string) {
			push(t, repo, wt)
			run(t, filepath.Dir(repo), "git", "--git-dir", "origin.git", "branch", "-q", "-D", "feature")
		}, false, false, false, KeepLocal},
		{"pushed, an untracked file", func(t *testing.T, repo, wt string) {
			push(t, repo, wt)
			os.WriteFile(filepath.Join(wt, "notes.txt"), []byte("x"), 0o644)
		}, false, false, false, KeepDirty},
		{"pushed, a modified file", func(t *testing.T, repo, wt string) {
			os.WriteFile(filepath.Join(wt, "tracked.txt"), []byte("x"), 0o644)
			run(t, wt, "git", "add", "tracked.txt")
			run(t, wt, "git", "commit", "-q", "-m", "tracked")
			push(t, repo, wt)
			os.WriteFile(filepath.Join(wt, "tracked.txt"), []byte("y"), 0o644)
		}, false, false, false, KeepDirty},
		{"pushed, a process works inside", push, true, false, false, KeepInUse},
		{"pushed, its session not landed", push, false, true, false, KeepRecord},
		{"pushed, a goal names it", push, false, false, true, KeepGoal},
		{"pushed, the fetch fails", func(t *testing.T, repo, wt string) {
			push(t, repo, wt)
			run(t, repo, "git", "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
		}, false, false, false, KeepFetch},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, wt, _ := squashRepo(t)
			c.setup(t, repo, wt)
			run(t, repo, "git", "branch", "merged-elsewhere", "main")
			var cwds, recorded []string
			if c.inside {
				cwds = []string{filepath.Join(wt, "sub")}
			}
			if c.record {
				recorded = []string{wt}
			}
			named := func(p string) bool { return c.goal && p == wt }
			q := &Squash{Hub: &hub{byBranch: map[string][]PR{"feature": {pr(7, Head(wt))}}}, Cache: filepath.Join(t.TempDir(), "squash.json"), Now: time.Now}
			s, err := GCWith(repo, time.Now(), cwds, q, nil, false, false, Policy{Strict: true, Recorded: recorded, Referenced: named})
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Trees) != 1 || s.Trees[0].Keep != c.keep {
				t.Fatalf("decided %+v, want keep %q", s.Trees, c.keep)
			}
			if c.keep == KeepFetch && !strings.HasPrefix(s.Trees[0].Why, "fetch failed: ") {
				t.Fatalf("why %q", s.Trees[0].Why)
			}
			_, statErr := os.Stat(wt)
			if removed := statErr != nil; removed != (c.keep == "") {
				t.Fatalf("worktree removed %v, want keep %q", removed, c.keep)
			}
			if _, err := os.Stat(repo); err != nil {
				t.Fatal("the main checkout went:", err)
			}
			if len(s.Branches) != 0 || exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/merged-elsewhere").Run() != nil {
				t.Fatalf("a strict gc deleted branches %+v", s.Branches)
			}
		})
	}
}
