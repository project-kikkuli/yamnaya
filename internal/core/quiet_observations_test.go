package core

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLegacyQuietAlertsClearWithoutReplayingTheirNotifications(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "ship the importer", "/repo/august")
	g.State, g.Evidence = GoalStuck, quietEvidence+"nothing moved"
	if err := w.core.Store.SaveGoal(g); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.core.RecordGoalEvent(g.ID, EventStuck, g.Evidence, ""); err != nil {
		t.Fatal(err)
	}
	notices := 0
	w.core.Notify = func(string, string) error { notices++; return nil }
	w.clock = w.clock.Add(time.Hour)
	w.supervise(t)
	if err := w.core.NotifyOwner(); err != nil {
		t.Fatal(err)
	}
	w.dispatch(t)
	got, _ := w.core.Store.Goal(g.ID)
	if got.State != GoalActive || notices != 0 || len(w.handedTo(m.Session)) != 0 {
		t.Fatalf("goal=%+v notifications=%d messages=%v", got, notices, w.handedTo(m.Session))
	}
}

func TestWorkerReportsAdvanceObservedMovementOnceEvenWithoutALiveWorker(t *testing.T) {
	w := newOrgWorld(t)
	g, _ := w.goal(t, "ship the importer", "/repo/august")
	w.clock = w.clock.Add(time.Hour)
	at := w.clock
	if _, _, err := w.core.RecordGoalEvent(g.ID, EventFinished, "assignment worker terminal report: importer tests passed", "report"); err != nil {
		t.Fatal(err)
	}
	w.supervise(t)
	w.clock = w.clock.Add(24 * time.Hour)
	w.supervise(t)
	got, _ := w.core.Store.Goal(g.ID)
	if !got.LastMovedAt.Equal(at) {
		t.Fatalf("report at %v, observed movement %v", at, got.LastMovedAt)
	}
}

func TestContactFailuresAndOldSnapshotsDescribeObservations(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	for _, r := range []RemoteBoard{
		{Err: errors.New("connection timed out")},
		{Err: errors.New("connection timed out"), At: now.Add(-time.Hour)},
		{At: now.Add(-time.Hour)},
	} {
		state := r.StateAt(now)
		if strings.Contains(state, "down") || strings.Contains(state, "unreachable") || strings.Contains(state, "serve is behind") {
			t.Fatalf("inferred host failure: %s", state)
		}
	}
}

func TestLegacyRelaySilenceChoresRetireWithoutNotifications(t *testing.T) {
	w := newOrgWorld(t)
	it, err := w.core.Store.addItem(Item{Kind: KindChore, DoLine: "Wake laptop", Recipient: Owner, Session: "ym", Question: "laptop has taken nothing", CreatedAt: w.clock})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.core.Store.db.Exec(`INSERT INTO ym_relay_stalls (dest,since,item,told) VALUES (?,?,?,?)`, "laptop", w.clock.UnixNano(), it.Key(), `[]`); err != nil {
		t.Fatal(err)
	}
	notified := 0
	w.core.Notify = func(string, string) error { notified++; return nil }
	if err := w.core.watchRelays(w.board(t)); err != nil {
		t.Fatal(err)
	}
	items, err := w.core.Store.Items(ItemFilter{States: []string{ItemOpen}})
	if err != nil || len(items) != 0 || notified != 0 {
		t.Fatalf("items=%v err=%v notifications=%d", items, err, notified)
	}
}

func TestLegacySyntheticMovementIsReplacedByAvailableEvidence(t *testing.T) {
	for _, ended := range []bool{false, true} {
		t.Run(map[bool]string{false: "active", true: "done"}[ended], func(t *testing.T) {
			w := newOrgWorld(t)
			g, m := w.goal(t, "ship the importer", "/repo/august")
			w.clock = w.clock.Add(time.Hour)
			report, _, err := w.core.RecordGoalEvent(g.ID, EventFinished, "worker report: importer handles CSV", "report")
			if err != nil {
				t.Fatal(err)
			}
			actual := report.Created
			// Keep the real event outside Recent to exercise the durable observation.
			for range feedRecent + 2 {
				if _, _, err := w.core.RecordGoalEvent(g.ID, EventNudge, "old quiet observation", ""); err != nil {
					t.Fatal(err)
				}
			}
			w.clock = w.clock.Add(time.Hour)
			g.LastMovedAt, g.ObservedAt = w.clock, time.Time{}
			if ended {
				g.State = GoalDone
				g.DoneAt = w.clock
			}
			if err := w.core.Store.SaveGoal(g); err != nil {
				t.Fatal(err)
			}
			w.clock = w.clock.Add(time.Hour)
			b := w.board(t)
			n, ok := b.Node(m.ID)
			if !ok || !n.Goal.LastMovedAt.Equal(actual) {
				t.Fatalf("display observation=%+v want %v", n.Goal, actual)
			}
			if !ended {
				w.supervise(t)
				stored, _ := w.core.Store.Goal(g.ID)
				if !stored.LastMovedAt.Equal(actual) {
					t.Fatalf("stored observation=%v want %v", stored.LastMovedAt, actual)
				}
			}
		})
	}
}

func TestObservedWorkerActivitySurvivesItsDisappearance(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "ship the importer", "/repo/august")
	w.spawn("worker", m.Session)
	w.clock = w.clock.Add(time.Hour)
	at := w.clock
	w.set("worker", func(s *Session) { s.Status = Busy; s.Doing = Action{Tool: "Read", Detail: "importer.go", At: at} })
	w.supervise(t)
	w.stop("worker")
	w.clock = w.clock.Add(time.Hour)
	w.supervise(t)
	stored, err := w.core.Store.Goal(g.ID)
	if err != nil || !stored.ObservedAt.Equal(at) {
		t.Fatalf("stored observation=%v err=%v want %v", stored.ObservedAt, err, at)
	}
	n, _ := w.board(t).Node(m.ID)
	if !n.Goal.LastMovedAt.Equal(at) {
		t.Fatalf("display observation=%v want %v", n.Goal.LastMovedAt, at)
	}
}

func TestOldGoalSchemaAddsAnUnseededObservationClock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ym.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(schema + strings.ReplaceAll(orgSchema, "\tlast_observed_at TEXT,\n", "")); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO ym_goals (ask,state,created_at,last_moved_at) VALUES ('research','active','2026-12-01T00:00:00Z','2026-12-03T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	goal, err := store.Goal("goal1")
	if err != nil || !goal.ObservedAt.IsZero() || goal.LastMovedAt.IsZero() {
		t.Fatalf("migration copied synthetic time: %+v err=%v", goal, err)
	}
}

func TestObservedEventClockKeepsFractionalSecondOrdering(t *testing.T) {
	w := newOrgWorld(t)
	g, _ := w.goal(t, "ship the importer", "/repo/august")
	w.clock = w.clock.Add(time.Hour).Truncate(time.Second)
	if _, _, err := w.core.RecordGoalEvent(g.ID, EventFinished, "first report", "first"); err != nil {
		t.Fatal(err)
	}
	w.clock = w.clock.Add(100 * time.Millisecond)
	if _, _, err := w.core.RecordGoalEvent(g.ID, EventFinished, "newer report", "second"); err != nil {
		t.Fatal(err)
	}
	feeds, err := w.core.Store.Feeds()
	if err != nil || !feeds[g.ID].ObservedAt.Equal(w.clock) {
		t.Fatalf("observed=%v want=%v err=%v", feeds[g.ID].ObservedAt, w.clock, err)
	}
}
