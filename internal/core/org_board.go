package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
)

// DoneShown is how long a done goal stays on the board's goal tree, unless the owner clears it sooner.
const DoneShown = 24 * time.Hour

// How a goal or chief stands, worst last.
const (
	StandDone   = "done"
	StandKilled = "killed"
	StandMoving = "moving"
	StandQuiet  = "quiet"
	// StandAdrift is a goal whose manager or an agent of it is busy going nowhere.
	StandAdrift = "adrift"
	StandDown   = "not observed"
	StandStuck  = "stuck"
	// StandVerifying is a goal its manager called done while ym checks it.
	StandVerifying = "verifying"
)

var standRank = map[string]int{StandDone: 0, StandKilled: 0, StandVerifying: 1, StandMoving: 1, StandQuiet: 2, StandAdrift: 3, StandDown: 4, StandStuck: 5, StandOff: 1}

// Node is a manager or chief on the board: its goal, its live session, the agents it runs, and the reports below a chief.
type Node struct {
	WakeAttemptedAt, WakeDeliveredAt, WakeAcknowledgedAt time.Time
	Manager                                              Manager
	Goal                                                 *Goal
	Live                                                 *Live
	Verifiers                                            []Live
	DormantVerifiers                                     []Dormant
	Agents                                               []Live
	// Workers are the agents and subagents working for the goal, as they stand now.
	Workers  []Worker
	Children []Node
	// Repo is the goal's repository's identity, as a mission's Project.Repo names it.
	Repo     string
	Standing string
	// Feed is the goal's news for the owner.
	Feed Feed
	// Steer is the newest revision of what the goal or chief is about, nil when it was never steered.
	Steer *Steer
	Fresh Freshness
	// Stats are the goal's or chief's own numbers by the reading of the host it runs on; a chief's leave out its reports'.
	Stats Stats
	// Off is set while the owner has ym off for the goal or chief.
	Off bool
}

// Unread is how much news the owner has not read on the node's goal, or on every goal below a chief.
func (n Node) Unread() int {
	total := n.Feed.Unread
	for _, c := range n.Children {
		total += c.Unread()
	}
	return total
}

// Count is how many goals the node stands for, itself or its reports'.
func (n Node) Count() int {
	if n.Goal != nil {
		return 1
	}
	total := 0
	for _, c := range n.Children {
		total += c.Count()
	}
	return total
}

// Find is the node with manager id at or below n.
func (n Node) Find(id string) (Node, bool) {
	if n.Manager.ID == id {
		return n, true
	}
	for _, c := range n.Children {
		if f, ok := c.Find(id); ok {
			return f, true
		}
	}
	return Node{}, false
}

// Node finds the manager or chief id anywhere in the board's tree.
func (b Board) Node(id string) (Node, bool) {
	for _, n := range b.Tree {
		if f, ok := n.Find(id); ok {
			return f, true
		}
	}
	return Node{}, false
}

