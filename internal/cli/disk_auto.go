package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/disk"
	"github.com/project-kikkuli/yamnaya/internal/launch"
)

const (
	// autoFree and autoEvery are the automatic pass's defaults: it starts when a watched filesystem has under autoFree free, frees
	// caches back towards it, and runs at least every autoEvery.
	autoFree  = 0.30
	autoEvery = 24 * time.Hour
	// autoRetry is how long a low disk waits before another automatic pass, as one that fell short walks every worktree again.
	autoRetry = time.Hour
	// autoHandoff is how long a started pass has to take the lock before the watcher counts it lost and may start another.
	autoHandoff = 5 * time.Minute
	// autoFall is how far, as a share of the disk, free space must drop below what the last pass left before a low disk retries.
	autoFall = 0.01
	// autoWorktreeIdle is how long a worktree's HEAD, index and reflog go untouched before a pass may remove it.
	autoWorktreeIdle = time.Hour
	// autoBuildIdle is how long a build output goes unchanged before a pass removes it.
	autoBuildIdle = 3 * 24 * time.Hour
	// autoShown is how many freed and refused things the owner item names.
	autoShown = 5
)

// autoConfig is what the owner set for the automatic pass, kept in the state dir.
type autoConfig struct {
	Off       bool          `json:"off,omitempty"`
	Free      float64       `json:"free,omitempty"`
	Every     time.Duration `json:"every,omitempty"`
	BuildIdle time.Duration `json:"build_idle,omitempty"`
	// WorktreeIdle is how long a worktree's HEAD, index and reflog go untouched before a pass may remove it.
	WorktreeIdle time.Duration `json:"worktree_idle,omitempty"`
}

func autoConfigPath(dir string) string { return filepath.Join(dir, "disk-auto.json") }

func autoLogPath(dir string) string { return filepath.Join(dir, "disk-auto.log") }

// readAutoConfig is the saved settings with defaults for what is unset.
func readAutoConfig(dir string) autoConfig {
	var c autoConfig
	if raw, err := os.ReadFile(autoConfigPath(dir)); err == nil {
		json.Unmarshal(raw, &c)
	}
	c.Free = cmp.Or(c.Free, autoFree)
	c.Every = cmp.Or(c.Every, autoEvery)
	c.BuildIdle = cmp.Or(c.BuildIdle, autoBuildIdle)
	c.WorktreeIdle = cmp.Or(c.WorktreeIdle, autoWorktreeIdle)
	return c
}

func (c autoConfig) save(dir string) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	tmp := autoConfigPath(dir) + ".new"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, autoConfigPath(dir))
}

func (c autoConfig) String() string {
	if c.Off {
		return "automatic pass: off"
	}
	return fmt.Sprintf("automatic pass: on, below %.0f%% free and every %v; worktrees go after %v untouched, build outputs after %v unchanged", c.Free*100, c.Every, c.WorktreeIdle, c.BuildIdle)
}

// autoSummary is what the last automatic pass freed and refused, the largest of each by name. Freed is the free space the
// filesystems gained, as statfs says; Apparent adds up what du said of each thing removed, which clone blocks make overstate.
type autoSummary struct {
	At       time.Time `json:"at"`
	Freed    int64     `json:"freed"`
	Apparent int64     `json:"apparent"`
	Removed  int       `json:"removed"`
	// After is the lowest free share among the watched filesystems when the pass ended.
	After   float64  `json:"after,omitempty"`
	Refused int      `json:"refused"`
	Top     []string `json:"top,omitempty"`
	Kept    []string `json:"kept,omitempty"`
	freed   []disk.Item
	kept    []disk.Item
}

func (s *autoSummary) add(it disk.Item) {
	if it.Kept != "" {
		s.Refused++
		s.kept = append(s.kept, it)
		return
	}
	s.Removed++
	s.Apparent += it.Bytes
	s.freed = append(s.freed, it)
}

// close names the largest freed and refused things.
func (s *autoSummary) close() {
	largest := func(a, b disk.Item) int { return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(a.Path, b.Path)) }
	slices.SortFunc(s.freed, largest)
	slices.SortFunc(s.kept, largest)
	for _, it := range s.freed[:min(autoShown, len(s.freed))] {
		s.Top = append(s.Top, fmt.Sprintf("%s %s apparent (%s)", it.Path, disk.Bytes(it.Bytes), it.Rule))
	}
	for _, it := range s.kept[:min(autoShown, len(s.kept))] {
		s.Kept = append(s.Kept, fmt.Sprintf("%s (%s)", it.Path, it.Kept))
	}
}

