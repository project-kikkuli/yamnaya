package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/disk"
	"github.com/project-kikkuli/yamnaya/internal/host/tmux"
	"github.com/project-kikkuli/yamnaya/internal/host/tmux/tmuxtest"
	"github.com/project-kikkuli/yamnaya/internal/launch"
)

// facts is what an automatic pass's summary must say: free space gained, apparent bytes and counts, and the largest freed and refused paths in order.
type facts struct {
	freed, apparent  int64
	removed, refused int
	top, kept        []string
}

func TestAnAutomaticPassLogsEachThingItFreedOrRefusedAndSummarizesTheLargest(t *testing.T) {
	report := func(r disk.Report) disk.Step {
		return disk.Step{Name: "step", Tier: 1, Run: func(context.Context) disk.Report { return r }}
	}
	for _, c := range []struct {
		name    string
		reports []disk.Report
		dry     bool
		gain    bool
		log     []string
		want    facts
		err     bool
	}{
		{"items one by one", []disk.Report{{Items: []disk.Item{
			{Path: "/repos/demo-wt-done", Bytes: 2 << 30, Rule: "clean and pushed"},
			{Path: "/repos/demo-wt-open", Kept: "C3 local-only commits: 2 commits on no remote"},
		}}}, false, false,
			[]string{`freed step="step" path="/repos/demo-wt-done" apparent_bytes=2147483648 rule="clean and pushed"`, `refused step="step" path="/repos/demo-wt-open" apparent_bytes=0 reason="C3 local-only commits: 2 commits on no remote"`},
			facts{0, 2 << 30, 1, 1, []string{"/repos/demo-wt-done"}, []string{"/repos/demo-wt-open"}}, false},
		{"a step that only says what it did", []disk.Report{{Did: "removed 3 entries", Freed: 1 << 20}}, false, false,
			[]string{`freed step="step" path="step" apparent_bytes=1048576 rule="removed 3 entries"`}, facts{0, 1 << 20, 1, 0, []string{"step"}, nil}, false},
		{"a step with enough free is skipped, not refused", []disk.Report{{Skipped: "/cache has enough free"}}, false, false,
			[]string{`skipped step="step" why="/cache has enough free"`}, facts{}, false},
		{"a step something running blocked is refused", []disk.Report{{Skipped: "a pnpm is running", Blocked: true}}, false, false,
			[]string{`refused step="step" path="step" apparent_bytes=0 reason="a pnpm is running"`}, facts{refused: 1, kept: []string{"step"}}, false},
		{"a failing step is refused and reported", []disk.Report{{Err: errors.New("boom")}}, false, false,
			[]string{`refused step="step" path="step" apparent_bytes=0 reason="failed: boom"`}, facts{refused: 1, kept: []string{"step"}}, true},
		{"the largest five of many are named", []disk.Report{{Items: []disk.Item{
			{Path: "/a", Bytes: 1 << 20, Rule: "r"}, {Path: "/b", Bytes: 6 << 20, Rule: "r"}, {Path: "/c", Bytes: 5 << 20, Rule: "r"},
			{Path: "/d", Bytes: 4 << 20, Rule: "r"}, {Path: "/e", Bytes: 3 << 20, Rule: "r"}, {Path: "/f", Bytes: 2 << 20, Rule: "r"},
		}}}, false, false, nil, facts{0, 21 << 20, 6, 0, []string{"/b", "/c", "/d", "/e", "/f"}, nil}, false},
		{"freed is what statfs gained, not what du said", []disk.Report{{Items: []disk.Item{{Path: "/repos/demo-wt-clone", Bytes: 4 << 30, Rule: "r"}}}}, false, true,
			nil, facts{1 << 30, 4 << 30, 1, 0, []string{"/repos/demo-wt-clone"}, nil}, false},
		{"a dry run saves nothing", []disk.Report{{Did: "would remove", Freed: 1}}, true, false, nil, facts{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			free := 0.25
			var steps []disk.Step
			for _, r := range c.reports {
				steps = append(steps, disk.Step{Name: "step", Tier: 1, Run: func(ctx context.Context) disk.Report {
					if c.gain {
						free += 0.0015
					}
					return report(r).Run(ctx)
				}})
			}
			a := autoPass{dir: dir, env: disk.Env{Dry: c.dry, Paths: []string{"/x"}, Stat: usageAt(&free), Now: time.Now, Aim: autoFree}, steps: steps}
			var out strings.Builder
			if err := a.run(context.Background(), &out); (err != nil) != c.err {
				t.Fatalf("err %v, want one %v", err, c.err)
			}
			raw, err := os.ReadFile(autoLogPath(dir))
			if c.dry != os.IsNotExist(err) {
				t.Fatalf("dry %v, log read %v", c.dry, err)
			}
			for _, want := range c.log {
				if !strings.Contains(string(raw), want) || !strings.Contains(out.String(), want) {
					t.Errorf("log %q lacks %q", raw, want)
				}
			}
			st := readDiskState(dir)
			if c.dry != st.LastAuto.IsZero() {
				t.Fatalf("dry %v, last automatic pass %v", c.dry, st.LastAuto)
			}
			got := st.Auto
			if got.Freed != c.want.freed || got.Apparent != c.want.apparent || got.Removed != c.want.removed || got.Refused != c.want.refused ||
				!leads(got.Top, c.want.top) || !leads(got.Kept, c.want.kept) {
				t.Fatalf("summary %+v, want %+v", got, c.want)
			}
		})
	}
}

