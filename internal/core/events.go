package core

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// Goal event kinds, recorded by ym serve without a model, by a manager's ym goal update, and by verification.
const (
	EventFinished       = "agent-finished"
	EventDeliveryFailed = "delivery-failed"
	EventWorkResumed    = "work-resumed"
	EventAsked          = "asked"
	EventPROpened       = "pr-opened"
	// EventPRTouched is a goal's agent working on someone else's pull request: context in the feed, never the goal's to land.
	EventPRTouched = "pr-touched"
	// EventPRDropped unties a pull request from the goal for good.
	EventPRDropped = "pr-dropped"
	EventCIRed     = "ci-red"
	EventCIGreen   = "ci-green"
	// EventPRReady is a pull request GitHub shows green, unblocked and clean to merge on its current head.
	EventPRReady      = "pr-ready"
	EventReview       = "review"
	EventMerged       = "merged"
	EventClosed       = "closed"
	EventConflict     = "conflict"
	EventStuck        = "stuck"
	EventDone         = "done"
	EventVerifying    = "verifying"
	EventVerified     = "verified"
	EventFailedVerify = "failed-verify"
	EventUpdate       = "update"
	EventTimer        = "timer"
	EventNudge        = "nudge"
	EventAgentStopped = "agent-stopped"
	EventAgentHung    = "agent-hung"
	EventAgentAdrift  = "agent-adrift"
	EventAgentSwollen = "agent-swollen"
	// EventAgentOnboarding is an agent held on its harness's first-run setup screens, which only the owner can finish.
	EventAgentOnboarding  = "agent-onboarding"
	EventMachineThrottled = "machine-throttled"
	EventResumed          = "resumed"
	EventResumeFailed     = "resume-failed"
	// EventRelayed is a ym command another host relayed here, with what it printed; EventRelayFailed is one that failed.
	EventRelayed     = "relayed"
	EventRelayFailed = "relay-failed"
	// EventRelayStalled tells a session's goal that a host stopped carrying the commands it queued there; EventRelayBack that it carries them again.
	EventRelayStalled = "relay-stalled"
	EventRelayBack    = "relay-back"
	// EventAgentLimited is a session stopped by its usage limit, which no message can move until the limit resets.
	EventAgentLimited = "agent-limited"
	// EventIdleAgain is an agent's idle reply that adds nothing to its last: no commit, no ask, no new failure or request to decide, a repeat or a still-waiting note. Its payload says why it was counted.
	EventIdleAgain = "idle-again"
	// EventGoalClosed is a chief or the owner closing a goal: its disposition, reason, actor and still open pull requests.
	EventGoalClosed = "goal-closed"
	// EventGoalReopened is a closed goal brought back with ym revive; the closure no longer stands.
	EventGoalReopened = "goal-reopened"
	// EventGoalArchived is ym ending the sessions a verified done goal left behind.
	EventGoalArchived = "goal-archived"
)

// ownerKinds are the events that count as unread news in the owner's feed; the rest show in it but never ask for attention.
var ownerKinds = map[string]bool{
	EventPROpened: true, EventCIRed: true, EventMerged: true, EventClosed: true, EventStuck: true, EventDone: true,
	EventFailedVerify: true, EventUpdate: true, EventResumeFailed: true, EventWorkResumed: true, EventRelayFailed: true,
}

// chiefKinds are the state changes a chief hears from every goal below it.
var chiefKinds = map[string]bool{
	EventPROpened: true, EventCIRed: true, EventCIGreen: true, EventPRReady: true, EventReview: true, EventMerged: true, EventClosed: true, EventConflict: true,
	EventStuck: true, EventDone: true, EventVerifying: true, EventVerified: true, EventFailedVerify: true, EventUpdate: true,
	EventDeliveryFailed: true, EventAgentStopped: true, EventAgentHung: true, EventAgentAdrift: true, EventAgentSwollen: true, EventAgentOnboarding: true, EventResumed: true, EventResumeFailed: true,
	EventSteered: true, EventAdopted: true, EventWorkResumed: true, EventRelayed: true, EventRelayFailed: true, EventRelayStalled: true, EventRelayBack: true, EventAgentLimited: true,
	EventGoalClosed: true, EventGoalReopened: true, EventGoalArchived: true,
}

