package core

import (
	"database/sql"
	"errors"
	"time"
)

const UnreadChatNotice = "YM chat is unread while on. Report to your parent via YM; delegate executable work, including remote commands. Use `ym item add` only for new human-only asks not already flagged. Otherwise stay silent."

const unreadChatSchema = `CREATE TABLE IF NOT EXISTS ym_unread_chat (
 session TEXT PRIMARY KEY,
 reply TEXT NOT NULL,
 message INTEGER NOT NULL,
 resume TEXT NOT NULL DEFAULT ''
) WITHOUT ROWID;`

// NoticeUnreadChat queues context without creating a wake or an owner ask.
func (c *Core) NoticeUnreadChat(b Board) error {
	owned := map[string]bool{}
	for _, l := range b.Launched {
		if l.Session != "" && l.MovedTo == "" && l.Killed.IsZero() && l.Landed.IsZero() {
			owned[l.Session] = true
		}
	}
	for _, s := range b.Sessions {
		if !owned[s.Key()] || s.Remote != "" {
			continue
		}
		reply := s.PublicReplyAt.UTC().Format(time.RFC3339Nano) + "\x00" + replyKey(s.PublicReply)
		off := s.Off || c.Off(s.Key())
		tx, err := c.Store.db.Begin()
		if err != nil {
			return err
		}
		var old string
		var seq int64
		err = tx.QueryRow(`SELECT reply,message FROM ym_unread_chat WHERE session=?`, s.Key()).Scan(&old, &seq)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			tx.Rollback()
			return err
		}
		if old == reply && (!off || seq == 0) {
			tx.Rollback()
			continue
		}
		if off {
			if seq != 0 {
				_, err = tx.Exec(`DELETE FROM ym_messages WHERE seq=? AND state='pending'`, seq)
				seq = 0
			}
		} else if old != reply {
			var pending int
			if seq != 0 {
				err = tx.QueryRow(`SELECT count(*) FROM ym_messages WHERE seq=? AND state='pending'`, seq).Scan(&pending)
			}
			if err == nil || errors.Is(err, sql.ErrNoRows) {
				if pending == 0 {
					seq, err = addSystemMessageIn(tx, s.Key(), UnreadChatNotice)
				}
			}
		}
		if err == nil || errors.Is(err, sql.ErrNoRows) {
			_, err = tx.Exec(`INSERT INTO ym_unread_chat(session,reply,message) VALUES(?,?,?) ON CONFLICT(session) DO UPDATE SET reply=excluded.reply,message=excluded.message`, s.Key(), reply, seq)
		}
		if err != nil {
			tx.Rollback()
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (c *Core) pendingChatNotice(session string) (Message, bool, error) {
	if c.Off(session) {
		return Message{}, false, nil
	}
	var seq int64
	err := c.Store.db.QueryRow(`SELECT m.seq FROM ym_unread_chat r JOIN ym_messages m ON m.seq=r.message WHERE r.session=? AND m.state='pending'`, session).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, false, nil
	}
	if err != nil {
		return Message{}, false, err
	}
	m, err := c.Store.Message(seq)
	return m, err == nil, err
}

func (c *Core) QueueUnreadChatResume(session, resumed string) error {
	if c.Off(session) {
		return nil
	}
	tx, err := c.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previous string
	var seq int64
	err = tx.QueryRow(`SELECT resume,message FROM ym_unread_chat WHERE session=?`, session).Scan(&previous, &seq)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if previous == resumed {
		return nil
	}
	var pending int
	if seq != 0 {
		if err = tx.QueryRow(`SELECT count(*) FROM ym_messages WHERE seq=? AND state IN ('pending','uncertain')`, seq).Scan(&pending); err != nil {
			return err
		}
	}
	if pending == 0 {
		seq, err = addSystemMessageIn(tx, session, UnreadChatNotice)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(`INSERT INTO ym_unread_chat(session,reply,message,resume) VALUES(?,'',?,?) ON CONFLICT(session) DO UPDATE SET message=excluded.message,resume=excluded.resume`, session, seq, resumed)
	if err != nil {
		return err
	}
	return tx.Commit()
}
