package core

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// stuckFailures is how many launches in a row may fail before a manager or chief counts as stuck.
const stuckFailures = 3

// Stuck reports whether ym gave up waiting for the manager to come up and told the owner.
func (m Manager) Stuck() bool { return m.Failures >= stuckFailures }

// Label names the manager for messages: its role and name.
func (m Manager) Label() string { return m.Role + " " + m.Shown() }

// Org is every manager and chief, every goal, and which manager each session ever ran as.
type Org struct {
	Managers map[string]Manager
	Goals    map[string]Goal
	// Sessions maps each session a manager has run as to the manager.
	Sessions map[string]string
	order    []string
	// hostNames are names other hosts' managers, chiefs and goals were last known by, by host/id.
	hostNames map[string]string
	// self is what this host calls itself, so a ref under it reads as this host's own.
	self string
}

func (c *Core) LoadOrg() (Org, error) {
	o := Org{Managers: map[string]Manager{}, Goals: map[string]Goal{}}
	names, err := c.Store.hostNames()
	if err != nil {
		return o, err
	}
	o.hostNames, o.self = names, c.SelfName()
	ms, err := c.Store.Managers()
	if err != nil {
		return o, err
	}
	for _, m := range ms {
		o.Managers[m.ID] = m
		if !m.Retired {
			o.order = append(o.order, m.ID)
		}
	}
	gs, err := c.Store.Goals()
	if err != nil {
		return o, err
	}
	closures, err := c.Store.goalClosures()
	if err != nil {
		return o, err
	}
	archived, err := c.Store.goalsArchived()
	if err != nil {
		return o, err
	}
	for _, g := range gs {
		if cl, ok := closures[g.ID]; ok {
			g.Closure = &cl
		}
		g.Archived = archived[g.ID]
		o.Goals[g.ID] = g
	}
	o.Sessions, err = c.Store.ManagerSessions()
	return o, err
}

// Ordered lists the managers and chiefs that are not retired, oldest first.
func (o Org) Ordered() []Manager {
	out := make([]Manager, 0, len(o.order))
	for _, id := range o.order {
		out = append(out, o.Managers[id])
	}
	return out
}

// ManagerOf is the manager session runs as, if any.
func (o Org) ManagerOf(session string) (Manager, bool) {
	m, ok := o.Managers[o.Sessions[session]]
	return m, ok
}

// Active reports whether m still runs its goal or oversees its reports: not retired, and its goal, if any, not ended.
func (o Org) Active(m Manager) bool {
	g, hasGoal := o.Goals[m.GoalID]
	return !m.Retired && !(hasGoal && g.Ended())
}

// Above is the first manager or chief at or above id that is not retired, stuck or ended; one waiting to launch keeps its asks.
// Owner when the climb runs out; a chief on another host ends it here, and that host climbs on.
func (o Org) Above(id string) string {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		seen[id] = true
		m, ok := o.Managers[id]
		if _, _, remote := SplitRemote(id); remote && !ok {
			return id
		}
		if !ok {
			return Owner
		}
		if o.Active(m) && !m.Stuck() {
			return id
		}
		id = m.ParentID
	}
	return Owner
}

// Recipient is who an ask from session goes to: a manager's own ask climbs to its chief; an agent's goes to the nearest manager
// above it in the spawn tree; a session no manager started asks the owner.
func (o Org) Recipient(session string, parents map[string]string) string {
	if m, ok := o.ManagerOf(session); ok {
		return o.Above(m.ParentID)
	}
	seen := map[string]bool{session: true}
	for at := parents[session]; at != "" && !seen[at]; at = parents[at] {
		seen[at] = true
		if m, ok := o.ManagerOf(at); ok {
			return o.Above(m.ID)
		}
	}
	return Owner
}

// Managed is the active manager whose tree session belongs to, the manager itself for its own session.
func (o Org) Managed(session string, parents map[string]string) (Manager, bool) {
	seen := map[string]bool{}
	for at := session; at != "" && !seen[at]; at = parents[at] {
		seen[at] = true
		if m, ok := o.ManagerOf(at); ok {
			return m, o.Active(m)
		}
	}
	return Manager{}, false
}

// Subtree lists id and every manager and chief below it, the reports of a retired chief included and the retired chief not.
func (o Org) Subtree(id string) []Manager { return o.subtree(o.reports(), id) }

// Below is Subtree with the retired chiefs in it.
func (o Org) Below(id string) []Manager { return o.below(o.reports(), id) }

