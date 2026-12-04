package disk

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/proc"
)

const (
	// goMinAge spares entries a running build may hold: go refreshes an entry's mtime only once it is over an hour old, so a
	// build can hold an entry up to that old, and the second hour covers builds that run long under load.
	goMinAge = 2 * time.Hour
	// goDesperateMinAge is what tier 3 spares. Under an hour old a running build may hold an entry, and removing it fails that
	// build; below 5% free that is the cheaper failure, as running out breaks every session.
	goDesperateMinAge = 10 * time.Minute
	// goFloor is what the Go build cache keeps at tier 2, enough to not rebuild the standard library from nothing.
	goFloor = 1 << 30
	// staleAge is how long a temp build dir or DerivedData entry goes unchanged before it counts as abandoned.
	staleAge = 6 * time.Hour
	// uvLimit bounds uv cache prune and clean. uv itself gives up on its cache lock after five minutes, so past that it was
	// removing, not waiting.
	uvLimit = 30 * time.Minute
	// uvTier3Wait, in seconds, is how long tier 3 waits on uv's lock before the Go step: measured here, two minutes found the
	// lock free 95% of the time, and below 5% free the disk cannot wait out uv's own five minutes.
	uvTier3Wait = "120"
	// toolLimit bounds any other tool's run.
	toolLimit = 10 * time.Minute
	// enoughEvery is how many bytes a trim frees between reading free space.
	enoughEvery = 256 << 20
)

// CacheSteps are the regenerable caches of tier 1, cheapest for everyone first.
func CacheSteps(e Env) []Step {
	step := func(name string, run func(context.Context, Env) Report) Step {
		return Step{Name: name, Tier: 1, Run: func(ctx context.Context) Report { return run(ctx, e) }}
	}
	return []Step{
		step("go temp dirs", staleBuildDirs),
		step("pnpm prune", pnpmPrune),
		step("brew cleanup", brewCleanup),
		step("docker builder prune", dockerPrune),
		step("xcode deriveddata", derivedData),
		step("go cache trim", func(ctx context.Context, e Env) Report { return goTrim(ctx, e, 0, goMinAge) }),
	}
}

// HardSteps come after tier 2's worktree steps. uv comes after what never waits, because waiting for its lock holds up whatever
// follows, and clean, which takes everything prune would, replaces prune at tier 2. At tier 3 it still comes before the one step
// that can fail a build, on a shorter wait.
func HardSteps(e Env) []Step {
	return []Step{
		{Name: "go cache floor", Tier: 2, Until: 2, Run: func(ctx context.Context) Report { return goTrim(ctx, e, goFloor, goMinAge) }},
		{Name: "uv prune", Tier: 1, Until: 1, Run: func(ctx context.Context) Report { return uvCache(ctx, e, "prune") }},
		{Name: "uv clean", Tier: 2, Until: 2, Run: func(ctx context.Context) Report { return uvCache(ctx, e, "clean") }},
		{Name: "uv clean", Tier: 3, Run: func(ctx context.Context) Report { return uvCache(ctx, e, "clean", "UV_LOCK_TIMEOUT="+uvTier3Wait) }},
		{Name: "go cache floor, recent entries too", Tier: 3, Run: func(ctx context.Context) Report {
			r := goTrim(ctx, e, goFloor, goDesperateMinAge)
			if r.Freed > 0 && !e.Dry {
				r.Risky = "builds may have failed on missing cache entries"
			}
			return r
		}},
	}
}

func goEnv(ctx context.Context, e Env, name string) string {
	bin := e.Find("go")
	if bin == "" {
		return ""
	}
	out, err := e.Exec(ctx, "", time.Minute, bin, "env", name)
	if err != nil {
		return ""
	}
	return out
}

var goEntry = regexp.MustCompile(`^[0-9a-f]{64}-[ad]$`)

type goFile struct {
	path string
	at   time.Time
	size int64
}

