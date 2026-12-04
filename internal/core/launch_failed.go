package core

import "fmt"

// LaunchFailed files an item for the owner saying the board did not start what (a session, goal or chief) for ask, and why.
func (c *Core) LaunchFailed(what, ask string, cause error) (Item, error) {
	b, _ := c.Board()
	it := Item{Kind: KindChore, Session: "ym", CreatedAt: c.now(), DoLine: clip("Restart "+what, MaxDoLine),
		Question: fmt.Sprintf("the board did not start the %s %q: %s", what, clip(oneLine(ask), lineMax), oneLine(cause.Error())),
		Rec:      "deal with the refusal, then start it again from the board"}
	it.Scope = c.ScopeOf(b, it.Session)
	return c.Store.addItem(it)
}
