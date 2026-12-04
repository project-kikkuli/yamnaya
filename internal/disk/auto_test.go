package disk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAnAimReplacesTheTargetForWhatIsNeeded(t *testing.T) {
	for _, c := range []struct {
		free   float64
		aim    float64
		needed bool
	}{
		{0.27, 0, false},
		{0.24, 0, true},
		{0.27, 0.30, true},
		{0.31, 0.30, false},
	} {
		e := Env{Stat: fixed(map[string]float64{"/home": c.free}), Paths: []string{"/home"}, Aim: c.aim}
		if got := e.Needed("/home"); got != c.needed {
			t.Errorf("free %.2f aim %.2f: needed %v, want %v", c.free, c.aim, got, c.needed)
		}
		if got := e.Enough(); got == c.needed {
			t.Errorf("free %.2f aim %.2f: enough %v", c.free, c.aim, got)
		}
	}
}

func TestDockerDeadDataGoesOnlyFromARunningDocker(t *testing.T) {
	for _, c := range []struct {
		name    string
		find    string
		down    bool
		may     bool
		skipped string
		freed   int64
		ran     int
	}{
		{"not installed", "", false, true, "docker not installed", 0, 0},
		{"not this ym's", "docker", false, false, "not this ym's docker", 0, 0},
		{"daemon down", "docker", true, true, "docker is not running", 0, 1},
		{"running", "docker", false, true, "", 1_500_000_000 + 2_000_000 + 512, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			ran := 0
			out := map[string]string{
				"container": "Deleted Containers:\nabc\n\nTotal reclaimed space: 1.5GB",
				"image":     "Total reclaimed space: 2MB",
				"builder":   "ID\tRECLAIMABLE\nx\ttrue\nTotal:\t512B",
			}
			e := Env{Find: func(string) string { return c.find }, May: func(string) bool { return c.may }, Now: time.Now,
				Exec: func(_ context.Context, _ string, _ time.Duration, argv ...string) (string, error) {
					ran++
					if argv[1] == "info" {
						if c.down {
							return "", errors.New("Cannot connect to the Docker daemon")
						}
						return "27.0", nil
					}
					return out[argv[1]], nil
				}}
			r := dockerDead(context.Background(), e)
			if r.Skipped != c.skipped || r.Freed != c.freed || ran != c.ran || r.Err != nil {
				t.Fatalf("report %+v after %d runs, want skipped %q freed %d after %d", r, ran, c.skipped, c.freed, c.ran)
			}
			if c.freed > 0 && len(r.Items) != 3 {
				t.Fatalf("items %+v, want one per prune", r.Items)
			}
		})
	}
}

func TestAndroidDevicesGoOnlyWhenNothingRunsOrNamesThem(t *testing.T) {
	old := 8 * 24 * time.Hour
	for _, c := range []struct {
		name     string
		age      time.Duration
		held     bool
		args     []string
		named    bool
		device   bool
		snapshot bool
		kept     string
	}{
		{"unused for over a week", old, false, nil, false, false, false, ""},
		{"used this week", time.Hour, false, nil, false, true, false, "used within"},
		{"an emulator holds its files", old, true, nil, false, true, true, "an emulator runs it"},
		{"an emulator started with -avd", old, false, []string{"qemu-system-aarch64", "-avd", "demo_device"}, false, true, true, "an emulator runs it"},
		{"an emulator started with @name", old, false, []string{"emulator", "@demo_device"}, false, true, true, "an emulator runs it"},
		{"another device runs", old, false, []string{"emulator", "-avd", "demo_device_2"}, false, false, false, ""},
		{"a live session names it", old, false, nil, true, true, true, "a live session names it"},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			avds := filepath.Join(home, ".android", "avd")
			dev := filepath.Join(avds, "demo_device.avd")
			snap := filepath.Join(dev, "snapshots", "default_boot")
			os.MkdirAll(snap, 0o755)
			os.WriteFile(filepath.Join(snap, "ram.bin"), make([]byte, 4096), 0o644)
			os.WriteFile(filepath.Join(dev, "userdata-qemu.img"), make([]byte, 4096), 0o644)
			os.WriteFile(filepath.Join(avds, "demo_device.ini"), []byte("path="+dev), 0o644)
			at := time.Now().Add(-c.age)
			for _, p := range []string{filepath.Join(snap, "ram.bin"), snap, filepath.Join(dev, "snapshots"), filepath.Join(dev, "userdata-qemu.img"), dev} {
				os.Chtimes(p, at, at)
			}
			var held []string
			if c.held {
				held = []string{filepath.Join(dev, "userdata-qemu.img")}
			}
			t.Setenv("ANDROID_AVD_HOME", "")
			t.Setenv("ANDROID_USER_HOME", "")
			e := Env{Home: home, Now: time.Now,
				Holders:  func() (Holds, error) { return holding(held...), nil },
				Commands: func() ([][]string, error) { return [][]string{{"zsh"}, c.args}, nil },
				Named:    func(n string) bool { return c.named && n == "demo_device" }}
			r := androidAVDs(context.Background(), e)
			if r.Err != nil {
				t.Fatal(r.Err)
			}
			exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
			if exists(dev) != c.device || exists(snap) != c.snapshot || exists(filepath.Join(avds, "demo_device.ini")) != c.device {
				t.Fatalf("device kept %v, snapshot kept %v; want %v, %v", exists(dev), exists(snap), c.device, c.snapshot)
			}
			kept := slices.ContainsFunc(r.Items, func(it Item) bool { return it.Path == dev && strings.Contains(it.Kept, c.kept) && c.kept != "" })
			if kept != (c.kept != "") {
				t.Fatalf("items %+v, want %s kept for %q", r.Items, dev, c.kept)
			}
			if (!c.device || !c.snapshot) && r.Freed == 0 {
				t.Fatalf("freed nothing: %+v", r)
			}
		})
	}
}

func TestAndroidDevicesStayWhenTheProcessTableCannotBeRead(t *testing.T) {
	home := t.TempDir()
	dev := filepath.Join(home, ".android", "avd", "demo_device.avd")
	os.MkdirAll(dev, 0o755)
	t.Setenv("ANDROID_AVD_HOME", "")
	t.Setenv("ANDROID_USER_HOME", "")
	e := Env{Home: home, Now: func() time.Time { return time.Now().Add(30 * 24 * time.Hour) },
		Holders:  func() (Holds, error) { return nil, errors.New("no process table") },
		Commands: func() ([][]string, error) { return nil, nil }}
	if r := androidAVDs(context.Background(), e); !r.Blocked {
		t.Fatalf("report %+v", r)
	}
	if _, err := os.Stat(dev); err != nil {
		t.Fatal("removed a device it could not show unused")
	}
}
