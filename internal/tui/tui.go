// Package tui is ym's full-screen board.
package tui

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/project-kikkuli/yamnaya/internal/buildinfo"
	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/scene"
)

type mode int

const (
	modeList mode = iota
	modeRepo
	modeDetail
	modeSession
	modeAgent
	modeInput
	modeWhy
	modePick
	modeMerge
	modeHelp
	// modeScreen shows a page of text, such as health or usage, until esc.
	modeScreen
	modeConfirm
	modeItems
	// modeGoal shows one goal: its manager, brief and agents; modeChief one chief and its reports.
	modeGoal
	modeChief
	// modePanel lists login profiles, hosts, settings or launches to act on.
	modePanel
)

type inputKind int

const (
	inAnswer inputKind = iota
	inDismiss
	inRename
	// inName renames a goal or chief.
	inName
	inFilter
	inDismissLater
	inLater
	inSend
	inPRFeedback
	inPanel
	inNew
	inNewRepo
	inPhases
	inVibe
	inGoal
	inChief
	inAttach
	inSteer
	// inOver picks a new chief's reports and inRemit asks its remit; inAttach picks the chief to report to.
	inOver
	inRemit
	// inChiefMenu picks what c does: put the row under a chief, detach it, or start a new chief.
	inChiefMenu
	inBroadcast
	inSwitchMany
	// inCopyMenu picks what y copies from a goal or chief: its brief or its context.
	inCopyMenu
)

// row is one selectable line: a permission prompt, an item, a repo, a mission, a session or a crew member.
type row struct {
	key, parent, header, body        string
	container, closed, initialClosed bool
	sectionID                        int
	verifier, manager                bool

	backlog *core.PRBacklog
	// node is a goal's manager or a chief.
	node    *core.Node
	need    *core.Need
	repo    *core.Repo
	project *core.Project
	session *core.Live
	member  *core.Member
	dormant *core.Dormant
	item    *core.Item
	// later is the collapsed line standing for every row folded under the queue.
	later bool
	// depth is the row's nesting level in the visible tree.
	depth int
	// group is the goal row's group on the board: its repository, or the chiefs.
	group string
}

// frame is a drill level to return to on esc.
type frame struct {
	mode                      mode
	cursor                    int
	detail, sess, agent, repo string
	goal, chief               string
	key                       string
	scroll                    int
	paging                    bool
}

type Model struct {
	prFeedback *core.Need
	peaks      mountains
	// goal and chief are the manager ids the goal and chief views show.
	goal, chief string
	// feedFrom is when the open goal view was entered: news read from then on stays marked new while it shows.
	feedFrom time.Time
	// picked are the managers and chiefs space selected; s sends to all of them.
	picked         map[string]bool
	killPicked     map[string]bool
	confirmDetails []string
	// folds overrides the initial visibility of containers for this UI session.
	folds       map[string]bool
	searchFolds map[string]bool
	// flat lists every goal under its own repository, leaving chiefs out.
	flat bool
	// menu is the c menu's choices for the manager or chief menuFor.
	menu    []menuOpt
	menuFor string
	// forGoal sends the repository picker on to a goal instead of a session.
	forGoal bool
	inPicks []string
	// opts are the C and c pickers' managers and chiefs, optOn the checked ones.
	opts      []pickOpt
	optCur    int
	optOn     map[string]bool
	chiefName string
	steer     []string
	subtree   bool
	// bcast are the sessions the broadcast being typed reaches.
	bcast []string
	// swPick are the sessions the login being typed moves.
	swPick     []core.Live
	openURL    func(string) error
	page       *viewPage
	core       *core.Core
	host       string
	board      core.Board
	nicks      map[string]string
	loaded     bool
	err        error
	mode       mode
	back       mode
	cursor     int
	stack      []frame
	repo       string
	detail     string
	sess       string
	agent      string
	scrollY    int
	textPaging bool
	// helpQ is the help search; helpTyping while its prompt is open; helpAt the 1-based match n and N last jumped to, 0 for none.
	helpQ      string
	helpTyping bool
	helpAt     int
	showLater  bool
	// laterRow is the row the later prompt will snooze.
	laterRow *core.Need
	input    []rune
	fresh    bool
	inKind   inputKind
	inItem   string
	inLabel  string
	inProj   string
	inHost   string
	filter   string
	targets  []core.Target
	cursor2  int
	// moveRef is the session w moves, to one of moveHosts the pick chooses; nil moveHosts picks among targets.
	moveRef   string
	moveHosts []string
	// beside opens the chosen target in a split next to ym instead of switching to it.
	beside    bool
	mergeSrc  string
	mergeHost string
	whyAt     int
	why       *core.Item
	screen    string
	// screenCopy is what y copies from the text page, when it is not the page itself.
	screenCopy string
	screenKey  string
	ask        string
	yes        tea.Cmd
	// marks are the keys a yes marks killing: sessions and goal or chief nodes whose teardown runs off the UI thread.
	marks   []string
	killing map[string]bool
	// dyingAt are the rows a running kill tears down, marked x while one view is drawn.
	dyingAt map[int]bool
	newL    core.NewLaunch
	// launchOn is the remembered host the launch input starts on, "" for this one.
	launchOn string
	// repoScan streams repositories found under the roots; scanned holds them for the whole TUI session.
	repoScan <-chan string
	scanned  []string
	scanDone bool
	// picks lists the N picker's repositories: recent first, then scanned.
	picks    []string
	repoCur  int
	pickErr  string
	items    []core.Item
	itemsOf  string
	message  string
	width    int
	height   int
	interval time.Duration
	// self watches ym's own executable; restart is set when the board quits to run the new one.
	self    *binaryWatch
	restart bool
	out     *output
	// slots are the board's project hues while one view is drawn.
	slots map[string]int
	// drawn keeps the last screen drawn, shared by every copy of the model.
	drawn *lastDraw
	// acts are the actions the board dispatched, by the row key they act on; queued are its commands waiting for a host.
	acts   map[string]act
	queued map[string]core.Relay
	pn     panelState
	// trouble is the latest note on what ym repair would fix on this host.
	trouble string
}

func New(c *core.Core) Model {
	m := Model{killing: map[string]bool{}, acts: map[string]act{}, drawn: &lastDraw{}, core: c, host: core.ThisHost(), width: 100, height: 40, interval: time.Second, peaks: newMountains(), openURL: openInBrowser}
	m.pn.run, m.pn.tty, m.pn.stream = selfRunner(c), selfTTY(c), selfStream
	if path, err := os.Executable(); err == nil {
		m.self, _ = watchBinary(path)
	}
	if os.Getenv(RestartedEnv) != "" {
		os.Unsetenv(RestartedEnv)
		m.message = "restarted into new ym " + revision()
	}
	if m.self != nil {
		if stale := StaleWarning(m.self.path, m.self.start); stale != "" {
			m.message = pal.red.Render(stale)
		}
	}
	if c.Warning != "" {
		m.message = pal.red.Render(c.Warning)
	}
	prepared := m.prepareView()
	m.page = &prepared
	return m
}

// RestartedEnv marks a ym that replaced itself with a newer executable, so the board can say so.
const RestartedEnv = "YAMNAYA_RESTARTED"

// ErrRestart is Run's result when ym's executable changed on disk and the board quit so the new one can run.
var ErrRestart = errors.New("ym executable changed")

func Run(c *core.Core) error {
	m := New(c)
	m.out = newOutput(os.Stdout)
	final, err := tea.NewProgram(m, tea.WithInput(input{os.Stdin}), tea.WithOutput(m.out), tea.WithColorProfile(scene.ColorProfile()), tea.WithFPS(frameRate)).Run()
	m.out.drain()
	if m, ok := final.(Model); ok && err == nil && m.restart {
		return ErrRestart
	}
	return err
}

type boardMsg struct {
	board  core.Board
	relays []core.Relay
	err    error
	tick   bool
	// theme is the theme ym state names, read after themeSeq L presses.
	theme    string
	themeSeq int
	// nicks are the nicknames the owner gave hosts.
	nicks map[string]string
	// trouble is what ym repair would fix on this host, "" when nothing.
	trouble string
}

type tickMsg struct{}

type screenMsg struct {
	text string
	err  error
}

// reposMsg carries repositories the scan found since the last one; done marks the scan's end.
type reposMsg struct {
	repos []string
	done  bool
}

// renamedMsg is how another host answered a rename of the goal or chief with this row id; a refusal shows in the input still open.
type renamedMsg struct {
	id, from, to string
	err          error
}

type doneMsg struct {
	message string
	err     error
}

// moveMsg is a line of a move's progress, or with done its outcome.
type moveMsg struct {
	line string
	err  error
	done bool
	ch   <-chan moveMsg
}

