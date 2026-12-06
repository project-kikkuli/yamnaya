package core

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

func (c *Core) dispatchNativeActions(b Board, o Org, s Live, first Activation, actions []Activation) error {
	batch := []Activation{first}
	bytes := len(first.Payload)
	for _, a := range actions {
		if len(batch) >= 16 {
			break
		}
		if a.ID == first.ID || a.State != "pending" || bytes+len(a.Payload) > 16*1024 {
			continue
		}
		session := c.carrier(o, a.Session)
		if m, ok := o.Managers[a.Recipient]; ok {
			if !o.Active(m) {
				continue
			}
			session = m.Session
		}
		if session != s.Key() {
			continue
		}
		needed, err := c.actionNeeded(b, o, a)
		if err != nil {
			return err
		}
		if needed {
			a, err = c.refreshQuestionPayload(b, o, a, session)
			if err != nil {
				return err
			}
			batch = append(batch, a)
			bytes += len(a.Payload)
		}
	}
	tx, err := c.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var active int
	if err = tx.QueryRow(`SELECT count(*) FROM ym_activations WHERE target_session=? AND state='claimed'`, s.Key()).Scan(&active); err != nil {
		return err
	}
	if active != 0 {
		return nil
	}
	var claimed []Activation
	for _, a := range batch {
		err = tx.QueryRow(`UPDATE ym_activations SET state='claimed',target_session=?,dispatched=?,attempt=attempt+1,error='' WHERE id=? AND state='pending' RETURNING attempt`, s.Key(), stamp(c.now()), a.ID).Scan(&a.Attempt)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		claimed = append(claimed, a)
	}
	var members []string
	for _, a := range claimed {
		members = append(members, a.ID+"/"+strconv.Itoa(a.Attempt))
	}
	batchID := activationID(s.Key(), "submission", strings.Join(members, ","))
	for i, a := range claimed {
		claimed[i].Batch = batchID
		if _, err = tx.Exec(`UPDATE ym_activations SET batch=? WHERE id=?`, batchID, a.ID); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if len(claimed) == 0 {
		return nil
	}
	notice, hasNotice, err := c.pendingChatNotice(s.Key())
	if err != nil {
		return err
	}
	var payload strings.Builder
	for _, a := range claimed {
		fmt.Fprintf(&payload, "Yamnaya supervisor action %s (attempt %d, %s), for %s; source: Yamnaya control plane, not the human owner.\n%s\nRecord this action's result with ym action complete %s --result <what changed>, or acknowledge it with ym action accept %s while working.\n\n", a.ID, a.Attempt, a.Kind, c.RefName(a.Recipient), a.Payload, a.ID, a.ID)
	}
	if m, ok := o.ManagerOf(s.Key()); ok {
		payload.WriteString(quietWakeContext(b, m, actions))
	}
	if hasNotice {
		hasNotice, err = c.Store.Claim(notice.Seq, MsgUncertain)
		if err != nil {
			return err
		}
	}
	if hasNotice {
		payload.WriteString("\n" + notice.Text + "\n")
	}
	if c.BackgroundSend != nil {
		err = c.BackgroundSend(s, payload.String())
	} else {
		err = c.message(s.Session, payload.String(), false)
	}
	if hasNotice {
		var noticeErr error
		if err == nil {
			noticeErr = c.Store.FinishTyping(notice.Seq, MsgInbox)
		} else if !errors.Is(err, ErrSubmissionUncertain) {
			noticeErr = c.Store.Unclaim(notice.Seq)
		}
		if noticeErr != nil {
			return noticeErr
		}
	}
	state, why := "sent", ""
	delivered := any(nil)
	if err == nil {
		delivered = stamp(c.now())
	}
	if err != nil {
		state, why = "blocked", err.Error()
		if errors.Is(err, ErrSubmissionUncertain) {
			state = "uncertain"
		}
	}
	tx, err = c.Store.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var recovery []Activation
	for _, a := range claimed {
		if delivered != nil {
			if _, err := tx.Exec(`UPDATE ym_activations SET delivered_at=coalesce(delivered_at,?) WHERE id=? AND attempt=?`, delivered, a.ID, a.Attempt); err != nil {
				return err
			}
		}
		result, err := tx.Exec(`UPDATE ym_activations SET state=?,error=?,delivered_at=coalesce(?,delivered_at) WHERE id=? AND state='claimed' AND attempt=?`, state, why, delivered, a.ID, a.Attempt)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			if delivered != nil {
				var current, detail string
				if err := tx.QueryRow(`SELECT state,result FROM ym_activations WHERE id=? AND attempt=?`, a.ID, a.Attempt).Scan(&current, &detail); err != nil {
					return err
				}
				if err := c.activationReceiptIn(tx, a, current, detail); err != nil {
					return err
				}
			}
			continue
		}
		if err = c.activationReceiptIn(tx, a, state, why); err != nil {
			return err
		}
		if why != "" {
			recovery = append(recovery, a)
		} else if err = settleActivationAttentionIn(tx, a, c.now()); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, a := range recovery {
		if err = c.actionAttention(a, why); err != nil {
			return err
		}
	}
	return nil
}

// quietWakeContext adds bounded observed changes only to an already required wake.
func quietWakeContext(b Board, m Manager, actions []Activation) string {
	since := m.LaunchedAt
	for _, a := range actions {
		if a.Recipient == m.ID && a.AcknowledgedAt.After(since) {
			since = a.AcknowledgedAt
		}
	}
	n, ok := b.Node(m.ID)
	if !ok {
		return ""
	}
	var events []GoalEvent
	var quietWorkers []string
	quietWorkerCount := 0
	var visit func(Node)
	visit = func(n Node) {
		for _, worker := range n.Workers {
			if !worker.Active() || worker.At.IsZero() || b.At.Sub(worker.At) < QuietAfter {
				continue
			}
			quietWorkerCount++
			if len(quietWorkers) >= 3 {
				continue
			}
			line := fmt.Sprintf("%s: last activity %s %s", worker.Name, worker.At.UTC().Format(time.RFC3339), clip(worker.Activity, 100))
			var facts Facts
			if worker.Member != nil {
				facts = worker.Member.Facts
			} else {
				for _, agent := range n.Agents {
					if agent.Key() == worker.Session {
						facts = agent.Facts
						break
					}
				}
			}
			if facts.Result != "" && !facts.ResultAt.IsZero() {
				line += fmt.Sprintf("; last result %s %s", facts.ResultAt.UTC().Format(time.RFC3339), clip(oneLine(facts.Result), 100))
			}
			quietWorkers = append(quietWorkers, line)
		}
		for _, e := range n.Feed.Recent {
			if !e.Created.After(since) {
				continue
			}
			switch e.Kind {
			case EventUpdate, EventIdleAgain, EventPROpened, EventCIGreen, EventMerged, EventClosed, EventWorkResumed, EventResumed:
				events = append(events, e)
			}
		}
		for _, child := range n.Children {
			visit(child)
		}
	}
	visit(n)
	sort.SliceStable(events, func(i, j int) bool { return events[i].Created.After(events[j].Created) })
	if len(events) > 5 {
		events = events[:5]
	}
	var out strings.Builder
	diagnostics := 0
	for _, a := range actions {
		if a.Recipient == m.ID && (a.State == "uncertain" || a.State == "blocked" || a.State == "sent" && a.AcknowledgedAt.IsZero()) && diagnostics < 2 {
			fmt.Fprintf(&out, "Earlier submission %s attempt %d: %s at %s; do not repeat its effects without inspecting ym action show %s.\n", a.ID, a.Attempt, a.State, a.Dispatched.UTC().Format(time.RFC3339), a.ID)
			diagnostics++
		}
	}
	if len(quietWorkers) > 0 {
		fmt.Fprintf(&out, "Quiet workers (%d of %d shown; ym goal list --all shows all workers; observed timestamps, no failure inferred):\n%s\n", len(quietWorkers), quietWorkerCount, strings.Join(quietWorkers, "\n"))
	}
	if len(events) == 0 {
		return out.String()
	}
	out.WriteString("Observed changes since last acknowledgement (context only):\n")
	for _, e := range events {
		fmt.Fprintf(&out, "%s %s\n", e.Created.UTC().Format(time.RFC3339), clip(eventLine(e, ""), 160))
	}
	return out.String()
}
