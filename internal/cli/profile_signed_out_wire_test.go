package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/profile"
)

// A session at rest on a login that answers it is signed out moves on: to a signed-in login of its harness, else to the other harness.
func TestWireASessionOnASignedOutLoginMovesOn(t *testing.T) {
	isolate(t, func(t *testing.T) {
		for _, c := range []struct {
			name           string
			out, hang      func(*wireWorld) []profile.Profile
			on             string
			ports, waiting bool
			// codexDefault is the one codex login named default, like a claude login, which a pending port must not mistake for its landing.
			codexDefault bool
		}{
			{name: "every claude login signed out ports to codex", on: "default", ports: true,
				out: func(w *wireWorld) []profile.Profile { return []profile.Profile{w.def, w.work, w.other} }},
			{name: "every claude login signed out ports to the codex login named default", on: "default", ports: true, codexDefault: true,
				out: func(w *wireWorld) []profile.Profile { return []profile.Profile{w.def, w.work, w.other} }},
			{name: "a signed-in claude login takes it", on: "claude-work",
				out: func(w *wireWorld) []profile.Profile { return []profile.Profile{w.def, w.other} }},
			{name: "a claude login that never answers holds it", on: "default", waiting: true,
				out:  func(w *wireWorld) []profile.Profile { return []profile.Profile{w.def, w.other} },
				hang: func(w *wireWorld) []profile.Profile { return []profile.Profile{w.work} }},
			{name: "its own login signed in keeps it", on: "default",
				out: func(w *wireWorld) []profile.Profile { return nil }},
		} {
			t.Run(c.name, func(t *testing.T) {
				w := newWireWorld(t)
				if c.codexDefault {
					ps, err := profile.Load(w.state)
					if err != nil {
						t.Fatal(err)
					}
					cx, err := profile.Find(ps, "codex", "default")
					if err != nil {
						t.Fatal(err)
					}
					subscriptionIdentity(t, &cx)
				} else {
					w.addCodex(t)
				}
				ports := countPorts(w)
				w.land(t)
				for _, p := range c.out(w) {
					putProfileFile(t, filepath.Join(p.Root, "out"), "")
				}
				if c.hang != nil {
					for _, p := range c.hang(w) {
						putProfileFile(t, filepath.Join(p.Root, "hang"), "")
					}
				}
				on := func() string {
					rec, _ := w.l.records.Find(w.rec.Key)
					return rec.Profile
				}
				for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline) && *ports == 0 && on() == "default"; {
					w.pass(t, 20*time.Second)
					time.Sleep(wireBudget / 2)
				}
				for range 2 {
					w.pass(t, 20*time.Second)
				}
				a, err := loadFailover(w.state, "claude", profileConversation)
				if err != nil {
					t.Fatal(err)
				}
				if on() != c.on || (*ports > 0) != c.ports {
					t.Fatalf("on %q with %d ports; want %q, ports %v; failover %+v", on(), *ports, c.on, c.ports, a.State)
				}
				if rec, _ := w.l.records.Find(w.rec.Key); c.ports && (rec.Harness != "claude" || rec.ConfigRoot != w.def.Root) {
					t.Fatalf("a port that never ran left the record on %s %s", rec.Harness, rec.ConfigRoot)
				}
				if c.waiting != strings.Contains(a.State.Reason, "has not answered") {
					t.Fatalf("reason %q", a.State.Reason)
				}
			})
		}
	})
}
