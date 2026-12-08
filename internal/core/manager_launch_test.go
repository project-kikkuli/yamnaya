package core

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func deferAll(reason string) func(NewLaunch) error {
	return func(NewLaunch) error { return &LaunchDeferred{Reason: reason} }
}

func queuedManagers(t *testing.T, w *orgWorld) []PendingLaunch {
	t.Helper()
	queue, err := w.core.LaunchQueue()
	if err != nil {
		t.Fatal(err)
	}
	var out []PendingLaunch
	for _, p := range queue {
		if p.Manager != "" {
			out = append(out, p)
		}
	}
	return out
}

func TestDeferredManagerWaitsOnceInTheLaunchQueueUntilAdmitted(t *testing.T) {
	for _, route := range []string{"new goal", "relaunch", "ended session"} {
		t.Run(route, func(t *testing.T) {
			w := newOrgWorld(t)
			var m Manager
			switch route {
			case "new goal":
				w.core.LaunchAdmission = deferAll("memory pressure")
				var err error
				if _, m, err = w.core.NewGoalNamed("queued", "work", "/repo/app", "claude", ""); err != nil {
					t.Fatal(err)
				}
			case "relaunch":
				_, m = w.goal(t, "work", "/repo/app")
				w.core.LaunchAdmission = deferAll("memory pressure")
				if _, err := w.core.ReplaceManager(w.board(t), m.ID); err == nil {
					t.Fatal("deferred relaunch reported success")
				}
			case "ended session":
				_, m = w.goal(t, "work", "/repo/app")
				w.stop(m.Session)
				w.clock = w.clock.Add(StartGrace)
				w.core.LaunchAdmission = deferAll("memory pressure")
			}
			for range 3 {
				w.clock = w.clock.Add(ResumePace)
				w.supervise(t)
			}
			if _, err := w.core.ReplaceManager(w.board(t), m.ID); err == nil {
				t.Fatal("deferred relaunch reported success")
			}
			queued := queuedManagers(t, w)
			if len(queued) != 1 || queued[0].Manager != m.ID || queued[0].Launch.Slug != m.Shown() || queued[0].Reason != "memory pressure" {
				t.Fatalf("queue %+v", queued)
			}
			place, total, err := w.core.ManagerLaunchPlace(m.ID)
			if err != nil || place != 1 || total != 1 {
				t.Fatalf("place %d of %d, %v", place, total, err)
			}
			before := len(w.launches.starts)
			w.core.LaunchAdmission = nil
			w.supervise(t)
			stored, err := w.core.Store.Manager(m.ID)
			if err != nil || len(w.launches.starts) != before+1 || stored.LastError != "" || stored.Session == "" {
				t.Fatalf("manager %+v after %d starts, %v", stored, len(w.launches.starts)-before, err)
			}
			if queued := queuedManagers(t, w); len(queued) != 0 {
				t.Fatalf("admitted manager still queued: %+v", queued)
			}
		})
	}
}

func TestEndingAGoalTakesItsManagerOutOfTheLaunchQueue(t *testing.T) {
	for _, state := range []string{GoalDropped, GoalKilled, GoalDone} {
		t.Run(state, func(t *testing.T) {
			w := newOrgWorld(t)
			w.core.LaunchAdmission = deferAll("processor load")
			g, _, err := w.core.NewGoalNamed("queued", "work", "/repo/app", "claude", "")
			if err != nil {
				t.Fatal(err)
			}
			if len(queuedManagers(t, w)) != 1 {
				t.Fatal("deferred manager was not queued")
			}
			g, err = w.core.Store.Goal(g.ID)
			if err != nil {
				t.Fatal(err)
			}
			g.State, g.DoneAt = state, w.clock
			if err := w.core.Store.SaveGoal(g); err != nil {
				t.Fatal(err)
			}
			if queued := queuedManagers(t, w); len(queued) != 0 {
				t.Fatalf("ended goal's manager still queued: %+v", queued)
			}
			w.core.LaunchAdmission = nil
			before := len(w.launches.starts)
			w.supervise(t)
			if len(w.launches.starts) != before {
				t.Fatal("ended goal's manager launched")
			}
		})
	}
}

