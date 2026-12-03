package cli

import (
	"cmp"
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
	"github.com/project-kikkuli/yamnaya/internal/host/tmux"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

// sweepEvery is how often the board starts a background ym gc.
const sweepEvery = time.Hour

// landedKeep is how long ym gc keeps a landed session's record for ym revive once its conversation's transcript is gone too.
const landedKeep = 14 * 24 * time.Hour

// processStart is when this ym began, which a first gc waits on.
var processStart = time.Now()

// sweepAfterStart is how long a ym waits before its first background gc: after a restart ym resumes sessions first, and an
// ordinary gc would land a session whose pane is not back yet.
const sweepAfterStart = 10 * time.Minute

// sweepSoon starts ym gc in the background when the last one began over sweepEvery ago and this ym has been up long enough.
func (l launcher) sweepSoon() {
	if l.stamp == "" || time.Since(processStart) < sweepAfterStart {
		return
	}
	if fi, err := os.Stat(l.stamp); err == nil && time.Since(fi.ModTime()) < sweepEvery {
		return
	}
	if os.WriteFile(l.stamp, nil, 0o644) == nil {
		detach("gc", "--quiet")
	}
}

// listProcs reads the process table for gc.
var listProcs = proc.List

// cwds are the working directories of every process.
func cwds() []string {
	out, _ := cwdsNow()
	return out
}

func cwdsNow() ([]string, error) {
	procs, err := listProcs()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range procs {
		if d := proc.Cwd(p.PID); d != "" {
			out = append(out, d)
		}
	}
	return out, nil
}

// gc sweeps the repositories of launch records and, when l.everywhere, every repository in repos and with linked worktrees
// under core.RepoRoots; otherwise it touches only the worktrees and branches its own launches made, never an adopted session's. It marks the records of worktrees it
// removes landed, then drops the records landed over landedKeep ago whose transcripts are gone, logs every removal, and says how many.
func (l launcher) gc(repos []string, dry, sizes bool) ([]launch.Swept, int) {
	return l.gcWith(repos, dry, sizes, launch.Policy{Idle: launch.Idle})
}

// liveWorktrees are the worktrees of non-landed records whose panes are alive, whatever their sessions' cwds; when tmux cannot
// be read, every non-landed record's, since a session there may be alive.
func (l launcher) liveWorktrees(recs []launch.Record) []string {
	panes, err := l.srv.Panes()
	var out []string
	for _, rec := range recs {
		if rec.IsLanded() || rec.Worktree.Path == "" {
			continue
		}
		if pane, ok := panes[tmux.SessionName(rec.Key)]; err != nil || ok && !pane.Dead {
			out = append(out, rec.Worktree.Path)
		}
	}
	return out
}

// ownsPath reports whether this ym may touch a repository or worktree its records name: the owner's own ym may, and any other only
// inside its rehearsal root, since a copy of real records must not reach real worktrees.
func (l launcher) ownsPath(path string) bool {
	return l.everywhere || core.InRehearsal(filepath.Dir(l.records.Dir), path)
}

// recordedWorktrees are the worktrees of every non-landed record: right after a restart none has a pane, yet ym means to
// resume each, so a short idle must not take them.
func recordedWorktrees(recs []launch.Record) []string {
	var out []string
	for _, rec := range recs {
		if !rec.IsLanded() && rec.Worktree.Path != "" {
			out = append(out, rec.Worktree.Path)
		}
	}
	return out
}

// gcWith is gc under policy p.
func (l launcher) gcWith(repos []string, dry, sizes bool, p launch.Policy) ([]launch.Swept, int) {
	seen := map[string]bool{}
	recs, _ := l.records.All()
	var own *launch.Owned
	if !l.everywhere {
		repos, own = nil, &launch.Owned{Paths: map[string]bool{}, Branches: map[string]bool{}}
		for _, rec := range recs {
			if !rec.Adopted && l.ownsPath(rec.Worktree.Path) {
				own.Paths[rec.Worktree.Path] = true
				own.Branches[rec.Worktree.Branch] = rec.Worktree.Branch != ""
			}
		}
	} else if l.repos != "" {
		repos = append(repos, launch.Discovered(core.RepoRoots(), l.repos, time.Now())...)
	}
	for _, rec := range recs {
		if rec.Worktree.GitDir != "" && l.ownsPath(rec.Worktree.GitDir) {
			repos = append(repos, filepath.Dir(rec.Worktree.GitDir))
		}
	}
	held := cwdsNow
	if p.Held != nil {
		held = p.Held
	}
	// without the process table nothing can be shown unused, so nothing goes
	dirs, err := held()
	if err != nil {
		return []launch.Swept{{Errors: []string{"cannot read the process table: " + err.Error()}}}, 0
	}
	now := time.Now()
	for _, rec := range recs {
		if rec.PreviousWorktree.Path != "" {
			dirs = append(dirs, rec.PreviousWorktree.Path)
		}
	}
	dirs = append(dirs, l.liveWorktrees(recs)...)
	if p.Idle < launch.Idle {
		p.Recorded = recordedWorktrees(recs)
	}
	if p.Fresh == nil {
		p.Fresh = func() ([]string, error) {
			now, err := held()
			if err != nil {
				return nil, err
			}
			return append(append(now, dirs...), l.liveWorktrees(recs)...), nil
		}
	}
	var out []launch.Swept
	for _, root := range repos {
		if seen[root] {
			continue
		}
		seen[root] = true
		if _, err := os.Stat(root); err != nil {
			continue
		}
		s, err := launch.GCWith(root, now, dirs, l.squash, own, dry, sizes, p)
		if err != nil {
			s.Errors = append(s.Errors, err.Error())
		}
		if !dry {
			for _, t := range s.Trees {
				if t.Keep == "" {
					what := "removed worktree"
					if t.Forced {
						what = "force-removed worktree"
					}
					if err := l.logRemoval(what, root, t.Path, t.Branch, t.Head, t.Why); err != nil {
						s.Errors = append(s.Errors, err.Error())
					}
				}
			}
			for _, b := range s.Branches {
				if err := l.logRemoval("deleted branch", root, "", b.Name, b.Head, b.Why); err != nil {
					s.Errors = append(s.Errors, err.Error())
				}
			}
			for _, t := range s.Trees {
				for _, rec := range recs {
					if t.Keep == "" && rec.Worktree.Path == t.Path && !rec.IsLanded() {
						l.srv.Kill(tmux.SessionName(rec.Key))
						if err := l.landed(rec, "removed by ym gc"); err != nil {
							s.Errors = append(s.Errors, err.Error())
						}
					}
				}
			}
		}
		out = append(out, s)
	}
	if !dry && l.removals != "" {
		if err := savePinned(filepath.Dir(l.removals), out, now); err != nil && len(out) > 0 {
			out[0].Errors = append(out[0].Errors, err.Error())
		}
	}
	pruned := 0
	for _, rec := range recs {
		if rec.IsLanded() && now.Sub(rec.Landed) >= landedKeep && conversationGone(rec) {
			pruned++
			if !dry && l.records.Delete(rec.Key) == nil {
				l.logRemoval("dropped record "+rec.Key, filepath.Dir(rec.Worktree.GitDir), rec.Worktree.Path, rec.Worktree.Branch, rec.Head,
					fmt.Sprintf("landed %s ago and its transcript is gone", now.Sub(rec.Landed).Round(time.Hour)))
			}
		}
	}
	return out, pruned
}

// pinnedWorktrees is what the last real gc or pass kept for what it holds, read without walking anything.
type pinnedWorktrees struct {
	At    time.Time
	Trees []launch.Sweep
	// Unknown says why there is no such list to read.
	Unknown string `json:"-"`
}

func pinnedPath(dir string) string { return filepath.Join(dir, "pinned.json") }

func readPinned(dir string) pinnedWorktrees {
	var p pinnedWorktrees
	raw, err := os.ReadFile(pinnedPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		p.Unknown = "not measured yet, no gc or pass has run"
		return p
	}
	if err == nil {
		err = json.Unmarshal(raw, &p)
	}
	if err == nil && p.At.IsZero() {
		err = errors.New("it has no time")
	}
	if err != nil {
		return pinnedWorktrees{Unknown: fmt.Sprintf("cannot read %s: %v", pinnedPath(dir), err)}
	}
	return p
}

func (p pinnedWorktrees) size() int64 {
	var n int64
	for _, t := range p.Trees {
		n += t.Size
	}
	return n
}

func savePinned(dir string, all []launch.Swept, at time.Time) error {
	p := pinnedWorktrees{At: at}
	for _, s := range all {
		for _, t := range s.Trees {
			if t.Pinned() {
				p.Trees = append(p.Trees, t)
			}
		}
	}
	slices.SortFunc(p.Trees, func(a, b launch.Sweep) int { return cmp.Compare(b.Size, a.Size) })
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp := pinnedPath(dir) + ".new"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, pinnedPath(dir))
}

