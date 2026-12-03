package core

import (
	"strings"
	"testing"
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
	f := newFleet(t)
	for name, w := range map[string]*orgWorld{"a": f.a, "b": f.b, "c": f.c} {
		w.core.Version = func() string { return "build-" + name }
	}
	f.sync(t)
	versions, err := f.a.core.Store.HostVersions()
	if err != nil || versions["b"].Version != "build-b" || versions["c"].Version != "build-c" {
		t.Errorf("a heard builds %+v (%v), want b's and c's", versions, err)
	}
	theirs, err := f.b.core.Store.HostVersions()
	if err != nil || theirs["a"].Version != "build-a" {
		t.Errorf("b heard builds %+v (%v), want a's", theirs, err)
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
