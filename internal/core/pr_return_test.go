package core

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPRFeedbackReachesItsOwnerAfterTheCreatorExits(t *testing.T) {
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
			n, err := w.core.PRFeedbackNeed(b, askedPR)
			if err != nil {
				t.Fatal(err)
			}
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

func TestReturningAPRReopensItsFinishedGoalAndRestartsTheMissingManager(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "ship fix", "/repo/widgets")
	g.State, g.DoneAt = GoalDone, w.clock
	if err := w.core.Store.SaveGoal(g); err != nil {
		t.Fatal(err)
	}
	w.stop(m.Session)
	n := Need{PR: &PR{URL: askedPR}, PROwner: &PROwner{Session: "exited-creator", Manager: m.ID}}
	before := len(w.launches.starts)
	if _, err := w.core.ReturnPR(w.board(t), n, ""); err != nil {
		t.Fatal(err)
	}
	got, err := w.core.Store.Goal(g.ID)
	if err != nil || got.State != GoalActive {
		t.Fatalf("goal %+v %v", got, err)
	}
	if len(w.launches.starts) != before+1 {
		t.Fatalf("manager not restarted: %+v", w.launches.starts)
	}
	if !strings.Contains(w.launches.starts[len(w.launches.starts)-1].Prompt, askedPR) {
		t.Fatalf("restart omitted feedback: %+v", w.launches.starts)
	}
}

func TestHistoricalPROwnerBackfillsItsOriginalRemoteHost(t *testing.T) {
	f := newFleet(t)
	w := f.a
	g, m := w.goal(t, "vaccinations", "/repo/widgets")
	if err := w.core.Store.RecordHost("b", w.clock); err != nil {
		t.Fatal(err)
	}
	if _, err := w.core.Store.RenameHost("b", "six"); err != nil {
		t.Fatal(err)
	}
	session := "5257e23c-7cbd-49f2-a764-43cc3642dd66"
	if _, _, err := w.core.RecordGoalEvent(g.ID, EventPROpened, "agent @six/"+session+" opened "+askedPR, g.ID+":pr:"+askedPR); err != nil {
		t.Fatal(err)
	}
	n, err := w.core.PRFeedbackNeed(w.board(t), askedPR)
	if err != nil {
		t.Fatal(err)
	}
	if n.PROwner == nil || n.PROwner.Host != "b" || n.PROwner.Session != session || n.PROwner.Manager != m.ID {
		t.Fatalf("owner %+v", n.PROwner)
	}
}

func TestReturningAnExitedRemoteOwnerRunsOnItsOwnHost(t *testing.T) {
	w := newOrgWorld(t)
	r := &fakeRemotes{boards: []RemoteBoard{{Host: "worker"}}, out: "resumed"}
	w.core.Remotes = r
	n := Need{PR: &PR{URL: askedPR}, PROwner: &PROwner{Session: "remote-owner", Host: "worker"}}
	if _, err := w.core.ReturnPR(Board{}, n, "resolve conflicts"); err != nil {
		t.Fatal(err)
	}
	if len(r.ran) != 1 || len(r.ran[0]) != 4 || r.ran[0][0] != "worker" || r.ran[0][1] != "pr-return" || r.ran[0][2] != askedPR {
		t.Fatalf("remote delivery %+v", r.ran)
	}
}

func TestReturningAPRStartsAManagerWithoutASessionOnlyOnce(t *testing.T) {
	w := newOrgWorld(t)
	_, m := w.goal(t, "ship fix", "/repo/widgets")
	w.stop(m.Session)
	m.Session = ""
	if err := w.core.Store.SaveManager(m); err != nil {
		t.Fatal(err)
	}
	before := len(w.launches.starts)
	n := Need{PR: &PR{URL: askedPR}, PROwner: &PROwner{Manager: m.ID}}
	if _, err := w.core.ReturnPR(w.board(t), n, "fix the conflicts"); err != nil {
		t.Fatal(err)
	}
	if len(w.launches.starts) != before+1 {
		t.Fatalf("started %+v", w.launches.starts)
	}
	if len(w.launches.sent) != 1 || !strings.Contains(w.launches.sent[0], askedPR) {
		t.Fatalf("feedback %+v", w.launches.sent)
	}
}

