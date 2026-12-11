package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/host/tmux"
	"github.com/project-kikkuli/yamnaya/internal/intake"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/project-kikkuli/yamnaya/internal/proc"
	"github.com/project-kikkuli/yamnaya/internal/slot"
	"github.com/project-kikkuli/yamnaya/internal/tui"
	"github.com/project-kikkuli/yamnaya/internal/usage"
	"github.com/spf13/cobra"
)

func serveCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var once bool
	var interval time.Duration
	var discover bool
	var briefs string
	var wait bool
	cmd := &cobra.Command{Use: "serve", Short: "Reconcile items, pull requests and idle agents independently of the terminal", Args: cobra.NoArgs, RunE: with(func(e *env, cmd *cobra.Command, args []string) (err error) {
		os.Unsetenv(tui.RestartedEnv)
		scrubAgentEnv()
		var log *serveLog
		if dir, dirErr := stateDir(); dirErr == nil {
			if log = openServeLog(cmd.ErrOrStderr(), filepath.Join(dir, "work-service.log")); log != nil {
				cmd.SetOut(log)
				cmd.SetErr(log)
				defer func() {
					if err != nil && !errors.Is(err, tui.ErrRestart) {
						fmt.Fprintln(log, "ym:", err)
						err = loggedError{err}
					}
					log.Close()
				}()
			}
		}
		if interval <= 0 {
			return fmt.Errorf("interval must be positive")
		}
		e.core.Slots = nil
		if !discover {
			e.core.Harnesses = nil
			e.core.Procs = func() ([]proc.Proc, error) { return nil, nil }
			e.core.PRs, e.core.Landings = nil, nil
		}
		dir, err := stateDir()
		if err != nil {
			return err
		}
		meter := usage.New(dir)
		defer meter.Close()
		e.core.Meter = meter
		if l, ok := e.core.Launches.(launcher); ok {
			l.statuses = &statusChecks{}
			defer l.statuses.Close()
			e.core.Launches = l
			e.core.SignedOut = l.signedOut
		}
		self, _ := os.Executable()
		started, _ := os.Stat(self)
		lockPath := filepath.Join(dir, "work-service.lock")
		lock := inheritedServeLock(lockPath)
		if lock == nil {
			if lock, err = os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600); err != nil {
				return err
			}
			how := syscall.LOCK_EX | syscall.LOCK_NB
			if wait {
				how = syscall.LOCK_EX
			}
			if err = syscall.Flock(int(lock.Fd()), how); err != nil {
				lock.Close()
				if log != nil {
					return nil
				}
				return fmt.Errorf("work service already running: %w", err)
			}
		}
		defer lock.Close()
		defer lock.Truncate(0)
		if err = lock.Truncate(0); err == nil {
			_, err = lock.WriteAt([]byte(strconv.Itoa(os.Getpid())), 0)
		}
		if err != nil {
			return err
		}
		runID := uuid.NewString()
		if err := writeHeartbeat(dir, runID, nil, time.Now()); err != nil {
			return err
		}
		e.core.Log = func(line string) { fmt.Fprintln(cmd.ErrOrStderr(), line) }
		launch.GitLimit = 5 * time.Minute
		ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		if discover && !once {
			if l, ok := e.core.Launches.(launcher); ok {
				// the slot pool follows the home, not YAMNAYA_STATE_DIR, so a scoped serve would overwrite the machine's overload.json
				if core.DefaultStateDir(dir) {
					pool, err := slot.Machine()
					if err != nil {
						return err
					}
					stopped := make(chan struct{})
					go func() { defer close(stopped); watchPressure(ctx, l, pool, cmd.ErrOrStderr()) }()
					defer func() { cancel(); <-stopped }()
				}
				if core.WatchesDisk(dir) {
					watched := make(chan struct{})
					go func() { defer close(watched); watchDisk(ctx, l, dir, cmd.ErrOrStderr()) }()
					defer func() { cancel(); <-watched }()
				} else if why, broken := core.DiskWatchOff(dir); broken {
					if err := noteWatchOff(dir, why, cmd.ErrOrStderr(), fileWatchOff); err != nil {
						fmt.Fprintln(cmd.ErrOrStderr(), "disk:", err)
					}
				}
			}
		}
		upgraded := make(chan bool, 1)
		if !once {
			go monitorWorkService(ctx, cancel, dir, started, upgraded)
		}
		gh := intake.New()
		reviews := reviewPoll{fetch: gh.Requests, authored: gh.Authored, every: 5 * time.Minute}
		linear := &linearPoll{dir: dir, every: 5 * time.Minute}
		docs := &docSweeper{dir: dir, every: 3 * time.Minute, recheck: 15 * time.Minute, pace: 350 * time.Millisecond, api: os.Getenv("YAMNAYA_NOTION_API")}
		if !once {
			go relayLoop(ctx, e.core, interval, cmd.ErrOrStderr())
		}
		if discover && !once {
			go docs.run(ctx, e.core.Store, cmd.ErrOrStderr())
			go linear.run(ctx, e.core.Store, cmd.ErrOrStderr())
			go func() {
				if n, err := e.core.SettleItemFroms(); err != nil || n > 0 {
					fmt.Fprintf(cmd.ErrOrStderr(), "settled %d items' from lines: %v\n", n, err)
				}
				if err := e.core.LearnHostNames(); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "host names: %v\n", err)
				}
				if n, err := e.core.SettleClosures(); err != nil || n > 0 {
					fmt.Fprintf(cmd.ErrOrStderr(), "settled %d closes: %v\n", n, err)
				}
			}()
		}
		last := time.Now()
		var snapshot boardSnapshot
		// stale is the last warning logged that a newer ym is first on PATH, so each is logged once.
		stale := ""
		site := &briefSite{core: e.core, public: core.BriefsURL()}
		if briefs != "" && !once {
			go func() {
				if err := site.listen(ctx, briefs); err != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), err)
				}
			}()
		}
		cycle := func() error {
			if at := time.Now(); at.Round(0).Sub(last.Round(0))-at.Sub(last) > time.Minute {
				e.core.Woke = at
			}
			last = time.Now()
			if discover && once {
				if err := linear.poll(ctx, e.core.Store, true); err != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), "Linear:", err)
				}
				if err := docs.sweep(ctx, e.core.Store); err != nil {
					return errSweep{err}
				}
			}
			err := servePass(e.core, site.observe, func(b core.Board) {
				if err := snapshot.write(e.core, dir, b); err != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), "board snapshot:", err)
				}
			})
			if discover {
				err = errors.Join(err, reviews.poll(ctx, e.core), docSweepErrors(e.core.Store))
			}
			if once {
				err = errors.Join(err, relayHosts(ctx, e.core))
				pushes.wg.Wait()
				pools.wg.Wait()
			}
			return err
		}
		if once {
			err := cycle()
			var sweep errSweep
			if errors.As(err, &sweep) {
				return sweep.err
			}
			if abandoned(dir) {
				return endAbandoned(e.core, dir, cmd.ErrOrStderr())
			}
			if writeErr := writeHeartbeat(dir, runID, err, time.Time{}); writeErr != nil {
				return writeErr
			}
			return err
		}
		// The pass runs off this loop, so a slow git or ssh inside it never holds up the heartbeat or a signal.
		cycles := make(chan error, 1)
		busy := time.Now()
		go func() { cycles <- cycle() }()
		beat := time.NewTicker(interval)
		defer beat.Stop()
		var lastErr error
		var next <-chan time.Time
		for {
			select {
			case <-ctx.Done():
				if !busy.IsZero() {
					select {
					case <-cycles:
					case <-time.After(2 * time.Second):
					}
				}
				select {
				case changed := <-upgraded:
					if changed {
						if label, kept := keptServe(); kept && os.Getenv("XPC_SERVICE_NAME") != label {
							fmt.Fprintln(cmd.ErrOrStderr(), "ym serve hands over to launchd's", label, "for the new ym")
							return kickstart(label)
						}
						if err := keepServeLockAcrossExec(lock); err != nil {
							fmt.Fprintln(cmd.ErrOrStderr(), "ym serve restarts without its lock:", err)
						}
						return tui.ErrRestart
					}
				default:
				}
				return nil
			case err := <-cycles:
				busy, lastErr = time.Time{}, err
				if abandoned(dir) {
					return endAbandoned(e.core, dir, cmd.ErrOrStderr())
				}
				if writeErr := writeHeartbeat(dir, runID, err, busy); writeErr != nil {
					return writeErr
				}
				if err != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), err)
				}
				if warning := tui.StaleWarning(self, started); warning != stale {
					if stale = warning; stale != "" {
						fmt.Fprintln(cmd.ErrOrStderr(), "ym serve:", stale)
					}
				}
				next = time.After(interval)
			case <-next:
				next, busy = nil, time.Now()
				go func() { cycles <- cycle() }()
			case <-beat.C:
				if abandoned(dir) {
					return endAbandoned(e.core, dir, cmd.ErrOrStderr())
				}
				if !busy.IsZero() {
					if writeErr := writeHeartbeat(dir, runID, lastErr, busy); writeErr != nil {
						return writeErr
					}
				}
			}
		}
	})}
	cmd.Flags().BoolVar(&once, "once", false, "reconcile once and exit")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for a ym serve already running to exit, then take over, instead of exiting")
	cmd.Flags().BoolVar(&discover, "discover", true, "discover native sessions on this host")
	cmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "background reconciliation cadence")
	cmd.Flags().StringVar(&briefs, "briefs", core.BriefsAddr(), "address to serve goal and chief briefs on; empty serves none")
	return cmd
}

