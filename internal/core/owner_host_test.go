package core

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOnlyTheHostTheOwnerSitsAtRaisesTheirNotifications(t *testing.T) {
	for _, tc := range []struct {
		name string
		// ownerOnA and ownerOnB are what ym owner-host set on each host: "-" never set, "" this host, else a host's name.
		ownerOnA, ownerOnB string
		// want is the host whose notifications each host's done goal raises.
		want map[string]string
	}{
		{name: "never set, so the owner sits at the carrying host", ownerOnA: "-", ownerOnB: "-", want: map[string]string{"a": "a", "b": "a"}},
		{name: "the carried host is the owner's and the carrying host says so", ownerOnA: "b", ownerOnB: "", want: map[string]string{"a": "b", "b": "b"}},
		{name: "both say they are the owner's", ownerOnA: "", ownerOnB: "", want: map[string]string{"a": "a", "b": "b"}},
		{name: "the carried host alone says it is the owner's", ownerOnA: "-", ownerOnB: "", want: map[string]string{"a": "a", "b": "b"}},
		{name: "the carrying host alone says the carried host is, so each still raises once", ownerOnA: "b", ownerOnB: "-", want: map[string]string{"a": "b", "b": "a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFleet(t)
			on := map[string]*orgWorld{"a": f.a, "b": f.b}
			notified := map[string][]string{}
			for name, w := range on {
				w.core.Notify = func(title, body string) error {
					notified[name] = append(notified[name], title)
					return nil
				}
			}
			for name, setting := range map[string]string{"a": tc.ownerOnA, "b": tc.ownerOnB} {
				if setting == "-" {
					continue
				}
				if err := on[name].core.Store.SetOwnerHost(setting); err != nil {
					t.Fatal(err)
				}
			}
			goals := map[string]string{}
			for name, w := range on {
				g, _ := w.goal(t, "ship it on "+name, "/repo/app")
				goals[name] = g.Name
				if _, _, err := w.core.RecordGoalEvent(g.ID, EventDone, "shipped", ""); err != nil {
					t.Fatal(err)
				}
			}
			for range 3 {
				for _, w := range on {
					if err := w.core.NotifyOwner(); err != nil {
						t.Fatal(err)
					}
				}
				f.sync(t)
			}
			for from, at := range tc.want {
				for host, got := range notified {
					title := "ym: " + goals[from] + " done"
					if host != from {
						title = "ym: " + from + " " + goals[from] + " done"
					}
					n := 0
					for _, s := range got {
						if strings.HasPrefix(s, title) {
							n++
						}
					}
					want := 0
					if host == at {
						want = 1
					}
					if n != want {
						t.Errorf("%s raised %s's done %d times, want %d; it raised %q", host, from, n, want, got)
					}
				}
			}
		})
	}
}

func TestEachHostLearnsTheBuildOfEveryHostItTradesRelaysWith(t *testing.T) {
	for _, tc := range []struct {
		name string
		// started has a start work on b after the sync, as a host does with a launch it carries there.
		started bool
	}{
		{name: "relays alone"},
		{name: "a then starts work on b", started: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFleet(t)
			made := map[string]time.Time{"a": time.Unix(1_800_000_000, 0), "b": time.Unix(1_800_003_600, 0)}
			for name, w := range map[string]*orgWorld{"a": f.a, "b": f.b, "c": f.c} {
				w.core.Version = func() string { return "build-" + name }
				w.core.Built = func() time.Time { return made[name] }
			}
			f.sync(t)
			if tc.started {
				f.b.core.ServeSync(RelaySync{From: "a", As: "b", Start: &RemoteAssignment{Origin: "c", Host: "b"}})
			}
			versions, err := f.a.core.Store.HostVersions()
			if err != nil || versions["b"].Version != "build-b" || !versions["b"].Built.Equal(made["b"]) || versions["c"].Version != "build-c" || !versions["c"].Built.IsZero() {
				t.Errorf("a heard builds %+v (%v), want b's with its commit time and c's with none", versions, err)
			}
			theirs, err := f.b.core.Store.HostVersions()
			if err != nil || theirs["a"].Version != "build-a" || !theirs["a"].Built.Equal(made["a"]) {
				t.Errorf("b heard builds %+v (%v), want a's with its commit time", theirs, err)
			}
		})
	}
}

func TestOwnerHostHearsThePoolEachHostHolds(t *testing.T) {
	f := newFleet(t)
	f.b.core.PoolDigest = func() string { return "pool-1" }
	heard := map[string]string{}
	f.a.core.SawPool = func(host, digest string) { heard[host] = digest }
	f.sync(t)
	if len(heard) != 2 || heard["b"] != "pool-1" || heard["c"] != "" {
		t.Errorf("a heard pools %v, want b's pool-1 and c holding none", heard)
	}
}

