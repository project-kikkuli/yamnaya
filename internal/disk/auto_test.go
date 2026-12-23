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

	"github.com/project-kikkuli/yamnaya/internal/proc"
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

func TestAndroidDevicesGoOnlyWhenNoProcessUsesThemAndNoLiveWorkReferencesThem(t *testing.T) {
	old := 8 * 24 * time.Hour
	for _, c := range []struct {
		name     string
		age      time.Duration
		held     string
		mapped   string
		args     []string
		ref      string
		linked   bool
		linkHome bool
		device   bool
		snapshot bool
		kept     string
	}{
		{name: "unused for over a week", age: old},
		{name: "used this week", age: time.Hour, device: true, kept: "used within"},
		{name: "a process holds its disk open", age: old, held: "userdata-qemu.img", device: true, snapshot: true,
			kept: "in use: a process works in DEV/userdata-qemu.img"},
		{name: "a process maps its snapshot", age: time.Hour, mapped: "snapshots/warm_start/ram.bin", device: true, snapshot: true,
			kept: "in use: process 41 (qemu-system-x86_64) maps DEV/snapshots/warm_start/ram.bin"},
		{name: "qemu started with -avd", age: old, args: []string{"/sdk/emulator/qemu/linux-x86_64/qemu-system-x86_64", "-avd", "demo_device"}, device: true, snapshot: true,
			kept: "in use: process 41 (qemu-system-x86_64) runs it as -avd demo_device"},
		{name: "an emulator started with @name", age: old, args: []string{"emulator", "@demo_device"}, device: true, snapshot: true,
			kept: "in use: process 41 (emulator) runs it as @demo_device"},
		{name: "another device runs", age: old, args: []string{"emulator", "-avd", "demo_device_2"}},
		{name: "a process holds it through the real path of a linked home", age: time.Hour, linkHome: true, held: "snapshots/warm_start/ram.bin", device: true, snapshot: true,
			kept: "in use: a process works in"},
		{name: "live work references a snapshot", age: old, ref: "warm_start", device: true, snapshot: true,
			kept: "referenced: live session k1 (042d083b) names warm_start in its prompt"},
		{name: "live work references the device's directory", age: time.Hour, ref: "DEV", device: true, snapshot: true,
			kept: "referenced: live session k1 (042d083b) names DEV in its prompt"},
		{name: "its snapshot is hard-linked elsewhere", age: time.Hour, linked: true, device: true, snapshot: true, kept: "used within"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			os.MkdirAll(home, 0o755)
			avds := filepath.Join(home, ".android", "avd")
			real := avds
			if c.linkHome {
				real = filepath.Join(root, "elsewhere", "avd")
				os.MkdirAll(real, 0o755)
				os.MkdirAll(filepath.Dir(avds), 0o755)
				os.Symlink(real, avds)
			}
			dev := filepath.Join(avds, "demo_device.avd")
			snap := filepath.Join(dev, "snapshots", "warm_start")
			os.MkdirAll(snap, 0o755)
			os.WriteFile(filepath.Join(snap, "ram.bin"), make([]byte, 4096), 0o644)
			os.WriteFile(filepath.Join(dev, "userdata-qemu.img"), make([]byte, 4096), 0o644)
			os.WriteFile(filepath.Join(avds, "demo_device.ini"), []byte("path="+dev), 0o644)
			if c.linked {
				os.Link(filepath.Join(snap, "ram.bin"), filepath.Join(root, "backup-ram.bin"))
			}
			at := time.Now().Add(-c.age)
			for _, p := range []string{filepath.Join(snap, "ram.bin"), snap, filepath.Join(dev, "snapshots"), filepath.Join(dev, "userdata-qemu.img"), dev} {
				os.Chtimes(p, at, at)
			}
			under := func(rel string) string { return filepath.Join(real, "demo_device.avd", rel) }
			var held, mapped Holds
			if c.held != "" {
				held = holding(under(c.held))
			}
			if c.mapped != "" {
				mapped = mapsOf([]proc.Proc{{PID: 41, Args: []string{"qemu-system-x86_64"}}}, func(int) []string { return []string{"/usr/lib/libc.so.6", under(c.mapped)} })
			}
			t.Setenv("ANDROID_AVD_HOME", "")
			t.Setenv("ANDROID_USER_HOME", "")
			e := Env{Home: home, Now: time.Now,
				Holders: func() (Holds, error) { return held, nil },
				Mapped:  func() (Holds, error) { return mapped, nil },
				Commands: func() ([]proc.Proc, error) {
					return []proc.Proc{{PID: 7, Args: []string{"zsh"}}, {PID: 41, Args: c.args}}, nil
				},
				Named: func(_ context.Context, all []string) func([]string) string {
					want := strings.ReplaceAll(c.ref, "DEV", dev)
					return func(terms []string) string {
						if c.ref != "" && slices.Contains(all, want) && slices.Contains(terms, want) {
							return "live session k1 (042d083b) names " + want + " in its prompt"
						}
						return ""
					}
				}}
			r := androidAVDs(context.Background(), e)
			if r.Err != nil {
				t.Fatal(r.Err)
			}
			exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
			if exists(dev) != c.device || exists(snap) != c.snapshot || exists(filepath.Join(avds, "demo_device.ini")) != c.device {
				t.Fatalf("device kept %v, snapshot kept %v; want %v, %v: %+v", exists(dev), exists(snap), c.device, c.snapshot, r.Items)
			}
			want := strings.ReplaceAll(c.kept, "DEV", under(""))
			kept := slices.ContainsFunc(r.Items, func(it Item) bool { return it.Path == dev && c.kept != "" && strings.Contains(it.Kept, want) })
			if kept != (c.kept != "") {
				t.Fatalf("items %+v, want %s kept for %q", r.Items, dev, c.kept)
			}
			if c.linked && !slices.ContainsFunc(r.Items, func(it Item) bool { return it.Path == snap && strings.Contains(it.Kept, "has another hard link") }) {
				t.Fatalf("items %+v, want the hard-linked snapshot kept as freeing nothing", r.Items)
			}
			if (!c.device || !c.snapshot) && r.Freed == 0 {
				t.Fatalf("freed nothing: %+v", r)
			}
		})
	}
}