// tree builds the goal tree: chiefs over managers, each manager with its goal, session and agents. A goal that ended and was
// cleared from the owner's queue leaves the tree.
func (c *Core) tree(b *Board, o Org, feeds map[string]Feed) error {
	agents := map[string][]Live{}
	verifiers := map[string][]Live{}
	dormantVerifiers := map[string][]Dormant{}
	seenVerifiers := map[string]bool{}
	for _, s := range b.Sessions {
		if v, ok := b.Verifier(s); ok {
			if identity := s.Harness + "/" + s.UsageKey(); !seenVerifiers[identity] {
				seenVerifiers[identity] = true
				verifiers[v.Goal] = append(verifiers[v.Goal], s)
			}
			continue
		}
		if m, _ := o.Managed(sessionOn(s.Remote, s.Key()), b.parents); m.ID != "" && m.Session != s.Key() {
			agents[m.ID] = append(agents[m.ID], s)
		}
	}
	for i := range b.Projects {
		p := &b.Projects[i]
		var v VerifierSession
		var verifier bool
		for _, s := range p.Sessions {
			if v, verifier = b.Verifier(s); verifier {
				break
			}
		}
		if !verifier {
			for _, d := range p.Dormant {
				if v, verifier = b.VerifierSessions[sessionOn(d.Remote, d.ID())]; verifier {
					break
				}
			}
		}
		for _, d := range p.Dormant {
			if binding, ok := b.VerifierSessions[sessionOn(d.Remote, d.ID())]; ok {
				dormantVerifiers[binding.Goal] = append(dormantVerifiers[binding.Goal], d)
			}
		}
		if verifier {
			p.Verifier = &v
			p.Manager = o.Goals[v.Goal].ManagerID
			continue
		}
		root := p.Key
		if host := ProjectHost(*p); host != "" {
			root = qualifyFrom(b.self, host, root)
		}
		if m, ok := o.ManagerOf(root); ok {
			b.Projects[i].Manager = m.ID
			continue
		}
		// A manager whose goal ended still spawned its sessions, so they never count as the owner's.
		for _, s := range b.Projects[i].Sessions {
			if m, _ := o.Managed(sessionOn(s.Remote, s.Key()), b.parents); m.ID != "" {
				b.Projects[i].Manager = m.ID
				break
			}
		}
		if b.Projects[i].Manager == "" {
			for _, d := range b.Projects[i].Dormant {
				if m, _ := o.Managed(sessionOn(d.Remote, d.ID()), b.parents); m.ID != "" {
					b.Projects[i].Manager = m.ID
					break
				}
			}
		}
	}
	steers, err := c.Store.LatestSteers()
	if err != nil {
		return err
	}
	off, err := c.Store.offTargets()
	if err != nil {
		return err
	}
	fresh, err := c.freshness(o, b.Remotes)
	if err != nil {
		return err
	}
	actions, err := c.Store.Activations()
	if err != nil {
		return err
	}
	attempted, delivered, acknowledged := map[string]time.Time{}, map[string]time.Time{}, map[string]time.Time{}
	for _, a := range actions {
		manager := a.Recipient
		if m, ok := o.ManagerOf(a.TargetSession); ok {
			manager = m.ID
		}
		if a.Dispatched.After(attempted[manager]) {
			attempted[manager] = a.Dispatched
		}
		if a.DeliveredAt.After(delivered[manager]) {
			delivered[manager] = a.DeliveredAt
		}
		if a.AcknowledgedAt.After(acknowledged[manager]) {
			acknowledged[manager] = a.AcknowledgedAt
		}
	}
	ordered := o.Ordered()
	shown := map[string]bool{}
	reports := map[string][]Manager{}
	for _, m := range ordered {
		if g, ok := o.Goals[m.GoalID]; ok && (g.State == GoalDropped || ((g.State == GoalDone || g.State == GoalKilled) && (!g.AckedAt.IsZero() || b.At.Sub(g.DoneAt) >= DoneShown))) {
			continue
		}
		shown[m.ID] = true
		reports[m.ParentID] = append(reports[m.ParentID], m)
	}
	var build func(Manager, map[string]bool) Node
	build = func(m Manager, seen map[string]bool) Node {
		seen[m.ID] = true
		n := Node{WakeAttemptedAt: attempted[m.ID], WakeDeliveredAt: delivered[m.ID], WakeAcknowledgedAt: acknowledged[m.ID], Manager: m, Agents: agents[m.ID], Verifiers: verifiers[m.GoalID], DormantVerifiers: dormantVerifiers[m.GoalID], Fresh: fresh[m.ID], Off: managerOff(off, o, b.parents, m)}
		if st, ok := steers[m.ID]; ok {
			n.Steer = &st
		}
		if g, ok := o.Goals[m.GoalID]; ok {
			n.Goal = &g
			n.Feed = feeds[g.ID]
			if n.Repo = c.gitFor(g.Repo, b.At).ID(); n.Repo == "" {
				n.Repo = g.Repo
			}
		}
		if s, ok := b.Session(sessionOn(m.Host, m.Session)); ok {
			n.Live = &s
		}
		if n.Goal != nil {
			n.Goal.LastMovedAt = n.observedAt(b.At)
			o.Goals[n.Goal.ID] = *n.Goal
		}
		n.Workers = n.workers(b.At, c.Woke)
		for _, child := range reports[m.ID] {
			if !seen[child.ID] {
				n.Children = append(n.Children, build(child, seen))
			}
		}
		n.Standing = c.standing(*b, n)
		return n
	}
	seen := map[string]bool{}
	for _, m := range ordered {
		if !shown[m.ID] || (m.ParentID != "" && shown[m.ParentID]) {
			continue
		}
		b.Tree = append(b.Tree, build(m, seen))
	}
	return nil
}

