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
	Session     string
	Host        string
	Harness     string
	Manager     string
	Name        string
	ManagerName string
}

func (s *Store) savePROwner(url string, owner PROwner) error {
	_, err := s.db.Exec(`INSERT INTO ym_pr_owners(url,session,host,harness,manager,name) VALUES(?,?,?,?,?,?) ON CONFLICT(url) DO UPDATE SET manager=CASE WHEN excluded.manager<>'' THEN excluded.manager ELSE manager END, name=CASE WHEN name='' AND session=excluded.session AND host=excluded.host THEN excluded.name ELSE name END, harness=CASE WHEN harness='' AND session=excluded.session AND host=excluded.host THEN excluded.harness ELSE harness END`, url, owner.Session, owner.Host, owner.Harness, owner.Manager, owner.Name)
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
			if owner.Session == "" && owner.Manager != "" {
				m := b.Org.Managers[owner.Manager]
				var payload string
				err := c.Store.db.QueryRow(`SELECT payload FROM ym_goal_events WHERE kind=? AND key=?`, EventPROpened, m.GoalID+":pr:"+p.URL).Scan(&payload)
				if err != nil && err != sql.ErrNoRows {
					return err
				}
				if rest, ok := strings.CutPrefix(payload, "agent "); ok {
					ref, _, _ := strings.Cut(rest, " ")
					if host, id, ok := SplitRemote(ref); ok && len(id) >= 32 {
						resolved, err := c.Store.RouteHost(host)
						if err == nil {
							owner.Host, owner.Session = resolved, id
						}
					} else if len(ref) >= 32 && !strings.Contains(ref, "/") {
						owner.Session = ref
					}
					if owner.Session != "" {
						if err := c.Store.savePROwner(p.URL, owner); err != nil {
							return err
						}
					}
				}
			}
			if manager, ok := b.Org.Managers[owner.Manager]; ok {
				owner.ManagerName = manager.Shown()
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
	out, err := c.returnPR(b, n, text)
	if err != nil {
		return out, err
	}
	return out, c.Store.DismissQueue(n.Key())
}

func (c *Core) returnPR(b Board, n Need, text string) (string, error) {
	p := n.PullRequest()
	if p == nil {
		return "", fmt.Errorf("no pull request selected")
	}
	owner := n.PROwner
	if owner == nil {
		return "", fmt.Errorf("no recorded agent or goal owns %s", p.URL)
	}
	if strings.TrimSpace(text) == "" {
		text = "Resolve the merge conflicts, rerun the required checks, and return this PR for review when it is ready. Follow the goal and PR ownership instructions; coordinate with the goal manager before changing a shared or stacked base."
	}
	if !strings.HasPrefix(text, p.URL+"\n") {
		text = p.URL + "\n" + text
	}
	key := sessionOn(owner.Host, owner.Session)
	if owner.Session != "" {
		if s, ok := b.Session(key); ok && c.Launches != nil {
			return c.Launches.Send(s, text)
		}
	}
	if owner.Manager != "" {
		text += "\nThe original agent is no longer running. Resume it or assign a replacement with the PR context and complete this work."
		if host, _, remote := c.remoteHost(owner.Manager); remote {
			return c.RunOrRelay(host, "pr-return", p.URL, text)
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
			if g.State == GoalDone && !g.Archive() {
				err = c.Store.ResumeGoal(g.ID, fmt.Sprintf("pr-feedback:%s:%d", p.URL, c.now().UnixNano()), text, c.now())
			} else {
				m, err = c.ReopenGoal(m.ID)
			}
			if err != nil {
				return "", err
			}
			o, err = c.LoadOrg()
			if err != nil {
				return "", err
			}
		}
		if m.Session == "" {
			m = c.relaunch(b, o, m)
			if m.LastError != "" {
				return "", fmt.Errorf("%s: %s", m.Shown(), m.LastError)
			}
			if m.Session == "" {
				return "", fmt.Errorf("%s started without a session", m.Shown())
			}
			return c.Launches.Send(Live{Session: Session{ID: m.Session, Harness: m.Harness, Profile: m.Profile, Cwd: m.Directory}}, text)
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
		return c.RunOrRelay(owner.Host, "pr-return", p.URL, text)
	}

	session := c.Resolve(owner.Session)
	message, err := c.Store.AddMessage(session, text, MsgPending)
	if err != nil {
		return "", err
	}
	resumer, ok := c.Launches.(Resumer)
	if !ok {
		return "", fmt.Errorf("cannot resume %s with PR feedback: launcher does not support resuming", Short(session))
	}
	now, _, err := resumer.Resume(session, text, text)
	if err != nil {
		return "", err
	}
	if now == "" {
		return "", fmt.Errorf("resuming %s returned no session", Short(session))
	}
	if now != session {
		profile := ""
		for _, launch := range c.Launches.Launched() {
			if launch.Session == now {
				profile = launch.Profile
				break
			}
		}
		if err = c.Store.ContinueSession(session, now, owner.Harness, profile, ""); err != nil {
			return "", err
		}
	}
	if _, err = c.Store.Claim(message.Seq, MsgInbox); err != nil {
		return "", err
	}
	return "PR returned to resumed agent " + Short(now), nil
}

func (c *Core) PRFeedbackNeed(b Board, url string) (Need, error) {
	prs := PRsIn(url)
	if len(prs) != 1 || prs[0].URL != url {
		return Need{}, fmt.Errorf("invalid pull request URL")
	}
	statuses, err := c.Store.PRStatuses()
	if err != nil {
		return Need{}, err
	}
	tracked, err := c.Store.GoalPRs()
	if err != nil {
		return Need{}, err
	}
	managers := map[string]string{}
	for goal, urls := range tracked {
		for _, u := range urls {
			if g, ok := b.Org.Goals[goal]; ok {
				managers[u] = g.ManagerID
			}
		}
	}
	b.Needs = []Need{{PR: &prs[0]}}
	b.Later = nil
	if err = c.attachPROwners(&b, statuses, managers); err != nil {
		return Need{}, err
	}
	return b.Needs[0], nil
}