// chiefOver is the chief m reports to, past any retired one on this host; "" when the climb runs out.
func (o Org) chiefOver(m Manager) string {
	seen := map[string]bool{m.ID: true}
	for at := m.ParentID; at != "" && !seen[at]; {
		seen[at] = true
		up, ok := o.Managers[at]
		if !ok || !up.Retired {
			return at
		}
		at = up.ParentID
	}
	return ""
}

// reports maps each manager or chief to the ones reporting to it: the running in order, then the retired, whose reports still count.
func (o Org) reports() map[string][]string {
	reports := map[string][]string{}
	for _, child := range o.order {
		parent := o.Managers[child].ParentID
		reports[parent] = append(reports[parent], child)
	}
	retired := make([]string, 0, len(o.Managers)-len(o.order))
	for id, m := range o.Managers {
		if m.Retired {
			retired = append(retired, id)
		}
	}
	sort.Strings(retired)
	for _, child := range retired {
		parent := o.Managers[child].ParentID
		reports[parent] = append(reports[parent], child)
	}
	return reports
}

func (o Org) subtree(reports map[string][]string, id string) []Manager {
	return slices.DeleteFunc(o.below(reports, id), func(m Manager) bool { return m.Retired })
}

func (o Org) below(reports map[string][]string, id string) []Manager {
	var out []Manager
	var walk func(string, map[string]bool)
	walk = func(id string, seen map[string]bool) {
		if seen[id] {
			return
		}
		seen[id] = true
		m, ok := o.Managers[id]
		if !ok {
			return
		}
		out = append(out, m)
		for _, child := range reports[id] {
			walk(child, seen)
		}
	}
	walk(id, map[string]bool{})
	return out
}

func (c *Core) parentsFor(b Board, berr error) map[string]string {
	if berr == nil && b.parents != nil {
		return b.parents
	}
	lin, err := c.Store.Lineage()
	if err != nil {
		return map[string]string{}
	}
	return lin.Parent
}

// AddItem files an item against a session, in the session's scope unless it names one, and routes it: an ask from a session a
// manager runs goes to that manager's session instead of the owner's queue.
func (c *Core) AddItem(it Item) (Item, error) {
	b, err := c.Board()
	return c.file(b, err, it, it.Kind == KindReview)
}

func (c *Core) AddOwnerItem(it Item) (Item, error) {
	b, err := c.Board()
	return c.file(b, err, it, true)
}

func (c *Core) file(b Board, berr error, it Item, owner bool) (Item, error) {
	if err := checkOwnerRunChore(it); err != nil {
		return it, err
	}
	owner = owner || it.RunOn != ""
	if it.Scope == "" {
		it.Scope = c.ScopeOf(b, it.Session)
	}
	o, err := c.LoadOrg()
	if err != nil {
		return it, err
	}
	it.Recipient = o.Recipient(c.Resolve(it.Session), c.parentsFor(b, berr))
	foreign, remoteErr := RemoteAssignment{}, error(sql.ErrNoRows)
	if _, local := o.Managed(c.Resolve(it.Session), c.parentsFor(b, berr)); !local {
		foreign, remoteErr = c.remoteOwner(it.Session)
	}
	if remoteErr == nil {
		it.Recipient = RemoteKey(foreign.Origin, foreign.Manager)
	} else if !errors.Is(remoteErr, sql.ErrNoRows) {
		return it, remoteErr
	}

	if owner {
		it.Recipient = Owner
	}
	if it.Recipient == Owner {
		if err := ready(it); err != nil {
			return it, err
		}
	}
	if it.Dossier, err = c.dossier(b, o, it); err != nil {
		return it, err
	}
	if remoteErr == nil {
		it.Dossier.Goal = RemoteKey(foreign.Origin, foreign.Goal)
		it.Dossier.GoalName = foreignGoalName(o, it.Dossier)
	}
	added, err := c.Store.addItem(it)
	if err != nil {
		return added, err
	}
	woken := false
	if m, ok := o.Managed(c.Resolve(it.Session), c.parentsFor(b, berr)); ok {
		if g, ok := o.Goals[m.GoalID]; ok {
			to := "the owner"
			if added.Recipient != Owner {
				to = c.RefName(added.Recipient)
			}
			woken = added.Recipient == m.ID
			e := GoalEvent{Goal: g.ID, Kind: EventAsked, Created: c.now(),
				Payload: askLine(o, added, askerOf(o, it.Session), to, lineMax)}
			if !woken {
				e.Delivered = e.Created
			}
			if _, _, err := c.Store.AddGoalEvent(e); err != nil {
				return added, err
			}
		}
	}
	if added.Recipient == Owner {
		return added, nil
	}
	return added, c.askManager(b, o, added)
}

