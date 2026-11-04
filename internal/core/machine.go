package core

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/proc"
	"github.com/project-kikkuli/yamnaya/internal/slot"
)

// Machine is how this host's shared slots and processors stand.
type Machine struct {
	PendingLaunches []PendingLaunch
	Slots           slot.Status
	Load            float64
	// Holders and Waiters are the slot claims, each placed with the session and goal it runs for.
	Holders, Waiters []SlotUse
	// Hogs are the sessions, or programs outside any session, using the most processor time, read only while Overloaded.
	Hogs []Hog
	// Swollen are the processes holding more than SwollenShare of the machine's memory, largest first.
	Swollen []Swollen
}

// SwollenShare is the share of the machine's memory one process may hold before ym flags it: past it, a few more like it starve
// every session on the host.
const SwollenShare = 0.25

// Swollen is a process holding a large share of the machine's memory, with the session and goal it runs under.
type Swollen struct {
	PID                 int
	Command             string
	Bytes               float64
	Share               float64
	Elapsed             time.Duration
	Session, Goal, Name string
}

// Line is "memory: script pid 41 holds 26 GiB, 41% of RAM, for 51m, under csv-export w1".
func (s Swollen) Line() string {
	line := fmt.Sprintf("memory: %s pid %d holds %.0f GiB, %.0f%% of RAM, for %s", s.Command, s.PID, s.Bytes/(1<<30), s.Share*100, Span(s.Elapsed))
	if who := who(s.Goal, s.Name, ""); who != "" {
		line += ", under " + who
	}
	return line
}

// SlotUse is a slot claim and the session and goal it runs for; Session is "" when no session runs it.
type SlotUse struct {
	slot.Claim
	Session, Goal, Name string
}

// Hog is a session, or a program outside any session, and the cores it uses, in percent of one.
type Hog struct {
	Session, Goal, Name string
	CPU                 float64
}

// Overloaded reports whether the machine runs well past its cores: a load average above one and a half per core.
func (m Machine) Overloaded() bool { return m.Slots.Cores > 0 && m.Load > 1.5*float64(m.Slots.Cores) }

// Who names what a use runs for: its goal and session name, else its working directory.
func (u SlotUse) Who() string {
	dir := ""
	if u.Cwd != "" {
		dir = filepath.Base(u.Cwd)
	}
	return who(u.Goal, u.Name, dir)
}

// Who names what a hog is: its goal and session name, else its program.
func (h Hog) Who() string { return who(h.Goal, h.Name, h.Name) }

func who(goal, name, fallback string) string {
	switch {
	case goal != "" && name != "":
		return goal + " " + name
	case goal != "":
		return goal
	case name != "":
		return name
	}
	return fallback
}

// cpuCache keeps the last processor reading, since ps costs a tenth of a second.
type cpuCache struct {
	mu  sync.Mutex
	at  time.Time
	cpu map[int]float64
}

const cpuTTL = 15 * time.Second

func (c *cpuCache) read(now time.Time, read func() (map[int]float64, error)) map[int]float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cpu == nil || now.Sub(c.at) >= cpuTTL {
		if cpu, err := read(); err == nil {
			c.cpu, c.at = cpu, now
		}
	}
	return c.cpu
}

// machine reads the slots and load and places each claim, and each heavy process when overloaded, with its session and goal.
func (c *Core) machine(b *Board, procs []proc.Proc) {
	if c.Slots == nil {
		return
	}
	pool, err := c.Slots()
	if err != nil {
		return
	}
	st, err := pool.Status()
	if err != nil {
		return
	}
	m := Machine{Slots: st, PendingLaunches: b.PendingLaunches}
	m.Load, _ = slot.Load()
	if c.Loads != nil {
		m.Load = c.Loads()
	}
	place := placer(*b, procs)
	for _, cl := range st.Holders {
		m.Holders = append(m.Holders, place.use(cl))
	}
	for _, cl := range st.Waiters {
		m.Waiters = append(m.Waiters, place.use(cl))
	}
	if m.Overloaded() && c.CPU != nil {
		m.Hogs = place.hogs(c.cpu.read(b.At, c.CPU))
	}
	if c.Mem != nil && st.Memory > 0 {
		m.Swollen = place.swollen(c.mem.read(b.At, c.Mem), float64(st.Memory))
	}
	b.Machine = m
	c.markSlots(b)
}

// slotSeen remembers when each session last held or waited for a slot, so its next tool call has time to follow the slot's end.
type slotSeen struct {
	mu sync.Mutex
	at map[string]time.Time
}

// markSlots flags every session holding or waiting for a slot or lane.
func (c *Core) markSlots(b *Board) {
	c.slotted.mu.Lock()
	defer c.slotted.mu.Unlock()
	if c.slotted.at == nil {
		c.slotted.at = map[string]time.Time{}
	}
	used := map[string]bool{}
	for _, u := range append(slices.Clone(b.Machine.Holders), b.Machine.Waiters...) {
		if u.Session != "" {
			used[u.Session] = true
			c.slotted.at[u.Session] = b.At
		}
	}
	mark := func(ls []Live) {
		for i := range ls {
			ls[i].Slot, ls[i].SlotAt = used[ls[i].Key()], c.slotted.at[ls[i].Key()]
		}
	}
	mark(b.Sessions)
	for i := range b.Projects {
		mark(b.Projects[i].Sessions)
	}
}

