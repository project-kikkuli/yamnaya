package core

import (
	"errors"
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