func waitMove(ch <-chan moveMsg) tea.Cmd {
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return nil
		}
		msg.ch = ch
		return msg
	}
}

type adoptedMsg struct {
	target core.Target
	err    error
}

// refresh reloads the board; only the periodic reload schedules the next one, so actions never start a second loop.
func (m Model) refresh(tick bool) tea.Cmd {
	c, seq, theme := m.core, m.peaks.themeSeq, m.peaks.theme
	return func() tea.Msg {
		if c.KeepAlive != nil {
			if err := c.KeepAlive(); err != nil {
				return boardMsg{err: err, tick: tick, theme: theme, themeSeq: seq}
			}
		}
		b, err := c.Board()
		var relays []core.Relay
		if err == nil && c.Store != nil {
			relays, err = c.Store.PendingRelays()
		}
		if err == nil && c.Store != nil {
			theme, err = c.Store.Theme()
		}
		var nicks map[string]string
		if err == nil && c.Store != nil {
			nicks, err = c.Store.SetNicknames()
		}
		trouble := ""
		if c.Trouble != nil {
			trouble = c.Trouble()
		}
		return boardMsg{b, relays, err, tick, theme, seq, nicks, trouble}
	}
}

// blurredInterval is how often the board reloads while its terminal is not focused.
const blurredInterval = 10 * time.Second

func (m Model) tick() tea.Cmd {
	interval := m.interval
	if m.peaks.blurred {
		interval = max(interval, blurredInterval)
	}
	return tea.Tick(interval, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m Model) Init() tea.Cmd { return m.refresh(true) }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch b := msg.(type) {
	case mountainFrame:
		if !m.shown() {
			m.peaks.ticking = false
			return m, nil
		}
		if wait := time.Until(m.peaks.quiet); wait > 0 {
			return m, tea.Tick(wait, func(time.Time) tea.Msg { return mountainFrame{} })
		}
		if m.out.behind() {
			return m, tea.Tick(frameTime, func(time.Time) tea.Msg { return mountainFrame{} })
		}
		m.peaks.ticking = false
		// A frame stands until the screen reaches it, or on a link slower than the scene the top rows never arrive.
		if sc := m.peaks.screen; sc == nil || sc.left == 0 {
			m.peaks.frame = int(time.Since(m.peaks.start) / scene.Step)
		}
		m.settle(true)
		return m, m.animate()
	case tea.BlurMsg:
		m.peaks.blurred = true
		return m, nil
	case tea.FocusMsg:
		m.peaks.blurred = false
		return m, tea.Batch(m.refresh(false), m.animate())
	case boardMsg:
		if b.err == nil && m.loaded && m.err == nil && m.page != nil && !m.noting() && len(queued(b.relays, b.board)) == 0 && b.board.Gen != 0 && b.board.Gen == m.board.Gen && m.listMode() != modeItems && (m.listMode() != modePanel || m.pn.kind != panelProfiles) && b.board.Machine.Slots.Pressure.Line(len(b.board.Machine.Holders)) == m.board.Machine.Slots.Pressure.Line(len(m.board.Machine.Holders)) && b.board.Machine.Slots.Throttle.Line() == m.board.Machine.Slots.Throttle.Line() && maps.Equal(b.nicks, m.nicks) {
			m.board = b.board
			m.themed(b)
			if b.tick {
				return m, m.tick()
			}
			return m, nil
		}
	}
	switch msg.(type) {
	case tea.KeyPressMsg, tea.PasteMsg:
		m.peaks.quiet = time.Now().Add(keyQuiet)
	}
	m.page = nil
	next, cmd := m.update(msg)
	if model, ok := next.(Model); ok {
		prepared := model.prepareView()
		model.page = &prepared
		model.settle(false)
		return model, tea.Batch(cmd, model.animate())
	}
	return next, cmd
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case reposMsg:
		m.scanned = append(m.scanned, msg.repos...)
		m.scanDone = msg.done
		if m.mode == modeInput && m.inKind == inNewRepo {
			m.picks = m.orderPicks()
		}
		if msg.done {
			return m, nil
		}
		return m, m.waitRepos()
	case boardMsg:
		wasLoaded := m.loaded
		keep, rows := "", m.rows()
		panelKey := ""
		if m.listMode() == modePanel && m.pn.kind == panelProfiles {
			ps, _ := m.panelRows()
			if m.pn.cur >= 0 && m.pn.cur < len(ps) {
				panelKey = ps[m.pn.cur].key
			}
		}
		var after, before []string
		if m.cursor >= 0 && m.cursor < len(rows) {
			keep = rowKey(rows[m.cursor])
			for _, r := range rows[m.cursor+1:] {
				after = append(after, rowKey(r))
			}
			for i := m.cursor - 1; i >= 0; i-- {
				before = append(before, rowKey(rows[i]))
			}
		}
		if msg.err != nil {
			m.err = msg.err
		} else {
			m.board, m.loaded, m.err, m.nicks, m.trouble = msg.board, true, nil, msg.nicks, msg.trouble
			m.queued, m.pn.relays = queued(msg.relays, msg.board), msg.relays
			for id := range m.picked {
				if n, ok := m.board.Node(id); ok && n.Goal != nil && n.Goal.Ended() {
					delete(m.picked, id)
				}
			}
			m.themed(msg)
			m.fallen(time.Now())
		}
		if m.listMode() == modeItems {
			m.loadItems()
		}
		m.follow(keep, after, before)
		if m.listMode() == modePanel && m.pn.kind == panelProfiles {
			m.refreshProfileTarget()
		}
		if panelKey != "" {
			m.focusPanelRow(panelKey)
		}
		if !wasLoaded {
			for i, r := range m.rows() {
				if r.header == "" {
					m.cursor = i
					break
				}
			}
		}
		var cmds []tea.Cmd
		if msg.tick {
			cmds = append(cmds, m.tick())
		}
		return m, tea.Batch(cmds...)
	case tickMsg:
		if m.self != nil && m.mode == m.listMode() && m.self.changed() {
			m.restart = true
			return m, tea.Quit
		}
		return m, m.refresh(true)
	case switchPlannedMsg:
		return m.switchPlanned(msg)
	case switchedManyMsg:
		return m.switchedMany(msg)
	case weighedMsg:
		if msg.err != nil {
			m.message = "error: " + msg.err.Error()
			return m, nil
		}
		run, keys := msg.run, msg.keys
		m.confirm(msg.ask, func() tea.Msg {
			said, err := run()
			return killedMsg{keys, said, err}
		})
		m.marks = keys
		m.confirmDetails = msg.details
		m.scrollY = 0
		return m, nil
	case killedMsg:
		if msg.err == nil {
			m.picked, m.killPicked = nil, nil
		}
		m.settled(msg.keys, msg.err != nil)
		for _, k := range msg.keys {
			delete(m.killing, k)
			m.acts[k] = act{what: "kill", at: time.Now(), done: true, message: msg.message, err: msg.err}
		}
		m.message = msg.message
		if msg.err != nil {
			m.message = "error: " + msg.err.Error()
			if msg.message != "" {
				m.message += "; completed: " + msg.message
			}
		}
		return m, m.refresh(false)
	case actMsg:
		return m.ended(msg)
	case profileAddedMsg:
		return m.profileAdded(msg)
	case profileLoginMsg:
		return m.profileLoggedIn(msg)
	case profileSwitchedMsg:
		return m.profileSwitched(msg)
	case repairLineMsg:
		return m.repairLine(msg)
	case pastMsg:
		msg.query = m.pn.past.query
		m.pn.past = pastList(msg)
		m.pn.cur = m.firstPanelRow(m.pn.cur, 1)
		return m, nil
	case settingsMsg:
		m.pn.settings = settingsData(msg)
		m.pn.cur = m.firstPanelRow(m.pn.cur, 1)
		return m, m.loadNextRecovery()
	case recoveryMsg:
		if m.pn.kind != panelSettings || msg.epoch != m.pn.epoch {
			return m, nil
		}
		selected := ""
		if rows, _ := m.panelRows(); m.pn.cur >= 0 && m.pn.cur < len(rows) {
			selected = rows[m.pn.cur].key
		}
		m.pn.settings.actions[msg.host] = msg.actions
		m.pn.settings.launches[msg.host] = msg.launches
		delete(m.pn.settings.recoveryErrors, msg.host)
		if msg.err != nil {
			m.pn.settings.recoveryErrors[msg.host] = msg.err.Error()
		}
		if selected != "" {
			if rows, _ := m.panelRows(); len(rows) > 0 {
				for i, row := range rows {
					if row.key == selected {
						m.pn.cur = i
						break
					}
				}
			}
		}
		return m, m.loadNextRecovery()
	case mcpMsg:
		if m.pn.mcp.choice != nil && *m.pn.mcp.choice == msg.choice {
			if msg.inventory != nil && (msg.inventory.Target.Root != msg.choice.root || msg.inventory.Target.Harness != msg.choice.harness || msg.inventory.Target.Profile != msg.choice.id) {
				msg.inventory = nil
				msg.problem = "host returned a different MCP target; reopen the exact login before acting"
			}
			if msg.inventory != nil {
				m.pn.mcp.choice.cwd = msg.inventory.Target.Cwd
			}
			m.pn.mcp.inventory = msg.inventory
			m.pn.mcp.problem = msg.problem
			m.pn.cur = m.firstPanelRow(m.pn.cur, 1)
		}
		return m, nil
	case reachedMsg:
		delete(m.acts, msg.key)
		t := msg.t
		return m, tea.Exec(attached{msg.open, m.out}, func(err error) tea.Msg { return doneMsg{"back from " + t.String(), err} })
	case renamedMsg:
		open := m.mode == modeInput && m.inKind == inName && m.inItem == msg.id
		if msg.err != nil {
			why := msg.err.Error()
			if i := strings.LastIndex(why, ": "); i >= 0 {
				why = why[i+2:]
			}
			if open {
				m.pickErr = why
				return m, nil
			}
			m.message = "error: " + msg.err.Error()
			return m, nil
		}
		if open {
			m.mode, m.pickErr = m.back, ""
		}
		m.message = msg.from + " is now " + msg.to
		return m, m.refresh(false)
	case moveMsg:
		if !msg.done {
			m.message = msg.line
			return m, waitMove(msg.ch)
		}
		return m.Update(doneMsg{msg.line, msg.err})
	case doneMsg:
		if msg.err != nil {
			m.message = "error: " + msg.err.Error()
		} else {
			m.message = msg.message
		}
		if m.listMode() == modePanel && m.pn.kind == panelMCP {
			return m, tea.Batch(m.refresh(false), m.loadMCP())
		}
		return m, m.refresh(false)
	case revivedMsg:
		m.message = msg.message
		if msg.open == nil {
			return m, m.refresh(false)
		}
		key := msg.key
		return m, tea.Exec(attached{msg.open, m.out}, func(err error) tea.Msg { return doneMsg{"back from " + key, err} })
	case adoptedMsg:
		if msg.err != nil {
			m.message = "error: " + msg.err.Error()
			return m, m.refresh(false)
		}
		return m, m.focus(msg.target)
	case screenMsg:
		m.screen = msg.text
		if msg.err != nil {
			m.screen = "error: " + msg.err.Error()
		}
		return m, nil
	case tea.MouseWheelMsg:
		switch msg.Button {
		case tea.MouseWheelUp:
			return m.key(tea.KeyPressMsg{Code: tea.KeyUp})
		case tea.MouseWheelDown:
			return m.key(tea.KeyPressMsg{Code: tea.KeyDown})
		}
		return m, nil
	case tea.MouseClickMsg:
		if msg.Button == tea.MouseLeft && m.shown() && m.mode == m.listMode() {
			m.pick(msg.X, msg.Y)
		}
		return m, nil
	case tea.KeyPressMsg:
		return m.key(msg)
	case tea.PasteMsg:
		if m.mode == modeInput {
			return m.typed(msg.Content), nil
		}
		return m, nil
	}
	return m, nil
}