// observedAt is the latest available activity evidence, without the legacy synthetic movement clock.
func (n Node) observedAt(now time.Time) time.Time {
	at := n.Goal.CreatedAt
	see := func(t time.Time) {
		if t.After(at) && !t.After(now) {
			at = t
		}
	}
	see(n.Goal.ObservedAt)
	see(n.Feed.ObservedAt)
	for _, e := range n.Feed.Recent {
		for _, kind := range movementKinds {
			if e.Kind == kind {
				see(e.Created)
				break
			}
		}
	}
	if n.Live != nil {
		see(n.Live.lastActive())
	}
	for _, s := range n.Agents {
		see(s.lastActive())
	}
	return at
}

func (c *Core) standing(b Board, n Node) string {
	own := StandMoving
	m := n.Manager
	st, remote := b.remoteStanding[m.ID]
	switch {
	case remote:
		own = st
		if own == "down" {
			own = StandDown
		}
	case n.Goal != nil && n.Goal.State == GoalDone:
		own = StandDone
	case n.Goal != nil && n.Goal.State == GoalKilled:
		own = StandKilled
	case n.Goal != nil && n.Goal.State == GoalVerifying:
		own = StandVerifying
	case n.Off:
		own = StandOff
	case m.Stuck() || (n.Goal != nil && n.Goal.State == GoalStuck):
		own = StandStuck
	case !b.Alive(m) && !(m.LastError == "" && b.At.Sub(m.LaunchedAt) < StartGrace):
		own = StandDown
	case n.Adrift():
		own = StandAdrift
	case m.Nudges > 0 || (n.Goal != nil && b.At.Sub(n.Goal.LastMovedAt) > QuietAfter):
		own = StandQuiet
	}
	if n.Goal != nil {
		return own
	}
	worst := own
	for _, ch := range n.Children {
		if standRank[ch.Standing] > standRank[worst] {
			worst = ch.Standing
		}
	}
	return worst
}

