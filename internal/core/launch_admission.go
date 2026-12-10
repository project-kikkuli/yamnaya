package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const launchAdmissionSchema = `
CREATE TABLE IF NOT EXISTS ym_pending_launches (
 id TEXT PRIMARY KEY, body TEXT NOT NULL, state TEXT NOT NULL,
 reason TEXT NOT NULL DEFAULT '', result TEXT NOT NULL DEFAULT '', created TEXT NOT NULL,
 attention INTEGER NOT NULL DEFAULT 0, attempt INTEGER NOT NULL DEFAULT 0, attention_attempt INTEGER NOT NULL DEFAULT 0,
 manager TEXT NOT NULL DEFAULT '', checked TEXT NOT NULL DEFAULT ''
);
`

var ErrLaunchDeferred = errors.New("launch awaits machine capacity")

const deferredPrefix = "queued for machine capacity: "

type LaunchDeferred struct{ Reason string }

func (e *LaunchDeferred) Unwrap() error { return ErrLaunchDeferred }

func (e *LaunchDeferred) Error() string { return deferredPrefix + e.Reason }

func (c *Core) CheckLaunch(n NewLaunch) error {
	if c.LaunchAdmission == nil {
		return nil
	}
	return c.LaunchAdmission(n)
}

// PendingLaunch is a queued launch: a worker ym new asked for, or the manager or chief Manager names.
type PendingLaunch struct {
	ID, State, Reason, Result string
	Manager                   string `json:",omitempty"`
	Launch                    NewLaunch
	Attention                 int64
	Attempt, AttentionAttempt int
	Created                   time.Time
	Checked                   time.Time `json:",omitzero"`
	seq                       int64
}