// endingKinds are what a chief still hears of a goal that ended, and hears even as the first thing a host reports to it.
var endingKinds = map[string]bool{EventGoalClosed: true, EventGoalArchived: true}

// movementKinds are the events that show a goal moved whatever its manager's session did.
var movementKinds = []string{EventPROpened, EventCIRed, EventCIGreen, EventPRReady, EventConflict, EventReview, EventMerged, EventClosed, EventSteered, EventAdopted, EventWorkResumed, EventFinished, EventUpdate, EventDone, EventVerified}

// notifyKinds are the only events that also raise a desktop notification.
var notifyKinds = map[string]bool{EventDone: true, EventStuck: true}

// GoalEvent is one thing that happened to a goal: its manager is woken with it, its chiefs hear it, the owner reads it in the feed.
type GoalEvent struct {
	Seq  int64
	Goal string
	Kind string
	// Payload is the event in words, as the manager, chiefs and owner read it.
	Payload string
	// Key makes the event happen once: a second event with the same non-empty key is not recorded.
	Key       string
	Created   time.Time
	Delivered time.Time
	Seen      time.Time
}

// OwnerNews reports whether the event counts as unread news for the owner.
func (e GoalEvent) OwnerNews() bool { return ownerKinds[e.Kind] }

const eventSchema = `
CREATE TABLE IF NOT EXISTS ym_goal_events (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	goal TEXT NOT NULL,
	kind TEXT NOT NULL,
	payload TEXT NOT NULL DEFAULT '',
	key TEXT NOT NULL DEFAULT '',
	created TEXT NOT NULL,
	delivered_to_manager TEXT,
	seen_by_owner TEXT,
	notified TEXT
);
CREATE UNIQUE INDEX IF NOT EXISTS ym_goal_events_key ON ym_goal_events(key) WHERE key != '';
CREATE INDEX IF NOT EXISTS ym_goal_events_goal ON ym_goal_events(goal, seq);
CREATE TABLE IF NOT EXISTS ym_goal_event_deliveries (
	event INTEGER NOT NULL,
	manager TEXT NOT NULL,
	at TEXT NOT NULL,
	PRIMARY KEY (event, manager)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS ym_goal_timers (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	manager TEXT NOT NULL,
	goal TEXT NOT NULL DEFAULT '',
	due TEXT NOT NULL,
	why TEXT NOT NULL,
	created TEXT NOT NULL,
	fired TEXT
);
`

const eventCols = `seq, goal, kind, payload, key, created, delivered_to_manager, seen_by_owner`

func scanEvents(rows *sql.Rows, err error) ([]GoalEvent, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GoalEvent
	for rows.Next() {
		var e GoalEvent
		var created, delivered, seen sql.NullString
		if err := rows.Scan(&e.Seq, &e.Goal, &e.Kind, &e.Payload, &e.Key, &created, &delivered, &seen); err != nil {
			return nil, err
		}
		e.Created, e.Delivered, e.Seen = parseTime(created), parseTime(delivered), parseTime(seen)
		out = append(out, e)
	}
	return out, rows.Err()
}

// AddGoalEvent records e, created now unless it says when; added is false when an event with its key exists already. An event
// that is Delivered already, such as the manager's own update, never wakes the manager.
func (s *Store) AddGoalEvent(e GoalEvent) (GoalEvent, bool, error) {
	if e.Created.IsZero() {
		e.Created = time.Now().UTC()
	}
	e.Payload = s.Nicked(strings.TrimSpace(e.Payload))
	err := s.db.QueryRow(`INSERT INTO ym_goal_events (goal, kind, payload, key, created, delivered_to_manager) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING RETURNING seq`, e.Goal, e.Kind, e.Payload, e.Key, stamp(e.Created), stamp(e.Delivered)).Scan(&e.Seq)
	if errors.Is(err, sql.ErrNoRows) {
		return e, false, nil
	}
	return e, err == nil, err
}

