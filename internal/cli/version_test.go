package cli

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/project-kikkuli/yamnaya"
)

func TestVersionNamesTheWorktreeCommitYmWasBuiltFrom(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...).Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	clone, wt := filepath.Join(root, "clone"), filepath.Join(root, "wt")
	git("clone", "-q", "--shared", "--no-checkout", git("rev-parse", "--show-toplevel"), clone)
	git("-C", clone, "worktree", "add", "-q", "--detach", wt, git("rev-parse", "HEAD"))
	err := fs.WalkDir(yamnaya.Source, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := yamnaya.Source.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(wt, path)), 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(wt, path), raw, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	git("-C", wt, "add", "-A")
	git("-C", wt, "commit", "-q", "--allow-empty", "-m", "this source")
	head := git("-C", wt, "rev-parse", "HEAD")
	for _, tc := range []struct {
		name, edit, want string
	}{
		{"clean tree", "", head},
		{"edited tracked file", "internal/buildinfo/commit.go", head + "-dirty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.edit != "" {
				f, err := os.OpenFile(filepath.Join(wt, tc.edit), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				fmt.Fprintln(f, "// edited")
				f.Close()
			}
			bin := filepath.Join(root, "ym")
			build := exec.Command("go", "build", "-o", bin, "./cmd/ym")
			build.Dir = wt
			if out, err := build.CombinedOutput(); err != nil {
				t.Fatalf("go build: %v\n%s", err, out)
			}
			out, err := exec.Command(bin, "version").Output()
			if err != nil {
				t.Fatal(err)
			}
			fields := strings.Fields(string(out))
			if len(fields) != 2 || fields[1] != tc.want || (tc.edit == "" && fields[0] != sourceVersion()) {
				t.Fatalf("ym version = %q, want %s %s", out, sourceVersion(), tc.want)
			}
		})
	}
}
