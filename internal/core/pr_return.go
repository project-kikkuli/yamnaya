package core

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

func (s PRStatus) ConflictForOwner(now time.Time) bool {
	return s.State == "OPEN" && now.Sub(s.Fetched) < prMergeFresh && s.Merge.Mergeable == "CONFLICTING" && s.OwnedPR()
}

type PROwner struct {
	Session string
	Host    string
	Harness string
	Manager string
	Name    string
}

func (s *Store) savePROwner(url string, owner PROwner) error {
	_, err := s.db.Exec(`INSERT INTO ym_pr_owners(url,session,host,harness,manager,name) VALUES(?,?,?,?,?,?) ON CONFLICT(url) DO UPDATE SET manager=CASE WHEN excluded.manager<>'' THEN excluded.manager ELSE manager END`, url, owner.Session, owner.Host, owner.Harness, owner.Manager, owner.Name)
	return err
}

func (s *Store) prOwner(url string) (PROwner, error) {
	var p PROwner
	err := s.db.QueryRow(`SELECT session,host,harness,manager,name FROM ym_pr_owners WHERE url=?`, url).Scan(&p.Session, &p.Host, &p.Harness, &p.Manager, &p.Name)
	if err == sql.ErrNoRows {
		err = nil
	}
	return p, err
}

func (n Need) PullRequest() *PR {
	if n.PR != nil {
		return n.PR
	}
	if n.HeldPR != nil {
		return n.HeldPR
	}
	if n.Review != nil {
		if prs := PRsIn(n.Review.URL); len(prs) == 1 {
			return &prs[0]
		}
	}
	return nil
}

func (n Need) Conflicting() bool {
	p := n.PullRequest()
	return p != nil && p.Status != nil && p.Status.State == "OPEN" && p.Status.Merge.Mergeable == "CONFLICTING"
}

func (c *Core) attachPROwners(b *Board, statuses map[string]PRStatus, managers map[string]string) error {
	rows, err := c.Store.db.Query(`SELECT payload,goal FROM ym_goal_events WHERE kind=? ORDER BY seq`, EventPROpened)
	if err != nil {
		return err
	}
	var historical []struct {
		url   string
		owner PROwner
	}
	for rows.Next() {
		var payload, goal string
		if err = rows.Scan(&payload, &goal); err != nil {
			rows.Close()
			return err
		}
		rest, ok := strings.CutPrefix(payload, "agent ")
		if !ok {
			continue
		}
		ref, _, _ := strings.Cut(rest, " ")
		owner := PROwner{Manager: b.Org.Goals[goal].ManagerID}
		if host, id, ok := c.remoteHost(ref); ok && len(id) >= 32 {
			owner.Host, owner.Session = host, id
		} else if len(ref) >= 32 && !strings.Contains(ref, "/") {
			owner.Session = ref
		}
		if owner.Session == "" {
			continue
		}
		for _, pr := range PRsIn(payload) {
			historical = append(historical, struct {
				url   string
				owner PROwner
			}{pr.URL, owner})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, h := range historical {
		if err = c.Store.savePROwner(h.url, h.owner); err != nil {
			return err
		}
	}

	for _, s := range b.Sessions {
		m, _ := b.Org.Managed(sessionOn(s.Remote, s.Key()), b.parents)
		for _, p := range s.AllPRs() {
			st, ok := statuses[p.URL]
			place := s.prPlaces()[p.URL]
			if !ok || !st.OwnedPR() || !pushedPR(place.Facts, p, st) {
				continue
			}
			if err := c.Store.savePROwner(p.URL, PROwner{Session: s.Key(), Host: s.Remote, Harness: s.Harness, Manager: m.ID, Name: s.Title}); err != nil {
				return err
			}
		}
	}
	for _, rows := range [][]Need{b.Needs, b.Later} {
		for i := range rows {
			n := &rows[i]
			p := n.PullRequest()
			if p == nil {
				continue
			}
			if st, ok := statuses[p.URL]; ok {
				p.Status = &st
				if n.Review != nil {
					n.HeldPR = p
				}
			}
			owner, err := c.Store.prOwner(p.URL)
			if err != nil {
				return err
			}
			if owner.Manager == "" {
				owner.Manager = managers[p.URL]
			}
			if owner.Session != "" || owner.Manager != "" {
				n.PROwner = &owner
				n.Manager = owner.Manager
			}
		}
	}
	return nil
}

func (c *Core) ReturnPR(b Board, n Need, text string) (string, error) {
	p := n.PullRequest()
	if p == nil {
		return "", fmt.Errorf("no pull request selected")
	}
	owner := n.PROwner
	if owner == nil {
		return "", fmt.Errorf("no recorded agent or goal owns %s", p.URL)
	}
	if strings.TrimSpace(text) == "" {
		text = "Resolve the merge conflicts, rerun the required checks, and return this PR for review when it is ready."
	}
	text = p.URL + "\n" + text
	key := sessionOn(owner.Host, owner.Session)
	if owner.Session != "" {
		if s, ok := b.Session(key); ok && c.Launches != nil {
			return c.Launches.Send(s, text)
		}
	}
	if owner.Manager != "" {
		text += "\nThe original agent is no longer running. Resume it or assign a replacement with the PR context and complete this work."
		if host, id, remote := c.remoteHost(owner.Manager); remote {
			if m, ok := b.Org.Managers[owner.Manager]; ok {
				if g, ok := b.Org.Goals[m.GoalID]; ok && g.Ended() {
					if _, err := c.RunOrRelay(host, "revive", id); err != nil {
						return "", err
					}
				}
			}
			out, err := c.Steer(b, []string{owner.Manager}, false, true, text)
			return strings.Join(out, "; "), err
		}
		o, err := c.LoadOrg()
		if err != nil {
			return "", err
		}
		m, ok := o.Managers[owner.Manager]
		if !ok {
			return "", fmt.Errorf("recorded goal manager %s no longer exists", owner.Manager)
		}
		if g, ok := o.Goals[m.GoalID]; ok && g.Ended() {
			m, err = c.ReopenGoal(m.ID)
			if err != nil {
				return "", err
			}
			o, err = c.LoadOrg()
			if err != nil {
				return "", err
			}
		}
		if err = c.tell(b, m.Session, text, true); err != nil {
			return "", err
		}
		if _, running := b.Session(m.Session); !running {
			m = c.relaunch(b, o, m)
			if m.LastError != "" {
				return "", fmt.Errorf("%s: %s", m.Shown(), m.LastError)
			}
		}
		return "PR returned to " + m.Shown(), nil
	}
	if owner.Host != "" {
		return c.RunOrRelay(owner.Host, "send", owner.Session, text)
	}
	if c.Launches == nil {
		return "", fmt.Errorf("cannot resume %s: launches unavailable", Short(owner.Session))
	}
	out, err := c.Launches.Revive(owner.Session)
	if err != nil {
		return "", err
	}
	if err = c.tell(b, owner.Session, text, true); err != nil {
		return "", err
	}
	return out + "; PR feedback queued for " + Short(owner.Session), nil
}
