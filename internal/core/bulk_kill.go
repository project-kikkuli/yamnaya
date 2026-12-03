package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

type KillSelectionPlan struct {
	Protocol        int
	Selections      []string
	LocalSelections []string
	Nodes           []string
	NodeTargets     map[string][]string
	SessionKeys     []string
	Sessions        []Live `json:"-"`
	Affected        []string
	Remotes         map[string]KillSelectionPlan
}

func KillSessionKey(s Live) string { return sessionOn(s.Remote, s.Key()) }

func (c *Core) PlanKillSelection(b Board, selections []string) (KillSelectionPlan, error) {
	p := KillSelectionPlan{Protocol: 1, NodeTargets: map[string][]string{}, Remotes: map[string]KillSelectionPlan{}}
	unique := map[string]bool{}
	remoteRefs := map[string][]string{}
	for _, ref := range selections {
		if !unique[ref] {
			unique[ref] = true
			p.Selections = append(p.Selections, ref)
		}
	}
	sort.Strings(p.Selections)
	if len(p.Selections) == 0 {
		return p, errors.New("select at least one goal or session")
	}
	for _, ref := range p.Selections {
		kind, id, ok := strings.Cut(ref, ":")
		if !ok || (kind != "node" && kind != "session") {
			return p, fmt.Errorf("unknown selection %q", ref)
		}
		host := ""
		if kind == "node" {
			n, found := b.Node(id)
			if !found {
				return p, fmt.Errorf("selected goal or chief left the board: %s", id)
			}
			host = n.Manager.Host
			if host != "" {
				local, ok := strings.CutPrefix(id, host+"/")
				if !ok {
					return p, errors.New("remote goal identity is not host-qualified")
				}
				id = local
			}
		}
		if kind == "session" {
			s, found := killSelectionSession(b, id)
			if !found {
				return p, fmt.Errorf("selected session left the board: %s", id)
			}
			if KillSessionKey(s) != id {
				return p, errors.New("select the session by its exact host-qualified identity")
			}
			host = s.Remote
			id = s.Key()
		}
		if host != "" {
			remoteRefs[host] = append(remoteRefs[host], kind+":"+id)
		} else {
			p.LocalSelections = append(p.LocalSelections, ref)
		}
	}
	covered := map[string]bool{}
	for _, ref := range p.LocalSelections {
		id, ok := strings.CutPrefix(ref, "node:")
		if !ok {
			continue
		}
		n, _ := b.Node(id)
		if n.Goal != nil && n.Goal.Ended() {
			return p, fmt.Errorf("%s already ended", n.Manager.Shown())
		}
		_, targets, err := c.KillTargets(killSelectionLocalBoard(b), id)
		if err != nil {
			return p, err
		}
		p.Nodes = append(p.Nodes, id)
		p.NodeTargets[id] = killSessionKeys(targets)
		sort.Strings(p.NodeTargets[id])
		p.Affected = append(p.Affected, n.Manager.Label()+" ["+id+"]")
		if n.Goal == nil {
			p.Affected = append(p.Affected, "  retires this chief alone; report goals continue")
		} else {
			p.Affected = append(p.Affected, "  cancels this goal's pending launches")
		}
		for _, s := range targets {
			key := KillSessionKey(s)
			if !covered[key] {
				covered[key] = true
				p.Sessions = append(p.Sessions, s)
			}
		}
	}
	for _, ref := range p.LocalSelections {
		if id, ok := strings.CutPrefix(ref, "session:"); ok {
			s, _ := killSelectionSession(b, id)
			key := KillSessionKey(s)
			if !covered[key] {
				covered[key] = true
				p.Sessions = append(p.Sessions, s)
			}
		}
	}
	sort.Slice(p.Sessions, func(i, j int) bool { return KillSessionKey(p.Sessions[i]) < KillSessionKey(p.Sessions[j]) })
	p.SessionKeys = killSessionKeys(p.Sessions)
	for _, s := range p.Sessions {
		p.Affected = append(p.Affected, s.Label()+" ["+KillSessionKey(s)+"]")
		for _, member := range s.Crew {
			if memberState(member) != "done" {
				p.Affected = append(p.Affected, "  subagent "+memberName(member)+" ["+member.ID+"] of "+KillSessionKey(s))
			}
		}
	}
	hosts := make([]string, 0, len(remoteRefs))
	for host := range remoteRefs {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	for _, host := range hosts {
		encoded, _ := json.Marshal(remoteRefs[host])
		out, err := c.RunRemote(host, "kill-selection", "plan", string(encoded))
		if err != nil {
			return p, fmt.Errorf("%s cannot preview bulk kill; update its ym if unsupported: %w", host, err)
		}
		var remote KillSelectionPlan
		if err := json.Unmarshal([]byte(out), &remote); err != nil || remote.Protocol != 1 || len(remote.Remotes) > 0 {
			return p, fmt.Errorf("%s returned an incompatible bulk kill plan; update its ym", host)
		}
		p.Remotes[host] = remote
		for _, line := range remote.Affected {
			p.Affected = append(p.Affected, "["+host+"] "+line)
		}
	}
	return p, nil
}

func killSelectionSession(b Board, key string) (Live, bool) {
	var found Live
	matches := 0
	for _, s := range b.Sessions {
		if KillSessionKey(s) == key {
			found = s
			matches++
		}
	}
	if matches != 0 {
		return found, matches == 1
	}
	for _, l := range b.Launched {
		if l.Session == key && l.Killed.IsZero() && l.Landed.IsZero() {
			found = Live{Session: Session{ID: l.Session, Harness: l.Harness, Title: l.Key}}
			matches++
		}
	}
	return found, matches == 1
}

func killSelectionLocalBoard(b Board) Board {
	var local []Live
	for _, s := range b.Sessions {
		if s.Remote == "" {
			local = append(local, s)
		}
	}
	b.Sessions = local
	b.index = nil
	return b
}

func sameKillSelection(a, b KillSelectionPlan) bool {
	if a.Protocol != b.Protocol || !slices.Equal(a.Selections, b.Selections) || !slices.Equal(a.Nodes, b.Nodes) || !slices.Equal(a.SessionKeys, b.SessionKeys) || !slices.Equal(a.Affected, b.Affected) || len(a.Remotes) != len(b.Remotes) {
		return false
	}
	for _, id := range a.Nodes {
		if !slices.Equal(a.NodeTargets[id], b.NodeTargets[id]) {
			return false
		}
	}
	for host, remote := range a.Remotes {
		other, ok := b.Remotes[host]
		if !ok || !sameKillSelection(remote, other) {
			return false
		}
	}
	return true
}

func (c *Core) ExecuteKillSelection(b Board, p KillSelectionPlan) (string, error) {
	current, err := c.PlanKillSelection(b, p.Selections)
	if err != nil {
		return "", err
	}
	if !sameKillSelection(current, p) {
		return "", errors.New("the selected work changed; review the affected list again before killing")
	}
	covered := map[string]bool{}
	var messages []string
	for _, id := range current.Nodes {
		message, err := c.killGoal(killSelectionLocalBoard(b), id, current.NodeTargets[id])
		if err != nil {
			return strings.Join(messages, "; "), err
		}
		messages = append(messages, message)
		for _, key := range current.NodeTargets[id] {
			covered[key] = true
		}
	}
	for _, s := range current.Sessions {
		if covered[KillSessionKey(s)] {
			continue
		}
		message, err := c.Kill(s)
		if err != nil {
			return strings.Join(messages, "; "), err
		}
		messages = append(messages, message)
	}
	hosts := make([]string, 0, len(current.Remotes))
	for host := range current.Remotes {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	for _, host := range hosts {
		encoded, _ := json.Marshal(current.Remotes[host])
		out, err := c.RunRemote(host, "kill-selection", "execute", string(encoded))
		if out != "" {
			messages = append(messages, "["+host+"] "+out)
		}
		if err != nil {
			return strings.Join(messages, "; "), fmt.Errorf("%s did not confirm bulk kill; no command queued: %w", host, err)
		}
	}
	return strings.Join(messages, "; "), nil
}

func (c *Core) WeighKillSelection(p KillSelectionPlan) Toll {
	toll := c.Weigh(p.Sessions)
	for host, remote := range p.Remotes {
		toll.Sessions += len(remote.SessionKeys)
		toll.Elsewhere = append(toll.Elsewhere, host)
	}
	sort.Strings(toll.Elsewhere)
	return toll
}

func killSessionKeys(ss []Live) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = KillSessionKey(s)
	}
	return out
}
