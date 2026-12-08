package core

import (
	"errors"
	"fmt"
	"testing"
)

func TestARelaunchThatFindsItsManagerRunningOrDownKeepsItsMessagesAndTellsTheOwnerOncePerOutage(t *testing.T) {
	running := fmt.Errorf("wt-mgr is running; ym open wt-mgr: %w", ErrRunning)
	down := errors.New("worktree gone")
	for _, c := range []struct {
		name string
		// failures is Supervise's count of launches in a row before each attempt; err is what each resume meets.
		failures []int
		err      error
		notified int
	}{
		{"its agent still runs", []int{1, 1}, running, 0},
		{"it stays down through an outage", []int{1, 2, 3}, down, 1},
		{"it goes down again after staying up", []int{1, 2, 1}, down, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, r := resumeWorld(t)
			_, m := w.goal(t, "ship the importer", "/repo/august")
			o, err := w.core.LoadOrg()
			if err != nil {
				t.Fatal(err)
			}
			m = o.Managers[m.ID]
			if m.Session == "" {
				m.Session = "mgr-session"
				r.state(m.Session, "gone")
				if err := w.core.Store.SaveManager(m); err != nil {
					t.Fatal(err)
				}
				o, _ = w.core.LoadOrg()
			}
			r.fail[m.Session] = c.err
			if _, err := w.core.Store.AddMessage(m.Session, "the owner's note", MsgPending); err != nil {
				t.Fatal(err)
			}
			notified := 0
			w.core.Notify = func(string, string) error { notified++; return nil }
			for _, f := range c.failures {
				m.Failures = f
				if err := w.core.Store.SaveManager(m); err != nil {
					t.Fatal(err)
				}
				m = w.core.relaunch(Board{}, o, m)
			}
			pending, err := w.core.Store.PendingMessages()
			if err != nil {
				t.Fatal(err)
			}
			if len(pending) != 1 {
				t.Fatalf("pending %+v: the owner's note must wait for a session that takes it in", pending)
			}
			if notified != c.notified {
				t.Fatalf("notified %d times, want %d", notified, c.notified)
			}
		})
	}
}
