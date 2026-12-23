// Package cli wires the adapters into core and exposes the ym commands.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/buildinfo"
	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/gh"
	"github.com/project-kikkuli/yamnaya/internal/harness/agy"
	"github.com/project-kikkuli/yamnaya/internal/harness/claude"
	"github.com/project-kikkuli/yamnaya/internal/harness/codex"
	"github.com/project-kikkuli/yamnaya/internal/health"
	"github.com/project-kikkuli/yamnaya/internal/host/app"
	"github.com/project-kikkuli/yamnaya/internal/host/tmux"
	"github.com/project-kikkuli/yamnaya/internal/proc"
	"github.com/project-kikkuli/yamnaya/internal/profile"
	"github.com/project-kikkuli/yamnaya/internal/progress"
	"github.com/project-kikkuli/yamnaya/internal/slot"
	"github.com/project-kikkuli/yamnaya/internal/tui"
	"github.com/project-kikkuli/yamnaya/internal/usage"
)

// Wire builds a core with every adapter and the store at path.
func Wire(path string) (*core.Core, error) {
	st, err := core.OpenStore(path)
	if err != nil {
		return nil, err
	}
	cl := &profileHarness{name: claude.Name, dir: filepath.Dir(path), cache: st}
	cx := &profileHarness{name: codex.Name, dir: filepath.Dir(path), cache: st}
	if _, err := profile.Load(filepath.Dir(path)); err != nil {
		st.Close()
		return nil, err
	}
	srv := tmux.NewServer()
	c := &core.Core{
		ProfileList: func() []core.LoginProfile {
			ps, _ := profile.Load(filepath.Dir(path))
			var out []core.LoginProfile
			limits := profileLimits(filepath.Dir(path))
			pref := profile.Preferred(filepath.Dir(path))
			for _, p := range ps {
				out = append(out, core.LoginProfile{Host: p.Host, State: profileStatus(p, limits), Harness: p.Harness, ID: p.ID, Label: p.Label, Account: p.Account,
					Root: p.Root, Default: profile.ID(pref[p.Harness]) == p.ID})
			}
			return out
		},
		LaunchAdmission: machineLaunchAdmission(filepath.Dir(path)),
		Store:           st,
		Scoped:          !core.DefaultStateDir(filepath.Dir(path)),
		Harnesses:       []core.Harness{cl, cx, agy.New(filepath.Dir(path))},
		Hosts:           []core.Host{tmux.New(), srv},
		Front:           app.New().Front,
		Procs:           proc.List,
		Git:             core.ReadGit,
		PRs:             gh.New(),
		Landings:        gh.New(),
		Port:            port,
		Roots:           core.RepoRoots,
		History:         readHistory,
		Ask:             health.Addressed,
		Measure:         func(p core.Project) (float64, bool) { return progress.Of(p).Fraction() },
		StateDir:        filepath.Dir(path),
		Notify:          ownerNotify(st, hostDesktop),
		Version:         sourceVersion,
		Built:           buildinfo.Time,
		PoolDigest:      func() string { return profile.PoolDigest(filepath.Dir(path)) },
		RunSelf:         runSelf,
		Slots:           slot.Machine,
		ThrottleDir:     slot.Dir,
		CPU:             slot.CPU,
		Mem:             slot.Mem,
	}
	if l, err := newLauncher(filepath.Dir(path)); err == nil {
		l.core, l.srv = c, srv
		if !c.Scoped {
			c.Namer = l.haikuName
		}
		c.Launches = l
		c.Worktrees = l.worktrees
		c.PreparePort = l.prepareProfilePort
		c.BackgroundSend = func(s core.Live, text string) error { _, err := l.sendFrom(s, text, false); return err }
	}
	return c, c.ScopeItems()
}

func readHistory() ([]core.Past, error) {
	cx := codex.New()
	return core.ReadPast(core.PastDirs{Claude: claude.New().Dir, Codex: cx.Home, CodexState: profile.SQLiteHome(cx.Home)})
}

type env struct {
	core    *core.Core
	session string
	project string
}

type runFunc func(e *env, cmd *cobra.Command, args []string) error

