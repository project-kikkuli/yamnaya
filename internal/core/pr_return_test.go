package core

import (
	"strings"
	"testing"
	"time"
)

func TestConflictingPullRequestsReturnToTheirOwnerAfterTheCreatorExits(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(map[bool]string{false: "creator running", true: "creator exited"}[gone], func(t *testing.T) {
			w := newOrgWorld(t)
			g, m := w.goal(t, "ship fix", "/repo/widgets")
			w.spawn("creator", m.Session)
			st := readyStatus(w)
			st.Merge.Mergeable = "CONFLICTING"
			st.Merge.MergeState = "DIRTY"
			if err := w.core.Store.SavePRStatus(askedPR, st); err != nil {
				t.Fatal(err)
			}
			if err := w.core.Store.SyncAuthored(map[string]string{askedPR: "fix"}); err != nil {
				t.Fatal(err)
			}
			if err := w.core.Store.savePROwner(askedPR, PROwner{Session: "creator", Manager: m.ID, Name: "Writer"}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := w.core.RecordGoalEvent(g.ID, EventPROpened, "opened "+askedPR, g.ID+":pr:"+askedPR); err != nil {
				t.Fatal(err)
			}
			if gone {
				w.stop("creator")
			}
			b := w.board(t)
			ns := rowsOf(b.Needs, askedPR)
			if len(ns) != 1 {
				t.Fatalf("conflict rows %+v", ns)
			}
			n := ns[0]
			if n.Check() != CheckNone || n.Verb() != "fix" || !strings.Contains(n.DoLine(), "conflict") {
				t.Fatalf("not a repair row: %+v", n)
			}
			if _, err := w.core.ReturnPR(b, n, ""); err != nil {
				t.Fatal(err)
			}
			target := "creator"
			if gone {
				target = m.Session
			}
			if len(w.launches.sent) != 1 || !strings.HasPrefix(w.launches.sent[0], target+": ") || !strings.Contains(w.launches.sent[0], askedPR) || !strings.Contains(w.launches.sent[0], "required checks") {
				t.Fatalf("delivery %+v", w.launches.sent)
			}
		})
	}
}

func TestConflictQueueRejectsClosedForeignAndStaleReads(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*PRStatus)
		want   bool
	}{
		{"current conflict", func(*PRStatus) {}, true},
		{"merged", func(s *PRStatus) { s.State = "MERGED" }, false},
		{"closed", func(s *PRStatus) { s.State = "CLOSED" }, false},
		{"foreign", func(s *PRStatus) { s.Merge.Author = "someone else" }, false},
		{"stale", func(s *PRStatus) { s.Fetched = s.Fetched.Add(-prMergeFresh) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOrgWorld(t)
			st := readyStatus(w)
			st.Merge.Mergeable = "CONFLICTING"
			tc.change(&st)
			if got := st.ConflictForOwner(w.clock); got != tc.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestPersistedPROwnerSurvivesAnotherAgentsMention(t *testing.T) {
	w := newOrgWorld(t)
	first := PROwner{Session: "original", Host: "worker-host", Harness: "codex", Manager: "mgr1", Name: "Writer"}
	if err := w.core.Store.savePROwner(askedPR, first); err != nil {
		t.Fatal(err)
	}
	if err := w.core.Store.savePROwner(askedPR, PROwner{Session: "other", Host: "elsewhere"}); err != nil {
		t.Fatal(err)
	}
	got, err := w.core.Store.prOwner(askedPR)
	if err != nil || got != first {
		t.Fatalf("owner %+v err %v", got, err)
	}
	n := Need{PR: &PR{URL: askedPR}, PROwner: &first}
	if _, err = w.core.ReturnPR(Board{At: time.Now()}, Need{PR: n.PR}, "fix"); err == nil {
		t.Fatal("routed without a proven owner")
	}
}