// follow keeps the cursor on the row it was on when that row still exists. Once it is gone the cursor stays put on a new row
// that took its place, else moves to the nearest row that followed it, one of its kind first, else the nearest that preceded it.
func (m *Model) follow(key string, after, before []string) {
	rows := m.rows()
	at := map[string]int{}
	for i, r := range rows {
		at[rowKey(r)] = i
	}
	if i, ok := at[key]; ok && key != "" {
		m.cursor = i
		return
	}
	parents := map[string]string{}
	for _, r := range m.projectRows(true) {
		parents[rowKey(r)] = r.parent
	}
	for parent := parents[key]; parent != ""; parent = parents[parent] {
		if i, ok := at[parent]; ok {
			m.cursor = i
			return
		}
	}

	old := map[string]bool{key: true}
	for _, k := range append(after, before...) {
		old[k] = true
	}
	if m.cursor >= 0 && m.cursor < len(rows) && !old[rowKey(rows[m.cursor])] && rows[m.cursor].header == "" {
		return
	}
	kind, _, _ := strings.Cut(key, ":")
	for _, near := range [][]string{after, before} {
		for _, k := range near {
			if i, ok := at[k]; ok && strings.HasPrefix(k, kind+":") {
				m.cursor = i
				return
			}
		}
	}
	for _, near := range [][]string{after, before} {
		for _, k := range near {
			if i, ok := at[k]; ok && k != "" {
				m.cursor = i
				return
			}
		}
	}
	m.clamp()
}

func rowKey(r row) string {
	if r.key != "" {
		return r.key
	}
	switch {
	case r.need != nil:
		return "need:" + needID(*r.need)
	case r.node != nil && r.session != nil:
		return "node:" + r.node.Manager.ID + "/" + treeSessionKey(*r.session)
	case r.node != nil:
		return "node:" + r.node.Manager.ID
	case r.item != nil:
		return "item:" + r.item.Key()
	case r.member != nil:
		return "member:" + treeSessionKey(*r.session) + "/" + r.member.ID
	case r.dormant != nil:
		return "dormant:" + r.dormant.Key
	case r.later:
		return "later"
	case r.session != nil:
		return "session:" + treeSessionKey(*r.session)
	case r.project != nil:
		return "project:" + projectRef(*r.project)
	case r.repo != nil:
		return "repo:" + r.repo.Key
	}
	return ""
}

// needID names a Needs you row by what it asks about, not by the head or version of it the board last read.
func needID(n core.Need) string {
	if n.Linear != nil {
		return n.MarkKey()
	}
	switch {
	case n.PR != nil:
		return "merge:" + n.PR.URL
	case n.Review != nil:
		return "review:" + n.Review.URL
	case n.Doc != nil:
		return "doc:" + n.Doc.Page
	case n.Steer != nil:
		return "steer:" + n.Steer.Manager
	}
	return n.Key()
}

