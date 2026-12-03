package cli

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

// liveView is what the latest board says about a goal or chief now, with no model's help; a chief's Reports roll its reports up.
type liveView struct {
	ID, Name, Standing, Moved, Unadopted                         string
	WakeAttempted, WakeDelivered, WakeAcknowledged, LastActivity string
	Goal, Direction, DirectionAt                                 string
	Asks                                                         int
	Timers                                                       []string
	Rows                                                         []liveRow
	PRs                                                          []livePR
	Events                                                       []liveEvent
	Reports                                                      []liveView
}

// liveRow is the manager or one agent: its state, latest tool call and its age, latest result line, and context size.
type liveRow struct{ Who, State, Doing, Result, ResultAt, Context string }

type livePR struct{ URL, Label, State string }

type liveEvent struct{ Age, Kind, Line string }

// liveEvents is how many of a goal's newest events the page lists.
const liveEvents = 5

const completedWorkers = 5

// liveFacts are what the site shows of the board's live state; items and timers are read once per page.
type liveFacts struct {
	core   *core.Core
	now    time.Time
	items  []core.Item
	timers []core.Timer
	steers map[string]core.Steer
}

// liveFacts reads ages against asOf, the board snapshot's time, so they match what the page says the snapshot's age is.
func (s *briefSite) liveFacts(steers map[string]core.Steer, asOf time.Time) (liveFacts, error) {
	if asOf.IsZero() {
		asOf = time.Now()
	}
	f := liveFacts{core: s.core, now: asOf, steers: steers}
	var err error
	if f.items, err = s.core.Store.Items(core.ItemFilter{States: []string{core.ItemOpen}}); err != nil {
		return f, err
	}
	f.timers, err = s.core.Store.Timers()
	return f, err
}

func (f liveFacts) view(n core.Node) liveView {
	m := n.Manager
	v := liveView{ID: m.Shown(), Name: m.Name, Standing: n.Standing}
	v.WakeAttempted = observationTime(f.now, n.WakeAttemptedAt)
	v.WakeDelivered = observationTime(f.now, n.WakeDeliveredAt)
	v.WakeAcknowledged = observationTime(f.now, n.WakeAcknowledgedAt)
	v.LastActivity = "not observed"
	if n.Goal != nil {
		v.Name = n.Goal.Shown()
		v.Goal = n.Goal.Ask
		if !n.Goal.LastMovedAt.IsZero() {
			v.Moved = ageAt(f.now, n.Goal.LastMovedAt)
			v.LastActivity = observationTime(f.now, n.Goal.LastMovedAt)
		}
	}
	for _, it := range f.items {
		if it.Recipient == m.ID || it.Preparer == m.ID || (m.Session != "" && it.Session == m.Session) {
			v.Asks++
		}
	}
	if st, ok := f.steers[m.ID]; ok {
		v.Direction = st.Text
		v.DirectionAt = ageAt(f.now, st.CreatedAt)
		if !st.Adopted() {
			v.Unadopted = fmt.Sprintf("steer r%d not adopted", st.Revision)
		}
	}
	for _, t := range f.timers {
		if t.Manager == m.ID {
			v.Timers = append(v.Timers, fmt.Sprintf("%s: %s", t.Due.Local().Format("Jan 2 15:04"), t.Why))
		}
	}
	mgr := liveRow{Who: "manager", State: core.StandDown}
	if n.Goal == nil {
		mgr.Who = "chief"
	}
	prs := map[string]bool{}
	addPRs := func(ps []core.PR) {
		for _, p := range ps {
			if prs[p.URL] {
				continue
			}
			prs[p.URL] = true
			pr := livePR{URL: p.URL, Label: p.URL, State: "not read yet"}
			if p.Number > 0 {
				pr.Label = fmt.Sprintf("%s#%d", p.Repo, p.Number)
			}
			if p.Status != nil {
				pr.State = p.Status.String()
			}
			v.PRs = append(v.PRs, pr)
		}
	}
	if n.Live != nil {
		mgr.State = f.core.LiveState(*n.Live, f.now)
		f.fill(&mgr, n.Live.Facts)
		addPRs(n.Live.PRs)
	} else {
		mgr.Doing = m.LastError
	}
	v.Rows = append(v.Rows, mgr)
	workers := append([]core.Worker(nil), n.Workers...)
	sort.SliceStable(workers, func(i, j int) bool {
		if workers[i].Active() != workers[j].Active() {
			return workers[i].Active()
		}
		return workers[i].At.After(workers[j].At)
	})
	completed := 0
	for _, w := range workers {
		if !w.Active() {
			if completed == completedWorkers {
				continue
			}
			completed++
		}
		row := liveRow{Who: w.Name, State: w.State}
		if w.Member != nil {
			f.fill(&row, w.Member.Facts)
		}
		for _, a := range n.Agents {
			if w.Member == nil && a.Key() == w.Session {
				f.fill(&row, a.Facts)
			}
		}
		if row.Doing == "" && row.Result == "" && w.Activity != "" {
			row.Doing = w.Activity
			if !w.At.IsZero() {
				row.Doing += ", " + ageAt(f.now, w.At)
			}
		}
		v.Rows = append(v.Rows, row)
		addPRs(w.PRs)
	}
	for _, url := range n.Feed.PRs {
		addPRs([]core.PR{{URL: url}})
	}
	for i, e := range n.Feed.Recent {
		if i == liveEvents {
			break
		}
		line, _, _ := strings.Cut(e.Payload, "\n")
		v.Events = append(v.Events, liveEvent{Age: ageAt(f.now, e.Created), Kind: e.Kind, Line: line})
	}
	for _, ch := range n.Children {
		v.Reports = append(v.Reports, f.view(ch))
	}
	return v
}

func (f liveFacts) fill(row *liveRow, facts core.Facts) {
	if facts.Doing.Tool != "" {
		row.Doing = facts.Doing.String()
		if !facts.Doing.At.IsZero() {
			row.Doing += ", " + ageAt(f.now, facts.Doing.At)
		}
	}
	row.Result, _, _ = strings.Cut(facts.Result, "\n")
	if row.Result != "" && !facts.ResultAt.IsZero() {
		row.ResultAt = ageAt(f.now, facts.ResultAt)
	}
	if facts.Context > 0 {
		row.Context = core.Kilo(facts.Context) + " context"
	}
}

// findNode is the board's node for manager id.
func findNode(b core.Board, id string) (core.Node, bool) {
	for _, n := range b.Tree {
		if f, ok := n.Find(id); ok {
			return f, true
		}
	}
	return core.Node{}, false
}

// eventsSince says how many meaningful events came after the brief was written, "" when none did.
func eventsSince(n core.Node, at time.Time) string {
	count, more := n.EventsSince(at)
	switch {
	case more:
		return fmt.Sprintf("%d+ events since", count)
	case count == 1:
		return "1 event since"
	case count > 1:
		return fmt.Sprintf("%d events since", count)
	}
	return ""
}

func ageAt(now, t time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return t.Local().Format("Jan 2 15:04")
}

// snapshotAge says how old a board snapshot taken at t is, in seconds under a minute.
func snapshotAge(t time.Time) string {
	if t.IsZero() {
		return "just now"
	}
	d := time.Since(t)
	if d < time.Minute {
		return fmt.Sprintf("%ds ago", max(0, int(d.Seconds())))
	}
	return ageAt(time.Now(), t)
}

func observationTime(now, at time.Time) string {
	if at.IsZero() {
		return "not observed"
	}
	return at.Local().Format("Jan 2 15:04:05 MST") + " (" + ageAt(now, at) + ")"
}