// Line is the summary in one sentence for the owner.
func (s autoSummary) Line() string {
	if s.At.IsZero() {
		return "No automatic pass has run yet"
	}
	line := fmt.Sprintf("The automatic pass at %s freed %s of free space, removing %s of %s apparent size", s.At.Format(time.RFC3339), disk.Bytes(s.Freed), things(s.Removed), disk.Bytes(s.Apparent))
	if len(s.Top) > 0 {
		line += ", largest " + strings.Join(s.Top, "; ")
	}
	line += ". It refused " + things(s.Refused)
	if len(s.Kept) > 0 {
		line += ", largest " + strings.Join(s.Kept, "; ")
	}
	return line
}

func things(n int) string {
	if n == 1 {
		return "1 thing"
	}
	return fmt.Sprintf("%d things", n)
}

// autoPass is one automatic pass: only what is provably dead, each thing it freed or refused logged with its reason.
type autoPass struct {
	dir   string
	env   disk.Env
	steps []disk.Step
}

func (a autoPass) run(ctx context.Context, w io.Writer) error {
	out := w
	if !a.env.Dry {
		f, err := os.OpenFile(autoLogPath(a.dir), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		out = io.MultiWriter(f, w)
	}
	at := a.env.Now()
	stamp := func() string { return a.env.Now().Format(time.RFC3339) }
	var errs []error
	if !a.env.Dry {
		st := readDiskState(a.dir)
		st.LastAuto = at
		errs = append(errs, st.save(a.dir))
	}
	if low, ok := disk.Lowest(a.env.Stat, a.env.Paths); ok {
		fmt.Fprintf(out, "%s pass path=%q free=%.1f%% aim=%.0f%%\n", stamp(), low.Path, low.Free()*100, a.env.Aim*100)
	}
	before := disk.Each(a.env.Stat, a.env.Paths)
	sum := autoSummary{At: at}
	disk.Run(ctx, a.steps, 1, func() bool { return false }, func(rep disk.Report) {
		items := rep.Items
		switch {
		case rep.Err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", rep.Step, rep.Err))
			items = append(items, disk.Item{Path: rep.Step, Kept: "failed: " + rep.Err.Error()})
		case rep.Skipped != "" && rep.Blocked:
			items = append(items, disk.Item{Path: rep.Step, Kept: rep.Skipped})
		case rep.Skipped != "":
			fmt.Fprintf(out, "%s skipped step=%q why=%q\n", stamp(), rep.Step, rep.Skipped)
		case len(items) == 0 && (rep.Freed > 0 || !rep.Quiet && rep.Did != ""):
			items = append(items, disk.Item{Path: rep.Step, Bytes: rep.Freed, Rule: rep.Did})
		}
		for _, it := range items {
			if it.Kept != "" {
				fmt.Fprintf(out, "%s refused step=%q path=%q apparent_bytes=%d reason=%q\n", stamp(), rep.Step, it.Path, it.Bytes, it.Kept)
			} else {
				fmt.Fprintf(out, "%s freed step=%q path=%q apparent_bytes=%d rule=%q\n", stamp(), rep.Step, it.Path, it.Bytes, it.Rule)
			}
			sum.add(it)
		}
	})
	sum.close()
	sum.Freed = gained(before, disk.Each(a.env.Stat, a.env.Paths))
	if low, ok := disk.Lowest(a.env.Stat, a.env.Paths); ok {
		sum.After = low.Free()
	}
	fmt.Fprintf(out, "%s done freed_statfs=%d apparent_bytes=%d removed=%d refused=%d\n", stamp(), sum.Freed, sum.Apparent, sum.Removed, sum.Refused)
	if a.env.Dry {
		return errors.Join(errs...)
	}
	st := readDiskState(a.dir)
	st.Auto = sum
	return errors.Join(append(errs, st.save(a.dir))...)
}

// gained is the free space the filesystems in before gained by after, by statfs.
func gained(before, after []disk.Usage) int64 {
	var n int64
	for _, a := range after {
		for _, b := range before {
			if a.Dev == b.Dev {
				n += int64(a.Avail) - int64(b.Avail)
			}
		}
	}
	return n
}

// conditions names the condition of the owner's reaping rules a worktree failed: C1 a linked worktree, C2 clean, C3 every commit on a
// fetched remote, C4 no process or pane in it, C5 no live session or goal naming it.
var conditions = map[string]string{
	launch.KeepDirty: "C2", launch.KeepIgnored: "C2", launch.KeepNested: "C2", launch.KeepModules: "C2",
	launch.KeepLocal: "C3", launch.KeepFetch: "C3",
	launch.KeepInUse:  "C4",
	launch.KeepRecord: "C5", launch.KeepGoal: "C5",
}

// deadWorktrees is the automatic pass's worktree step: gc reaping only linked worktrees that are clean, have every commit on a remote
// just fetched, and that no process, pane, live session or goal holds, whatever their idle time.
func (l launcher) deadWorktrees(repos []string, e disk.Env, idle time.Duration, referenced func(string) bool) disk.Step {
	return disk.Step{Name: "dead worktrees", Tier: 1, Run: func(context.Context) disk.Report {
		var seen disk.Holds
		held := func() ([]string, error) {
			h, err := e.Holders()
			seen = append(seen, h...)
			return h.Paths(), err
		}
		policy := launch.Policy{Strict: true, Idle: idle, Held: held, Referenced: referenced, Sessions: l.sessionPaths}
		swept, _ := l.gcWith(repos, e.Dry, true, policy)
		var r disk.Report
		var errs []error
		for _, s := range swept {
			for _, t := range s.Trees {
				if h, ok := seen.Under(t.Path); t.Keep == launch.KeepInUse && ok {
					t.Why = h.Why
				}
				if t.Keep == "" {
					r.Freed += t.Size
					r.Items = append(r.Items, disk.Item{Path: t.Path, Bytes: t.Size, Rule: fmt.Sprintf("%s; branch %q at %s", t.Why, cmp.Or(t.Branch, "detached HEAD"), t.Head)})
				} else {
					r.Items = append(r.Items, disk.Item{Path: t.Path, Bytes: t.Size, Kept: strings.TrimSpace(conditions[t.Keep] + " " + t.Keep + ": " + t.Why)})
				}
			}
			for _, msg := range s.Errors {
				errs = append(errs, fmt.Errorf("%s: %s", cmp.Or(s.Root, "gc"), msg))
			}
		}
		r.Err = errors.Join(errs...)
		return r
	}}
}

// buildOutputs is the automatic pass's step for idle cargo target dirs and terraform providers in every checkout under the repo roots.
func buildOutputs(repos []string, e disk.Env, idle time.Duration) disk.Step {
	return disk.Step{Name: "idle build outputs", Tier: 1, Run: func(context.Context) disk.Report {
		held, err := e.Holders()
		if err != nil {
			return disk.Report{Skipped: "cannot read what processes hold: " + err.Error(), Blocked: true}
		}
		found := make(chan string)
		go core.ScanRepos(core.RepoRoots(), found)
		for root := range found {
			repos = append(repos, root)
		}
		var r disk.Report
		var errs []error
		seen := map[string]bool{}
		for _, root := range repos {
			if seen[root] || e.May != nil && !e.May(root) {
				continue
			}
			seen[root] = true
			outs, err := launch.BuildOutputs(root, e.Now(), idle, held.Paths(), e.Dry)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", root, err))
			}
			for _, o := range outs {
				if h, ok := held.Under(o.Path); o.Keep == launch.KeepInUse && ok {
					o.Why = h.Why
				}
				if o.Keep == "" {
					r.Freed += o.Size
					r.Items = append(r.Items, disk.Item{Path: o.Path, Bytes: o.Size, Rule: o.Why})
				} else {
					r.Items = append(r.Items, disk.Item{Path: o.Path, Bytes: o.Size, Kept: o.Keep + ": " + o.Why})
				}
			}
		}
		r.Err = errors.Join(errs...)
		return r
	}}
}