func (m *Model) clamp() {
	n := len(m.rows())
	if m.cursor >= n {
		m.cursor = n - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
}

func (m Model) rows() []row { return m.projectRows(false) }

// session is the session the session or agent view shows.
func (m Model) session() (*core.Live, bool) {
	if p, ok := m.board.Project(m.detail); ok {
		for i := range p.Sessions {
			if treeSessionKey(p.Sessions[i]) == m.sess || sessionKey(p.Sessions[i]) == m.sess || p.Sessions[i].Key() == m.sess {
				return &p.Sessions[i], true
			}
		}
	}
	if s, ok := m.board.Session(m.sess); ok {
		return &s, true
	}
	return nil, false
}

// member is the crew member the agent view shows.
func (m Model) member() (*core.Live, *core.Member, bool) {
	s, ok := m.session()
	if !ok {
		return nil, nil, false
	}
	for i := range s.Crew {
		if s.Crew[i].ID == m.agent {
			return s, &s.Crew[i], true
		}
	}
	return s, nil, false
}

// listMode is the list the cursor moves over, looking through overlays.
func (m Model) listMode() mode {
	switch m.mode {
	case modeInput, modeWhy, modePick, modeHelp, modeMerge, modeConfirm:
		return m.back
	}
	return m.mode
}

func (m Model) matches(texts ...string) bool {
	if m.filter == "" {
		return true
	}
	f := strings.ToLower(m.filter)
	for _, t := range texts {
		if strings.Contains(strings.ToLower(t), f) {
			return true
		}
	}
	return false
}

// hostText is every label the board gives a host: its full name, its short tag, and "local" with this machine's name for this host.
func (m Model) hostText(host string) string {
	if host == "" {
		return "local " + m.host
	}
	return host + " " + m.hostTag(host)
}

func needText(n core.Need) string {
	if n.Linear != nil {
		return strings.Join(n.Linear.Details(), " ") + " " + n.Linear.Attention
	}
	switch {
	case n.Goal != nil:
		return n.Goal.Shown() + " " + n.Goal.State + " " + n.Goal.Ask
	case n.PR != nil:
		return "merge " + n.PR.URL
	case n.Review != nil:
		return "review " + n.Review.URL
	case n.Doc != nil:
		text := "doc " + n.Doc.Title
		for _, d := range n.Docs {
			text += " " + d.Asker + " " + d.Text
		}
		return text
	case n.Steer != nil:
		return "steer " + n.ID() + " " + n.Steer.Text
	case n.Relay != nil:
		return "refused " + n.Relay.Dest + " " + relayWhat(*n.Relay) + " " + n.Relay.Error
	}
	if n.Item != nil {
		return n.Item.ID + " " + n.Item.Question
	}
	if n.Session != nil && n.Session.Prompt != nil {
		return n.Session.Prompt.String()
	}
	if n.Session != nil && n.Session.Status == core.Onboarding {
		return onboardingWhat(n.Session.Session)
	}
	return "permission prompt"
}

// onboardingWhat names the first-run setup screen a session waits on.
func onboardingWhat(s core.Session) string {
	return "first-run onboarding: " + s.WaitingFor
}

func (m Model) projectName(key string) string {
	if p, ok := m.board.Project(key); ok {
		return p.Name
	}
	return core.Short(key)
}

func (m Model) selected() (row, bool) {
	rs := m.rows()
	if m.cursor < 0 || m.cursor >= len(rs) {
		return row{}, false
	}
	return rs[m.cursor], true
}

const rowScopedKeys = "oOrgxluemsSKzTpPvaf,.w"

func (m Model) key(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if k.String() == "ctrl+c" {
		return m, tea.Quit
	}
	switch m.mode {
	case modeInput:
		return m.inputKey(k)
	case modeHelp:
		last := m.helpLast()
		if m.helpTyping {
			return m.helpSearchKey(k), nil
		}
		switch k.String() {
		case "/":
			m.helpTyping, m.helpQ, m.scrollY, m.helpAt = true, "", 0, 0
			return m, nil
		case "n":
			return m.helpJump(1), nil
		case "N":
			return m.helpJump(-1), nil
		case "up", "k":
			m.scrollY = max(0, m.scrollY-1)
			return m, nil
		case "down", "j":
			m.scrollY = min(last, m.scrollY+1)
			return m, nil
		case "pgdown", "space", "f":
			m.scrollY = min(last, m.scrollY+m.height/2)
			return m, nil
		case "pgup", "b":
			m.scrollY = max(0, m.scrollY-m.height/2)
			return m, nil
		case "L":
			return m.nextTheme()
		}
		if k.Code == tea.KeyEscape && m.helpQ != "" {
			m.helpQ, m.scrollY, m.helpAt = "", 0, 0
			return m, nil
		}
		if k.Code == tea.KeyEscape || k.String() == "q" || k.Code == tea.KeyEnter || k.String() == "?" {
			m.mode, m.helpQ = m.back, ""
		}
		return m, nil
	case modeScreen:
		switch k.String() {
		case "up", "k":
			m.scrollY = max(0, m.scrollY-1)
			return m, nil
		case "down", "j":
			m.scrollY++
			return m, nil
		case "pgdown", "space":
			m.scrollY += m.height / 2
			return m, nil
		case "pgup":
			m.scrollY = max(0, m.scrollY-m.height/2)
			return m, nil
		case "y":
			return m.copyKey(row{})
		}
		if k.Code == tea.KeyEscape || k.String() == "q" || k.Code == tea.KeyEnter || k.String() == m.screenKey {
			m.mode = m.back
		}
		return m, nil
	case modeConfirm:
		switch k.String() {
		case "down", "j":
			m.scrollY++
			return m, nil
		case "up", "k":
			m.scrollY = max(0, m.scrollY-1)
			return m, nil
		case "pgdown", "space":
			m.scrollY += max(1, m.height/2)
			return m, nil
		case "pgup":
			m.scrollY = max(0, m.scrollY-max(1, m.height/2))
			return m, nil
		case "y":
			m.mode, m.message = m.back, ""
			m.fell(m.marks, time.Now())
			for _, k := range m.marks {
				m.killing[k] = true
				m.acts[k] = act{doing: "killing", what: "kill", at: time.Now()}
			}
			if len(m.marks) > 0 {
				m.message = "killing; teardown runs in the background"
			}
			m.marks = nil
			return m, m.yes
		case "n", "esc", "q":
			m.mode, m.message, m.marks = m.back, "cancelled", nil
		}
		return m, nil
	case modeWhy:
		switch k.String() {
		case "pgdown", "space", "f", "pgup", "b":
			n := m.height / 2
			if k.String() == "pgup" || k.String() == "b" {
				n = -n
			}
			m.textPaging = true
			m.scrollBy(n)
			return m, nil
		case "left", "right", "up", "down", "j", "k":
			if len(m.whySections()) == 0 && k.String() != "left" && k.String() != "right" {
				n := 1
				if k.String() == "up" || k.String() == "k" {
					n = -1
				}
				m.textPaging = true
				m.scrollBy(n)
				return m, nil
			}
			m.textPaging, m.scrollY = false, 0
			context := m
			context.cursor = m.whyAt
			context.filter = ""
			rows := context.projectNodes(context.whySections(), false)
			switch k.String() {
			case "left", "right":
				context.treeMoveRows(k.String(), rows)
			case "up", "k":
				context.cursor = max(0, context.cursor-1)
			default:
				context.cursor = max(0, min(len(rows)-1, context.cursor+1))
			}
			m.whyAt, m.folds = context.cursor, context.folds
			return m, nil
		case "r", "g", "l", "x", "u", "o", "O", "e", "V", "J":
			m.mode = m.back
			if r, ok := m.selected(); !ok || r.item == nil || r.item.Key() != m.why.Key() {
				for i, r := range m.rows() {
					if r.item != nil && r.item.Key() == m.why.Key() {
						m.cursor = i
						break
					}
				}
			}
			m.clamp()
			if r, ok := m.selected(); !ok || r.item == nil || r.item.Key() != m.why.Key() {
				m.message = m.why.ID + " is no longer on this list"
				return m, nil
			}
		case "esc", "q", "enter":
			m.mode = m.back
			return m, nil
		case "y":
			return m.copyKey(row{})
		default:
			return m, nil
		}
	case modePick:
		return m.pickKey(k)
	case modePanel:
		return m.panelKey(k)
	}
	if m.mode == modeMerge && !slices.Contains([]string{"q", "esc", "up", "k", "down", "j", "enter"}, k.String()) {
		return m, nil
	}
	m.message = ""
	if next, cmd, handled := m.bulkKillKey(k); handled {
		return next, cmd
	}
	if next, cmd, handled := m.goalKey(k); handled {
		return next, cmd
	}
	switch k.String() {
	case "y":
		r, _ := m.selected()
		return m.copyKey(r)
	case "A":
		m.peaks.hidden = !m.peaks.hidden
		return m, nil
	case "L":
		return m.nextTheme()
	case "q":
		if m.mode == modeList {
			return m, tea.Quit
		}
		if m.mode == modeMerge {
			m.mode = m.back
		}
		for len(m.stack) > 0 {
			m.pop()
		}
		return m, nil
	case "esc":
		switch {
		case m.mode == modeMerge:
			m.mode, m.message = m.back, "merge cancelled"
		case len(m.stack) > 0:
			m.pop()
		case m.filter != "":
			r, _ := m.selected()
			m.filter = ""
			m.searchFolds = nil
			m.follow(rowKey(r), nil, nil)
		}
		return m, nil
	case "up", "k":
		if m.mode == modeAgent && len(m.rows()) > 0 {
			m.textPaging = false
			m.scrollY = 0
		}
		if m.mode == modeAgent && len(m.rows()) == 0 {
			m.scrollY = max(0, m.scrollY-1)
		} else if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case "down", "j":
		if m.mode == modeAgent && len(m.rows()) > 0 {
			m.textPaging = false
			m.scrollY = 0
		}
		if m.mode == modeAgent && len(m.rows()) == 0 {
			m.scrollBy(1)
		} else if m.cursor < len(m.rows())-1 {
			m.cursor++
		}
		return m, nil
	case "tab", "shift+tab", "[", "]", "<", ">", "home", "end":
		m.move(k.String())
		return m, nil
	case "pgup", "b":
		if m.detailPage() {
			m.textPaging = true
			m.scrollBy(-m.height / 2)
		}
		return m, nil
	case "pgdown", "space", "f":
		if m.detailPage() {
			m.textPaging = true
			m.scrollBy(m.height / 2)
		}
		return m, nil
	case "?":
		m.back, m.mode, m.scrollY = m.mode, modeHelp, 0
		return m, nil
	case "h":
		if m.core.Health == nil {
			return m, nil
		}
		adrift := adriftText(m.board)
		if lines := machineLines(m.board.Machine, m.board.At, m.width); lines != "" {
			adrift = "machine" + lines + "\n\n" + adrift
		}
		m.show("h", adrift+"reading transcripts…")
		load := m.core.Health
		return m, func() tea.Msg {
			text, err := load()
			return screenMsg{adrift + text, err}
		}
	case "U":
		m.show("U", m.usageText())
		return m, nil
	case "Q":
		on, board := !m.board.Machine.Slots.Throttle.On(), m.board
		m.message = "resuming every paused agent"
		if on {
			m.message = "pausing every ym agent"
		}
		return m, m.do(func() (string, error) { return m.core.Throttle(board, nil, on) })
	case "E", "H", "Y", "F", "Z":
		r, _ := m.selected()
		return m.openPanel(panelKeys[k.String()], r)
	case "I":
		m.itemsOf = ""
		if m.mode == modeDetail || m.mode == modeSession || m.mode == modeAgent {
			m.itemsOf = m.detail
		}
		m.push(modeItems)
		m.loadItems()
		return m, nil
	case "/":
		if m.mode == modeList {
			m.startInput(inFilter, "", "", m.filter, false)
		}
		return m, nil
	}
	if k.String() == broadcastKey {
		return m.startBroadcast()
	}
	if k.String() == switchManyKey {
		return m.startSwitchMany()
	}
	if k.String() == "B" {
		r, _ := m.selected()
		return m.openPanel(panelProfiles, r)
	}
	if k.String() == "G" {
		if m.core.Launches != nil {
			l := m.core.Launches
			m.confirm("gc? removes worktrees idle 3 days that are clean, on a remote and unused, then branches merged into origin",
				m.do(func() (string, error) {
					msg, err := l.GC()
					return msg[strings.LastIndex(msg, "\n")+1:], err
				}))
		}
		return m, nil
	}
	r, ok := m.selected()
	if !ok {
		if (m.mode == modeAgent || m.mode == modeSession) && (k.String() == "o" || k.String() == "O") {
			m.beside = k.String() == "O"
			return m.open(row{})
		}
		if strings.Contains("sKTL", k.String()) && (m.mode == modeAgent || m.mode == modeSession) {
			r = row{}
		} else {
			if strings.Contains(rowScopedKeys, k.String()) || k.Code == tea.KeyEnter {
				m.message = "nothing selected"
			}
			return m, nil
		}
	}
	if r.header != "" && m.mode == modeList && strings.Contains(rowScopedKeys, k.String()) {
		m.message = "nothing selected"
		return m, nil
	}
	if m.mode == modeMerge {
		if k.Code == tea.KeyEnter && r.project != nil && r.need == nil && r.session == nil && r.member == nil {
			src, dst := m.mergeSrc, r.project.Key
			m.mode = m.back
			if m.mergeHost != core.ProjectHost(*r.project) {
				m.message = "missions on different hosts cannot merge"
				return m, nil
			}
			return m, m.projectAction(m.mergeHost, []string{"project", "merge", src, dst}, func() (string, error) {
				return "merged into " + r.project.Name, m.core.Store.Merge(src, dst)
			})
		}
		return m, nil
	}
	if r.later {
		switch k.String() {
		case "enter":
			m.setFold(r, !r.closed)
		case "x":
			m.startInput(inDismissLater, "", "", "its goal ended", true)
		}
		return m, nil
	}
	switch k.String() {
	case "enter":
		switch {
		case r.backlog != nil:
			return m.open(r)
		case r.item != nil:
			return m.expand(r.item.Key())
		case r.need != nil:
			m.beside = false
			return m.open(r)
		case r.dormant != nil:
			return m.revive(*r.dormant)
		case r.member != nil:
			m.push(modeAgent)
			m.sess, m.agent, m.scrollY = treeSessionKey(*r.session), r.member.ID, 0
			m.detail = m.rowProject(r)
		case r.session != nil:
			m.push(modeSession)
			m.sess = treeSessionKey(*r.session)
			m.detail = m.rowProject(r)
			m.firstContent()
		case r.project != nil:
			m.push(modeDetail)
			m.detail = projectRef(*r.project)
			m.firstContent()
		case r.repo != nil:
			m.push(modeRepo)
			m.repo = r.repo.Key
			m.firstContent()
		}
		return m, nil
	case "o", "O":
		if r.dormant != nil {
			return m.revive(*r.dormant)
		}
		m.beside = k.String() == "O"
		return m.open(r)
	case "r":
		return m.reply(r)
	case "g":
		if r.item != nil && r.item.State == core.ItemOpen && r.item.Kind == core.KindGo {
			key, board := r.item.Key(), m.board
			return m, m.do(func() (string, error) {
				it, d, err := m.core.Go(board, key)
				return it.ID + " answered go ahead, " + d.String(), err
			})
		}
	case "x":
		if r.item != nil && (r.item.State == core.ItemOpen || r.item.State == core.ItemSnoozed) {
			m.startInput(inDismiss, r.item.Key(), "", "", false)
			m.inLabel = r.item.ID
		}
	case "a":
		n := r.need
		if n == nil && r.item != nil && r.item.State == core.ItemOpen {
			n = &core.Need{Item: r.item}
		}
		if n != nil && n.Accept() != core.CheckNone {
			need, board := *n, m.board
			return m, m.do(func() (string, error) { return m.core.DoAccept(board, need) })
		}
	case "f", ",", ".":
		if r.need != nil {
			n, dir, board := *r.need, map[string]string{"f": "top", ",": "up", ".": "down"}[k.String()], m.board
			return m, m.do(func() (string, error) { return n.ID() + " ranked " + dir, m.core.RankNeed(board, n, dir) })
		}
	case "l":
		if r.need != nil {
			m.laterRow = r.need
			m.startInput(inLater, "", "", "1h", true)
			m.inLabel = r.need.ID()
		} else if r.item != nil && r.item.State == core.ItemOpen {
			m.laterRow = &core.Need{Item: r.item}
			m.startInput(inLater, "", "", "1h", true)
			m.inLabel = r.item.ID
		}
	case "u":
		if r.item != nil && r.item.State == core.ItemSnoozed {
			key, id := r.item.Key(), r.item.ID
			return m, m.do(func() (string, error) {
				_, err := m.core.Reopen(key)
				return id + " reopened", err
			})
		}
		if r.need != nil && r.need.Item == nil && m.isLater(r.need) {
			key, id := r.need.MarkKey(), r.need.ID()
			return m, m.do(func() (string, error) { return id + " back", m.core.Store.WakeRow(key) })
		}
	case "J":
		if r.item != nil && r.item.State == core.ItemOpen {
			return m.consolidate(*r.item)
		}
	case "e":
		if r.item != nil {
			if r.item.State != core.ItemOpen || r.item.Recipient == core.Owner {
				return m, nil
			}
			key := r.item.Key()
			return m, m.do(func() (string, error) {
				it, err := m.core.EscalateToOwner(key)
				return it.ID + " escalated to the owner", err
			})
		}
		if p := m.projectOf(r); p != nil {
			m.startProjectInput(inRename, *p, p.Name, true)
		}
	case "V":
		if r.item != nil && r.item.Kind == core.KindReview && len(r.item.Evidence) > 0 {
			url, open := r.item.Evidence[0], m.openURL
			return m, m.do(func() (string, error) { return "opened " + url, open(url) })
		}
	case "m":
		if p := m.projectOf(r); p != nil && (m.mode == modeList || m.mode == modeRepo) {
			m.mergeSrc, m.mergeHost, m.back, m.mode = p.Key, core.ProjectHost(*p), m.mode, modeMerge
			m.message = "pick the mission to merge " + p.Name + " into, then enter; esc cancels"
		}
	case "s":
		if s := m.sessionOf(r); s != nil && s.ID != "" && m.core.Launches != nil {
			m.startInput(inSend, sessionKey(*s), "", "", false)
			m.inLabel = titleOf(*s)
		}
	case "S":
		if p := m.projectOf(r); p != nil {
			key, name := p.Key, p.Name
			return m, m.projectAction(core.ProjectHost(*p), []string{"project", "split", key}, func() (string, error) {
				n, err := m.core.Store.Split(key)
				if err == nil && n == 0 {
					err = fmt.Errorf("%s has no merges", name)
				}
				return fmt.Sprintf("split %d merged missions back out", n), err
			})
		}
	case "K":
		if ss, label := m.killTargets(r); len(ss) > 0 && !m.dying(ss) {
			m.message = "counting what killing " + label + " ends"
			return m, m.weighKill(ss, label)
		}
	case "z":
		return m.toggleOff(r)
	case "M":
		return m.moveIn(r)
	case "w":
		return m.moveOut(r)
	case "T":
		if s := m.sessionOf(r); s != nil {
			live, to := *s, core.Other(s.Harness)
			m.confirm("end "+live.Label()+" and relaunch it in "+to+"?", m.do(func() (string, error) { return m.core.Relaunch(live, to) }))
		}
	case "p":
		if p := m.projectOf(r); p != nil {
			key, ph := p.Key, p.Phases
			if ph.Current+1 >= len(ph.Names) {
				m.message = p.Name + " has no next phase; P sets its phases"
				return m, nil
			}
			m.confirm("advance "+p.Name+" to "+ph.Names[ph.Current+1]+"?", m.projectAction(core.ProjectHost(*p), []string{"phase", "next", "-p", key}, func() (string, error) {
				ph, err := m.core.Store.NextPhase(key)
				return phaseText(ph), err
			}))
		}
	case "P":
		if p := m.projectOf(r); p != nil {
			m.startProjectInput(inPhases, *p, strings.Join(p.Phases.Names, ", "), false)
		}
	case "v":
		if p := m.projectOf(r); p != nil {
			m.startProjectInput(inVibe, *p, "", false)
		}
	}
	return m, nil
}

// toggleOff turns ym off, or back on, for the row's goal or chief, else its session, or a mission's root session.
func (m Model) toggleOff(r row) (tea.Model, tea.Cmd) {
	var t core.OffTarget
	var off bool
	switch s := m.sessionOf(r); {
	case r.node != nil && r.node.Manager.Host == "":
		mg := r.node.Manager
		t, off = core.OffTarget{Manager: &mg}, !r.node.Off
	case s != nil && s.Remote == "":
		t, off = core.OffTarget{Session: s.Key()}, !s.Off
	case r.project != nil && len(r.project.Sessions) > 0 && r.project.Sessions[0].Remote == "":
		t, off = core.OffTarget{Session: r.project.Sessions[0].Key()}, !r.project.Sessions[0].Off
	default:
		return m, nil
	}
	board := m.board
	return m, m.do(func() (string, error) { return m.core.SetOff(board, t, off) })
}

// confirm asks ask on the footer; y runs yes, n or esc cancels.
func (m *Model) confirm(ask string, yes tea.Cmd) {
	m.ask, m.yes, m.back, m.mode, m.marks = ask, yes, m.mode, modeConfirm, nil
	m.confirmDetails = nil
}

func (m *Model) show(key, text string) {
	m.back, m.mode, m.screenKey, m.screen = m.mode, modeScreen, key, text
	m.scrollY, m.screenCopy = 0, ""
}

func (m *Model) loadItems() {
	items, err := m.core.ItemsIn(m.board, m.itemsOf, true)
	if err != nil {
		m.message = "error: " + err.Error()
	}
	m.items = items
	m.clamp()
}

// killable is the live session K ends: the selected session or permission prompt, the session an agent runs in, or a mission's only session.
func (m Model) killable(r row) *core.Live {
	switch {
	case r.need != nil && r.item == nil:
		return r.session
	case r.need != nil || r.dormant != nil || r.later:
		return nil
	case r.session != nil:
		return r.session
	case r.project != nil && r.item == nil:
		if len(r.project.Sessions) == 1 {
			return &r.project.Sessions[0]
		}
		return nil
	case m.mode == modeSession || m.mode == modeAgent:
		if s, ok := m.session(); ok {
			return s
		}
	}
	return nil
}

// repoOf is the directory a new session started from row r branches from: the row's repository, else ym's own directory.
func (m Model) repoOf(r row) string {
	key := ""
	switch {
	case r.node != nil:
		key = r.node.Manager.Repo
	case r.need != nil && r.need.Goal != nil:
		key = r.need.Goal.Repo
	case r.dormant != nil:
		key = r.dormant.RepoKey
	case r.session != nil:
		key = r.session.RepoKey
	case r.project != nil:
		key = r.project.RepoDir
	case r.repo != nil:
		key = r.repo.Dir
	}
	if key == "" && m.mode == modeRepo {
		if rp, ok := m.board.Repo(m.repo); ok {
			key = rp.Dir
		}
	}
	if key == "" {
		if p, ok := m.board.Project(m.detail); ok && m.mode != modeList {
			key = p.RepoDir
		}
	}
	if key != "" {
		return strings.TrimSuffix(key, string(filepath.Separator)+".git")
	}
	dir, _ := os.Getwd()
	return dir
}

func phaseText(p core.Phases) string {
	if len(p.Names) == 0 {
		return "phases cleared"
	}
	parts := make([]string, len(p.Names))
	for i, n := range p.Names {
		parts[i] = n
		if i == p.Current {
			parts[i] = "> " + n
		}
	}
	return "phases: " + strings.Join(parts, ", ")
}

// scrollBy keeps the expanded page within its visible text.
func (m *Model) scrollBy(n int) {
	m.scrollY = max(0, min(m.scrollY+n, m.prepareView().scrollLimit))
}

// revive resumes a launched session whose agent exited.
// revive resumes an exited launched session, here or on its host, and goes to it.
func (m Model) revive(d core.Dormant) (tea.Model, tea.Cmd) {
	if m.core.Launches == nil {
		m.message = "no launcher to revive " + d.Key
		return m, nil
	}
	l, c := m.core.Launches, m.core
	if host, _ := m.splitHost(d.Key); host != "" {
		if err := m.silent(host); err != nil {
			m.refuse(d.Key, "revive", err)
			return m, nil
		}
	}
	m.message = "reviving " + d.Key + "…"
	return m, func() tea.Msg {
		out, err := l.Revive(d.Key)
		if err != nil {
			return doneMsg{"", err}
		}
		return revivedMsg{key: d.Key, message: out, open: openLaunch(c, d.Key)}
	}
}

// revivedMsg is a revived session to go to.
type revivedMsg struct {
	key, message string
	open         *exec.Cmd
}

// openLaunch is the command that shows the launched session key in this terminal: ym open on its host, or here.
func openLaunch(c *core.Core, key string) *exec.Cmd {
	if host, rest, ok := c.RemoteRef(key); ok && c.Remotes != nil {
		return c.Remotes.Attach(host, "open", "--no-board", rest)
	}
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	cmd := exec.Command(self, "open", key)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd
}

// lastExited is the mission's most recently started exited session, for o on a mission nothing runs in.
func lastExited(p *core.Project) (core.Dormant, bool) {
	if p == nil || len(p.Dormant) == 0 {
		return core.Dormant{}, false
	}
	last := p.Dormant[0]
	for _, d := range p.Dormant[1:] {
		if d.Started.After(last.Started) {
			last = d
		}
	}
	return last, true
}

// push enters a deeper level, remembering where esc returns to.
func (m *Model) push(to mode) {
	r, _ := m.selected()
	m.stack = append(m.stack, frame{key: rowKey(r), mode: m.mode, cursor: m.cursor, detail: m.detail, sess: m.sess, agent: m.agent, repo: m.repo, goal: m.goal, chief: m.chief, scroll: m.scrollY, paging: m.textPaging})
	m.mode, m.cursor, m.textPaging, m.scrollY = to, 0, false, 0
}

func (m *Model) pop() {
	f := m.stack[len(m.stack)-1]
	m.stack = m.stack[:len(m.stack)-1]
	m.mode, m.cursor = f.mode, f.cursor
	m.detail, m.sess, m.agent, m.repo, m.goal, m.chief = f.detail, f.sess, f.agent, f.repo, f.goal, f.chief
	m.scrollY, m.textPaging = f.scroll, f.paging
	m.follow(f.key, nil, nil)
}

// expand shows an item in full; its keys act on it there.
func (m Model) expand(id string) (tea.Model, tea.Cmd) {
	m.whyAt, m.scrollY, m.textPaging = 0, 0, false
	if _, _, remote := m.core.RemoteRef(id); remote {
		for _, it := range m.remoteItems() {
			if it.Key() == id {
				m.why, m.back, m.mode = &it, m.mode, modeWhy
				return m, nil
			}
		}
	}
	it, err := m.core.Store.Item(id)
	if err != nil {
		m.message = "error: " + err.Error()
		return m, nil
	}
	m.why, m.back, m.mode = &it, m.mode, modeWhy
	return m, nil
}

func (m Model) projectOf(r row) *core.Project {
	if r.need != nil {
		return nil
	}
	if r.project != nil && r.session == nil && r.item == nil && r.member == nil && r.dormant == nil {
		return r.project
	}
	if m.mode == modeDetail || m.mode == modeSession {
		if p, ok := m.board.Project(m.detail); ok {
			return &p
		}
	}
	return nil
}

// startInput opens the input line. A fresh initial text is a default: enter accepts it, typing replaces it.
func (m *Model) startInput(kind inputKind, item, project, initial string, fresh bool) {
	m.back = m.mode
	m.mode, m.inKind, m.inItem, m.inProj, m.input = modeInput, kind, item, project, []rune(initial)
	m.fresh = fresh && initial != ""
	m.inHost = ""
}

func (m *Model) startProjectInput(kind inputKind, p core.Project, initial string, fresh bool) {
	m.startInput(kind, "", p.Key, initial, fresh)
	m.inHost, m.inLabel = core.ProjectHost(p), p.Name
}

func (m Model) inputKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.picking() {
		return m.optKey(k)
	}
	if next, ok := m.panelInputKey(k); ok {
		return next, nil
	}
	switch k.String() {
	case "esc":
		m.mode = m.back
		return m, nil
	case "backspace":
		if m.fresh {
			m.input, m.fresh = nil, false
		}
		if len(m.input) > 0 {
			m.input = m.input[:len(m.input)-1]
		}
		if m.inKind == inFilter {
			m.filter = string(m.input)
			m.searchFolds = nil
			m.cursor = 0
		}
		m.repoCur, m.pickErr = 0, ""
		return m, nil
	case "ctrl+u":
		m.input, m.fresh, m.repoCur, m.pickErr = nil, false, 0, ""
		return m, nil
	case "up", "down":
		if m.inKind == inNewRepo {
			if k.Code == tea.KeyUp {
				m.repoCur = max(0, m.repoCur-1)
			} else {
				m.repoCur = max(0, min(len(m.repoMatches())-1, m.repoCur+1))
			}
		}
		return m, nil
	case "ctrl+t":
		if m.launching() {
			m.nextTarget()
		}
		return m, nil
	case "shift+tab":
		if m.launching() {
			m.nextLaunchProfile()
		}
		return m, nil
	case "tab":
		if m.launching() {
			m.flipLaunchHarness()
		}
		if m.inKind == inSteer && m.steerHasChief() {
			m.subtree = !m.subtree
		}
		return m, nil
	case "enter":
		text := strings.TrimSpace(string(m.input))
		m.mode = m.back
		switch m.inKind {
		case inGoal, inChief, inRemit, inSteer:
			return m.goalInput(text)
		case inPanel:
			in := m.pn.in
			m.pn.in, m.input = nil, nil
			if in == nil {
				return m, nil
			}
			return in.then(m, text)
		case inBroadcast:
			return m.broadcast(text)
		case inSwitchMany:
			return m.planSwitchMany(text)
		case inPRFeedback:
			if text == "" || m.prFeedback == nil {
				return m, nil
			}
			n, b := *m.prFeedback, m.board
			m.prFeedback = nil
			return m, m.do(func() (string, error) { return m.core.ReturnPR(b, n, text) })
		case inSend:
			if text == "" {
				return m, nil
			}
			s, ok := m.board.Session(m.inItem)
			if !ok {
				m.message = m.inLabel + " is gone"
				return m, nil
			}
			l := m.core.Launches
			return m, m.act(sessionKey(s), "sending", "send", func() (string, error) { return l.Send(s, text) })
		case inFilter:
			m.filter, m.cursor = text, 0
		case inAnswer:
			if text == "" {
				return m, nil
			}
			id, board := m.inItem, m.board
			return m, m.do(func() (string, error) {
				it, d, err := m.core.Answer(board, id, text)
				return it.ID + " answered, " + d.String(), err
			})
		case inDismiss:
			id, board := m.inItem, m.board
			return m, m.do(func() (string, error) {
				it, d, err := m.core.Dismiss(board, id, text)
				return it.ID + " dismissed, " + d.String(), err
			})
		case inLater:
			if text == "" || m.laterRow == nil {
				return m, nil
			}
			n := *m.laterRow
			return m, m.do(func() (string, error) { return n.ID() + " later", m.core.SnoozeNeed(n, text) })
		case inDismissLater:
			if text == "" {
				return m, nil
			}
			var ids []string
			for _, n := range m.board.Later {
				if n.Item != nil && n.Item.State == core.ItemOpen {
					ids = append(ids, n.Item.Key())
				}
			}
			board := m.board
			return m, m.do(func() (string, error) {
				for _, id := range ids {
					if _, _, err := m.core.Dismiss(board, id, text); err != nil {
						return "", err
					}
				}
				return fmt.Sprintf("dismissed %d items of ended goals", len(ids)), nil
			})
		case inName:
			if text == "" {
				return m, nil
			}
			if host, _, ok := core.SplitRemote(m.inItem); ok {
				if err := core.CheckName(text); err != nil {
					m.mode, m.pickErr = modeInput, err.Error()
					return m, nil
				}
				m.mode, m.pickErr = modeInput, "asking "+host
				c, id, from := m.core, m.inItem, m.inLabel
				if _, rest, ok := core.SplitRemote(from); ok {
					from = rest
				}
				return m, func() tea.Msg {
					_, err := c.RunRemote(host, "goal", "rename", from, text)
					return renamedMsg{id, from, text, err}
				}
			}
			old, err := m.core.Rename(m.inItem, text)
			if err != nil {
				m.mode, m.pickErr = modeInput, err.Error()
				return m, nil
			}
			m.message = old + " is now " + text
			return m, nil
		case inRename:
			key := m.inProj
			return m, m.projectAction(m.inHost, []string{"project", "rename", key, text}, func() (string, error) { return "renamed", m.core.Store.Rename(key, text) })
		case inNew:
			if text == "" {
				return m, nil
			}
			m.newL.Prompt = text
			if m.launchOn != "" {
				return m.launchRemote(text)
			}
			return m.startNew()
		case inNewRepo:
			repo, err := m.pickedRepo(text)
			if err != nil {
				m.mode, m.pickErr = modeInput, err.Error()
				return m, nil
			}
			m.newL.Repo = repo
			if m.forGoal {
				m.startInput(inGoal, "", "", "", false)
			} else {
				m.startInput(inNew, "", "", "", false)
			}
		case inPhases:
			var names []string
			for _, n := range strings.Split(text, ",") {
				if n = strings.TrimSpace(n); n != "" {
					names = append(names, n)
				}
			}
			key := m.inProj
			return m, m.projectAction(m.inHost, []string{"phase", "set", strings.Join(names, ","), "-p", key}, func() (string, error) {
				ph, err := m.core.Store.SetPhases(key, names)
				return phaseText(ph), err
			})
		case inVibe:
			if text == "" {
				return m, nil
			}
			place, why, _ := strings.Cut(text, ":")
			key := m.inProj
			place, why = strings.TrimSpace(place), strings.TrimSpace(why)
			return m, m.projectAction(m.inHost, []string{"vibe", place, "--why", why, "-p", key}, func() (string, error) {
				v, err := m.core.Store.AddVibe(core.Vibe{Place: place, Why: why, Target: key})
				return "vibe: " + v.Place, err
			})
		}
		return m, nil
	default:
		if k.Text == "" || k.Mod.Contains(tea.ModCtrl) || k.Mod.Contains(tea.ModAlt) {
			return m, nil
		}
		return m.typed(k.Text), nil
	}
}

