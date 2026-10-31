package core

import (
	"database/sql"
	"errors"
)

const notifySchema = `
CREATE TABLE IF NOT EXISTS ym_notify (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	push TEXT NOT NULL DEFAULT '',
	click TEXT NOT NULL DEFAULT '',
	command TEXT NOT NULL DEFAULT ''
);
`

// NotifyTargets are where the owner's notifications go besides the desktop; empty fields send none.
type NotifyTargets struct {
	// Push is an ntfy-style topic URL each notification is posted to.
	Push string
	// Click is the URL a tap on a push opens.
	Click string
	// Command is a shell command run with YM_NOTIFY_TITLE and YM_NOTIFY_BODY set.
	Command string
}

func (s *Store) NotifyTargets() (NotifyTargets, error) {
	var t NotifyTargets
	err := s.db.QueryRow(`SELECT push, click, command FROM ym_notify WHERE id = 1`).Scan(&t.Push, &t.Click, &t.Command)
	if errors.Is(err, sql.ErrNoRows) {
		return NotifyTargets{}, nil
	}
	return t, err
}

func (s *Store) SetNotifyTargets(t NotifyTargets) error {
	_, err := s.db.Exec(`INSERT INTO ym_notify (id, push, click, command) VALUES (1, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET push = excluded.push, click = excluded.click, command = excluded.command`, t.Push, t.Click, t.Command)
	return err
}