// namedBy reports whether any of names names a thing.
func namedBy(names ...func(string) bool) func(string) bool {
	return func(name string) bool {
		return slices.ContainsFunc(names, func(f func(string) bool) bool { return f(name) })
	}
}

// sessionPaths are the worktrees of the sessions ym has not landed, read afresh.
func (l launcher) sessionPaths() ([]string, error) {
	recs, err := l.records.All()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, rec := range recs {
		if !rec.IsLanded() {
			out = append(out, rec.Worktree.Path, rec.PreviousWorktree.Path)
		}
	}
	return out, nil
}

// goalNames reports whether a live goal's row, as ym goal list --all --full shows it, names a thing by its path or base name, reading
// the goals afresh each time; when they cannot be read, every thing counts as named.
func goalNames(c *core.Core) func(string) bool {
	return func(path string) bool {
		b, err := c.Board()
		if err != nil {
			return true
		}
		raw, _ := json.Marshal(titled(treeRows(b, ""), true))
		return strings.Contains(string(raw), path) || strings.Contains(string(raw), filepath.Base(path))
	}
}

// liveNames reports whether a session ym has not landed names a thing in its key, branch, goal or prompt.
func liveNames(recs []launch.Record) func(string) bool {
	return func(name string) bool {
		return slices.ContainsFunc(recs, func(rec launch.Record) bool {
			return !rec.IsLanded() && slices.ContainsFunc([]string{rec.Key, rec.Worktree.Branch, rec.Goal, rec.Prompt, rec.Request}, func(s string) bool {
				return strings.Contains(s, name)
			})
		})
	}
}

func diskAutoCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auto [--on|--off] [--free PCT] [--every DURATION] [--worktree-idle DURATION] [--build-idle DURATION]",
		Short: "Show or set when ym serve runs its automatic pass, which frees only what is provably dead",
		Long: "ym serve starts an automatic pass when a watched filesystem has under --free percent free, retrying hourly while it stays low, and at least every " +
			"--every. It removes linked worktrees, never a main checkout, that git status shows clean, that have every commit on a remote fetched just before, " +
			"whose HEAD, index and reflog went --worktree-idle untouched, and that no process, tmux pane, live session at, above, below or nesting it, or goal " +
			"holds, all asked again just before each removal; git-ignored cargo target dirs and terraform providers unchanged for --build-idle and " +
			"held by no process; Docker's stopped containers, dangling images and build cache; snapshots of Android virtual " +
			"devices no emulator runs and no live session names, and such devices unused for 7 days; and, while short of --free, the regenerable caches. " +
			"Each pass logs what it freed and refused to disk-auto.log in the state dir, sizes as du sees them, and the free space it gained as statfs sees it. " +
			"ym disk reclaim does more, by hand.",
		Args: cobra.NoArgs,
	}
	on := cmd.Flags().Bool("on", false, "run automatic passes")
	off := cmd.Flags().Bool("off", false, "run no automatic pass")
	free := cmd.Flags().Float64("free", 0, "percent free below which a pass starts and towards which it frees caches")
	worktreeIdle := cmd.Flags().Duration("worktree-idle", 0, "how long a worktree's HEAD, index and reflog go untouched before a pass may remove it, at least 1m")
	buildIdle := cmd.Flags().Duration("build-idle", 0, "how long a cargo target dir or terraform providers dir goes unchanged before a pass removes it, at least 1h")
	every := cmd.Flags().Duration("every", 0, "the longest time between passes, at least 1h")
	cmd.RunE = with(func(e *env, cmd *cobra.Command, args []string) error {
		c := readAutoConfig(e.core.StateDir)
		switch {
		case *on && *off:
			return errors.New("--on and --off contradict each other")
		case cmd.Flags().Changed("free") && (*free < 1 || *free > 95):
			return errors.New("--free must be a percent from 1 to 95")
		case cmd.Flags().Changed("every") && *every < time.Hour:
			return errors.New("--every must be at least 1h")
		case cmd.Flags().Changed("build-idle") && *buildIdle < time.Hour:
			return errors.New("--build-idle must be at least 1h")
		case cmd.Flags().Changed("worktree-idle") && *worktreeIdle < time.Minute:
			return errors.New("--worktree-idle must be at least 1m")
		}
		if *on || *off || cmd.Flags().Changed("free") || cmd.Flags().Changed("every") || cmd.Flags().Changed("build-idle") || cmd.Flags().Changed("worktree-idle") {
			c.Off = *off || c.Off && !*on
			if cmd.Flags().Changed("free") {
				c.Free = *free / 100
			}
			if cmd.Flags().Changed("every") {
				c.Every = *every
			}
			if cmd.Flags().Changed("build-idle") {
				c.BuildIdle = *buildIdle
			}
			if cmd.Flags().Changed("worktree-idle") {
				c.WorktreeIdle = *worktreeIdle
			}
			if err := c.save(e.core.StateDir); err != nil {
				return err
			}
		}
		fmt.Fprintln(cmd.OutOrStdout(), c)
		fmt.Fprintln(cmd.OutOrStdout(), readDiskState(e.core.StateDir).Auto.Line())
		fmt.Fprintln(cmd.OutOrStdout(), "log:", autoLogPath(e.core.StateDir))
		return nil
	})
	return cmd
}
