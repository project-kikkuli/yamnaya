package disk

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/proc"
)

// AvdIdle is how long an Android virtual device goes unused before an automatic pass removes it whole; its snapshots go sooner.
const AvdIdle = 7 * 24 * time.Hour

// AutoSteps are what an automatic pass frees beyond finished worktrees: Docker's dead data and unused emulator state whatever the
// free space, then the regenerable caches while a filesystem is short of e's aim.
func AutoSteps(e Env) []Step {
	step := func(name string, run func(context.Context, Env) Report) Step {
		return Step{Name: name, Tier: 1, Run: func(ctx context.Context) Report { return run(ctx, e) }}
	}
	return []Step{
		step("docker dead data", dockerDead),
		step("android emulators", androidAVDs),
		step("go temp dirs", staleBuildDirs),
		step("pnpm prune", pnpmPrune),
		step("brew cleanup", brewCleanup),
		step("xcode deriveddata", derivedData),
		step("uv prune", func(ctx context.Context, e Env) Report { return uvCache(ctx, e, "prune") }),
		step("go cache trim", func(ctx context.Context, e Env) Report { return goTrim(ctx, e, 0, goMinAge) }),
	}
}

// dockerPrunes are what dockerDead runs: stopped containers and dangling images created over a day ago, whenever they stopped,
// and build cache unused for goMinAge.
var dockerPrunes = []struct {
	what string
	argv []string
}{
	{"docker stopped containers", []string{"container", "prune", "--force", "--filter", "until=24h"}},
	{"docker dangling images", []string{"image", "prune", "--force", "--filter", "until=24h"}},
	{"docker build cache", []string{"builder", "prune", "--all", "--force", "--filter", "until=2h"}},
}

func dockerDead(ctx context.Context, e Env) Report {
	docker := e.Find("docker")
	switch {
	case docker == "":
		return Report{Skipped: "docker not installed"}
	case !e.may(""):
		return Report{Skipped: "not this ym's docker"}
	}
	if _, err := e.Exec(ctx, "", time.Minute, docker, "info", "--format", "{{.ServerVersion}}"); err != nil {
		return Report{Skipped: "docker is not running"}
	}
	var r Report
	var did []string
	for _, p := range dockerPrunes {
		if e.Dry {
			did = append(did, "would run docker "+strings.Join(p.argv, " "))
			continue
		}
		out, err := e.Exec(ctx, "", toolLimit, append([]string{docker}, p.argv...)...)
		if err != nil {
			r.Err = fmt.Errorf("docker %s: %w", strings.Join(p.argv[:2], " "), err)
			continue
		}
		n := dockerReclaimed(out)
		r.Freed += n
		if n > 0 {
			r.Items = append(r.Items, Item{Path: p.what, Bytes: n, Rule: "docker " + strings.Join(p.argv, " ")})
		}
		did = append(did, fmt.Sprintf("%s %s", p.what, Bytes(n)))
	}
	r.Did = strings.Join(did, ", ")
	return r
}

var dockerTotal = regexp.MustCompile(`(?m)^Total(?: reclaimed space)?:\s*([0-9.]+)\s*([kKMGTP]?i?B)\s*$`)

