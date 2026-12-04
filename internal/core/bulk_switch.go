package core

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/project-kikkuli/yamnaya/internal/profile"
)

// SwitchScope picks the sessions a bulk switch moves; an empty field matches every session.
type SwitchScope struct {
	// Refs are sessions by id, prefix or ref, or goal and chief ids standing for everyone under them.
	Refs []string
	// From is a login id, label or account; every login of that account matches, on any host.
	From string
	Host string
	Goal string
}

// SwitchTarget is where a bulk switch moves sessions: Harness empty keeps each one's, Profile empty takes the login with the
// most quota left.
type SwitchTarget struct {
	Harness, Profile string
}

// PlannedSwitch is one session's move: the login on its own host it goes to, or Skip, why it stays.
type PlannedSwitch struct {
	Session          Live
	Harness, Profile string
	Skip             string
}

// Ref names the session for ym switch on whichever host runs it.
func (p PlannedSwitch) Ref() string {
	return sessionOn(p.Session.Remote, p.Session.Harness+":"+profile.ID(p.Session.Profile)+"@"+p.Session.ID)
}

// label names the session in one short line.
func (p PlannedSwitch) label() string {
	s := p.Session
	label := s.Harness + " " + Short(s.Key())
	if t := []rune(strings.Join(strings.Fields(s.Title), " ")); len(t) > 0 {
		label += " (" + string(t[:min(len(t), 40)]) + ")"
	}
	return label + " on " + s.Location()
}

func (p PlannedSwitch) String() string {
	if p.Skip != "" {
		return fmt.Sprintf("%s: stays, %s", p.label(), p.Skip)
	}
	return fmt.Sprintf("%s: %s/%s -> %s/%s", p.label(), p.Session.Harness, profile.ID(p.Session.Profile), p.Harness, p.Profile)
}

// NodeSessions is the node's manager session and agents, and those of every node below it.
func NodeSessions(n Node) []Live {
	var out []Live
	if n.Live != nil {
		out = append(out, *n.Live)
	}
	out = append(out, n.Agents...)
	for _, c := range n.Children {
		out = append(out, NodeSessions(c)...)
	}
	return out
}