func TestConflictingReviewAndMergeAskRowsShowTheirReturnTarget(t *testing.T) {
	st := PRStatus{State: "OPEN", Title: "fix", Merge: PRMergeFacts{Mergeable: "CONFLICTING"}}
	pr := PR{URL: askedPR, Repo: "acme/repo", Number: 5, Status: &st}
	owner := PROwner{Session: "creator", Host: "worker", Manager: "mgr1", ManagerName: "vaccinations-shadow", Name: "Writer"}
	for _, tc := range []struct {
		name string
		need Need
	}{
		{"merge row", Need{PR: &pr}},
		{"review row", Need{Review: &ReviewRequest{URL: askedPR, Title: "fix"}, HeldPR: &pr}},
		{"merge ask", Need{Item: &Item{Question: "merge fix"}, HeldPR: &pr, Held: "conflict"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := tc.need
			n.PROwner = &owner
			if n.Verb() != "fix" || !strings.Contains(n.DoLine(), "conflict") || n.Check() != CheckNone {
				t.Fatalf("repair row: %s %s %v", n.Verb(), n.DoLine(), n.Check())
			}
			why := strings.Join(n.Why(), "\n")
			if !strings.Contains(why, "worker/creator") || !strings.Contains(why, "vaccinations-shadow") {
				t.Fatalf("target missing: %s", why)
			}
		})
	}
}

type failedPRSender struct{ sends }

func (*failedPRSender) Send(Live, string) (string, error) { return "", fmt.Errorf("delivery failed") }

func TestReturningAPRTransfersOnlyTheCurrentReviewVersion(t *testing.T) {
	for _, review := range []bool{false, true} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("review=%v failure=%v", review, fails), func(t *testing.T) {
				w := newOrgWorld(t)
				w.spawn("writer", "")
				if fails {
					w.core.Launches = &failedPRSender{}
				}
				st := readyStatus(w)
				if err := w.core.Store.SavePRStatus(askedPR, st); err != nil {
					t.Fatal(err)
				}
				if err := w.core.Store.savePROwner(askedPR, PROwner{Session: "writer"}); err != nil {
					t.Fatal(err)
				}
				if review {
					if err := w.core.Store.SyncReviews([]ReviewRequest{{URL: askedPR, Updated: "review-version"}}); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := w.core.Store.SyncAuthored(map[string]string{askedPR: "fix"}); err != nil {
						t.Fatal(err)
					}
				}
				b := w.board(t)
				rows := rowsOf(b.Needs, askedPR)
				if len(rows) != 1 {
					t.Fatalf("conflict rows %+v", rows)
				}
				_, err := w.core.ReturnPR(b, rows[0], "")
				if (err != nil) != fails {
					t.Fatalf("delivery error %v", err)
				}
				left := rowsOf(w.board(t).Needs, askedPR)
				if (len(left) > 0) != fails {
					t.Fatalf("after delivery rows %+v", left)
				}
				st.Merge.OID = "new-head"
				if review {
					if err := w.core.Store.SyncReviews([]ReviewRequest{{URL: askedPR, Updated: "new-review-version"}}); err != nil {
						t.Fatal(err)
					}
				}
				if err := w.core.Store.SavePRStatus(askedPR, st); err != nil {
					t.Fatal(err)
				}
				ready := rowsOf(w.board(t).Needs, askedPR)
				if len(ready) != 1 || ready[0].Conflicting() {
					t.Fatalf("new review version suppressed %+v", ready)
				}
			})
		}
	}
}

func TestReturningAHeldMergeAskLeavesItsItemOpen(t *testing.T) {
	w := newOrgWorld(t)
	it := askToMerge(t, w, nil)
	st := readyStatus(w)
	st.Merge.Mergeable = "CONFLICTING"
	st.Merge.MergeState = "DIRTY"
	if err := w.core.Store.SavePRStatus(askedPR, st); err != nil {
		t.Fatal(err)
	}
	if err := w.core.Store.savePROwner(askedPR, PROwner{Session: it.Session}); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(w.board(t).Later, askedPR)
	if len(rows) != 1 {
		t.Fatalf("held ask %+v", rows)
	}
	if _, err := w.core.ReturnPR(w.board(t), rows[0], ""); err != nil {
		t.Fatal(err)
	}
	current, err := w.core.Store.Item(it.Key())
	if err != nil || current.State != ItemOpen {
		t.Fatalf("item changed: %+v %v", current, err)
	}
}

