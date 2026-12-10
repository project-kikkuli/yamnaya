package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/harness/agy"
	"github.com/project-kikkuli/yamnaya/internal/harness/claude"
	"github.com/project-kikkuli/yamnaya/internal/harness/codex"
	"github.com/project-kikkuli/yamnaya/internal/host/tmux"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/project-kikkuli/yamnaya/internal/nativefile"
	"github.com/project-kikkuli/yamnaya/internal/proc"
	"github.com/project-kikkuli/yamnaya/internal/profile"
	"github.com/project-kikkuli/yamnaya/internal/tui"
)

type launcher struct {
	rootOf     func(int, string) string
	resumeNote string
	operation  string
	// queuedTo makes a switch apply only while the login it names is still the one queued for the session.
	queuedTo string
	// anyway resumes onto a login whose recorded limit has not reset yet: the owner knows it reset early.
	anyway bool
	// statuses runs native status checks out of serve's passes; nil everywhere else, where someone is waiting on the answer.
	statuses *statusChecks
	// idleScreens is when each idle session's pane was last captured for a quota stop, nil to always capture.
	idleScreens *sync.Map
	// toHarness is the harness a switch moves to, the session's own when empty.
	toHarness string
	// ownerPort marks a switch the owner asked for, which crosses harnesses even while the session's own login has quota left.
	ownerPort      bool
	core           *core.Core
	bindAssignment func(string, string, string) error
	srv            *tmux.Host
	records        launch.Records
	conf           string
	// stamp is the file whose age throttles the board's background gc; empty never starts one.
	stamp  string
	squash *launch.Squash
	// repos caches the repositories with linked worktrees found under core.RepoRoots.
	repos string
	// landings is the JSON-lines log every landing appends to; empty logs nothing.
	landings string
	// removals is the log gc appends a line to for every worktree, branch and record it removes; empty logs nothing.
	removals string
	// everywhere lets gc sweep repositories its launch records did not make worktrees in; only the default state dir does.
	everywhere bool
}

// newLauncher is the launcher keeping its records, tmux config and logs in the state directory dir.
func newLauncher(dir string) (launcher, error) {
	l := launcher{srv: tmux.NewServer(), records: launch.Records{Dir: filepath.Join(dir, "launches")}, conf: filepath.Join(dir, "tmux.conf"),
		stamp: filepath.Join(dir, "gc.stamp"), repos: filepath.Join(dir, "repos.json"), landings: filepath.Join(dir, "landings.jsonl"),
		removals: filepath.Join(dir, "gc.log"), squash: &launch.Squash{Hub: launch.GH{}, Cache: filepath.Join(dir, "squash.json"), Now: time.Now}}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return l, err
	}
	l.everywhere, l.idleScreens = core.OwnerStateDir(dir), &sync.Map{}
	if !l.everywhere {
		l.records.Scope = func(rec launch.Record) bool {
			return (rec.Worktree.Path == "" || core.InRehearsal(dir, rec.Worktree.Path)) && (rec.Worktree.GitDir == "" || core.InRehearsal(dir, rec.Worktree.GitDir))
		}
	}
	conf := tmux.Conf()
	if old, err := os.ReadFile(l.conf); err == nil && string(old) == conf {
		return l, nil
	}
	if err := os.WriteFile(l.conf, []byte(conf), 0o644); err != nil {
		return l, err
	}
	return l, l.srv.Reload(l.conf)
}

// bin is the absolute path of a harness binary, so the ym server needs no PATH of its own.
func bin(harnessName string) (string, error) {
	name := map[string]string{claude.Name: claude.New().Bin, codex.Name: codex.New().Bin, agy.Name: agy.New("").Bin}[harnessName]
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s not found on PATH: %w", name, err)
	}
	if harnessName == codex.Name {
		return codex.Native(path), nil
	}
	return path, nil
}

func startArgv(rec launch.Record) ([]string, error) {
	if rec.ConfigRoot != "" {
		if err := recordProfile(rec).ValidateSubscription(rec.Worktree.Path); err != nil {
			return nil, err
		}
	}
	b, err := bin(rec.Harness)
	if err != nil {
		return nil, err
	}
	prompt := rec.Prompt + slotNote + "\n\n" + core.UnreadChatNotice
	model := envModel(rec.Harness)
	if rec.Harness == agy.Name {
		return managedAgyArgv(rec, b, prompt, model, false)
	}
	if rec.Harness == claude.Name {
		argv := claude.Argv(b, "--session-id", rec.Session)
		if model != "" {
			argv = append(argv, "--model", model)
		}
		if rec.Access != "" {
			argv = append(append(argv, accessArgs(rec)...), "--")
		}
		return managedClaudeArgv(rec, append(argv, prompt))
	}
	return managedCodexArgv(rec, b, "", prompt, model)
}

// envModel is the model the environment pins every session of harnessName to; rehearsals set it so their sessions run on a cheap model.
func envModel(harnessName string) string {
	return os.Getenv(map[string]string{claude.Name: "YAMNAYA_CLAUDE_MODEL", codex.Name: "YAMNAYA_CODEX_MODEL", agy.Name: "YAMNAYA_AGY_MODEL"}[harnessName])
}

// slotNote ends every prompt ym starts an agent on, so heavy work across all agents shares the machine's slots.
const slotNote = "\n\nRun every build, test run (even one package or one test), install, linter and long job as `ym slot -- <command> [args...]`: " +
	"it waits for one of the machine's shared slots and runs the command niced. `ym slot --status` shows who holds and waits for them."

// resumeArgv continues rec's conversation, with prompt as its next message unless it is empty.
func resumeArgv(rec launch.Record, prompt string) ([]string, error) {
	if prompt != "" {
		prompt += "\n\n" + core.UnreadChatNotice
	}
	if rec.ConfigRoot != "" {
		rec.Account = recordProfile(rec).Account
	}
	if rec.ConfigRoot != "" {
		if err := recordProfile(rec).ValidateSubscription(rec.Worktree.Path); err != nil {
			return nil, err
		}
	}
	b, err := bin(rec.Harness)
	if err != nil {
		return nil, err
	}
	if rec.Harness == agy.Name {
		model := rec.Model
		if model == "" {
			model = envModel(rec.Harness)
		}
		return managedAgyArgv(rec, b, prompt, model, true)
	}
	var argv []string
	if rec.Harness == claude.Name {
		argv = claude.Argv(b, "--resume", rec.Session)
	} else {
		model := rec.Model
		if model == "" {
			model = envModel(rec.Harness)
		}
		return managedCodexArgv(rec, b, rec.Session, prompt, model)
	}
	model := rec.Model
	if model == "" {
		model = envModel(rec.Harness)
	}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	if rec.Harness == claude.Name && rec.Access != "" {
		argv = append(append(argv, accessArgs(rec)...), "--")
	}
	if prompt != "" {
		argv = append(argv, prompt)
	}
	return managedClaudeArgv(rec, argv)
}

// conversation is the path of rec's conversation, empty when it verifiably has none, and an error when ym cannot tell. Only verified
// absence lets anything start over in its place.
func conversation(rec launch.Record) (string, error) {
	if rec.Session == "" {
		return "", nil
	}
	if rec.Harness == agy.Name {
		return recordAgy(rec).Conversation(rec.Session)
	}
	if rec.Harness == codex.Name {
		return recordCodex(rec).Conversation(rec.Session)
	}
	return recordClaude(rec).Conversation(rec.Session)
}

// transcript is the path of rec's conversation, empty when its harness keeps none.
func transcript(rec launch.Record) string {
	if rec.Session == "" {
		return ""
	}
	if rec.Harness == agy.Name {
		return recordAgy(rec).Transcript(rec.Session)
	}
	if rec.Harness == codex.Name {
		return recordCodex(rec).Transcript(rec.Session)
	}
	return recordClaude(rec).Transcript(rec.Session)
}