// typed adds text typed or pasted into the input.
func (m Model) typed(text string) Model {
	if m.picking() {
		return m
	}
	if m.fresh {
		m.input, m.fresh = nil, false
	}
	m.input = append(m.input, []rune(text)...)
	if m.inKind == inFilter {
		m.filter = string(m.input)
		m.searchFolds = nil
		m.cursor = 0
	}
	m.repoCur, m.pickErr = 0, ""
	return m
}

func (m Model) startNew() (tea.Model, tea.Cmd) {
	n, c := m.newL, m.core
	m.message = "starting " + n.Harness + "…"
	return m, m.launchDo("session", n.Prompt, func() (string, error) {
		msg, err := c.StartNew(n)
		if err == nil {
			err = m.launchedHere("session", n.Harness)
		}
		first, _, _ := strings.Cut(msg, "\n")
		return "started " + first, err
	})
}

// launchDo is do for a launch, whose failure also becomes an item for the owner so it outlasts the status line.
func (m Model) launchDo(what, ask string, f func() (string, error)) tea.Cmd {
	c := m.core
	return m.do(func() (string, error) {
		msg, err := f()
		if err == nil {
			return msg, nil
		}
		it, ferr := c.LaunchFailed(what, ask, err)
		if ferr != nil {
			return msg, errors.Join(err, ferr)
		}
		return msg, fmt.Errorf("%w (item %s)", err, it.Key())
	})
}