// SelectForSwitch is every live session the scope matches, once each.
func (c *Core) SelectForSwitch(b Board, sc SwitchScope) ([]Live, error) {
	pool := b.Sessions
	if len(sc.Refs) > 0 {
		pool = nil
		for _, ref := range sc.Refs {
			ss, err := refSessions(b, ref)
			if err != nil {
				return nil, err
			}
			pool = append(pool, ss...)
		}
	}
	if sc.Goal != "" {
		n, ok := b.Node(sc.Goal)
		if !ok {
			return nil, fmt.Errorf("no goal or chief %q", sc.Goal)
		}
		under := map[string]bool{}
		for _, s := range NodeSessions(n) {
			under[sessionOn(s.Remote, s.Key())] = true
		}
		pool = slices.DeleteFunc(slices.Clone(pool), func(s Live) bool { return !under[sessionOn(s.Remote, s.Key())] })
	}
	accounts, ids := loginsNamed(b, sc.From)
	if sc.From != "" && len(accounts)+len(ids) == 0 {
		return nil, fmt.Errorf("no login or account %q on any host", sc.From)
	}
	seen := map[string]bool{}
	var out []Live
	for _, s := range pool {
		k := sessionOn(s.Remote, s.Key())
		if s.ID == "" || seen[k] || sc.Host != "" && !onHost(s, sc.Host, c.SelfName()) {
			continue
		}
		if sc.From != "" && !accounts[s.Harness+" "+s.Account] && !ids[s.Harness+" "+profile.ID(s.Profile)] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	return out, nil
}

func refSessions(b Board, ref string) ([]Live, error) {
	if n, ok := b.Node(ref); ok {
		return NodeSessions(n), nil
	}
	var exact, prefix []Live
	for _, s := range b.Sessions {
		keys := []string{s.ID, s.Key(), s.Ref(), s.ExactRef()}
		for _, k := range keys {
			if ref == k || s.Remote != "" && ref == RemoteKey(s.Remote, k) {
				exact = append(exact, s)
				break
			}
		}
		if strings.HasPrefix(s.ID, ref) {
			prefix = append(prefix, s)
		}
	}
	if len(exact) > 0 {
		return exact, nil
	}
	if len(prefix) == 1 {
		return prefix, nil
	}
	if len(prefix) > 1 {
		return nil, fmt.Errorf("%w %q: %d sessions start with it", ErrAmbiguous, ref, len(prefix))
	}
	return nil, fmt.Errorf("no live session, goal or chief %q", ref)
}

// onHost matches a host by its name or any part of it; local or this host's own name is this host.
func onHost(s Live, host, self string) bool {
	if s.Remote == "" {
		return host == "local" || host == self
	}
	return strings.Contains(s.Remote, host)
}

// loginsNamed is the harness and account, and harness and id, of every login on any host that name is the id, label or
// account of; a claude/ or codex/ prefix limits it to that harness.
func loginsNamed(b Board, name string) (accounts, ids map[string]bool) {
	accounts, ids = map[string]bool{}, map[string]bool{}
	if name == "" {
		return
	}
	only := ""
	if h, rest, ok := strings.Cut(name, "/"); ok && (h == "claude" || h == "codex") {
		only, name = h, rest
	}
	for _, p := range allLogins(b) {
		if only != "" && p.Harness != only {
			continue
		}
		if p.ID == name || p.Label == name || p.Account == name || p.Account == only+"/"+name {
			ids[p.Harness+" "+p.ID] = true
			if p.Account != "" {
				accounts[p.Harness+" "+p.Account] = true
			}
		}
	}
	return
}

func allLogins(b Board) []LoginProfile {
	ps := slices.Clone(b.Profiles)
	for _, r := range b.Remotes {
		for _, p := range r.Profiles {
			p.Host = r.Host
			ps = append(ps, p)
		}
	}
	return ps
}

func hostLogins(b Board, host string) []LoginProfile {
	if host == "" {
		return b.Profiles
	}
	for _, r := range b.Remotes {
		if r.Host == host {
			return r.Profiles
		}
	}
	return nil
}

// PlanSwitch is where each session goes. A named login moves every session to its account's login on the session's host; no
// login moves each to the account, other than its own, with the most quota left that its host has a login for.
func (c *Core) PlanSwitch(b Board, ss []Live, t SwitchTarget) []PlannedSwitch {
	ranked := rankAccounts(b)
	var out []PlannedSwitch
	for _, s := range ss {
		p := PlannedSwitch{Session: s, Harness: cmp.Or(t.Harness, s.Harness)}
		here := hostLogins(b, s.Remote)
		if t.Profile != "" {
			accounts, ids := loginsNamed(b, t.Profile)
			if t.Harness == "" {
				p.Harness = namedHarness(accounts, ids, s.Harness)
			}
			for _, l := range here {
				if l.Harness == p.Harness && (l.ID == t.Profile || accounts[l.Harness+" "+l.Account]) {
					p.Profile = l.ID
					if l.ID == t.Profile {
						break
					}
				}
			}
			if p.Profile == "" {
				p.Skip = fmt.Sprintf("no %s login %s on %s", p.Harness, t.Profile, s.Location())
			}
		} else {
			for _, a := range ranked[p.Harness] {
				if p.Harness == s.Harness && a == s.Account {
					continue
				}
				if i := slices.IndexFunc(here, func(l LoginProfile) bool { return l.Harness == p.Harness && l.Account == a }); i >= 0 {
					p.Profile = here[i].ID
					break
				}
			}
			if p.Profile == "" {
				p.Skip = fmt.Sprintf("no other %s login with quota left on %s", p.Harness, s.Location())
			}
		}
		if p.Skip == "" && p.Harness == s.Harness && sameLogin(here, s, p.Profile) {
			p.Profile, p.Skip = "", "already on that account"
		}
		out = append(out, p)
	}
	return out
}

// namedHarness is own when the named login is one of its, else the harness it is a login of.
func namedHarness(accounts, ids map[string]bool, own string) string {
	other := own
	for k := range ids {
		h, _, _ := strings.Cut(k, " ")
		if h == own {
			return own
		}
		other = h
	}
	for k := range accounts {
		if h, _, _ := strings.Cut(k, " "); h == own {
			return own
		}
	}
	return other
}

func sameLogin(here []LoginProfile, s Live, id string) bool {
	if profile.ID(s.Profile) == id {
		return true
	}
	i := slices.IndexFunc(here, func(l LoginProfile) bool { return l.Harness == s.Harness && l.ID == id })
	return i >= 0 && s.Account != "" && here[i].Account == s.Account
}

// rankAccounts orders each harness's accounts by quota left, as ym limits shows it, by their fullest open window; one never
// measured counts as unused. Accounts at a limit are left out.
func rankAccounts(b Board) map[string][]string {
	limits := slices.Clone(b.Fleet.Limits)
	for _, r := range b.Remotes {
		if r.Usage != nil {
			limits = append(limits, r.Usage.Limits...)
		}
	}
	used := map[string]float64{}
	for _, l := range limits {
		if l.Account == "" || !l.ResetsAt.IsZero() && l.ResetsAt.Before(b.At) {
			continue
		}
		k := l.Harness + " " + l.Account
		used[k] = max(used[k], l.Used)
	}
	type acct struct {
		harness, account string
		used             float64
	}
	var as []acct
	seen := map[string]bool{}
	for _, p := range allLogins(b) {
		k := p.Harness + " " + p.Account
		if p.Account == "" || seen[k] {
			continue
		}
		seen[k] = true
		if used[k] >= 100 {
			continue
		}
		as = append(as, acct{p.Harness, p.Account, used[k]})
	}
	sort.SliceStable(as, func(i, j int) bool { return as[i].used < as[j].used })
	out := map[string][]string{}
	for _, a := range as {
		out[a.harness] = append(out[a.harness], a.account)
	}
	return out
}

// ProfileSwitcher moves one session to a login, as ym switch --profile does, on whichever host holds it.
type ProfileSwitcher interface {
	QueueProfileSwitchTo(ref, harness, id, reason string) (SwitchOutcome, error)
}

// RunSwitches applies the plan, one host at a time per host and hosts at once, and says each session's outcome in plan order.
func RunSwitches(sw ProfileSwitcher, plan []PlannedSwitch, reason string) (lines []string, failed int) {
	lines = make([]string, len(plan))
	byHost := map[string][]int{}
	for i, p := range plan {
		if p.Skip != "" {
			lines[i] = p.String()
			continue
		}
		byHost[p.Session.Remote] = append(byHost[p.Session.Remote], i)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, idx := range byHost {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, i := range idx {
				p := plan[i]
				out, err := sw.QueueProfileSwitchTo(p.Ref(), p.Harness, p.Profile, reason)
				line := fmt.Sprintf("%s -> %s/%s: ", p.label(), p.Harness, p.Profile)
				switch {
				case err != nil:
					line += "failed: " + err.Error()
				case out.Queued:
					line += "queued for its turn end: " + out.Message
				default:
					line += out.Message
				}
				mu.Lock()
				lines[i] = line
				if err != nil {
					failed++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return lines, failed
}
