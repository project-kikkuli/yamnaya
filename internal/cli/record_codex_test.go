package cli

import (
	"os"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/launch"
)

func TestRepeatedCodexLookupsHoldNoMoreFiles(t *testing.T) {
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skip("no /proc")
	}
	db, _ := fakeCodex(t)
	if _, err := db.Exec(`INSERT INTO threads (id, rollout_path, created_at, updated_at, cwd) VALUES ('019a0000-0000-7000-8000-000000000009', '', 1, 1, '/x')`); err != nil {
		t.Fatal(err)
	}
	open := func() int {
		fds, _ := os.ReadDir("/proc/self/fd")
		return len(fds)
	}
	for _, rec := range []launch.Record{
		{Harness: "codex", Session: "019a0000-0000-7000-8000-000000000009"},
		{Harness: "codex", Session: "019a0000-0000-7000-8000-000000000009", ConfigRoot: os.Getenv("CODEX_HOME"), Profile: "work"},
	} {
		transcript(rec)
		before := open()
		for range 50 {
			transcript(rec)
			conversation(rec)
		}
		if after := open(); after > before {
			t.Fatalf("config root %q: %d open files grew to %d", rec.ConfigRoot, before, after)
		}
	}
}
