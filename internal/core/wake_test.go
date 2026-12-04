package core

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/proc"
)

func (w *orgWorld) loop(t *testing.T, n int) {
	t.Helper()
	for range n {
		if err := w.core.Loop(w.board(t)); err != nil {
			t.Fatal(err)
		}
	}
}

func (w *orgWorld) pr(t *testing.T, session, url string, st PRStatus) {
	t.Helper()
	w.set(session, func(s *Session) {
		if !slices.ContainsFunc(s.PRs, func(p PR) bool { return p.URL == url }) {
			s.PRs = append(s.PRs, PR{URL: url, Repo: "acme/august"})
		}
	})
	st.Fetched = w.clock
	if err := w.core.Store.SavePRStatus(url, st); err != nil {
		t.Fatal(err)
	}
}

func kinds(events []GoalEvent) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

func wakes(texts []string) []string {
	var out []string
	for _, t := range texts {
		if strings.Contains(t, "ym: goal ") || strings.Contains(t, "changes under you") || strings.HasPrefix(t, "Yamnaya supervisor action ") {
			out = append(out, t)
		}
	}
	return out
}

func TestActionableAgentReportsAreDurableAcrossRestartsWhileStatusStaysReadable(t *testing.T) {
	w := newOrgWorld(t)
	path := filepath.Join(t.TempDir(), "ym.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	w.core.Store = st
	t.Cleanup(func() { w.core.Store.Close() })
	g, m := w.goal(t, "make the importer handle CSV", "/repo/august")
	w.spawn("agent", m.Session)
	w.set("agent", func(s *Session) { s.Result, s.ResultAt = "Parser done, PR is up.", w.clock })
	url := "https://github.com/acme/august/pull/7"
	w.pr(t, "agent", url, PRStatus{State: "OPEN", Title: "CSV importer", Passed: 4, Merge: PRMergeFacts{OID: "abc"}})
	w.loop(t, 3)
	got := wakes(w.handedTo(m.Session))
	if len(got) != 1 {
		t.Fatalf("manager woke %d times, want once with every event: %q", len(got), got)
	}
	for _, want := range []string{"agent-finished:", "Parser done, PR is up."} {
		if !strings.Contains(got[0], want) {
			t.Fatalf("action lacks report %q: %s", want, got[0])
		}
	}
	for _, observation := range []string{"pr-opened:", "ci-green:"} {
		if strings.Contains(got[0], observation) {
			t.Fatalf("bookkeeping expanded a model prompt: %s", got[0])
		}
	}
	actions, err := w.core.Store.Activations()
	if err != nil || len(actions) != 1 {
		t.Fatalf("report action not durable: %+v %v", actions, err)
	}
	if err = w.core.CompleteAction(actions[0].ID, m.Session, "reviewed the parser report"); err != nil {
		t.Fatal(err)
	}
	events, err := w.core.Store.GoalEvents(g.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{EventFinished, EventPROpened, EventCIGreen} {
		if !slices.Contains(kinds(events), kind) {
			t.Fatalf("status lost %s: %v", kind, kinds(events))
		}
	}

	st.Close()
	if w.core.Store, err = OpenStore(path); err != nil {
		t.Fatal(err)
	}
	w.loop(t, 2)
	if got := wakes(w.handedTo(m.Session)); len(got) != 1 {
		t.Fatalf("a restart woke the manager again: %q", got[1:])
	}

	w.stop(m.Session)
	w.clock = w.clock.Add(StartGrace + time.Minute)
	w.pr(t, "agent", url, PRStatus{State: "MERGED", Title: "CSV importer", Passed: 4, Merge: PRMergeFacts{OID: "abc"}})
	w.loop(t, 1)
	relaunched, err := w.core.Store.Manager(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if relaunched.Session == m.Session {
		t.Fatal("the dead manager was not relaunched")
	}
	prompt := w.launches.starts[len(w.launches.starts)-1].Prompt
	if !strings.Contains(prompt, "merged: merged \"CSV importer\"") {
		t.Fatalf("the relaunch prompt does not carry the merge that happened while the manager was down:\n%s", prompt)
	}
	w.loop(t, 3)
	if got := wakes(w.handedTo(relaunched.Session)); len(got) != 0 {
		t.Fatalf("the relaunched manager was woken again with what its prompt carried: %q", got)
	}
	events, err = w.core.Store.GoalEvents(g.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Delivered.IsZero() {
			t.Fatalf("event %s %q was never handed to the manager", e.Kind, e.Payload)
		}
	}
}

func TestPullRequestStatesBecomeOneEventEach(t *testing.T) {
	url := "https://github.com/acme/august/pull/9"
	for _, tc := range []struct {
		name  string
		steps []PRStatus
		want  []string
	}{
		{"opened, CI still running", []PRStatus{{State: "OPEN", Pending: 2}}, []string{EventPROpened}},
		{"red then green on a new head", []PRStatus{
			{State: "OPEN", Failed: 1, Passed: 3, Merge: PRMergeFacts{OID: "h1"}},
			{State: "OPEN", Pending: 1, Merge: PRMergeFacts{OID: "h2"}},
			{State: "OPEN", Passed: 4, Merge: PRMergeFacts{OID: "h2"}},
		}, []string{EventPROpened, EventCIRed, EventCIGreen}},
		{"a red head stays one event", []PRStatus{
			{State: "OPEN", Failed: 1, Merge: PRMergeFacts{OID: "h1"}},
			{State: "OPEN", Failed: 1, Merge: PRMergeFacts{OID: "h1"}},
		}, []string{EventPROpened, EventCIRed}},
		{"review threads grow, then approval", []PRStatus{
			{State: "OPEN", Threads: 1, Unresolved: 1, Merge: PRMergeFacts{OID: "h1"}},
			{State: "OPEN", Threads: 1, Unresolved: 0, Merge: PRMergeFacts{OID: "h1"}},
			{State: "OPEN", Threads: 3, Unresolved: 2, Merge: PRMergeFacts{OID: "h1"}},
			{State: "OPEN", Threads: 3, Review: "APPROVED", Merge: PRMergeFacts{OID: "h1"}},
		}, []string{EventPROpened, EventReview, EventReview, EventReview}},
		{"a conflict with its base, once per head", []PRStatus{
			{State: "OPEN", Merge: PRMergeFacts{OID: "h1", Mergeable: "CONFLICTING"}},
			{State: "OPEN", Merge: PRMergeFacts{OID: "h1", Mergeable: "CONFLICTING"}},
			{State: "OPEN", Pending: 1, Merge: PRMergeFacts{OID: "h2", Mergeable: "MERGEABLE"}},
			{State: "OPEN", Merge: PRMergeFacts{OID: "h3", Mergeable: "CONFLICTING"}},
		}, []string{EventPROpened, EventConflict, EventConflict}},
		{"merged", []PRStatus{{State: "OPEN", Pending: 1}, {State: "MERGED", Passed: 2}}, []string{EventPROpened, EventMerged}},
		{"closed", []PRStatus{{State: "CLOSED"}}, []string{EventPROpened, EventClosed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOrgWorld(t)
			g, m := w.goal(t, "ship the importer", "/repo/august")
			w.spawn("agent", m.Session)
			w.set("agent", func(s *Session) { s.Status = Busy })
			for _, st := range tc.steps {
				w.pr(t, "agent", url, st)
				w.loop(t, 2)
			}
			events, err := w.core.Store.GoalEvents(g.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := kinds(events); !slices.Equal(got, tc.want) {
				t.Fatalf("events %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIdleStateNeverPromptsButConcreteFailuresAndQuestionsDo(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, w *orgWorld, m Manager)
		action bool
	}{
		{"nothing in flight", func(*testing.T, *orgWorld, Manager) {}, false},
		{"an agent works", func(t *testing.T, w *orgWorld, m Manager) {
			w.spawn("agent", m.Session)
			w.set("agent", func(s *Session) { s.Status = Busy })
		}, false},
		{"an agent has just started and not yet taken a turn", func(t *testing.T, w *orgWorld, m Manager) {
			w.spawn("agent", m.Session)
			w.set("agent", func(s *Session) { s.Status = Unknown })
		}, false},
		{"an agent waits on its own background subagent", func(t *testing.T, w *orgWorld, m Manager) {
			w.spawn("agent", m.Session)
			w.set("agent", func(s *Session) { s.Crew = []Member{{ID: "sub", Status: Busy}} })
		}, false},
		{"its only agent has no recent activity", func(t *testing.T, w *orgWorld, m Manager) {
			w.spawn("agent", m.Session)
			w.set("agent", func(s *Session) {
				s.Status, s.Since = Busy, w.clock.Add(-time.Hour)
				s.Doing = Action{Tool: "Bash", At: w.clock.Add(-30 * time.Minute)}
			})
		}, false},
		{"a pull request awaits CI", func(t *testing.T, w *orgWorld, m Manager) {
			w.spawn("agent", m.Session)
			w.pr(t, "agent", "https://github.com/acme/august/pull/3", PRStatus{State: "OPEN", Pending: 3})
		}, false},
		{"its pull request conflicts with its base and runs no CI", func(t *testing.T, w *orgWorld, m Manager) {
			w.spawn("agent", m.Session)
			w.pr(t, "agent", "https://github.com/acme/august/pull/3", PRStatus{State: "OPEN", Merge: PRMergeFacts{OID: "h1", Mergeable: "CONFLICTING"}})
		}, true},
		{"a wake is set", func(t *testing.T, w *orgWorld, m Manager) {
			if _, err := w.core.SetWake(m.Session, w.clock.Add(time.Hour), "check the deploy"); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"it waits on the owner", func(t *testing.T, w *orgWorld, m Manager) { w.ask(t, m.Session, "may I drop the old API?") }, false},
		{"an agent's ask waits on it", func(t *testing.T, w *orgWorld, m Manager) {
			w.spawn("agent", m.Session)
			w.ask(t, "agent", "CSV or TSV?")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOrgWorld(t)
			g, m := w.goal(t, "ship the importer", "/repo/august")
			tc.setup(t, w, m)
			w.loop(t, 1)
			w.clock = w.clock.Add(time.Minute)
			w.set(m.Session, func(s *Session) { s.Result, s.ResultAt = "Started the work.", w.clock })
			w.loop(t, 3)
			var nudges []string
			for _, text := range w.handedTo(m.Session) {
				if strings.Contains(text, "nothing in flight") {
					nudges = append(nudges, text)
				}
			}
			if len(nudges) != 0 {
				t.Fatalf("idle bookkeeping prompted the manager: %q", nudges)
			}
			got := wakes(w.handedTo(m.Session))
			want := 0
			if tc.action {
				want = 1
			}
			if len(got) != want {
				t.Fatalf("concrete action prompts %q, want %d", got, want)
			}
			actions, err := w.core.Store.Activations()
			if err != nil {
				t.Fatal(err)
			}
			if len(actions) != want {
				t.Fatalf("durable actions %+v, want %d", actions, want)
			}

			w.clock = w.clock.Add(time.Minute)
			w.set(m.Session, func(s *Session) { s.ResultAt = w.clock })
			w.loop(t, 1)
			events, _ := w.core.Store.GoalEvents(g.ID)
			if slices.Contains(kinds(events), EventNudge) {
				t.Fatalf("idle turns manufactured work: %v", kinds(events))
			}
			if got := wakes(w.handedTo(m.Session)); len(got) != want {
				t.Fatalf("idle turn replayed an accepted action: %q", got)
			}
		})
	}
}

func TestAWakeAManagerSetFiresOnceWhenDue(t *testing.T) {
	w := newOrgWorld(t)
	_, m := w.goal(t, "watch the rollout", "/repo/august")
	due, err := ParseWhen("30m", w.clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.core.SetWake(m.Session, due, "check the canary error rate"); err != nil {
		t.Fatal(err)
	}
	w.loop(t, 2)
	if got := wakes(w.handedTo(m.Session)); len(got) != 0 {
		t.Fatalf("woken before the wake was due: %q", got)
	}
	w.clock = w.clock.Add(31 * time.Minute)
	w.loop(t, 3)
	got := wakes(w.handedTo(m.Session))
	if len(got) != 1 || !strings.Contains(got[0], "timer:") || !strings.Contains(got[0], "check the canary error rate") {
		t.Fatalf("woken %q, want once with the reason", got)
	}
	if _, err := w.core.SetWake("agent-x", due, "x"); err == nil {
		t.Fatal("a session that is no manager set a wake")
	}
}

func TestParseWhenReadsDurationsClockTimesAndRFC3339(t *testing.T) {
	now := time.Date(2026, 10, 22, 14, 0, 0, 0, time.Local)
	for _, tc := range []struct {
		in   string
		want time.Time
	}{
		{"45m", now.Add(45 * time.Minute)},
		{"2h", now.Add(2 * time.Hour)},
		{"15:30", time.Date(2026, 10, 22, 15, 30, 0, 0, time.Local)},
		{"9:00", time.Date(2026, 10, 23, 9, 0, 0, 0, time.Local)},
		{"3pm", time.Date(2026, 10, 22, 15, 0, 0, 0, time.Local)},
		{"2026-10-24T08:00:00Z", time.Date(2026, 10, 24, 8, 0, 0, 0, time.UTC)},
	} {
		got, err := ParseWhen(tc.in, now)
		if err != nil || !got.Equal(tc.want) {
			t.Errorf("ParseWhen(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "-5m", "soon"} {
		if _, err := ParseWhen(bad, now); err == nil {
			t.Errorf("ParseWhen(%q) took it", bad)
		}
	}
}

func TestNestedChiefsHearWhatNeedsThemWithTheRestCountedAndNeverGateWork(t *testing.T) {
	w := newOrgWorld(t)
	g1, m1 := w.goal(t, "rotate the signing keys", "/repo/auth-plane")
	g2, m2 := w.goal(t, "make the importer handle CSV", "/repo/august")
	lower := w.chief(t, "auth", m1.ID)
	upper := w.chief(t, "platform", lower.ID, m2.ID)
	w.spawn("a1", m1.Session)
	w.spawn("a2", m2.Session)
	w.set("a1", func(s *Session) { s.Result, s.ResultAt = "keys rotated", w.clock })
	w.pr(t, "a1", "https://github.com/acme/auth-plane/pull/1", PRStatus{State: "OPEN", Passed: 2, Merge: PRMergeFacts{OID: "k1"}})
	w.pr(t, "a2", "https://github.com/acme/august/pull/2", PRStatus{State: "OPEN", Failed: 1, Merge: PRMergeFacts{OID: "c1"}})
	if _, err := w.core.UpdateGoal(m2.Session, "parser half done, CI red on a flaky test"); err != nil {
		t.Fatal(err)
	}
	for _, g := range []Goal{g1, g2} {
		if _, _, err := w.core.RecordGoalEvent(g.ID, EventDone, "finished", ""); err != nil {
			t.Fatal(err)
		}
	}
	w.loop(t, 3)

	for _, chief := range []Manager{lower, upper} {
		if got := wakes(w.handedTo(chief.Session)); len(got) != 0 {
			t.Fatalf("chief consumed bookkeeping prompts: %q", got)
		}
		lines, err := w.core.Digest(chief.Session)
		if err != nil || len(lines) == 0 {
			t.Fatalf("chief lost readable stream status: %q %v", lines, err)
		}
		text := strings.Join(lines, "\n")
		if !strings.Contains(text, g1.Name) {
			t.Fatalf("chief status lost its auth stream: %s", text)
		}
		if chief.ID == upper.ID && !strings.Contains(text, g2.Name) {
			t.Fatalf("upper chief status lost its importer stream: %s", text)
		}
	}
	if got := wakes(w.handedTo(m2.Session)); len(got) != 1 || !strings.Contains(got[0], "ci-red:") || strings.Contains(got[0], "parser half done") {
		t.Fatalf("manager did not receive only concrete failed CI: %q", got)
	}

	it := w.ask(t, "a1", "keep the old key for a day?")
	if it.Recipient != m1.ID {
		t.Fatalf("an agent's ask went to %q with chiefs above, want its manager %s", it.Recipient, m1.ID)
	}
}

func TestTheOwnersFeedCountsUnreadNewsAndShowsTheNewestLine(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "ship the importer", "/repo/august")
	w.spawn("agent", m.Session)
	w.set("agent", func(s *Session) { s.Result, s.ResultAt = "parser done", w.clock })
	w.pr(t, "agent", "https://github.com/acme/august/pull/4", PRStatus{State: "OPEN", Passed: 1, Merge: PRMergeFacts{OID: "x"}})
	w.loop(t, 1)
	w.clock = w.clock.Add(time.Minute)
	if _, err := w.core.UpdateGoal(m.Session, "importer reads CSV; TSV next"); err != nil {
		t.Fatal(err)
	}
	node := func() Node {
		n, ok := w.board(t).Node(m.ID)
		if !ok {
			t.Fatal("goal left the board")
		}
		return n
	}
	n := node()
	if n.Feed.Unread != 2 || n.Feed.Latest == nil || n.Feed.Latest.Payload != "importer reads CSV; TSV next" {
		t.Fatalf("feed unread %d latest %+v, want 2 (PR opened, update) and the update newest", n.Feed.Unread, n.Feed.Latest)
	}
	if len(n.Feed.Recent) != 4 {
		t.Fatalf("feed shows %v, want the agent reply and green CI too", kinds(n.Feed.Recent))
	}
	chief := w.chief(t, "platform", m.ID)
	if c, _ := w.board(t).Node(chief.ID); c.Unread() != 2 {
		t.Fatalf("chief row unread %d, want its goal's 2", c.Unread())
	}
	if err := w.core.Store.MarkSeen(g.ID, w.clock); err != nil {
		t.Fatal(err)
	}
	if n := node(); n.Feed.Unread != 0 || n.Feed.Latest == nil {
		t.Fatalf("after reading, unread %d latest %v; want 0 and the newest line kept", n.Feed.Unread, n.Feed.Latest)
	}
}

func TestOnlyDoneAndStuckRaiseADesktopNotificationEachOnce(t *testing.T) {
	w := newOrgWorld(t)
	var shown []string
	w.core.Notify = func(title, body string) error { shown = append(shown, title+" | "+body); return nil }
	gDone, mDone := w.goal(t, "ship the importer", "/repo/august")
	gStuck, _ := w.goal(t, "rotate the signing keys", "/repo/auth-plane")
	w.spawn("agent", mDone.Session)
	w.pr(t, "agent", "https://github.com/acme/august/pull/5", PRStatus{State: "MERGED", Passed: 3})
	if _, err := w.core.UpdateGoal(mDone.Session, "merged; wrapping up"); err != nil {
		t.Fatal(err)
	}
	w.core.Landings = fakeLandings{"https://github.com/acme/august/pull/5": {State: "MERGED", MergeCommit: "abc123", Passed: 3}}
	if _, _, err := w.core.FinishGoal(mDone.Session, "importer ships CSV", nil); err != nil {
		t.Fatal(err)
	}
	w.loop(t, 1)
	if len(shown) != 0 {
		t.Fatalf("notified %q while the goal was only being verified", shown)
	}
	var verifier string
	for _, s := range w.launches.starts {
		if strings.HasPrefix(s.Slug, "verify-") {
			verifier = s.Session
		}
	}
	if _, err := w.core.RecordVerdict(verifier, gDone.ID, VerdictPass, nil); err != nil {
		t.Fatal(err)
	}
	w.launches.fail = fmt.Errorf("tmux is gone")
	stuck, _ := w.core.Store.Goal(gStuck.ID)
	mStuck, _ := w.core.Store.Manager(stuck.ManagerID)
	w.stop(mStuck.Session)
	for range 4 {
		w.clock = w.clock.Add(3 * time.Hour)
		w.loop(t, 1)
	}
	want := []string{"ym: " + gDone.Name + " done | ship the importer: importer ships CSV", "ym: " + gStuck.Name + " stuck"}
	if len(shown) != 2 || shown[0] != want[0] || !strings.HasPrefix(shown[1], want[1]) {
		t.Fatalf("notifications %q, want exactly %q then one for %s stuck", shown, want[0], gStuck.ID)
	}
}

func TestAPullRequestStaysWatchedAfterTheAgentThatOpenedItEnds(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "ship the importer", "/repo/august")
	w.spawn("agent", m.Session)
	url := "https://github.com/acme/august/pull/11"
	w.pr(t, "agent", url, PRStatus{State: "OPEN", Pending: 2, Merge: PRMergeFacts{OID: "h1"}})
	w.loop(t, 1)
	w.stop("agent")
	w.pr(t, m.Session, "https://github.com/acme/august/pull/12", PRStatus{State: "OPEN", Pending: 1})
	if err := w.core.Store.SavePRStatus(url, PRStatus{State: "MERGED", Passed: 3, Fetched: w.clock}); err != nil {
		t.Fatal(err)
	}
	w.loop(t, 2)
	events, err := w.core.Store.GoalEvents(g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(events); !slices.Contains(got, EventMerged) {
		t.Fatalf("events %v: the merge of a pull request whose agent ended went unnoticed", got)
	}
}

func TestASupervisorRunningWhileAManagerOrChiefLaunchesNeverStartsASecondSession(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(w *orgWorld, t *testing.T)
	}{
		{"goal", func(w *orgWorld, t *testing.T) { w.goal(t, "ship the importer", "/repo/august") }},
		{"chief", func(w *orgWorld, t *testing.T) { w.chief(t, "platform") }},
	} {
		for _, when := range []string{"while ym reads the board", "while the session starts"} {
			t.Run(tc.name+" "+when, func(t *testing.T) {
				w := newOrgWorld(t)
				var ran bool
				supervise := func() {
					ran = true
					if err := w.core.Supervise(w.board(t)); err != nil {
						t.Fatal(err)
					}
				}
				if when == "while the session starts" {
					w.launches.during = supervise
				} else {
					procs := w.core.Procs
					w.core.Procs = func() ([]proc.Proc, error) {
						if !ran {
							supervise()
						}
						return procs()
					}
				}
				tc.start(w, t)
				if !ran || len(w.launches.starts) != 1 {
					t.Fatalf("%d sessions started, want 1: a supervisor running %s started another", len(w.launches.starts), when)
				}
			})
		}
	}
}

func TestAWakeOfAGoalThatEndedFiresSilently(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "watch the rollout", "/repo/august")
	if _, err := w.core.SetWake(m.Session, w.clock.Add(time.Minute), "check the canary"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.core.KillGoal(w.board(t), g.ID); err != nil {
		t.Fatal(err)
	}
	w.clock = w.clock.Add(2 * time.Minute)
	w.loop(t, 2)
	timers, err := w.core.Store.Timers()
	if err != nil {
		t.Fatal(err)
	}
	events, _ := w.core.Store.GoalEvents(g.ID)
	if len(timers) != 0 || len(events) != 0 {
		t.Fatalf("a dropped goal's wake left timers %+v and events %v, want it fired with no event", timers, kinds(events))
	}
}

func TestRepeatedIdleRepliesDoNotManufactureWorkAndAgentReportsDispatchOnce(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "ship the importer", "/repo/august")
	turn := func() {
		w.clock = w.clock.Add(10 * time.Second)
		w.set(m.Session, func(s *Session) { s.Result, s.ResultAt = "OK", w.clock })
		w.loop(t, 1)
	}
	nudges := func() int {
		events, _ := w.core.Store.GoalEvents(g.ID)
		return strings.Count(strings.Join(kinds(events), " "), EventNudge)
	}
	for range 10 {
		turn()
	}
	if n := nudges(); n != 0 {
		t.Fatalf("idle replies generated %d nudges", n)
	}
	if got := wakes(w.handedTo(m.Session)); len(got) != 0 {
		t.Fatalf("idle replies activated a model: %q", got)
	}
	w.spawn("agent", m.Session)
	w.set("agent", func(s *Session) { s.Result, s.ResultAt = "parser done", w.clock })
	w.loop(t, 1)
	for range 5 {
		turn()
	}
	if n := nudges(); n != 0 {
		t.Fatalf("agent report caused idle reminders: %d", n)
	}
	if got := wakes(w.handedTo(m.Session)); len(got) != 1 || !strings.Contains(got[0], "parser done") {
		t.Fatalf("actionable report not dispatched once: %q", got)
	}
	w.set("agent", func(s *Session) { s.Result, s.ResultAt = "parser done", w.clock.Add(time.Second) })
	w.loop(t, 1)
	for range 5 {
		turn()
	}
	if n := nudges(); n != 0 {
		t.Fatalf("repeated replies caused idle reminders: %d", n)
	}
	if got := wakes(w.handedTo(m.Session)); len(got) != 1 {
		t.Fatalf("repeated report burned another prompt: %q", got)
	}
	events, err := w.core.Store.GoalEvents(g.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(kinds(events), EventFinished) || !slices.Contains(kinds(events), EventIdleAgain) {
		t.Fatalf("readable report status lost: %v", kinds(events))
	}
}

func TestPRConflictsStayWithTheGoalManager(t *testing.T) {
	for _, creatorGone := range []bool{false, true} {
		t.Run(fmt.Sprintf("creator exited=%v", creatorGone), func(t *testing.T) {
			w := newOrgWorld(t)
			w.core.Pace = nil
			g, m := w.goal(t, "ship fix", "/repo/widgets")
			w.spawn("creator", m.Session)
			st := readyStatus(w)
			st.Merge.Mergeable, st.Merge.MergeState = "CONFLICTING", "DIRTY"
			if err := w.core.Store.SavePRStatus(askedPR, st); err != nil {
				t.Fatal(err)
			}
			if err := w.core.Store.SyncAuthored(map[string]string{askedPR: "fix"}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := w.core.RecordGoalEvent(g.ID, EventPROpened, "agent creator opened "+askedPR, g.ID+":pr:"+askedPR); err != nil {
				t.Fatal(err)
			}
			if creatorGone {
				w.stop("creator")
			}
			b := w.board(t)
			if len(rowsOf(b.Needs, askedPR)) != 0 {
				t.Fatal("conflict entered the owner's queue")
			}
			if err := w.core.Notice(b); err != nil {
				t.Fatal(err)
			}
			w.clock = w.clock.Add(WakeDebounce)
			if err := w.core.Wake(w.board(t)); err != nil {
				t.Fatal(err)
			}
			w.dispatch(t)
			found := false
			for _, text := range wakes(w.handedTo(m.Session)) {
				if strings.Contains(text, "conflict:") && strings.Contains(text, askedPR) {
					found = true
				}
			}
			if !found {
				t.Fatalf("manager missed conflict: %+v", w.handedTo(m.Session))
			}
			if len(rowsOf(w.board(t).Needs, askedPR)) != 0 {
				t.Fatal("manager delivery escalated the conflict to owner")
			}
		})
	}
}
