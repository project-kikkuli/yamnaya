package core

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestConfirmedDeliveryAndExplicitAcknowledgementHaveSeparateClocks(t *testing.T) {
	w := newOrgWorld(t)
	_, m := w.goal(t, "repair importer", "/repo/august")
	calls := 0
	w.core.BackgroundSend = func(Live, string) error { calls++; return nil }
	if err := w.core.RequestDirective(m.Session, "Repair parser"); err != nil {
		t.Fatal(err)
	}
	delivered := w.clock
	w.dispatch(t)
	actions, err := w.core.Store.Activations()
	if err != nil || len(actions) != 1 {
		t.Fatalf("actions=%v err=%v", actions, err)
	}
	a := actions[0]
	if a.State != "sent" || !a.DeliveredAt.Equal(delivered) || !a.AcknowledgedAt.IsZero() || a.Attention != 0 {
		t.Fatalf("delivery invented an acknowledgement or failure: %+v", a)
	}
	w.clock = w.clock.Add(time.Hour)
	w.set(m.Session, func(s *Session) { s.Status = Idle; s.ResultAt = w.clock; s.Result = "Still working" })
	w.dispatch(t)
	if calls != 1 {
		t.Fatalf("unacknowledged delivery replayed %d times", calls)
	}
	acknowledged := w.clock
	if err := w.core.AcceptAction(a.ID, m.Session); err != nil {
		t.Fatal(err)
	}
	w.clock = w.clock.Add(time.Minute)
	if err := w.core.AcceptAction(a.ID, m.Session); err != nil {
		t.Fatal(err)
	}
	node, _ := w.board(t).Node(m.ID)
	if !node.WakeDeliveredAt.Equal(delivered) || !node.WakeAcknowledgedAt.Equal(acknowledged) {
		t.Fatalf("node receipt clocks: %+v", node)
	}
	items, err := w.core.Store.Items(ItemFilter{States: []string{ItemOpen}})
	if err != nil || len(items) != 0 {
		t.Fatalf("delivery created owner work: %v %v", items, err)
	}
}

func TestUnknownDeliveryDoesNotReplayOrStarveDifferentActualWork(t *testing.T) {
	for _, state := range []string{"uncertain", "claimed", "sent", "blocked"} {
		t.Run(state, func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "repair importer", "/repo/august")
			if err := w.core.RequestDirective(m.Session, "First actual request"); err != nil {
				t.Fatal(err)
			}
			actions, _ := w.core.Store.Activations()
			original := actions[0]
			if _, err := w.core.Store.db.Exec(`UPDATE ym_activations SET state=?,attempt=1,target_session=?,dispatched=?,error=? WHERE id=?`, state, m.Session, stamp(w.clock), "receipt unavailable", original.ID); err != nil {
				t.Fatal(err)
			}
			calls := 0
			w.core.BackgroundSend = func(_ Live, text string) error {
				calls++
				if strings.Contains(text, "First actual request") {
					t.Fatal("earlier effects replayed")
				}
				return nil
			}
			w.clock = w.clock.Add(2 * time.Minute)
			for range 3 {
				w.dispatch(t)
			}
			if calls != 0 {
				t.Fatalf("polling resent unknown work: %d", calls)
			}
			if err := w.core.RequestDirective(m.Session, "Different actual report needs review"); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				w.dispatch(t)
			}
			if calls != 1 {
				t.Fatalf("new work starved or duplicated: %d", calls)
			}
			actions, _ = w.core.Store.Activations()
			for _, a := range actions {
				if a.ID == original.ID && a.Attempt != 1 {
					t.Fatalf("original attempt changed: %+v", a)
				}
			}
		})
	}
}

func TestTransportFailureReachesTheResponsibleManagerOnceWithoutOwnerChores(t *testing.T) {
	w := newOrgWorld(t)
	_, m := w.goal(t, "repair importer", "/repo/august")
	chief := w.chief(t, "platform", m.ID)
	w.core.BackgroundSend = func(s Live, _ string) error {
		if s.Key() == m.Session {
			return errors.New("native socket refused connection")
		}
		return nil
	}
	if err := w.core.RequestDirective(m.Session, "Repair parser"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		w.dispatch(t)
	}
	events, err := w.core.Store.GoalEvents(chief.ID)
	count := 0
	for _, e := range events {
		if e.Kind == EventDeliveryFailed {
			count++
		}
	}
	if err != nil || count != 1 {
		t.Fatalf("failure events=%v err=%v", events, err)
	}
	w.loop(t, 2)
	actions, _ := w.core.Store.Activations()
	if len(actions) != 2 {
		t.Fatalf("actual failure did not produce one manager action: %+v", actions)
	}
	items, err := w.core.Store.Items(ItemFilter{States: []string{ItemOpen}})
	if err != nil || len(items) != 0 {
		t.Fatalf("transport created owner chore: %v %v", items, err)
	}
}