func NewRoot() *cobra.Command {
	e := &env{}
	root := &cobra.Command{
		Use:           "ym",
		Short:         "One screen for every Claude Code and Codex session and what needs you",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&e.session, "session", "", "act as this session id instead of the calling agent's")
	root.PersistentFlags().StringVarP(&e.project, "project", "p", "", "project key, name or session id (default: the calling agent's project)")
	with := func(run runFunc) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			path, err := core.DefaultStorePath()
			if err != nil {
				return err
			}
			c, err := Wire(path)
			if err != nil {
				return err
			}
			defer c.Store.Close()
			e.core = c
			c.Requester = func() string {
				cl, err := c.Calling(os.Getpid(), os.Getenv)
				if err != nil {
					return ""
				}
				return cl.Session
			}
			for i := range args {
				args[i] = c.Store.Unnicked(args[i])
			}
			if err := e.refuseOff(cmd); err != nil {
				return err
			}
			return run(e, cmd, args)
		}
	}
	remotes := func(show bool) func(runFunc) func(*cobra.Command, []string) error {
		return func(run runFunc) func(*cobra.Command, []string) error {
			return with(func(e *env, cmd *cobra.Command, args []string) error {
				if err := e.readRemotes(remoteWait, show); err != nil {
					return err
				}
				return run(e, cmd, args)
			})
		}
	}
	withHosts, routed := remotes(true), remotes(false)
	root.RunE = with(func(e *env, cmd *cobra.Command, args []string) error {
		if err := e.readRemotes(0, true); err != nil {
			return err
		}
		dir, err := stateDir()
		if err != nil {
			return err
		}
		m := usage.NewReader(dir)
		defer m.Close()
		e.core.Meter = m
		e.core.Health = healthText
		e.core.Warning = foreignWarning()
		e.core.Trouble = trouble()
		return tui.Run(e.core)
	})
	root.AddCommand(offCmds(with)...)
	root.AddCommand(throttleCmds(with)...)
	root.AddCommand(
		serveCmd(with),
		docsCmd(with),
		linearCmd(with),
		actionCmd(with),
		launchQueueCmd(with, routed),
		controlCmd(),
		serviceCmd(),
		slotCmd(),
		profilesCmd(with),
		mcpCmd(),
		goalCmd(with, withHosts),
		digestCmd(with),
		chiefCmd(with, withHosts),
		supervisorCmd(with, withHosts),
		itemCmd(with, routed),
		copyCmd(with, routed),
		phaseCmd(with),
		vibeCmd(with),
		themeCmd(with),
		notifyCmd(with),
		projectCmd(with),
		linkCmd(with),
		sessionsCmd(withHosts),
		boardCmd(with),
		backlogCmd(with),
		openCmd(routed),
		switchCmd(withHosts),
		newCmd(routed),
		reviveCmd(routed),
		gcCmd(with),
		diskCmd(with),
		killCmd(routed),
		killSelectionCmd(with),
		launchedCmd(with),
		linkLaunchCmd(with), workReceiveCmd(with), workAuthorizeCmd(with),
		adoptCmd(with),
		moveCmd(routed),
		arriveCmd(),
		sendCmd(routed),
		prReturnCmd(routed),
		waitingCmd(withHosts),
		sendHoldCmd(with),
		resumeWatchCmd(),
		installCmd(),
		updateCmd(runGo, os.Executable, restartInto),
		usageCmd(),
		healthCmd(),
		limitsCmd(),
		remoteCmd(),
		relayCmd(with),
		ownerHostCmd(with),
		attachRelayCmd(),
		repairCmd(),
		versionCmd(),
	)
	return root
}

// remoteWait is how long a one-shot command waits for a host ym remote reached; the board never waits.
const remoteWait = 8 * time.Second

// caller uses --session, else the harness's calling session from ancestry and Codex's thread environment.
// nicked writes to w with every host named by its nickname, for text a person or agent reads.
func (e *env) nicked(w io.Writer) io.Writer { return nickWriter{w, e.core.Store} }

// textOut is w nicked unless it carries JSON, whose host names other hosts route by.
func (e *env) textOut(w io.Writer, asJSON bool) io.Writer {
	if asJSON {
		return w
	}
	return e.nicked(w)
}

type nickWriter struct {
	w  io.Writer
	st *core.Store
}

func (n nickWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(n.w, n.st.Nicked(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (e *env) caller() (core.Caller, error) {
	if e.session != "" {
		return e.core.CallerOf(e.session)
	}
	c, err := e.core.Calling(os.Getpid(), os.Getenv)
	if errors.Is(err, core.ErrNotFound) {
		return c, fmt.Errorf("%w; run ym from inside a claude or codex session, or pass --session", err)
	}
	return c, err
}

// projectKey resolves --project, else the caller's project.
func (e *env) projectKey(b core.Board) (string, error) {
	if e.project != "" {
		return b.ProjectKey(e.project)
	}
	c, err := e.caller()
	if err != nil {
		return "", err
	}
	return b.ProjectOf(c.Session), nil
}
