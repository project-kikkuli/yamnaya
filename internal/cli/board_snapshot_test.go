package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

type readyMeter struct{}

func (readyMeter) Fleet(time.Time) core.Fleet { return core.Fleet{Ready: true} }

func TestBoardSnapshotIsRewrittenOnlyWhenWhatItSaysChanges(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("YAMNAYA_STATE_DIR", dir)
	t.Setenv("YAMNAYA_NO_SERVE", "1")
	c, err := Wire(filepath.Join(dir, "ym.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Store.Close()
	c.Meter = readyMeter{}
	spent := func(usd float64, observed time.Time) core.Board {
		return core.Board{Fleet: core.Fleet{Ready: true, Read: true, At: observed, Today: core.Spend{USD: usd}}}
	}
	first := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	later := first.Add(5 * time.Second)
	var snap boardSnapshot
	var last os.FileInfo
	for _, step := range []struct {
		name    string
		board   core.Board
		aged    bool
		written bool
		usage   bool
	}{
		{"the first board", spent(1, first), false, true, true},
		{"the same board", spent(1, first), false, false, true},
		{"the same board from a later scan", spent(1, later), false, false, true},
		{"a board built before the meter's first scan", core.Board{}, false, false, true},
		{"a board whose spend moved", spent(2, later), false, true, true},
		{"the same board once its stamp ages", spent(2, later), true, true, true},
		{"a board after the meter's first scan failed", core.Board{Fleet: core.Fleet{Read: true}}, false, true, false},
	} {
		if step.aged {
			snap.at = snap.at.Add(-core.SnapshotLate)
		}
		if err := snap.write(c, dir, step.board); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		info, err := os.Stat(snapshotPath(dir))
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if written := last == nil || !os.SameFile(last, info); written != step.written {
			t.Fatalf("%s: written %t, want %t", step.name, written, step.written)
		}
		last = info
		raw, _ := os.ReadFile(snapshotPath(dir))
		var j boardJSON
		if err := json.Unmarshal(raw, &j); err != nil || parseTS(j.At).IsZero() || (j.Usage != nil && j.Usage.Ready && !j.Usage.Observed.IsZero()) != step.usage {
			t.Fatalf("%s: snapshot %.200s (%v), want a stamped board, ready observed usage %t", step.name, raw, err, step.usage)
		}
	}
}
