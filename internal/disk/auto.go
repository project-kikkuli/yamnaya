package disk

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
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

// androidAVDs removes the snapshots of every virtual device no emulator runs and no live work names, and the whole device once it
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
	var held Holds
	var cmds [][]string
	if held, err = e.Holders(); err == nil {
		cmds, err = e.Commands()
	}
	if err != nil {
		return Report{Skipped: "cannot read what processes run: " + err.Error(), Blocked: true}
	}
	verb := "removed"
	if e.Dry {
		verb = "would remove"
	}
	var r Report
	cutoff := e.Now().Add(-AvdIdle)
	for _, d := range entries {
		name, ok := strings.CutSuffix(d.Name(), ".avd")
		if !ok || !d.IsDir() || ctx.Err() != nil {
			continue
		}
		dir := filepath.Join(home, d.Name())
		hold, holding := held.Under(dir)
		switch {
		case avdRunning(name, cmds):
			r.Items = append(r.Items, Item{Path: dir, Kept: "an emulator runs it"})
			continue
		case holding:
			r.Items = append(r.Items, Item{Path: dir, Kept: "an emulator runs it: " + hold.Why})
			continue
		case e.Named != nil && e.Named(name):
			r.Items = append(r.Items, Item{Path: dir, Kept: "a live session names it"})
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
			r.Items = append(r.Items, Item{Path: dir, Bytes: size, Rule: fmt.Sprintf("device unused %v, no emulator runs it and no live session names it", AvdIdle)})
			continue
		}
		snaps, _ := os.ReadDir(filepath.Join(dir, "snapshots"))
		for _, s := range snaps {
			path := filepath.Join(dir, "snapshots", s.Name())
			size := dirSize(path)
			if !e.Dry {
				if err := os.RemoveAll(path); err != nil {
					r.Items = append(r.Items, Item{Path: path, Bytes: size, Kept: "removal failed: " + err.Error()})
					continue
				}
			}
			r.Freed += size
			r.Items = append(r.Items, Item{Path: path, Bytes: size, Rule: "snapshot of a device no emulator runs and no live session names"})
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

// avdRunning reports whether a process names the device to an emulator, as -avd name or @name.
func avdRunning(name string, cmds [][]string) bool {
	for _, args := range cmds {
		for i, a := range args {
			if a == "@"+name || a == "-avd" && i+1 < len(args) && args[i+1] == name {
				return true
			}
		}
	}
	return false
}
