package core

import (
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/proc"
	"github.com/project-kikkuli/yamnaya/internal/slot"
)

func TestElapsedSilenceNeverWakesOrRestartsAgents(t *testing.T) {
	for _, status := range []Status{Busy, Waiting, Idle} {
		t.Run(status.String(), func(t *testing.T) {
			w := newOrgWorld(t)
			g, m := w.goal(t, "make the importer handle CSV", "/repo/august")
			w.spawn("agent", m.Session)
			at := w.clock
			for _, id := range []string{m.Session, "agent"} {
				w.set(id, func(s *Session) {
					s.Status, s.Since = status, at
					s.Doing = Action{Tool: "Bash", Detail: "go test ./...", At: at}
				})
			}
			for range 4 {
				w.clock = w.clock.Add(24 * time.Hour)
				w.supervise(t)
				w.dispatch(t)
			}
			if got := w.handedTo(m.Session); len(got) != 0 {
				t.Fatalf("silence woke manager: %q", got)
			}
			if len(w.launches.starts) != 1 || len(w.launches.forgot) != 0 {
				t.Fatalf("silence restarted manager: starts=%d stops=%v", len(w.launches.starts), w.launches.forgot)
			}
			goal, _ := w.core.Store.Goal(g.ID)
			if goal.State != GoalActive || !goal.LastMovedAt.Equal(at) {
				t.Fatalf("silence changed observed state: %+v", goal)
			}
			for _, kind := range w.kinds(t, g.ID) {
				if kind == EventStuck || kind == EventAgentHung || kind == EventNudge {
					t.Fatalf("silence created %s", kind)
				}
			}
		})
	}
}

func TestAWakeLineKeepsItsUsefulEnd(t *testing.T) {
	const pr = "https://github.com/august-innovations/august/pull/18854"
	title := `"Arbiter: carry delivered charts' QA allergy changes on the next chart and verify the SP handoff" ` + pr
	const key = "august-wt-goal20-fix-stale-window-clear"
	event := func(t *testing.T, w *orgWorld, goal, kind string) GoalEvent {
		t.Helper()
		events, err := w.core.Store.GoalEvents(goal)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Kind == kind {
				return e
			}
		}
		t.Fatalf("no %s event in %v", kind, kinds(events))
		return GoalEvent{}
	}
	for _, tc := range []struct {
		name string
		line func(t *testing.T) string
		want string
	}{
		{"a stopped agent's revive key", func(t *testing.T) string {
			w := newOrgWorld(t)
			g, m := w.goal(t, "make the importer handle CSV", "/repo/august")
			w.spawn("agent", m.Session)
			w.stop("agent")
			w.launches.launched = []Launched{{Key: key, Harness: "claude", Session: "agent", State: "exited 143", Path: "/home/exedev/" + key}}
			w.loop(t, 3)
			return eventLine(event(t, w, g.ID, EventAgentStopped), "")
		}, "ym revive " + key + "."},
		{"an unresolved count past a long title", func(t *testing.T) string {
			for _, e := range prEvents(pr, title, "", PRStatus{State: "OPEN", Threads: 17}, true, time.Time{}) {
				if e.Kind == EventReview {
					return eventLine(e, "")
				}
			}
			return ""
		}, "17 review threads, 0 unresolved on"},
		{"changes requested past a long title", func(t *testing.T) string {
			for _, e := range prEvents(pr, title, "", PRStatus{State: "OPEN", Review: "CHANGES_REQUESTED"}, true, time.Time{}) {
				if e.Kind == EventReview {
					return eventLine(e, "")
				}
			}
			return ""
		}, "review: changes requested on"},
		{"a failed verification's first finding", func(t *testing.T) string {
			w := newVerifyWorld(t)
			w.done(t, "importer reads CSV")
			w.tick(t, time.Second)
			if _, err := w.core.RecordVerdict(w.verifiers()[0], w.goal.ID, VerdictFail, []string{"fail merged https://github.com/project-kikkuli/yamnaya/pull/9: closed without merging"}); err != nil {
				t.Fatal(err)
			}
			e := event(t, w.orgWorld, w.goal.ID, EventFailedVerify)
			if !strings.Contains(e.Payload, "run ym goal done again") {
				t.Fatalf("the event lost its instruction: %q", e.Payload)
			}
			return eventLine(e, "")
		}, "closed without merging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			line := tc.line(t)
			if n := len([]rune(line)); n > lineMax-2 || !strings.Contains(line, tc.want) {
				t.Fatalf("%d runes, want %q in it: %q", n, tc.want, line)
			}
		})
	}
}

func TestAProcessHoldingALargeShareOfMemoryReachesItsAgentsManagerOnce(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct {
		name  string
		bytes float64
		want  string
	}{
		{"leaked helper under an agent", 26 * gib, "memory: script pid 5000 holds 26 GiB, 41% of RAM, for 51m"},
		{"an ordinary agent-sized process", 0.4 * gib, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newOrgWorld(t)
			g, m := w.goal(t, "keep workstations current", "/repo/vibe-apps")
			agent := 1000 + len(w.procs)
			w.spawn("agent", m.Session)
			w.procs = append(w.procs, proc.Proc{PID: 5000, PPID: agent, Elapsed: 51 * time.Minute, Args: []string{"script", "-qc", "claude", "/dev/null"}})
			w.core.Slots = func() (slot.Pool, error) {
				return slot.Pool{Dir: t.TempDir(), Capacity: 3, Cores: 8, Memory: 64 * gib}, nil
			}
			w.core.Loads = func() float64 { return 1 }
			w.core.Mem = func() (map[int]float64, error) { return map[int]float64{agent: 0.3 * gib, 5000: c.bytes}, nil }
			w.loop(t, 3)
			if err := w.core.DispatchActions(w.board(t)); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, text := range w.handedTo(m.Session) {
				if strings.Contains(text, "memory:") {
					got = append(got, text)
				}
			}
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("manager heard %q about an ordinary process", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Fatalf("manager heard %q, want once %q", got, c.want)
			}
			events, err := w.core.Store.GoalEvents(g.ID)
			if err != nil {
				t.Fatal(err)
			}
			var warnings []GoalEvent
			for _, e := range events {
				if e.Kind == EventAgentSwollen {
					warnings = append(warnings, e)
				}
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0].Payload, "kill 5000") {
				t.Fatalf("expanded warnings %+v lack the remedy", warnings)
			}
		})
	}
}
