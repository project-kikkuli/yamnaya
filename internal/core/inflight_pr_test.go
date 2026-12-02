package core

import (
	"testing"
	"time"
)

func TestAPullRequestYmNeverReadsHoldsAGoalInFlightOnlyWhileItIsNew(t *testing.T) {
	const url = "https://github.com/me/app/pull/7"
	for _, c := range []struct {
		name     string
		quiet    time.Duration
		status   *PRStatus
		inFlight bool
	}{
		{"just opened, not read yet", time.Minute, nil, true},
		{"never read long after it opened", 2 * PRSlowest, nil, false},
		{"read with CI still running", 2 * PRSlowest, &PRStatus{State: "OPEN", Pending: 1}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "ship the importer", "/repo/august")
			w.spawn("agent", m.Session)
			w.set("agent", func(s *Session) {
				s.Status, s.Since, s.PRs = Idle, w.clock.Add(-c.quiet), []PR{{URL: url, Repo: "me/app", Number: 7}}
			})
			if c.status != nil {
				if err := w.core.Store.SavePRStatus(url, *c.status); err != nil {
					t.Fatal(err)
				}
			}
			b := w.board(t)
			if got := w.core.inFlight(b, b.Org, m); got != c.inFlight {
				t.Fatalf("in flight %v, want %v", got, c.inFlight)
			}
		})
	}
}
