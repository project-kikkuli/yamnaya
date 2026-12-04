package launch

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

// backdate makes every sign of activity in the worktree at wt, its directory, HEAD, index and reflog entries, age old.
func backdate(t *testing.T, wt string, age time.Duration) {
	t.Helper()
	admin, err := git(wt, "rev-parse", "--absolute-git-dir")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	logs := filepath.Join(admin, "logs", "HEAD")
	raw, err := os.ReadFile(logs)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		who, msg, _ := strings.Cut(line, "\t")
		f := strings.Fields(who)
		f[len(f)-2] = strconv.FormatInt(at.Unix(), 10)
		lines = append(lines, strings.Join(f, " ")+"\t"+msg)
	}
	os.WriteFile(logs, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	for _, p := range []string{wt, filepath.Join(admin, "HEAD"), filepath.Join(admin, "index"), logs} {
		os.Chtimes(p, at, at)
	}
}

func TestAStrictGCKeepsAWorktreeWithRecentActivityOrANearbyLiveSession(t *testing.T) {
	const idle = time.Hour
	push := func(t *testing.T, wt string) { run(t, wt, "git", "push", "-q", "origin", "HEAD:feature") }
	for _, c := range []struct {
		name string
		// between runs after the scan, just before the removal, as an agent working in it without a cwd would
		between  func(t *testing.T, repo, wt string)
		after    func(t *testing.T, repo, wt string)
		sessions func(repo, wt string) []string
		late     bool
		keep     string
		why      string
	}{
		{"idle past the window", nil, nil, nil, false, "", ""},
		{"a commit lands between scan and removal", func(t *testing.T, repo, wt string) {
			run(t, wt, "git", "commit", "-q", "--allow-empty", "-m", "late work")
			push(t, wt)
		}, nil, nil, false, KeepActive, "recent activity"},
		{"a recent reflog entry", nil, func(t *testing.T, repo, wt string) { run(t, wt, "git", "reset", "-q", "--hard", "HEAD") }, nil, false, KeepActive, "recent activity"},
		{"a live session in a directory above it", nil, nil, func(repo, wt string) []string { return []string{filepath.Dir(wt)} }, false, KeepRecord, ""},
		{"a live session in the parent worktree of this nested one", nil, nil, func(repo, wt string) []string {
			return []string{strings.TrimSuffix(wt, "-wt-child")}
		}, false, KeepRecord, ""},
		{"a live session below it", nil, nil, func(repo, wt string) []string { return []string{filepath.Join(wt, "pkg")} }, false, KeepRecord, ""},
		{"a live session that starts between scan and removal", nil, nil, nil, true, KeepRecord, ""},
		{"a live session only in the main checkout", nil, nil, func(repo, wt string) []string { return []string{repo} }, false, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			repo, parent, _ := squashRepo(t)
			push(t, parent)
			wt := parent + "-wt-child"
			run(t, repo, "git", "worktree", "add", "-q", "-b", "child", wt, "feature")
			run(t, wt, "git", "push", "-q", "origin", "HEAD:child")
			backdate(t, wt, 3*idle)
			if c.after != nil {
				c.after(t, repo, wt)
			}
			var live []string
			if c.sessions != nil {
				live = c.sessions(repo, wt)
			}
			scanned := false
			p := Policy{Strict: true, Idle: idle,
				Sessions: func() ([]string, error) { return live, nil },
				Fresh: func() ([]string, error) {
					if c.between != nil && !scanned {
						c.between(t, repo, wt)
					}
					if c.late && !scanned {
						live = []string{wt}
					}
					scanned = true
					return nil, nil
				}}
			s, err := GCWith(repo, time.Now(), nil, nil, &Owned{Paths: map[string]bool{wt: true}}, false, false, p)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.Trees) != 1 || s.Trees[0].Keep != c.keep || !strings.Contains(s.Trees[0].Why, c.why) {
				t.Fatalf("decided %+v, want keep %q why %q", s.Trees, c.keep, c.why)
			}
			if _, err := os.Stat(wt); (err != nil) != (c.keep == "") {
				t.Fatalf("worktree there: %v, want keep %q", err == nil, c.keep)
			}
			if _, err := os.Stat(parent); err != nil {
				t.Fatal("the parent worktree went:", err)
			}
		})
	}
}