func TestEndedGoalRetiresOldControlAndItsGenericRecoveryChore(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "repair importer", "/repo/august")
	if err := w.core.RequestDirective(m.Session, "Repair parser"); err != nil {
		t.Fatal(err)
	}
	actions, _ := w.core.Store.Activations()
	item, err := w.core.Store.addItem(Item{Kind: KindChore, Session: "ym", Recipient: Owner, DoLine: "Recover supervisor control", Question: "Internal native receipt unavailable", CreatedAt: w.clock})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.core.Store.db.Exec(`UPDATE ym_activations SET state='uncertain',attempt=1,target_session=?,attention=? WHERE id=?`, m.Session, item.Seq, actions[0].ID); err != nil {
		t.Fatal(err)
	}
	g.State = GoalKilled
	g.DoneAt = w.clock
	if err = w.core.Store.SaveGoal(g); err != nil {
		t.Fatal(err)
	}
	calls := 0
	w.core.BackgroundSend = func(Live, string) error { calls++; return nil }
	w.dispatch(t)
	actions, _ = w.core.Store.Activations()
	closed, err := w.core.Store.Item(item.Key())
	if calls != 0 || actions[0].State != "superseded" || err != nil || closed.State != ItemDismissed {
		t.Fatalf("obsolete work retained: %+v item=%+v calls=%d err=%v", actions, closed, calls, err)
	}
}

func TestActualWakeIncludesBoundedQuietWorkerEvidenceWithoutCreatingTurns(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "repair importer", "/repo/august")
	old := w.clock
	for n := range 8 {
		id := fmt.Sprintf("worker%d", n)
		w.spawn(id, m.Session)
		w.set(id, func(s *Session) {
			s.Status = Busy
			s.Doing = Action{Tool: "Read", Detail: "parser.go", At: old}
			s.Result = "Inspected parser"
			s.ResultAt = old
		})
	}
	calls := 0
	var payload string
	w.core.BackgroundSend = func(_ Live, text string) error { calls++; payload = text; return nil }
	w.clock = w.clock.Add(time.Hour)
	if err := w.core.RequestDirective(m.Session, "Acknowledge initial request"); err != nil {
		t.Fatal(err)
	}
	w.dispatch(t)
	actions, _ := w.core.Store.Activations()
	if err := w.core.AcceptAction(actions[0].ID, m.Session); err != nil {
		t.Fatal(err)
	}
	calls = 0
	for n := range 8 {
		w.clock = w.clock.Add(time.Minute)
		if _, _, err := w.core.RecordGoalEvent(g.ID, EventUpdate, fmt.Sprintf("quiet progress %d", n), ""); err != nil {
			t.Fatal(err)
		}
	}
	w.dispatch(t)
	if calls != 0 {
		t.Fatal("quiet context created a model turn")
	}
	if err := w.core.RequestDirective(m.Session, "Review the actual new worker report"); err != nil {
		t.Fatal(err)
	}
	w.dispatch(t)
	if calls != 1 || !strings.Contains(payload, "Quiet workers (3 of 8 shown;") || !strings.Contains(payload, "Inspected parser") || !strings.Contains(payload, old.UTC().Format(time.RFC3339)) {
		t.Fatalf("quiet worker absent: calls=%d payload=%s", calls, payload)
	}
	if strings.Count(payload, "quiet progress") != 5 || strings.Count(payload, "last result ") != 3 {
		t.Fatalf("quiet context not capped: %s", payload)
	}
}

func TestReceiverAcknowledgementDuringSendKeepsDeliveryEvidence(t *testing.T) {
	w := newOrgWorld(t)
	_, m := w.goal(t, "repair importer", "/repo/august")
	if err := w.core.RequestDirective(m.Session, "Repair parser"); err != nil {
		t.Fatal(err)
	}
	actions, _ := w.core.Store.Activations()
	id := actions[0].ID
	ack := w.clock
	w.core.BackgroundSend = func(Live, string) error {
		if err := w.core.AcceptAction(id, m.Session); err != nil {
			return err
		}
		w.clock = w.clock.Add(time.Second)
		return nil
	}
	w.dispatch(t)
	actions, _ = w.core.Store.Activations()
	if !actions[0].AcknowledgedAt.Equal(ack) || !actions[0].DeliveredAt.Equal(w.clock) || actions[0].State != "sent" {
		t.Fatalf("receipt race lost facts: %+v", actions[0])
	}
}

func TestConfirmedDeliveryIsNotReissuedWhenTheManagerMoves(t *testing.T) {
	for _, target := range []string{"new-local-session", "box/new-remote-session"} {
		t.Run(target, func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "repair importer", "/repo/august")
			sends := 0
			w.core.BackgroundSend = func(Live, string) error { sends++; return nil }
			if err := w.core.RequestDirective(m.Session, "Repair parser"); err != nil {
				t.Fatal(err)
			}
			w.dispatch(t)
			m.Session = target
			if err := w.core.Store.SaveManager(m); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				w.dispatch(t)
			}
			actions, _ := w.core.Store.Activations()
			relays, err := w.core.Store.PendingRelays()
			if err != nil || sends != 1 || len(actions) != 1 || actions[0].Attempt != 1 || actions[0].State != "sent" {
				t.Fatalf("moved work replayed: actions=%+v sends=%d err=%v", actions, sends, err)
			}
			for _, relay := range relays {
				if relay.Kind == RelayAction {
					t.Fatalf("confirmed action reissued remotely: %+v", relay)
				}
			}
		})
	}
}
