package core

import (
	"fmt"
	"testing"
	"time"
)

type managerResumeHook struct {
	*resumes
	during func()
}

func (r *managerResumeHook) Resume(session, prompt, start string) (string, bool, error) {
	r.during()
	return r.resumes.Resume(session, prompt, start)
}

func TestResumingManagerKeepsOwnershipAcrossStoreHandles(t *testing.T) {
	for _, result := range []string{"success", "failure", "capacity refusal"} {
		t.Run(result, func(t *testing.T) {
			w, r := resumeWorld(t)
			_, m := w.goal(t, "work", "/repo/app")
			w.stop(m.Session)
			w.clock = w.clock.Add(StartGrace)
			w.core.LaunchAdmission = deferAll("pressure")
			w.supervise(t)
			w.core.LaunchAdmission = nil
			var path string
			if err := w.core.Store.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
				t.Fatal(err)
			}
			store, err := OpenStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			other := &Core{Store: store, Now: w.core.Now, StateDir: w.core.StateDir}
			calls := 0
			w.core.Launches = &managerResumeHook{resumes: r, during: func() {
				calls++
				w.clock = w.clock.Add(StartGrace + time.Second)
				before, err := store.Manager(m.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := other.ReplaceManager(w.board(t), m.ID); err == nil {
					t.Fatal("another store replaced an active resume")
				}
				if _, err := other.KillGoal(w.board(t), m.ID); err == nil {
					t.Fatal("another store killed an active resume")
				}
				after, err := store.Manager(m.ID)
				if err != nil || after != before {
					t.Fatalf("contender changed manager: before %+v after %+v: %v", before, after, err)
				}
				switch result {
				case "failure":
					r.fail[m.Session] = fmt.Errorf("resume failed")
				case "capacity refusal":
					r.fail[m.Session] = &LaunchDeferred{Reason: "pressure returned"}
				}
			}}
			if err := w.core.DrainLaunches(w.board(t)); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("resume called %d times", calls)
			}
			var state string
			want := map[string]string{"success": "started", "failure": "failed", "capacity refusal": "pending"}[result]
			if err := store.db.QueryRow(`SELECT state FROM ym_pending_launches WHERE id=?`, managerLaunchID(m.ID)).Scan(&state); err != nil || state != want {
				t.Fatalf("late resume state %q, want %q: %v", state, want, err)
			}
		})
	}
}
