package core

import (
	"strings"
	"testing"
	"time"
)

func TestBacklogPreservesUnassignedWorkAndEndedGoalContext(t *testing.T) {
	now := time.Now()
	org := Org{Goals: map[string]Goal{"old": {Name: "stopped work", ManagerID: "old-m", State: GoalKilled}, "live": {Name: "current", ManagerID: "live-m", State: GoalActive}}, Managers: map[string]Manager{"old-m": {ID: "old-m", Name: "old", GoalID: "old"}, "live-m": {ID: "live-m", Name: "current manager", GoalID: "live"}}}
	got := projectPRBacklog(map[string]string{"a": "old PR", "b": "active PR", "c": "unowned", "d": "merged"}, map[string]PRStatus{"d": {State: "MERGED"}}, map[string][]string{"old": {"a"}, "live": {"b"}}, org)
	if len(got) != 3 {
		t.Fatalf("backlog = %+v", got)
	}
	if len(got[0].Owners) != 0 || len(got[0].PreviousGoals) != 1 || got[0].PreviousGoals[0] != "stopped work" {
		t.Fatalf("ended ownership = %+v", got[0])
	}
	if len(got[1].Owners) != 1 || got[1].Owners[0] != "live-m" {
		t.Fatalf("active ownership = %+v", got[1])
	}
	if !strings.Contains(got[2].Summary(now), "owner: unassigned") {
		t.Fatal(got[2].Summary(now))
	}
}

func TestBacklogNextActionUsesObservedEvidence(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name   string
		change func(*PRStatus)
		want   string
	}{
		{"not observed", func(s *PRStatus) { s.Fetched = time.Time{} }, "refresh GitHub status"},
		{"stale", func(s *PRStatus) { s.Fetched = now.Add(-2 * prMergeFresh); s.Failed = 1 }, "fix failing checks"},
		{"conflict", func(s *PRStatus) { s.Merge.Mergeable = "CONFLICTING" }, "resolve conflicts"},
		{"failed", func(s *PRStatus) { s.Failed = 1 }, "fix failing checks"},
		{"review", func(s *PRStatus) { s.Unresolved = 1 }, "address review findings"},
		{"pending", func(s *PRStatus) { s.Pending = 1 }, "checks running"},
		{"draft", func(s *PRStatus) { s.Merge.Draft = true }, "finish draft"},
		{"no checks", func(s *PRStatus) { s.Passed = 0 }, "verify missing checks"},
		{"blocked", func(s *PRStatus) { s.Merge.MergeState = "BLOCKED" }, "inspect merge requirements"},
		{"checks passing", func(s *PRStatus) {}, "review readiness and merge decision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := PRStatus{State: "OPEN", Fetched: now, Passed: 1, Merge: PRMergeFacts{Mergeable: "MERGEABLE", MergeState: "CLEAN"}}
			tc.change(&s)
			p := PRBacklog{Status: s}
			if got := p.NextAction(now); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
			if now.Sub(s.Fetched) > prMergeFresh && !s.Fetched.IsZero() && !strings.Contains(p.Summary(now), "stale; refresh before acting") {
				t.Fatal(p.Summary(now))
			}
			if s.Passed+s.Failed+s.Pending == 0 && !strings.Contains(p.Summary(now), "checks unknown") {
				t.Fatal(p.Summary(now))
			}
		})
	}
}