// codexDirs lets Codex's sandbox write ym's state, so ym item works, and what a commit in its worktree writes of the repository's git dir.
// The state dir, tmux server and serve choice set in ym's environment are passed to Codex's shells, which drop most of the environment.
func codexDirs(rec launch.Record) []string {
	args := append(accessArgs(rec), "--no-daemon")
	if rec.Profile != "" && rec.Profile != "default" {
		args = append(args, "-c", "sqlite_home="+strconv.Quote(rec.ConfigRoot))
	}
	if path, err := core.DefaultStorePath(); err == nil {
		args = append(args, "--add-dir", filepath.Dir(path))
	}
	for _, key := range []string{"YAMNAYA_STATE_DIR", "YAMNAYA_YM_SOCKET", "YAMNAYA_NO_SERVE", "CLAUDE_CONFIG_DIR", "CLAUDE_SECURESTORAGE_CONFIG_DIR"} {
		if v := os.Getenv(key); v != "" {
			args = append(args, "-c", "shell_environment_policy.set."+key+"="+strconv.Quote(v))
		}
	}
	if rec.ConfigRoot != "" {
		args = append(args, "-c", "shell_environment_policy.set.CODEX_HOME="+strconv.Quote(rec.ConfigRoot), "-c", "shell_environment_policy.set.YAMNAYA_PROFILE="+strconv.Quote(profile.ID(rec.Profile)), "-c", "shell_environment_policy.set.YAMNAYA_ACCOUNT="+strconv.Quote(rec.Account))
	}
	if rec.ConfigRoot != "" {
		args = append(args, "-c", "shell_environment_policy.set.CODEX_SQLITE_HOME="+strconv.Quote(sqliteRoot(recordProfile(rec))))
	}
	for _, dir := range commitDirs(rec.Worktree) {
		args = append(args, "--add-dir", dir)
	}
	return args
}

// commitDirs are the parts of w's git dir a commit, branch or fetch writes, leaving its hooks and config out of the sandbox's reach.
func commitDirs(w launch.Worktree) []string {
	if w.GitDir == "" {
		return nil
	}
	dirs := []string{filepath.Join(w.GitDir, "objects"), filepath.Join(w.GitDir, "refs"), filepath.Join(w.GitDir, "logs")}
	if b, err := os.ReadFile(filepath.Join(w.Path, ".git")); err == nil {
		if admin, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
			dirs = append(dirs, admin)
		}
	}
	return dirs
}

// settle fills in a Codex session id from Codex's own thread table once Codex has written it.
func (l launcher) settle(rec launch.Record) (launch.Record, error) {
	rec, err := l.dropReadHandoff(rec)
	if err != nil {
		return rec, err
	}
	if rec.Session == "" && rec.Harness == codex.Name {
		if id := recordCodex(rec).LatestIn(rec.Worktree.Path, rec.Started); id != "" {
			rec.Session = id
			if err := l.records.Save(rec); err != nil {
				return rec, err
			}
		}
	}
	if rec.Assignment != "" && rec.Session != "" {
		bind := l.bindAssignment
		if bind == nil && l.core != nil {
			bind = l.core.SettleAssignment
		}
		if bind == nil {
			return rec, errors.New("assignment settlement needs ym's core")
		}
		if err := bind(rec.Assignment, rec.Session, rec.Parent); err != nil {
			return rec, fmt.Errorf("settle assignment %s for %s: %w", rec.Assignment, rec.Key, err)
		}
	}
	if rec.Handoff != "" && rec.Session != "" {
		if _, state := l.state(rec); state == "running" {
			if err := l.queueRecoveryDirective(rec); err != nil {
				return rec, err
			}
		}
	}
	return rec, nil
}

// dropReadHandoff clears rec's handoff note once the transcript past the switch shows the session got it, so a later revive does not repeat it.
func (l launcher) dropReadHandoff(rec launch.Record) (launch.Record, error) {
	if rec.Handoff == "" {
		return rec, nil
	}
	data, err := nativefile.ReadFile(transcript(rec))
	if err != nil || !bytes.Contains(data[min(rec.HandoffFrom, len(data)):], []byte(handoffMark(rec.Handoff))) {
		return rec, nil
	}
	rec.Handoff, rec.HandoffFrom = "", 0
	return rec, l.records.Save(rec)
}

// handoffMark is the first sentence of a handoff note, which identifies it in the transcript.
func handoffMark(note string) string {
	note = strings.Join(strings.Fields(note), " ")
	first, _, _ := strings.Cut(note, ". ")
	return first
}

func (l launcher) find(ref string) (launch.Record, error) {
	rec, err := l.lookup(ref)
	if err != nil {
		return rec, fmt.Errorf("no unique session launched by ym matches %q; see ym launched: %w", ref, err)
	}
	// A record holding a bundle keeps the head it was bundled at, whatever now sits at its path.
	if head := launch.Head(rec.Worktree.Path); head != "" && head != rec.Head && rec.Recovery == (launch.Recovery{}) {
		rec.Head = head
		if err := l.saveRead(rec); err != nil {
			return rec, err
		}
	}
	return l.settle(rec)
}

func (l launcher) lookup(ref string) (launch.Record, error) {
	rec, err := l.records.Lookup(ref)
	if err != nil || l.core == nil || rec.Key == ref || rec.Worktree.Branch == ref || rec.Session == ref {
		return rec, err
	}
	live, err := l.core.Find(ref)
	if errors.Is(err, core.ErrNotFound) {
		return rec, nil
	}
	if err != nil {
		return launch.Record{}, err
	}
	if live.ID != rec.Session {
		return launch.Record{}, fmt.Errorf("%w %q: %s and %s", core.ErrAmbiguous, ref, rec.Session, live.ID)
	}
	return rec, nil
}

// attach shows a launched session in this terminal, then returns to the board.
func (e *env) attach(cmd *exec.Cmd) error {
	if err := cmd.Run(); err != nil {
		return err
	}
	return tui.Run(e.core)
}

// openLaunched opens a session by its launch key, showing it with show; ok is false when ref names no launch.
func (e *env) openLaunched(w io.Writer, ref string, show func(*exec.Cmd) error) (bool, error) {
	l, err := newLauncher(e.core.StateDir)
	if err != nil {
		return false, err
	}
	rec, err := l.lookup(ref)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if !rec.Seen.IsZero() {
		if _, err := e.core.Find(rec.Session); err == nil {
			return false, nil
		}
	}
	pane, st := l.state(rec)
	switch {
	case rec.IsLanded():
		st = "landed " + rec.Landed.Format(time.DateTime)
	case st == "running":
	case codeGone(rec) != "":
		st = codeGone(rec)
	case !rec.Seen.IsZero():
		st = "ended outside ym"
	}
	if st != "running" {
		fmt.Fprintf(w, "%s %s; ym revive %s\n", rec.Key, st, rec.Key)
		return true, nil
	}
	t := core.Target{Session: core.Session{Harness: rec.Harness, ID: rec.Session}, Handle: &core.Handle{Host: l.srv.Name(), ID: pane.ID, Label: pane.Session}}
	c, err := e.core.AttachCmd(t)
	if err != nil {
		return true, err
	}
	if c != nil {
		return true, show(c)
	}
	return true, e.core.Focus(t)
}

// boilerplate is text a new session's prompt may open with that says nothing of its task: the instruction files its
// agent reads anyway and the earlier prompts of the session launching it.
func (l launcher) boilerplate(n core.NewLaunch) []string {
	out := launch.Instructions(core.MainCheckout(n.Repo))
	if n.Parent == "" {
		return out
	}
	recs, _ := l.records.All()
	for _, r := range recs {
		if r.Parent == n.Parent {
			out = append(out, r.Prompt)
		}
	}
	return out
}

func (l launcher) StartBound(n core.NewLaunch, bind func(string, string, string) error) (core.Started, error) {
	l.bindAssignment = bind
	return l.Start(n)
}

