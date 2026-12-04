package core

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// CarryWork is the work assignment id binds on this host, for ym move to carry with its worker: the foreign work this host does
// for another host's goal, or, for a goal of this host, the assignment as work this host now asks of another. Nil when id binds nothing here.
func (c *Core) CarryWork(id string) (*RemoteAssignment, error) {
	if id == "" {
		return nil, nil
	}
	w, err := c.Store.remoteWork(id)
	if err == nil {
		return &w, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	a, err := scanAssignment(c.Store.db.QueryRow(`SELECT `+assignmentCols+` FROM ym_assignments WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	self := c.SelfName()
	w = RemoteAssignment{Origin: self, Requester: self, Goal: a.Goal, Worker: a.Session, Assignment: a, State: "started"}
	if g, err := c.Store.Goal(a.Goal); err == nil {
		w.Manager = g.ManagerID
	}
	var parent string
	if c.Store.db.QueryRow(`SELECT parent FROM ym_links WHERE child=?`, a.Session).Scan(&parent) == nil {
		w.Parent = RemoteKey(self, parent)
	}
	return &w, nil
}

// ArriveWork binds here the work w of a worker ym move brought from host from, and has the goal's host rebind its assignment here.
func (c *Core) ArriveWork(w RemoteAssignment, from string) error {
	self := c.SelfName()
	if w.Origin == self {
		return c.rehostWork(w.Assignment.ID, RemoteKey(from, w.Worker), w.Worker)
	}
	w.Host, w.Launch = self, nil
	defer c.Store.invalidate()
	tx, err := c.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO ym_remote_work(id,origin,goal,source,session,bound_session,generation,state,body) VALUES (?,?,?,?,?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET session=excluded.session,bound_session=excluded.bound_session,generation=excluded.generation,state=excluded.state,body=excluded.body`,
		w.Assignment.ID, w.Origin, w.Goal, w.Assignment.Source, w.Worker, w.Worker, w.Assignment.Generation, w.State, jsonOf(w)); err != nil {
		return err
	}
	if w.Parent != "" {
		if _, err = tx.Exec(`INSERT INTO ym_links(child,parent) VALUES (?,?) ON CONFLICT(child) DO UPDATE SET parent=excluded.parent`, w.Worker, c.localKey(w.Parent)); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if w.Origin == from {
		return nil
	}
	return c.queueWork(w.Origin, WorkMessage{Op: "rehost", Work: w, From: from})
}

// LeftWork drops what this host held of w once ym move took its worker to host to; a goal of this host rebinds its assignment there.
func (c *Core) LeftWork(w RemoteAssignment, to string) error {
	if w.Origin == c.SelfName() {
		if to == w.Origin {
			return nil
		}
		return c.rehostWork(w.Assignment.ID, w.Worker, RemoteKey(to, w.Worker))
	}
	defer c.Store.invalidate()
	_, err := c.Store.db.Exec(`DELETE FROM ym_remote_work WHERE id=?`, w.Assignment.ID)
	return err
}

// rehostWork rebinds assignment id, bound to worker key was, to now, with the link to its parent.
func (c *Core) rehostWork(id, was, now string) error {
	defer c.Store.invalidate()
	tx, err := c.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	a, err := scanAssignment(tx.QueryRow(`SELECT `+assignmentCols+` FROM ym_assignments WHERE id=?`, id))
	if err != nil {
		return err
	}
	was, now = c.localKey(was), c.localKey(now)
	if a.Session == now {
		return nil
	}
	if a.Session != was {
		return fmt.Errorf("assignment %s binds %s, not %s that moved", id, a.Session, was)
	}
	if _, err = tx.Exec(`UPDATE ym_assignments SET session=? WHERE id=?`, now, id); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE OR REPLACE ym_links SET child=? WHERE child=?`, now, was); err != nil {
		return err
	}
	// A revoke goes to the host the dispatch names.
	var body string
	switch err = tx.QueryRow(`SELECT body FROM ym_work_dispatches WHERE id=?`, id).Scan(&body); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	default:
		var w RemoteAssignment
		if err = json.Unmarshal([]byte(body), &w); err != nil {
			return err
		}
		if w.Host, _, _ = SplitRemote(now); w.Host == "" {
			w.Host = c.SelfName()
		}
		if _, err = tx.Exec(`UPDATE ym_work_dispatches SET body=? WHERE id=?`, jsonOf(w), id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
