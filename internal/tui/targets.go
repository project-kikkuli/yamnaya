package tui

import (
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

// launchTargets are where a new session can start: this host, then every remembered host.
func (m Model) launchTargets() []string {
	out := []string{""}
	if m.core != nil && m.core.Remotes != nil {
		out = append(out, m.core.Remotes.Hosts()...)
	}
	return out
}

// loadTarget starts the launch input on the host the last launch used, or here when that host is forgotten.
func (m *Model) loadTarget() {
	m.launchOn = ""
	if last, err := m.core.Store.LaunchTarget(); err == nil && slices.Contains(m.launchTargets(), last) {
		m.launchOn = last
	}
}

// targetRepo starts the launch input on the host that holds its repository when that is another host.
func (m *Model) targetRepo() {
	if host, ok := core.HostHolding(m.board.Remotes, m.newL.Repo); ok {
		m.launchOn = host
	}
}

// loadHarness starts the launch input on the harness the board last started kind on: a session, goal or chief.
func (m *Model) loadHarness(kind string) {
	m.newL.Harness = "claude"
	if h, err := m.core.Store.LaunchHarness(kind); err == nil {
		m.newL.Harness = h
	}
}

// launchedHere remembers this host and harness as where the board next starts kind.
func (m Model) launchedHere(kind, harness string) error {
	if err := m.core.Store.SetLaunchTarget(""); err != nil {
		return err
	}
	return m.core.Store.SetLaunchHarness(kind, harness)
}

func (m *Model) nextTarget() {
	ts := m.launchTargets()
	m.launchOn = ts[(slices.Index(ts, m.launchOn)+1)%len(ts)]
	m.newL.Profile = ""
}

func (m Model) launching() bool {
	return m.mode == modeInput && (m.inKind == inNew || m.inKind == inNewRepo || m.inKind == inGoal || m.inKind == inChief || m.inKind == inRemit)
}

// targetLine lists the launch targets with the chosen one marked, or "" when this host is the only one.
func (m Model) targetLine() string {
	ts := m.launchTargets()
	if !m.launching() || len(ts) < 2 {
		return ""
	}
	var cells []string
	for _, t := range ts {
		name := "local"
		if t != "" {
			name = m.hostTag(t)
		}
		if t == m.launchOn {
			cells = append(cells, pal.bold.Render("["+name+"]"))
		} else {
			cells = append(cells, pal.dim.Render(" "+name+" "))
		}
	}
	return " " + pal.dim.Render("on ") + strings.Join(cells, " ") + pal.dim.Render("   ctrl+t switches")
}

// remoteArgs is the ym command that starts what the input asked for on another host, naming the repository by its directory name.
func (m Model) remoteArgs(text string) ([]string, error) {
	var args []string
	switch m.inKind {
	case inNew:
		args = []string{"new"}
		if m.newL.Harness == "codex" || m.newL.Harness == "agy" {
			args = append(args, "--"+m.newL.Harness)
		}
	case inGoal:
		args = []string{"goal"}
		if m.newL.Harness == "codex" || m.newL.Harness == "agy" {
			args = append(args, "--"+m.newL.Harness)
		}
	case inRemit:
		args = []string{"chief"}
		if m.newL.Harness == "codex" || m.newL.Harness == "agy" {
			args = append(args, "--"+m.newL.Harness)
		}
		if text != "" {
			args = append(args, "--remit", text)
		}
		text = m.chiefName
		if len(m.inPicks) > 0 {
			var over []string
			for _, id := range m.inPicks {
				switch host, rest, ok := core.SplitRemote(id); {
				case ok && host == m.launchOn:
					over = append(over, rest)
				case ok:
					over = append(over, id)
				default:
					over = append(over, core.RemoteKey(m.core.SelfName(), id))
				}
			}
			args = append(args, "--over", strings.Join(over, ","))
		}
	}
	if m.newL.Profile != "" {
		args = append(args, "--profile", m.newL.Profile)
	}
	if m.newL.Repo != "" {
		args = append(append(args, "--repo", filepath.Base(m.newL.Repo)), m.core.SourceOf(m.newL.Repo).Args()...)
	}
	return append(args, "--", text), nil
}

// launchRemote runs the launch on the chosen host through its ym and remembers that host as the next default.
func (m Model) launchRemote(text string) (tea.Model, tea.Cmd) {
	args, err := m.remoteArgs(text)
	if err != nil {
		m.message = "error: " + err.Error()
		return m, nil
	}
	host, tag, c := m.launchOn, m.hostTag(m.launchOn), m.core
	if err := m.silent(host); err != nil {
		m.message = "error: not started: " + err.Error()
		return m, nil
	}
	kind, harness := map[inputKind]string{inNew: "session", inGoal: "goal", inChief: "chief", inRemit: "chief"}[m.inKind], m.newL.Harness
	m.picked = nil
	m.message = "starting on " + tag + "…"
	return m, m.launchDo(kind, text, func() (string, error) {
		out, err := c.RunRemote(host, args...)
		if err != nil {
			return "", err
		}
		first, _, _ := strings.Cut(out, "\n")
		if err := c.Store.SetLaunchHarness(kind, harness); err != nil {
			return "", err
		}
		return "started on " + tag + ": " + first, c.Store.SetLaunchTarget(host)
	})
}

func nextLaunchHarness(h string) string {
	switch h {
	case "claude":
		return "codex"
	case "codex":
		return "agy"
	default:
		return "claude"
	}
}
