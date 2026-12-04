package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// originRepo is a repository with one commit, at a path that serves as its clones' origin.
func originRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tool")
	for _, args := range [][]string{{"init", "--quiet", dir}, {"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "--allow-empty", "-m", "first"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return dir
}

func TestAHostLackingARepositoryClonesItWhereTheRequesterKeepsIt(t *testing.T) {
	for _, tc := range []struct {
		name string
		// under is where the requester's clone lies below its home, "" for outside it.
		under, want string
	}{
		{name: "under home, at the same place", under: "dev/acme/tool", want: "dev/acme/tool"},
		{name: "outside home, under src", want: "src/tool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin := originRepo(t)
			requesterHome, _ := filepath.EvalSymlinks(t.TempDir())
			t.Setenv("HOME", requesterHome)
			clone := filepath.Join(t.TempDir(), "tool")
			if tc.under != "" {
				clone = filepath.Join(requesterHome, tc.under)
			}
			if out, err := exec.Command("git", "clone", "--quiet", origin, clone).CombinedOutput(); err != nil {
				t.Fatalf("clone: %v: %s", err, out)
			}
			src := repoCore(t, filepath.Dir(clone)).SourceOf("tool")

			home, _ := filepath.EvalSymlinks(t.TempDir())
			t.Setenv("HOME", home)
			host := repoCore(t, filepath.Join(home, "src"))
			if _, err := host.ResolveRepo("tool"); err == nil {
				t.Fatal("the host already resolves tool")
			}
			got, err := host.ResolveOrClone("tool", src)
			want := filepath.Join(home, tc.want)
			if err != nil || got != want {
				t.Fatalf("ResolveOrClone(tool) = %q, %v; want %q", got, err, want)
			}
			out, err := exec.Command("git", "-C", got, "remote", "get-url", "origin").Output()
			if err != nil || strings.TrimSpace(string(out)) != origin {
				t.Fatalf("clone's origin = %q, %v; want %s", out, err, origin)
			}
			if _, err := os.Stat(filepath.Join(got, ".git")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAHostLackingARepositoryWithNoOriginStillRefusesIt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if _, err := repoCore(t, home).ResolveOrClone("tool", RepoSource{}); err == nil || !strings.Contains(err.Error(), `no repository matches "tool"`) {
		t.Fatalf("ResolveOrClone without an origin = %v; want no repository matches", err)
	}
}

func TestAGitHubOriginIsClonedOverTheProtocolTheHostUses(t *testing.T) {
	for _, tc := range []struct{ origin, protocol, want string }{
		{"git@github.com:acme/tool.git", "https", "https://github.com/acme/tool.git"},
		{"ssh://git@github.com/acme/tool", "https", "https://github.com/acme/tool.git"},
		{"https://github.com/acme/tool.git", "ssh", "git@github.com:acme/tool.git"},
		{"git@github.com:acme/tool.git", "", "git@github.com:acme/tool.git"},
		{"git@gitlab.com:acme/tool.git", "https", "git@gitlab.com:acme/tool.git"},
	} {
		if got := githubOver(tc.origin, tc.protocol); got != tc.want {
			t.Errorf("githubOver(%q, %q) = %q; want %q", tc.origin, tc.protocol, got, tc.want)
		}
	}
}