// Start creates a worktree for the new session, then starts its agent there on ym's server.
func (l launcher) Start(n core.NewLaunch) (core.Started, error) {
	if n.Assignment != "" || n.Request != "" {
		if err := os.MkdirAll(l.records.Dir, 0o755); err != nil {
			return core.Started{}, err
		}
		// Transactional binding holds the origin writer lock before entering the launcher.
		if l.bindAssignment == nil {
			lock, err := os.OpenFile(filepath.Join(l.records.Dir, "assignment-start.lock"), os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				return core.Started{}, err
			}
			defer lock.Close()
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
				return core.Started{}, err
			}
		}
		all, err := l.records.All()
		if err != nil {
			return core.Started{}, err
		}
		for _, rec := range all {
			if n.Assignment != "" && rec.Assignment != n.Assignment || n.Assignment == "" && rec.Request != n.Request {
				continue
			}
			if rec.Starting {
				pane, state := l.state(rec)
				if state != "running" {
					return core.Started{}, fmt.Errorf("assignment %s launch %s has no confirmed running pane", n.Assignment, rec.Key)
				}
				rec.Starting, rec.NativePID = false, pane.PID
				if err := l.records.Save(rec); err != nil {
					return core.Started{}, err
				}
			}
			if n.Await {
				rec, err = l.await(rec)
			} else {
				rec, err = l.settle(rec)
			}
			if err != nil {
				return core.Started{}, err
			}
			return l.started(rec), nil
		}
	}
	if l.core != nil {
		if err := l.core.CheckLaunch(n); err != nil {
			return core.Started{}, err
		}
	}
	if n.Repo != "" && !core.IsRepoPath(n.Repo) && l.core != nil {
		var err error
		n.Repo, err = l.core.ResolveOrClone(n.Repo, n.Clone)
		if err != nil {
			return core.Started{}, err
		}
		if err := l.core.CheckLaunch(n); err != nil {
			return core.Started{}, err
		}
	}
	slug := launch.NormalizeSlug(n.Slug)
	if slug == "" {
		slug = launch.Unique(launch.Slug(launch.Strip(n.Prompt, l.boilerplate(n))))
	}
	rec := launch.Record{Request: n.Request, Harness: claude.Name, Prompt: n.Prompt, Parent: n.Parent, Assignment: n.Assignment, Started: time.Now()}
	switch n.Harness {
	case codex.Name:
		rec.Harness = codex.Name
	case "", claude.Name, agy.Name:
		if n.Harness == agy.Name {
			rec.Harness = agy.Name
		}
		rec.Session = n.Session
		if rec.Session == "" {
			rec.Session = uuid.NewString()
		}
	default:
		return core.Started{}, fmt.Errorf("unknown harness %q", n.Harness)
	}
	if _, err := bin(rec.Harness); err != nil {
		return core.Started{}, err
	}
	preferred := ""
	if n.Profile == "" && n.Parent != "" {
		if parent, ok := l.records.Find(n.Parent); ok && parent.Harness == rec.Harness {
			preferred = parent.Profile
		} else if l.core != nil {
			if parent, err := l.core.Find(n.Parent); err == nil && parent.Harness == rec.Harness {
				preferred = parent.Profile
			}
		}
	}
	selected, err := l.selectProfile(rec.Harness, n.Profile)
	if n.Profile == "" && preferred != "" {
		if candidate, e := l.selectProfile(rec.Harness, preferred); e == nil && profileUsable(candidate, profileLimits(filepath.Dir(l.records.Dir)), time.Now()) {
			selected, err = candidate, nil
		}
	}
	if err != nil {
		return core.Started{}, err
	}
	if n.ConfigRoot != "" && n.ConfigRoot != selected.Root {
		return core.Started{}, fmt.Errorf("profile root changed for %s", selected.ID)
	}
	setRecordProfile(&rec, selected)
	if err = provisionProfile(selected); err != nil {
		return core.Started{}, err
	}
	if n.Directory != "" {
		if !filepath.IsAbs(n.Directory) {
			return core.Started{}, fmt.Errorf("coordination workspace must be absolute")
		}
		if err := os.MkdirAll(n.Directory, 0o755); err != nil {
			return core.Started{}, err
		}
		rec.Worktree = launch.Worktree{Path: n.Directory}
		rec.Key = slug
		for i := 2; l.records.Has(rec.Key); i++ {
			rec.Key = slug + "-" + strconv.Itoa(i)
		}
		if n.Repo != "" {
			rec.Access = n.Repo
		}
	} else {
		if rec.Worktree, err = launch.Create(n.Repo, slug, func(p string) bool { return l.records.Has(filepath.Base(p)) }); err != nil {
			return core.Started{}, err
		}
		rec.Key, rec.Head, rec.Repo = filepath.Base(rec.Worktree.Path), launch.Head(rec.Worktree.Path), core.RepoID(rec.Worktree.GitDir)
	}
	argv, err := startArgv(rec)
	if err != nil {
		return core.Started{}, err
	}
	if err := prepareRecord(rec); err != nil {
		return core.Started{}, err
	}
	rec.Starting = true
	if err := l.records.Save(rec); err != nil {
		return core.Started{}, err
	}
	name := tmux.SessionName(rec.Key)
	pane, startErr := l.srv.Start(l.conf, name, rec.Worktree.Path, argv)
	if err := startErr; err != nil {
		return core.Started{}, err
	}
	rec.AttachedAt = time.Now()
	rec.NativePID = pane.PID
	rec.Dedicated = rec.Harness == codex.Name
	rec.Starting = false
	if err := l.records.Save(rec); err != nil {
		return core.Started{}, err
	}
	if n.Await {
		if rec, err = l.await(rec); err != nil {
			return core.Started{}, err
		}
	} else if rec, err = l.settle(rec); err != nil {
		return core.Started{}, err
	}
	if rec.Parent != "" {
		if rec.Session != "" {
			if rec.Assignment == "" {
				if err := l.core.Store.Link(rec.Session, rec.Parent); err != nil {
					return core.Started{}, err
				}
			}
		} else if err := detach("launch-link", rec.Key); err != nil {
			return core.Started{}, err
		}
	}
	started := l.started(rec)
	if n.Profile != "" {
		if until := barredUntil(filepath.Dir(l.records.Dir), selected, l.limits(), l.now()); !until.IsZero() {
			started.Message += fmt.Sprintf("\nlogin %s is out of its subscription limit until %s; ym moves this session once it stops there", selected.ID, quotaReset(until))
		}
	}
	return started, nil
}

func (l launcher) started(rec launch.Record) core.Started {
	var b strings.Builder
	printLaunch(&b, rec, tmux.SessionName(rec.Key), l.srv.Socket)
	return core.Started{Key: rec.Key, Session: rec.Session, Profile: rec.Profile, ConfigRoot: rec.ConfigRoot, Message: strings.TrimRight(b.String(), "\n")}
}

// await waits until Codex records rec's thread; a session that records none in time is ended, so no agent runs that ym cannot name.
func (l launcher) await(rec launch.Record) (launch.Record, error) {
	for deadline := time.Now().Add(core.StartGrace); ; time.Sleep(250 * time.Millisecond) {
		var err error
		if rec, err = l.settle(rec); err != nil {
			return rec, err
		}
		if rec.Session != "" {
			return rec, nil
		}
		if time.Now().After(deadline) {
			l.forget(rec)
			return rec, fmt.Errorf("codex in %s recorded no thread within %s, so ym ended it", rec.Key, core.StartGrace)
		}
	}
}

func newCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var useCodex, useAgy bool
	var repo, slug, selected, source, host, spawnedBy string
	var src core.RepoSource
	cmd := &cobra.Command{
		Use:   "new [--codex] [--repo NAME|PATH] [--slug S] <prompt>",
		Short: "Start claude (or codex) on a prompt in a new worktree, in ym's own tmux server",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if host == "" {
				var err error
				host, err = e.core.Store.LaunchTarget()
				if err != nil {
					return err
				}
			}
			if host != "" && host != e.core.SelfName() {
				to, err := e.core.Store.RouteHost(host)
				if err != nil {
					return err
				}
				host = to
			}
			n := core.NewLaunch{Host: host, Prompt: args[0], Harness: claude.Name, Repo: repo, Slug: slug, Profile: selected, Source: source}
			if useCodex {
				n.Harness = codex.Name
			}
			if useAgy {
				n.Harness = agy.Name
			}
			var err error
			if n.Repo == "" {
				n.Repo, err = os.Getwd()
			} else if host == "" || host == e.core.SelfName() {
				n.Repo, err = e.core.ResolveOrClone(n.Repo, src)
			}
			if err != nil {
				return err
			}
			if spawnedBy != "" {
				n.Parent = e.core.LocalKey(spawnedBy)
			} else if c, err := e.caller(); err == nil {
				n.Parent = c.Session
			} else if !errors.Is(err, core.ErrNotFound) {
				return err
			}
			msg, err := e.core.StartNew(n)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			if err := startService(); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "launch recorded, but background service did not start: %v\n", err)
			}
			return nil
		}),
	}
	cmd.Flags().StringVar(&selected, "profile", "", "login profile id on this host")
	cmd.Flags().BoolVar(&useCodex, "codex", false, "start codex instead of claude")
	cmd.Flags().BoolVar(&useAgy, "agy", false, "start Antigravity with its subscription login")
	cmd.MarkFlagsMutuallyExclusive("codex", "agy")
	cmd.Flags().StringVar(&repo, "repo", "", "repository to branch from, by path or by any part of its name (default: the current directory's)")
	cmd.Flags().StringVar(&src.Origin, "origin", "", "clone the repository from this origin when this host has none")
	cmd.Flags().StringVar(&src.At, "clone-at", "", "where under home that clone goes (default: ~/src/<name>)")
	cmd.Flags().StringVar(&host, "host", "", "host to launch on, owner for the host the owner sits at (default: the board's selected host)")
	cmd.Flags().StringVar(&source, "source", "", "stable work identity for idempotent launch replay")
	cmd.Flags().StringVar(&slug, "slug", "", "worktree and branch name (default: from the prompt)")
	cmd.Flags().StringVar(&spawnedBy, spawnedByFlag, "", "the host-qualified session that asked ym remote for this launch")
	_ = cmd.Flags().MarkHidden(spawnedByFlag)
	return cmd
}

