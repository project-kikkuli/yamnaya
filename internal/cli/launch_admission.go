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

var (
	machineLoad   = slot.Load
	machineMemory = (*pressure.Meter).Read
)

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
		load, err := machineLoad()
		if err != nil {
			return &core.LaunchDeferred{Reason: "cannot read processor load: " + err.Error()}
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
		reading.Host = host
		if reason := launchMachineReason(reading, pool.Cores, load, throttle.On()); reason != "" {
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

// launchMachineReason holds a launch on memory warn or full cores only while ym's agents hold a quarter of what is used, as the
// slot throttle does: pressure from other apps is not ym's to relieve by waiting.
func launchMachineReason(r pressure.Reading, cores int, load float64, throttled bool) string {
	if throttled {
		return "machine throttle is on"
	}
	memShare, cpuShare := r.Shares()
	if r.Level >= pressure.LevelWarn && memShare >= pressure.ShareHigh {
		return fmt.Sprintf("memory pressure level %d, swap %.1f GiB, agents hold %.0f%% of used memory", r.Level, float64(r.Swap)/(1<<30), memShare*100)
	}
	if cores > 0 && load >= float64(cores) && cpuShare >= pressure.ShareHigh {
		return fmt.Sprintf("processor load %.1f across %d cores, agents use %.0f%% of it", load, cores, cpuShare*100)
	}
	return ""
}

func launchFilesystemReason(usage disk.Usage) string {
	if usage.Free() < disk.Tier2Free {
		return fmt.Sprintf("filesystem %.0f%% free", usage.Free()*100)
	}
	return ""
}
