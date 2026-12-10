package core

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

type PRBacklog struct {
	URL           string
	Title         string
	Status        PRStatus
	Owners        []string
	PreviousGoals []string
}

func (p PRBacklog) NextAction(now time.Time) string {
	s := p.Status
	switch {
	case s.Fetched.IsZero():
		return "refresh GitHub status"
	case s.Merge.Error != "", s.State != "OPEN":
		return "inspect GitHub status"
	case s.Merge.Mergeable == "CONFLICTING":
		return "resolve conflicts"
	case s.Failed > 0:
		return "fix failing checks"
	case s.Unresolved > 0, s.Review == "CHANGES_REQUESTED":
		return "address review findings"
	case s.Pending > 0:
		return "checks running"
	case s.Merge.Draft:
		return "finish draft"
	case s.Passed == 0:
		return "verify missing checks"
	case s.Merge.Mergeable != "MERGEABLE", s.Merge.MergeState != "CLEAN":
		return "inspect merge requirements"
	default:
		return "review readiness and merge decision"
	}
}

func (p PRBacklog) Summary(now time.Time) string {
	owner := "unassigned on this host"
	if len(p.Owners) > 0 {
		owner = strings.Join(p.Owners, ", ")
	}
	ci := p.Status.CI()
	if ci == "" {
		ci = "unknown"
	}
	observed := "never observed"
	if !p.Status.Fetched.IsZero() {
		observed = "observed " + p.Status.Fetched.UTC().Format(time.RFC3339)
		if now.Sub(p.Status.Fetched) > prMergeFresh {
			observed += " (stale; refresh before acting)"
		}
	}
	previous := ""
	if len(p.PreviousGoals) > 0 {
		previous = "; previous goals: " + strings.Join(p.PreviousGoals, ", ")
	}
	return fmt.Sprintf("%s; checks %s; owner: %s; %s%s", p.NextAction(now), ci, owner, observed, previous)
}

func (c *Core) PRBacklog() ([]PRBacklog, error) {
	org, err := c.LoadOrg()
	if err != nil {
		return nil, err
	}
	return c.prBacklog(org)
}

func (c *Core) prBacklog(org Org) ([]PRBacklog, error) {
	authored, err := c.Store.Authored()
	if err != nil {
		return nil, err
	}
	statuses, err := c.Store.PRStatuses()
	if err != nil {
		return nil, err
	}
	goals, err := c.Store.GoalPRs()
	if err != nil {
		return nil, err
	}
	return projectPRBacklog(authored, statuses, goals, org), nil
}

func projectPRBacklog(authored map[string]string, statuses map[string]PRStatus, links map[string][]string, org Org) []PRBacklog {
	var out []PRBacklog
	for url, title := range authored {
		s := statuses[url]
		if s.Closed() {
			continue
		}
		if s.Title != "" {
			title = s.Title
		}
		p := PRBacklog{URL: url, Title: title, Status: s}
		for id, urls := range links {
			for _, linked := range urls {
				if linked != url {
					continue
				}
				g, ok := org.Goals[id]
				if !ok {
					continue
				}
				name := g.Name
				if name == "" {
					name = g.Ask
				}
				m, exists := org.Managers[g.ManagerID]
				if !g.Ended() && exists && org.Active(m) {
					p.Owners = append(p.Owners, m.Shown())
				} else {
					p.PreviousGoals = append(p.PreviousGoals, name)
				}
				break
			}
		}
		sort.Strings(p.Owners)
		sort.Strings(p.PreviousGoals)
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URL < out[j].URL })
	return out
}
