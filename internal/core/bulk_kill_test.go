package core

import (
	"encoding/json"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestBulkKillReviewsDescendantsAndDoesNotKillThemTwice(t *testing.T) {
	w := newOrgWorld(t)
	_, m := w.goal(t, "ship importer", "/repo/august")
	w.spawn("worker", m.Session)
	w.spawn("nested", "worker")
	w.spawn("other", "")
	p, err := w.core.PlanKillSelection(w.board(t), []string{"node:" + m.ID, "session:worker", "node:" + m.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Sessions) != 3 || !strings.Contains(strings.Join(p.Affected, "\n"), "nested") {
		t.Fatalf("plan=%+v", p)
	}
	signalled(w)
	if _, err := w.core.ExecuteKillSelection(w.board(t), p); err != nil {
		t.Fatal(err)
	}
	if len(w.launches.forgot) != 3 {
		t.Fatalf("stopped %v", w.launches.forgot)
	}
	if slices.Contains(w.launches.forgot, "other") {
		t.Fatal("unselected work stopped")
	}
}

func TestBulkKillRejectsNewDescendantsBeforeStoppingAnything(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "ship importer", "/repo/august")
	w.spawn("worker", m.Session)
	p, err := w.core.PlanKillSelection(w.board(t), []string{"node:" + m.ID})
	if err != nil {
		t.Fatal(err)
	}
	w.spawn("new-worker", m.Session)
	if _, err := w.core.ExecuteKillSelection(w.board(t), p); err == nil {
		t.Fatal("changed scope was accepted")
	}
	current, _ := w.core.Store.Goal(g.ID)
	if len(w.launches.forgot) != 0 || current.State != GoalActive {
		t.Fatalf("work changed despite rejected plan: %+v %v", current, w.launches.forgot)
	}
}

func TestBulkChiefKillLeavesReportsRunning(t *testing.T) {
	w := newOrgWorld(t)
	g, m := w.goal(t, "ship importer", "/repo/august")
	chief := w.chief(t, "data", m.ID)
	p, err := w.core.PlanKillSelection(w.board(t), []string{"node:" + chief.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range p.Sessions {
		if s.Key() == m.Session {
			t.Fatal("chief retirement would stop its report")
		}
	}
	signalled(w)
	if _, err := w.core.ExecuteKillSelection(w.board(t), p); err != nil {
		t.Fatal(err)
	}
	current, _ := w.core.Store.Goal(g.ID)
	if current.State != GoalActive {
		t.Fatal("report goal ended")
	}
}

type bulkTestRemotes struct {
	t             *testing.T
	worlds        map[string]*orgWorld
	beforeExecute func(string)
	calls         []string
}

func (r *bulkTestRemotes) Hosts() []string {
	var out []string
	for host := range r.worlds {
		out = append(out, host)
	}
	return out
}
func (r *bulkTestRemotes) Boards() []RemoteBoard              { return nil }
func (r *bulkTestRemotes) Attach(string, ...string) *exec.Cmd { return nil }
func (r *bulkTestRemotes) Run(host string, args ...string) (string, error) {
	r.calls = append(r.calls, host+" "+strings.Join(args[:2], " "))
	w := r.worlds[host]
	if len(args) != 3 || args[0] != "kill-selection" {
		return "", errors.New("unsupported command")
	}
	switch args[1] {
	case "plan":
		var refs []string
		if err := json.Unmarshal([]byte(args[2]), &refs); err != nil {
			return "", err
		}
		p, err := w.core.PlanKillSelection(w.board(r.t), refs)
		if err != nil {
			return "", err
		}
		out, err := json.Marshal(p)
		return string(out), err
	case "execute":
		if r.beforeExecute != nil {
			r.beforeExecute(host)
		}
		var p KillSelectionPlan
		if err := json.Unmarshal([]byte(args[2]), &p); err != nil {
			return "", err
		}
		return w.core.ExecuteKillSelection(w.board(r.t), p)
	}
	return "", errors.New("unsupported operation")
}

func TestBulkKillKeepsCollidingSessionIDsOnTheirSelectedHosts(t *testing.T) {
	origin := newOrgWorld(t)
	a := newOrgWorld(t)
	b := newOrgWorld(t)
	for _, w := range []*orgWorld{origin, a, b} {
		w.spawn("same-id", "")
		signalled(w)
	}
	remotes := &bulkTestRemotes{t: t, worlds: map[string]*orgWorld{"box-a": a, "box-b": b}}
	origin.core.Remotes = remotes
	board := origin.board(t)
	for host, w := range remotes.worlds {
		for _, s := range w.board(t).Sessions {
			s.Remote = host
			board.Sessions = append(board.Sessions, s)
		}
	}
	board.index = nil
	refs := []string{"session:same-id", "session:box-a/same-id", "session:box-b/same-id"}
	p, err := origin.core.PlanKillSelection(board, refs)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.SessionKeys) != 1 || len(p.Remotes) != 2 {
		t.Fatalf("aliased plan: %+v", p)
	}
	if _, err := origin.core.ExecuteKillSelection(board, p); err != nil {
		t.Fatal(err)
	}
	for _, w := range []*orgWorld{origin, a, b} {
		if len(w.launches.forgot) != 1 || w.launches.forgot[0] != "same-id" {
			t.Fatalf("wrong host effects: %v", w.launches.forgot)
		}
	}
}

func TestRemoteBulkKillRechecksDestinationBeforeAnyEffects(t *testing.T) {
	origin := newOrgWorld(t)
	destination := newOrgWorld(t)
	g, m := destination.goal(t, "ship importer", "/repo/august")
	destination.spawn("worker", m.Session)
	remotes := &bulkTestRemotes{t: t, worlds: map[string]*orgWorld{"box": destination}}
	origin.core.Remotes = remotes
	board := origin.board(t)
	n, _ := destination.board(t).Node(m.ID)
	n.Manager.Host = "box"
	n.Manager.ID = "box/" + m.ID
	board.Tree = append(board.Tree, n)
	p, err := origin.core.PlanKillSelection(board, []string{"node:box/" + m.ID})
	if err != nil {
		t.Fatal(err)
	}
	remotes.beforeExecute = func(string) { destination.spawn("new-worker", m.Session) }
	if _, err := origin.core.ExecuteKillSelection(board, p); err == nil {
		t.Fatal("destination changed scope was accepted")
	}
	current, _ := destination.core.Store.Goal(g.ID)
	if current.State != GoalActive || len(destination.launches.forgot) != 0 {
		t.Fatalf("unexpected effects: %+v %v", current, destination.launches.forgot)
	}
}