type places struct {
	table   proc.Table
	byPID   map[int]string
	session map[string]bool
	named   map[string][2]string
}

func placer(b Board, procs []proc.Proc) places {
	p := places{table: proc.Index(procs), byPID: map[int]string{}, session: map[string]bool{}, named: map[string][2]string{}}
	for _, s := range b.Sessions {
		p.session[s.Key()] = true
		if s.PID > 0 && s.Remote == "" {
			p.byPID[s.PID] = s.Key()
		}
		name := s.Title
		if name == "" {
			name = Short(s.Key())
		}
		p.named[s.Key()] = [2]string{"", name}
	}
	var walk func(Node)
	walk = func(n Node) {
		goal := n.Manager.Shown()
		if n.Goal != nil {
			goal = n.Goal.Shown()
		}
		if n.Live != nil {
			p.named[n.Live.Key()] = [2]string{goal, ""}
		}
		for _, w := range n.Workers {
			if w.Member == nil {
				p.named[w.Session] = [2]string{goal, w.Name}
			}
		}
		for _, ch := range n.Children {
			walk(ch)
		}
	}
	for _, n := range b.Tree {
		walk(n)
	}
	return p
}

// sessionOf is the session pid runs under, "" when none.
func (p places) sessionOf(pid int) string {
	if k, ok := p.byPID[pid]; ok {
		return k
	}
	for _, a := range p.table.Ancestors(pid) {
		if k, ok := p.byPID[a.PID]; ok {
			return k
		}
	}
	return ""
}

func (p places) use(cl slot.Claim) SlotUse {
	u := SlotUse{Claim: cl, Session: p.sessionOf(cl.PID)}
	if u.Session == "" && p.session[cl.Session] {
		u.Session = cl.Session
	}
	if u.Session != "" {
		n := p.named[u.Session]
		u.Goal, u.Name = n[0], n[1]
	}
	return u
}

// swollen are the processes holding more than SwollenShare of total memory, largest first.
func (p places) swollen(mem map[int]float64, total float64) []Swollen {
	var out []Swollen
	for pid, bytes := range mem {
		if bytes <= SwollenShare*total {
			continue
		}
		s := Swollen{PID: pid, Bytes: bytes, Share: bytes / total, Session: p.sessionOf(pid)}
		if pr, ok := p.table[pid]; ok {
			s.Command, s.Elapsed = pr.Command(), pr.Elapsed
		}
		if s.Session != "" {
			n := p.named[s.Session]
			s.Goal, s.Name = n[0], n[1]
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bytes > out[j].Bytes })
	return out
}

// hogs sums processor use by session, or by program outside any session, and keeps the three heaviest above half a core.
func (p places) hogs(cpu map[int]float64) []Hog {
	sum := map[string]*Hog{}
	for pid, pct := range cpu {
		if pct <= 0 {
			continue
		}
		key := p.sessionOf(pid)
		h := Hog{Session: key}
		if key != "" {
			n := p.named[key]
			h.Goal, h.Name = n[0], n[1]
		} else if pr, ok := p.table[pid]; ok {
			h.Name = pr.Command()
			key = "prog:" + h.Name
		} else {
			continue
		}
		if sum[key] == nil {
			sum[key] = &h
		}
		sum[key].CPU += pct
	}
	var out []Hog
	for _, h := range sum {
		if h.CPU >= 50 {
			out = append(out, *h)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CPU > out[j].CPU })
	return out[:min(3, len(out))]
}

// Summary is one line on the slots and load: "slots 2/4 held, 1 waiting · load 11.4 on 12 cores".
func (m Machine) Summary() string {
	s := fmt.Sprintf("slots %d/%d held", len(m.Holders), m.Slots.Capacity)
	if len(m.Waiters) > 0 {
		s += fmt.Sprintf(", %d waiting", len(m.Waiters))
	}
	return s + fmt.Sprintf(" · load %.1f on %d cores", m.Load, m.Slots.Cores)
}

// Overload names the load and the top consumers, "" when the machine is not overloaded.
func (m Machine) Overload() string {
	if !m.Overloaded() {
		return ""
	}
	s := fmt.Sprintf("overloaded: load %.0f on %d cores", m.Load, m.Slots.Cores)
	var top []string
	for _, h := range m.Hogs {
		top = append(top, fmt.Sprintf("%s %.0f%%", h.Who(), h.CPU))
	}
	if len(top) > 0 {
		s += " · top: " + strings.Join(top, ", ")
	}
	return s
}

// Line is what the use runs, for whom and for how long: "csv-export tests  go test ./...  4m".
func (u SlotUse) Line(now time.Time) string {
	s := u.Claim.Line()
	if who := u.Who(); who != "" {
		s = who + "  " + s
	}
	if !u.Since.IsZero() {
		s += "  " + Span(now.Sub(u.Since))
	}
	return s
}

// Use is the slot session key holds or waits for, with waiting set when it waits.
func (m Machine) Use(key string) (u SlotUse, waiting, ok bool) {
	for _, h := range m.Holders {
		if h.Session == key {
			return h, false, true
		}
	}
	for _, w := range m.Waiters {
		if w.Session == key {
			return w, true, true
		}
	}
	return SlotUse{}, false, false
}