func (m Model) do(f func() (string, error)) tea.Cmd {
	return func() tea.Msg {
		msg, err := f()
		return doneMsg{msg, err}
	}
}

// open focuses the session behind the row; a session in several processes asks which one.
func (m Model) open(r row) (tea.Model, tea.Cmd) {
	if r.backlog != nil {
		url, open := r.backlog.URL, m.openURL
		return m, m.do(func() (string, error) { return "opened " + url, open(url) })
	}
	key, harness := "", ""
	switch {
	case r.session != nil:
		key, harness = terminalRef(*r.session), r.session.Harness
	case r.item != nil:
		key, harness = r.item.Session, r.item.Harness
		if r.item.Host != "" {
			key = core.RemoteKey(r.item.Host, key)
		}
		if mg, ok := m.board.Org.ManagerOf(key); ok && mg.Session != "" {
			key, harness = mg.Session, mg.Harness
			if mg.Host != "" {
				key = core.RemoteKey(mg.Host, key)
			}
		}
		if s := m.sessionOf(r); s != nil {
			key, harness = terminalRef(*s), s.Harness
		}
	case r.project != nil && len(r.project.Sessions) > 0:
		key, harness = terminalRef(r.project.Sessions[0]), r.project.Sessions[0].Harness
	case m.mode == modeAgent || m.mode == modeSession:
		if s, ok := m.session(); ok {
			key, harness = terminalRef(*s), s.Harness
		}
	}
	if key == "" {
		if d, ok := lastExited(r.project); ok && r.session == nil && r.item == nil {
			return m.revive(d)
		}
		if r.project != nil {
			m.message = "nothing runs in " + r.project.Name + " and ym launched none of its sessions, so there is nothing to resume"
		}
		return m, nil
	}
	opened := key
	if s, ok := m.board.Session(key); ok {
		opened = sessionKey(s)
	}
	if err := m.core.Store.MarkOpened(opened, time.Now()); err != nil {
		m.message = "error: " + err.Error()
	}
	ts := m.core.Targets(m.board, key, harness)
	switch len(ts) {
	case 0:
		m.message = "no live process and no resume command for " + core.Short(key)
		return m, nil
	case 1:
		return m, m.focus(ts[0])
	}
	m.targets, m.back, m.mode, m.cursor2 = ts, m.mode, modePick, 0
	return m, nil
}

