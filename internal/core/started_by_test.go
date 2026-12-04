package core

import (
	"slices"
	"testing"
)

func TestOnlySessionsTheOwnerStartedCountAsTheOwners(t *testing.T) {
	w := newOrgWorld(t)
	if err := w.core.Store.setRelaySelf(RelaySelf{Name: "a"}); err != nil {
		t.Fatal(err)
	}
	_, mgr := w.goal(t, "ship it", "/repo/august")
	_, movedMgr := w.goal(t, "move it", "/repo/august")
	w.stop(movedMgr.Session)
	w.launches.launched = append(w.launches.launched, Launched{Session: movedMgr.Session, State: "landed", MovedTo: "box"})
	w.spawn("mine", "")
	w.spawn("owner-host-worker", RemoteKey("box", "box-mgr"))
	live := func(id, parent, project string) Live {
		return Live{Session: Session{Harness: "claude", ID: id, Parent: parent, Status: Busy}, Project: project}
	}
	w.core.Remotes, w.core.ShowRemotes = &fakeRemotes{boards: []RemoteBoard{
		{Host: "box", Self: "box", Sessions: []Live{
			live("box-mgr", "", "box-mgr"),
			live(movedMgr.Session, "", movedMgr.Session),
			live("of-local-mgr", RemoteKey("a", mgr.Session), RemoteKey("a", mgr.Session)),
			live("of-ended-goal", "box-mgr", "box-mgr"),
			live("of-far-mgr", RemoteKey("far", "far-mgr"), RemoteKey("far", "far-mgr")),
		},
			Managers:        []Manager{{ID: "mgr1", Role: RoleManager, Name: "port it", GoalID: "goal1", Session: "box-mgr"}},
			Goals:           []Goal{{ID: "goal1", Ask: "port it", ManagerID: "mgr1", State: GoalDone}},
			ManagerSessions: map[string]string{"box-mgr": "mgr1"}},
		{Host: "far", Self: "far", Sessions: []Live{live("far-mgr", "", "far-mgr")},
			Managers:        []Manager{{ID: "mgr1", Role: RoleManager, Name: "far work", GoalID: "goal1", Session: "far-mgr"}},
			Goals:           []Goal{{ID: "goal1", Ask: "far work", ManagerID: "mgr1", State: GoalActive}},
			ManagerSessions: map[string]string{"far-mgr": "mgr1"}},
	}}, true
	b := w.board(t)
	var owners []string
	for _, p := range b.Projects {
		if p.Shown() && p.Manager == "" && p.Verifier == nil {
			for _, s := range p.Sessions {
				owners = append(owners, sessionOn(s.Remote, s.Key()))
			}
		}
	}
	if !slices.Equal(owners, []string{"mine"}) {
		t.Errorf("sessions you started = %v, want only mine", owners)
	}
}
