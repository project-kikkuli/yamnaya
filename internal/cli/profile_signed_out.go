package cli

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/project-kikkuli/yamnaya/internal/profile"
)

// signedOutReason is why ym moves a conversation off a login whose own status check answered that it is signed out.
const signedOutReason = "signed_out"

// answersSignedOut is the login's own status check having answered that it is signed out.
func (l launcher) answersSignedOut(ps []profile.Profile, p profile.Profile) bool {
	found, err := profile.Find(ps, p.Harness, p.ID)
	if err != nil {
		return false
	}
	out, _ := l.loginChecks([]profile.Profile{found}, "")
	return out[loginKey(found)]
}

// signedOutTarget is where a conversation on the signed-out login source goes: another login of its harness that answers it is signed in,
// whatever its account, else, past portGate, the other harness.
func (l launcher) signedOutTarget(dir string, a failoverAttempt, ps []profile.Profile, source profile.Profile, cwd string, limits []core.Limit, now time.Time) (profile.Profile, error) {
	if l.core != nil && l.core.Meter != nil && l.core.RowsUnloaded(l.core.Meter.Fleet(now)) {
		return profile.Profile{}, errRowsUnread
	}
	usable := usableLogins(dir, a, ps, limits, now)
	same := slices.DeleteFunc(slices.Clone(usable), func(p profile.Profile) bool {
		return p.Harness != source.Harness || profile.ID(p.ID) == profile.ID(source.ID) || p.Account == "" || !p.SubscriptionSafe(cwd)
	})
	signedOut, unanswered := l.loginChecks(same, "")
	for _, p := range same {
		if !signedOut[loginKey(p)] && !unanswered[loginKey(p)] {
			return p, nil
		}
	}
	for _, p := range same {
		if unanswered[loginKey(p)] {
			return profile.Profile{}, errors.New(unansweredReason(p))
		}
	}
	other, err := failoverTarget(usable, core.Exhaustion{Harness: core.Other(source.Harness), Account: source.Account}, cwd)
	if err != nil {
		return profile.Profile{}, err
	}
	e := core.Exhaustion{Harness: source.Harness, Profile: source.ID, Account: source.Account}
	if err = l.portGate(dir, a, ps, e, limits, now); err != nil {
		return profile.Profile{}, err
	}
	return other, nil
}

// moveSignedOut moves each local session at rest on a login that answers it is signed out to a login that can carry on its conversation.
func (l launcher) moveSignedOut(dir string, ps []profile.Profile, b core.Board, byID map[string]launch.Record, killed map[string]bool) error {
	// It reads serve's status cache, which asks in the background, so a pass never waits on a login's check.
	if l.statuses == nil {
		return nil
	}
	for _, s := range b.Sessions {
		if s.Remote != "" || s.ID == "" || s.Prompt != nil || s.Status != core.Idle && s.Status != core.Waiting {
			continue
		}
		source, err := profile.Find(ps, s.Harness, s.Profile)
		if err != nil {
			continue
		}
		if out, known := l.signedOut(s.Harness, s.Profile); !known || !out {
			continue
		}
		rec, ok := byID[s.ID]
		if !ok || profile.ID(rec.Profile) != profile.ID(s.Profile) || rec.IsLanded() || !rec.Killed.IsZero() || killed[s.ID] {
			continue
		}
		if l.core != nil && (l.core.Off(s.ID) || b.ThrottleHolds(s.ID)) {
			continue
		}
		pending, err := loadMigration(dir, s.Harness, s.ID)
		if err != nil {
			return err
		}
		if pending.Version != 0 && pending.State != "running" || switchIdentity(s, rec) != nil {
			continue
		}
		a, err := loadFailover(dir, s.Harness, s.ID)
		if err != nil {
			return err
		}
		event := fmt.Sprintf("signed-out-%s-%s-%d", s.ID, profile.ID(source.ID), s.PID)
		target, chooseErr := l.signedOutTarget(dir, a, ps, source, rec.Worktree.Path, b.Fleet.Limits, b.At)
		if a.Event == event && (a.State.Status == "switched" || a.State.Status == "closed" || a.State.Status == "blocked" && chooseErr != nil && a.State.Reason == chooseErr.Error()) {
			continue
		}
		if a.Event == event && a.State.Status == "blocked" && a.Failed[a.State.Target].After(b.At) {
			continue
		}
		a.Event = event
		a.State = core.FailoverState{Session: s.ID, Profile: s.Profile, Account: s.Account, Status: "switching", Reason: signedOutReason}
		if chooseErr != nil {
			a.State.Status, a.State.Reason = "blocked", chooseErr.Error()
			if err = saveFailover(dir, s.Harness, a); err != nil {
				return err
			}
			continue
		}
		if l.core != nil && !l.core.CanResume() {
			continue
		}
		a.State.Target = target.ID
		if err = saveFailover(dir, s.Harness, a); err != nil {
			return err
		}
		if err = claimLogin(dir, target, b.At); err != nil {
			return err
		}
		note := fmt.Sprintf("The prior turn could not run because %s profile %s is signed out. ym moved this same conversation to %s profile %s. Inspect filesystem effects before continuing the unfinished work, and do not blindly replay the previous prompt.", s.Harness, source.ID, target.Harness, target.ID)
		out, switchErr := l.failoverSwitch(rec, target, note, fmt.Sprintf("the %s login %s is signed out", s.Harness, source.ID))
		l.landSwitch(&a, target, out, switchErr, b.At)
		if err = saveFailover(dir, s.Harness, a); err != nil {
			return err
		}
	}
	return nil
}