const spawnedByFlag = "spawned-by"

func printLaunch(w io.Writer, rec launch.Record, name, socket string) {
	id := "id pending"
	if rec.Session != "" {
		id = core.Short(rec.Session)
	}
	fmt.Fprintf(w, "%s %s (%s) in %s on branch %s\n", rec.Harness, rec.Key, id, rec.Worktree.Path, rec.Worktree.Branch)
	if rec.Parent != "" {
		fmt.Fprintf(w, "spawned by %s\n", core.Short(rec.Parent))
	}
	fmt.Fprintf(w, "open: ym open %s   (tmux -L %s attach -t %s)\n", rec.Key, socket, name)
}

// detach runs ym with args in the background, outliving this ym.
var detach = detachSelf

func detachSelf(args ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	c := exec.Command(self, args...)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}

func linkLaunchCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:    "launch-link <key>",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			l, err := newLauncher(e.core.StateDir)
			if err != nil {
				return err
			}
			l.core = e.core
			for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
				rec, err := l.find(args[0])
				if err != nil {
					return err
				}
				if rec.Session != "" {
					if rec.Assignment != "" {
						return nil
					}
					return e.core.Store.Link(rec.Session, rec.Parent)
				}
			}
			return fmt.Errorf("%s: codex never recorded a thread", args[0])
		}),
	}
}

// state is how a launched session's pane stands: running, exited with a status, or gone with its tmux session.
func (l launcher) state(rec launch.Record) (tmux.Pane, string) {
	p, st, _ := l.stateErr(rec)
	return p, st
}

// stateErr is state with tmux's error when it could not say.
func (l launcher) stateErr(rec launch.Record) (tmux.Pane, string, error) {
	p, err := l.srv.Pane(tmux.SessionName(rec.Key))
	if errors.Is(err, core.ErrNotFound) {
		return p, missing(rec, time.Now()), nil
	}
	if err != nil {
		return p, core.LaunchUnknown, err
	}
	return p, paneState(p), nil
}

// paneDown gives the pane of a session this operation just stopped a moment to show it: its process has exited, but tmux tells a little later.
func (l launcher) paneDown(rec launch.Record) (tmux.Pane, string, error) {
	pane, st, err := l.stateErr(rec)
	for end := time.Now().Add(3 * time.Second); st == "running" && time.Now().Before(end); pane, st, err = l.stateErr(rec) {
		time.Sleep(100 * time.Millisecond)
	}
	return pane, st, err
}

// agentIn reports whether a process of rec's harness runs in pane p, the pane itself or under it; a pane tmux shows running can
// hold a launcher or a process tmux has not reaped after its agent exited. Without a harness to tell, the pane counts.
func (l launcher) agentIn(p tmux.Pane, rec launch.Record) (bool, error) {
	if l.core == nil || l.core.Procs == nil || p.PID == 0 {
		return true, nil
	}
	var h core.Harness
	for _, c := range l.core.Harnesses {
		if c.Name() == rec.Harness {
			h = c
		}
	}
	if h == nil {
		return true, nil
	}
	procs, err := l.core.Procs()
	if err != nil {
		return false, err
	}
	table := proc.Index(procs)
	for _, q := range procs {
		if h.Owns(q) && underPID(table, q, p.PID) {
			return true, nil
		}
	}
	return false, nil
}

// missing is the state of a record whose tmux session is not there: gone, or unknown while the launch that saved it before
// starting its session may still be starting it.
func missing(rec launch.Record, now time.Time) string {
	if rec.Starting && now.Sub(rec.Started) < core.StartGrace {
		return core.LaunchUnknown
	}
	return "gone"
}

// stateIn is a record's state read from a pane table taken once for many records, unknown when tmux could not list it.
func stateIn(panes map[string]tmux.Pane, listErr error, rec launch.Record) string {
	if listErr != nil {
		return core.LaunchUnknown
	}
	p, ok := panes[tmux.SessionName(rec.Key)]
	if !ok {
		return missing(rec, time.Now())
	}
	return paneState(p)
}

func paneState(p tmux.Pane) string {
	switch {
	case p.Dead && p.Signal != "":
		return "sig" + p.Signal
	case p.Dead:
		return fmt.Sprintf("exited %d", p.Status)
	}
	return "running"
}

// worktrees are the directories of every launch this launcher keeps a record of.
func (l launcher) worktrees() []string {
	all, _ := l.records.All()
	out := make([]string, 0, len(all))
	for _, rec := range all {
		out = append(out, rec.Worktree.Path)
	}
	return out
}

func (l launcher) Launched() []core.Launched {
	all, _ := l.records.All()
	panes, listErr := l.srv.Panes()
	out := make([]core.Launched, 0, len(all))
	for _, rec := range all {
		if rec.IsLanded() {
			out = append(out, core.Launched{Key: rec.Key, Harness: rec.Harness, Profile: rec.Profile, Session: rec.Session, State: "landed", Path: rec.Worktree.Path, Landed: rec.Landed,
				Killed: rec.Killed, Recovered: rec.Recovery.Bundle != "" || len(rec.Shelved) > 0, MovedTo: rec.Moved})
			continue
		}
		if !rec.Seen.IsZero() {
			continue
		}
		settled, err := l.settle(rec)
		if err != nil {
			if l.core != nil && l.core.Log != nil {
				l.core.Log(fmt.Sprintf("launch %s: %v", rec.Key, err))
			}
			out = append(out, core.Launched{Key: rec.Key, Harness: rec.Harness, Profile: rec.Profile, Session: settled.Session, State: core.LaunchUnknown, Path: rec.Worktree.Path, Parent: rec.Parent, Killed: rec.Killed, Revive: rec.Revive})
			continue
		}
		rec = settled
		st := stateIn(panes, listErr, rec)
		if st == "gone" {
			// A table read before a launch's session started lacks it, so gone goes by the pane as it is now.
			_, st = l.state(rec)
		}
		if was := rec; !reflect.DeepEqual(mark(&rec, st), was) {
			if err := l.saveRead(rec); err != nil {
				if l.core != nil && l.core.Log != nil {
					l.core.Log(fmt.Sprintf("save launch %s: %v", rec.Key, err))
				}
				st = core.LaunchUnknown
			}
		}
		out = append(out, core.Launched{Key: rec.Key, Harness: rec.Harness, Profile: rec.Profile, Session: rec.Session, State: st, Path: rec.Worktree.Path,
			Parent: rec.Parent, Killed: rec.Killed, Revive: rec.Revive})
	}
	return out
}

// mark records whether rec's agent runs, and, when its pane went under an agent last seen running without ym kill, as a restart
// of the host or of ym's tmux server leaves it, that it resumes.
func mark(rec *launch.Record, state string) launch.Record {
	switch {
	case state == "running":
		rec.Running, rec.Revive = true, false
	case state == "gone" && rec.Running && rec.Killed.IsZero():
		rec.Running, rec.Revive = false, true
	case state != core.LaunchUnknown && state != "gone":
		rec.Running = false
	}
	return *rec
}

func launchedCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var landed bool
	cmd := &cobra.Command{
		Use:   "launched [--landed]",
		Short: "List sessions ym launched, and whether each agent still runs",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if e.core.Launches == nil {
				return errors.New("ym's launcher is unavailable")
			}
			for _, l := range e.core.Launches.Launched() {
				if landed || l.Landed.IsZero() {
					fmt.Fprintln(cmd.OutOrStdout(), l)
				}
			}
			return nil
		}),
	}
	cmd.Flags().BoolVar(&landed, "landed", false, "also list landed sessions, and those ym saw running elsewhere a day after they ended, which ym revive brings back")
	return cmd
}

