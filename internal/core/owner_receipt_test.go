package core

import (
	"errors"
	"fmt"
	"testing"
)

type ownerReceiptHarness struct {
	*fakeHarness
	receipt  error
	attempts int
	owner    []bool
}

func (h *ownerReceiptHarness) Message(_ Session, _ string, owner bool) error {
	h.attempts++
	h.owner = append(h.owner, owner)
	return h.receipt
}

func TestUnknownOwnerDeliveryNeverFallsBackOrReturnsToPending(t *testing.T) {
	for _, answer := range []bool{false, true} {
		for _, held := range []bool{false, true} {
			t.Run(fmt.Sprintf("answer=%v/held=%v", answer, held), func(t *testing.T) {
				w := newWorld(t)
				w.run(20, 1, "/dev/t2", "claude", "session", Idle)
				w.tmux.ttys["/dev/t2"] = "%2"
				w.tmux.screens["%2"] = "> "
				native := &ownerReceiptHarness{fakeHarness: w.claude, receipt: fmt.Errorf("no native delivery receipt: %w", ErrSubmissionUncertain)}
				if held {
					native.receipt = fmt.Errorf("native held the message: %w", ErrPendingApproval)
				}
				w.core.Harnesses = []Harness{native}
				var item Item
				if answer {
					var err error
					item, err = w.core.AddItem(Item{Rec: "r", Options: picks, Kind: KindDecision, DoLine: "Do it", Question: "Use CSV?", Session: "session"})
					if err != nil {
						t.Fatal(err)
					}
					_, delivery, err := w.core.Answer(w.board(t), item.ID, "Use CSV")
					expected := SubmissionUncertain
					if held {
						expected = Held
					}
					if err != nil || delivery != expected {
						t.Fatalf("owner answer result=%v err=%v", delivery, err)
					}
				} else {
					err := w.core.tell(w.board(t), "session", "Use CSV", true)
					if !errors.Is(err, native.receipt) {
						t.Fatalf("owner send lost native uncertainty: %v", err)
					}
				}
				for range 4 {
					if _, err := w.core.Redeliver(w.board(t)); err != nil {
						t.Fatal(err)
					}
				}
				if native.attempts != 1 || len(w.tmux.pasted) != 0 {
					t.Fatalf("uncertain owner delivery repeated: native=%d typing=%v", native.attempts, w.tmux.pasted)
				}
				if len(native.owner) != 1 || !native.owner[0] {
					t.Fatalf("owner provenance lost: %v", native.owner)
				}
				pending, err := w.core.Store.PendingMessages()
				if err != nil || len(pending) != 0 {
					t.Fatalf("unknown delivery became pending: %v err=%v", pending, err)
				}
				messages, err := w.core.TakeMessages("session")
				if err != nil || len(messages) != 0 {
					t.Fatalf("unknown delivery replayed through inbox: %v err=%v", messages, err)
				}
				if answer {
					returned, err := w.core.Inbox("session")
					if err != nil || len(returned) != 0 {
						t.Fatalf("claimed uncertain answer replayed: %v err=%v", returned, err)
					}
				} else {
					messages, err := w.core.Store.Messages("session")
					if err != nil || len(messages) != 1 || messages[0].State != MsgUncertain || messages[0].Source != "owner" {
						t.Fatalf("uncertain owner message lost: %+v err=%v", messages, err)
					}
				}
			})
		}
	}
}
