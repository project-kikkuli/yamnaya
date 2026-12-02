package core

import (
	"fmt"
	"strings"
)

const loginCmdPrefix = "ym profiles login "

// loginOf is the session's harness login, as harness/profile, and the command that signs it back in.
func loginOf(s Session) (login, cmd string) {
	id := s.Profile
	if id == "" {
		id = "default"
	}
	return s.Harness + "/" + id, loginCmdPrefix + s.Harness + " " + id
}

// signedOut is whether the session's login is known to be signed out now.
func (c *Core) signedOut(s Live) bool {
	if c.SignedOut == nil || s.Remote != "" {
		return false
	}
	out, known := c.SignedOut(s.Harness, s.Profile)
	return known && out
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

// noticeSignedOut keeps one open owner chore per signed-out login a local session runs on, with the command that signs it in and a
// notification when filed, and closes it once the login's status says it is signed in.
func (c *Core) noticeSignedOut(b Board, o Org) error {
	if c.SignedOut == nil {
		return nil
	}
	open, err := c.Store.Items(ItemFilter{Sessions: []string{"ym"}, States: []string{ItemOpen, ItemSnoozed}})
	if err != nil {
		return err
	}
	filed := map[string]bool{}
	for _, it := range open {
		if it.Kind != KindChore || len(it.Evidence) == 0 || !strings.HasPrefix(it.Evidence[0], loginCmdPrefix) {
			continue
		}
		harness, id, _ := strings.Cut(strings.TrimPrefix(it.Evidence[0], loginCmdPrefix), " ")
		if out, known := c.SignedOut(harness, id); known && !out {
			if _, err := c.Store.Transition(it.Key(), ItemDismissed, harness+"/"+id+" is signed in again, so ym closed this chore"); err != nil {
				return err
			}
			continue
		}
		filed[it.Evidence[0]] = true
	}
	for _, s := range b.Sessions {
		if !c.signedOut(s) {
			continue
		}
		login, cmd := loginOf(s.Session)
		if filed[cmd] {
			continue
		}
		filed[cmd] = true
		it := Item{Kind: KindChore, DoLine: clip("Sign in "+login, MaxDoLine), Recipient: Owner, Session: "ym", CreatedAt: c.now(), Evidence: []string{cmd},
			Question: fmt.Sprintf("Login %s is signed out: %s can do nothing until it is signed in.", login, signedOutWho(o, s)),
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
