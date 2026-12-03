package core

import (
	"encoding/json"
	"errors"
	"time"
)

// RelayStallAfter is how long a host may leave a relay untaken before ym calls it stalled. Delivery normally takes under 3 minutes,
// and every wait past 10 minutes in ym_relay's history lasted 32 minutes or more.
const RelayStallAfter = 15 * time.Minute

// relayStall is one outage of a host that stopped taking relays: since when, the owner's item about it, and the inboxes told.
type relayStall struct {
	Dest, Item string
	Since      time.Time
	Told       []string
}

func (s *Store) relayStalls() (map[string]relayStall, error) {
	rows, err := s.db.Query(`SELECT dest, since, item, told FROM ym_relay_stalls`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]relayStall{}
	for rows.Next() {
		var st relayStall
		var since int64
		var told string
		if err := rows.Scan(&st.Dest, &since, &st.Item, &told); err != nil {
			return nil, err
		}
		st.Since = time.Unix(0, since)
		if err := json.Unmarshal([]byte(told), &st.Told); err != nil {
			return nil, err
		}
		out[st.Dest] = st
	}
	return out, rows.Err()
}

// watchRelays retires legacy silence alerts; pending relays remain visible with their original timestamps.
func (c *Core) watchRelays(_ Board) error {
	stalls, err := c.Store.relayStalls()
	if err != nil {
		return err
	}
	var errs []error
	for dest, st := range stalls {
		if st.Item != "" {
			if _, err := c.Store.Transition(st.Item, ItemDismissed, "elapsed silence is shown as age, not an outage"); err != nil && !errors.Is(err, ErrFinal) {
				errs = append(errs, err)
				continue
			}
		}
		_, err := c.Store.db.Exec(`DELETE FROM ym_relay_stalls WHERE dest = ?`, dest)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