// goTrim removes Go build cache entries oldest first until the disk has enough free or the cache is down to floor,
// sparing minAge. It reads each entry's mtime again just before removing it, as go's own trim does, and leaves the
// cache's bookkeeping files alone; go treats a missing entry as a miss and rebuilds it.
func goTrim(ctx context.Context, e Env, floor int64, minAge time.Duration) Report {
	dir := goEnv(ctx, e, "GOCACHE")
	switch {
	case dir == "" || dir == "off":
		return Report{Skipped: "go not installed or its cache is off"}
	case !e.may(dir):
		return Report{Skipped: "not this ym's cache: " + dir}
	case !e.Needed(dir):
		return Report{Skipped: dir + " has enough free"}
	}
	var files []goFile
	var total int64
	subdirs, err := os.ReadDir(dir)
	if err != nil {
		return Report{Err: err}
	}
	for _, sub := range subdirs {
		if !sub.IsDir() || len(sub.Name()) != 2 {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(dir, sub.Name()))
		if err != nil {
			continue
		}
		for _, f := range entries {
			if !goEntry.MatchString(f.Name()) {
				continue
			}
			if info, err := f.Info(); err == nil {
				files = append(files, goFile{filepath.Join(dir, sub.Name(), f.Name()), info.ModTime(), info.Size()})
				total += info.Size()
			}
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].at.Before(files[j].at) })
	cutoff := e.Now().Add(-minAge)
	if e.Dry && floor > 0 {
		// a dry run removes nothing, so leave out what the pass's earlier trim already said it would take
		trimmed := e.Now().Add(-goMinAge)
		for len(files) > 0 && files[0].at.Before(trimmed) {
			total -= files[0].size
			files = files[1:]
		}
	}
	var freed, since int64
	removed := 0
	for _, f := range files {
		if ctx.Err() != nil || total-freed <= floor || !f.at.Before(cutoff) {
			break
		}
		if !e.Dry {
			if since >= enoughEvery {
				if e.Enough() {
					break
				}
				since = 0
			}
			info, err := os.Stat(f.path)
			if err != nil || !info.ModTime().Before(cutoff) || os.Remove(f.path) != nil {
				continue
			}
		}
		freed += f.size
		since += f.size
		removed++
	}
	verb := "removed"
	if e.Dry {
		verb = "would remove"
	}
	did := fmt.Sprintf("%s %d of %d entries in %s", verb, removed, len(files), dir)
	held := floor > 0 && total-freed > floor && removed < len(files) && !files[removed].at.Before(cutoff)
	if held {
		did += fmt.Sprintf(", %s more is under %v old and running builds may hold it", Bytes(total-freed-floor), minAge)
	}
	return Report{Did: did, Freed: freed, Quiet: removed == 0, Blocked: held}
}

var goBuildDir = regexp.MustCompile(`^go-build[0-9]+$`)

// staleBuildDirs removes go-build temp dirs a killed build left: unchanged for staleAge and held by no live process. Each dir it
// removes, finds recent or held, or fails to remove is an item.
func staleBuildDirs(ctx context.Context, e Env) Report {
	roots := []string{os.TempDir(), "/tmp", goEnv(ctx, e, "GOTMPDIR")}
	seen := map[string]bool{}
	var held Holds
	read := false
	var r Report
	var names []string
	cutoff := e.Now().Add(-staleAge)
	for _, root := range roots {
		if root == "" || seen[root] || !e.may(root) || !e.Needed(root) {
			continue
		}
		seen[root] = true
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, d := range entries {
			if !d.IsDir() || !goBuildDir.MatchString(d.Name()) {
				continue
			}
			path := filepath.Join(root, d.Name())
			if !unchangedSince(path, cutoff) {
				r.Items = append(r.Items, Item{Path: path, Kept: fmt.Sprintf("changed within %v", staleAge)})
				continue
			}
			if !read {
				if held, err = e.Holders(); err != nil {
					return Report{Skipped: "cannot read what processes hold: " + err.Error(), Blocked: true, Items: r.Items}
				}
				read = true
			}
			real, err := filepath.EvalSymlinks(path)
			if err != nil {
				real = path
			}
			h, ok := held.Under(path)
			if !ok {
				h, ok = held.Under(real)
			}
			if ok {
				r.Items = append(r.Items, Item{Path: path, Kept: h.Why})
				continue
			}
			size := dirSize(path)
			if !e.Dry {
				if err := os.RemoveAll(path); err != nil {
					r.Items = append(r.Items, Item{Path: path, Bytes: size, Kept: "removal failed: " + err.Error()})
					continue
				}
			}
			r.Freed += size
			names = append(names, path)
			r.Items = append(r.Items, Item{Path: path, Bytes: size, Rule: fmt.Sprintf("go-build dir unchanged %v, no process or pane holds it", staleAge)})
		}
	}
	verb := "removed"
	if e.Dry {
		verb = "would remove"
	}
	if len(names) == 0 {
		r.Did, r.Quiet = "no stale go-build dirs", true
		return r
	}
	r.Did = fmt.Sprintf("%s %d go-build dirs: %s", verb, len(names), strings.Join(names, " "))
	return r
}

