package core

import "fmt"

// Escalate hands an open ask one step up, from the manager or chief holding it to the chief above; the owner only when none is.
func (c *Core) Escalate(ref string) (Item, error) { return c.escalate(ref, false) }

// EscalateToOwner hands an open ask straight to the owner, for the owner's own escalation.
func (c *Core) EscalateToOwner(ref string) (Item, error) { return c.escalate(ref, true) }

func (c *Core) escalate(ref string, owner bool) (Item, error) {
	args := []string{"escalate"}
	if owner {
		args = append(args, "--owner")
	}
	if it, _, remote, err := c.remoteItem(ref, args...); remote {
		return it, err
	}
	original, err := c.Store.Item(ref)
	if err != nil {
		return original, err
	}
	o, err := c.LoadOrg()
	if err != nil {
		return original, err
	}
	tx, err := c.Store.db.Begin()
	if err != nil {
		return Item{}, err
	}
	defer tx.Rollback()
	it, err := scanItem(tx.QueryRow(`SELECT `+itemCols+` FROM ym_items WHERE seq = ?`, original.Seq))
	if err != nil {
		return it, err
	}
	if it.State != ItemOpen {
		return it, fmt.Errorf("item %s is %s; only an open ask can be escalated", it.ID, it.State)
	}
	up := Owner
	if m, ok := o.Managers[it.Recipient]; ok && !owner {
		up = o.Above(m.ParentID)
	}
	if up == Owner {
		if err := ready(it); err != nil {
			return it, fmt.Errorf("prepare %s with ym item prepare before escalating: %w", it.Key(), err)
		}
		if it.Recipient == Owner {
			return it, nil
		}
	}
	if _, err := tx.Exec(`UPDATE ym_items SET recipient = ?, preparer = '' WHERE seq = ?`, up, it.Seq); err != nil {
		return it, err
	}
	to := "owner"
	if up != Owner {
		to = c.RefName(up)
	}
	if err := addEvent(tx, it.Key(), ItemOpen, ItemOpen, "escalated to "+to+" from "+c.RefName(it.Recipient)); err != nil {
		return it, err
	}
	if err := tx.Commit(); err != nil {
		return it, err
	}
	escalated, err := c.Store.Item(it.Key())
	if err != nil || up == Owner {
		return escalated, err
	}
	b, err := c.Board()
	if err != nil {
		return escalated, err
	}
	return escalated, c.askManager(b, o, escalated)
}
