package core

import "fmt"

// loginOf is the session's harness login, as harness/profile, and the command that signs it back in.
func loginOf(s Session) (login, cmd string) {
	id := s.Profile
	if id == "" {
		id = "default"
	}
	return s.Harness + "/" + id, fmt.Sprintf("ym profiles login %s %s", s.Harness, id)
}

// signedOutWho names a signed-out session for the owner: the manager of its goal, or the session itself.
func signedOutWho(o Org, s Live) string {
	if m, ok := o.ManagerOf(s.Key()); ok {
		if g, ok := o.Goals[m.GoalID]; ok {
			return "the manager of " + g.Shown()
		}
		return m.Shown()
	}
	return "session " + Short(s.Key())
}

// noticeSignedOut gives the owner one chore per login a local session finds signed out, with the command that signs it in, and a
// notification, once per sign-out.
func (c *Core) noticeSignedOut(b Board, o Org) error {
	filed, err := c.Store.Items(ItemFilter{Sessions: []string{"ym"}})
	if err != nil {
		return err
	}
	done := map[string]bool{}
	for _, s := range b.Sessions {
		if s.Remote != "" || s.SignedOutAt.IsZero() {
			continue
		}
		login, cmd := loginOf(s.Session)
		do := clip("Sign in "+login, MaxDoLine)
		if done[do] {
			continue
		}
		done[do] = true
		known := false
		for _, it := range filed {
			known = known || it.DoLine == do && !it.CreatedAt.Before(s.SignedOutAt)
		}
		if known {
			continue
		}
		it := Item{Kind: KindChore, DoLine: do, Recipient: Owner, Session: "ym", CreatedAt: c.now(), Evidence: []string{cmd},
			Question: fmt.Sprintf("Login %s is signed out: %s shows a login prompt and can do nothing until it is signed in.", login, signedOutWho(o, s)),
			Rec:      "Run " + cmd + ", then message the session so it retries its turn."}
		it.Scope = c.ScopeOf(b, it.Session)
		if _, err := c.Store.addItem(it); err != nil {
			return err
		}
		if err := c.notify("ym: "+login+" signed out", it.Question+" "+it.Rec); err != nil {
			return err
		}
	}
	return nil
}