func TestOneSearchOfLiveWorkAnswersForEveryDevice(t *testing.T) {
	home := t.TempDir()
	avds := filepath.Join(home, ".android", "avd")
	for _, n := range []string{"phone", "tablet"} {
		os.MkdirAll(filepath.Join(avds, n+".avd", "snapshots", n+"_boot"), 0o755)
		os.WriteFile(filepath.Join(avds, n+".avd", "snapshots", n+"_boot", "ram.bin"), []byte("x"), 0o644)
	}
	t.Setenv("ANDROID_AVD_HOME", "")
	t.Setenv("ANDROID_USER_HOME", "")
	var searches [][]string
	e := Env{Home: home, Now: time.Now,
		Holders:  func() (Holds, error) { return nil, nil },
		Mapped:   func() (Holds, error) { return nil, nil },
		Commands: func() ([]proc.Proc, error) { return nil, nil },
		Named: func(_ context.Context, all []string) func([]string) string {
			searches = append(searches, all)
			return func(terms []string) string {
				if slices.Contains(terms, "tablet_boot") {
					return "live session k1 (s1) has worktree /wt, whose emu.sh references it"
				}
				return ""
			}
		}}
	r := androidAVDs(context.Background(), e)
	if len(searches) != 1 || !slices.Contains(searches[0], "phone_boot") || !slices.Contains(searches[0], "tablet_boot") {
		t.Fatalf("searches %q, want one covering both devices' snapshots", searches)
	}
	if _, err := os.Stat(filepath.Join(avds, "tablet.avd", "snapshots", "tablet_boot")); err != nil {
		t.Fatalf("removed the referenced device's snapshot: %+v", r.Items)
	}
	if _, err := os.Stat(filepath.Join(avds, "phone.avd", "snapshots", "phone_boot")); err == nil {
		t.Fatalf("kept the unreferenced device's snapshot: %+v", r.Items)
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
		Mapped:   func() (Holds, error) { return nil, nil },
		Commands: func() ([]proc.Proc, error) { return nil, nil }}
	if r := androidAVDs(context.Background(), e); !r.Blocked {
		t.Fatalf("report %+v", r)
	}
	if _, err := os.Stat(dev); err != nil {
		t.Fatal("removed a device it could not show unused")
	}
}
