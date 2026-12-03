package core

import (
	"strings"
	"testing"
	"time"
)

func TestASignedOutLoginGetsOneOwnerChoreThatClosesOnceItIsSignedIn(t *testing.T) {
	w := newOrgWorld(t)
	var shown []string
	w.core.Notify = func(title, body string) error { shown = append(shown, title+" | "+body); return nil }
	out, known := true, true
	w.core.SignedOut = func(harness, profile string) (bool, bool) {
		return out && profile == "claude-work", known
	}
	g, m := w.goal(t, "ship the importer", "/repo/august")
	_, m2 := w.goal(t, "fix the exporter", "/repo/august")
	for _, id := range []string{m.Session, m2.Session} {
		w.set(id, func(s *Session) { s.Status, s.Profile = Idle, "claude-work" })
	}
	chores := func() []Item {
		items, err := w.core.Store.Items(ItemFilter{States: []string{ItemOpen}})
		if err != nil {
			t.Fatal(err)
		}
		var got []Item
		for _, it := range items {
			if it.Recipient == Owner && it.Kind == KindChore && strings.Contains(it.Rec, "ym profiles login claude claude-work") {
				got = append(got, it)
			}
		}
		return got
	}
	for range 3 {
		w.supervise(t)
	}
	if got := chores(); len(got) != 1 || !strings.Contains(got[0].Question, "claude/claude-work") {
		t.Fatalf("owner chores %+v, want one for the login however many sessions run on it", got)
	}
	if len(shown) != 1 || !strings.Contains(shown[0], "ym profiles login claude claude-work") {
		t.Fatalf("notified %q, want once with the login command", shown)
	}

	for range 2 {
		w.clock = w.clock.Add(QuietAfter + time.Minute)
		w.supervise(t)
	}
	got, _ := w.core.Store.Goal(g.ID)
	if got.State != GoalActive || got.Evidence != "" || len(chores()) != 1 || len(shown) != 1 {
		t.Fatalf("goal %s (%q), want active with one concrete login chore and no silence escalation", got.State, got.Evidence)
	}

	known = false
	w.supervise(t)
	if got := chores(); len(got) != 1 {
		t.Fatalf("owner chores %+v, want the chore kept while the status is unknown", got)
	}
	out, known = false, true
	w.supervise(t)
	if got := chores(); len(got) != 0 {
		t.Fatalf("owner chores %+v, want none once the login is signed in", got)
	}
	out = true
	w.supervise(t)
	if got := chores(); len(got) != 1 || len(shown) != 2 {
		t.Fatalf("owner chores %+v, notified %q, want a new chore and notification for a new sign-out", got, shown)
	}
}

func TestASendFromAnAgentSessionSaysItWaitsInsteadOfClaimingDelivery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		owner bool
		want  string
	}{
		{"owner", true, "sent"},
		{"from an agent session", false, "not typed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "ship the importer", "/repo/august")
			said, err := w.core.Steer(w.board(t), []string{m.ID}, false, tc.owner, "what are you doing?")
			if err != nil || len(said) != 1 || !strings.Contains(said[0], tc.want) {
				t.Fatalf("said %q (%v), want one line saying %q", said, err, tc.want)
			}
		})
	}
}