// revive resumes an exited launched session in its worktree, recreating the worktree when it is gone.
func (l launcher) revive(rec launch.Record) (string, error) {
	gone := false
	if l.operation != rec.Session || rec.Session == "" {
		path, err := conversation(rec)
		if err != nil {
			return "", fmt.Errorf("cannot read the conversation of %s, so ym leaves it untouched: %w", rec.Key, err)
		}
		if path == "" {
			if rec.Session != "" && l.isPort(rec.Session) {
				return "", fmt.Errorf("the conversation ported to %s is not visible on %s; ym will not start it over in its place", core.Short(rec.Session), rec.Harness)
			}
			gone = rec.Session != ""
			if rec, err = l.freshLogin(rec); err != nil {
				return "", err
			}
		}
	}
	if !gone {
		if moved, msg, err := l.offWall(rec, l.resumeNote); moved || err != nil {
			return msg, err
		}
	}
	_, lost, err := l.restart(rec, func(rec *launch.Record) ([]string, error) {
		if gone {
			return startOverArgv(rec, "")
		}
		if rec.Session != "" {
			return resumeArgv(*rec, "")
		}
		return startArgv(*rec)
	})
	if err != nil {
		return "", err
	}
	if gone && lost != "" {
		return fmt.Sprintf("started %s %s over (%s) in %s, since its conversation is gone; open: ym open %s", rec.Harness, rec.Key, lost, rec.Worktree.Path, rec.Key), nil
	}
	if gone {
		return fmt.Sprintf("started %s %s over in %s, since its conversation is gone; open: ym open %s", rec.Harness, rec.Key, rec.Worktree.Path, rec.Key), nil
	}
	if lost != "" {
		return fmt.Sprintf("revived %s %s (%s) in %s; open: ym open %s", rec.Harness, rec.Key, lost, rec.Worktree.Path, rec.Key), nil
	}
	return fmt.Sprintf("revived %s %s in %s; open: ym open %s", rec.Harness, rec.Key, rec.Worktree.Path, rec.Key), nil
}

// startOverArgv starts rec's session over on start, or on its first prompt when start is empty, its conversation having gone.
func startOverArgv(rec *launch.Record, start string) ([]string, error) {
	if rec.Harness == claude.Name {
		if err := recordClaude(*rec).Unstart(rec.Session); err != nil {
			return nil, err
		}
	}
	fresh := *rec
	if start != "" {
		fresh.Prompt = start
	}
	if rec.Harness == codex.Name {
		rec.Session, rec.Started = "", time.Now()
	}
	return startArgv(fresh)
}

// Resume restores a launched conversation and queues its recovery directive, or restarts its original task when the transcript is gone.
func (l launcher) Resume(session, prompt, start string) (string, bool, error) {
	l.resumeNote = mergeRecoveryNote(l.resumeNote, prompt)
	session, err := l.portedTo(session)
	if err != nil {
		return "", false, err
	}
	rec, ok := l.records.Find(session)
	if !ok || rec.Session != session {
		return "", false, fmt.Errorf("no session launched by ym is %s: %w", session, core.ErrNotFound)
	}
	path, err := conversation(rec)
	if err != nil {
		return "", false, fmt.Errorf("cannot read the conversation of %s, so ym leaves it untouched: %w", rec.Key, err)
	}
	resumed := path != ""
	if !resumed && l.isPort(session) {
		return "", false, fmt.Errorf("the conversation ported to %s is not visible on %s; ym will not start it over in its place", core.Short(session), rec.Harness)
	}
	if resumed {
		if moved, _, err := l.offWall(rec, prompt); moved || err != nil {
			return l.runsAs(rec.Key, session), resumed, err
		}
	} else if rec, err = l.freshLogin(rec); err != nil {
		return "", false, err
	}
	_, _, err = l.restart(rec, func(rec *launch.Record) ([]string, error) {
		if resumed {
			return resumeArgv(*rec, "")
		}
		return startOverArgv(rec, start)
	})
	if err != nil || resumed || rec.Harness != codex.Name {
		return l.runsAs(rec.Key, session), resumed, err
	}
	rec, _ = l.records.Find(rec.Key)
	rec, err = l.await(rec)
	return rec.Session, resumed, err
}

// Bring restores an external conversation on ym's server and queues its recovery directive; it refuses a missing transcript.
func (l launcher) Bring(s core.Live, prompt string) error {
	l.resumeNote = mergeRecoveryNote(l.resumeNote, prompt)
	rec, err := l.takeOver(s, s.Harness, s.ID)
	if err != nil {
		return err
	}
	if transcript(rec) == "" {
		return fmt.Errorf("its conversation's transcript is gone")
	}
	if moved, _, err := l.offWall(rec, prompt); moved || err != nil {
		return err
	}
	_, _, err = l.restart(rec, func(rec *launch.Record) ([]string, error) { return resumeArgv(*rec, "") })
	return err
}

