// Package core holds sessions, projects, items and phases, and the operations on them.
// Harness and Host adapters plug in through the interfaces below.
package core

import (
	"errors"
	"strconv"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/drift"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

type Status int

const (
	Unknown Status = iota
	Busy
	Waiting
	Idle
	Done
	// Moved is a session whose conversation continues under another id, such as a Claude session sent to the background.
	Moved
	// Onboarding is a session held on its harness's first-run setup screens, such as Claude Code's theme picker and security notes.
	Onboarding
)

func (s Status) String() string {
	return [...]string{"unknown", "busy", "waiting", "idle", "done", "moved", "onboarding"}[s]
}

// Prompt is a harness dialog waiting for the owner, such as a tool permission.
type Prompt struct {
	Tool   string
	Detail string
	From   string
}

func (p Prompt) String() string {
	s := p.Tool
	if p.Detail != "" {
		s += ": " + p.Detail
	}
	if p.From != "" {
		s += " (" + p.From + ")"
	}
	return s
}

// Action is one tool call rendered short, such as "Bash: gh pr create".
type Action struct {
	Tool   string
	Detail string
	At     time.Time
}

func (a Action) String() string {
	if a.Detail == "" {
		return a.Tool
	}
	return a.Tool + ": " + a.Detail
}

// PR is a pull request a session opened, with the last status ym fetched for it.
type PR struct {
	URL    string
	Repo   string
	Number int
	Status *PRStatus
}

// Facts are what a transcript shows about its agent, read without the agent's help.
type Facts struct {
	Task   string
	Ask    string
	Doing  Action
	Result string
	// ResultAt is when the agent wrote Result.
	ResultAt time.Time
	// Asked is the latest reply since the owner's last prompt that asks the owner something and every reply after it, "" when none.
	Asked  string
	Model  string
	Tools  map[string]int
	Files  []string
	Trail  []Action
	PRs    []PR
	Pushes []PRBranch
	// Drift are the ways the agent is going nowhere now, read from its transcript and where it writes.
	Drift []drift.Sign
	// Context is the tokens the latest main-thread reply read in, cache reads and writes included; ContextAt is when it came.
	Context   int64
	ContextAt time.Time
}

// Sized records a reply that read tokens of context at at; a reply that read none, such as a harness's own, leaves it.
func (f *Facts) Sized(tokens int64, at time.Time) {
	if tokens > 0 {
		f.Context, f.ContextAt = tokens, at
	}
}

// Member is a subagent or teammate running inside a session.
type Member struct {
	ID          string
	Name        string
	Type        string
	Description string
	Teammate    bool
	Status      Status
	// Cut reports that the agent ended mid-turn: killed, or failed before it answered.
	Cut  bool
	Last time.Time
	// Brief is the full instruction the agent started from.
	Brief    string
	Worktree string
	// Branch is checked out in Worktree; Ahead counts its commits past the default branch.
	Branch string
	Ahead  int
	// RepoKey is the git common dir of Worktree's repository; Default its default branch.
	RepoKey string
	Default string
	Facts
}

// Session is one harness process. ID is "" when the adapter could not tell.
type Session struct {
	Profile      string
	ProfileLabel string
	Account      string
	ConfigRoot   string
	Harness      string
	ID           string
	// Parent is the session that spawned this one, when the harness records it.
	Parent string
	PID    int
	TTY    string
	Cwd    string
	// Repo names the repository; RepoKey is its git common dir, shared by all its worktrees; RepoID is its identity across
	// clones and hosts, origin's host/owner/name or else RepoKey.
	Repo     string
	RepoKey  string
	RepoID   string
	Worktree string
	Branch   string
	// Default is the repository's default branch, "" when unknown.
	Default string
	// Ahead counts Branch's commits past the default branch.
	Ahead      int
	Title      string
	Status     Status
	WaitingFor string
	Since      time.Time
	// QuotaAt is when a usage limit ended the session's turn, zero once a later turn starts.
	QuotaAt time.Time
	// SignedOutAt is when the harness answered that the session's login is signed out, zero once a later turn starts.
	SignedOutAt time.Time
	// Successor is the session this one continued in, set when Status is Moved.
	Successor string
	Crew      []Member
	Prompt    *Prompt
	Facts
	// Background is a job the harness runs detached, on a terminal no host shows; only its inbox reaches it.
	Background bool
	// CheckScreen asks core to look for a prompt on screen because the harness files cannot show one.
	CheckScreen bool
}

// Key identifies the session's conversation, falling back to its process.
func (s Session) Key() string {
	if s.ID != "" {
		return s.ID
	}
	return "pid:" + strconv.Itoa(s.PID)
}

// Harness reads one agent CLI's own files. Every method fails soft: a field it cannot read stays zero.
type Harness interface {
	Name() string
	// Owns reports whether p runs a session of this harness.
	Owns(p proc.Proc) bool
	// Discover reads the sessions run by the given owned processes, all attached to a terminal.
	Discover(procs []proc.Proc) []Session
	// SessionID maps an owned process to its session id.
	SessionID(p proc.Proc) string
	// Resume is the command that reopens a session.
	Resume(id string) []string
	// ParsePrompt finds a live permission dialog on a terminal screen.
	ParsePrompt(screen string) (Prompt, bool)
	// Composer reads the input box the agent takes a message in; ok is false when the screen does not show it.
	Composer(screen string) (text string, ok bool)
}

// Onboarder is a harness whose first-run setup screens hide its input box until the owner finishes them.
type Onboarder interface {
	// Onboarding is the setup step the screen shows; ok is false when it shows none.
	Onboarding(screen string) (step string, ok bool)
}

// Waiter is a harness whose own files say when a process waits on a dialog, even one drawn past the screen's edge.
type Waiter interface {
	Waiting(pid int) bool
}

// IdleComposer is a harness that can read the input box only when no turn is still working.
type IdleComposer interface {
	IdleComposer(screen string) (string, bool)
}

// Continuer is a harness whose conversations can continue under a new session id.
type Continuer interface {
	// Successor is the session id continues in, "" when it has not moved; a non-empty near, a running session, limits the look to sessions stored beside it.
	Successor(id, near string) string
}

// Messenger is a harness that hands text straight to a running session's own inbox, busy or idle.
type Messenger interface {
	// Message vouches for text as the owner's own words only when owner is set; it returns nil once the session's inbox took text,
	// and ErrPendingApproval when the session holds it for the owner.
	Message(s Session, text string, owner bool) error
}

// ErrPendingApproval means the session has the message but shows it to the owner before its agent reads it.
var ErrPendingApproval = errors.New("held in the session for the owner's approval")

// Handle points at one terminal inside a host.
type Handle struct {
	Host  string
	ID    string
	Label string
}

// Host is a terminal program that can show a session.
type Host interface {
	Name() string
	// Locate finds the terminal on tty; err means the host could not say, never that the terminal is not there.
	Locate(tty string) (Handle, bool, error)
	// Focus brings the terminal forward. When another terminal shows this one, Focus returns that terminal's tty.
	Focus(h Handle) (outer string, err error)
	// Paste pastes text as one bracketed paste, without pressing Enter.
	Paste(h Handle, text string) error
	Enter(h Handle) error
	Screen(h Handle) (string, error)
}

// Owned is a host ym runs itself, whose sessions are ym's and never another terminal's.
type Owned interface {
	Ours() bool
}

// Watching is a host whose panes change only with the processes on terminals, so it rereads them after stamp changes.
type Watching interface {
	Terminals(stamp uint64)
}

// ScanCache keeps what an adapter learned from a file and how far it read, across ym runs.
type ScanCache interface {
	LoadScan(path string) (offset int64, data []byte, ok bool)
	SaveScan(path string, offset int64, data []byte) error
}

// ScanSaveEvery spaces an adapter's saves of one file's scan: each rewrites the whole scan, and a live transcript grows every
// few seconds. A save skipped leaves the last saved offset and scan, which still agree, so a later run only reads more.
const ScanSaveEvery = time.Minute

var ErrNotFound = errors.New("not found")

// ErrFinal marks a refusal no later attempt changes, such as answering an item that was answered already.
var ErrFinal = errors.New("final")

// ErrGone is a kill whose target already ended, which leaves nothing for a retry to do.
var ErrGone = errors.New("already ended")

// ErrRunning is a relaunch refused because the session's agent still runs in its pane.
var ErrRunning = errors.New("its agent still runs")

type finalError struct{ error }

func (e finalError) Is(target error) bool { return target == ErrFinal }
func (e finalError) Unwrap() error        { return e.error }

// Final marks err as a refusal that trying again cannot change.
func Final(err error) error {
	if err == nil {
		return nil
	}
	return finalError{err}
}
