package core

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

var timeZero time.Time

const (
	// StartGrace is how long a launched session may take to show up on the board before ym counts it dead.
	StartGrace = 2 * time.Minute
	// QuietAfter is how long a goal may go without anything moving before its manager is nudged, and between nudges.
	QuietAfter = 30 * time.Minute
	// Nudges is how many nudges a quiet manager gets before its goal shows as stuck in the owner's queue.
	Nudges = 2
	// maxBackoff caps the wait between relaunches of a manager that keeps failing.
	maxBackoff = time.Hour
)

const quietEvidence = "quiet: "

// backoff is the wait after the nth launch in a row that did not stay up.
func backoff(n int) time.Duration {
	d := time.Minute
	for i := 1; i < n && d < maxBackoff; i++ {
		d *= 2
	}
	return min(d, maxBackoff)
}

// Alive reports whether m's current session runs: on the board, or in a pane of ym's server the board has not read yet.
func (b Board) Alive(m Manager) bool {
	if m.Session == "" {
		return false
	}
	if _, ok := b.Session(m.Session); ok {
		return true
	}
	for _, l := range b.Launched {
		if l.Session == m.Session && l.MayRun() {
			return true
		}
	}
	return false
}

// Supervise keeps every active goal's manager and every chief running and moving: a dead one is relaunched with backoff, a quiet
// one is nudged, and one still stuck after its nudges, or one that cannot be launched, puts one stuck row in the owner's queue.
// It leaves alone a manager or chief ym is off for.
func (c *Core) Supervise(b Board) error {
	o, err := c.LoadOrg()
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range o.Ordered() {
		if s, ok := b.Session(c.Resolve(m.Session)); ok && s.Key() != m.Session {
			m.Session = s.Key()
			if err := c.Store.SaveManager(m); err != nil {
				return err
			}
			o.Managers[m.ID] = m
			o.Sessions[m.Session] = m.ID
		}
	}
	act := c.activity(b, o)
	off, err := c.Store.offTargets()
	if err != nil {
		return err
	}
	for _, m := range o.Ordered() {
		g, hasGoal := o.Goals[m.GoalID]
		if hasGoal && g.Ended() || managerOff(off, o, b.parents, m) || b.throttle.Holds(m.Session) {
			continue
		}
		if err := c.supervise(b, o, act, m, g, hasGoal); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", m.Shown(), err))
		}
	}
	if o, err = c.LoadOrg(); err != nil {
		return errors.Join(append(errs, err)...)
	}
	if err := c.reroute(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.noticeMerges(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.verify(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.noticeExits(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.noticeHung(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.noticeLimited(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.noticeOnboarding(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.noticeSignedOut(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.noticeSwollen(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.watchSteers(b, o); err != nil {
		errs = append(errs, err)
	}
	if err := c.watchBriefs(b, o); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (c *Core) supervise(b Board, o Org, act activity, m Manager, g Goal, hasGoal bool) error {
	now := c.now()
	alive := b.Alive(m)
	starting := !m.LaunchedAt.IsZero() && now.Sub(m.LaunchedAt) < StartGrace && m.LastError == ""
	s, _ := b.Session(m.Session)
	hung := alive && !starting && s.Hung(now, c.Woke)
	switch {
	case hung:
		if now.Before(m.NextAttempt) {
			break
		}
		if err := c.CheckLaunch(NewLaunch{Repo: m.Repo, Directory: m.Directory}); err != nil {
			m.LastError = err.Error()
			if err := c.Store.SaveManager(m); err != nil {
				return err
			}
			break
		}
		previousFailures, previousAttempt := m.Failures, m.NextAttempt
		m.Failures++
		m.NextAttempt = now.Add(backoff(m.Failures))
		if _, err := c.Stop(s); err != nil {
			m.LastError = "hung since " + s.lastActive().Local().Format(time.DateTime) + "; " + err.Error()
			if err := c.Store.SaveManager(m); err != nil {
				return err
			}
			break
		}
		m = c.relaunch(b, o, m)
		if strings.HasPrefix(m.LastError, "queued for machine capacity:") {
			m.Failures, m.NextAttempt = previousFailures, previousAttempt
			if err := c.Store.SaveManager(m); err != nil {
				return err
			}
		}
	case alive && !starting:
		if m.Failures > 0 || !m.NextAttempt.IsZero() {
			m.Failures, m.NextAttempt = 0, timeZero
			if err := c.Store.SaveManager(m); err != nil {
				return err
			}
		}
	case !alive && !starting && !now.Before(m.NextAttempt) && c.slot():
		if err := c.CheckLaunch(NewLaunch{Repo: m.Repo, Directory: m.Directory}); err != nil {
			m.LastError = err.Error()
			if err := c.Store.SaveManager(m); err != nil {
				return err
			}
			break
		}
		previousFailures, previousAttempt := m.Failures, m.NextAttempt
		m.Failures++
		m.NextAttempt = now.Add(backoff(m.Failures))
		m = c.relaunch(b, o, m)
		if strings.HasPrefix(m.LastError, "queued for machine capacity:") {
			m.Failures, m.NextAttempt = previousFailures, previousAttempt
			if err := c.Store.SaveManager(m); err != nil {
				return err
			}
		}
	}
	if !hasGoal || m.Retired {
		return nil
	}
	if m.Stuck() {
		evidence := fmt.Sprintf("manager %s did not stay up after %d launches in a row", m.Shown(), m.Failures)
		if m.LastError != "" {
			evidence += "; last launch failed: " + m.LastError
		}
		if g.State != GoalStuck || g.Evidence != evidence {
			was := g.State
			g.State, g.Evidence, g.AckedAt = GoalStuck, evidence, timeZero
			return c.saveStuck(g, was)
		}
		return nil
	}
	if g.State == GoalStuck && !strings.HasPrefix(g.Evidence, quietEvidence) && !strings.HasPrefix(g.Evidence, verifyEvidence) {
		g.State, g.Evidence = GoalActive, ""
		if err := c.Store.SaveGoal(g); err != nil {
			return err
		}
		g.Version++
	}
	if !alive || hung || g.State == GoalVerifying {
		return nil
	}
	return c.watchQuiet(b, o, act, m, g)
}

// watchQuiet moves the goal's clock on anything that moved and nudges, then flags, a manager whose goal stopped moving. A usage limit
// holds the clock, and what the goal correctly waits on moves it, so only a goal nothing will move reaches the owner.
func (c *Core) watchQuiet(b Board, o Org, act activity, m Manager, g Goal) error {
	now := c.now()
	moved := c.lastMoved(act, m)
	for _, s := range act.sessions[m.ID] {
		if s.QuotaAt.IsZero() {
			continue
		}
		if until := s.limitUntil(b.Fleet.Limits, now); !until.After(now) && until.After(moved) {
			moved = until
		} else if until.After(now) {
			moved = now
		}
	}
	if moved.Sub(g.LastMovedAt) >= time.Minute || (moved.After(g.LastMovedAt) && (g.State == GoalStuck || m.Nudges > 0)) || (m.Nudges > 0 && g.LastMovedAt.After(m.NudgedAt)) {
		return c.noteMoved(m, g, moved)
	}
	since := g.LastMovedAt
	if m.NudgedAt.After(since) {
		since = m.NudgedAt
	}
	if now.Sub(since) < QuietAfter {
		return nil
	}
	if c.inFlight(b, o, m) {
		return c.noteMoved(m, g, now)
	}
	last, err := c.Store.lastMovement(g.ID)
	if err != nil {
		return err
	}
	if last.After(g.LastMovedAt) {
		return c.noteMoved(m, g, last)
	}
	if g.State == GoalStuck {
		return nil
	}
	was := g.State
	g.State, g.AckedAt = GoalStuck, timeZero
	g.Evidence = fmt.Sprintf("%snothing moved since %s", quietEvidence, g.LastMovedAt.Local().Format(time.DateTime))
	g.Evidence += c.lastSeen(b, m)
	return c.saveStuck(g, was)
}

// lastSeen is what ym last saw of the manager, for the evidence of a goal that stopped moving.
func (c *Core) lastSeen(b Board, m Manager) string {
	s, ok := b.Session(m.Session)
	switch {
	case !ok:
		return "; manager session not on the board"
	case c.signedOut(s):
		login, cmd := loginOf(s.Session)
		return fmt.Sprintf("; manager pane shows a login prompt: %s is signed out (%s)", login, cmd)
	case s.Prompt != nil:
		return "; manager waits on a dialog: " + s.Prompt.String()
	case s.Doing.Tool != "":
		return "; last doing " + s.Doing.String()
	}
	result, _, _ := strings.Cut(strings.TrimSpace(s.Result), "\n")
	if result == "" {
		return "; manager " + s.Status.String() + ", nothing written yet"
	}
	return "; manager " + s.Status.String() + ", last wrote: " + clip(result, 120)
}

// noteMoved records that the goal moved at moved: it is quiet no longer and its manager's nudges start over.
func (c *Core) noteMoved(m Manager, g Goal, moved time.Time) error {
	if moved.After(g.LastMovedAt) {
		g.LastMovedAt = moved
	}
	if g.State == GoalStuck && strings.HasPrefix(g.Evidence, quietEvidence) {
		g.State, g.Evidence = GoalActive, ""
	}
	if err := c.Store.SaveGoal(g); err != nil {
		return err
	}
	if m.Nudges > 0 {
		m.Nudges, m.NudgedAt = 0, timeZero
		return c.Store.SaveManager(m)
	}
	return nil
}

// saveStuck saves a goal that got stuck and, when it was not stuck before, records the stuck event the owner is notified of.
func (c *Core) saveStuck(g Goal, was string) error {
	if err := c.Store.SaveGoal(g); err != nil || was == GoalStuck {
		return err
	}
	_, _, err := c.RecordGoalEvent(g.ID, EventStuck, g.Evidence, "")
	return err
}

// activity is what Supervise reads once per cycle to tell whether each manager's goal moved: the sessions in each manager's tree,
// and the managers with an ask waiting on the owner.
type activity struct {
	sessions map[string][]*Live
	asking   map[string]bool
}

func (c *Core) activity(b Board, o Org) activity {
	act := activity{sessions: map[string][]*Live{}, asking: map[string]bool{}}
	for i := range b.Sessions {
		if owner, ok := o.Managed(b.Sessions[i].Key(), b.parents); ok {
			act.sessions[owner.ID] = append(act.sessions[owner.ID], &b.Sessions[i])
		}
	}
	if items, err := c.Store.Items(ItemFilter{States: []string{ItemOpen}}); err == nil {
		for _, it := range items {
			if it.Recipient == Owner && o.Sessions[it.Session] != "" {
				act.asking[o.Sessions[it.Session]] = true
			}
		}
	}
	return act
}

// lastMoved is the latest sign of life in m's goal: its sessions' turns, or now while any of them works, holds or waits for a slot,
// or it waits on the owner. A session its usage limit stopped moves nothing.
func (c *Core) lastMoved(act activity, m Manager) time.Time {
	now := c.now()
	var latest time.Time
	seen := func(t time.Time) {
		if t.After(latest) && !t.After(now) {
			latest = t
		}
	}
	for _, s := range act.sessions[m.ID] {
		if !s.QuotaAt.IsZero() {
			continue
		}
		if s.Slot || s.Status == Waiting || s.Status == Onboarding {
			return now
		}
		if s.Status == Busy && !s.Hung(now, c.Woke) {
			return now
		}
		seen(s.lastActive())
	}
	if act.asking[m.ID] {
		return now
	}
	return latest
}

// noticeMerges tells a manager once per head that a green pull request of its agents may be merged in a repository it is cleared for.
func (c *Core) noticeMerges(b Board, o Org) error {
	statuses, err := c.Store.PRStatuses()
	if err != nil {
		return err
	}
	for _, s := range b.Sessions {
		m, ok := o.Managed(s.Key(), b.parents)
		if !ok {
			continue
		}
		for _, pr := range s.AllPRs() {
			st, ok := statuses[pr.URL]
			if !ok || !st.ReadyToMerge(c.now()) || !st.OwnedPR() {
				continue
			}
			if cleared, err := c.Store.CanMerge(prRepoName(pr)); err != nil || !cleared {
				continue
			}
			fresh, err := c.Store.NoteMerge(pr.URL, st.Merge.OID, m.ID)
			if err != nil || !fresh {
				continue
			}
			text := fmt.Sprintf("ym: %s is green, approved or unreviewed, with no open threads and a clean merge state. You are cleared to merge in %s: merge it when it is what the goal needs.", pr.URL, prRepoName(pr))
			if err := c.requestAction(b, m.Session, "merge", pr.URL+"@"+st.Merge.OID, text); err != nil {
				return err
			}
		}
	}
	return nil
}

// prRepoName is the bare repository name a pull request belongs to, as ym_repo_authority keys it.
func prRepoName(pr PR) string {
	repo := pr.Repo
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		repo = repo[i+1:]
	}
	return strings.ToLower(repo)
}