// restart runs the command argv makes for rec in rec's pane, recreating its worktree when it is gone, and keeps rec unlanded.
func (l launcher) restart(rec launch.Record, argv func(*launch.Record) ([]string, error)) ([]string, string, error) {
	if l.core != nil {
		if err := l.core.CheckLaunch(core.NewLaunch{Repo: rec.Worktree.Path}); err != nil {
			return nil, "", err
		}
	}
	unlock, err := l.waitEnd(rec.Key)
	if err != nil {
		return nil, "", err
	}
	defer unlock()
	if now, ok := l.records.Find(rec.Key); ok {
		rec = now
	}
	if err := elsewhere(rec); err != nil {
		return nil, "", err
	}
	if err := recordProfile(rec).DefaultConstraint(); err != nil {
		return nil, "", err
	}
	if rec.Session != "" && l.operation != rec.Session {
		release, err := profile.Operation(filepath.Dir(l.records.Dir), rec.Harness, rec.Session)
		if err != nil {
			return nil, "", err
		}
		defer release()
		l.operation = rec.Session
		var errRecover error
		rec, errRecover = l.recoverMigration(rec)
		if errRecover != nil {
			return nil, "", errRecover
		}
	}

	pane, st, paneErr := l.stateErr(rec)
	if st == "running" && l.operation == rec.Session {
		pane, st, paneErr = l.paneDown(rec)
	}
	if st == "running" {
		runs, err := l.agentIn(pane, rec)
		if err != nil {
			return nil, "", fmt.Errorf("could not read the processes in %s's pane: %w", rec.Key, err)
		}
		if runs {
			if rec.IsLanded() || !rec.Killed.IsZero() {
				rec.Landed, rec.Killed, rec.Running = time.Time{}, time.Time{}, true
				if err := l.records.Save(rec); err != nil {
					return nil, "", err
				}
				if l.core != nil && l.core.Store != nil && rec.Session != "" {
					if err := l.core.Store.ClearKill(rec.Session); err != nil {
						return nil, "", err
					}
				}
			}
			return nil, "", fmt.Errorf("%s is running; ym open %s: %w", rec.Key, rec.Key, core.ErrRunning)
		}
	}
	if st == core.LaunchUnknown {
		if paneErr == nil {
			return nil, "", fmt.Errorf("%s may still be starting; try again", rec.Key)
		}
		return nil, "", fmt.Errorf("tmux could not say whether %s still runs: %w", rec.Key, paneErr)
	}
	if !rec.Seen.IsZero() && l.core != nil {
		if s, err := l.core.Find(rec.Session); err == nil && s.Remote == "" {
			return nil, "", fmt.Errorf("%s still runs outside ym in %s; ym open %s", rec.Key, s.Location(), core.Short(rec.Session))
		}
	}
	was := rec
	clones := l.clones(rec)
	kept := ""
	if rec.Recovery == (launch.Recovery{}) && len(rec.Shelved) > 0 && launch.Head(rec.Worktree.Path) != "" && !launch.SameCheckout(rec.Worktree) {
		return nil, "", fmt.Errorf("%s holds another checkout than %s's, so ym did not resume there and keeps its saved work in %s; move that checkout aside and revive again",
			rec.Worktree.Path, rec.Key, rec.Shelved[0].Bundle)
	}
	if rec.Recovery != (launch.Recovery{}) && launch.Head(rec.Worktree.Path) != "" {
		switch rec.Recovery.Standing(rec.Worktree, rec.Key) {
		case launch.WorkHere:
			if err := rec.Recovery.Drop(rec.Worktree.Path, rec.Key); err != nil {
				return nil, "", err
			}
			rec.Recovery = launch.Recovery{}
		case launch.WorkChanged:
			kept = fmt.Sprintf("ym cannot show its worktree still holds what ym saved at its end, so that work stays in %s, not applied", rec.Recovery.Bundle)
			if _, err := os.Stat(rec.Recovery.Bundle); errors.Is(err, os.ErrNotExist) {
				kept = fmt.Sprintf("its worktree differs from the work ym saved, and the bundle that held it, %s, is gone", rec.Recovery.Bundle)
			}
		case launch.WorkElsewhere:
			return nil, "", fmt.Errorf("%s holds another checkout than %s's, so ym did not resume there and keeps its saved work in %s; move that checkout aside and revive again",
				rec.Worktree.Path, rec.Key, rec.Recovery.Bundle)
		}
	}
	if rec.Recovery != (launch.Recovery{}) && kept == "" {
		for _, gd := range append([]string{rec.Worktree.GitDir}, clones...) {
			if _, err := os.Stat(gd); err == nil && gd != "" {
				if err := rec.Recovery.Fetch(gd, rec.Key); err != nil {
					return nil, "", err
				}
				break
			}
		}
	}
	back, lost, err := launch.Restore(rec.Worktree, rec.Head, clones)
	if err != nil {
		return nil, "", err
	}
	rec.Worktree = back
	if kept != "" {
		lost = kept
	} else if rec.Recovery != (launch.Recovery{}) && lost == "" {
		if err := rec.Recovery.Apply(rec.Worktree.Path, rec.Key); err != nil {
			return nil, "", fmt.Errorf("restore the work ym kill kept of %s: %w", rec.Key, err)
		}
		rec.Recovery = launch.Recovery{}
	} else if rec.Recovery.Bundle != "" && lost == launch.RepoGone {
		if err := rec.Recovery.Rebuild(rec.Worktree.Path, rec.Key, rec.Head, rec.Worktree.Branch); err != nil {
			lost = err.Error()
		} else {
			rec.Worktree.GitDir, rec.Recovery, lost = filepath.Join(rec.Worktree.Path, ".git"), launch.Recovery{}, ""
		}
	}
	if head := launch.Head(rec.Worktree.Path); head != "" {
		rec.Shelved = slices.DeleteFunc(slices.Clone(rec.Shelved), func(r launch.Recovery) bool { return r.Settled(rec.Worktree.Path) })
	}
	if len(rec.Shelved) > 0 {
		paths := make([]string, len(rec.Shelved))
		for i, r := range rec.Shelved {
			paths[i] = r.Bundle
		}
		note := "earlier saved work stays in " + strings.Join(paths, ", ") + ", not applied"
		if lost != "" {
			note = lost + "; " + note
		} else if was.Recovery != (launch.Recovery{}) {
			note = "its latest saved work is back; " + note
		}
		lost = note
	}
	var alignErr error
	rec, alignErr = l.chiefRecord(rec)
	if alignErr != nil {
		return nil, "", alignErr
	}
	if err := prepareRecord(rec); err != nil {
		return nil, "", err
	}
	if err := provisionProfile(recordProfile(rec)); err != nil {
		return nil, "", err
	}
	rec.Account = recordProfile(rec).Account
	rec.AttachedAt = time.Now()
	rec.Handoff = mergeRecoveryNote(rec.Handoff, l.resumeNote)
	args, err := argv(&rec)
	if err != nil {
		return nil, "", err
	}
	name := tmux.SessionName(rec.Key)
	if pane.ID != "" {
		err = l.srv.Respawn(name, rec.Worktree.Path, args)
	} else {
		_, err = l.srv.Start(l.conf, name, rec.Worktree.Path, args)
	}
	if err != nil {
		return nil, "", err
	}
	if p, err := l.srv.Pane(name); err == nil {
		rec.NativePID = p.PID
		rec.Dedicated = rec.Harness == codex.Name
	}
	rec.Landed, rec.Killed, rec.OwnStop, rec.Revive, rec.Seen, rec.Goal, rec.Blocked, rec.Stamp = time.Time{}, time.Time{}, false, false, time.Time{}, "", "", ""
	if !reflect.DeepEqual(rec, was) {
		if err := l.records.Save(rec); err != nil {
			return nil, "", err
		}
	}
	if rec.Harness == codex.Name && rec.Session != "" {
		if err := detach("resume-watch", name); err != nil {
			return nil, "", err
		}
	}
	if l.core != nil && l.core.Store != nil && rec.Session != "" {
		if err = l.core.Store.ClearKill(rec.Session); err != nil {
			return nil, "", err
		}
	}
	if l.core != nil && l.core.Store != nil && rec.Session != "" {
		if err := l.core.QueueUnreadChatResume(rec.Session, rec.AttachedAt.UTC().Format(time.RFC3339Nano)); err != nil {
			return nil, "", err
		}
	}
	if err := l.queueRecoveryDirective(rec); err != nil {
		return nil, "", err
	}
	return args, lost, nil
}

// landsAlone reports whether a dormant session is cleaned up by itself: at once on any exit, a death by a signal, a gone pane
// or after ym kill. A session whose pane went while its agent ran, as a restart of the host leaves it, or a goal's agent whose
// pane went without ym kill, is resumed instead; one ym only saw running elsewhere stays revivable from the board for seenKeep.
func landsAlone(rec launch.Record, state string, now time.Time, work func(session, parent string) bool) bool {
	switch {
	case state == "running", state == core.LaunchUnknown:
		return false
	case !rec.Seen.IsZero():
		return now.Sub(rec.Seen) >= seenKeep
	case !rec.Killed.IsZero():
		return true
	case state == "gone" && (rec.Revive || rec.Running || work(rec.Session, rec.Parent)):
		return false
	}
	return true
}

// Dormant lists the launched sessions whose agents no longer run. It reads records and tmux only; landing is Sweep's, in ym serve.
func (l launcher) Dormant() []core.Dormant {
	all, _ := l.records.All()
	panes, listErr := l.srv.Panes()
	var out []core.Dormant
	var down []launch.Record
	for _, rec := range all {
		if rec.IsLanded() {
			continue
		}
		st := stateIn(panes, listErr, rec)
		if lost := codeGone(rec); lost != "" && st == "gone" && rec.Killed.IsZero() {
			st = lost
		} else if st == "gone" && !rec.Seen.IsZero() {
			st = "ended outside ym"
		}
		if st != "running" && st != core.LaunchUnknown {
			out = append(out, core.Dormant{Key: rec.Key, Harness: rec.Harness, Profile: rec.Profile, ConfigRoot: rec.ConfigRoot, Session: rec.Session, Parent: rec.Parent, Cwd: rec.Worktree.Path,
				RepoKey: cleanDir(rec.Worktree.GitDir), Branch: rec.Worktree.Branch, Title: oneLine(rec.Prompt), State: st, Started: rec.Started, Unreadable: unreadable.of(rec)})
			down = append(down, rec)
		}
	}
	unreadable.refresh(down)
	return out
}

