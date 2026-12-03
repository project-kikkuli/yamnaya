package core

import (
	"slices"
	"time"
)

// LiveState is the observed session state without inferring failure from elapsed time.
func (c *Core) LiveState(s Live, now time.Time) string { return liveState(s, now, c.Woke) }

// EventsSince counts the meaningful events on the node's goals newer than t; more is set when a goal's carried events all are, so
// older ones may be uncounted.
func (n Node) EventsSince(t time.Time) (count int, more bool) {
	newer := 0
	for _, e := range n.Feed.Recent {
		if e.Created.After(t) {
			newer++
			if slices.Contains(briefKinds, e.Kind) {
				count++
			}
		}
	}
	more = newer > 0 && newer == len(n.Feed.Recent) && len(n.Feed.Recent) >= feedRecent
	for _, ch := range n.Children {
		c, m := ch.EventsSince(t)
		count += c
		more = more || m
	}
	return count, more
}
