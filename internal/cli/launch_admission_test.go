package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/disk"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/project-kikkuli/yamnaya/internal/pressure"
	"github.com/project-kikkuli/yamnaya/internal/slot"
)

func TestReplayingAQueuedLaunchFindsItsExistingNativeRecord(t *testing.T) {
	l := testLauncher(t, t.TempDir())
	rec := launch.Record{Request: "durable-request", Key: "existing-worker", Session: "original-session", Harness: "claude", Worktree: launch.Worktree{Path: t.TempDir()}}
	if err := l.records.Save(rec); err != nil {
		t.Fatal(err)
	}
	l.core = &core.Core{LaunchAdmission: func(core.NewLaunch) error { return &core.LaunchDeferred{Reason: "memory pressure"} }}
	for range 2 {
		st, err := l.Start(core.NewLaunch{Request: rec.Request, Session: "replacement-session", Prompt: "must not launch"})
		if err != nil || st.Session != rec.Session || st.Key != rec.Key {
			t.Fatalf("replay %+v, %v", st, err)
		}
	}
	all, err := l.records.All()
	if err != nil || len(all) != 1 {
		t.Fatalf("native launch duplicated: %+v, %v", all, err)
	}
}

func TestMachineSaturationQueuesLaunchesOnlyWhileYmsAgentsCauseIt(t *testing.T) {
	const gib = 1 << 30
	used := func(level int, agents uint64, busy, cpu, agentCPU float64) pressure.Reading {
		return pressure.Reading{Host: pressure.Host{Level: level, Memory: 24 * gib, Free: 4 * gib, Busy: busy}, AgentMemory: agents, CPU: cpu, AgentCPU: agentCPU}
	}
	for _, tc := range []struct {
		name      string
		reading   pressure.Reading
		throttled bool
		want      string
	}{
		{name: "available", reading: used(1, 0, 0.3, 100, 0)},
		{name: "memory warn from other apps", reading: used(2, 0, 0.3, 100, 0)},
		{name: "memory warn with agents holding most", reading: used(2, 15*gib, 0.3, 100, 0), want: "memory pressure"},
		{name: "memory critical with agents holding most", reading: used(4, 15*gib, 0.3, 100, 0), want: "memory pressure"},
		{name: "historical swap", reading: pressure.Reading{Host: pressure.Host{Level: 1, Memory: 24 * gib, Swap: 14 * gib}, AgentMemory: 15 * gib}},
		{name: "processor busy from other apps", reading: used(1, 0, 0.95, 1200, 30)},
		{name: "processor busy with agents using most", reading: used(1, 0, 0.95, 1200, 900), want: "processor 95% busy"},
		{name: "run queue long but processor idle", reading: used(1, 0, 0.8, 1200, 900)},
		{name: "owner throttle", reading: used(1, 0, 0.3, 100, 0), throttled: true, want: "throttle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := launchMachineReason(tc.reading, tc.throttled)
			if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("capacity %q, want %q", got, tc.want)
			}
		})
	}
	for _, free := range []uint64{0, 9, 10, 30} {
		got := launchFilesystemReason(disk.Usage{Total: 100, Avail: free})
		if (got != "") != (free < 10) {
			t.Fatalf("%d%% free: %q", free, got)
		}
	}
}

func TestLaunchDeferralReportsTheSamplersSwapInRate(t *testing.T) {
	const gib = 1 << 30
	for _, rate := range []float64{0, 120} {
		t.Run(fmt.Sprintf("%.0f pages/s", rate), func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			pool, err := slot.Machine()
			if err != nil {
				t.Fatal(err)
			}
			sampled := pressure.State{Reading: pressure.Reading{Host: pressure.Host{SwapIns: rate}, AgentMemory: 15 * gib}}
			if err := sampled.Save(pool.Dir); err != nil {
				t.Fatal(err)
			}
			read := machineMemory
			t.Cleanup(func() { machineMemory = read })
			machineMemory = func(*pressure.Meter) (pressure.Host, error) {
				return pressure.Host{Level: pressure.LevelWarn, Memory: 24 * gib, Free: 4 * gib}, nil
			}
			err = machineLaunchAdmission(t.TempDir())(core.NewLaunch{})
			want := fmt.Sprintf("swapping in %.0f pages/s", rate)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("admission %v, want %q", err, want)
			}
		})
	}
}

func TestOnlyTheBlanketThrottleHoldsLaunches(t *testing.T) {
	for _, th := range []pressure.Throttle{
		{Paused: []pressure.Paused{{Session: "other"}}},
		{Blanket: true},
	} {
		t.Run(fmt.Sprintf("blanket %v", th.Blanket), func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			pool, err := slot.Machine()
			if err != nil {
				t.Fatal(err)
			}
			if err := th.Save(pool.Dir); err != nil {
				t.Fatal(err)
			}
			if err := (pressure.State{}).Save(pool.Dir); err != nil {
				t.Fatal(err)
			}
			read := machineMemory
			t.Cleanup(func() { machineMemory = read })
			machineMemory = func(*pressure.Meter) (pressure.Host, error) { return pressure.Host{Level: 1}, nil }
			err = machineLaunchAdmission(t.TempDir())(core.NewLaunch{})
			if held := err != nil && strings.Contains(err.Error(), "throttle"); held != th.Blanket {
				t.Fatalf("admission %v with throttle %+v", err, th)
			}
		})
	}
}