// Sweep cleans up every dormant launch the board saw stopped, in seen by key with its state, that lands alone: one that loses
// nothing lands, the rest end as a kill does, their work bundled first, so ym revive brings them back. A cleanup that refuses,
// as when git fails, is recorded and not tried again until the worktree changes; one a process works in waits for it to leave.
func (l launcher) Sweep(seen map[string]string) error {
	all, err := l.records.All()
	if err != nil {
		return err
	}
	dirs := sync.OnceValue(cwds)
	work := sync.OnceValue(l.goalWork)
	keep := func(session, parent string) bool { return work()(session, parent) }
	handoffs := l.handoffs()
	var errs []error
	for _, rec := range all {
		if rec.Repo == "" && rec.Worktree.GitDir != "" {
			if _, err := os.Stat(rec.Worktree.GitDir); err == nil {
				rec.Repo = core.RepoID(rec.Worktree.GitDir)
				l.saveRead(rec)
			}
		}
		was, ok := seen[rec.Key]
		if !rec.Seen.IsZero() {
			was, ok = "gone", true
		}
		if rec.IsLanded() || !ok || !landsAlone(rec, was, time.Now(), keep) {
			continue
		}
		_, st := l.state(rec)
		if !landsAlone(rec, st, time.Now(), keep) {
			continue
		}
		if pendingHandoff(handoffs[rec.Key], rec) {
			continue
		}
		if rec.Blocked != "" && rec.Stamp == launch.Stamp(rec.Worktree.Path) {
			continue
		}
		if err = l.unused(rec, dirs); err != nil {
			continue
		}
		// Serve's pass moves on from a record another process is ending, and looks again next pass.
		unlock, free, lockErr := l.tryEnd(rec.Key)
		if lockErr != nil {
			errs = append(errs, lockErr)
			continue
		}
		if !free {
			continue
		}
		now, ok := l.records.Find(rec.Key)
		if !ok || now.IsLanded() {
			unlock()
			continue
		}
		rec = now
		if rec.Adopted {
			_, err = l.land(rec)
		} else {
			_, err = l.endHeld(rec, "", st+", cleaned up by ym serve; ym revive "+rec.Key+" restores it")
		}
		if err == nil {
			unlock()
			continue
		}
		rec, _ = l.records.Find(rec.Key)
		rec.Blocked, rec.Stamp = err.Error(), launch.Stamp(rec.Worktree.Path)
		errs = append(errs, l.records.Save(rec))
		unlock()
		if !errors.As(err, &unlandable{}) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// goalWork reports which sessions work under a goal, none without a core to read goals from.
func (l launcher) goalWork() func(session, parent string) bool {
	if l.core == nil {
		return func(string, string) bool { return false }
	}
	work := l.core.GoalWork()
	return func(session, parent string) bool {
		_, ok := work(session, parent)
		return ok
	}
}

func (l launcher) Revive(key string) (string, error) {
	if l.core != nil && l.core.OrgRef(key) {
		return l.ReviveGoal(key)
	}
	rec, err := l.find(key)
	if err != nil {
		return l.remote(err, key, "revive")
	}
	if rec.Moved != "" && l.core != nil {
		return l.core.RunRemote(rec.Moved, "revive", rec.Key)
	}
	return l.revive(rec)
}

// ReviveGoal brings back the goal or chief ref names and every session its kill or close ended, worktrees and work included.
func (l launcher) ReviveGoal(ref string) (string, error) {
	m, err := l.core.ReopenGoal(ref)
	if err != nil {
		return "", err
	}
	all, err := l.records.All()
	if err != nil {
		return "", err
	}
	n := 0
	var errs []error
	for _, rec := range all {
		if rec.Goal != m.ID || !rec.IsLanded() {
			continue
		}
		if rec.Moved != "" {
			if _, err := l.core.RunRemote(rec.Moved, "revive", rec.Key); err != nil {
				errs = append(errs, err)
			} else {
				n++
			}
			continue
		}
		if _, err := l.revive(rec); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return fmt.Sprintf("revived %s with %d sessions", m.Label(), n), errors.Join(errs...)
}

func cleanDir(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func reviveCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var selected string
	var anyway bool
	cmd := &cobra.Command{
		Use: "revive <key|session>",
		Short: ("Resume an exited or landed session, or one ym saw running elsewhere, in its directory, recreating the worktree and branch " +
			"when they are gone, from another clone when its own is gone, else as an empty directory holding only the conversation"),
		Args: cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			l, err := newLauncher(e.core.StateDir)
			if err != nil {
				return err
			}
			l.core = e.core
			l.anyway = anyway
			var msg string
			if selected != "" {
				msg, err = l.ReviveProfile(args[0], selected)
			} else {
				msg, err = l.Revive(args[0])
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		}),
	}
	cmd.Flags().StringVar(&selected, "profile", "", "resume using this subscription profile")
	cmd.Flags().BoolVar(&anyway, "anyway", false, "resume onto a login ym records as out of its subscription limit, when it reset early")
	return cmd
}

// unlandable is land's refusal while removing the worktree would lose work.
type unlandable struct{ key, path, reason string }

func (u unlandable) Error() string {
	return fmt.Sprintf("not landing %s: %s %s", u.key, u.path, u.reason)
}

// End closes rec's pane and removes its worktree, bundling first the work no remote holds so ym revive restores it.
func (l launcher) End(ref, goal string) (string, error) {
	rec, err := l.find(strings.TrimPrefix(ref, "launch:"))
	if err != nil {
		return l.remote(err, ref, "kill", "--yes")
	}
	if rec.IsLanded() {
		return fmt.Sprintf("%s already ended %s", rec.Key, rec.Landed.Format(time.DateTime)), nil
	}
	return l.end(rec, goal, "killed")
}

// endWait bounds waiting on another process ending or reviving the same record; an end with a hung remote takes over a minute.
var endWait = 5 * time.Minute

func (l launcher) endLock(key string) (*os.File, error) {
	dir := filepath.Join(filepath.Dir(l.records.Dir), "end-locks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, key+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
}

// tryEnd takes the lock ending or reviving the record key holds, which a holder's death releases; free is false while another holds it.
func (l launcher) tryEnd(key string) (unlock func(), free bool, err error) {
	f, err := l.endLock(key)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, false, nil
	}
	return func() { f.Close() }, true, nil
}

// waitEnd takes the lock tryEnd does, waiting up to endWait and saying so.
func (l launcher) waitEnd(key string) (func(), error) {
	deadline := time.Now().Add(endWait)
	for said := false; ; time.Sleep(100 * time.Millisecond) {
		unlock, free, err := l.tryEnd(key)
		if err != nil || free {
			return unlock, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("another ym is still ending or reviving %s after %s; try again", key, endWait)
		}
		if !said {
			said = true
			line := "waiting for another ym ending or reviving " + key
			if l.core != nil && l.core.Log != nil {
				l.core.Log(line)
			} else {
				fmt.Fprintln(os.Stderr, line)
			}
		}
	}
}

// saveRead saves rec, read a while ago, unless an end holds its lock or has since landed it or changed what it bundled.
func (l launcher) saveRead(rec launch.Record) error {
	unlock, free, err := l.tryEnd(rec.Key)
	if err != nil || !free {
		return err
	}
	defer unlock()
	if now, ok := l.records.Find(rec.Key); ok && (now.IsLanded() != rec.IsLanded() || now.Recovery != rec.Recovery || !slices.Equal(now.Shelved, rec.Shelved)) {
		return nil
	}
	return l.records.Save(rec)
}

// end is endHeld under the record's lock, on the record as it stands once the lock is held: an end that lost the race is done.
func (l launcher) end(rec launch.Record, goal, why string) (string, error) {
	unlock, err := l.waitEnd(rec.Key)
	if err != nil {
		return "", err
	}
	defer unlock()
	now, ok := l.records.Find(rec.Key)
	if !ok {
		return "", fmt.Errorf("%s: %w", rec.Key, core.ErrNotFound)
	}
	if now.IsLanded() {
		return fmt.Sprintf("%s already ended %s", now.Key, now.Landed.Format(time.DateTime)), nil
	}
	return l.endHeld(now, goal, why)
}

// endHeld closes rec's pane, bundles the worktree's work no remote holds, removes the worktree unless gc would keep it for what it
// holds, and marks rec landed for why. A worktree that stays is gc's from then on, whatever the record says.
func (l launcher) endHeld(rec launch.Record, goal, why string) (string, error) {
	if err := l.srv.Kill(tmux.SessionName(rec.Key)); err != nil {
		return "", err
	}
	kept, stays := "", ""
	if _, err := os.Stat(rec.Worktree.Path); err == nil && !rec.Adopted && rec.Worktree.GitDir != "" {
		if head := launch.Head(rec.Worktree.Path); head != "" {
			rec.Head = head
		}
		if keep, reason := launch.Pinned(rec.Worktree.Path); keep != "" {
			stays = reason
		}
		if rec.Recovery != (launch.Recovery{}) {
			original := rec.Recovery
			earlier, err := original.Shelve(rec.Worktree.GitDir, rec.Key)
			if err != nil {
				return "", fmt.Errorf("keep the earlier work of %s: %w", rec.Key, err)
			}
			rec.Shelved, rec.Recovery = append(rec.Shelved, earlier), launch.Recovery{}
			if err := l.records.Save(rec); err != nil {
				return "", err
			}
			if err := original.Release(rec.Worktree.GitDir, rec.Key); err != nil {
				return "", err
			}
		}
		// A worktree that stays keeps its work whether or not the bundle could take it.
		if rec.Recovery, err = launch.Stash(rec.Worktree.Path, rec.Key, l.recoveryDir()); err != nil {
			if stays == "" {
				return "", fmt.Errorf("keep the work of %s before removing %s: %w", rec.Key, rec.Worktree.Path, err)
			}
			rec.Recovery = launch.Recovery{}
		}
		if stays == "" {
			if err := launch.Discard(rec.Worktree); err != nil {
				return "", err
			}
			if rec.Recovery == (launch.Recovery{}) {
				launch.DropMerged(filepath.Dir(rec.Worktree.GitDir), rec.Worktree.Branch, l.squash)
			}
		}
		if rec.Recovery != (launch.Recovery{}) && stays == "" {
			kept = fmt.Sprintf(", kept %s", core.Toll{Commits: rec.Recovery.Commits, Files: rec.Recovery.Files}.Work())
		}
	} else if _, err := os.Stat(rec.Worktree.GitDir); err == nil && rec.Worktree.GitDir != "" {
		if err := launch.Prune(rec.Worktree.GitDir); err != nil {
			return "", err
		}
	}
	rec.Goal = goal
	if stays != "" {
		why += ", worktree stays: " + stays
	}
	if err := l.landed(rec, why); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("killed %s%s; ym revive %s brings it back", rec.Key, kept, rec.Key)
	if stays != "" {
		msg += fmt.Sprintf("%s%s until ym gc can remove it: %s", core.WorktreeStaysAt, rec.Worktree.Path, stays)
	}
	return msg, nil
}

// Weigh is what End would take on the launched session ref names: its worktree and the work in it no remote holds.
func (l launcher) Weigh(ref string) (core.Toll, error) {
	rec, err := l.records.Lookup(strings.TrimPrefix(ref, "launch:"))
	if err != nil {
		return core.Toll{}, err
	}
	if rec.IsLanded() || rec.Adopted || rec.Worktree.GitDir == "" {
		return core.Toll{}, nil
	}
	if _, err := os.Stat(rec.Worktree.Path); err != nil {
		return core.Toll{}, nil
	}
	t, err := launch.Weigh(rec.Worktree.Path)
	return core.Toll{Worktrees: 1, Commits: t.Commits, Files: t.Files}, err
}

func (l launcher) recoveryDir() string { return filepath.Join(filepath.Dir(l.records.Dir), "recovery") }

func (l launcher) SessionStopped(id string) error {
	rec, ok := l.records.Find(id)
	if !ok || rec.IsLanded() {
		return nil
	}
	rec.Killed, rec.OwnStop = time.Now(), false
	return l.records.Save(rec)
}

// OwnStopped marks a stop ym made itself, leaving any mark an owner already made standing.
func (l launcher) OwnStopped(id string) error {
	rec, ok := l.records.Find(id)
	if !ok || rec.IsLanded() || !rec.Killed.IsZero() && !rec.OwnStop {
		return nil
	}
	rec.Killed, rec.OwnStop = time.Now(), true
	return l.records.Save(rec)
}

// landed keeps rec marked landed so ym revive can bring it back, and appends the landing to the landing log.
func (l launcher) landed(rec launch.Record, why string) error {
	rec.Landed = time.Now()
	if err := l.records.Save(rec); err != nil {
		return err
	}
	if l.core != nil {
		if err := l.core.StopSession(core.Dormant{Key: rec.Key, Session: rec.Session}.ID()); err != nil {
			return err
		}
	}
	if l.landings == "" {
		return nil
	}
	return launch.Log(l.landings, launch.Landing{At: rec.Landed, Key: rec.Key, Harness: rec.Harness, Session: rec.Session,
		Worktree: rec.Worktree, Head: rec.Head, Why: why})
}

// forget ends a launched session and drops its record, leaving its worktree and branch as they are.
func (l launcher) forget(rec launch.Record) {
	l.srv.Kill(tmux.SessionName(rec.Key))
	l.records.Delete(rec.Key)
	if l.core != nil {
		l.core.StopSession(core.Dormant{Key: rec.Key, Session: rec.Session}.ID())
	}
}

// unused refuses while a process in dirs works in rec's worktree.
func (l launcher) unused(rec launch.Record, dirs func() []string) error {
	if !rec.Adopted {
		if path, err := filepath.EvalSymlinks(rec.Worktree.Path); err == nil {
			if user := launch.Inside(path, dirs()); user != "" {
				return unlandable{rec.Key, rec.Worktree.Path, "has a process working in " + user}
			}
		}
	}
	return nil
}

func (l launcher) land(rec launch.Record) (string, error) {
	if rec.Adopted {
		if err := l.srv.Kill(tmux.SessionName(rec.Key)); err != nil {
			return "", err
		}
		if err := l.landed(rec, "adopted"); err != nil {
			return "", err
		}
		return fmt.Sprintf("landed %s; %s was not ym's, so it stays", rec.Key, rec.Worktree.Path), nil
	}
	why := "worktree already gone"
	_, statErr := os.Stat(rec.Worktree.Path)
	if statErr == nil {
		g, err := launch.State(rec.Worktree.Path, l.squash)
		if err != nil {
			return "", err
		}
		ok, reason := g.Landable()
		if !ok {
			return "", unlandable{rec.Key, rec.Worktree.Path, reason}
		}
		why = reason
		if head := launch.Head(rec.Worktree.Path); head != "" {
			rec.Head = head
		}
	}
	if err := l.srv.Kill(tmux.SessionName(rec.Key)); err != nil {
		return "", err
	}
	if statErr == nil {
		if err := launch.Remove(rec.Worktree); err != nil {
			return "", err
		}
	}
	if err := l.landed(rec, why); err != nil {
		return "", err
	}
	kept := "kept"
	if rec.Worktree.GitDir != "" {
		if gone, err := launch.DropMerged(filepath.Dir(rec.Worktree.GitDir), rec.Worktree.Branch, l.squash); err != nil {
			kept = "kept: " + err.Error()
		} else if gone {
			kept = "deleted, merged into " + launch.Base(filepath.Dir(rec.Worktree.GitDir))
		}
	}
	return fmt.Sprintf("landed %s (%s); branch %s %s", rec.Key, why, rec.Worktree.Branch, kept), nil
}

// resumeWatchCmd answers Codex's "open in another app" notice with its own retry key. Codex's shared app-server keeps a quit
// client's thread loaded for a minute, and a resume whose -c overrides differ from that load is refused until it unloads.
func resumeWatchCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "resume-watch <tmux-session>",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			srv := tmux.NewServer()
			end, seen := time.Now().Add(15*time.Second), false
			for ; time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
				p, err := srv.Pane(args[0])
				if err != nil || p.Dead {
					return nil
				}
				screen, err := srv.Screen(core.Handle{ID: p.ID})
				if err != nil || !codex.OpenElsewhere(screen) {
					continue
				}
				if !seen {
					end, seen = time.Now().Add(90*time.Second), true
				}
				if err := srv.Keys(p.ID, "r"); err != nil {
					return err
				}
				time.Sleep(2 * time.Second)
			}
			return nil
		},
	}
}

// remote runs ym verb ref on the host ref names when no launch here matches it, else returns err.
func (l launcher) remote(err error, ref string, verb ...string) (string, error) {
	if l.core == nil || !errors.Is(err, core.ErrNotFound) {
		return "", err
	}
	host, rest, ok := l.core.RemoteSession(ref)
	if !ok {
		return "", err
	}
	return l.core.RunRemote(host, append(verb, rest)...)
}

func (l launcher) ReviveProfile(ref, id string) (string, error) {
	if l.core != nil {
		if host, rest, ok := l.core.RemoteSession(ref); ok {
			return l.core.RunRemote(host, "revive", rest, "--profile", id)
		}
	}
	rec, err := l.find(ref)
	if err != nil {
		return "", err
	}
	if profile.ID(rec.Profile) == profile.ID(id) {
		return l.revive(rec)
	}
	return l.SwitchProfile(ref, id)
}

func (l launcher) EndAssignment(id, goal string) (string, error) {
	all, err := l.records.All()
	if err != nil {
		return "", err
	}
	for _, rec := range all {
		if rec.Assignment == id {
			return l.End(rec.Key, goal)
		}
	}
	return "", core.ErrNotFound
}
