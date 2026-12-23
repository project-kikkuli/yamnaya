package core

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// twoDestinationFleet is remoteWorkFleet with a second destination: a launches work for repos b and c each hold.
func twoDestinationFleet(t *testing.T) (f *fleet, repos map[string]string) {
	t.Helper()
	f = newFleet(t)
	repos = map[string]string{}
	var boards []RemoteBoard
	for _, host := range []string{"b", "c"} {
		w := f.net.hosts[host]
		repos[host] = filepath.Join(t.TempDir(), host, "app")
		boards = append(boards, RemoteBoard{Host: host, Goals: []Goal{{ID: "remote", Repo: repos[host]}}})
		w.core.RunSelf = func(args ...string) (string, error) {
			if len(args) != 2 || args[0] != "work-receive" {
				return "", fmt.Errorf("unexpected command %v", args)
			}
			var m WorkMessage
			if err := json.Unmarshal([]byte(args[1]), &m); err != nil {
				return "", err
			}
			return "remote work recorded", w.core.WorkReceive(m)
		}
	}
	f.a.core.Remotes = &sshTo{fakeRemotes: fakeRemotes{boards: boards}, hosts: map[string]*orgWorld{"b": f.b, "c": f.c}}
	return f, repos
}

func TestALaunchWaitingForCapacityOnOneHostWaitsVisiblyWithoutHoldingBackOthers(t *testing.T) {
	for _, full := range []string{"b", "c"} {
		for _, end := range []string{"capacity returns", "manager reports it"} {
			t.Run("full "+full+"/"+end, func(t *testing.T) {
				f, repos := twoDestinationFleet(t)
				g, m := f.a.goal(t, "work", "/repo/app")
				other := map[string]string{"b": "c", "c": "b"}[full]
				f.net.hosts[full].core.LaunchAdmission = func(NewLaunch) error { return &LaunchDeferred{Reason: "filesystem 7% free"} }
				for _, host := range []string{"b", "c"} {
					if _, err := f.a.core.StartNew(NewLaunch{Parent: m.Session, Repo: repos[host], Prompt: "work on " + host, Session: "worker-" + host, Source: "work-" + host}); err != nil {
						t.Fatal(err)
					}
				}
				syncWork(t, f)
				if starts := f.net.hosts[other].launches.starts; len(starts) != 1 || starts[0].Session != "worker-"+other {
					t.Fatalf("%s started %+v behind the launch waiting on %s", other, starts, full)
				}
				if starts := f.net.hosts[full].launches.starts; len(starts) != 0 {
					t.Fatalf("%s started %+v while full", full, starts)
				}
				waits := func(w *orgWorld) []string {
					t.Helper()
					got, err := w.core.RemoteLaunchWaits()
					if err != nil {
						t.Fatal(err)
					}
					var out []string
					for _, p := range got {
						out = append(out, p.Launch.Session+" "+p.Reason)
					}
					return out
				}
				if got, want := waits(f.a), []string{"worker-" + full + " on " + full + ": filesystem 7% free"}; strings.Join(got, "|") != strings.Join(want, "|") {
					t.Fatalf("origin lists %q, want %q", got, want)
				}
				if got, want := waits(f.net.hosts[full]), []string{"worker-" + full + " from a: filesystem 7% free"}; strings.Join(got, "|") != strings.Join(want, "|") {
					t.Fatalf("%s lists %q, want %q", full, got, want)
				}
				started := 1
				if end == "capacity returns" {
					f.net.hosts[full].core.LaunchAdmission = nil
				} else {
					all, err := f.a.core.Store.Assignments(g.ID)
					if err != nil {
						t.Fatal(err)
					}
					for _, a := range all {
						if a.Session == full+"/worker-"+full {
							if _, err := f.a.core.ReportAssignment(m.Session, a.ID, "FAILED: never started"); err != nil {
								t.Fatal(err)
							}
						}
					}
					started = 0
				}
				syncWork(t, f)
				if starts := f.net.hosts[full].launches.starts; len(starts) != started {
					t.Fatalf("%s started %+v once %s, want %d", full, starts, end, started)
				}
				if got := waits(f.a); len(got) != 0 {
					t.Fatalf("origin still lists %q once %s", got, end)
				}
				if end == "capacity returns" {
					if got := waits(f.net.hosts[full]); len(got) != 0 {
						t.Fatalf("%s still lists %q once %s", full, got, end)
					}
				}
			})
		}
	}
}
