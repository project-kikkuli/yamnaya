package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/project-kikkuli/yamnaya/internal/core"
)

// switchManyKey moves the marked sessions, else every agent under the cursor's level as ! reaches, to another login.
const switchManyKey = "@"

type switchPlannedMsg struct {
	ask     string
	details []string
	run     func() ([]string, int)
	moving  int
	err     error
}

type switchedManyMsg struct {
	lines          []string
	moving, failed int
}

// switchTargets is the marked work, else the broadcast scope, with its name.
func (m Model) switchTargets() ([]core.Live, string) {
	var out []core.Live
	for id, on := range m.picked {
		if n, ok := m.board.Node(id); on && ok {
			out = append(out, core.NodeSessions(n)...)
		}
	}
	for ref, on := range m.killPicked {
		if !on {
			continue
		}
		if id, ok := strings.CutPrefix(ref, "node:"); ok {
			if n, ok := m.board.Node(id); ok {
				out = append(out, core.NodeSessions(n)...)
			}
			continue
		}
		for _, s := range m.board.Sessions {
			if "session:"+core.KillSessionKey(s) == ref {
				out = append(out, s)
			}
		}
	}
	if len(m.picked)+len(m.killPicked) > 0 {
		return out, "the selected work"
	}
	return m.broadcastTargets()
}

func (m Model) startSwitchMany() (tea.Model, tea.Cmd) {
	if _, ok := m.core.Launches.(core.ProfileSwitcher); !ok {
		m.message = "switching needs the launcher, which is unavailable"
		return m, nil
	}
	ss, scope := m.switchTargets()
	seen := map[string]bool{}
	m.swPick = nil
	for _, s := range ss {
		if k := core.KillSessionKey(s); s.ID != "" && !seen[k] {
			seen[k] = true
			m.swPick = append(m.swPick, s)
		}
	}
	if len(m.swPick) == 0 {
		m.message = "no live agent under " + scope
		return m, nil
	}
	m.startInput(inSwitchMany, "", "", "", false)
	m.inLabel = fmt.Sprintf("%s (%s) to login, claude or codex; empty takes the most quota left", scope, plural(len(m.swPick), "agent"))
	return m, nil
}

// switchTarget reads what was typed: claude or codex, a login, harness/login, or nothing for the most quota left.
func switchTarget(text string) core.SwitchTarget {
	text = strings.TrimSpace(text)
	if text == "claude" || text == "codex" {
		return core.SwitchTarget{Harness: text}
	}
	if h, id, ok := strings.Cut(text, "/"); ok && (h == "claude" || h == "codex") {
		return core.SwitchTarget{Harness: h, Profile: id}
	}
	return core.SwitchTarget{Profile: text}
}

// planSwitchMany lists each move off the UI thread and asks before any runs, as K does.
func (m Model) planSwitchMany(text string) (tea.Model, tea.Cmd) {
	ss, t := m.swPick, switchTarget(text)
	m.swPick = nil
	c, b := m.core, m.board
	sw := c.Launches.(core.ProfileSwitcher)
	m.message = "planning the switch"
	return m, func() tea.Msg {
		plan := c.PlanSwitch(b, ss, t)
		moving := 0
		details := []string{"Moves:", ""}
		for _, p := range plan {
			details = append(details, p.String())
			if p.Skip == "" {
				moving++
			}
		}
		if moving == 0 {
			return switchPlannedMsg{err: fmt.Errorf("none of %s can move there", plural(len(plan), "agent"))}
		}
		return switchPlannedMsg{ask: fmt.Sprintf("switch %s?", plural(moving, "agent")), details: details, moving: moving, run: func() ([]string, int) {
			return core.RunSwitches(sw, plan, "the owner asked for it")
		}}
	}
}

func (m Model) switchPlanned(msg switchPlannedMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.message = "error: " + msg.err.Error()
		return m, nil
	}
	run, moving := msg.run, msg.moving
	m.confirm(msg.ask, func() tea.Msg {
		lines, failed := run()
		return switchedManyMsg{lines, moving, failed}
	})
	m.confirmDetails = msg.details
	m.scrollY = 0
	return m, nil
}

func (m Model) switchedMany(msg switchedManyMsg) (tea.Model, tea.Cmd) {
	m.picked, m.killPicked = nil, nil
	m.show("switch", strings.Join(msg.lines, "\n"))
	m.message = fmt.Sprintf("switched %s", plural(msg.moving-msg.failed, "agent"))
	if msg.failed > 0 {
		m.message = fmt.Sprintf("error: %d of %d switches failed", msg.failed, msg.moving)
	}
	return m, nil
}
