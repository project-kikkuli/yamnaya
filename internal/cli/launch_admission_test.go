package cli

import (
	"strings"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/disk"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/project-kikkuli/yamnaya/internal/pressure"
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
	used := func(level int, agents uint64, cpu, agentCPU float64) pressure.Reading {
		return pressure.Reading{Host: pressure.Host{Level: level, Memory: 24 * gib, Free: 4 * gib}, AgentMemory: agents, CPU: cpu, AgentCPU: agentCPU}
	}
	for _, tc := range []struct {
		name      string
		reading   pressure.Reading
		cores     int
		load      float64
		throttled bool
		want      string
	}{
		{name: "available", reading: used(1, 0, 100, 0), cores: 6, load: 3},
		{name: "memory warn from other apps", reading: used(2, 0, 100, 0), cores: 6, load: 3},
		{name: "memory warn with agents holding most", reading: used(2, 15*gib, 100, 0), cores: 6, load: 3, want: "memory pressure"},
		{name: "memory critical with agents holding most", reading: used(4, 15*gib, 100, 0), cores: 6, load: 3, want: "memory pressure"},
		{name: "historical swap", reading: pressure.Reading{Host: pressure.Host{Level: 1, Memory: 24 * gib, Swap: 14 * gib}, AgentMemory: 15 * gib}, cores: 6, load: 3},
		{name: "cores full from other apps", reading: used(1, 0, 1200, 30), cores: 6, load: 18},
		{name: "cores full with agents using most", reading: used(1, 0, 1200, 900), cores: 6, load: 18, want: "processor load"},
		{name: "owner throttle", reading: used(1, 0, 100, 0), cores: 6, load: 3, throttled: true, want: "throttle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := launchMachineReason(tc.reading, tc.cores, tc.load, tc.throttled)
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