func (m Model) focus(t core.Target) tea.Cmd {
	if m.beside {
		return m.do(func() (string, error) {
			err := m.core.OpenBeside(t)
			switch {
			case errors.Is(err, core.ErrNoHost) && t.Handle != nil:
				return "runs in " + t.String() + "; O opens it beside ym only when ym runs inside tmux", nil
			case errors.Is(err, core.ErrNoHost):
				return t.Advice(), nil
			}
			return "opened " + t.String() + " beside", err
		})
	}
	cmd, err := m.core.AttachCmd(t)
	if err != nil {
		if t.Remote != "" {
			return func() tea.Msg { return doneMsg{"", err} }
		}
		hostErr := "can't read ym's tmux: " + err.Error()
		return func() tea.Msg { return doneMsg{core.UnreadAdvice(hostErr), nil} }
	}
	if cmd != nil {
		if t.Remote != "" {
			return m.attachRemote(t, cmd)
		}
		return tea.Exec(attached{cmd, m.out}, func(err error) tea.Msg { return doneMsg{"back from " + t.String(), err} })
	}
	return m.do(func() (string, error) {
		err := m.core.Focus(t)
		if errors.Is(err, core.ErrNoHost) {
			return t.Advice(), nil
		}
		return "opened " + t.String(), err
	})
}

