package launch

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBuildOutputsGoOnlyWhenIgnoredIdleAndUnheld(t *testing.T) {
	const idle = 3 * 24 * time.Hour
	for _, c := range []struct {
		name    string
		layout  func(t *testing.T, dir string) string
		age     time.Duration
		held    bool
		removed bool
	}{
		{"cargo target beside a tracked Cargo.toml", cargo("Cargo.toml", "target/\n"), idle + time.Hour, false, true},
		{"cargo target changed within the idle age", cargo("Cargo.toml", "target/\n"), time.Hour, false, false},
		{"cargo target a process holds", cargo("Cargo.toml", "target/\n"), idle + time.Hour, true, false},
		{"target with no Cargo.toml beside it", cargo("README.md", "target/\n"), idle + time.Hour, false, false},
		{"target git does not ignore", cargo("Cargo.toml", ""), idle + time.Hour, false, false},
		{"terraform providers, environment and state kept", terraform, idle + time.Hour, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			base, _ := filepath.EvalSymlinks(t.TempDir())
			repo := filepath.Join(base, "repo")
			run(t, base, "git", "init", "-q", "-b", "main", "repo")
			out := c.layout(t, repo)
			at := time.Now().Add(-c.age)
			filepath.Walk(out, func(p string, _ os.FileInfo, _ error) error { return os.Chtimes(p, at, at) })
			var held []string
			if c.held {
				held = []string{filepath.Join(out, "debug", ".cargo-lock")}
			}
			got, err := BuildOutputs(repo, time.Now(), idle, held, false)
			if err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Stat(out)
			if removed := statErr != nil; removed != c.removed {
				t.Fatalf("removed %v, want %v; decided %+v", removed, c.removed, got)
			}
			if c.removed && (len(got) != 1 || got[0].Keep != "" || got[0].Size == 0) {
				t.Fatalf("decided %+v", got)
			}
			if tf := filepath.Dir(out); filepath.Base(tf) == ".terraform" {
				for _, kept := range []string{"environment", "terraform.tfstate"} {
					if _, err := os.Stat(filepath.Join(tf, kept)); err != nil {
						t.Fatalf("%s went", kept)
					}
				}
			}
		})
	}
}

// cargo lays out a crate whose manifest is named manifest, ignoring what ignore says, with a built target dir.
func cargo(manifest, ignore string) func(t *testing.T, dir string) string {
	return func(t *testing.T, dir string) string {
		os.WriteFile(filepath.Join(dir, manifest), []byte("[package]\n"), 0o644)
		os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(ignore), 0o644)
		run(t, dir, "git", "add", ".")
		run(t, dir, "git", "commit", "-q", "-m", "crate")
		os.MkdirAll(filepath.Join(dir, "target", "debug"), 0o755)
		os.WriteFile(filepath.Join(dir, "target", "debug", ".cargo-lock"), make([]byte, 64), 0o644)
		return filepath.Join(dir, "target")
	}
}

func terraform(t *testing.T, dir string) string {
	stack := filepath.Join(dir, "stacks", "demo")
	tf := filepath.Join(stack, ".terraform")
	os.MkdirAll(filepath.Join(tf, "providers", "registry.example", "demo"), 0o755)
	os.WriteFile(filepath.Join(tf, "providers", "registry.example", "demo", "provider"), make([]byte, 64), 0o755)
	os.WriteFile(filepath.Join(tf, "environment"), []byte("default"), 0o644)
	os.WriteFile(filepath.Join(tf, "terraform.tfstate"), []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(stack, "main.tf"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".terraform/\n"), 0o644)
	run(t, dir, "git", "add", ".")
	run(t, dir, "git", "commit", "-q", "-m", "stack")
	return filepath.Join(tf, "providers")
}