// GoalPRs maps each goal to the pull requests it owns, in the order they opened: those its sessions opened or worked on as
// their own, less any dropped and any GitHub shows someone else wrote.
func (s *Store) GoalPRs() (map[string][]string, error) {
	return remembered(s, "goal prs", cloneMap[string, []string], func() (map[string][]string, error) {
		owned, _, err := s.goalPRSets()
		return owned, err
	})
}

// TouchedPRs maps each goal to the pull requests its sessions worked on that are someone else's, less any dropped.
func (s *Store) TouchedPRs() (map[string][]string, error) {
	return remembered(s, "touched prs", cloneMap[string, []string], func() (map[string][]string, error) {
		_, touched, err := s.goalPRSets()
		return touched, err
	})
}

// DroppedPRs maps each goal to the pull requests untied from it.
func (s *Store) DroppedPRs() (map[string]map[string]bool, error) {
	return remembered(s, "dropped prs", cloneMap[string, map[string]bool], func() (map[string]map[string]bool, error) {
		rows, err := s.db.Query(`SELECT goal, key FROM ym_goal_events WHERE kind = ?`, EventPRDropped)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := map[string]map[string]bool{}
		for rows.Next() {
			var goal, key string
			if err := rows.Scan(&goal, &key); err != nil {
				return nil, err
			}
			if _, url, ok := strings.Cut(key, ":dropped:"); ok {
				if out[goal] == nil {
					out[goal] = map[string]bool{}
				}
				out[goal][url] = true
			}
		}
		return out, rows.Err()
	})
}

func (s *Store) goalPRSets() (owned, touched map[string][]string, err error) {
	dropped, err := s.DroppedPRs()
	if err != nil {
		return nil, nil, err
	}
	statuses, err := s.PRStatuses()
	if err != nil {
		return nil, nil, err
	}
	rows, err := s.db.Query(`SELECT goal, kind, key FROM ym_goal_events WHERE kind IN (?, ?) ORDER BY seq`, EventPROpened, EventPRTouched)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	owned, touched = map[string][]string{}, map[string][]string{}
	for rows.Next() {
		var goal, kind, key string
		if err := rows.Scan(&goal, &kind, &key); err != nil {
			return nil, nil, err
		}
		_, url, ok := strings.Cut(key, ":pr:")
		if !ok {
			_, url, ok = strings.Cut(key, ":touched:")
		}
		if !ok || dropped[goal][url] {
			continue
		}
		switch {
		case kind == EventPROpened && !statuses[url].Foreign():
			owned[goal] = append(owned[goal], url)
		case !slices.Contains(touched[goal], url):
			touched[goal] = append(touched[goal], url)
		}
	}
	return owned, touched, rows.Err()
}

// GoalEvents lists the goal's events, oldest first.
func (s *Store) GoalEvents(goal string) ([]GoalEvent, error) {
	return scanEvents(s.db.Query(`SELECT `+eventCols+` FROM ym_goal_events WHERE goal = ? ORDER BY seq`, goal))
}

// undelivered lists the goal's events its manager has not been woken with, oldest first.
func (s *Store) undelivered(goal string) ([]GoalEvent, error) {
	return scanEvents(s.db.Query(`SELECT `+eventCols+` FROM ym_goal_events WHERE goal = ? AND delivered_to_manager IS NULL ORDER BY seq`, goal))
}

