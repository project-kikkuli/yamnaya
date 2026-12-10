package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestBacklogIsCollapsedSearchableAndOpensWithoutStartingWork(t *testing.T) {
	for _, key := range []string{"enter", "o"} {
		t.Run(key, func(t *testing.T) {
			m := treeModel()
			m.board.At = time.Now()
			url := "https://github.com/o/app/pull/42"
			m.board.Backlog = []core.PRBacklog{{URL: url, Title: "Recover lost widget"}, {URL: "https://github.com/o/app/pull/43", Title: "Other work"}}
			for _, r := range m.rows() {
				if r.backlog != nil {
					t.Fatal("backlog expanded by default")
				}
			}
			m.filter = "lost widget"
			var found bool
			for _, r := range m.rows() {
				if r.backlog != nil {
					if r.backlog.URL != url {
						t.Fatal("unmatched PR visible")
					}
					found = true
				}
			}
			if !found {
				t.Fatal("filter did not expose matching PR")
			}
			var opened string
			m.openURL = func(u string) error { opened = u; return nil }
			m = treeSelect(t, m, "backlog:"+url)
			before := len(m.board.Needs)
			next, cmd := m.Update(keyOf(key))
			m = next.(Model)
			if cmd == nil {
				t.Fatal("opening returned no command")
			}
			cmd()
			if opened != url {
				t.Fatalf("opened %q", opened)
			}
			if len(m.board.Needs) != before {
				t.Fatal("backlog created an owner action")
			}
			if !strings.Contains(m.treeText(row{backlog: &m.board.Backlog[0]}), "checks unknown") {
				t.Fatal("missing unknown check state")
			}
		})
	}
}

func TestBacklogSectionIsReachedByTabAndExpandedByRight(t *testing.T) {
	m := treeModel()
	m.board.Backlog = []core.PRBacklog{{URL: "https://github.com/o/app/pull/42", Title: "Retained work"}}
	m = treeSelect(t, m, "heading:sessions")
	m = press(t, m, "tab")
	if got := rowKey(m.rows()[m.cursor]); got != "heading:backlog" {
		t.Fatalf("tab reached %s", got)
	}
	m = press(t, m, "right")
	for _, r := range m.rows() {
		if r.backlog != nil {
			return
		}
	}
	t.Fatal("right did not expose backlog")
}
