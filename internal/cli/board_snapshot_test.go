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
	spent := func(usd float64) core.Board {
		return core.Board{Fleet: core.Fleet{Ready: true, Today: core.Spend{USD: usd}}}
	}
	var snap boardSnapshot
	var last os.FileInfo
	for _, step := range []struct {
		name    string
		board   core.Board
		aged    bool
		written bool
	}{
		{"the first board", spent(1), false, true},
		{"the same board", spent(1), false, false},
		{"a board built before the meter's first scan", core.Board{}, false, false},
		{"a board whose spend moved", spent(2), false, true},
		{"the same board once its stamp ages", spent(2), true, true},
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
		if err := json.Unmarshal(raw, &j); err != nil || parseTS(j.At).IsZero() || j.Usage == nil || !j.Usage.Ready {
			t.Fatalf("%s: snapshot %.200s (%v), want a stamped board with ready usage", step.name, raw, err)
		}
	}
}
