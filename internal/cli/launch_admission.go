package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/disk"
	"github.com/project-kikkuli/yamnaya/internal/pressure"
	"github.com/project-kikkuli/yamnaya/internal/slot"
)

var machineMemory = (*pressure.Meter).Read

func machineLaunchAdmission(stateDir string) func(core.NewLaunch) error {
	var mu sync.Mutex
	var meter pressure.Meter
	return func(n core.NewLaunch) error {
		mu.Lock()
		defer mu.Unlock()
		host, err := machineMemory(&meter)
		if err != nil {
			return &core.LaunchDeferred{Reason: "cannot read machine capacity: " + err.Error()}
		}
		pool, err := slot.Machine()
		if err != nil {
			return &core.LaunchDeferred{Reason: "cannot read machine capacity: " + err.Error()}
		}
		throttle, err := pressure.ReadThrottle(pool.Dir)
		if err != nil {
			return &core.LaunchDeferred{Reason: "cannot read machine throttle: " + err.Error()}
		}
		sampled, err := pressure.Read(pool.Dir)
		if err != nil {
			return &core.LaunchDeferred{Reason: "cannot read ym's share of the machine: " + err.Error()}
		}
		reading := sampled.Reading
		host.Busy = reading.Busy
		host.SwapIns = reading.SwapIns
		reading.Host = host
		if reason := launchMachineReason(reading, throttle.Blanket); reason != "" {
			return &core.LaunchDeferred{Reason: reason}
		}
		path := n.Repo
		if path == "" || !core.IsRepoPath(path) {
			path = stateDir
		}
		usage, err := disk.Stat(path)
		for errors.Is(err, os.ErrNotExist) && filepath.Dir(path) != path {
			path = filepath.Dir(path)
			usage, err = disk.Stat(path)
		}
		if err != nil {
			return &core.LaunchDeferred{Reason: "cannot read launch filesystem: " + err.Error()}
		}
		if reason := launchFilesystemReason(usage); reason != "" {
			return &core.LaunchDeferred{Reason: reason}
		}
		return nil
	}
}

// launchMachineReason holds a launch on memory warn or a busy processor only while ym's agents hold a quarter of what is
// used, as the slot throttle does: pressure from other apps is not ym's to relieve by waiting. Busy comes from the
// sampler's reading, the same one the agents' processor share does.
func launchMachineReason(r pressure.Reading, throttled bool) string {
	if throttled {
		return "machine throttle is on"
	}
	memShare, cpuShare := r.Shares()
	if r.Level >= pressure.LevelWarn && memShare >= pressure.ShareHigh {
		return fmt.Sprintf("memory pressure level %d, swapping in %.0f pages/s, agents hold %.0f%% of used memory", r.Level, r.SwapIns, memShare*100)
	}
	if r.Busy >= pressure.BusyHigh && cpuShare >= pressure.ShareHigh {
		return fmt.Sprintf("processor %.0f%% busy, agents use %.0f%% of it", r.Busy*100, cpuShare*100)
	}
	return ""
}

func launchFilesystemReason(usage disk.Usage) string {
	if usage.Free() < disk.Tier2Free {
		return fmt.Sprintf("filesystem %.0f%% free", usage.Free()*100)
	}
	return ""
}