// queue adds the owner's other duties to the needs list: stuck goals, pull requests ready to merge that no manager may merge,
// whether a session on the board opened them or the owner's GitHub account wrote them anywhere,
// review requests GitHub addresses to the owner personally, and document asks no goal claims.
func (c *Core) queue(b *Board, o Org, asks map[string][]Item) error {
	dismissed, err := c.Store.queueDismissed()
	if err != nil {
		return err
	}
	var extra []Need
	for _, m := range o.Ordered() {
		g, ok := o.Goals[m.GoalID]
		if !ok || !g.AckedAt.IsZero() || g.State != GoalStuck {
			continue
		}
		extra = append(extra, Need{Goal: &g})
	}
	steers, err := c.Store.LatestSteers()
	if err != nil {
		return err
	}
	for _, m := range o.Ordered() {
		st, ok := steers[m.ID]
		if !ok || st.Adopted() || st.RaisedAt.IsZero() || !o.Active(m) || raisedTo(o, st) != Owner {
			continue
		}
		n := Need{Steer: &st, Manager: m.ID}
		if !dismissed[n.Key()] {
			extra = append(extra, n)
		}
	}
	relays, err := c.Store.PendingRelays()
	if err != nil {
		return err
	}
	for _, r := range relays {
		if r.Error != "" && (r.Refusals >= RefusalsBeforeOwner || !r.RefusedSince.IsZero() && b.At.Sub(r.RefusedSince) >= RefusedBeforeOwner) {
			extra = append(extra, Need{Relay: &r})
		}
	}
	statuses, err := c.Store.PRStatuses()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	cleared := map[string]bool{}
	canMerge := func(repo string) bool {
		ok, known := cleared[repo]
		if !known {
			ok, _ = c.Store.CanMerge(repo)
			cleared[repo] = ok
		}
		return ok
	}
	for i := range b.Sessions {
		s := &b.Sessions[i]
		m, managed := o.Managed(sessionOn(s.Remote, s.Key()), b.parents)
		for _, pr := range s.AllPRs() {
			st, ok := statuses[pr.URL]
			if seen[pr.URL] || !ok || !st.ReadyForOwner(b.At) || !st.OwnedPR() {
				continue
			}
			seen[pr.URL] = true
			if canMerge(prRepoName(pr)) && managed {
				continue
			}
			pr.Status = &st
			n := Need{PR: &pr, Project: s.Project}
			if managed {
				n.Manager = m.ID
			}
			if !dismissed[n.Key()] {
				extra = append(extra, n)
			}
		}
	}
	authored, err := c.Store.Authored()
	if err != nil {
		return err
	}
	tracked, err := c.Store.GoalPRs()
	if err != nil {
		return err
	}
	managers := map[string]string{}
	for id, urls := range tracked {
		if g, ok := o.Goals[id]; ok {
			for _, url := range urls {
				managers[url] = g.ManagerID
			}
		}
	}
	var urls []string
	for url := range authored {
		urls = append(urls, url)
	}
	sort.Strings(urls)
	for _, url := range urls {
		st, ok := statuses[url]
		found := PRsIn(url)
		if seen[url] || !ok || len(found) != 1 || !st.ReadyForOwner(b.At) || !st.OwnedPR() {
			continue
		}
		seen[url] = true
		pr, manager := found[0], managers[url]
		if manager != "" && canMerge(prRepoName(pr)) {
			continue
		}
		if st.Title == "" {
			st.Title = authored[url]
		}
		pr.Status = &st
		n := Need{PR: &pr, Manager: manager}
		if !dismissed[n.Key()] {
			extra = append(extra, n)
		}
	}
	reviews, err := c.Store.OpenReviews()
	if err != nil {
		return err
	}
	for _, r := range reviews {
		if st, ok := statuses[r.URL]; ok {
			if st.State == "OPEN" && st.Merge.Mergeable == "CONFLICTING" {
				continue
			}
			r.Additions, r.Deletions, r.Opened = st.Merge.Additions, st.Merge.Deletions, st.Merge.Opened
		}
		n := Need{Review: &r}
		if st, ok := statuses[r.URL]; ok {
			if prs := PRsIn(r.URL); len(prs) == 1 {
				prs[0].Status = &st
				n.HeldPR = &prs[0]
			}
		}
		if !dismissed[n.Key()] {
			extra = append(extra, n)
		}
	}
	docs, err := c.Store.OpenDocAsks()
	if err != nil {
		return err
	}
	pages := map[string][]DocAsk{}
	var order []string
	for _, a := range docs {
		if a.Recipient != Owner || a.Routed != a.Version {
			continue
		}
		if _, ok := pages[a.Page]; !ok {
			order = append(order, a.Page)
		}
		pages[a.Page] = append(pages[a.Page], a)
	}
	for _, p := range order {
		threads := SortDocAsks(pages[p])
		n := Need{Doc: &threads[0], Docs: threads}
		for _, k := range n.DismissKeys() {
			if !dismissed[k] {
				extra = append(extra, n)
				break
			}
		}
	}
	if err := c.linearNeeds(b, dismissed); err != nil {
		return err
	}
	extra, b.Later = attachMergeAsks(extra, b.Later, asks, statuses, dismissed)
	b.Needs = append(extra, b.Needs...)
	b.Needs, b.Later = dropAskedReviews(b.Needs, b.Later)
	if err := c.attachPROwners(b, statuses, managers); err != nil {
		return err
	}
	return nil
}