// dockerReclaimed is the bytes a docker prune says it reclaimed, in its decimal units.
func dockerReclaimed(out string) int64 {
	m := dockerTotal.FindStringSubmatch(out)
	if m == nil {
		return 0
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	scale := map[string]float64{"B": 1, "kB": 1e3, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12, "PB": 1e15, "KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40}
	return int64(n * scale[m[2]])
}

// avdHome is where the Android emulator keeps its virtual devices.
func avdHome(e Env) string {
	if dir := os.Getenv("ANDROID_AVD_HOME"); dir != "" {
		return dir
	}
	if dir := os.Getenv("ANDROID_USER_HOME"); dir != "" {
		return filepath.Join(dir, "avd")
	}
	return filepath.Join(e.Home, ".android", "avd")
}

// androidAVDs removes the snapshots of every virtual device no process uses and no live work references, and the whole device once it
// also went AvdIdle unused: a snapshot only spares a cold boot, while a device holds what was installed on it.
func androidAVDs(ctx context.Context, e Env) Report {
	home := avdHome(e)
	entries, err := os.ReadDir(home)
	switch {
	case err != nil:
		return Report{Skipped: "no Android virtual devices"}
	case !e.may(home):
		return Report{Skipped: "not this ym's devices: " + home}
	}
	var held, mapped Holds
	var procs []proc.Proc
	if held, err = e.Holders(); err == nil {
		if mapped, err = e.Mapped(); err == nil {
			procs, err = e.Commands()
		}
	}
	if err != nil {
		return Report{Skipped: "cannot read what processes run: " + err.Error(), Blocked: true}
	}
	held = append(held, mapped...)
	verb := "removed"
	if e.Dry {
		verb = "would remove"
	}
	var r Report
	cutoff := e.Now().Add(-AvdIdle)
	var devs []avd
	var all []string
	for _, d := range entries {
		name, ok := strings.CutSuffix(d.Name(), ".avd")
		if !ok || !d.IsDir() {
			continue
		}
		v := avd{name: name, dir: filepath.Join(home, d.Name())}
		v.snaps, _ = os.ReadDir(filepath.Join(v.dir, "snapshots"))
		v.dirs = []string{v.dir}
		if real, err := filepath.EvalSymlinks(v.dir); err == nil && real != v.dir {
			v.dirs = append(v.dirs, real)
		}
		v.terms = append(slices.Clone(v.dirs), name)
		for _, s := range v.snaps {
			v.terms = append(v.terms, s.Name())
		}
		if v.kept = avdInUse(name, v.dirs, held, procs); v.kept == "" {
			all = append(all, v.terms...)
		}
		devs = append(devs, v)
	}
	if len(all) > 0 && e.Named != nil {
		ask := e.Named(ctx, all)
		for i := range devs {
			if why := ask(devs[i].terms); devs[i].kept == "" && why != "" {
				devs[i].kept = "referenced: " + why
			}
		}
	}
	for _, v := range devs {
		name, dir, snaps := v.name, v.dir, v.snaps
		if ctx.Err() != nil {
			continue
		}
		if v.kept != "" {
			r.Items = append(r.Items, Item{Path: dir, Kept: v.kept})
			continue
		}
		if unchangedSince(dir, cutoff) {
			size := dirSize(dir)
			if !e.Dry {
				if err := os.RemoveAll(dir); err != nil {
					r.Items = append(r.Items, Item{Path: dir, Bytes: size, Kept: "removal failed: " + err.Error()})
					continue
				}
				if err := os.Remove(filepath.Join(home, name+".ini")); err != nil && !os.IsNotExist(err) {
					r.Err = err
				}
			}
			r.Freed += size
			r.Items = append(r.Items, Item{Path: dir, Bytes: size, Rule: fmt.Sprintf("device unused %v, no process uses it and no live work references it", AvdIdle)})
			continue
		}
		for _, s := range snaps {
			path := filepath.Join(dir, "snapshots", s.Name())
			size := dirSize(path)
			if linked := hardLinked(path); linked != "" {
				r.Items = append(r.Items, Item{Path: path, Bytes: size, Kept: linked + " has another hard link, so removing the snapshot frees nothing"})
				continue
			}
			if !e.Dry {
				if err := os.RemoveAll(path); err != nil {
					r.Items = append(r.Items, Item{Path: path, Bytes: size, Kept: "removal failed: " + err.Error()})
					continue
				}
			}
			r.Freed += size
			r.Items = append(r.Items, Item{Path: path, Bytes: size, Rule: "snapshot of a device no process uses and no live work references"})
		}
		r.Items = append(r.Items, Item{Path: dir, Kept: fmt.Sprintf("used within %v", AvdIdle)})
	}
	freed := 0
	for _, it := range r.Items {
		if it.Kept == "" {
			freed++
		}
	}
	r.Did = fmt.Sprintf("%s %d snapshots or devices", verb, freed)
	r.Quiet = freed == 0
	return r
}

// avd is one virtual device: its directory as listed and resolved, its snapshots, the terms live work would reference it by, and
// why it stays.
type avd struct {
	name, dir string
	dirs      []string
	snaps     []os.DirEntry
	terms     []string
	kept      string
}

// avdInUse is why a process keeps a device and its snapshots, "" when none does: one naming the device to an emulator, or holding
// open, mapping or naming a file under any of dirs.
func avdInUse(name string, dirs []string, held Holds, procs []proc.Proc) string {
	if why := avdRunning(name, procs); why != "" {
		return "in use: " + why
	}
	for _, d := range dirs {
		if hold, ok := held.Under(d); ok {
			return "in use: " + hold.Why
		}
	}
	return ""
}

// avdRunning is which process names the device to an emulator, as -avd name or @name, whatever its binary; "" when none does.
func avdRunning(name string, procs []proc.Proc) string {
	for _, p := range procs {
		for i, a := range p.Args {
			switch {
			case a == "@"+name:
				return fmt.Sprintf("process %d (%s) runs it as %s", p.PID, p.Command(), a)
			case a == "-avd" && i+1 < len(p.Args) && p.Args[i+1] == name:
				return fmt.Sprintf("process %d (%s) runs it as -avd %s", p.PID, p.Command(), name)
			}
		}
	}
	return ""
}

// hardLinked is the first file under dir that has another hard link, "" when none does.
func hardLinked(dir string) string {
	var found string
	filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
				found = path
				return filepath.SkipAll
			}
		}
		return nil
	})
	return found
}