// relayLoop syncs with the other hosts every interval on its own, as a host that does not answer holds a round trip for minutes and
// the serve pass must not wait on it.
func relayLoop(ctx context.Context, c *core.Core, interval time.Duration, log io.Writer) {
	for {
		if err := relayHosts(ctx, c); err != nil {
			fmt.Fprintln(log, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

var servePass = serveCycle

// serveCycle is one pass of ym serve; each of seen gets the board it worked from.
func serveCycle(c *core.Core, seen ...func(core.Board)) error {
	b, err := c.Board()
	if err != nil {
		return err
	}
	for _, f := range seen {
		f(b)
	}
	if _, err = c.Redeliver(b); err != nil {
		return err
	}
	var failures []error
	if _, err = c.RefreshPRs(b); err != nil {
		failures = append(failures, err)
	}
	if err = c.CloseMergedAsks(b); err != nil {
		failures = append(failures, err)
	}
	if err = c.RouteDocs(b); err != nil {
		failures = append(failures, err)
	}
	if l, ok := c.Launches.(launcher); ok {
		failures = append(failures, l.RecoverProfiles(b), l.Failover(b), l.ChiefWorkspaces(b), l.unstall(time.Now()))
	}
	failures = append(failures, c.Loop(b))
	return errors.Join(append(failures, c.Brief(b))...)
}

// reviewPoll asks GitHub for the owner's personal review requests and open pull requests at most once per every.
type reviewPoll struct {
	fetch    func(context.Context) ([]intake.Request, error)
	authored func(context.Context) ([]intake.Request, error)
	every    time.Duration
	last     time.Time
}

// poll reads the owner's review requests and pull requests on every host, so each host's Needs You lists them.
func (r *reviewPoll) poll(ctx context.Context, c *core.Core) error {
	if time.Since(r.last) < r.every {
		return nil
	}
	r.last = time.Now()
	var errs []error
	if reqs, err := r.fetch(ctx); err != nil {
		errs = append(errs, err)
	} else {
		out := make([]core.ReviewRequest, len(reqs))
		for i, q := range reqs {
			out[i] = core.ReviewRequest{URL: q.URL, Updated: q.Updated, Title: q.Title, Author: q.Author}
		}
		errs = append(errs, c.Store.SyncReviews(out))
	}
	if prs, err := r.authored(ctx); err != nil {
		errs = append(errs, err)
	} else {
		out := map[string]string{}
		for _, q := range prs {
			out[q.URL] = q.Title
		}
		errs = append(errs, c.Store.SyncAuthored(out))
	}
	return errors.Join(errs...)
}

// ensureWorkService starts ym serve unless it runs, or YAMNAYA_NO_SERVE=1 keeps this command from starting it.
func ensureWorkService() error {
	if os.Getenv("YAMNAYA_NO_SERVE") == "1" {
		return nil
	}
	dir, err := stateDir()
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "work-start.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil
	}
	return startWorkService()
}

// serveLockFree reports whether no serve holds dir's lock, emptying the pid a serve that ended without exiting cleanly left in it.
func serveLockFree(dir string) (bool, error) {
	lock, err := os.OpenFile(filepath.Join(dir, "work-service.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false, nil
	}
	return true, lock.Truncate(0)
}

// startWorkService starts ym serve when none holds its lock: through launchd when it keeps one for this state directory, so there
// is only ever that serve, else detached and without the calling agent's environment.
func startWorkService() error {
	dir, err := stateDir()
	if err != nil {
		return err
	}
	if free, err := serveLockFree(dir); err != nil || !free {
		return err
	}
	if label, kept := keptServe(); kept {
		return kickstart(label)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(dir, "work-service.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	p := exec.Command(self, "serve")
	p.Env = tmux.AgentEnv(os.Environ())
	p.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	p.Stdout, p.Stderr = log, log
	if err = p.Start(); err != nil {
		return err
	}
	return p.Process.Release()
}

// abandoned reports whether dir is a state directory other than the owner's that was deleted, as a finished rehearsal deletes its own.
// It reads the database file, the one file a running serve never writes anew: every cycle rewrites others and recreates dir for them.
func abandoned(dir string) bool {
	if core.DefaultStateDir(dir) {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, "ym.db"))
	return errors.Is(err, fs.ErrNotExist)
}

// endAbandoned ends the agents ym launched for a deleted state directory, unless they share the owner's tmux server, then stops serving it.
func endAbandoned(c *core.Core, dir string, log io.Writer) error {
	l, ok := c.Launches.(launcher)
	if !ok || l.srv.Socket == tmux.Server {
		fmt.Fprintf(log, "%s was deleted; ym serve stops\n", dir)
		return nil
	}
	fmt.Fprintf(log, "%s was deleted; ym serve ends tmux -L %s and its agents, then stops\n", dir, l.srv.Socket)
	return l.srv.KillServer()
}

// errSweep is a document sweep failure, which ends a serve --once before it records a heartbeat.
type errSweep struct{ err error }

func (e errSweep) Error() string { return e.err.Error() }

// writeHeartbeat records that this serve is alive with its last pass's error, and since when a pass still running has run.
func writeHeartbeat(dir, runID string, err error, busy time.Time) error {
	beat := map[string]any{"pid": os.Getpid(), "run_id": runID, "at": time.Now().UTC(), "error": ""}
	if err != nil {
		beat["error"] = err.Error()
	}
	if !busy.IsZero() {
		beat["pass_since"] = busy.UTC()
	}
	raw, _ := json.Marshal(beat)
	if err := os.WriteFile(filepath.Join(dir, "work-service.json.new"), raw, 0600); err != nil {
		return err
	}
	return os.Rename(filepath.Join(dir, "work-service.json.new"), filepath.Join(dir, "work-service.json"))
}