// unchangedSince reports whether path and its direct children last changed before cutoff.
func unchangedSince(path string, cutoff time.Time) bool {
	fi, err := os.Stat(path)
	if err != nil || !fi.ModTime().Before(cutoff) {
		return false
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return false
	}
	for _, c := range entries {
		info, err := c.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			return false
		}
	}
	return true
}

func dirSize(path string) int64 {
	var n int64
	filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// Commands are every live process's arguments.
func Commands() ([][]string, error) {
	procs, err := proc.List()
	if err != nil {
		return nil, err
	}
	out := make([][]string, len(procs))
	for i, p := range procs {
		out[i] = p.Args
	}
	return out, nil
}

// Running reports whether a process runs the program name, looking past a node launcher; when the table cannot be read, one may.
func Running(name string) bool {
	procs, err := proc.List()
	if err != nil {
		return true
	}
	return slices.ContainsFunc(procs, func(p proc.Proc) bool { return p.Command() == name })
}

// uvCache runs uv cache prune or clean. uv takes its cache lock exclusively and every running uv holds it shared for its whole
// life; new holders overtake a waiter, so uv needs an instant with none, and reports a timeout when it finds none.
func uvCache(ctx context.Context, e Env, verb string, env ...string) Report {
	uv := e.Find("uv")
	if uv == "" {
		return Report{Skipped: "uv not installed"}
	}
	dir, err := e.Exec(ctx, "", time.Minute, uv, "cache", "dir")
	if err != nil {
		return Report{Err: err}
	}
	switch {
	case !e.may(dir):
		return Report{Skipped: "not this ym's cache: " + dir}
	case !e.Needed(dir):
		return Report{Skipped: dir + " has enough free"}
	case e.Dry:
		return Report{Did: "would run uv cache " + verb + " on " + dir}
	}
	argv := []string{uv, "cache", verb}
	if len(env) > 0 {
		argv = append(append([]string{"env"}, env...), argv...)
	}
	out, err := e.Exec(ctx, "", uvLimit, argv...)
	if err != nil && strings.Contains(out, "Timeout") {
		return Report{Skipped: "another uv held the cache lock throughout", Blocked: true}
	}
	return Report{Did: lastLine(out), Err: err, Quiet: strings.HasPrefix(lastLine(out), "No ")}
}

// pnpmPrune runs pnpm store prune, from a repository using pnpm when a version manager's shim needs one to pick a version.
func pnpmPrune(ctx context.Context, e Env) Report {
	pnpm := e.Find("pnpm")
	if pnpm == "" {
		return Report{Skipped: "pnpm not installed"}
	}
	if e.Running != nil && e.Running("pnpm") {
		return Report{Skipped: "a pnpm is running, and an install racing a prune can fail", Blocked: true}
	}
	dirs := []string{e.Home}
	for _, d := range e.Dirs {
		if _, err := os.Stat(filepath.Join(d, "pnpm-lock.yaml")); err == nil {
			dirs = append([]string{d}, dirs...)
		}
	}
	for _, dir := range dirs {
		store, err := e.Exec(ctx, dir, time.Minute, pnpm, "store", "path")
		if err != nil {
			continue
		}
		switch {
		case !e.may(store):
			return Report{Skipped: "not this ym's store: " + store}
		case !e.Needed(store):
			return Report{Skipped: store + " has enough free"}
		case e.Dry:
			return Report{Did: "would run pnpm store prune on " + store}
		}
		out, err := e.Exec(ctx, dir, toolLimit, pnpm, "store", "prune")
		return Report{Did: lastLine(out), Err: err}
	}
	return Report{Skipped: "pnpm has no version outside a project using it"}
}

func brewCleanup(ctx context.Context, e Env) Report {
	brew := e.Find("brew")
	if brew == "" {
		return Report{Skipped: "brew not installed"}
	}
	cache, err := e.Exec(ctx, "", time.Minute, brew, "--cache")
	if err != nil {
		return Report{Err: err}
	}
	switch {
	case !e.may(cache):
		return Report{Skipped: "not this ym's cache: " + cache}
	case !e.Needed(cache):
		return Report{Skipped: cache + " has enough free"}
	case e.Dry:
		return Report{Did: "would run brew cleanup --prune=all on " + cache}
	}
	out, err := e.Exec(ctx, "", toolLimit, brew, "cleanup", "--prune=all")
	return Report{Did: lastLine(out), Err: err}
}

// dockerPrune drops build cache unused for goMinAge. Docker's data may sit in a VM image no statfs here sees through, so
// it runs whichever filesystem is low.
func dockerPrune(ctx context.Context, e Env) Report {
	docker := e.Find("docker")
	switch {
	case docker == "":
		return Report{Skipped: "docker not installed"}
	case !e.may(""):
		return Report{Skipped: "not this ym's docker"}
	case e.Dry:
		return Report{Did: "would run docker builder prune --all --force --filter until=2h"}
	}
	out, err := e.Exec(ctx, "", toolLimit, docker, "builder", "prune", "--all", "--force", "--filter", "until=2h")
	return Report{Did: lastLine(out), Err: err}
}

// derivedData removes Xcode's per-project build dirs unchanged for staleAge, oldest first.
func derivedData(ctx context.Context, e Env) Report {
	dir := filepath.Join(e.Home, "Library", "Developer", "Xcode", "DerivedData")
	entries, err := os.ReadDir(dir)
	switch {
	case err != nil:
		return Report{Skipped: "no DerivedData"}
	case !e.may(dir):
		return Report{Skipped: "not this ym's cache: " + dir}
	case !e.Needed(dir):
		return Report{Skipped: dir + " has enough free"}
	case e.Running != nil && (e.Running("xcodebuild") || e.Running("Xcode")):
		return Report{Skipped: "Xcode is building", Blocked: true}
	}
	type project struct {
		path string
		at   time.Time
	}
	var old []project
	var r Report
	cutoff := e.Now().Add(-staleAge)
	for _, d := range entries {
		path := filepath.Join(dir, d.Name())
		info, err := d.Info()
		switch {
		case err != nil || !d.IsDir():
		case unchangedSince(path, cutoff):
			old = append(old, project{path, info.ModTime()})
		default:
			r.Items = append(r.Items, Item{Path: path, Kept: fmt.Sprintf("changed within %v", staleAge)})
		}
	}
	sort.Slice(old, func(i, j int) bool { return old[i].at.Before(old[j].at) })
	var names []string
	for _, p := range old {
		if ctx.Err() != nil || !e.Dry && e.Enough() {
			break
		}
		size := dirSize(p.path)
		if !e.Dry {
			if err := os.RemoveAll(p.path); err != nil {
				r.Items = append(r.Items, Item{Path: p.path, Bytes: size, Kept: "removal failed: " + err.Error()})
				continue
			}
		}
		r.Freed += size
		names = append(names, filepath.Base(p.path))
		r.Items = append(r.Items, Item{Path: p.path, Bytes: size, Rule: fmt.Sprintf("DerivedData project unchanged %v while Xcode builds nothing", staleAge)})
	}
	verb := "removed"
	if e.Dry {
		verb = "would remove"
	}
	r.Did, r.Quiet = fmt.Sprintf("%s %d of %d projects: %s", verb, len(names), len(entries), strings.Join(names, " ")), len(names) == 0
	return r
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}
