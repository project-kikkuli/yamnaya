package core

import (
	"strings"
	"testing"
)

func TestAManagerHearsOnceThatItsAgentStopped(t *testing.T) {
	for _, c := range []struct {
		name   string
		state  string
		killed bool
		want   string
	}{
		{"killed by a signal", "sig9", false, "was killed by signal 9"},
		{"exited", "exited 1", false, "exited with status 1"},
		{"still running", "running", false, ""},
		{"landed", "landed", false, ""},
		{"ended with ym kill", "sig15", true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "make the importer handle CSV", "/repo/august")
			w.spawn("agent", m.Session)
			w.stop("agent")
			if c.killed {
				if err := w.core.Store.RecordKill("agent", w.clock); err != nil {
					t.Fatal(err)
				}
			}
			w.launches.launched = []Launched{
				{Key: "august-wt-csv", Harness: "claude", Session: "agent", State: c.state, Path: "/repo/august-wt-csv"},
				{Key: m.ID, Harness: "claude", Session: m.Session, State: c.state, Path: "/repo/august-wt-mgr"},
			}
			w.loop(t, 3)
			var got []string
			for _, text := range w.handedTo(m.Session) {
				if strings.Contains(text, "stopped: its process") {
					got = append(got, text)
				}
			}
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("manager heard %q", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], c.want) || !strings.Contains(got[0], "ym revive august-wt-csv") {
				t.Fatalf("manager heard %q, want one notice that says %q", got, c.want)
			}
		})
	}
}

func TestAStoppedAgentReachesItsChiefAndTheFeedButNotTheOwnersUnread(t *testing.T) {
	w := newOrgWorld(t)
	_, m := w.goal(t, "make the importer handle CSV", "/repo/august")
	chief := w.chief(t, "platform", m.ID)
	w.spawn("agent", m.Session)
	w.stop("agent")
	w.launches.launched = []Launched{{Key: "august-wt-csv", Harness: "claude", Session: "agent", State: "sig9", Path: "/repo/august-wt-csv"}}
	w.loop(t, 3)
	w.clock = w.clock.Add(deathGrace)
	w.loop(t, 1)
	if got := wakes(w.handedTo(chief.Session)); len(got) != 1 || !strings.Contains(got[0], EventAgentStopped) || !strings.Contains(got[0], "agent agent") || !strings.Contains(got[0], "Yamnaya supervisor action ") {
		t.Fatalf("chief heard %q, want one batch with the agent that stayed down", got)
	}
	n, _ := w.board(t).Node(m.ID)
	stops := 0
	quietStuck := false
	for _, event := range n.Feed.Recent {
		if event.Kind == EventAgentStopped {
			stops++
			if event.OwnerNews() {
				t.Fatal("agent stop counted as owner news")
			}
		}
		if event.Kind == EventStuck && strings.HasPrefix(event.Payload, quietEvidence) {
			quietStuck = true
		}
	}
	if stops != 1 || quietStuck || n.Feed.Unread != 0 {
		t.Fatalf("feed %v unread %d, want one actionable stop without silence-based owner news", kinds(n.Feed.Recent), n.Feed.Unread)
	}
}