// logRemoval appends one line for something gc removed to l.removals, prefixed with its RFC3339 time; empty logs nothing.
func (l launcher) logRemoval(what, repo, path, branch, head, why string) error {
	if l.removals == "" {
		return nil
	}
	f, err := os.OpenFile(l.removals, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%s %s repo=%q path=%q branch=%q head=%q reason=%q\n", time.Now().Format(time.RFC3339), what, repo, path, branch, head, why)
	return errors.Join(err, f.Close())
}

func gb(n int64) string { return fmt.Sprintf("%.2f GB", float64(n)/1e9) }

func printSwept(w io.Writer, all []launch.Swept, pruned int, dry bool) {
	verb, del := "removed", "deleted"
	if dry {
		verb, del = "would remove", "would delete"
	}
	var removed, branches int
	var freed int64
	kept := map[string]int{}
	var held []launch.Sweep
	for _, s := range all {
		for _, t := range s.Trees {
			switch t.Keep {
			case "":
				removed++
				freed += t.Size
				how := ""
				if t.PR > 0 {
					how = fmt.Sprintf(", squash-merged in #%d", t.PR)
				}
				if t.Forced {
					how += ", submodules proven to lose nothing, with --force"
				}
				fmt.Fprintf(w, "%s %s (%s%s, %s)\n", verb, t.Path, t.Branch, how, gb(t.Size))
			case launch.KeepDirty, launch.KeepLocal, launch.KeepIgnored, launch.KeepNested, launch.KeepModules:
				held = append(held, t)
			}
			if t.Keep != "" {
				kept[t.Keep]++
			}
		}
		for _, b := range s.Branches {
			branches++
			fmt.Fprintf(w, "%s branch %s in %s\n", del, b.Name, s.Root)
		}
		for _, e := range s.Errors {
			fmt.Fprintf(w, "error in %s: %s\n", s.Root, e)
		}
	}
	if len(held) > 0 {
		fmt.Fprintln(w, "never touched:")
		for _, t := range held {
			why := ""
			if t.Pinned() {
				why = ": " + t.Why
			}
			fmt.Fprintf(w, "  %-18s %10s  %s (%s)%s\n", t.Keep, gb(t.Size), t.Path, t.Branch, why)
		}
	}
	if pruned > 0 {
		fmt.Fprintf(w, "%s %d landed launch records older than %d days whose conversations are gone\n", del, pruned, int(landedKeep.Hours()/24))
	}
	fmt.Fprintf(w, "%s %d worktrees (%s) and %d merged branches across %d repositories; kept %d dirty, %d with local-only commits, %d with ignored files, %d with nested repositories or submodules, %d active, %d in use, %d locked or missing, %d unreadable\n",
		verb, removed, gb(freed), branches, len(all), kept[launch.KeepDirty], kept[launch.KeepLocal], kept[launch.KeepIgnored], kept[launch.KeepNested]+kept[launch.KeepModules], kept[launch.KeepActive],
		kept[launch.KeepInUse], kept[launch.KeepLocked], kept[launch.KeepFailing])
}

func gcCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{
		Use: "gc [--dry-run]",
		Short: ("Remove worktrees of known repositories and those under the repo roots (YAMNAYA_REPO_ROOTS, else ~/.config/wt-reap/roots, else ~/dev and ~/src; only ym's own worktrees under a YAMNAYA_STATE_DIR other than the default) that are clean, on a remote or squash-merged, " +
			"untouched for 3 days, unused and holding nothing git-ignored outside the regenerable allowlist, then delete merged or squash-merged branches that no worktree uses and launch records landed over 14 days ago " +
			"whose conversation transcripts are gone"),
		Args: cobra.NoArgs,
	}
	dry := cmd.Flags().Bool("dry-run", false, "print what gc would remove and delete, changing nothing")
	quiet := cmd.Flags().Bool("quiet", false, "print nothing and skip measuring sizes")
	cmd.RunE = with(func(e *env, cmd *cobra.Command, args []string) error {
		if *quiet {
			disk.Lower()
		}
		l, err := newLauncher(e.core.StateDir)
		if err != nil {
			return err
		}
		repos, err := e.core.KnownRepos()
		if err != nil {
			return err
		}
		all, pruned := l.gc(repos, *dry, !*quiet)
		if !*quiet {
			printSwept(cmd.OutOrStdout(), all, pruned, *dry)
		}
		return nil
	})
	return cmd
}

// GC sweeps the repositories ym knows and says what it did.
func (l launcher) GC() (string, error) {
	repos, err := l.core.KnownRepos()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	all, pruned := l.gc(repos, false, true)
	printSwept(&b, all, pruned, false)
	return strings.TrimRight(b.String(), "\n"), nil
}

// conversationGone reports a conversation verifiably absent; one that cannot be read is not gone.
func conversationGone(rec launch.Record) bool {
	path, err := conversation(rec)
	return err == nil && path == ""
}
