package core

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	personal = "claude/org-p/user"
	work     = "claude/org-w/user"
	spare    = "claude/org-s/user"
	openai   = "codex/user/x"
)

func fleetBoard() Board {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	live := func(id, host, harness, prof, account string) Live {
		return Live{Session: Session{ID: id, Harness: harness, Profile: prof, Account: account}, Remote: host}
	}
	lead := live("lead", "", "claude", "default", personal)
	return Board{
		At: now,
		Sessions: []Live{lead, live("mac-work", "", "claude", "claude-adaptive", work),
			live("box-pers", "box.example", "claude", "rajat-gmail", personal), live("box-codex", "box.example", "codex", "default", openai),
			live("bare-pers", "bare.example", "claude", "default", personal)},
		Profiles: []LoginProfile{{Harness: "claude", ID: "default", Account: personal}, {Harness: "claude", ID: "claude-adaptive", Account: work},
			{Harness: "claude", ID: "spare", Account: spare}, {Harness: "codex", ID: "default", Account: openai}},
		Remotes: []RemoteBoard{
			{Host: "box.example", Profiles: []LoginProfile{{Harness: "claude", ID: "default", Account: personal}, {Harness: "claude", ID: "rajat-gmail", Label: "rajat@gmail.com", Account: personal},
				{Harness: "claude", ID: "claude-adaptive", Account: work}, {Harness: "codex", ID: "default", Account: openai}}},
			{Host: "bare.example", Profiles: []LoginProfile{{Harness: "claude", ID: "default", Account: personal}}},
		},
		Fleet: Fleet{Limits: []Limit{{Harness: "claude", Account: personal, Used: 91, ResetsAt: now.Add(time.Hour)}, {Harness: "claude", Account: spare, Used: 100, ResetsAt: now.Add(time.Hour)},
			{Harness: "claude", Account: work, Used: 99, ResetsAt: now.Add(-time.Hour)}}},
		Tree: []Node{{Manager: Manager{ID: "chief"}, Live: &lead, Children: []Node{{Manager: Manager{ID: "g1"}, Agents: []Live{live("box-pers", "box.example", "claude", "rajat-gmail", personal)}}}}},
	}
}

func ids(ss []Live) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.ID)
	}
	slices.Sort(out)
	return out
}

func TestSwitchScopeMatchesEveryLoginOfTheAccount(t *testing.T) {
	w := newOrgWorld(t)
	b := fleetBoard()
	for _, tc := range []struct {
		name string
		sc   SwitchScope
		want []string
	}{
		{"by another host's login label", SwitchScope{From: "rajat@gmail.com"}, []string{"bare-pers", "box-pers", "lead"}},
		{"by default id, harness-qualified", SwitchScope{From: "claude/default"}, []string{"bare-pers", "box-pers", "lead"}},
		{"by account", SwitchScope{From: work}, []string{"mac-work"}},
		{"narrowed to a host by part of its name", SwitchScope{From: "rajat-gmail", Host: "box"}, []string{"box-pers"}},
		{"this host", SwitchScope{Host: "local"}, []string{"lead", "mac-work"}},
		{"under a chief", SwitchScope{Goal: "chief"}, []string{"box-pers", "lead"}},
		{"listed and comma-split refs, once each", SwitchScope{Refs: []string{"g1", "box-pers", "mac-w"}}, []string{"box-pers", "mac-work"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ss, err := w.core.SelectForSwitch(b, tc.sc)
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(ss); !slices.Equal(got, tc.want) {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
	if _, err := w.core.SelectForSwitch(b, SwitchScope{From: "nobody"}); err == nil {
		t.Fatal("unknown login matched")
	}
}

func TestSwitchPlanPicksEachHostsLoginOfTheTarget(t *testing.T) {
	w := newOrgWorld(t)
	b := fleetBoard()
	plan := func(tg SwitchTarget) map[string]string {
		out := map[string]string{}
		for _, p := range w.core.PlanSwitch(b, b.Sessions, tg) {
			out[p.Session.ID] = p.Harness + "/" + p.Profile
			if p.Skip != "" {
				out[p.Session.ID] = "skip"
			}
		}
		return out
	}
	for _, tc := range []struct {
		name   string
		target SwitchTarget
		want   map[string]string
	}{
		{"named login, which takes a codex session to claude", SwitchTarget{Profile: "claude-adaptive"},
			map[string]string{"lead": "claude/claude-adaptive", "mac-work": "skip", "box-pers": "claude/claude-adaptive", "box-codex": "claude/claude-adaptive", "bare-pers": "skip"}},
		{"most quota left takes the unmeasured account and skips exhausted and own ones", SwitchTarget{},
			map[string]string{"lead": "claude/claude-adaptive", "mac-work": "claude/default", "box-pers": "claude/claude-adaptive", "box-codex": "skip", "bare-pers": "skip"}},
		{"a login only the other harness has", SwitchTarget{Profile: "codex/default"},
			map[string]string{"lead": "codex/default", "mac-work": "codex/default", "box-pers": "codex/default", "box-codex": "skip", "bare-pers": "skip"}},
		{"other harness", SwitchTarget{Harness: "codex"},
			map[string]string{"lead": "codex/default", "mac-work": "codex/default", "box-pers": "codex/default", "box-codex": "skip", "bare-pers": "skip"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := plan(tc.target); !mapsEqual(got, tc.want) {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

type fakeSwitcher struct {
	mu   sync.Mutex
	got  []string
	fail string
}

func (f *fakeSwitcher) QueueProfileSwitchTo(ref, harness, id, reason string) (SwitchOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, ref+" "+harness+"/"+id)
	if strings.Contains(ref, f.fail) {
		return SwitchOutcome{}, errors.New("login not verified")
	}
	return SwitchOutcome{Message: "resumed", Queued: strings.Contains(ref, "box")}, nil
}

func TestRunSwitchesReportsEachSessionAndOnlyMovesPlannedOnes(t *testing.T) {
	w := newOrgWorld(t)
	b := fleetBoard()
	f := &fakeSwitcher{fail: "bare"}
	plan := w.core.PlanSwitch(b, b.Sessions, SwitchTarget{Profile: "claude-adaptive"})
	plan = append(plan, PlannedSwitch{Session: b.Sessions[4], Harness: "claude", Profile: "x"})
	lines, failed := RunSwitches(f, plan, "why")
	slices.Sort(f.got)
	want := []string{"bare.example/claude:default@bare-pers claude/x", "box.example/claude:rajat-gmail@box-pers claude/claude-adaptive",
		"box.example/codex:default@box-codex claude/claude-adaptive", "claude:default@lead claude/claude-adaptive"}
	if !slices.Equal(f.got, want) {
		t.Fatalf("switched %v", f.got)
	}
	if failed != 1 || len(lines) != len(plan) {
		t.Fatalf("failed=%d lines=%v", failed, lines)
	}
	out := strings.Join(lines, "\n")
	for _, s := range []string{"stays, already on that account", "queued for its turn end", "failed: login not verified"} {
		if !strings.Contains(out, s) {
			t.Fatalf("missing %q in\n%s", s, out)
		}
	}
}
