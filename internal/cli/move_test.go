package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/harness/claude"
	"github.com/project-kikkuli/yamnaya/internal/launch"
)

func TestAMovedSessionResumesBesideTheOtherHostsCloneWithItsConversationAndWork(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	for _, cloned := range []bool{true, false} {
		t.Run(map[bool]string{true: "a clone there", false: "no clone there"}[cloned], func(t *testing.T) { moveAndCheck(t, cloned) })
	}
}

func moveAndCheck(t *testing.T, cloned bool) {
	ran := fakeAgent(t)
	base, _ := filepath.EvalSymlinks(t.TempDir())
	here, there := filepath.Join(base, "here"), filepath.Join(base, "there")
	git(t, base, "init", "-q", "--bare", "-b", "main", "origin.git")
	for _, home := range []string{here, there} {
		if err := os.MkdirAll(filepath.Join(home, "dev"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git(t, filepath.Join(here, "dev"), "clone", "-q", filepath.Join(base, "origin.git"), "repo")
	repo := filepath.Join(here, "dev", "repo")
	plant(t, repo, "a.txt", "root")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "root")
	git(t, repo, "push", "-q", "origin", "main")
	if cloned {
		git(t, filepath.Join(there, "dev"), "clone", "-q", filepath.Join(base, "origin.git"), "repo")
	}
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "pushed later")
	git(t, repo, "push", "-q", "origin", "main")

	wt := launch.WorktreePath(repo, "task")
	git(t, repo, "worktree", "add", "-q", "-b", "task", wt)
	git(t, wt, "commit", "-q", "--allow-empty", "-m", "pushed, then its branch deleted on origin")
	git(t, wt, "push", "-q", "origin", "task")
	git(t, base, "--git-dir=origin.git", "branch", "-q", "-D", "task")
	git(t, wt, "commit", "-q", "--allow-empty", "-m", "unpushed work")
	plant(t, wt, "notes.txt", "half done")
	talk := strings.Join([]string{
		`{"type":"user","cwd":"` + wt + `","message":{"content":"remember the word heron"}}`,
		`{"type":"assistant","cwd":"` + wt + `","message":{"content":"read ` + wt + `/notes.txt and ` + wt + `-other/x"}}`,
	}, "\n") + "\n"
	writeFile(t, filepath.Join(claude.ProjectDir(claude.New().Dir, wt), "s1.jsonl"), talk)

	t.Setenv("HOME", here)
	for _, d := range []string{"state-here", "state-there"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	from := testLauncher(t, filepath.Join(base, "state-here"))
	rec := launch.Record{Key: "repo-wt-task", Harness: "claude", Session: "s1", Prompt: "fix it", Started: time.Now(), Head: launch.Head(wt),
		Worktree: launch.Worktree{Path: wt, Branch: "task", GitDir: filepath.Join(repo, ".git")}, Repo: "fixture-repo"}
	if err := from.records.Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := from.End(rec.Key, ""); err != nil {
		t.Fatal(err)
	}
	ended, _ := from.records.Find(rec.Key)
	ended.Arrival = "token"
	from.core.ServeSync(core.RelaySync{From: "owner", As: "here"})
	if err := from.core.Store.Link("s1", "its-manager"); err != nil {
		t.Fatal(err)
	}
	parent, err := from.core.Spawner("s1", "")
	if err != nil {
		t.Fatal(err)
	}
	ended.Parent = parent
	pack, err := packMove(ended, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	untar := exec.Command("tar", "-xzf", "-", "-C", dir)
	untar.Stdin = bytes.NewReader(pack)
	if out, err := untar.CombinedOutput(); err != nil {
		t.Fatalf("untar: %v %s", err, out)
	}

	t.Setenv("HOME", there)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	to := testLauncher(t, filepath.Join(base, "state-there"))
	to.core.ServeSync(core.RelaySync{From: "owner", As: "there"})
	if _, err := to.arrive(dir); err != nil {
		t.Fatal(err)
	}

	if lin, err := to.core.Store.Lineage(); err != nil || lin.Parent["s1"] != "here/its-manager" {
		t.Errorf("arrived with spawner %q %v, want its manager on the host it left", lin.Parent["s1"], err)
	}
	moved := filepath.Join(there, "dev", "repo-wt-task")
	if out, err := exec.Command("git", "-C", filepath.Join(there, "dev", "repo"), "worktree", "list").Output(); err != nil || !strings.Contains(string(out), moved) {
		t.Errorf("%s is no worktree of a clone at the same place under home: %s %v", moved, out, err)
	}
	if got := readFile(t, filepath.Join(moved, "notes.txt")); got != "half done" {
		t.Errorf("uncommitted file holds %q", got)
	}
	log, _ := exec.Command("git", "-C", moved, "log", "--format=%s").Output()
	if !strings.Contains(string(log), "unpushed work") || !strings.Contains(string(log), "branch deleted on origin") {
		t.Errorf("a commit origin does not hold did not come along: %s", log)
	}
	if got, err := to.arrival(rec.Key, "token"); got != arrivedState || err != nil {
		t.Errorf("asked after a lost connection, the other host says %q %v, want %s", got, err, arrivedState)
	}
	now := readFile(t, filepath.Join(claude.ProjectDir(claude.New().Dir, moved), "s1.jsonl"))
	if strings.Contains(now, wt+`"`) || strings.Contains(now, wt+"/") || !strings.Contains(now, `"cwd":"`+moved+`"`) || !strings.Contains(now, moved+"/notes.txt") {
		t.Errorf("transcript still names the old directory or lost the new one:\n%s", now)
	}
	if !strings.Contains(now, wt+"-other/x") || !strings.Contains(now, "heron") {
		t.Errorf("transcript rewrote a path that only starts with the old one, or lost the conversation:\n%s", now)
	}
	deadline := time.Now().Add(10 * time.Second)
	for ; time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if b, err := os.ReadFile(ran); err == nil && len(b) > 0 {
			break
		}
	}
	if got := readFile(t, ran); !strings.HasPrefix(got, moved+" ") || !strings.Contains(got, "--resume s1") {
		t.Errorf("the agent started as %q, want resuming s1 in %s", got, moved)
	}
	if _, err := to.End(rec.Key, ""); err != nil {
		t.Fatalf("killing the moved session: %v", err)
	}
	if _, err := os.Stat(moved); err == nil {
		t.Errorf("%s stayed after its kill", moved)
	}
}

func TestAnArrivalTheLeavingHostGaveUpOnNeverLands(t *testing.T) {
	base := t.TempDir()
	to := testLauncher(t, base)
	dir := t.TempDir()
	meta, _ := json.Marshal(moving{Record: launch.Record{Key: "k", Harness: "claude", Arrival: "t1"}})
	writeFile(t, filepath.Join(dir, movingFile), string(meta))
	if got, err := to.arrival("k", "t1"); got != absentState || err != nil {
		t.Fatalf("before it arrived: %q %v", got, err)
	}
	if _, err := to.arrive(dir); err == nil || !strings.Contains(err.Error(), "gave up") {
		t.Fatalf("an arrival the leaving host gave up on went ahead: %v", err)
	}
	if _, ok := to.records.Find("k"); ok {
		t.Fatal("it left a record behind")
	}
}

func TestMoveLeavesASessionItCannotCarryWhole(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, rec *launch.Record)
		want  string
	}{
		{"already moved", func(t *testing.T, rec *launch.Record) { rec.Moved, rec.Landed = "elsewhere", time.Now() }, "lives on elsewhere"},
		{"a repository inside its worktree", func(t *testing.T, rec *launch.Record) {
			git(t, rec.Worktree.Path, "init", "-q", "inner")
			plant(t, filepath.Join(rec.Worktree.Path, "inner"), "f.txt", "x")
		}, "cannot carry"},
	} {
		t.Run(c.name, func(t *testing.T) {
			base, _ := filepath.EvalSymlinks(t.TempDir())
			repo := filepath.Join(base, "repo")
			git(t, base, "init", "-q", "-b", "main", repo)
			git(t, repo, "commit", "-q", "--allow-empty", "-m", "root")
			wt := launch.WorktreePath(repo, "task")
			git(t, repo, "worktree", "add", "-q", "-b", "task", wt)
			l := testLauncher(t, base)
			rec := launch.Record{Key: "repo-wt-task", Harness: "claude", Session: "s1", Started: time.Now(),
				Worktree: launch.Worktree{Path: wt, Branch: "task", GitDir: filepath.Join(repo, ".git")}}
			c.setup(t, &rec)
			if err := l.records.Save(rec); err != nil {
				t.Fatal(err)
			}
			if _, err := l.leave(rec.Key, "there", nil); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("leave = %v, want a refusal saying %q", err, c.want)
			}
			if now, _ := l.records.Find(rec.Key); now.IsLanded() != rec.IsLanded() {
				t.Error("the refused move still ended the session")
			}
			if _, err := os.Stat(wt); err != nil {
				t.Errorf("the refused move removed the worktree: %v", err)
			}
		})
	}
}

func TestAnAssignedWorkerMovedHereEndsHere(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	l := testLauncher(t, t.TempDir())
	rec := launch.Record{Key: "worker", Harness: "claude", Session: "s1", Assignment: "held-by-the-host-it-left", Arrival: "token", Prompt: "fix it", Started: time.Now(),
		Worktree: launch.Worktree{Path: t.TempDir()}}
	if err := l.records.Save(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := l.End(rec.Key, ""); err != nil {
		t.Fatalf("ending a worker ym move brought here: %v", err)
	}
}
