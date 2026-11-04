package core

import (
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/pressure"
	"github.com/project-kikkuli/yamnaya/internal/proc"
	"github.com/project-kikkuli/yamnaya/internal/slot"
)

func TestAHungAgentReachesItsManagerOnceAndStopsCountingAsMovement(t *testing.T) {
	for _, c := range []struct {
		name     string
		doing    time.Duration
		crew     time.Duration
		woke     time.Duration
		wantHung bool
	}{
		{"last tool call long ago", -20 * time.Minute, 0, 0, true},
		{"a long tool call", -9 * time.Minute, 0, 0, false},
		{"a subagent still working", -40 * time.Minute, -2 * time.Minute, 0, false},
		{"silent mostly while the host slept", -40 * time.Minute, 0, -5 * time.Minute, false},
		{"silent long after the host woke", -40 * time.Minute, 0, -16 * time.Minute, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newOrgWorld(t)
			g, m := w.goal(t, "make the importer handle CSV", "/repo/august")
			w.spawn("agent", m.Session)
			w.clock = w.clock.Add(time.Hour)
			if c.woke != 0 {
				w.core.Woke = w.clock.Add(c.woke)
			}
			w.set("agent", func(s *Session) {
				s.Status, s.Since = Busy, w.clock.Add(-45*time.Minute)
				s.Doing = Action{Tool: "Bash", Detail: "go test ./...", At: w.clock.Add(c.doing)}
				if c.crew != 0 {
					s.Crew = []Member{{ID: "sub", Status: Busy, Last: w.clock.Add(c.crew)}}
				}
			})
			w.loop(t, 3)
			if err := w.core.DispatchActions(w.board(t)); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, text := range w.handedTo(m.Session) {
				if strings.Contains(text, "looks hung") {
					got = append(got, text)
				}
			}
			if c.wantHung != (len(got) == 1) || len(got) > 1 {
				t.Fatalf("manager heard %q, want hung=%v once", got, c.wantHung)
			}
			if c.wantHung && !strings.Contains(got[0], "go test ./...") {
				t.Fatalf("notice %q lacks what the agent last did", got[0])
			}
			moved, _ := w.core.Store.Goal(g.ID)
			if c.wantHung == moved.LastMovedAt.Equal(w.clock) {
				t.Fatalf("goal last moved %v at clock %v; a hung agent must not count as movement, a working one must", moved.LastMovedAt, w.clock)
			}
		})
	}
}

func TestAWakeLineKeepsItsUsefulEnd(t *testing.T) {
	const pr = "https://github.com/august-innovations/august/pull/18854"
	title := `"Arbiter: carry delivered charts' QA allergy changes on the next chart and verify the SP handoff" ` + pr
	longCommand := "cat /tmp/claude-1000/-home-exedev-src-yamnaya-wt-goal17-relay-diag/29f19122-a266-4c45-b938-5f977a4182e0/tasks/bsh10a2wq.output | tail -12 | cut -c1-200; ym slot --status 2>&1 | grep -E yamnaya-test | cut -c1-125; git log --oneline -1"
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
		{"a hung agent's advice past a long command", func(t *testing.T) string {
			w := newOrgWorld(t)
			g, m := w.goal(t, "make the importer handle CSV", "/repo/august")
			w.spawn("agent-with-a-long-id", m.Session)
			w.clock = w.clock.Add(time.Hour)
			w.set("agent-with-a-long-id", func(s *Session) {
				s.Status, s.Since = Busy, w.clock.Add(-45*time.Minute)
				s.Doing = Action{Tool: "Bash", Detail: longCommand, At: w.clock.Add(-45 * time.Minute)}
			})
			w.loop(t, 3)
			return eventLine(event(t, w, g.ID, EventAgentHung), "")
		}, "ym kill agent-wi --yes ends it"},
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

func TestAHungManagerIsEndedAndRelaunched(t *testing.T) {
	for _, c := range []struct {
		name         string
		woke         time.Duration
		paused       bool
		resumed      time.Duration
		wantRelaunch bool
	}{
		{"silent while awake", 0, false, 0, true},
		{"silent mostly while the host slept", -2 * time.Minute, false, 0, false},
		{"paused by the owner's throttle", 0, true, 0, false},
		{"resumed by the owner's throttle just now", 0, false, -2 * time.Minute, false},
		{"resumed by the owner's throttle long ago", 0, false, -16 * time.Minute, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "make the importer handle CSV", "/repo/august")
			w.core.Signal = func(pid int, _ syscall.Signal) error {
				w.stop(w.claude.sessions[pid].ID)
				return nil
			}
			w.clock = w.clock.Add(time.Hour)
			if c.woke != 0 {
				w.core.Woke = w.clock.Add(c.woke)
			}
			w.set(m.Session, func(s *Session) {
				s.Status, s.Since = Busy, w.clock.Add(-30*time.Minute)
				s.Doing = Action{Tool: "Bash", At: w.clock.Add(-20 * time.Minute)}
			})
			dir := t.TempDir()
			w.core.ThrottleDir = func() (string, error) { return dir, nil }
			var th pressure.Throttle
			if c.paused {
				th = pressure.Throttle{Since: w.clock.Add(-25 * time.Minute), Paused: []pressure.Paused{{PID: 1, Session: m.Session}}}
			}
			if c.resumed != 0 {
				th.Ended = w.clock.Add(c.resumed)
			}
			if err := th.Save(dir); err != nil {
				t.Fatal(err)
			}
			w.supervise(t)
			o, err := w.core.LoadOrg()
			if err != nil {
				t.Fatal(err)
			}
			again := o.Managers[m.ID]
			if relaunched := again.Session != m.Session && len(w.launches.starts) == 2; relaunched != c.wantRelaunch {
				t.Fatalf("manager session %s -> %s after %d launches, want relaunch=%v", m.Session, again.Session, len(w.launches.starts), c.wantRelaunch)
			}
			if c.wantRelaunch && !strings.Contains(w.launches.starts[1].Prompt, "relaunched") {
				t.Fatalf("relaunch prompt lacks the resume note:\n%s", w.launches.starts[1].Prompt)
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
