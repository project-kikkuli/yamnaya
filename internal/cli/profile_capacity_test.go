package cli

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/launch"
)

func TestQuotaHandoffWaitsForMachineAdmission(t *testing.T) {
	for _, recorded := range []bool{false, true} {
		name := "source_still_running"
		if recorded {
			name = "recorded_destination_after_source_stopped"
		}
		t.Run(name, func(t *testing.T) {
			w := newQueueWorld(t, "claude", "")
			w.session.Status = core.Idle
			w.l.core.LaunchAdmission = func(core.NewLaunch) error { return &core.LaunchDeferred{Reason: "memory pressure level 2"} }
			if recorded {
				*w.alive = false
				m := migration{Version: 1, Source: w.rec, Destination: w.work, State: "prepared", Since: time.Now()}
				if _, err := w.l.finishMigration(m); err != nil {
					t.Fatal(err)
				}
				m = w.migration(t)
				m.Blocked = "queued for machine capacity: memory pressure level 2; original conversation: preserved"
				if err := saveMigration(w.state, m); err != nil {
					t.Fatal(err)
				}
			} else {
				_, err := w.l.QueueProfileSwitch(w.rec.Key, "claude-work", exhaustedReason)
				if !errors.Is(err, core.ErrLaunchDeferred) {
					t.Fatalf("switch error = %v", err)
				}
				if *w.signals != 0 || !*w.alive {
					t.Fatal("capacity wait stopped the source")
				}
			}
			w.serve(t)
			m := w.migration(t)
			if !m.CapacityWait || !strings.Contains(w.l.PendingSwitches()["claude:"+profileConversation].String(), "waiting for machine memory") {
				t.Fatalf("pending handoff = %+v", m)
			}
			w.l.core.LaunchAdmission = nil
			w.serve(t)
			m = w.migration(t)
			if m.State != "running" || m.CapacityWait {
				t.Fatalf("admitted handoff = %+v", m)
			}
			rec, _ := w.l.records.Find(w.rec.Key)
			if rec.Profile != "claude-work" || !strings.Contains(resumed(t, w.ran), profileConversation) {
				t.Fatalf("resumed record = %+v", rec)
			}
		})
	}
}

func TestQuotaOwnerAttentionFollowsUnresolvedStoppedWork(t *testing.T) {
	for _, status := range []string{"idle", "dormant", "blocked", "switched", "capacity"} {
		t.Run(status, func(t *testing.T) {
			w := newQueueWorld(t, "claude", "")
			w.session.Status = core.Idle
			if status == "dormant" {
				*w.alive = false
			}
			if status != "idle" && status != "dormant" {
				a := failoverAttempt{Recorded: "quota-stop", On: w.def.Account, State: core.FailoverState{Session: profileConversation, Status: status}}
				if err := saveFailover(w.state, "claude", a); err != nil {
					t.Fatal(err)
				}
			}
			if status == "capacity" {
				m := migration{Version: 1, Source: w.rec, Destination: w.work, State: "queued", CapacityWait: true, Blocked: "memory pressure"}
				if err := saveMigration(w.state, m); err != nil {
					t.Fatal(err)
				}
			}
			b, err := w.l.core.Board()
			if err != nil {
				t.Fatal(err)
			}
			got, err := w.l.sessionOn(w.def, b, []launch.Record{w.rec})
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if status == "blocked" {
				want = profileConversation
			}
			if got != want {
				t.Fatalf("owner attention session = %q, want %q", got, want)
			}
		})
	}
}

func TestQuotaHandoffDeliversContinuationWithoutChargingCopiedSourceStop(t *testing.T) {
	for _, c := range []struct {
		name                                                                      string
		migrated, sameAccount, fresh, destinationFull, destinationBarred, oldStop bool
		want                                                                      int
	}{
		{name: "copied source quota", migrated: true, want: 1},
		{name: "new destination quota", migrated: true, fresh: true},
		{name: "destination allowance exhausted", migrated: true, destinationFull: true},
		{name: "destination account barred", migrated: true, destinationBarred: true},
		{name: "old source stop with current destination bar", migrated: true, destinationBarred: true, oldStop: true},
		{name: "same account restart", migrated: true, sameAccount: true},
		{name: "unproven account change"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newQueueWorld(t, "claude", "")
			attached := time.Now()
			dest := w.work
			if c.sameAccount {
				dest.Account = w.def.Account
			}
			if c.migrated {
				if err := saveMigration(w.state, migration{Version: 1, Source: w.rec, Destination: dest, State: "running"}); err != nil {
					t.Fatal(err)
				}
			}
			rec := w.rec
			setRecordProfile(&rec, dest)
			rec.AttachedAt = attached
			if err := w.l.records.Save(rec); err != nil {
				t.Fatal(err)
			}
			w.session.Profile, w.session.Account, w.session.ConfigRoot = dest.ID, dest.Account, dest.Root
			w.session.Status, w.session.QuotaAt = core.Idle, attached.Add(-time.Minute)
			if c.fresh {
				w.session.QuotaAt = attached.Add(time.Minute)
			}
			if c.oldStop {
				w.session.QuotaAt = attached.Add(-2 * time.Hour)
			}
			delivered := 0
			w.l.core.BackgroundSend = func(core.Live, string) error { delivered++; return nil }
			if err := w.l.core.RequestDirective(profileConversation, "Continue the interrupted assignment"); err != nil {
				t.Fatal(err)
			}
			b, err := w.l.core.Board()
			if err != nil {
				t.Fatal(err)
			}
			if c.destinationFull {
				b.Fleet.Limits = []core.Limit{{Harness: "claude", Profile: dest.ID, Account: dest.Account, Name: "7d", Used: 100, ResetsAt: attached.Add(time.Hour)}}
			}
			if c.destinationBarred {
				if err := recordStop(w.state, dest, attached, attached.Add(time.Hour), nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.l.core.DispatchActions(b); err != nil {
				t.Fatal(err)
			}
			if delivered != c.want {
				t.Fatalf("continuations delivered = %d, want %d", delivered, c.want)
			}
			if err := w.l.core.DispatchActions(b); err != nil {
				t.Fatal(err)
			}
			if delivered != c.want {
				t.Fatal("continuation delivered more than once")
			}
		})
	}
}