func (m Model) pickKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	n := len(m.targets)
	if m.moveHosts != nil {
		n = len(m.moveHosts)
	}
	switch k.String() {
	case "esc", "q":
		m.mode, m.moveHosts = m.back, nil
	case "up", "k":
		if m.cursor2 > 0 {
			m.cursor2--
		}
	case "down", "j":
		if m.cursor2 < n-1 {
			m.cursor2++
		}
	case "enter":
		m.mode = m.back
		if m.moveHosts != nil {
			host, ref := m.moveHosts[m.cursor2], m.moveRef
			m.moveHosts = nil
			mv := m.core.Launches.(core.Mover)
			m.message = "moving " + core.Short(ref) + " to " + m.hostTag(host) + " once it sits idle…"
			ch := make(chan moveMsg, 16)
			go func() {
				out, err := mv.Move(ref, host, func(s string) { ch <- moveMsg{line: "moving " + core.Short(ref) + ": " + s, ch: ch} })
				ch <- moveMsg{line: out, err: err, done: true}
				close(ch)
			}()
			return m, waitMove(ch)
		}
		return m, m.focus(m.targets[m.cursor2])
	}
	return m, nil
}

// moveOut picks a remembered host to move the row's session to, with its conversation and work.
func (m Model) moveOut(r row) (tea.Model, tea.Cmd) {
	s := m.sessionOf(r)
	if s == nil {
		return m, nil
	}
	if _, ok := m.core.Launches.(core.Mover); !ok || s.Remote != "" {
		m.message = core.Short(s.Key()) + " runs on " + m.hostTag(s.Remote) + "; w moves a session of this host"
		return m, nil
	}
	var hosts []string
	if m.core.Remotes != nil {
		hosts = m.core.Remotes.Hosts()
	}
	if len(hosts) == 0 {
		m.message = "no host to move to; ym remote <host> adds one"
		return m, nil
	}
	m.moveRef, m.moveHosts, m.back, m.mode, m.cursor2 = sessionKey(*s), hosts, m.mode, modePick, 0
	return m, nil
}

// moveIn asks to end the row's idle session in the terminal it runs in and resume its conversation on ym's server; busy ones stay.
func (m Model) moveIn(r row) (tea.Model, tea.Cmd) {
	s := m.sessionOf(r)
	switch {
	case s == nil || m.core.Launches == nil:
		return m, nil
	case !s.Adoptable():
		m.message = s.Unadoptable()
		return m, nil
	case len(s.Copies) > 1:
		m.message = core.Short(s.Key()) + " runs in several processes; M moves one that runs once"
		return m, nil
	case !s.Settled():
		m.message = core.Short(s.Key()) + " is busy; M moves it only while it sits idle"
		return m, nil
	}
	live, l := *s, m.core.Launches
	m.confirm("move "+titleOf(live)+" into ym? it ends in its terminal once idle, resumes on ym's tmux and opens", func() tea.Msg {
		t, err := l.Adopt(live, nil)
		return adoptedMsg{t, err}
	})
	return m, nil
}

// each runs f on every ref, going on past failures, and joins what it said.
// sessionOf is the session a row or the open view is about.
func (m Model) rowProject(r row) string {
	if r.project != nil {
		return projectRef(*r.project)
	}
	if r.session.Project != "" && r.session.Remote == "" {
		return r.session.Project
	}
	return m.sessionProject(sessionKey(*r.session))
}

func (m Model) sessionOf(r row) *core.Live {
	switch {
	case r.session != nil && r.member == nil:
		return r.session
	case r.item != nil:
		key, host, harness := r.item.Session, r.item.Host, r.item.Harness
		ref := key
		if host != "" {
			ref = core.RemoteKey(host, key)
		}
		if mg, ok := m.board.Org.ManagerOf(ref); ok && mg.Session != "" {
			key, host, harness = mg.Session, mg.Host, mg.Harness
		}
		var found *core.Live
		for i := range m.board.Sessions {
			s := &m.board.Sessions[i]
			if s.Remote != host || s.Key() != key || harness != "" && s.Harness != harness {
				continue
			}
			if found != nil && found.Ref() != s.Ref() {
				return nil
			}
			found = s
		}
		return found
	case m.mode == modeSession || m.mode == modeAgent:
		if s, ok := m.session(); ok {
			return s
		}
	}
	return nil
}

func titleOf(s core.Live) string {
	if s.Title != "" {
		return s.Title
	}
	return core.Short(s.Key())
}

// remoteItems are the items other hosts last reported, open and lately closed, with their history.
func (m Model) remoteItems() []core.Item {
	var out []core.Item
	for _, r := range m.board.Remotes {
		out = append(append(out, r.Items...), r.Closed...)
	}
	return out
}

// revision is the commit this ym was built from, short, or its build time when it carries no commit.
func revision() string {
	if rev := buildinfo.Commit(); rev != "" {
		return rev[:min(7, len(rev))]
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "build"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.time" {
			return "build " + s.Value
		}
	}
	return "build "
}

// launchProfiles are the accounts on the launch target, both harnesses, in board order.
func (m Model) launchProfiles() []core.LoginProfile {
	if m.launchOn == "" {
		return m.board.Profiles
	}
	for _, r := range m.board.Remotes {
		if r.Host == m.launchOn {
			return r.Profiles
		}
	}
	return nil
}

// nextLaunchProfile steps from auto through every account on the target, switching to the harness the account runs.
func (m *Model) nextLaunchProfile() {
	ps := m.launchProfiles()
	at := -1
	if m.newL.Profile != "" {
		at = slices.IndexFunc(ps, func(p core.LoginProfile) bool { return p.Harness == m.newL.Harness && p.ID == m.newL.Profile })
	}
	if at+1 >= len(ps) {
		m.newL.Profile = ""
		return
	}
	m.newL.Harness, m.newL.Profile = ps[at+1].Harness, ps[at+1].ID
}

// flipLaunchHarness switches harness and keeps the chosen account when the other harness has one by that name.
func (m *Model) flipLaunchHarness() {
	m.newL.Harness = nextLaunchHarness(m.newL.Harness)
	if !slices.ContainsFunc(m.launchProfiles(), func(p core.LoginProfile) bool { return p.Harness == m.newL.Harness && p.ID == m.newL.Profile }) {
		m.newL.Profile = ""
	}
}
