package core

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"syscall"
	"time"
)

func (c *Core) lockManagerLaunch(id string) (func(), error) {
	unlock, err := c.lockLaunchRequestMode(managerLaunchID(id), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, nil
	}
	return unlock, err
}

func (c *Core) requireManagerLaunchLock(id string) (func(), error) {
	unlock, err := c.lockManagerLaunch(id)
	if err == nil && unlock == nil {
		err = fmt.Errorf("manager %s is starting; lifecycle change has not run", id)
	}
	return unlock, err
}

func managerLaunchEligibility(o Org, m Manager) error {
	if g, hasGoal := o.Goals[m.GoalID]; m.Retired || hasGoal && g.Ended() {
		return fmt.Errorf("manager %s no longer runs", m.Shown())
	}
	return nil
}

func managerLaunchID(managerID string) string { return "manager-" + managerID }

func managerLaunchBody(m Manager) string {
	return jsonOf(NewLaunch{Repo: m.Repo, Directory: m.Directory, Slug: m.Shown()})
}

// ensureManagerLaunch queues m unless it already waits or is being started; a start claimed longer than StartGrace ago is queued again.
func (s *Store) ensureManagerLaunch(m Manager, at time.Time) error {
	res, err := s.db.Exec(`INSERT INTO ym_pending_launches(id,body,state,created,manager) VALUES(?,?,'pending',?,?)
ON CONFLICT(id) DO UPDATE SET body=excluded.body, state='pending', created=excluded.created, reason='', checked='', result=''
 WHERE state IN ('started','failed','cancelled') OR state='admitting' AND julianday(checked) < julianday(?)`,
		managerLaunchID(m.ID), managerLaunchBody(m), stamp(at), m.ID, stamp(at.Add(-StartGrace)))
	return s.invalidateOn(res, err)
}

// deferManagerLaunch puts m back in line with why it waits, keeping its place when it already had one.
func (s *Store) deferManagerLaunch(m Manager, reason string, at time.Time, attempt int) error {
	res, err := s.db.Exec(`UPDATE ym_pending_launches SET body=?,result='',reason=?,checked=?,state='pending'
 WHERE id=? AND state='admitting' AND attempt=?`, managerLaunchBody(m), reason, stamp(at), managerLaunchID(m.ID), attempt)
	return s.invalidateOn(res, err)
}

// claimManagerLaunch takes m's turn to start: only one caller holds it until the start settles or StartGrace passes.
// queued claims only a launch that still waits in the queue.
func (s *Store) claimManagerLaunch(m Manager, at time.Time, queued bool) (int, error) {
	defer s.invalidate()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var state, checked string
	var attempt int
	err = tx.QueryRow(`SELECT state,checked,attempt FROM ym_pending_launches WHERE id=?`, managerLaunchID(m.ID)).Scan(&state, &checked, &attempt)
	switch {
	case queued && errors.Is(err, sql.ErrNoRows):
		return 0, nil
	case errors.Is(err, sql.ErrNoRows):
		_, err = tx.Exec(`INSERT INTO ym_pending_launches(id,body,state,created,manager,checked,attempt) VALUES(?,?,'admitting',?,?,?,1)`, managerLaunchID(m.ID), managerLaunchBody(m), stamp(at), m.ID, stamp(at))
	case err != nil:
	case state == "blocked":
		return 0, nil
	case state == "admitting":
		if claimed, _ := time.Parse(time.RFC3339Nano, checked); at.Sub(claimed) < StartGrace {
			return 0, nil
		}
	case queued && state != "pending":
		return 0, nil
	}
	if err == nil && state != "" {
		_, err = tx.Exec(`UPDATE ym_pending_launches SET state='admitting',attempt=attempt+1,checked=?,result='',created=CASE WHEN state='pending' THEN created ELSE ? END WHERE id=?`, stamp(at), stamp(at), managerLaunchID(m.ID))
	}
	if err != nil {
		return 0, err
	}
	return attempt + 1, tx.Commit()
}

// settleManagerLaunch takes m's launch out of the queue: started, or failed with why.
func (s *Store) settleManagerLaunch(managerID, failure string, attempt ...int) error {
	state, result := "started", "started"
	if failure != "" {
		state, result = "failed", failure
	}
	query := `UPDATE ym_pending_launches SET state=?,result=?,reason='' WHERE id=? AND state IN ('pending','admitting')`
	args := []any{state, result, managerLaunchID(managerID)}
	if len(attempt) != 0 {
		query += ` AND state='admitting' AND attempt=?`
		args = append(args, attempt[0])
	}
	res, err := s.db.Exec(query, args...)
	return s.invalidateOn(res, err)
}

func (s *Store) invalidateOn(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		s.invalidate()
		return err
	}
	return nil
}

func cancelGoalManagerLaunchIn(tx *sql.Tx, goalNum any) error {
	_, err := tx.Exec(`UPDATE ym_pending_launches SET state='cancelled',result='goal ended',reason='' WHERE state IN ('pending','admitting') AND manager<>'' AND manager=(SELECT manager_id FROM ym_goals WHERE num=?)`, goalNum)
	return err
}

func cancelRetiredManagerLaunchIn(tx *sql.Tx, managerID string) error {
	_, err := tx.Exec(`UPDATE ym_pending_launches SET state='cancelled',result='retired',reason='' WHERE id=? AND state IN ('pending','admitting')`, managerLaunchID(managerID))
	return err
}

