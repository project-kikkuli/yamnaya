package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestReplyKeyReturnsConflictsAndComposesOtherPRFeedback(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "custom feedback", true: "conflict repair"}[conflict], func(t *testing.T) {
			l := &launches{}
			store, err := core.OpenStore(filepath.Join(t.TempDir(), "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { store.Close() })
			m := New(&core.Core{Launches: l, Store: store})
			m.board.Sessions = []core.Live{{Session: core.Session{ID: "writer", Harness: "codex"}}}
			st := core.PRStatus{State: "OPEN"}
			if conflict {
				st.Merge.Mergeable = "CONFLICTING"
			}
			n := core.Need{PR: &core.PR{URL: "https://github.com/acme/repo/pull/7", Status: &st}, PROwner: &core.PROwner{Session: "writer"}}
			result, cmd := m.reply(row{need: &n})
			got := result.(Model)
			if conflict {
				if cmd == nil || got.mode == modeInput {
					t.Fatal("conflict did not return directly")
				}
				cmd()
				if len(l.sent) != 1 || !strings.Contains(l.sent[0], "Resolve the merge conflicts") {
					t.Fatalf("delivery %+v", l.sent)
				}
			} else {
				if got.mode != modeInput || got.inKind != inPRFeedback {
					t.Fatal("feedback composer missing")
				}
				got = press(t, got, "paste:please preserve the existing layout")
				_, send := got.inputKey(keyOf("enter"))
				if send == nil {
					t.Fatal("no feedback delivery")
				}
				send()
				if len(l.sent) != 1 || !strings.Contains(l.sent[0], "please preserve the existing layout") {
					t.Fatalf("delivery %+v", l.sent)
				}
			}
		})
	}
}

func TestReplyOnAnUnownedPRExplainsTheMissingOwnership(t *testing.T) {
	for _, review := range []bool{false, true} {
		t.Run(map[bool]string{false: "merge", true: "review"}[review], func(t *testing.T) {
			m := New(&core.Core{})
			url := "https://github.com/acme/repo/pull/7"
			n := core.Need{PR: &core.PR{URL: url}}
			if review {
				n.PR = nil
				n.Review = &core.ReviewRequest{URL: url}
			}
			next, cmd := m.reply(row{need: &n})
			got := next.(Model)
			if cmd != nil || got.mode == modeInput || got.message != "no recorded agent or goal owns "+url {
				t.Fatalf("reply %+v", got.message)
			}
		})
	}
}

func TestReplyOnAnUnownedHeldMergeAskStillAnswersItsItem(t *testing.T) {
	m := New(&core.Core{})
	it := core.Item{ID: "C1", Seq: 1, State: core.ItemOpen, Rec: "merge it"}
	n := core.Need{Item: &it, HeldPR: &core.PR{URL: "https://github.com/acme/repo/pull/7"}}
	next, cmd := m.reply(row{need: &n, item: &it})
	got := next.(Model)
	if cmd != nil || got.mode != modeInput || got.inKind != inAnswer {
		t.Fatalf("held item reply mode %v kind %v", got.mode, got.inKind)
	}
}
