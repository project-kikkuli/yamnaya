package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// Remotes reports what other hosts' ym boards show and carries ym commands to those hosts.
type Remotes interface {
	// Hosts names the remembered hosts without reading any of them.
	Hosts() []string
	// Boards is the last board each remembered host reported, in host order; it never waits on a host longer than the remote's own wait.
	Boards() []RemoteBoard
	// Run runs ym args on host and returns what it printed.
	Run(host string, args ...string) (string, error)
	// Attach is the command that runs ym args on host in the caller's terminal.
	Attach(host string, args ...string) *exec.Cmd
}

// RemoteBoard is one host's board as ym last read it over ssh.
type RemoteBoard struct {
	PendingLaunches []PendingLaunch
	Linear          LinearSnapshot
	Profiles        []LoginProfile
	Usage           *Fleet
	// UsageOnly marks limits and spend a host relayed here: a host ym cannot read, whose reports join the topline and nothing else.
	UsageOnly bool
	Host      string
	// At is when the host last answered; zero while the first read is still running.
	At          time.Time
	ItemsAt     time.Time
	Err         error
	Sessions    []Live
	Items       []Item
	ItemParents map[string]string
	// Closed are its items answered or dismissed lately, with their history.
	Closed   []Item
	Launched []Launched
	Dormant  []Dormant
	Waiting  []RemoteWaiting
	// Self is what the host calls itself; Managers, Goals and ManagerSessions are its goal tree, Standing how each of its managers
	// and chiefs stands by its own reading.
	Self string
	// Machine is the host's identity, which outlasts its names; empty from a host on an older ym.
	Machine          string
	Managers         []Manager
	Goals            []Goal
	VerifierSessions map[string]VerifierSession
	ManagerSessions  map[string]string
	Standing         map[string]string
	// Feeds are its goals' news for the owner.
	Feeds map[string]Feed
	// Fresh is each of its managers' and chiefs' latest brief and whether it is behind, by its own reading.
	Steers map[string]Steer
	Fresh  map[string]Freshness
	// Swollen are its processes holding a large share of its memory.
	Swollen []Swollen
	// Missions and GoalStats are its missions' stats by project key and its goals' and chiefs' by manager id, as it computed them.
	Missions  map[string]Stats
	GoalStats map[string]Stats
	// Stale marks a board ym kept from an earlier read; At says when that host last answered.
	Stale bool
	// FailingSince is when reads of the host started failing, zero while the last read answered.
	FailingSince time.Time
	// Slow marks a host whose read is taking longer than an answering host takes, though it has not timed out.
	Slow bool
}

// RemoteWaiting is a session on another host whose last reply asks the owner.
type RemoteWaiting struct {
	Session, Line, Reply string
}

// State is how the host stands for display: its session count, "checking", or why it cannot be reached.
func (r RemoteBoard) State() string { return r.StateAt(time.Now()) }

// SnapshotLate is how old a host's board may get before the board says its ym serve has fallen behind; that serve writes one
// every few seconds.
const SnapshotLate = 2 * time.Minute

// Late reports whether the host answers with a board its ym serve took longer than SnapshotLate before now.
func (r RemoteBoard) Late(now time.Time) bool {
	return r.Err == nil && !r.Stale && !r.At.IsZero() && now.Sub(r.At) > SnapshotLate
}

func (r RemoteBoard) rowsBehind(now time.Time) (time.Duration, bool) {
	at := r.At
	if r.ItemsAt.After(at) {
		at = r.ItemsAt
	}
	age := now.Sub(at)
	return age, !at.IsZero() && age > SnapshotLate
}