// LaunchQueue is every queued launch in admission order: by queue time, with a manager moved up to its goal's earliest waiting worker.
func (c *Core) LaunchQueue() ([]PendingLaunch, error) {
	pending, err := c.Store.PendingLaunches()
	if err != nil {
		return nil, err
	}
	o, err := c.LoadOrg()
	if err != nil {
		return nil, err
	}
	turn := make([]PendingLaunch, len(pending))
	copy(turn, pending)
	managers := map[string]int{}
	for i, p := range pending {
		if p.Manager != "" && p.State == "pending" {
			managers[p.Manager] = i
		}
	}
	for _, p := range pending {
		if p.Manager != "" || p.State != "pending" {
			continue
		}
		owner, err := c.launchOwner(o, p.Launch)
		if err != nil {
			return nil, err
		}
		if i, queued := managers[owner]; queued && p.Created.Before(turn[i].Created) {
			turn[i].Created, turn[i].seq = p.Created, p.seq
		}
	}
	order := make([]int, len(pending))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool {
		x, y := turn[order[a]], turn[order[b]]
		if !x.Created.Equal(y.Created) {
			return x.Created.Before(y.Created)
		}
		if x.seq != y.seq {
			return x.seq < y.seq
		}
		return x.Manager != "" && y.Manager == ""
	})
	out := make([]PendingLaunch, len(pending))
	for i, j := range order {
		out[i] = pending[j]
	}
	return out, nil
}

// launchesAhead counts the launches waiting ahead of id, or every waiting launch when id does not wait.
func (c *Core) launchesAhead(id string) (int, error) {
	queue, err := c.LaunchQueue()
	if err != nil {
		return 0, err
	}
	ahead := 0
	for _, p := range queue {
		if p.ID == id {
			return ahead, nil
		}
		if p.State == "pending" {
			ahead++
		}
	}
	return ahead, nil
}

// launchOwner is the manager whose goal a queued worker serves, or empty.
func (c *Core) launchOwner(o Org, n NewLaunch) (string, error) {
	if n.Assignment != "" {
		var goal string
		err := c.Store.db.QueryRow(`SELECT goal FROM ym_assignments WHERE id=?`, n.Assignment).Scan(&goal)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if g, ok := o.Goals[goal]; ok {
			return g.ManagerID, nil
		}
	}
	if n.Parent == "" {
		return "", nil
	}
	m, _ := o.ManagerOf(c.Resolve(n.Parent))
	return m.ID, nil
}

// ManagerLaunchPlace is where the manager or chief id waits in the launch queue: its place and how many wait, if it waits.
func (c *Core) ManagerLaunchPlace(id string) (place, queued int, err error) {
	queue, err := c.LaunchQueue()
	if err != nil {
		return 0, 0, err
	}
	for _, p := range queue {
		if p.State != "pending" {
			continue
		}
		queued++
		if p.Manager == id {
			place = queued
		}
	}
	return place, queued, nil
}

// takeManagerTurn claims m's start when nothing waits ahead of it; otherwise it queues m with how many wait ahead.
func (c *Core) takeManagerTurn(m Manager) (Manager, int) {
	fail := func(err error) (Manager, int) {
		m.LastError = err.Error()
		c.Store.SaveManager(m)
		return m, 0
	}
	ahead, err := c.launchesAhead(managerLaunchID(m.ID))
	if err != nil {
		return fail(err)
	}
	m, attempt := c.claimTurn(m)
	if attempt == 0 {
		return m, 0
	}
	if ahead > 0 {
		reason := fmt.Sprintf("behind %d launches", ahead)
		m.LastError, m.LaunchedAt = "queued "+reason, timeZero
		c.Store.SaveManager(m)
		if err := c.Store.deferManagerLaunch(m, reason, c.now(), attempt); err != nil {
			return fail(err)
		}
		return m, 0
	}
	return m, attempt
}

// claimTurn claims m's start outside its place in line, as replacing a running session takes no added capacity.
func (c *Core) claimTurn(m Manager) (Manager, int) {
	claimed, err := c.Store.claimManagerLaunch(m, c.now(), false)
	if err != nil {
		m.LastError = err.Error()
		c.Store.SaveManager(m)
		return m, 0
	}
	if claimed == 0 {
		m.LastError = "ym is starting " + m.Shown() + " already"
		return m, 0
	}
	return m, claimed
}

// admitManager starts the manager a queue entry holds through the relaunch path, unless it no longer needs one.
func (c *Core) admitManager(b Board, p PendingLaunch) error {
	unlock, err := c.lockManagerLaunch(p.Manager)
	if err != nil || unlock == nil {
		return err
	}
	defer unlock()
	o, err := c.LoadOrg()
	if err != nil {
		return err
	}
	off, err := c.Store.offTargets()
	if err != nil {
		return err
	}
	m, ok := o.Managers[p.Manager]
	g, hasGoal := o.Goals[m.GoalID]
	switch {
	case !ok || m.Retired || hasGoal && g.Ended() || managerOff(off, o, b.parents, m):
		_, err := c.Store.db.Exec(`UPDATE ym_pending_launches SET state='cancelled',result='manager no longer runs',reason='' WHERE id=? AND state='pending'`, p.ID)
		c.Store.invalidate()
		return err
	case b.Alive(m):
		return c.Store.settleManagerLaunch(m.ID, "")
	}
	claimed, err := c.Store.claimManagerLaunch(m, c.now(), true)
	if err != nil || claimed == 0 {
		return err
	}
	previousFailures, previousAttempt := m.Failures, m.NextAttempt
	m.Failures++
	m.NextAttempt = c.now().Add(backoff(m.Failures))
	m = c.startClaimed(b, o, m, true, claimed)
	if strings.HasPrefix(m.LastError, deferredPrefix) {
		m.Failures, m.NextAttempt = previousFailures, previousAttempt
		return c.Store.SaveManager(m)
	}
	return nil
}