func (s *Store) markDelivered(events []GoalEvent, at time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range events {
		if _, err := tx.Exec(`UPDATE ym_goal_events SET delivered_to_manager = ? WHERE seq = ? AND delivered_to_manager IS NULL`, stamp(at), e.Seq); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// lastMovement is when something outside the manager's own turns last changed where goal stands, zero when nothing has.
func (s *Store) lastMovement(goal string) (time.Time, error) {
	args := []any{goal}
	for _, k := range movementKinds {
		args = append(args, k)
	}
	var at sql.NullString
	err := s.db.QueryRow(`SELECT created FROM ym_goal_events WHERE goal = ? AND kind IN (?`+strings.Repeat(", ?", len(movementKinds)-1)+`) ORDER BY seq DESC LIMIT 1`, args...).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	return parseTime(at), err
}

// latest is the latest, or with !last the earliest, of the times q selects.
func (s *Store) latest(q, arg string, last bool) (time.Time, error) {
	rows, err := s.db.Query(q, arg)
	if err != nil {
		return time.Time{}, err
	}
	defer rows.Close()
	var out time.Time
	for rows.Next() {
		var at sql.NullString
		if err := rows.Scan(&at); err != nil {
			return out, err
		}
		if t := parseTime(at); out.IsZero() || (last && t.After(out)) || (!last && t.Before(out)) {
			out = t
		}
	}
	return out, rows.Err()
}

// chiefPending lists the events of goals that chief has not heard, created since since, oldest first: their state changes, and
// everything its own agents did, which ym records under the chief's id.
func (s *Store) chiefPending(chief string, goals []string, since time.Time) ([]GoalEvent, error) {
	if len(goals) == 0 {
		return nil, nil
	}
	args := []any{chief}
	for _, g := range goals {
		args = append(args, g)
	}
	events, err := scanEvents(s.db.Query(`SELECT `+eventCols+` FROM ym_goal_events e WHERE NOT EXISTS
		(SELECT 1 FROM ym_goal_event_deliveries d WHERE d.event = e.seq AND d.manager = ?) AND goal IN (?`+
		strings.Repeat(", ?", len(goals)-1)+`) ORDER BY seq`, args...))
	if err != nil {
		return nil, err
	}
	var out []GoalEvent
	for _, e := range events {
		if (chiefKinds[e.Kind] || e.Goal == chief) && !e.Created.Before(since) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *Store) markHeard(chief string, events []GoalEvent, at time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range events {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO ym_goal_event_deliveries (event, manager, at) VALUES (?, ?, ?)`, e.Seq, chief, stamp(at)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// firstRun is when manager first ran as any session, zero when it never has.
func (s *Store) firstRun(manager string) (time.Time, error) {
	return s.latest(`SELECT at FROM ym_manager_sessions WHERE manager = ?`, manager, false)
}

// MarkSeen marks every event of the goal read by the owner.
func (s *Store) MarkSeen(goal string, at time.Time) error {
	_, err := s.db.Exec(`UPDATE ym_goal_events SET seen_by_owner = ? WHERE goal = ? AND seen_by_owner IS NULL`, stamp(at), goal)
	return err
}

// Feed is a goal's news for the owner: how much is unread, and its newest events.
type Feed struct {
	Unread int
	// ObservedAt is the latest durable activity event, including one older than Recent.
	ObservedAt time.Time
	// Latest is the newest event that counts as news, if any.
	Latest *GoalEvent
	// Recent are the goal's newest events, newest first.
	Recent []GoalEvent
	// Progress is the manager's latest ym goal update line, however far back.
	Progress *GoalEvent `json:",omitempty"`
	// PRs are the pull requests the goal owns and must land; Touched those its agents worked on that are someone else's.
	PRs     []string `json:",omitempty"`
	Touched []string `json:",omitempty"`
}

// PeopleWrote reports whether the event's payload is what a manager or agent wrote, rather than ym's wording of what happened then: that
// wording names the goal as it was, so it is history and does not say how the goal stands now.
func (e GoalEvent) PeopleWrote() bool {
	return e.Kind == EventUpdate || e.Kind == EventDone || e.Kind == EventWorkResumed
}

// feedRecent is how many of a goal's newest events the board carries.
const feedRecent = 30

// Feeds is every goal's feed.
func (s *Store) Feeds() (map[string]Feed, error) {
	return remembered(s, "feeds", cloneMap[string, Feed], s.feeds)
}

func (s *Store) feeds() (map[string]Feed, error) {
	events, err := scanEvents(s.db.Query(`SELECT `+eventCols+` FROM (SELECT *, row_number() OVER (PARTITION BY goal ORDER BY seq DESC) AS n
		FROM ym_goal_events) WHERE n <= ? OR (seen_by_owner IS NULL AND kind IN ('`+strings.Join(keys(ownerKinds), "', '")+`')) ORDER BY seq DESC`, feedRecent))
	if err != nil {
		return nil, err
	}
	out := map[string]Feed{}
	for _, e := range events {
		f := out[e.Goal]
		if e.OwnerNews() {
			if e.Seen.IsZero() {
				f.Unread++
			}
			if f.Latest == nil {
				f.Latest = &e
			}
		}
		if len(f.Recent) < feedRecent {
			f.Recent = append(f.Recent, e)
		}
		out[e.Goal] = f
	}
	updates, err := scanEvents(s.db.Query(`SELECT `+eventCols+` FROM ym_goal_events WHERE seq IN (SELECT max(seq) FROM ym_goal_events WHERE kind = ? GROUP BY goal)`, EventUpdate))
	if err != nil {
		return nil, err
	}
	for _, e := range updates {
		f := out[e.Goal]
		f.Progress = &e
		out[e.Goal] = f
	}

	movementArgs := make([]any, len(movementKinds))
	for i, kind := range movementKinds {
		movementArgs[i] = kind
	}
	movements, err := s.db.Query(`SELECT goal, created FROM ym_goal_events WHERE seq IN (SELECT max(seq) FROM ym_goal_events WHERE kind IN (?`+strings.Repeat(", ?", len(movementKinds)-1)+`) GROUP BY goal)`, movementArgs...)
	if err != nil {
		return nil, err
	}
	for movements.Next() {
		var goal string
		var at sql.NullString
		if err := movements.Scan(&goal, &at); err != nil {
			movements.Close()
			return nil, err
		}
		f := out[goal]
		f.ObservedAt = parseTime(at)
		out[goal] = f
	}
	err = movements.Err()
	movements.Close()
	if err != nil {
		return nil, err
	}
	owned, touched, err := s.goalPRSets()
	if err != nil {
		return nil, err
	}
	for goal, f := range out {
		f.PRs, f.Touched = owned[goal], touched[goal]
		out[goal] = f
	}
	return out, nil
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// unnotified lists the events that raise a desktop notification and have not, oldest first.
func (s *Store) unnotified() ([]GoalEvent, error) {
	return scanEvents(s.db.Query(`SELECT ` + eventCols + ` FROM ym_goal_events WHERE notified IS NULL AND kind IN ('` +
		strings.Join(keys(notifyKinds), "', '") + `') ORDER BY seq`))
}

func (s *Store) markNotified(seq int64, at time.Time) error {
	_, err := s.db.Exec(`UPDATE ym_goal_events SET notified = ? WHERE seq = ?`, stamp(at), seq)
	return err
}

// Timer is a wake a manager or chief set for itself.
type Timer struct {
	Seq     int64
	Manager string
	Goal    string
	Due     time.Time
	Why     string
	Created time.Time
	Fired   time.Time
}

func (s *Store) AddTimer(t Timer) (Timer, error) {
	err := s.db.QueryRow(`INSERT INTO ym_goal_timers (manager, goal, due, why, created) VALUES (?, ?, ?, ?, ?) RETURNING seq`,
		t.Manager, t.Goal, stamp(t.Due), t.Why, stamp(t.Created)).Scan(&t.Seq)
	return t, err
}

// Timers lists the timers that have not fired, soonest first.
func (s *Store) Timers() ([]Timer, error) {
	rows, err := s.db.Query(`SELECT seq, manager, goal, due, why, created FROM ym_goal_timers WHERE fired IS NULL ORDER BY due, seq`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Timer
	for rows.Next() {
		var t Timer
		var due, created sql.NullString
		if err := rows.Scan(&t.Seq, &t.Manager, &t.Goal, &due, &t.Why, &created); err != nil {
			return nil, err
		}
		t.Due, t.Created = parseTime(due), parseTime(created)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) fireTimer(seq int64, at time.Time) error {
	_, err := s.db.Exec(`UPDATE ym_goal_timers SET fired = ? WHERE seq = ?`, stamp(at), seq)
	return err
}

// heardAny reports whether chief was ever reported to; the first report marks it, with event 0, so only what follows reaches it.
func (s *Store) heardAny(chief string) (bool, error) {
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM ym_goal_event_deliveries WHERE manager = ?`, chief).Scan(&n); err != nil || n > 0 {
		return n > 0, err
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO ym_goal_event_deliveries (event, manager, at) VALUES (0, ?, ?)`, chief, stamp(time.Now()))
	return false, err
}
