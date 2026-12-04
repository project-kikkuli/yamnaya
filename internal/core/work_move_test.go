package core

import "testing"

func TestAMovedWorkersAssignmentFollowsItAndItsReportReachesTheManager(t *testing.T) {
	for _, to := range []string{"c", "a"} {
		t.Run("b to "+to, func(t *testing.T) {
			f, repo := remoteWorkFleet(t)
			g, m := f.a.goal(t, "moved work", "/repo/app")
			if _, err := f.a.core.StartNew(NewLaunch{Parent: m.Session, Repo: repo, Prompt: "work", Session: "worker", Source: "root"}); err != nil {
				t.Fatal(err)
			}
			syncWork(t, f)
			before, err := f.a.core.Store.Assignments(g.ID)
			if err != nil || len(before) != 1 || before[0].Session != "b/worker" {
				t.Fatalf("work did not bind on b: %+v %v", before, err)
			}
			id := before[0].ID
			there := map[string]*orgWorld{"a": f.a, "c": f.c}[to]
			w, err := f.b.core.CarryWork(id)
			if err != nil || w == nil {
				t.Fatalf("b carries no work for %s: %v", id, err)
			}
			if err := there.core.ArriveWork(*w, "b"); err != nil {
				t.Fatal(err)
			}
			if err := f.b.core.LeftWork(*w, to); err != nil {
				t.Fatal(err)
			}
			syncWork(t, f)
			if err := there.core.SettleAssignment(id, "worker", ""); err != nil {
				t.Fatalf("the moved worker's assignment does not settle on %s, so ym kill fails there: %v", to, err)
			}
			want := "c/worker"
			if to == "a" {
				want = "worker"
			}
			if now, _ := f.a.core.Store.Assignments(g.ID); now[0].Session != want {
				t.Fatalf("the goal's host binds the work to %s, want %s", now[0].Session, want)
			}
			if _, err := there.core.ReportAssignment("worker", id, "done where it moved"); err != nil {
				t.Fatal(err)
			}
			syncWork(t, f)
			if now, _ := f.a.core.Store.Assignments(g.ID); now[0].Report == 0 {
				t.Fatal("the moved worker's report did not reach the manager")
			}
		})
	}
}
