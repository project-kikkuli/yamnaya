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
	// QuietAfter is when the display marks observed activity as quiet.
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

// Supervise recovers ended managers and records concrete failures; elapsed silence only ages the displayed activity.
func (c *Core) Supervise(b Board) error {
	o, err := c.LoadOrg()
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range o.Ordered() {
		if err := c.reconcileManager(b, m.ID); err != nil {
			return err
		}
	}
	if o, err = c.LoadOrg(); err != nil {
		return err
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
	if err := c.DrainLaunches(b); err != nil {
		errs = append(errs, err)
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

func (c *Core) reconcileManager(b Board, id string) error {
	unlock, err := c.lockManagerLaunch(id)
	if err != nil || unlock == nil {
		return err
	}
	defer unlock()
	m, err := c.Store.Manager(id)
	if err != nil {
		return err
	}
	if session, ok := b.Session(c.Resolve(m.Session)); ok && session.Key() != m.Session {
		m.Session = session.Key()
		return c.Store.SaveManager(m)
	}
	return nil
}

func (c *Core) supervise(b Board, o Org, act activity, m Manager, g Goal, hasGoal bool) error {
	unlock, err := c.lockManagerLaunch(m.ID)
	if err != nil || unlock == nil {
		return err
	}
	defer unlock()
	if m, err = c.Store.Manager(m.ID); err != nil {
		return err
	}
	if o, err = c.LoadOrg(); err != nil {
		return err
	}
	g, hasGoal = o.Goals[m.GoalID]
	if m.Retired || hasGoal && g.Ended() {
		return nil
	}
	now := c.now()
	alive := b.Alive(m)
	starting := !m.LaunchedAt.IsZero() && now.Sub(m.LaunchedAt) < StartGrace && m.LastError == ""
	switch {
	case alive && !starting:
		if err := c.Store.settleManagerLaunch(m.ID, ""); err != nil {
			return err
		}
		if m.Failures > 0 || !m.NextAttempt.IsZero() {
			m.Failures, m.NextAttempt = 0, timeZero
			if err := c.Store.SaveManager(m); err != nil {
				return err
			}
		}
	case !alive && !starting && !now.Before(m.NextAttempt):
		if err := c.Store.ensureManagerLaunch(m, now); err != nil {
			return err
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
	if !alive || g.State == GoalVerifying {
		return nil
	}
	return c.watchQuiet(b, o, act, m, g)
}

// watchQuiet records observed movement without turning elapsed silence into an action.
func (c *Core) watchQuiet(b Board, o Org, act activity, m Manager, g Goal) error {
	moved := c.lastMoved(act, m)
	if g.CreatedAt.After(moved) {
		moved = g.CreatedAt
	}
	if g.ObservedAt.After(moved) {
		moved = g.ObservedAt
	}
	last, err := c.Store.lastMovement(g.ID)
	if err != nil {
		return err
	}
	if last.After(moved) {
		moved = last
	}
	if !moved.Equal(g.LastMovedAt) || !moved.Equal(g.ObservedAt) || (g.State == GoalStuck && strings.HasPrefix(g.Evidence, quietEvidence)) || m.Nudges > 0 {
		return c.noteMoved(m, g, moved)
	}
	return nil
}

// noteMoved records that the goal moved at moved: it is quiet no longer and its manager's nudges start over.
func (c *Core) noteMoved(m Manager, g Goal, moved time.Time) error {
	g.LastMovedAt, g.ObservedAt = moved, moved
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

// activity holds the observed sessions in each manager's tree.
type activity struct {
	sessions map[string][]*Live
}

func (c *Core) activity(b Board, o Org) activity {
	act := activity{sessions: map[string][]*Live{}}
	for i := range b.Sessions {
		if owner, ok := o.Managed(b.Sessions[i].Key(), b.parents); ok {
			act.sessions[owner.ID] = append(act.sessions[owner.ID], &b.Sessions[i])
		}
	}
	return act
}

// lastMoved is the latest recorded activity in the manager's tree, independent of the scan time.
func (c *Core) lastMoved(act activity, m Manager) time.Time {
	now := c.now()
	var latest time.Time
	for _, s := range act.sessions[m.ID] {
		at := s.lastActive()
		if at.After(latest) && !at.After(now) {
			latest = at
		}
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