func TestLaunchQueueAdmitsByQueueTimeWithAManagerAheadOfItsWorkers(t *testing.T) {
	for _, tc := range []struct {
		name string
		// otherFirst queues the other goal's worker before this goal's worker and manager.
		otherFirst bool
		want       []string
	}{
		{name: "manager queued after its worker goes first", want: []string{"manager", "own-worker", "other-worker"}},
		{name: "earlier work of another goal keeps its place", otherFirst: true, want: []string{"other-worker", "manager", "own-worker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newOrgWorld(t)
			_, own := w.goal(t, "own work", "/repo/app")
			_, other := w.goal(t, "other work", "/repo/app")
			w.core.LaunchAdmission = deferAll("memory pressure")
			queue := func(parent Manager, source string) {
				w.clock = w.clock.Add(time.Second)
				if _, err := w.core.StartNew(NewLaunch{Parent: parent.Session, Repo: "/repo/app", Prompt: source, Source: source, Session: source}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.otherFirst {
				queue(other, "other-worker")
			}
			queue(own, "own-worker")
			if !tc.otherFirst {
				queue(other, "other-worker")
			}
			w.clock = w.clock.Add(time.Second)
			if _, err := w.core.ReplaceManager(w.board(t), own.ID); err == nil {
				t.Fatal("deferred relaunch reported success")
			}
			w.core.LaunchAdmission = nil
			var got []string
			for range tc.want {
				before := len(w.launches.starts)
				if err := w.core.DrainLaunches(w.board(t)); err != nil {
					t.Fatal(err)
				}
				if len(w.launches.starts) != before+1 {
					t.Fatalf("drain started %d", len(w.launches.starts)-before)
				}
				started := w.launches.starts[before]
				if started.Source == "" {
					got = append(got, "manager")
				} else {
					got = append(got, started.Source)
				}
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("admitted %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDeferredManagersStartInQueueOrderAsCapacityFrees(t *testing.T) {
	w := newOrgWorld(t)
	var managers []Manager
	for _, ask := range []string{"first", "second", "third"} {
		_, m := w.goal(t, ask, "/repo/app")
		managers = append(managers, m)
	}
	w.core.LaunchAdmission = deferAll("memory pressure")
	for _, m := range managers {
		w.stop(m.Session)
	}
	w.clock = w.clock.Add(StartGrace)
	w.supervise(t)
	open := false
	w.core.LaunchAdmission = func(NewLaunch) error {
		if open {
			return nil
		}
		return &LaunchDeferred{Reason: "memory pressure"}
	}
	var order []string
	for pass := 0; pass < 12 && len(order) < len(managers); pass++ {
		open = pass%2 == 1
		w.clock = w.clock.Add(ResumePace)
		before := len(w.launches.starts)
		w.supervise(t)
		for _, n := range w.launches.starts[before:] {
			order = append(order, n.Slug)
		}
	}
	want := []string{managers[0].Shown(), managers[1].Shown(), managers[2].Shown()}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("started %v, want %v", order, want)
	}
}

func TestDrainRefreshesWhyALaunchWaits(t *testing.T) {
	for _, kind := range []string{"manager", "worker"} {
		t.Run(kind, func(t *testing.T) {
			w := newOrgWorld(t)
			w.core.LaunchAdmission = deferAll("swap 6.7 GiB")
			if kind == "manager" {
				if _, _, err := w.core.NewGoalNamed("queued", "work", "/repo/app", "claude", ""); err != nil {
					t.Fatal(err)
				}
			} else if _, err := w.core.StartNew(NewLaunch{Repo: "/repo/app", Prompt: "work", Source: "queued-worker", Session: "queued-worker"}); err != nil {
				t.Fatal(err)
			}
			for _, reason := range []string{"swap 5.9 GiB", "filesystem 9% free"} {
				w.clock = w.clock.Add(time.Minute)
				w.core.LaunchAdmission = deferAll(reason)
				if err := w.core.DrainLaunches(w.board(t)); err != nil {
					t.Fatal(err)
				}
				queue, err := w.core.LaunchQueue()
				if err != nil || len(queue) != 1 || queue[0].Reason != reason || !queue[0].Checked.Equal(w.clock) {
					t.Fatalf("queue %+v, %v", queue, err)
				}
			}
		})
	}
}

func TestLaunchWithWorkQueuedAheadWaitsItsTurn(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		starts bool
	}{
		{kind: "worker"},
		{kind: "new goal"},
		{kind: "relaunch of a down manager"},
		{kind: "relaunch of a running manager", starts: true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			w := newOrgWorld(t)
			_, existing := w.goal(t, "existing", "/repo/app")
			if tc.kind == "relaunch of a down manager" {
				w.stop(existing.Session)
			}
			w.core.LaunchAdmission = deferAll("memory pressure")
			if _, err := w.core.StartNew(NewLaunch{Repo: "/repo/app", Prompt: "first", Source: "first", Session: "first"}); err != nil {
				t.Fatal(err)
			}
			w.core.LaunchAdmission = nil
			w.clock = w.clock.Add(time.Second)
			before := len(w.launches.starts)
			var err error
			switch tc.kind {
			case "worker":
				_, err = w.core.StartNew(NewLaunch{Repo: "/repo/app", Prompt: "second", Source: "second", Session: "second"})
			case "new goal":
				_, _, err = w.core.NewGoalNamed("later", "later work", "/repo/app", "claude", "")
			default:
				_, err = w.core.ReplaceManager(w.board(t), existing.ID)
				if !tc.starts && err == nil {
					t.Fatal("relaunch behind queued work reported success")
				}
				if !tc.starts {
					err = nil
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if started := len(w.launches.starts) - before; started != map[bool]int{true: 1, false: 0}[tc.starts] {
				t.Fatalf("started %d", started)
			}
			queue, err := w.core.LaunchQueue()
			want := map[bool]int{true: 1, false: 2}[tc.starts]
			if err != nil || len(queue) != want || queue[0].Launch.Source != "first" {
				t.Fatalf("queue %+v, %v", queue, err)
			}
		})
	}
}

func TestOwnerRelaunchOfAQueuedManagerStartsOneSession(t *testing.T) {
	for _, first := range []string{"owner", "drain", "owner between the drain's read and admit"} {
		t.Run(first+" first", func(t *testing.T) {
			w := newOrgWorld(t)
			w.core.LaunchAdmission = deferAll("memory pressure")
			_, m, err := w.core.NewGoalNamed("queued", "work", "/repo/app", "claude", "")
			if err != nil {
				t.Fatal(err)
			}
			stale := w.board(t)
			w.core.LaunchAdmission = nil
			before := len(w.launches.starts)
			if first == "owner between the drain's read and admit" {
				queue, err := w.core.LaunchQueue()
				if err != nil || len(queue) != 1 {
					t.Fatalf("queue %+v, %v", queue, err)
				}
				if _, err := w.core.ReplaceManager(w.board(t), m.ID); err != nil {
					t.Fatal(err)
				}
				if err := w.core.admitManager(stale, queue[0]); err != nil {
					t.Fatal(err)
				}
			} else if first == "owner" {
				if _, err := w.core.ReplaceManager(w.board(t), m.ID); err != nil {
					t.Fatal(err)
				}
				if err := w.core.DrainLaunches(stale); err != nil {
					t.Fatal(err)
				}
			} else {
				var ownerErr error
				w.launches.during = func() { _, ownerErr = w.core.ReplaceManager(stale, m.ID) }
				if err := w.core.DrainLaunches(stale); err != nil {
					t.Fatal(err)
				}
				if ownerErr == nil {
					t.Fatal("owner relaunch during the drain's start reported a second start")
				}
			}
			if got := len(w.launches.starts) - before; got != 1 {
				t.Fatalf("started %d sessions", got)
			}
			if queued := queuedManagers(t, w); len(queued) != 0 {
				t.Fatalf("started manager still queued: %+v", queued)
			}
		})
	}
}

func TestQueuedManagerLeavesTheQueueWhenItNoLongerNeedsALaunch(t *testing.T) {
	for _, why := range []string{"back by other means", "retired chief"} {
		t.Run(why, func(t *testing.T) {
			w := newOrgWorld(t)
			var m Manager
			if why == "retired chief" {
				m = w.chief(t, "ops")
			} else {
				_, m = w.goal(t, "work", "/repo/app")
			}
			w.stop(m.Session)
			w.clock = w.clock.Add(StartGrace)
			w.core.LaunchAdmission = deferAll("memory pressure")
			w.supervise(t)
			if len(queuedManagers(t, w)) != 1 {
				t.Fatal("down manager was not queued")
			}
			before := len(w.launches.starts)
			if why == "retired chief" {
				stored, err := w.core.Store.Manager(m.ID)
				if err != nil {
					t.Fatal(err)
				}
				stored.Retired = true
				if err := w.core.Store.SaveManager(stored); err != nil {
					t.Fatal(err)
				}
			} else {
				w.spawn(m.Session, "")
				w.supervise(t)
			}
			if queued := queuedManagers(t, w); len(queued) != 0 {
				t.Fatalf("queue %+v", queued)
			}
			w.core.LaunchAdmission = nil
			w.supervise(t)
			if len(w.launches.starts) != before {
				t.Fatal("manager that needs no launch was started")
			}
		})
	}
}

func TestLaunchRequestsQueuedBeforeManagerLaunchesStillLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ym.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE ym_pending_launches (id TEXT PRIMARY KEY, body TEXT NOT NULL, state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '', result TEXT NOT NULL DEFAULT '', created TEXT NOT NULL);
INSERT INTO ym_pending_launches(id,body,state,reason,created) VALUES('legacy','{"Repo":"/repo/app","Source":"legacy"}','pending','memory pressure','2026-12-03T17:48:28Z')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	pending, err := store.PendingLaunches()
	if err != nil || len(pending) != 1 || pending[0].Manager != "" || pending[0].Launch.Source != "legacy" || !pending[0].Checked.IsZero() || pending[0].Created.IsZero() {
		t.Fatalf("pending %+v, %v", pending, err)
	}
}

func TestRetriedWorkerWaitsForItsQueuedManager(t *testing.T) {
	for _, managerDown := range []bool{false, true} {
		t.Run(map[bool]string{false: "manager alive", true: "manager queued"}[managerDown], func(t *testing.T) {
			w := newOrgWorld(t)
			_, m := w.goal(t, "work", "/repo/app")
			w.launches.fail = fmt.Errorf("native startup refused")
			if _, err := w.core.StartNew(NewLaunch{Parent: m.Session, Repo: "/repo/app", Prompt: "work", Source: "worker", Session: "worker"}); err == nil {
				t.Fatal("startup failure was hidden")
			}
			pending, err := w.core.LaunchQueue()
			if err != nil || len(pending) != 1 {
				t.Fatalf("queue %+v, %v", pending, err)
			}
			w.launches.fail = nil
			if managerDown {
				w.stop(m.Session)
				w.clock = w.clock.Add(StartGrace)
				w.core.LaunchAdmission = deferAll("memory pressure")
				w.supervise(t)
			}
			w.core.LaunchAdmission = nil
			before := len(w.launches.starts)
			if _, err := w.core.RetryLaunch(pending[0].ID); err != nil {
				t.Fatal(err)
			}
			if managerDown {
				if len(w.launches.starts) != before {
					t.Fatal("worker started before its queued manager")
				}
				for range 2 {
					if err := w.core.DrainLaunches(w.board(t)); err != nil {
						t.Fatal(err)
					}
				}
				if len(w.launches.starts) != before+2 || w.launches.starts[before].Slug != m.Shown() {
					t.Fatal("manager did not precede its worker")
				}
			} else if len(w.launches.starts) != before+1 {
				t.Fatal("worker with a live manager did not start")
			}
		})
	}
}

func TestMovingAQueuedManagerPreservesItsManagerLaunch(t *testing.T) {
	f, _ := remoteWorkFleet(t)
	f.a.core.LaunchAdmission = deferAll("memory pressure")
	_, m := f.a.goal(t, "work", "/repo/app")
	queue, err := f.a.core.LaunchQueue()
	if err != nil || len(queue) != 1 {
		t.Fatalf("queue %+v, %v", queue, err)
	}
	f.b.core.RunSelf = func(args ...string) (string, error) {
		t.Errorf("manager move sent worker command: %v", args)
		return "started worker", nil
	}
	if _, err := f.a.core.MoveLaunch(queue[0].ID, "b"); err == nil {
		t.Fatal("worker move accepted a manager launch")
	}
	queue, err = f.a.core.LaunchQueue()
	if err != nil || len(queue) != 1 || queue[0].Manager != m.ID || len(f.b.launches.starts) != 0 {
		t.Fatalf("manager launch changed: %+v, remote starts %d, %v", queue, len(f.b.launches.starts), err)
	}
}

func TestWaitingWorkDoesNotReleaseAnActiveManagerClaim(t *testing.T) {
	for _, otherWork := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty queue", true: "worker waiting"}[otherWork], func(t *testing.T) {
			w := newOrgWorld(t)
			w.core.LaunchAdmission = deferAll("memory pressure")
			_, m := w.goal(t, "work", "/repo/app")
			stale := w.board(t)
			w.core.LaunchAdmission = nil
			before := len(w.launches.starts)
			w.launches.during = func() {
				if otherWork {
					w.core.LaunchAdmission = deferAll("memory pressure")
					if _, err := w.core.StartNew(NewLaunch{Repo: "/repo/app", Prompt: "worker", Source: "worker", Session: "worker"}); err != nil {
						t.Fatal(err)
					}
					w.core.LaunchAdmission = nil
				}
				if _, err := w.core.ReplaceManager(stale, m.ID); err == nil {
					t.Fatal("concurrent relaunch accepted an active claim")
				}
				var state string
				if err := w.core.Store.db.QueryRow(`SELECT state FROM ym_pending_launches WHERE id=?`, managerLaunchID(m.ID)).Scan(&state); err != nil || state != "admitting" {
					t.Fatalf("active claim became %q: %v", state, err)
				}
			}
			if err := w.core.DrainLaunches(stale); err != nil {
				t.Fatal(err)
			}
			if len(w.launches.starts) != before+1 {
				t.Fatal("manager started more than once")
			}
		})
	}
}

func TestCapacityRefusalDuringManagerResumeKeepsItsQueuePosition(t *testing.T) {
	w, r := resumeWorld(t)
	_, m := w.goal(t, "work", "/repo/app")
	w.stop(m.Session)
	w.clock = w.clock.Add(StartGrace)
	w.core.LaunchAdmission = deferAll("memory pressure")
	w.supervise(t)
	before := queuedManagers(t, w)[0]
	w.clock = w.clock.Add(time.Second)
	w.core.LaunchAdmission = nil
	r.fail[m.Session] = &LaunchDeferred{Reason: "memory pressure changed"}
	if err := w.core.DrainLaunches(w.board(t)); err != nil {
		t.Fatal(err)
	}
	after := queuedManagers(t, w)
	stored, err := w.core.Store.Manager(m.ID)
	if err != nil || len(after) != 1 || !after[0].Created.Equal(before.Created) || stored.Failures != m.Failures || !stored.NextAttempt.IsZero() {
		t.Fatalf("capacity refusal lost queue position or charged failure: queue %+v, manager %+v, %v", after, stored, err)
	}
}

func TestExpiredManagerClaimCannotSettleANewerAttempt(t *testing.T) {
	for _, result := range []string{"started", "failed", "deferred"} {
		t.Run(result, func(t *testing.T) {
			w := newOrgWorld(t)
			w.core.LaunchAdmission = deferAll("memory pressure")
			_, m := w.goal(t, "work", "/repo/app")
			first, err := w.core.Store.claimManagerLaunch(m, w.clock, true)
			if err != nil || first == 0 {
				t.Fatalf("first claim %d: %v", first, err)
			}
			w.clock = w.clock.Add(StartGrace)
			second, err := w.core.Store.claimManagerLaunch(m, w.clock, true)
			if err != nil || second <= first {
				t.Fatalf("second claim %d: %v", second, err)
			}
			switch result {
			case "started":
				err = w.core.Store.settleManagerLaunch(m.ID, "", first)
			case "failed":
				err = w.core.Store.settleManagerLaunch(m.ID, "old failure", first)
			case "deferred":
				err = w.core.Store.deferManagerLaunch(m, "old pressure", w.clock, first)
			}
			if err != nil {
				t.Fatal(err)
			}
			var state string
			var attempt int
			if err := w.core.Store.db.QueryRow(`SELECT state,attempt FROM ym_pending_launches WHERE id=?`, managerLaunchID(m.ID)).Scan(&state, &attempt); err != nil || state != "admitting" || attempt != second {
				t.Fatalf("new claim changed to %q attempt %d: %v", state, attempt, err)
			}
			if err := w.core.Store.settleManagerLaunch(m.ID, "", second); err != nil {
				t.Fatal(err)
			}
			if err := w.core.Store.db.QueryRow(`SELECT state FROM ym_pending_launches WHERE id=?`, managerLaunchID(m.ID)).Scan(&state); err != nil || state != "started" {
				t.Fatalf("current claim did not settle: %q, %v", state, err)
			}
		})
	}
}

func TestManagerOperationKeepsOwnershipPastClaimExpiry(t *testing.T) {
	for _, result := range []string{"success", "failure", "capacity refusal"} {
		t.Run(result, func(t *testing.T) {
			w := newOrgWorld(t)
			w.core.LaunchAdmission = deferAll("memory pressure")
			_, m := w.goal(t, "work", "/repo/app")
			w.core.LaunchAdmission = nil
			before := len(w.launches.starts)
			w.launches.during = func() {
				w.clock = w.clock.Add(StartGrace + time.Second)
				w.supervise(t)
				if _, err := w.core.ReplaceManager(w.board(t), m.ID); err == nil {
					t.Fatal("live operation lost ownership at lease expiry")
				}
				var state string
				if err := w.core.Store.db.QueryRow(`SELECT state FROM ym_pending_launches WHERE id=?`, managerLaunchID(m.ID)).Scan(&state); err != nil || state != "admitting" {
					t.Fatalf("live operation claim changed to %q: %v", state, err)
				}
				switch result {
				case "failure":
					w.launches.fail = fmt.Errorf("native launch failed")
				case "capacity refusal":
					w.launches.fail = &LaunchDeferred{Reason: "pressure returned"}
				}
			}
			if err := w.core.DrainLaunches(w.board(t)); err != nil {
				t.Fatal(err)
			}
			if len(w.launches.starts) != before+1 {
				t.Fatal("expired live operation started another manager")
			}
			var state string
			want := map[string]string{"success": "started", "failure": "failed", "capacity refusal": "pending"}[result]
			if err := w.core.Store.db.QueryRow(`SELECT state FROM ym_pending_launches WHERE id=?`, managerLaunchID(m.ID)).Scan(&state); err != nil || state != want {
				t.Fatalf("late result state %q, want %q: %v", state, want, err)
			}
		})
	}
}

func TestManagerLifecycleWaitsForItsLaunchOperation(t *testing.T) {
	for _, operation := range []string{"close goal", "kill goal", "retire chief"} {
		t.Run(operation, func(t *testing.T) {
			w := newOrgWorld(t)
			var m Manager
			if operation == "retire chief" {
				m = w.chief(t, "ops")
			} else {
				_, m = w.goal(t, "work", "/repo/app")
			}
			w.stop(m.Session)
			w.clock = w.clock.Add(StartGrace)
			w.core.LaunchAdmission = deferAll("pressure")
			w.supervise(t)
			w.core.LaunchAdmission = nil
			end := func() error {
				if operation == "close goal" {
					_, err := w.core.CloseGoal(w.board(t), CloseOrder{Ref: m.ID, Author: Owner, As: CloseAbandoned, Why: "work ended"})
					return err
				}
				_, err := w.core.KillGoal(w.board(t), m.ID)
				return err
			}
			w.launches.during = func() {
				if err := end(); err == nil {
					t.Fatal("lifecycle mutation overlapped launch completion")
				}
			}
			if err := w.core.DrainLaunches(w.board(t)); err != nil {
				t.Fatal(err)
			}
			if err := end(); err != nil {
				t.Fatal(err)
			}
			stored, err := w.core.Store.Manager(m.ID)
			if err != nil || operation == "retire chief" && !stored.Retired {
				t.Fatalf("manager %+v: %v", stored, err)
			}
			if _, alive := w.board(t).Session(stored.Session); alive {
				t.Fatal("ended manager still runs")
			}
		})
	}
}

func TestAliasReconciliationDoesNotOverwriteAnActiveLaunch(t *testing.T) {
	w := newOrgWorld(t)
	_, m := w.goal(t, "work", "/repo/app")
	w.stop(m.Session)
	w.clock = w.clock.Add(StartGrace)
	w.core.LaunchAdmission = deferAll("pressure")
	w.supervise(t)
	w.core.LaunchAdmission = nil
	w.launches.during = func() {
		w.claude.next = map[string]string{m.Session: "alias"}
		w.spawn("alias", "")
		w.supervise(t)
		stored, err := w.core.Store.Manager(m.ID)
		if err != nil || stored.Session != m.Session {
			t.Fatalf("alias overwrote active launch: %+v, %v", stored, err)
		}
	}
	if err := w.core.DrainLaunches(w.board(t)); err != nil {
		t.Fatal(err)
	}
}

func TestStaleLiveBoardCannotRelaunchAnEndedManager(t *testing.T) {
	for _, operation := range []string{"close goal", "kill goal", "retire chief"} {
		t.Run(operation, func(t *testing.T) {
			w := newOrgWorld(t)
			var m Manager
			if operation == "retire chief" {
				m = w.chief(t, "ops")
			} else {
				_, m = w.goal(t, "work", "/repo/app")
			}
			stale := w.board(t)
			if operation == "close goal" {
				if _, err := w.core.CloseGoal(stale, CloseOrder{Ref: m.ID, Author: Owner, As: CloseAbandoned, Why: "work ended"}); err != nil {
					t.Fatal(err)
				}
			} else if _, err := w.core.KillGoal(stale, m.ID); err != nil {
				t.Fatal(err)
			}
			storedBefore, err := w.core.Store.Manager(m.ID)
			if err != nil {
				t.Fatal(err)
			}
			before := len(w.launches.starts)
			if _, err := w.core.ReplaceManager(stale, m.ID); err == nil {
				t.Fatal("ended manager relaunched from stale live board")
			}
			storedAfter, err := w.core.Store.Manager(m.ID)
			if err != nil || storedAfter != storedBefore {
				t.Fatalf("ended manager changed: before %+v, after %+v: %v", storedBefore, storedAfter, err)
			}
			if len(w.launches.starts) != before {
				t.Fatal("ended manager started a new session")
			}
		})
	}
}
