package cli

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/profile"
)

func TestOwnerHostPushesPoolOnlyToCurrentHostsReportingAnother(t *testing.T) {
	for _, tc := range []struct {
		name string
		// reports is the digest the host's relay reply named, "mine" for this host's pool; runs the build it runs.
		reports, runs string
		courier       bool
		checks, want  int
	}{
		{name: "host without a pool", reports: "", runs: "mine", checks: 1, want: 1},
		{name: "host with another pool, pushed once while it still reports it", reports: "stale", runs: "mine", checks: 3, want: 1},
		{name: "host with this pool", reports: "mine", runs: "mine", checks: 2, want: 0},
		{name: "host on another build cannot take a pool", reports: "", runs: "old", checks: 2, want: 0},
		{name: "a carried host pushes nothing", reports: "", runs: "mine", courier: true, checks: 2, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := core.OpenStore(filepath.Join(dir, "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			c := &core.Core{Store: st, StateDir: dir}
			if tc.courier {
				if _, err := c.ServeSync(core.RelaySync{From: "top", As: "me"}); err != nil {
					t.Fatal(err)
				}
			}
			runs := tc.runs
			if runs == "mine" {
				runs = sourceVersion()
			}
			if err := st.SeeVersion("box", runs, time.Time{}, time.Now()); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var pushed []string
			refreshes := 0
			p := &poolPush{seen: map[string]string{}, running: map[string]bool{}, pushed: map[string]string{}, pushedAt: map[string]time.Time{}, again: time.Hour,
				refresh: func(string, time.Time) ([]string, error) { refreshes++; return nil, nil },
				push: func(host string, b profile.Bundle) error {
					mu.Lock()
					pushed = append(pushed, host)
					mu.Unlock()
					return nil
				}}
			home := t.TempDir()
			t.Setenv("HOME", home)
			b, err := profile.BuildBundle(dir, home)
			if err != nil {
				t.Fatal(err)
			}
			reports := tc.reports
			if reports == "mine" {
				reports = b.Digest
			}
			for range tc.checks {
				p.saw("box", reports)
				if err := p.check(c, []string{"box"}); err != nil {
					t.Fatal(err)
				}
				p.wg.Wait()
			}
			if len(pushed) != tc.want {
				t.Fatalf("pushed %v, want %d", pushed, tc.want)
			}
			if wantRefresh := !tc.courier; (refreshes == 1) != wantRefresh {
				t.Fatalf("refreshed %d times over %d checks", refreshes, tc.checks)
			}
		})
	}
}