// StateAt is State as of now: how long a failing host has gone without an answer and when it last gave a good one, or how
// old an answering host's board is once its ym serve falls behind.
func (r RemoteBoard) StateAt(now time.Time) string {
	switch {
	case r.Err != nil && !r.At.IsZero() && !r.FailingSince.IsZero():
		return fmt.Sprintf("no answer for %s (last good %s): %s", Span(now.Sub(r.FailingSince)), r.At.Local().Format(time.Kitchen), r.Err.Error())
	case r.Err != nil && !r.At.IsZero():
		return fmt.Sprintf("no answer (last good %s): %s", r.At.Local().Format(time.Kitchen), r.Err.Error())
	case r.Err != nil:
		return "unreachable: " + r.Err.Error()
	case r.At.IsZero():
		return "checking"
	case r.Slow:
		return fmt.Sprintf("slow (last answer %s ago)", Span(now.Sub(r.At)))
	case r.Stale:
		return fmt.Sprintf("checking, last answered %s", r.At.Local().Format(time.Kitchen))
	case r.Late(now):
		return fmt.Sprintf("%d sessions, board %s old: its ym serve is behind", len(r.Sessions), Span(now.Sub(r.At)))
	}
	return fmt.Sprintf("%d sessions", len(r.Sessions))
}

// RemoteKey names ref on host, so keys another host numbers on its own never meet this host's.
func RemoteKey(host, ref string) string { return host + "/" + ref }

func sessionOn(host, session string) string {
	if host != "" {
		return RemoteKey(host, session)
	}
	return session
}

func (b Board) Verifier(s Live) (VerifierSession, bool) {
	v, ok := b.VerifierSessions[sessionOn(s.Remote, s.Key())]
	return v, ok
}

// ParseStatus is the Status s names, Unknown when it names none.
func ParseStatus(s string) Status {
	for st := Unknown; st <= Onboarding; st++ {
		if st.String() == s {
			return st
		}
	}
	return Unknown
}

// shownRemotes are the other hosts' boards when this board shows them, the only time their managers join its org.
func (c *Core) shownRemotes() []RemoteBoard {
	if !c.ShowRemotes {
		return nil
	}
	return c.remoteBoards()
}

func (c *Core) remoteBoards() []RemoteBoard {
	var boards []RemoteBoard
	if c.Remotes != nil {
		boards = c.Remotes.Boards()
	}
	if c.Store == nil {
		return boards
	}
	snapshots, _ := c.itemBoards()
	for _, snap := range snapshots {
		found := false
		for i := range boards {
			if boards[i].Host != snap.Host {
				continue
			}
			found = true
			if !snap.At.Before(boards[i].At) {
				boards[i].Items, boards[i].Closed = snap.Items, snap.Closed
				boards[i].ItemsAt = snap.At
				boards[i].ItemParents = snap.ItemParents
			}
			break
		}
		if !found {
			boards = append(boards, c.Store.withRelayedRows(snap, c.now()))
		}
	}
	return boards
}

// RemoteRef splits a host-qualified key into its host and the ref that host knows it by, reading no host.
func (c *Core) RemoteRef(ref string) (host, rest string, ok bool) {
	var hosts []string
	if c.Remotes != nil {
		hosts = c.Remotes.Hosts()
	}
	for _, h := range append(hosts, c.peerHosts()...) {
		if after, found := strings.CutPrefix(strings.TrimPrefix(ref, "launch:"), h+"/"); found {
			return h, after, true
		}
	}
	return "", "", false
}

// RemoteSession is RemoteRef, else the host whose live session ref names by id or prefix; only that fallback reads the hosts.
func (c *Core) RemoteSession(ref string) (host, rest string, ok bool) {
	if host, rest, ok := c.RemoteRef(ref); ok {
		return host, rest, true
	}
	if s, err := c.remoteFind(ref); err == nil {
		return s.Remote, s.ID, true
	}
	return "", "", false
}

// ErrUnreachable is a host ssh could not reach, as against a ym command that failed there.
var ErrUnreachable = errors.New("host unreachable")

// HostHealth is Remotes that know, without reading a host, that it stopped answering.
type HostHealth interface {
	// Silent is why host did not answer its latest read, nil while it answers or before the first read ends.
	Silent(host string) error
}

// Reacher is Remotes that can check a host answers without running ym there.
type Reacher interface {
	Reach(host string) error
}

