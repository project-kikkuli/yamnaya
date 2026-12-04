package tui

import (
	"fmt"
	"sort"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/project-kikkuli/yamnaya/internal/core"
)

func bulkRowRef(r row) string {
	if r.node != nil && r.session == nil {
		if r.node.Goal != nil && r.node.Goal.Ended() {
			return ""
		}
		return "node:" + r.node.Manager.ID
	}
	if r.session != nil && r.member == nil && r.need == nil {
		return "session:" + core.KillSessionKey(*r.session)
	}
	return ""
}

func (m Model) bulkKillKey(k tea.KeyPressMsg) (Model, tea.Cmd, bool) {
	if m.mode != modeList && m.mode != modeChief && m.mode != modeGoal && m.mode != modeDetail {
		return m, nil, false
	}
	r, _ := m.selected()
	if k.String() == "space" && r.session != nil && bulkRowRef(r) != "" {
		if m.killPicked == nil {
			m.killPicked = map[string]bool{}
		}
		ref := bulkRowRef(r)
		if m.killPicked[ref] {
			delete(m.killPicked, ref)
		} else {
			m.killPicked[ref] = true
		}
		return m, nil, true
	}
	if k.String() != "K" || len(m.picked)+len(m.killPicked) == 0 {
		return m, nil, false
	}
	var refs []string
	for id, on := range m.picked {
		if on {
			refs = append(refs, "node:"+id)
		}
	}
	for ref, on := range m.killPicked {
		if on {
			refs = append(refs, ref)
		}
	}
	sort.Strings(refs)
	c, b := m.core, m.board
	m.message = "preparing selected work for review"
	return m, func() tea.Msg {
		p, err := c.PlanKillSelection(b, refs)
		if err != nil {
			return weighedMsg{err: err}
		}
		keys := append([]string{}, p.Selections...)
		for _, s := range p.Sessions {
			keys = append(keys, core.KillSessionKey(s))
		}
		for host, remote := range p.Remotes {
			for _, key := range remote.SessionKeys {
				keys = append(keys, core.RemoteKey(host, key))
			}
		}
		return weighedMsg{ask: fmt.Sprintf("kill selected work (%s)?", c.WeighKillSelection(p)), details: append([]string{"Affected work:", ""}, p.Affected...), keys: keys, run: func() (string, error) {
			current, err := c.Board()
			if err != nil {
				return "", err
			}
			current, err = c.WithHostRows(current)
			if err != nil {
				return "", err
			}
			return c.ExecuteKillSelection(current, p)
		}}
	}, true
}

func (m Model) selectionHint() string {
	n := len(m.picked) + len(m.killPicked)
	if n == 0 {
		return "space select · K kill · @ switch login"
	}
	return fmt.Sprintf("%d selected · space toggle · K review kill · @ switch login", n)
}

func observedTime(now, at time.Time) string {
	if at.IsZero() {
		return "not observed"
	}
	return at.Local().Format("Jan 2 15:04:05 MST") + " (" + age(now, at) + ")"
}
