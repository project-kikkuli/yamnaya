package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestTheCarryingHostPushesItsBuildOnlyToHostsRunningAnother(t *testing.T) {
	for _, tc := range []struct {
		name string
		// runs is the build the host reported; courier makes it the host carrying this one's relays.
		runs    string
		courier bool
		// fail makes every push fail; again is how long a push of the same build waits before running again.
		fail  bool
		again time.Duration
		// checks is how often serve checks; wantPushes how many pushes ran.
		checks, wantPushes int
	}{
		{name: "same build", runs: "mine", checks: 2, wantPushes: 0},
		{name: "another build is pushed once", runs: "old", again: time.Hour, checks: 3, wantPushes: 1},
		{name: "a build too old to name itself", runs: "", again: time.Hour, checks: 1, wantPushes: 1},
		{name: "the host carrying this one's relays owns its build", runs: "old", courier: true, checks: 2, wantPushes: 0},
		{name: "a failed push waits before the next", runs: "old", fail: true, again: time.Hour, checks: 3, wantPushes: 1},
		{name: "a failed push runs again once it waited", runs: "old", fail: true, checks: 3, wantPushes: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := core.OpenStore(filepath.Join(t.TempDir(), "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			c := &core.Core{Store: st}
			runs := tc.runs
			if runs == "mine" {
				runs = sourceVersion()
			}
			if err := st.SeeVersion("box", runs, time.Now()); err != nil {
				t.Fatal(err)
			}
			if tc.courier {
				if _, err := c.ServeSync(core.RelaySync{From: "box", As: "me"}); err != nil {
					t.Fatal(err)
				}
				if err := st.SeeVersion("box", runs, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			var mu sync.Mutex
			var pushed []string
			var logged []string
			c.Log = func(line string) { mu.Lock(); logged = append(logged, line); mu.Unlock() }
			p := &buildPush{running: map[string]bool{}, again: tc.again, push: func(host string) (string, error) {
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
			if got := v["box"]; got.PushedVersion != sourceVersion() || got.Pushed.IsZero() || (got.PushError != "") != tc.fail {
				t.Errorf("box's push reads %+v, want this build pushed and its error kept only when it failed", got)
			}
			if len(logged) == 0 || !strings.Contains(logged[0], "box") || !strings.Contains(logged[0], sourceVersion()) {
				t.Errorf("serve logged %q, want a line naming the host and the build pushed", logged)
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