// Reach checks host answers now, failing at once when ym's latest read of it went unanswered.
func (c *Core) Reach(host string) error {
	if err := c.Silent(host); err != nil {
		return err
	}
	if r, ok := c.Remotes.(Reacher); ok {
		return r.Reach(host)
	}
	return nil
}

// Silent is why host did not answer ym's latest read of it, wrapping ErrUnreachable; nil when it answered or ym cannot tell.
func (c *Core) Silent(host string) error {
	if h, ok := c.Remotes.(HostHealth); ok {
		return h.Silent(host)
	}
	return nil
}

// RunRemote runs ym args on host.
func (c *Core) RunRemote(host string, args ...string) (string, error) {
	if c.Remotes == nil || !slices.Contains(c.Remotes.Hosts(), host) {
		return "", fmt.Errorf("%s: no remote hosts are wired", host)
	}
	return c.Remotes.Run(host, args...)
}

// RunOrRelay runs ym args on host now, or, when host cannot be reached now or is reached only through the host that carries this
// one's relays, queues them for ym serve to carry there.
func (c *Core) RunOrRelay(host string, args ...string) (string, error) {
	return c.runOrRelay(host, relayYM{Args: args})
}

// runDirect runs y on host over ssh with the name it carries. A host on an older ym refuses the flag that carries it, so it hears the
// command again without; a relay carries the name in its JSON, which such a host ignores.
func (c *Core) runDirect(host string, y relayYM) (string, error) {
	if y.ByName == "" {
		return c.Remotes.Run(host, y.Args...)
	}
	out, err := c.Remotes.Run(host, append(slices.Clone(y.Args), "--by-name", y.ByName)...)
	if err != nil && strings.Contains(err.Error(), "unknown flag: --by-name") {
		return c.Remotes.Run(host, y.Args...)
	}
	return out, err
}

// runOrRelay is RunOrRelay for the command y names, keeping who asked for it with a relay.
func (c *Core) runOrRelay(host string, y relayYM) (string, error) {
	args := y.Args
	if c.Remotes != nil && slices.Contains(c.Remotes.Hosts(), host) {
		if c.Silent(host) == nil {
			out, err := c.runDirect(host, y)
			if !errors.Is(err, ErrUnreachable) {
				return out, err
			}
		}
	} else if !slices.Contains(c.peerHosts(), host) {
		return "", fmt.Errorf("%s: ym has not reached that host: %w", host, ErrNotFound)
	}
	queued := fmt.Sprintf("queued for %s; ym serve carries it there when it next reaches %s", host, host)
	if args[0] == "kill" || len(args) > 1 && args[0] == "goal" && args[1] == "close" {
		pending, err := c.Store.PendingRelays()
		if err != nil {
			return "", err
		}
		for _, r := range pending {
			var y relayYM
			if r.Origin == "" && r.Dest == host && r.Kind == RelayYM && json.Unmarshal([]byte(r.Body), &y) == nil && slices.Equal(y.Args, args) {
				return queued, nil
			}
		}
	}
	if y.Requester == "" && c.Requester != nil {
		y.Requester = c.Requester()
	}
	if err := c.Relay(host, RelayYM, y); err != nil {
		return "", err
	}
	return queued, nil
}

// remoteHost is the host a host-qualified id names when ym reaches that host directly or through relays.
func (c *Core) remoteHost(ref string) (host, rest string, ok bool) {
	host, rest, ok = SplitRemote(ref)
	if !ok {
		return "", ref, false
	}
	if c.Remotes != nil && slices.Contains(c.Remotes.Hosts(), host) || slices.Contains(c.peerHosts(), host) {
		return host, rest, true
	}
	return "", ref, false
}