func (s *Store) PendingLaunches() ([]PendingLaunch, error) {
	rows, err := s.db.Query(`SELECT rowid,id,body,state,reason,result,manager,created,checked,attention,attempt,attention_attempt FROM ym_pending_launches WHERE state IN ('pending','blocked') ORDER BY created,rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingLaunch
	for rows.Next() {
		var p PendingLaunch
		var body, created, checked string
		if err := rows.Scan(&p.seq, &p.ID, &body, &p.State, &p.Reason, &p.Result, &p.Manager, &created, &checked, &p.Attention, &p.Attempt, &p.AttentionAttempt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(body), &p.Launch); err != nil {
			return nil, err
		}
		p.Created, _ = time.Parse(time.RFC3339Nano, created)
		p.Checked, _ = time.Parse(time.RFC3339Nano, checked)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (c *Core) queueLaunch(n NewLaunch) (Started, error) {
	defer c.Store.invalidate()
	n.Request = activationID(n.Parent, "launch", n.Source)
	if n.Assignment != "" {
		n.Request = n.Assignment
	}
	_, err := c.Store.db.Exec(`INSERT INTO ym_pending_launches(id,body,state,created) VALUES(?,?,'pending',?) ON CONFLICT(id) DO NOTHING`, n.Request, jsonOf(n), stamp(c.now()))
	if err != nil {
		return Started{}, err
	}
	return c.startPendingLaunch(n.Request)
}

func (c *Core) startPendingLaunch(id string) (Started, error) {
	unlock, err := c.lockLaunchRequest(id)
	if err != nil {
		return Started{}, err
	}
	defer unlock()
	return c.startPendingLaunchLocked(id)
}

func (c *Core) lockLaunchRequest(id string) (func(), error) {
	return c.lockLaunchRequestMode(id, syscall.LOCK_EX)
}

func (c *Core) lockLaunchRequestMode(id string, mode int) (func(), error) {
	var databasePath string
	if err := c.Store.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&databasePath); err != nil {
		return nil, err
	}
	if databasePath == "" {
		if c.StateDir == "" {
			return nil, errors.New("launch queue requires a durable state directory")
		}
		databasePath = filepath.Join(c.StateDir, "ym.db")
	}
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(databasePath), "launch-"+activationID("request", "lock", id)+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), mode); err != nil {
		lock.Close()
		return nil, err
	}
	return func() { lock.Close() }, nil
}

func (c *Core) startPendingLaunchLocked(id string) (Started, error) {
	defer c.Store.invalidate()
	var n NewLaunch
	var body, state, result string
	if err := c.Store.db.QueryRow(`SELECT body,state,result FROM ym_pending_launches WHERE id=?`, id).Scan(&body, &state, &result); err != nil {
		return Started{}, err
	}
	if state == "started" || state == "cancelled" {
		return Started{Message: result}, nil
	}
	if state == "blocked" {
		return Started{}, fmt.Errorf("launch %s is blocked: %s", id, result)
	}
	if err := json.Unmarshal([]byte(body), &n); err != nil {
		return Started{}, err
	}
	if cancelled, err := c.cancelSettled(id, n); cancelled || err != nil {
		return Started{Message: "assignment no longer outstanding"}, err
	}
	ahead, err := c.launchesAhead(id)
	if err != nil {
		return Started{}, err
	}
	if ahead > 0 {
		reason := fmt.Sprintf("behind %d launches", ahead)
		_, err := c.Store.db.Exec(`UPDATE ym_pending_launches SET reason=?,checked=? WHERE id=? AND state='pending'`, reason, stamp(c.now()), id)
		return Started{Message: "queued launch " + id + ": " + reason}, err
	}
	err = c.CheckLaunch(n)
	var deferred *LaunchDeferred
	var st Started
	if err == nil {
		if c.Launches == nil {
			err = errors.New("ym's launcher is unavailable")
		} else {
			st, err = c.Launches.Start(n)
		}
	}
	if errors.As(err, &deferred) {
		_, saveErr := c.Store.db.Exec(`UPDATE ym_pending_launches SET reason=?,checked=? WHERE id=? AND state='pending'`, deferred.Reason, stamp(c.now()), id)
		return Started{Message: "queued launch " + id + ": " + deferred.Reason}, saveErr
	}
	if _, saveErr := c.Store.db.Exec(`UPDATE ym_pending_launches SET attempt=attempt+1 WHERE id=?`, id); saveErr != nil {
		return Started{}, saveErr
	}
	if err != nil {
		_, saveErr := c.Store.db.Exec(`UPDATE ym_pending_launches SET state='blocked',result=? WHERE id=?`, err.Error(), id)
		return st, errors.Join(err, saveErr, c.launchAttention(id, n, err.Error()))
	}
	if n.Assignment != "" && st.Session != "" {
		if err := c.SettleAssignment(n.Assignment, st.Session, n.Parent); err != nil {
			return st, err
		}
	}
	if n.Parent != "" && st.Session != "" {
		if err := c.Store.Link(st.Session, n.Parent); err != nil {
			return st, err
		}
	}
	_, err = c.Store.db.Exec(`UPDATE ym_pending_launches SET state='started',reason='',result=? WHERE id=?`, st.Message, id)
	return st, err
}

// cancelSettled cancels request id when its assignment is no longer outstanding, as nothing waits for it.
func (c *Core) cancelSettled(id string, n NewLaunch) (bool, error) {
	if n.Assignment == "" {
		return false, nil
	}
	var allowed int
	if err := c.Store.db.QueryRow(`SELECT count(*) FROM ym_assignments a JOIN ym_goals g ON a.goal='goal'||g.num WHERE a.id=? AND a.state='outstanding' AND a.report=0 AND g.state NOT IN ('done','dropped','killed')`, n.Assignment).Scan(&allowed); err != nil || allowed > 0 {
		return false, err
	}
	_, err := c.Store.db.Exec(`UPDATE ym_pending_launches SET state='cancelled',result='assignment no longer outstanding' WHERE id=?`, id)
	return true, err
}

// DrainLaunches admits the first launch in line when the machine has room for it, and records why it waits when not.
func (c *Core) DrainLaunches(b Board) error {
	queue, err := c.LaunchQueue()
	if err != nil {
		return err
	}
	for _, p := range queue {
		if p.State != "pending" {
			continue
		}
		if err := c.CheckLaunch(p.Launch); err != nil {
			var deferred *LaunchDeferred
			if !errors.As(err, &deferred) {
				return err
			}
			return c.holdLaunch(p, deferred.Reason, len(queue))
		}
		c.heldLaunch = ""
		c.logLaunch(fmt.Sprintf("launch queue: admits %s, queued %s", launchLabel(p), p.Created.Local().Format(time.Kitchen)))
		if p.Manager != "" {
			return c.admitManager(b, p)
		}
		_, err := c.startPendingLaunch(p.ID)
		return err
	}
	return nil
}

func (c *Core) holdLaunch(p PendingLaunch, reason string, queued int) error {
	if _, err := c.Store.db.Exec(`UPDATE ym_pending_launches SET reason=?,checked=? WHERE id=? AND state='pending'`, reason, stamp(c.now()), p.ID); err != nil {
		return err
	}
	c.Store.invalidate()
	if c.heldLaunch != p.ID {
		c.heldLaunch = p.ID
		c.logLaunch(fmt.Sprintf("launch queue: %s waits for capacity, %d queued: %s", launchLabel(p), queued, reason))
	}
	return nil
}

func (c *Core) logLaunch(line string) {
	if c.Log != nil {
		c.Log(line)
	}
}

func launchLabel(p PendingLaunch) string {
	if p.Manager != "" {
		return p.Launch.Slug + " (" + p.Manager + ")"
	}
	if p.Launch.Slug != "" {
		return p.Launch.Slug + " (" + p.ID + ")"
	}
	return p.ID
}

func launchAttentionQuestion(id string) string { return "Launch " + id + " is blocked" }

func (c *Core) launchAttention(id string, n NewLaunch, reason string) error {
	tx, err := c.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var attention int64
	var attempt, attentionAttempt int
	if err = tx.QueryRow(`SELECT attention,attempt,attention_attempt FROM ym_pending_launches WHERE id=?`, id).Scan(&attention, &attempt, &attentionAttempt); err != nil {
		return err
	}
	if attention != 0 && attentionAttempt == attempt {
		return nil
	}
	if attention == 0 {
		it, addErr := addItemIn(tx, Item{Session: "ym-launch", Scope: n.Repo, Kind: KindChore, Question: launchAttentionQuestion(id), DoLine: "Inspect blocked launch", Impact: "agents", Rec: reason + ". Open Y on the board to inspect the preserved launch and prior native effects before explicitly retrying. CLI: ym launch list --json; ym launch retry " + id + "."})
		if addErr != nil {
			return addErr
		}
		attention = it.Seq
	} else if attentionAttempt != attempt {
		if err = reopenRecoveryAttentionIn(tx, attention, reason); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`UPDATE ym_pending_launches SET attention=?,attention_attempt=attempt WHERE id=?`, attention, id); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		c.Store.invalidate()
	}
	return err
}

func (c *Core) RetryLaunch(id string) (string, error) {
	unlock, err := c.lockLaunchRequest(id)
	if err != nil {
		return "", err
	}
	defer unlock()
	defer c.Store.invalidate()
	res, err := c.Store.db.Exec(`UPDATE ym_pending_launches SET state='pending',reason='',result='' WHERE id=? AND state='blocked'`, id)
	if err != nil {
		return "", err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return "", err
	}
	if changed != 1 {
		return "", fmt.Errorf("launch %s is not blocked", id)
	}
	var attention int64
	if err := c.Store.db.QueryRow(`SELECT attention FROM ym_pending_launches WHERE id=?`, id).Scan(&attention); err != nil {
		return "", err
	}
	if attention != 0 {
		it, err := c.Store.Item(fmt.Sprintf("#%d", attention))
		if err != nil {
			return "", err
		}
		if it.State == ItemOpen || it.State == ItemSnoozed {
			if _, err := c.Store.Transition(it.Key(), ItemDismissed, "owner explicitly retries the preserved launch request"); err != nil {
				return "", err
			}
		}
	}
	st, err := c.startPendingLaunchLocked(id)
	return st.Message, err
}

// MoveLaunch hands a queued or blocked request to host, keeping its session, assignment and manager, so it never starts here.
func (c *Core) MoveLaunch(id, host string) (string, error) {
	if host == "" || host == c.SelfName() {
		return "", fmt.Errorf("launch %s already belongs to this host", id)
	}
	unlock, err := c.lockLaunchRequest(id)
	if err != nil {
		return "", err
	}
	defer unlock()
	defer c.Store.invalidate()
	var body, state, manager string
	var attention int64
	if err := c.Store.db.QueryRow(`SELECT body,state,attention,manager FROM ym_pending_launches WHERE id=?`, id).Scan(&body, &state, &attention, &manager); err != nil {
		return "", err
	}
	if manager != "" {
		return "", fmt.Errorf("launch %s belongs to manager %s; launch move supports worker requests only", id, manager)
	}
	if state != "pending" && state != "blocked" {
		return "", fmt.Errorf("launch %s is %s, not queued", id, state)
	}
	var n NewLaunch
	if err := json.Unmarshal([]byte(body), &n); err != nil {
		return "", err
	}
	if cancelled, err := c.cancelSettled(id, n); cancelled || err != nil {
		return "assignment no longer outstanding; cancelled instead", err
	}
	n.Host = host
	var out string
	if n.Assignment != "" {
		n.Prompt, _, _ = strings.Cut(n.Prompt, "\n\nThis work is assignment "+n.Assignment+" ")
		a, err := scanAssignment(c.Store.db.QueryRow(`SELECT `+assignmentCols+` FROM ym_assignments WHERE id=?`, n.Assignment))
		if err != nil {
			return "", err
		}
		if out, err = c.sendRemoteLaunch(host, n, a); err != nil {
			return "", err
		}
	} else {
		args := []string{"new", "--host", host, "--repo", c.RepoForHost(n.Repo), "--source", n.Source}
		if n.Harness == "codex" {
			args = append(args, "--codex")
		} else if n.Harness == "agy" {
			args = append(args, "--agy")
		}
		if n.Slug != "" {
			args = append(args, "--slug", n.Slug)
		}
		if out, err = c.RunOrRelay(host, append(args, "--", n.Prompt)...); err != nil {
			return "", err
		}
	}
	out = "moved to " + host + ": " + strings.TrimSpace(out)
	if _, err := c.Store.db.Exec(`UPDATE ym_pending_launches SET state='started',reason='',result=? WHERE id=?`, out, id); err != nil {
		return "", err
	}
	if attention != 0 {
		if it, err := c.Store.Item(fmt.Sprintf("#%d", attention)); err == nil && (it.State == ItemOpen || it.State == ItemSnoozed) {
			if _, err := c.Store.Transition(it.Key(), ItemDismissed, "launch moved to "+host); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}
