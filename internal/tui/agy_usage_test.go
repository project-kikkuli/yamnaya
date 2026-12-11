package tui

import (
	"github.com/project-kikkuli/yamnaya/internal/core"
	"testing"
)

func TestAntigravityUsageIsNativeAndMixedTotalsAreIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name      string
		harnesses []string
		want      string
	}{
		{"native", []string{"agy"}, "native usage: agy -p /usage"},
		{"mixed", []string{"agy", "codex"}, "usage incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := Model{board: core.Board{Fleet: core.Fleet{Ready: true}}}
			var sessions []core.Live
			for _, h := range tc.harnesses {
				sessions = append(sessions, core.Live{Session: core.Session{Harness: h, ID: h}})
			}
			p := core.Project{Sessions: sessions}
			for _, got := range []string{m.spend(sessions...), m.missionSpend(p), m.dollars(p)} {
				if got != tc.want {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
			}
			spend := core.Spend{USD: 0}
			n := core.Node{Manager: core.Manager{Harness: tc.harnesses[0]}, Stats: core.Stats{Spend: &spend}}
			if len(tc.harnesses) > 1 {
				n.Manager.Harness = "codex"
				n.Children = []core.Node{{Manager: core.Manager{Harness: "agy"}, Stats: core.Stats{Spend: &spend}}}
			}
			if got := nodeStats(n); got.Spend != nil {
				t.Fatalf("goal claims known spend: %+v", got.Spend)
			}
		})
	}
}