// leads reports whether each of lines starts with the path at its place in paths, and there are as many.
func leads(lines, paths []string) bool {
	if len(lines) != len(paths) {
		return false
	}
	for i, p := range paths {
		if !strings.HasPrefix(lines[i], p+" ") {
			return false
		}
	}
	return true
}

func TestAPathAPassFailsToRemoveIsLoggedAsRefusedWithWhy(t *testing.T) {
	for _, c := range []struct {
		step string
		dir  func(home, tmp string) string
	}{
		{"go temp dirs", func(_, tmp string) string { return filepath.Join(tmp, "go-build123") }},
		{"xcode deriveddata", func(home, _ string) string {
			return filepath.Join(home, "Library", "Developer", "Xcode", "DerivedData", "demo-abc")
		}},
		{"android emulators", func(home, _ string) string { return filepath.Join(home, ".android", "avd", "demo.avd") }},
	} {
		t.Run(c.step, func(t *testing.T) {
			base := t.TempDir()
			home, tmp := filepath.Join(base, "home"), filepath.Join(base, "tmp")
			t.Setenv("TMPDIR", tmp)
			t.Setenv("ANDROID_AVD_HOME", "")
			t.Setenv("ANDROID_USER_HOME", "")
			dir := c.dir(home, tmp)
			locked := filepath.Join(dir, "locked")
			os.MkdirAll(locked, 0o755)
			os.WriteFile(filepath.Join(locked, "f"), []byte("x"), 0o644)
			old := time.Now().Add(-30 * 24 * time.Hour)
			for _, p := range []string{filepath.Join(locked, "f"), locked, dir} {
				os.Chtimes(p, old, old)
			}
			os.Chmod(locked, 0o555)
			t.Cleanup(func() { os.Chmod(locked, 0o755) })
			free := 0.25
			e := disk.Env{Force: true, Home: home, Paths: []string{"/x"}, Stat: usageAt(&free), Now: time.Now, Aim: autoFree,
				May:      func(p string) bool { return strings.HasPrefix(p, base) },
				Find:     func(string) string { return "" },
				Holders:  func() (disk.Holds, error) { return nil, nil },
				Commands: func() ([][]string, error) { return nil, nil },
				Running:  func(string) bool { return false }}
			steps := slices.DeleteFunc(disk.AutoSteps(e), func(s disk.Step) bool { return s.Name != c.step })
			dirState := t.TempDir()
			if err := (autoPass{dir: dirState, env: e, steps: steps}).run(context.Background(), io.Discard); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(autoLogPath(dirState))
			want := fmt.Sprintf(`refused step=%q path=%q`, c.step, dir)
			if !strings.Contains(string(raw), want) || !strings.Contains(string(raw), `reason="removal failed: `) {
				t.Fatalf("log %s lacks %s with the failure", raw, want)
			}
			if _, err := os.Stat(dir); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAWorktreeAPaneOrUnreadableProcessHoldsIsRefusedWithWhatHoldsIt(t *testing.T) {
	isolate(t, func(t *testing.T) {
		for _, c := range []struct {
			name string
			hold func(wt string) disk.Hold
		}{
			{"a pane of another tmux server works inside", func(wt string) disk.Hold {
				return disk.Hold{Path: wt + "/src", Why: "tmux pane %3 on /tmp/tmux-501/default works in " + wt + "/src"}
			}},
			{"a root shell whose cwd cannot be read runs in a pane inside", func(wt string) disk.Hold {
				return disk.Hold{Path: wt, Why: "process 11 (bash), whose cwd cannot be read, runs in tmux pane %3 on /tmp/tmux-501/default at " + wt}
			}},
		} {
			t.Run(c.name, func(t *testing.T) {
				base, _ := filepath.EvalSymlinks(t.TempDir())
				git(t, base, "init", "-q", "--bare", "-b", "main", "origin.git")
				git(t, base, "clone", "-q", filepath.Join(base, "origin.git"), "repo")
				repo := filepath.Join(base, "repo")
				git(t, repo, "commit", "-q", "--allow-empty", "-m", "root")
				git(t, repo, "push", "-q", "origin", "main")
				wt := launch.WorktreePath(repo, "feature")
				git(t, repo, "worktree", "add", "-q", "-b", "feature", wt, "origin/main")
				old := time.Now().Add(-48 * time.Hour)
				admin := filepath.Join(repo, ".git", "worktrees", filepath.Base(wt))
				for _, p := range []string{wt, filepath.Join(admin, "HEAD"), filepath.Join(admin, "index")} {
					os.Chtimes(p, old, old)
				}
				os.Remove(filepath.Join(admin, "logs", "HEAD"))
				state := t.TempDir()
				l := launcher{srv: &tmux.Host{Socket: tmuxtest.Socket(t), Kind: tmux.Server}, records: launch.Records{Dir: filepath.Join(state, "launches")},
					removals: filepath.Join(state, "gc.log"), everywhere: true}
				h := c.hold(wt)
				e := disk.Env{Now: time.Now, Holders: func() (disk.Holds, error) { return disk.Holds{h}, nil }}
				r := l.deadWorktrees([]string{repo}, e, time.Hour, func(string) bool { return false }).Run(context.Background())
				if len(r.Items) != 1 || r.Items[0].Kept != "C4 "+launch.KeepInUse+": "+h.Why {
					t.Fatalf("items %+v, want %s refused for %q (%v)", r.Items, wt, h.Why, r.Err)
				}
				if _, err := os.Stat(wt); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}

func TestAPassKilledMidwaySaysItStartedSoARestartDoesNotRerunIt(t *testing.T) {
	dir := t.TempDir()
	free := 0.25
	var seen time.Time
	step := disk.Step{Name: "step", Tier: 1, Run: func(context.Context) disk.Report { seen = readDiskState(dir).LastAuto; return disk.Report{} }}
	a := autoPass{dir: dir, env: disk.Env{Paths: []string{"/x"}, Stat: usageAt(&free), Now: time.Now, Aim: autoFree}, steps: []disk.Step{step}}
	if err := a.run(context.Background(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if seen.IsZero() {
		t.Fatal("the pass had not recorded its start while it ran")
	}
}

func TestAThingIsNamedBySessionsOrGoals(t *testing.T) {
	recs := []launch.Record{{Key: "k1", Prompt: "test on demo_phone"}}
	goals := func(name string) bool { return name == "demo_tablet" }
	for name, want := range map[string]bool{"demo_phone": true, "demo_tablet": true, "demo_watch": false} {
		if got := namedBy(liveNames(recs), goals)(name); got != want {
			t.Errorf("%s named %v, want %v", name, got, want)
		}
	}
}

func TestALiveSessionNamesWhatItsGoalOrBranchMentions(t *testing.T) {
	recs := []launch.Record{
		{Key: "k1", Prompt: "test the login flow on demo_phone", Worktree: launch.Worktree{Branch: "login"}},
		{Key: "k2", Worktree: launch.Worktree{Branch: "tablet-demo_tablet"}},
		{Key: "k3", Prompt: "check old_phone", Landed: time.Now()},
	}
	for name, want := range map[string]bool{"demo_phone": true, "demo_tablet": true, "old_phone": false, "unknown_device": false} {
		if got := liveNames(recs)(name); got != want {
			t.Errorf("%s named %v, want %v", name, got, want)
		}
	}
}

func TestDiskAutoSettingsKeepDefaultsForWhatIsUnset(t *testing.T) {
	dir := t.TempDir()
	if c := readAutoConfig(dir); c.Off || c.Free != autoFree || c.Every != autoEvery {
		t.Fatalf("defaults %+v", c)
	}
	if err := (autoConfig{Every: 6 * time.Hour}).save(dir); err != nil {
		t.Fatal(err)
	}
	if c := readAutoConfig(dir); c.Free != autoFree || c.Every != 6*time.Hour {
		t.Fatalf("read back %+v", c)
	}
}
