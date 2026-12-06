package core

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnreadChatIsPassiveOwnedAndDeduplicated(t *testing.T) {
	for _, tc := range []struct {
		name               string
		owned, off, remote bool
		want               int
	}{
		{"owned", true, false, false, 1}, {"unowned", false, false, false, 0},
		{"off", true, true, false, 0}, {"remote", true, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOrgWorld(t)
			s := Live{Session: Session{ID: "agent", Harness: "claude", Facts: Facts{PublicReply: "done", PublicReplyAt: time.Now()}}, Off: tc.off}
			if tc.remote {
				s.Remote = "other"
			}
			b := Board{Sessions: []Live{s}}
			if tc.owned {
				b.Launched = []Launched{{Harness: "claude", Session: "agent"}}
			}
			for range 2 {
				if err := w.core.NoticeUnreadChat(b); err != nil {
					t.Fatal(err)
				}
			}
			pending, err := w.core.Store.PendingMessages()
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != tc.want {
				t.Fatalf("pending=%v", pending)
			}
			if len(w.claude.handed) != 0 {
				t.Fatal("reminder woke agent")
			}
			if tc.want == 0 {
				return
			}
			b.Sessions[0].PublicReplyAt = b.Sessions[0].PublicReplyAt.Add(time.Second)
			if err := w.core.NoticeUnreadChat(b); err != nil {
				t.Fatal(err)
			}
			pending, _ = w.core.Store.PendingMessages()
			if len(pending) != 1 {
				t.Fatal("did not coalesce")
			}
			if _, err := w.core.TakeMessages(s.Key()); err != nil {
				t.Fatal(err)
			}
			if err := w.core.NoticeUnreadChat(b); err != nil {
				t.Fatal(err)
			}
			pending, _ = w.core.Store.PendingMessages()
			if len(pending) != 0 {
				t.Fatal("same reply created feedback")
			}
			b.Sessions[0].PublicReplyAt = b.Sessions[0].PublicReplyAt.Add(time.Second)
			if err := w.core.NoticeUnreadChat(b); err != nil {
				t.Fatal(err)
			}
			pending, _ = w.core.Store.PendingMessages()
			if len(pending) != 1 {
				t.Fatal("new reply missed")
			}
			b.Sessions[0].Off = true
			if err := w.core.NoticeUnreadChat(b); err != nil {
				t.Fatal(err)
			}
			pending, _ = w.core.Store.PendingMessages()
			if len(pending) != 0 {
				t.Fatal("off retained notice")
			}
		})
	}
}

func TestUnreadChatPiggybacksActualWorkAndInboxWinsClaim(t *testing.T) {
	for _, readInbox := range []bool{false, true} {
		t.Run(map[bool]string{false: "native", true: "inbox"}[readInbox], func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "repair importer", "/repo/app")
			b := w.board(t)
			b.Launched = append(b.Launched, Launched{Harness: "claude", Session: m.Session})
			if err := w.core.NoticeUnreadChat(b); err != nil {
				t.Fatal(err)
			}
			if readInbox {
				if _, err := w.core.TakeMessages(m.Session); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			w.core.BackgroundSend = func(_ Live, text string) error {
				calls++
				if strings.Contains(text, UnreadChatNotice) == readInbox {
					t.Fatalf("notice consumption: %q", text)
				}
				return nil
			}
			w.dispatch(t)
			if calls != 0 {
				t.Fatal("notice alone caused wake")
			}
			if err := w.core.RequestDirective(m.Session, "repair parser"); err != nil {
				t.Fatal(err)
			}
			w.dispatch(t)
			if calls != 1 {
				t.Fatalf("calls=%d", calls)
			}
			pending, _ := w.core.Store.PendingMessages()
			if len(pending) != 0 {
				t.Fatalf("pending=%v", pending)
			}
		})
	}
}

func TestUnreadChatNativeFailureDoesNotReplayUncertainNotices(t *testing.T) {
	for _, failure := range []error{errors.New("not sent"), ErrSubmissionUncertain} {
		t.Run(failure.Error(), func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "repair importer", "/repo/app")
			b := w.board(t)
			b.Launched = append(b.Launched, Launched{Harness: "claude", Session: m.Session})
			if err := w.core.NoticeUnreadChat(b); err != nil {
				t.Fatal(err)
			}
			w.core.BackgroundSend = func(Live, string) error { return failure }
			if err := w.core.RequestDirective(m.Session, "repair parser"); err != nil {
				t.Fatal(err)
			}
			w.dispatch(t)
			pending, err := w.core.Store.PendingMessages()
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if errors.Is(failure, ErrSubmissionUncertain) {
				want = 0
			}
			if len(pending) != want {
				t.Fatalf("pending=%v", pending)
			}
		})
	}
}

func TestUnreadChatEmptyResumeNoticeSurvivesRestartWithoutWaking(t *testing.T) {
	w := newOrgWorld(t)
	path := filepath.Join(t.TempDir(), "ym.db")
	st, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	w.core.Store = st
	b := Board{Sessions: []Live{{Session: Session{ID: "resumed", Harness: "claude"}}}, Launched: []Launched{{Harness: "claude", Session: "resumed"}}}
	if err := w.core.NoticeUnreadChat(b); err != nil {
		t.Fatal(err)
	}
	st.Close()
	w.core.Store, err = OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.core.Store.Close()
	if err := w.core.NoticeUnreadChat(b); err != nil {
		t.Fatal(err)
	}
	pending, err := w.core.Store.PendingMessages()
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	if len(w.claude.handed) != 0 {
		t.Fatal("empty resume notice woke agent")
	}
	if _, err := w.core.TakeMessages("resumed"); err != nil {
		t.Fatal(err)
	}
	if err := w.core.NoticeUnreadChat(b); err != nil {
		t.Fatal(err)
	}
	pending, _ = w.core.Store.PendingMessages()
	if len(pending) != 0 {
		t.Fatal("restart cursor lost")
	}
}

func TestUnreadChatEachResumeIsPassiveAndDeduplicated(t *testing.T) {
	w := newOrgWorld(t)
	for _, stamp := range []string{"first", "first", "second"} {
		if err := w.core.QueueUnreadChatResume("agent", stamp); err != nil {
			t.Fatal(err)
		}
	}
	pending, _ := w.core.Store.PendingMessages()
	if len(pending) != 1 {
		t.Fatalf("pending=%v", pending)
	}
	if _, err := w.core.TakeMessages("agent"); err != nil {
		t.Fatal(err)
	}
	if err := w.core.QueueUnreadChatResume("agent", "second"); err != nil {
		t.Fatal(err)
	}
	pending, _ = w.core.Store.PendingMessages()
	if len(pending) != 0 {
		t.Fatal("replayed same resume")
	}
	if err := w.core.QueueUnreadChatResume("agent", "third"); err != nil {
		t.Fatal(err)
	}
	pending, _ = w.core.Store.PendingMessages()
	if len(pending) != 1 {
		t.Fatal("new resume missed")
	}
	if err := w.core.Store.SetOff("agent", true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.core.TakeMessages("agent"); err != nil {
		t.Fatal(err)
	}
	if err := w.core.QueueUnreadChatResume("agent", "fourth"); err != nil {
		t.Fatal(err)
	}
	pending, _ = w.core.Store.PendingMessages()
	if len(pending) != 1 {
		t.Fatal("off resume added notice")
	}
	if len(w.claude.handed) != 0 {
		t.Fatal("resume notice woke model")
	}
}
