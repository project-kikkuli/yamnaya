package core

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

var ErrWorkRevoked = errors.New("origin revoked this assignment's launch")

const workDispatchSchema = `CREATE TABLE IF NOT EXISTS ym_work_dispatches (
 id TEXT PRIMARY KEY, goal TEXT NOT NULL, body TEXT NOT NULL, state TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS ym_work_successors (
 host TEXT NOT NULL, session TEXT NOT NULL, successor TEXT NOT NULL,
 PRIMARY KEY(host,session)
);`

type WorkCourier interface {
	StartWork(from, host string, work RemoteAssignment) error
	AuthorizeWork(origin, id string, run func(RemoteAssignment) error) error
}

func publishAssignmentIn(tx *sql.Tx, origin, parent string, a Assignment, at time.Time) error {
	host, worker, remote := SplitRemote(a.Session)
	if origin == "" || !remote {
		return nil
	}
	g, err := goalIn(tx, a.Goal)
	if err != nil {
		return err
	}
	w := RemoteAssignment{Origin: origin, Host: host, Requester: origin, Goal: a.Goal, Manager: g.ManagerID, Parent: RemoteKey(origin, parent), Worker: worker, Assignment: a, State: "started"}
	if a.State == "accepted" {
		w.State = "accepted"
	}
	if _, err = tx.Exec(`INSERT INTO ym_work_dispatches(id,goal,body,state) VALUES (?,?,?,'mapped') ON CONFLICT DO NOTHING`, a.ID, a.Goal, jsonOf(w)); err != nil {
		return err
	}
	return workMessageIn(tx, host, WorkMessage{Op: "register", Work: w}, at)
}

func workMessageIn(tx *sql.Tx, host string, m WorkMessage, at time.Time) error {
	_, err := tx.Exec(`INSERT INTO ym_relay(dest,kind,body,created) VALUES (?,?,?,?)`, host, RelayWork, jsonOf(m), at.UnixNano())
	return err
}

