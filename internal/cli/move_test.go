package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	pack, err := packMove(ended)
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
	if _, err := to.arrive(dir); err != nil {
		t.Fatal(err)
	}

	moved := filepath.Join(there, "dev", "repo-wt-task")
	if out, err := exec.Command("git", "-C", filepath.Join(there, "dev", "repo"), "worktree", "list").Output(); err != nil || !strings.Contains(string(out), moved) {
		t.Errorf("%s is no worktree of a clone at the same place under home: %s %v", moved, out, err)
	}
	if got := readFile(t, filepath.Join(moved, "notes.txt")); got != "half done" {
		t.Errorf("uncommitted file holds %q", got)
	}
	log, _ := exec.Command("git", "-C", moved, "log", "--format=%s").Output()
	if !strings.Contains(string(log), "unpushed work") {
		t.Errorf("the unpushed commit did not come along: %s", log)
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