func TestReturningAnExitedStandaloneCreatorResumesWithThePRFeedback(t *testing.T) {
	for _, lost := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("lost transcript=%v failure=%v", lost, fail), func(t *testing.T) {
				w := newOrgWorld(t)
				r := &resumes{fakeLaunches: w.launches, lost: map[string]bool{"creator": lost}, fail: map[string]error{}}
				r.harnessOf = map[string]string{"creator": "codex"}
				r.launched = []Launched{{Session: "creator", Harness: "codex", State: "gone"}}
				if fail {
					r.fail["creator"] = fmt.Errorf("cannot launch")
				}
				w.core.Launches = r
				n := Need{PR: &PR{URL: askedPR, Status: &PRStatus{State: "OPEN", Merge: PRMergeFacts{OID: "head", Mergeable: "CONFLICTING"}}}, PROwner: &PROwner{Session: "creator", Harness: "codex"}}
				_, err := w.core.ReturnPR(w.board(t), n, "resolve the conflicts")
				if (err != nil) != fail {
					t.Fatalf("resume err %v", err)
				}
				dismissed, err := w.core.Store.queueDismissed()
				if err != nil {
					t.Fatal(err)
				}
				if dismissed[n.Key()] == fail {
					t.Fatalf("dismissed after failed launch: %+v", dismissed)
				}
				if fail {
					messages, err := w.core.Store.PendingMessages()
					if err != nil || len(messages) != 1 || !strings.Contains(messages[0].Text, askedPR) {
						t.Fatalf("feedback lost: %+v %v", messages, err)
					}
					return
				}
				if len(r.resumed) != 1 || !strings.Contains(r.resumed[0].prompt, askedPR) || !strings.Contains(r.resumed[0].prompt, "resolve the conflicts") || !strings.Contains(r.resumed[0].start, askedPR) {
					t.Fatalf("resume omitted feedback: %+v", r.resumed)
				}
				target := "creator"
				if lost {
					target += "-over"
				}
				if got := w.core.Resolve("creator"); got != target {
					t.Fatalf("resolved %q, want %q", got, target)
				}
				if _, running := w.board(t).Session(target); !running {
					t.Fatal("creator did not restart")
				}
			})
		}
	}
}

func TestConflictingPRsNeverRequireTheOwner(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
		review      bool
	}{
		{name: "known creator", owner: "creator"},
		{name: "known goal", owner: "goal"},
		{name: "unknown owner"},
		{name: "existing review without owner", review: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOrgWorld(t)
			st := readyStatus(w)
			st.Head = "fix"
			st.Merge.Mergeable = "CONFLICTING"
			st.Merge.MergeState = "DIRTY"
			if err := w.core.Store.SavePRStatus(askedPR, st); err != nil {
				t.Fatal(err)
			}
			if tc.review {
				if err := w.core.Store.SyncAuthored(map[string]string{askedPR: "fix"}); err != nil {
					t.Fatal(err)
				}
				if err := w.core.Store.SyncReviews([]ReviewRequest{{URL: askedPR, Updated: "review-version"}}); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := w.core.Store.SyncAuthored(map[string]string{askedPR: "fix"}); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.owner {
			case "creator":
				w.spawn("writer", "")
				w.set("writer", func(s *Session) {
					s.PRs = []PR{{URL: askedPR, Repo: "acme/repo", Number: 5}}
					s.Pushes = []PRBranch{{Repo: "acme/repo", Head: "fix"}}
				})
			case "goal":
				g, _ := w.goal(t, "ship fix", "/repo/widgets")
				if _, _, err := w.core.RecordGoalEvent(g.ID, EventPROpened, "opened "+askedPR, g.ID+":pr:"+askedPR); err != nil {
					t.Fatal(err)
				}
			}
			rows := rowsOf(w.board(t).Needs, askedPR)
			if len(rows) != 0 {
				t.Fatalf("conflict requires owner: %+v", rows)
			}
			st.Merge.Mergeable, st.Merge.MergeState = "MERGEABLE", "CLEAN"
			if err := w.core.Store.SavePRStatus(askedPR, st); err != nil {
				t.Fatal(err)
			}
			rows = rowsOf(w.board(t).Needs, askedPR)
			if len(rows) == 0 {
				t.Fatal("ready pull request did not return for review")
			}
			if len(rows) > 0 && tc.owner != "" && rows[0].PROwner == nil {
				t.Fatal("owner not attached")
			}
		})
	}
}

func TestStatusAttachmentPreservesReviewRequestSemantics(t *testing.T) {
	for _, author := range []string{"me", "teammate"} {
		t.Run(author, func(t *testing.T) {
			st := PRStatus{State: "OPEN", Merge: PRMergeFacts{Author: author, Viewer: "me", Additions: 100}}
			n := Need{Review: &ReviewRequest{URL: askedPR, Additions: 100}, HeldPR: &PR{URL: askedPR, Status: &st}}
			if n.Minutes() != 10 || n.Verb() != "rev" || n.Check() != CheckNone {
				t.Fatalf("review semantics changed: minutes=%d verb=%s check=%v", n.Minutes(), n.Verb(), n.Check())
			}
		})
	}
}