// askManager hands the item to the manager or chief it is routed to, on this host or another.
func (c *Core) askManager(b Board, o Org, it Item) error {
	current, err := c.Store.Item(it.Key())
	if err != nil {
		return err
	}
	it = current
	if it.Recipient == Owner {
		return nil
	}
	if _, _, remote := SplitRemote(it.Recipient); remote {
		return c.relayAsk(b, o, it)
	}
	to := o.Managers[it.Recipient].Session
	if to == "" {
		to = it.Recipient
	}
	return c.requestAction(b, to, "question", fmt.Sprintf("%s@%d", it.Key(), len(it.History)), askText(b, o, it))
}

func askerOf(o Org, session string) string {
	if m, ok := o.ManagerOf(session); ok {
		return "manager " + m.Shown()
	}
	return "agent " + Short(session)
}

// askText is how an ask reaches the manager or chief it was routed to: one line naming the item, which ym item show prints whole.
func askText(b Board, o Org, it Item) string {
	from := "agent " + Short(it.Session)
	if m, ok := o.ManagerOf(it.Session); ok {
		from = m.Label()
	}
	return askPrefix + askLine(o, it, from, "", lineMax-len(askPrefix))
}

const askPrefix = "ym: "

// askLine is an ask as a wake says it: the item's lead, who asks, whom when that is not the lead again, the question cut so the line
// fits room, and the key to answer it by.
func askLine(o Org, it Item, from, to string, room int) string {
	lead := o.ItemLead(it)
	from = strings.TrimSuffix(from, " "+lead)
	if to != "" && to != lead {
		from += " to " + to
	}
	head, key := lead+" ask from "+from+": ", "  "+it.Key()
	return head + clip(oneLine(it.Question), max(20, room-utf8.RuneCountInString(head+key))) + key
}

// tell hands text to the session: typed or sent when it runs on the board, else queued for its next inbox or relaunch.
// owner marks text as the owner's own words.
func (c *Core) tell(b Board, session, text string, owner bool) error {
	if !owner {
		return c.requestAction(b, session, "directive", "", text)
	}
	if live, ok := c.reach(b, session); ok {
		if c.Launches != nil {
			_, err := c.Launches.Send(live, text)
			return err
		}
		message, err := c.Store.AddMessage(session, text, MsgUncertain)
		if err != nil {
			return err
		}
		err = c.message(live.Session, text, true)
		if err == nil {
			return c.Store.FinishTyping(message.Seq, MsgSent)
		}
		if errors.Is(err, ErrSubmissionUncertain) || errors.Is(err, ErrPendingApproval) {
			return err
		}
		return c.Store.Unclaim(message.Seq)
	}
	_, err := c.Store.AddMessage(session, text, MsgPending)
	return err
}

// reroute hands every open item waiting on a manager or chief that can no longer answer to the next one up, or to the owner.
func (c *Core) reroute(b Board, o Org) error {
	items, err := c.Store.Items(ItemFilter{States: []string{ItemOpen}})
	if err != nil {
		return err
	}
	available := c.answeringOrg(b, o)
	for _, it := range items {
		if it.Recipient == Owner {
			continue
		}
		up := available.Above(it.Recipient)
		if up == it.Recipient {
			continue
		}
		changed, err := c.Store.rerouteItem(it, up, "supervisor unavailable")
		if err != nil {
			return err
		}
		if !changed {
			continue
		}
		was := it.Recipient
		it.Recipient = up
		if missing := Missing(it); up == Owner && len(missing) > 0 && o.Active(o.Managers[was]) && b.Alive(o.Managers[was]) {
			if err := c.Store.SetPreparer(it.Seq, was); err != nil {
				return err
			}
			if err := c.tell(b, o.Managers[was].Session, prepareText(it, missing), false); err != nil {
				return err
			}
		}
		if up != Owner {
			if err := c.askManager(b, o, it); err != nil {
				return err
			}
		}
	}
	return nil
}

// carrier is the session that carries id's conversation now: its continuation, or the current session of the manager it ran as.
func (c *Core) carrier(o Org, id string) string {
	id = c.Resolve(id)
	if m, ok := o.ManagerOf(id); ok && m.Session != "" {
		return m.Session
	}
	return id
}
