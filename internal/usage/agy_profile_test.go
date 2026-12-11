package usage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestNativeAntigravityLoginDoesNotDuplicateCodexAccounting(t *testing.T) {
	for _, nativeLogin := range []bool{false, true} {
		t.Run(map[bool]string{false: "without native login", true: "with native login"}[nativeLogin], func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
			t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
			if nativeLogin {
				if err := os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(filepath.Join(home, "state"), 0700); err != nil {
				t.Fatal(err)
			}
			m := New(filepath.Join(home, "state"))
			m.Fetch = nil
			defer m.Close()
			write(t, filepath.Join(home, "codex", "sessions", "rollout-2026-10-15T12-00-00-"+threadA+".jsonl"), rollout(threadA, "", "gpt-5.5", [3]int64{100, 40, 10})...)
			fleet := scan(t, m)
			if len(fleet.Sessions) != 1 {
				t.Fatalf("sessions: %+v", fleet.Sessions)
			}
			got := fleet.Sessions[threadA]
			if got.ID != threadA || got.Harness != "codex" || got.Total.Tokens != (core.Tokens{Input: 60, CacheRead: 40, Output: 10}) {
				t.Fatalf("Codex accounting changed: %+v", got)
			}
		})
	}
}
