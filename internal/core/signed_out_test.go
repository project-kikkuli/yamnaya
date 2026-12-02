package core

import (
	"strings"
	"testing"
	"time"
)

func TestASignedOutManagerReachesTheOwnerAtOnceWithTheLoginCommand(t *testing.T) {
	w := newOrgWorld(t)
	var shown []string
	w.core.Notify = func(title, body string) error { shown = append(shown, title+" | "+body); return nil }
	g, m := w.goal(t, "ship the importer", "/repo/august")
	w.set(m.Session, func(s *Session) {
		s.Status, s.Profile, s.SignedOutAt = Idle, "claude-work", w.clock
		s.Result = "Login expired · Please run /login"
	})
	for range 3 {
		w.supervise(t)
	}
	items, err := w.core.Store.Items(ItemFilter{States: []string{ItemOpen}})
	if err != nil {
		t.Fatal(err)
	}
	var chores []Item
	for _, it := range items {
		if it.Recipient == Owner && it.Kind == KindChore && strings.Contains(it.Rec, "ym profiles login claude claude-work") {
			chores = append(chores, it)
		}
	}
	if len(chores) != 1 || !strings.Contains(chores[0].Question, "claude/claude-work") {
		t.Fatalf("owner chores %+v, want one naming claude/claude-work and its login command", chores)
	}
	if len(shown) != 1 || !strings.Contains(shown[0], "ym profiles login claude claude-work") {
		t.Fatalf("notified %q, want once with the login command", shown)
	}

	for range 2 {
		w.clock = w.clock.Add(QuietAfter + time.Minute)
		w.supervise(t)
	}
	got, _ := w.core.Store.Goal(g.ID)
	if got.State != GoalStuck || !strings.Contains(got.Evidence, "manager pane shows a login prompt") {
		t.Fatalf("goal %s (%q), want stuck on the login prompt", got.State, got.Evidence)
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