func TestWorkSentToTheOwnersHostStartsThereAndReportsBack(t *testing.T) {
	f := newFleet(t)
	if got, err := f.a.core.Store.RouteHost("owner"); err != nil || got != "a" {
		t.Fatalf("the owner's host routes owner to %q, %v", got, err)
	}
	to, err := f.b.core.Store.RouteHost("@owner")
	if err != nil || to != "a" {
		t.Fatalf("a carried host routes owner to %q, %v", to, err)
	}
	g, m := f.b.goal(t, "needs the owner's login", "/repo/app")
	if _, err := f.b.core.StartNew(NewLaunch{Host: to, Parent: m.Session, Repo: "app", Prompt: "check the login", Session: "owner-worker", Source: "owner:1"}); err != nil {
		t.Fatal(err)
	}
	syncWork(t, f)
	if len(f.a.launches.starts) != 1 {
		t.Fatalf("the owner's host started %d workers", len(f.a.launches.starts))
	}
	assignments, err := f.b.core.Store.Assignments(g.ID)
	if err != nil || len(assignments) != 1 {
		t.Fatalf("assignments %+v %v", assignments, err)
	}
	if _, err := f.a.core.ReportAssignment("owner-worker", assignments[0].ID, "role is EngUser"); err != nil {
		t.Fatal(err)
	}
	syncWork(t, f)
	if got, _ := f.b.core.Store.Assignments(g.ID); got[0].Report == 0 {
		t.Fatalf("the report did not reach the manager: %+v", got)
	}
	if self, _ := f.a.core.Store.RelaySelf(); self.Courier != "" || self.Name != "a" {
		t.Fatalf("work from a carried host made the owner's host %+v", self)
	}
	if err := f.b.core.Store.SetOwnerHost(""); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.b.core.Store.RouteHost("owner"); got != "b" {
		t.Fatalf("a host ym owner-host made the owner's routes owner to %q", got)
	}
}

func TestAHostRoutesToEveryHostThatDialsInWhicheverCarriedItLast(t *testing.T) {
	for _, tc := range []struct {
		name string
		// cAfter has c sync b after a did, as a second host dialing in does.
		cAfter bool
	}{
		{name: "the host that dialed in last"},
		{name: "a host that dialed in before another", cAfter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFleet(t)
			if tc.cAfter {
				if err := f.c.core.SyncRelays([]string{"b"}, f.net); err != nil {
					t.Fatal(err)
				}
			}
			for _, ref := range []string{"a", "c"} {
				want := ref
				if ref == "c" && !tc.cAfter {
					continue
				}
				if got, err := f.b.core.Store.RouteHost(ref); err != nil || got != want {
					t.Errorf("b routes %s to %q, %v", ref, got, err)
				}
			}
		})
	}
}

func TestRefsNamingAHostThatDialedInRouteThereWhicheverHostSyncedLast(t *testing.T) {
	for _, last := range []string{"laptop", "five"} {
		t.Run(last+" synced last", func(t *testing.T) {
			w := newOrgWorld(t)
			for _, from := range []string{"laptop", "five"} {
				if from == last {
					continue
				}
				if _, err := w.core.ServeSync(RelaySync{As: "three", From: from, Peers: []string{"four"}}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := w.core.ServeSync(RelaySync{As: "three", From: last, Peers: []string{"four"}}); err != nil {
				t.Fatal(err)
			}
			if host, rest, ok := w.core.RemoteRef("laptop/abc"); !ok || host != "laptop" || rest != "abc" {
				t.Errorf("RemoteRef laptop/abc = %q %q %v", host, rest, ok)
			}
			if r := w.core.ParseItemRef("laptop/G4"); r.Host != "laptop" || r.ID != "G4" {
				t.Errorf("ParseItemRef laptop/G4 = %+v", r)
			}
			if _, err := w.core.RunOrRelay("laptop", "kill", "abc"); err != nil {
				t.Errorf("kill on laptop: %v", err)
			}
			if _, err := w.core.RunOrRelay("gone", "kill", "abc"); !errors.Is(err, ErrNotFound) {
				t.Errorf("kill on a host never traded with: %v", err)
			}
			hosts, err := w.core.Store.TradedHosts()
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(hosts)
			if !slices.Equal(hosts, []string{"five", "four", "laptop"}) {
				t.Errorf("traded hosts %v", hosts)
			}
		})
	}
}