// mergeRemoteOrg adds every remote host's managers, chiefs and goals to o under host-qualified ids, so chiefs and their reports
// meet in one tree across hosts, and returns how each remote one stands by its own host's reading.
func (c *Core) mergeRemoteOrg(o *Org, boards []RemoteBoard, feeds map[string]Feed) map[string]string {
	self := c.SelfName()
	q := func(host, ref string) string { return qualifyFrom(self, host, ref) }
	standing := map[string]string{}
	for _, r := range boards {
		for _, m := range r.Managers {
			m.ID, m.ParentID, m.GoalID, m.Host = q(r.Host, m.ID), q(r.Host, m.ParentID), q(r.Host, m.GoalID), r.Host
			o.Managers[m.ID] = m
			if !m.Retired {
				o.order = append(o.order, m.ID)
			}
		}
		for session, id := range r.ManagerSessions {
			o.Sessions[sessionOn(r.Host, session)] = q(r.Host, id)
		}
		for _, g := range r.Goals {
			g.ID, g.ManagerID, g.Host = q(r.Host, g.ID), q(r.Host, g.ManagerID), r.Host
			o.Goals[g.ID] = g
		}
		for id, st := range r.Standing {
			standing[q(r.Host, id)] = st
		}
		for id, f := range r.Feeds {
			if feeds != nil {
				feeds[q(r.Host, id)] = f
			}
		}
	}
	return standing
}

// qualifyFrom is ref, as host names it, as this host, self, names it.
func qualifyFrom(self, host, ref string) string {
	if ref == "" {
		return ""
	}
	if h, rest, ok := SplitRemote(ref); ok {
		if h == self {
			return rest
		}
		return ref
	}
	return RemoteKey(host, ref)
}

// remoteFind is the live session on another host that ref names.
func (c *Core) remoteFind(ref string) (Live, error) {
	var sessions []Live
	var ids []string
	for _, r := range c.remoteBoards() {
		for _, s := range r.Sessions {
			s.Remote = r.Host
			sessions = append(sessions, s)
			ids = append(ids, s.ID)
		}
	}
	id, err := SessionRef(ref, ids)
	if err != nil {
		return Live{}, err
	}
	var found Live
	for _, s := range sessions {
		if s.ID == id {
			if found.ID != "" && found.Remote != s.Remote {
				return Live{}, fmt.Errorf("%w %q on %s and %s; qualify it with a host", ErrAmbiguous, ref, found.Remote, s.Remote)
			}
			found = s
		}
	}
	return found, nil
}

// remoteItem runs an item command on the host id belongs to and returns that host's item; ok is false for a local id.
func (c *Core) remoteItem(id string, args ...string) (Item, Delivery, bool, error) {
	host, rest, ok := c.RemoteRef(id)
	if !ok {
		return Item{}, Queued, false, nil
	}
	it, err := c.FindItem("", id)
	if err != nil {
		it = Item{ID: id, Host: host}
	}

	out, err := c.RunOrRelay(host, append([]string{"item", args[0], rest}, args[1:]...)...)
	if err != nil {
		return it, Queued, true, err
	}
	d := Queued
	for i := Typed; i <= Held; i++ {
		if strings.Contains(out, i.String()) {
			d = i
		}
	}
	return it, d, true, nil
}

// addRemotes puts every remote host's sessions, items and launches on the board beside this host's own.
func (b *Board) addRemotes(boards []RemoteBoard, parents map[string]string, items *[]Item, dormant *[]Dormant) {
	b.Remotes = boards
	for _, r := range boards {
		for _, s := range r.Sessions {
			s.Remote = r.Host
			if s.Project != "" && s.Project != s.Key() {
				parents[sessionOn(r.Host, s.Key())] = sessionOn(r.Host, s.Project)
			}
			b.Sessions = append(b.Sessions, s)
		}
		*items = append(*items, r.Items...)
		for _, d := range r.Dormant {
			d.Remote = r.Host
			*dormant = append(*dormant, d)
		}
		b.Launched = append(b.Launched, r.Launched...)
	}
}

// remoteWaiting lists the waiting sessions remote hosts reported, pointing into b's sessions.
func (b *Board) remoteWaiting() []Need {
	var out []Need
	for _, r := range b.Remotes {
		for _, w := range r.Waiting {
			for i := range b.Sessions {
				if s := &b.Sessions[i]; s.Remote == r.Host && s.Key() == w.Session {
					out = append(out, Need{Session: s, Project: s.Project, Reply: w.Reply, Line: w.Line})
				}
			}
		}
	}
	return out
}
