package core

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/slot"
)

// claimSlot has session hold, or wait behind a holder for, the world's only slot until the returned func runs.
func (w *orgWorld) claimSlot(t *testing.T, session string, waiting bool) func() {
	t.Helper()
	pool := slot.Pool{Dir: t.TempDir(), Capacity: 1, Cores: 4}
	w.core.Slots = func() (slot.Pool, error) { return pool, nil }
	holder := session
	if waiting {
		holder = "someone-else"
	}
	release, _, err := pool.Acquire(context.Background(), slot.Claim{PID: os.Getpid(), Session: holder}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !waiting {
		return release
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	queued := make(chan struct{})
	go func() {
		defer close(done)
		pool.Acquire(ctx, slot.Claim{PID: os.Getpid(), Session: session}, func() { close(queued) })
	}()
	<-queued
	stop := func() {
		cancel()
		<-done
		release()
	}
	t.Cleanup(func() { cancel(); <-done; release() })
	return stop
}

func TestQuietObservationDoesNotFlagWaitingOrIdleWork(t *testing.T) {
	for _, tc := range []struct {
		name      string
		arrange   func(t *testing.T, w *orgWorld, g Goal, m Manager)
		cycle     func(t *testing.T, w *orgWorld, g Goal, m Manager)
		wantStuck bool
	}{
		{name: "nothing in flight"},
		{name: "a wake set", arrange: func(t *testing.T, w *orgWorld, g Goal, m Manager) {
			if _, err := w.core.SetWake(m.Session, w.clock.Add(24*time.Hour), "the hold"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "an ask with a chief", arrange: func(t *testing.T, w *orgWorld, g Goal, m Manager) {
			w.chief(t, "boss", m.ID)
			w.ask(t, m.Session, "may I cut scope?")
		}},
		{name: "an ask with the owner", arrange: func(t *testing.T, w *orgWorld, g Goal, m Manager) {
			w.ask(t, m.Session, "may I merge in august?")
		}},
		{name: "an agent waiting for a slot", arrange: func(t *testing.T, w *orgWorld, g Goal, m Manager) {
			w.claimSlot(t, "agent", true)
		}},
		{name: "pull request news", cycle: func(t *testing.T, w *orgWorld, g Goal, m Manager) {
			if _, _, err := w.core.RecordGoalEvent(g.ID, EventCIGreen, "CI passed", ""); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the manager's goal update", cycle: func(t *testing.T, w *orgWorld, g Goal, m Manager) {
			if _, err := w.core.UpdateGoal(m.Session, "landed the first half"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOrgWorld(t)
			g, m := w.goal(t, "ship the importer", "/repo/august")
			w.spawn("agent", m.Session)
			if tc.arrange != nil {
				tc.arrange(t, w, g, m)
			}
			for range 6 {
				w.clock = w.clock.Add(QuietAfter + time.Minute)
				if tc.cycle != nil {
					tc.cycle(t, w, g, m)
				}
				w.supervise(t)
			}
			got, _ := w.core.Store.Goal(g.ID)
			if (got.State == GoalStuck) != tc.wantStuck {
				t.Fatalf("goal %s (%s), want stuck %v", got.State, got.Evidence, tc.wantStuck)
			}
		})
	}
}

func TestAWaitForASlotIsWorkInFlightAndNotAHang(t *testing.T) {
	for _, waiting := range []bool{false, true} {
		name := "holding"
		if waiting {
			name = "waiting"
		}
		t.Run(name, func(t *testing.T) {
			w := newOrgWorld(t)
			g, m := w.goal(t, "ship the importer", "/repo/august")
			w.spawn("agent", m.Session)
			w.clock = w.clock.Add(time.Hour)
			w.set("agent", func(s *Session) {
				s.Status, s.Since = Busy, w.clock.Add(-40*time.Minute)
				s.Doing = Action{Tool: "Bash", Detail: "ym slot -- go test ./...", At: w.clock.Add(-40 * time.Minute)}
			})
			w.set(m.Session, func(s *Session) { s.ResultAt, s.Result = w.clock.Add(-time.Minute), "Waiting on the agent." })
			release := w.claimSlot(t, "agent", waiting)
			w.loop(t, 2)
			kinds := w.kinds(t, g.ID)
			if slices.Contains(kinds, EventAgentHung) || slices.Contains(kinds, EventNudge) {
				t.Fatalf("events %q: a slot wait is neither hung nor nothing in flight", kinds)
			}
			release()
			w.loop(t, 1)
			if kinds := w.kinds(t, g.ID); slices.Contains(kinds, EventAgentHung) {
				t.Fatalf("events %q: the agent gets time to act once its slot ends", kinds)
			}
			w.clock = w.clock.Add(HungAfter + time.Minute)
			w.loop(t, 1)
			if kinds := w.kinds(t, g.ID); slices.Contains(kinds, EventAgentHung) {
				t.Fatalf("events %q: silence long after the slot ended must stay passive", kinds)
			}
		})
	}
}

func TestAUsageLimitIsItsOwnState(t *testing.T) {
	const line = "You've hit your weekly limit · resets Nov 5, 3am (UTC)"
	stop := func(w *orgWorld, id string) {
		w.set(id, func(s *Session) { s.Status, s.QuotaAt, s.Result, s.ResultAt = Idle, w.clock, line, w.clock })
	}
	countKind := func(t *testing.T, w *orgWorld, g Goal, kind string) int {
		t.Helper()
		n := 0
		for _, k := range w.kinds(t, g.ID) {
			if k == kind {
				n++
			}
		}
		return n
	}
	t.Run("an agent wakes its manager once and hears nothing", func(t *testing.T) {
		w := newOrgWorld(t)
		g, m := w.goal(t, "ship the importer", "/repo/august")
		w.spawn("agent", m.Session)
		stop(w, "agent")
		w.loop(t, 3)
		w.dispatch(t)
		if n := countKind(t, w, g, EventAgentLimited); n != 1 {
			t.Fatalf("%d limit events, want 1: %q", n, w.kinds(t, g.ID))
		}
		if n := countKind(t, w, g, EventFinished) + countKind(t, w, g, EventIdleAgain); n != 0 {
			t.Fatalf("the limit line was recorded as a reply: %q", w.kinds(t, g.ID))
		}
		var wakes []string
		for _, text := range w.handedTo(m.Session) {
			if strings.Contains(text, EventAgentLimited) {
				wakes = append(wakes, text)
			}
		}
		if len(wakes) != 1 || !strings.Contains(wakes[0], "resets Nov 5") {
			t.Fatalf("manager heard %q, want one wake saying when it resets", wakes)
		}
		if err := w.core.tell(w.board(t), "agent", "ym: keep going", false); err != nil {
			t.Fatal(err)
		}
		w.loop(t, 1)
		if got := w.handedTo("agent"); len(got) != 0 {
			t.Fatalf("typed into a stopped session: %q", got)
		}
	})
	t.Run("a stopped goal gets no flag and no notification", func(t *testing.T) {
		w := newOrgWorld(t)
		var shown []string
		w.core.Notify = func(title, body string) error { shown = append(shown, title); return nil }
		g, m := w.goal(t, "ship the importer", "/repo/august")
		w.spawn("agent", m.Session)
		w.clock = w.clock.Add(time.Hour)
		stop(w, m.Session)
		stop(w, "agent")
		for range 5 {
			w.clock = w.clock.Add(limitHold / 5)
			w.clock = w.clock.Add(-time.Minute)
			w.loop(t, 1)
		}
		got, _ := w.core.Store.Goal(g.ID)
		if got.State == GoalStuck || len(shown) != 0 {
			t.Fatalf("goal %s, owner shown %q: a limit is not stuck", got.State, shown)
		}
	})
	t.Run("a stopped manager is held until its limit resets", func(t *testing.T) {
		w := newOrgWorld(t)
		g, m := w.goal(t, "ship the importer", "/repo/august")
		w.clock = w.clock.Add(time.Hour)
		stop(w, m.Session)
		for range 4 {
			w.clock = w.clock.Add(limitHold/4 - time.Minute)
			w.loop(t, 1)
			w.dispatch(t)
		}
		if got := w.handedTo(m.Session); len(got) != 0 {
			t.Fatalf("typed into a stopped manager: %q", got)
		}
		w.clock = time.Date(2026, 11, 5, 3, 5, 0, 0, time.UTC)
		w.set(m.Session, func(s *Session) { s.ResultAt = w.clock.Add(-time.Minute) })
		w.loop(t, 1)
		w.dispatch(t)
		if got := w.handedTo(m.Session); len(got) != 0 {
			t.Fatalf("after its limit reset the manager heard %q; a stop that is over needs no action", got)
		}
		if n := countKind(t, w, g, EventStuck); n != 0 {
			t.Fatalf("%d stuck events", n)
		}
	})
	t.Run("what was queued during a long stop is typed after it", func(t *testing.T) {
		for _, c := range []struct {
			name      string
			stopped   time.Duration
			age       time.Duration
			wantTyped bool
		}{
			{"still stopped", -time.Minute, 30 * time.Minute, false},
			{"queued during a stop that has ended", -time.Minute, 2 * time.Hour, true},
			{"queued before the stop and now stale", time.Minute, 2 * time.Hour, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				w := newWorld(t)
				w.run(20, 1, "/dev/t2", "claude", "s", Idle)
				w.tmux.ttys["/dev/t2"] = "%2"
				w.tmux.screens["%2"] = "> "
				stoppedAt := time.Now().Add(c.stopped)
				w.set("s", func(s *Session) { s.QuotaAt = stoppedAt })
				if _, err := w.core.Store.AddMessage("s", "carry on", MsgPending); err != nil {
					t.Fatal(err)
				}
				at := time.Now().Add(c.age)
				w.core.Now = func() time.Time { return at }
				if _, err := w.core.Redeliver(w.board(t)); err != nil {
					t.Fatal(err)
				}
				if got := len(w.tmux.typed) == 1; got != c.wantTyped {
					t.Fatalf("typed %q, want typed %v", w.tmux.typed, c.wantTyped)
				}
			})
		}
	})
	t.Run("a reset nobody can read holds an hour, a full window until it resets", func(t *testing.T) {
		now := time.Date(2026, 11, 3, 18, 0, 0, 0, time.UTC)
		c := &Core{Now: func() time.Time { return now }}
		s := Live{Session: Session{Harness: "claude", Account: "acct", QuotaAt: now.Add(-2 * time.Hour)}}
		window := Limit{Harness: "claude", Account: "acct", Name: "7d", Used: 100, ResetsAt: now.Add(time.Hour), Seen: s.QuotaAt.Add(-12 * time.Hour)}
		said := func(line string) Live {
			return Live{Session: Session{QuotaAt: s.QuotaAt, Facts: Facts{Result: line, ResultAt: s.QuotaAt}}}
		}
		for _, tc := range []struct {
			name   string
			s      Live
			limits []Limit
			want   bool
		}{
			{"no stop", Live{}, []Limit{window}, false},
			{"just stopped, no window read yet", Live{Session: Session{QuotaAt: now.Add(-time.Minute)}}, nil, true},
			{"past the hold with no window", s, nil, false},
			{"past the hold with a full window", s, []Limit{window}, true},
			{"another account's window", Live{Session: Session{Harness: "claude", Account: "other", QuotaAt: s.QuotaAt}}, []Limit{window}, false},
			{"its line names a later day", said("You've hit your weekly limit · resets Nov 5, 3am (UTC)"), nil, true},
			{"its line names a later hour", said("You've hit your session limit · resets 9:20pm (UTC)"), nil, true},
			{"its line names a reset already past", said("You've hit your session limit · resets 5pm (UTC)"), nil, false},
			{"its line names a reset inside the hold", Live{Session: Session{QuotaAt: now.Add(-30 * time.Minute), Facts: Facts{Result: "You've hit your session limit · resets 5:40pm (UTC)", ResultAt: now.Add(-30 * time.Minute)}}}, nil, false},
			{"an earlier reply is not its line", Live{Session: Session{QuotaAt: s.QuotaAt, Facts: Facts{Result: "resets Nov 5, 3am (UTC)", ResultAt: s.QuotaAt.Add(-time.Minute)}}}, nil, false},
		} {
			if got := c.limited(Board{Fleet: Fleet{Limits: tc.limits}}, tc.s); got != tc.want {
				t.Errorf("%s: limited = %v, want %v", tc.name, got, tc.want)
			}
		}
		if busy := (Live{Session: Session{Status: Busy, QuotaAt: now.Add(-time.Hour)}}); busy.Hung(now, time.Time{}) {
			t.Error("a session a limit stopped is not hung")
		}
	})
}

func TestElapsedRelaySilenceLeavesCommandsQueuedWithoutWakingAnyone(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "ship the importer", "/repo/august")
	var notified int
	w.core.Notify = func(string, string) error { notified++; return nil }
	if err := w.core.Relay("laptop", RelayYM, relayYM{Args: []string{"goal", "send", "--relayed", "mgr51", "hello"}, Requester: m.Session}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		w.clock = w.clock.Add(24 * time.Hour)
		w.loop(t, 1)
		w.dispatch(t)
	}
	if got := w.handedTo(m.Session); len(got) != 0 {
		t.Fatalf("relay silence woke manager: %q", got)
	}
	if notified != 0 {
		t.Fatalf("relay silence notified owner %d times", notified)
	}
	pending, err := w.core.Store.PendingRelays()
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	if kinds := w.kinds(t, g.ID); slices.Contains(kinds, EventRelayStalled) {
		t.Fatalf("silence created relay outage: %v", kinds)
	}
}
