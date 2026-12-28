package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestTheCarryingHostPushesItsBuildOnlyToHostsOnAnOlderCommit(t *testing.T) {
	made := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		// runs is the build the host reported and built when its commit was made; mine is when this build's was; courier makes
		// it the host carrying this one's relays.
		runs        string
		built, mine time.Time
		courier     bool
		// fail makes every push fail; again is how long a push of the same build waits before running again.
		fail  bool
		again time.Duration
		// checks is how often serve checks; wantPushes how many pushes ran.
		checks, wantPushes int
	}{
		{name: "same build", runs: "mine", built: made, mine: made, checks: 2, wantPushes: 0},
		{name: "a build from an older commit is pushed once", runs: "old", built: made.Add(-time.Hour), mine: made, again: time.Hour, checks: 3, wantPushes: 1},
		{name: "a build from a newer commit stays", runs: "new", built: made.Add(time.Hour), mine: made, checks: 2, wantPushes: 0},
		{name: "another build from a commit as old stays", runs: "other", built: made, mine: made, checks: 2, wantPushes: 0},
		{name: "a build that does not say when its commit was made is pushed once", runs: "old", mine: made, again: time.Hour, checks: 3, wantPushes: 1},
		{name: "a build too old to name itself is pushed once", runs: "", mine: made, again: time.Hour, checks: 3, wantPushes: 1},
		{name: "this build does not say when its commit was made", runs: "old", built: made.Add(-time.Hour), checks: 2, wantPushes: 0},
		{name: "the host carrying this one's relays owns its build", runs: "old", built: made.Add(-time.Hour), mine: made, courier: true, checks: 2, wantPushes: 0},
		{name: "a failed push waits before the next", runs: "old", built: made.Add(-time.Hour), mine: made, fail: true, again: time.Hour, checks: 3, wantPushes: 1},
		{name: "a failed push runs again once it waited", runs: "old", built: made.Add(-time.Hour), mine: made, fail: true, checks: 3, wantPushes: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := core.OpenStore(filepath.Join(t.TempDir(), "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			c := &core.Core{Store: st}
			if err := st.SeeVersion("box", tc.runs, tc.built, time.Now()); err != nil {
				t.Fatal(err)
			}
			if tc.courier {
				if _, err := c.ServeSync(core.RelaySync{From: "box", As: "me"}); err != nil {
					t.Fatal(err)
				}
				if err := st.SeeVersion("box", tc.runs, tc.built, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			var mu sync.Mutex
			var pushed []string
			var logged []string
			c.Log = func(line string) { mu.Lock(); logged = append(logged, line); mu.Unlock() }
			p := &buildPush{running: map[string]bool{}, again: tc.again, build: func() (string, time.Time) { return "mine", tc.mine },
				push: func(host string) (string, error) {
					mu.Lock()
					pushed = append(pushed, host)
					mu.Unlock()
					if tc.fail {
						return "", errors.New("ssh: connect to host box: Connection refused")
					}
					return "copied ym linux/amd64", nil
				}}
			for range tc.checks {
				if err := p.check(c, []string{"box"}); err != nil {
					t.Fatal(err)
				}
				p.wg.Wait()
			}
			if len(pushed) != tc.wantPushes {
				t.Fatalf("pushed to %q, want %d pushes", pushed, tc.wantPushes)
			}
			if tc.wantPushes == 0 {
				return
			}
			v, err := st.HostVersions()
			if err != nil {
				t.Fatal(err)
			}
			if got := v["box"]; got.PushedVersion != "mine" || got.Pushed.IsZero() || (got.PushError != "") != tc.fail {
				t.Errorf("box's push reads %+v, want this build pushed and its error kept only when it failed", got)
			}
			if len(logged) == 0 || !strings.Contains(logged[0], "box") || !strings.Contains(logged[0], "mine") {
				t.Errorf("serve logged %q, want a line naming the host and the build pushed", logged)
			}
		})
	}
}

func TestCarriersInACycleSettleOnTheNewestBuild(t *testing.T) {
	made := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC)
	type build struct {
		name string
		made time.Time
	}
	for _, tc := range []struct {
		name string
		// runs is each host's build at the start; carries names the hosts each one carries.
		runs    map[string]build
		carries map[string][]string
	}{
		{name: "newest at one carrier", runs: map[string]build{"a": {"new", made}, "b": {"old", made.Add(-2 * time.Hour)}, "c": {"mid", made.Add(-time.Hour)}},
			carries: map[string][]string{"a": {"b"}, "b": {"c"}, "c": {"a"}}},
		{name: "newest at a host only one carrier carries", runs: map[string]build{"a": {"old", made.Add(-time.Hour)}, "b": {"old", made.Add(-time.Hour)}, "c": {"old", made.Add(-time.Hour)}, "d": {"new", made}},
			carries: map[string][]string{"a": {"b", "d"}, "b": {"c"}, "c": {"a"}, "d": {"a"}}},
		{name: "a carrier on a build that does not say when its commit was made", runs: map[string]build{"a": {"new", made}, "b": {"undated", time.Time{}}},
			carries: map[string][]string{"a": {"b"}, "b": {"a"}}},
		{name: "two carriers on builds as old", runs: map[string]build{"a": {"one", made}, "b": {"two", made}},
			carries: map[string][]string{"a": {"b"}, "b": {"a"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			runs := maps.Clone(tc.runs)
			newest := slices.MaxFunc(slices.Collect(maps.Values(runs)), func(x, y build) int { return x.made.Compare(y.made) }).made
			pushes := map[string]*buildPush{}
			cores := map[string]*core.Core{}
			for host := range tc.carries {
				st, err := core.OpenStore(filepath.Join(t.TempDir(), "ym.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				cores[host] = &core.Core{Store: st}
				pushes[host] = &buildPush{running: map[string]bool{},
					build: func() (string, time.Time) { mu.Lock(); defer mu.Unlock(); return runs[host].name, runs[host].made },
					push: func(to string) (string, error) {
						mu.Lock()
						defer mu.Unlock()
						if runs[host].made.Before(runs[to].made) {
							t.Errorf("%s pushed %s over %s's newer %s", host, runs[host].name, to, runs[to].name)
						}
						runs[to] = runs[host]
						return "copied ym linux/amd64", nil
					}}
			}
			hear := func() {
				for host, carried := range tc.carries {
					for _, to := range carried {
						mu.Lock()
						b := runs[to]
						mu.Unlock()
						if err := cores[host].Store.SeeVersion(to, b.name, b.made, time.Now()); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			for range len(runs) + 1 {
				hear()
				for host, carried := range tc.carries {
					if err := pushes[host].check(cores[host], carried); err != nil {
						t.Fatal(err)
					}
					pushes[host].wg.Wait()
				}
			}
			before := maps.Clone(runs)
			hear()
			for host, carried := range tc.carries {
				pushes[host].check(cores[host], carried)
				pushes[host].wg.Wait()
			}
			for host, b := range runs {
				if !b.made.Equal(newest) || b != before[host] {
					t.Errorf("%s runs %s, want a build of the newest commit that stays put; hosts run %v", host, b.name, runs)
				}
			}
		})
	}
}

func TestAHostRunningThisVeryYmNeedsNoCopy(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	kernel := map[string]string{"darwin": "Darwin", "linux": "Linux"}[runtime.GOOS]
	machine := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	for _, tc := range []struct {
		name, probe string
		current     bool
		refused     string
	}{
		{name: "same ym", probe: kernel + " " + machine + "\n" + hex.EncodeToString(sum[:]) + "  /home/me/.local/bin/ym\n", current: true},
		{name: "another ym", probe: kernel + " " + machine + "\n" + strings.Repeat("0", 64) + "  /home/me/.local/bin/ym\n"},
		{name: "no ym yet", probe: kernel + " " + machine + "\n"},
		{name: "a system ym cannot run on", probe: "Plan9 " + machine + "\n", refused: "unsupported host system"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goos, arch, bin, current, err := hostBuild([]byte(tc.probe))
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("hostBuild(%q) = %v, want refused: %s", tc.probe, err, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if goos != runtime.GOOS || arch != runtime.GOARCH || len(bin) != len(raw) || current != tc.current {
				t.Errorf("hostBuild(%q) = %s/%s, %d bytes, current %v; want this ym, current %v", tc.probe, goos, arch, len(bin), current, tc.current)
			}
		})
	}
}
