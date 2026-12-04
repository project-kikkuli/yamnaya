package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestExpandedMessagesRemainReadableThroughTheirLastLine(t *testing.T) {
	for _, width := range []int{28, 48, 100} {
		for _, kind := range []string{"item", "session", "goal", "chief"} {
			t.Run(fmt.Sprintf("%s at %d columns", kind, width), func(t *testing.T) {
				m := navBoard(t)
				m.width, m.height = width, 24
				reason := strings.Repeat("Machine memory is busy. The selected login has allowance. ", 45) + " END_REASON"
				switching := &core.Switching{To: "claude-adaptive", Blocked: reason}
				session := core.Live{Session: core.Session{ID: "conversation", Harness: "claude", Title: "CareHub journey harness", Status: core.Waiting}, Switching: switching}
				m.board.Sessions = []core.Live{session}
				node := core.Node{Manager: core.Manager{ID: "manager", Name: "journey", Session: session.ID}, Goal: &core.Goal{ID: "goal", Ask: "Keep the harness working"}, Live: &session, Standing: core.StandQuiet}
				m.board.Tree = []core.Node{node}
				switch kind {
				case "item":
					m.mode, m.back = modeWhy, modeList
					m.why = &core.Item{ID: "D110", Kind: core.KindDecision, Question: reason, State: core.ItemOpen}
				case "session":
					m.mode, m.sess = modeSession, session.ID
				case "goal":
					m.mode, m.goal = modeGoal, node.Manager.ID
				case "chief":
					m.board.Tree[0].Goal = nil
					m.board.Tree[0].Manager.Role = core.RoleChief
					m.mode, m.chief = modeChief, node.Manager.ID
				}
				if strings.Contains(ansi.Strip(m.View().Content), "END_REASON") {
					t.Fatal("fixture does not extend beyond the first page")
				}
				reached := false
				for range 100 {
					m = press(t, m, "pgdown")
					v := ansi.Strip(m.View().Content)
					for _, line := range strings.Split(v, "\n") {
						if ansi.StringWidth(line) > width {
							t.Fatalf("line exceeds terminal: %q", line)
						}
					}
					if strings.Contains(v, "END_REASON") {
						reached = true
						break
					}
				}
				if !reached {
					t.Fatalf("last line inaccessible: %s", ansi.Strip(m.View().Content))
				}
				if !strings.Contains(ansi.Strip(m.View().Content), "pgup") {
					t.Fatal("paging is not discoverable")
				}
				for range 100 {
					m = press(t, m, "pgup")
				}
				if m.scrollY != 0 {
					t.Fatal("cannot return to the start")
				}
			})
		}
	}
}

func TestPlainItemArrowKeysScrollAndSessionDetailsKeepWholeMessages(t *testing.T) {
	m := navBoard(t)
	m.width, m.height, m.mode, m.back = 48, 24, modeWhy, modeList
	m.why = &core.Item{ID: "D110", Question: strings.Repeat("quota handoff context ", 100), Kind: core.KindDecision}
	before := m.View().Content
	m = press(t, m, "down")
	if m.scrollY != 1 || m.View().Content == before {
		t.Fatal("plain item arrows do not scroll its message")
	}
	m = press(t, m, "up")
	if m.scrollY != 0 {
		t.Fatal("plain item cannot scroll back")
	}
	s := core.Live{Session: core.Session{ID: "whole", Harness: "claude", Title: "Whole conversation", Facts: core.Facts{Task: strings.Repeat("task line\n", 10) + "TASK_END", Ask: strings.Repeat("ask line\n", 10) + "ASK_END", Result: strings.Repeat("reply line\n", 10) + "REPLY_END"}}}
	m.board.Sessions = []core.Live{s}
	m.mode, m.sess = modeSession, s.ID
	text := m.sessionView().String()
	for _, end := range []string{"TASK_END", "ASK_END", "REPLY_END"} {
		if !strings.Contains(text, end) {
			t.Fatalf("expanded session clips %s", end)
		}
	}
}