// DismissKeys are what clearing the need records: one per open thread for a document, so its row stays hidden while threads
// resolve and returns when any thread gains a comment.
func (n Need) DismissKeys() []string {
	if n.Doc == nil {
		return []string{n.Key()}
	}
	out := make([]string, len(n.Docs))
	for i, a := range n.Docs {
		out[i] = "doc:" + a.Key + "@" + a.Version
	}
	return out
}

// Key names the row for dismissal; a new head or review update gives the same duty a new key.
func (n Need) Key() string {
	if n.Conflicting() {
		if n.Review != nil {
			return "review:" + n.Review.URL + "@" + n.Review.Updated + ":conflict"
		}
		p := n.PullRequest()
		return "fix:" + p.URL + "@" + p.Status.Merge.OID
	}
	if n.Linear != nil {
		return fmt.Sprintf("linear:%s@%d", n.Linear.ID, n.Linear.AttentionVersion)
	}
	switch {
	case n.Goal != nil:
		return "goal:" + n.Goal.ID
	case n.Steer != nil:
		return fmt.Sprintf("steer:%s#%d", n.Steer.Manager, n.Steer.Revision)
	case n.Relay != nil:
		return fmt.Sprintf("relay:%d", n.Relay.Seq)
	case n.PR != nil:
		head := ""
		if n.PR.Status != nil {
			head = n.PR.Status.Merge.OID
		}
		return "merge:" + n.PR.URL + "@" + head
	case n.Review != nil:
		return "review:" + n.Review.URL + "@" + n.Review.Updated
	case n.Doc != nil:
		var vs []string
		for _, a := range n.Docs {
			vs = append(vs, a.Key+"@"+a.Version)
		}
		sort.Strings(vs)
		sum := sha256.Sum256([]byte(strings.Join(vs, ",")))
		return "doc:" + n.Doc.Page + "@" + hex.EncodeToString(sum[:8])
	case len(n.Asks) > 0:
		return "asks:" + n.Item.Session
	case n.Item != nil:
		return "item:" + n.Item.Key()
	case n.Session != nil:
		return "session:" + n.Session.Key()
	}
	return ""
}

// collapse folds owner items into one row per session no manager runs, oldest ask first; a manager's or chief's escalation
// keeps its own row.
func collapse(ns []Need, o Org, b Board) []Need {
	var out []Need
	at := map[string]int{}
	for _, n := range ns {
		if n.Item == nil || o.Sessions[n.Item.Session] != "" {
			out = append(out, n)
			continue
		}
		key := n.Item.Session
		if s, ok := b.Session(key); ok {
			key = s.Key()
		}
		if i, ok := at[key]; ok {
			out[i].Asks = append(out[i].Asks, *n.Item)
			continue
		}
		n.Asks = []Item{*n.Item}
		at[key] = len(out)
		out = append(out, n)
	}
	for i := range out {
		sort.SliceStable(out[i].Asks, func(a, c int) bool { return out[i].Asks[a].CreatedAt.Before(out[i].Asks[c].CreatedAt) })
	}
	return out
}

// Escalation reports whether the need is an item a manager or chief sent up to the owner.
func (n Need) Escalation(o Org) bool {
	return n.Item != nil && o.Sessions[n.Item.Session] != ""
}
