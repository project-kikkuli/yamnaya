package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestKilledGoalsCollapseWithoutHidingContinuingWork(t *testing.T) {
	m := treeModel()
	killed := core.Node{Manager: core.Manager{ID: "ended", Name: "ended"}, Goal: &core.Goal{ID: "ended", State: core.GoalKilled, Ask: "old task"}, Children: []core.Node{{Manager: core.Manager{ID: "running", Name: "running"}, Goal: &core.Goal{ID: "running", State: core.GoalActive, Ask: "current task"}}}}
	m.board.Tree = []core.Node{killed}
	var heading row
	for _, r := range m.rows() {
		if r.node != nil && r.node.Manager.ID == "ended" {
			t.Fatal("killed row starts expanded")
		}
		if r.header == "KILLED (1)" {
			heading = r
		}
	}
	if heading.header == "" {
		t.Fatal("missing killed group")
	}
	visible := false
	for _, r := range m.rows() {
		if r.node != nil && r.node.Manager.ID == "running" {
			visible = true
		}
	}
	if !visible {
		t.Fatal("continuing child hidden by killed parent")
	}
	m.setFold(heading, false)
	visible = false
	for _, r := range m.rows() {
		if r.node != nil && r.node.Manager.ID == "ended" {
			visible = true
		}
	}
	if !visible {
		t.Fatal("killed group cannot expand")
	}
}

func TestSessionSelectionUsesStableIdentityAndShowsCount(t *testing.T) {
	m := treeModel()
	m = treeSelect(t, m, "session:lead")
	m = press(t, m, "space")
	if !m.killPicked["session:lead"] {
		t.Fatalf("selection=%v", m.killPicked)
	}
	if !strings.Contains(m.selectionHint(), "1 selected") {
		t.Fatal(m.selectionHint())
	}
	m = press(t, m, "space")
	if len(m.killPicked) != 0 {
		t.Fatal("selection did not toggle")
	}
}

func TestObservedTimeDistinguishesMissingAndActualWake(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	if observedTime(now, time.Time{}) != "not observed" {
		t.Fatal("invented delivery time")
	}
	got := observedTime(now, now.Add(-time.Minute))
	if !strings.Contains(got, now.Add(-time.Minute).Local().Format("15:04:05")) || !strings.Contains(got, "1m") {
		t.Fatalf("timestamp=%s", got)
	}
}

func TestNestedKilledGoalsKeepLiveDescendantsVisible(t *testing.T) {
	m := treeModel()
	active := core.Node{Manager: core.Manager{ID: "active", Name: "active"}, Goal: &core.Goal{ID: "active", State: core.GoalActive}}
	inner := core.Node{Manager: core.Manager{ID: "inner", Name: "inner"}, Goal: &core.Goal{ID: "inner", State: core.GoalKilled}, Children: []core.Node{active}}
	outer := core.Node{Manager: core.Manager{ID: "outer", Name: "outer"}, Goal: &core.Goal{ID: "outer", State: core.GoalKilled}, Children: []core.Node{inner}}
	m.board.Tree = []core.Node{outer}
	live, count := false, false
	for _, r := range m.rows() {
		if r.node != nil && r.node.Manager.ID == "active" {
			live = true
		}
		if r.header == "KILLED (2)" {
			count = true
		}
	}
	if !live || !count {
		t.Fatalf("active=%v accurate killed count=%v", live, count)
	}
}

func TestBulkSessionIdentityIncludesHost(t *testing.T) {
	for _, host := range []string{"", "box-a", "box-b"} {
		live := core.Live{Session: core.Session{ID: "same-id"}, Remote: host}
		expected := "session:same-id"
		if host != "" {
			expected = "session:" + host + "/same-id"
		}
		if got := bulkRowRef(row{session: &live}); got != expected {
			t.Fatalf("host=%s selection=%s", host, got)
		}
	}
}