func (c *Core) registerLaunch(w RemoteAssignment) error {
	origin := c.SelfName()
	tx, err := c.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	a, err := scanAssignment(tx.QueryRow(`SELECT `+assignmentCols+` FROM ym_assignments WHERE id=?`, w.Assignment.ID))
	if err != nil {
		return err
	}
	host, worker, remote := SplitRemote(a.Session)
	if !remote {
		host, worker = origin, a.Session
	}
	if w.Origin != origin || a.Goal != w.Goal || host != w.Host || a.Generation != w.Assignment.Generation || w.Launch == nil {
		return errors.New("launch intent changed assignment ownership")
	}
	g, err := goalIn(tx, a.Goal)
	if err != nil {
		return err
	}
	w.Assignment, w.Worker, w.Manager = a, worker, g.ManagerID
	state := "pending"
	if g.Ended() || a.State != "outstanding" || a.Report != 0 {
		state = "revoked"
	}
	if _, err = tx.Exec(`INSERT INTO ym_work_dispatches(id,goal,body,state) VALUES (?,?,?,?) ON CONFLICT DO NOTHING`, a.ID, a.Goal, jsonOf(w), state); err != nil {
		return err
	}
	if state == "revoked" {
		if err = workMessageIn(tx, w.Host, WorkMessage{Op: "revoke", Work: w}, c.now()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) pendingLaunches() ([]RemoteAssignment, error) {
	rows, err := s.db.Query(`SELECT body FROM ym_work_dispatches WHERE state IN ('pending','dispatching') ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemoteAssignment
	for rows.Next() {
		var body string
		var w RemoteAssignment
		if err = rows.Scan(&body); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(body), &w); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (c *Core) AuthorizeWork(id string, run func(RemoteAssignment) error) error {
	self := c.SelfName()
	defer c.Store.invalidate()
	tx, err := c.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var body, state string
	if err = tx.QueryRow(`SELECT body,state FROM ym_work_dispatches WHERE id=?`, id).Scan(&body, &state); err != nil {
		return err
	}
	if state != "pending" && state != "dispatching" && state != "started" {
		return ErrWorkRevoked
	}
	var w RemoteAssignment
	if err = json.Unmarshal([]byte(body), &w); err != nil {
		return err
	}
	a, err := scanAssignment(tx.QueryRow(`SELECT `+assignmentCols+` FROM ym_assignments WHERE id=?`, id))
	if err != nil {
		return err
	}
	g, err := goalIn(tx, a.Goal)
	if err != nil {
		return err
	}
	if w.Launch == nil || g.Ended() || a.State != "outstanding" || a.Report != 0 || a.Generation != w.Assignment.Generation {
		if state == "started" {
			return ErrWorkRevoked
		}
		if _, err = tx.Exec(`UPDATE ym_work_dispatches SET state='revoked',reason='' WHERE id=?`, id); err != nil {
			return err
		}
		if w.Host != self {
			if err = workMessageIn(tx, w.Host, WorkMessage{Op: "revoke", Work: w}, c.now()); err != nil {
				return err
			}
		}
		return errors.Join(ErrWorkRevoked, tx.Commit())
	}
	if state == "started" {
		return nil
	}
	if _, err = tx.Exec(`UPDATE ym_work_dispatches SET state='dispatching' WHERE id=?`, id); err != nil {
		return err
	}
	label := launchLabel(PendingLaunch{ID: id, Launch: *w.Launch})
	var dispatchErr error
	if w.Host == self {
		dispatchErr = c.launchAtOrigin(tx, w)
	} else {
		dispatchErr = run(w)
	}
	state, reason := "started", ""
	var deferred *LaunchDeferred
	if dispatchErr != nil {
		state = "pending"
		if errors.As(dispatchErr, &deferred) {
			reason = deferred.Reason
		}
		if errors.Is(dispatchErr, ErrFinal) {
			state = "failed"
			if _, err = assignmentReportIn(tx, a, "launch permanently refused: "+dispatchErr.Error(), c.now()); err != nil {
				return err
			}
			w.Launch = nil
			w.State = "failed"
			if w.Host != self {
				if err = workMessageIn(tx, w.Host, WorkMessage{Op: "register", Work: w}, c.now()); err != nil {
					return err
				}
			}
		}
	}
	var prior string
	if err = tx.QueryRow(`SELECT reason FROM ym_work_dispatches WHERE id=?`, id).Scan(&prior); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE ym_work_dispatches SET state=?,body=?,reason=? WHERE id=?`, state, jsonOf(w), reason, id); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil && reason != "" && reason != prior {
		c.logLaunch(fmt.Sprintf("launch queue: %s waits for capacity on %s: %s", label, w.Host, reason))
	}
	return errors.Join(dispatchErr, err)
}

func (c *Core) launchAtOrigin(tx *sql.Tx, w RemoteAssignment) error {
	l, ok := c.Launches.(interface {
		StartBound(NewLaunch, func(string, string, string) error) (Started, error)
	})
	if !ok {
		return errors.New("local authority requires a launcher with transactional binding")
	}
	n := *w.Launch
	n.Assignment, n.Source, n.Session, n.Parent = w.Assignment.ID, w.Assignment.ID, w.Worker, c.localKey(w.Parent)
	n.Prompt += assignmentNote(w.Assignment.ID, w.Assignment.Generation)
	_, err := l.StartBound(n, func(id, worker, parent string) error {
		if id != w.Assignment.ID {
			return errors.New("local launch changed assignment identity")
		}
		return settleAssignmentIn(tx, id, worker, parent)
	})
	return err
}

func (c *Core) drainLocalRevocations() error {
	self := c.SelfName()
	rows, err := c.Store.PendingRelays()
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Dest != self || r.Kind != RelayWork {
			continue
		}
		var m WorkMessage
		if err = json.Unmarshal([]byte(r.Body), &m); err != nil {
			return err
		}
		if m.Op != "revoke" || m.Work.Origin != self || m.Work.Host != self {
			continue
		}
		if err = c.cancelOwnedWork(m.Work); err != nil {
			return err
		}
		if err = c.Store.markRelayed([]int64{r.Seq}, c.now()); err != nil {
			return err
		}
	}
	return nil
}

func revokeWorkIn(tx *sql.Tx, goal string, at time.Time) error {
	rows, err := tx.Query(`SELECT body FROM ym_work_dispatches WHERE goal=? AND state!='revoked'`, goal)
	if err != nil {
		return err
	}
	var all []RemoteAssignment
	for rows.Next() {
		var body string
		var w RemoteAssignment
		if err = rows.Scan(&body); err != nil {
			rows.Close()
			return err
		}
		if err = json.Unmarshal([]byte(body), &w); err != nil {
			rows.Close()
			return err
		}
		all = append(all, w)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	successors, err := workSuccessorsIn(tx)
	if err != nil {
		return err
	}
	ownersByOrigin := map[string]map[string]string{}
	for _, w := range all {
		a, err := scanAssignment(tx.QueryRow(`SELECT `+assignmentCols+` FROM ym_assignments WHERE id=?`, w.Assignment.ID))
		if err != nil {
			return err
		}
		owners, ok := ownersByOrigin[w.Origin]
		if !ok {
			owners, err = assignmentOwnersIn(tx, func(session string) string { return workIdentity(w.Origin, session, successors) })
			if err != nil {
				return err
			}
			ownersByOrigin[w.Origin] = owners
		}
		if owners[workIdentity(w.Origin, a.Session, successors)] != a.ID {
			continue
		}
		if err = workMessageIn(tx, w.Host, WorkMessage{Op: "revoke", Work: w}, at); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`UPDATE ym_work_dispatches SET state='revoked' WHERE goal=?`, goal)
	return err
}

func (c *Core) dispatchOwn(hosts []string, courier WorkCourier) error {
	self := c.SelfName()
	pending, err := c.Store.pendingLaunches()
	if err != nil {
		return err
	}
	var errs []error
	for _, w := range pending {
		if w.Host != self && !slices.Contains(hosts, w.Host) {
			continue
		}
		if err = c.AuthorizeWork(w.Assignment.ID, func(work RemoteAssignment) error { return courier.StartWork(self, work.Host, work) }); dispatchFailed(err) {
			errs = append(errs, fmt.Errorf("launch %s on %s: %w", w.Assignment.ID, w.Host, err))
		}
	}
	return errors.Join(errs...)
}

// dispatchFailed is a dispatch error the owner should hear of, as against one a later cycle settles: revoked work, an unreachable
// host, or a launch waiting for capacity.
func dispatchFailed(err error) bool {
	return err != nil && !errors.Is(err, ErrWorkRevoked) && !errors.Is(err, ErrUnreachable) && !errors.Is(err, ErrLaunchDeferred)
}

func (c *Core) dispatchCarried(origin string, pending []RemoteAssignment, hosts []string, courier WorkCourier) error {
	self := c.SelfName()
	var errs []error
	for _, w := range pending {
		if w.Origin != origin || w.Host != c.SelfName() && !slices.Contains(hosts, w.Host) {
			continue
		}
		err := courier.AuthorizeWork(origin, w.Assignment.ID, func(work RemoteAssignment) error {
			if work.Host == c.SelfName() {
				return c.StartWork(work)
			}
			return courier.StartWork(self, work.Host, work)
		})
		if dispatchFailed(err) {
			errs = append(errs, fmt.Errorf("launch %s on %s: %w", w.Assignment.ID, w.Host, err))
		}
	}
	return errors.Join(errs...)
}

func (c *Core) StartWork(w RemoteAssignment) error {
	if identity, err := c.Store.RelaySelf(); err != nil {
		return err
	} else if identity.Name == "" && w.Host != "" {
		if err = c.Store.setRelaySelf(RelaySelf{Name: w.Host, Courier: identity.Courier, Peers: identity.Peers, At: c.now()}); err != nil {
			return err
		}
	}
	if w.Host != c.SelfName() || w.Origin == "" || w.Launch == nil {
		return errors.New("live dispatch lacks origin, destination or launch")
	}
	w.State = "approved"
	if err := c.Store.putRemoteWork(w); err != nil {
		return err
	}
	return c.launchForeign(w)
}

func (c *Core) revokeForeign(w RemoteAssignment) error {
	if w.Origin == c.SelfName() && w.Host == w.Origin {
		return c.cancelOwnedWork(w)
	}
	w.State = "revoked"
	if err := c.Store.putRemoteWork(w); err != nil {
		return err
	}
	if _, err := c.Store.db.Exec(`UPDATE ym_remote_work SET state='revoked' WHERE id=?`, w.Assignment.ID); err != nil {
		return err
	}
	current, err := c.Store.remoteWork(w.Assignment.ID)
	if err != nil || c.Launches == nil || current.Host != c.SelfName() {
		return err
	}
	return c.cancelOwnedWork(current)
}

func (c *Core) cancelOwnedWork(w RemoteAssignment) error {
	if c.Launches == nil {
		return nil
	}
	self := c.SelfName()
	successors, err := workSuccessorsIn(c.Store.db)
	if err != nil {
		return err
	}
	identity := func(session string) string { return c.currentWorkIdentity(self, session, successors) }
	worker, latest := w.Worker, ""
	if w.Origin == self {
		a, readErr := scanAssignment(c.Store.db.QueryRow(`SELECT `+assignmentCols+` FROM ym_assignments WHERE id=?`, w.Assignment.ID))
		if readErr != nil {
			return readErr
		}
		worker = a.Session
		owners, err := assignmentOwnersIn(c.Store.db, identity)
		if err != nil {
			return err
		}
		latest = owners[identity(worker)]
	} else {
		rows, err := c.Store.db.Query(`SELECT id,bound_session FROM ym_remote_work WHERE bound_session!='' ORDER BY rowid DESC`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, session string
			if err = rows.Scan(&id, &session); err != nil {
				rows.Close()
				return err
			}
			if identity(session) == identity(worker) {
				latest = id
				break
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	if latest != "" && latest != w.Assignment.ID {
		return nil
	}
	_, worker, _ = SplitRemote(identity(worker))
	if ends, ok := c.Launches.(interface {
		EndAssignment(string, string) (string, error)
	}); ok {
		if _, err = ends.EndAssignment(w.Assignment.ID, w.Goal); !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	_, err = c.Launches.End(worker, w.Goal)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cancel revoked assignment %s: %w", w.Assignment.ID, err)
	}
	return nil
}

// RemoteLaunchWaits are the launches that cross hosts and have not started: this host's own, waiting to start on another host,
// and other hosts', waiting to start here. Reason names the other host and why the launch waits, when it is known.
func (s *Store) RemoteLaunchWaits() ([]PendingLaunch, error) {
	var out []PendingLaunch
	for _, q := range []struct{ query, direction string }{
		{`SELECT id,body,reason FROM ym_work_dispatches WHERE state IN ('pending','dispatching') ORDER BY rowid`, "on"},
		{`SELECT id,body,reason FROM ym_remote_work WHERE state IN ('approved','starting') ORDER BY rowid`, "from"},
	} {
		rows, err := s.db.Query(q.query)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, body, reason string
			var w RemoteAssignment
			if err = rows.Scan(&id, &body, &reason); err == nil {
				err = json.Unmarshal([]byte(body), &w)
			}
			if err != nil {
				rows.Close()
				return nil, err
			}
			if w.Launch == nil {
				continue
			}
			other := w.Host
			if q.direction == "from" {
				other = w.Origin
			}
			if reason == "" {
				reason = "not yet started"
			}
			out = append(out, PendingLaunch{ID: id, State: "pending", Reason: q.direction + " " + other + ": " + reason, Launch: *w.Launch})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
