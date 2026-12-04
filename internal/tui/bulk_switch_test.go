package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func TestSwitchLoginMovesMarkedSessionsAfterListingThem(t *testing.T) {
	for _, tc := range []struct {
		name, typed string
		marks       []string
		want        []string
	}{
		{"marked sessions to a named login", "work", []string{"s1", "s2"}, []string{"claude:default@s1 claude/work", "claude:default@s2 claude/work"}},
		{"no marks takes the broadcast scope, empty the most quota left", "", nil, []string{"claude:default@s1 claude/work", "claude:default@s2 claude/work"}},
		{"to the other harness", "codex", []string{"s2"}, []string{"claude:default@s2 codex/default"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sw := &switching{launches: &launches{}}
			m := New(&core.Core{Launches: sw})
			b := broadcastBoard()
			for i := range b.Sessions {
				b.Sessions[i].Harness, b.Sessions[i].Profile, b.Sessions[i].Account = "claude", "default", "me@home"
			}
			for i := range b.Projects[0].Sessions {
				b.Projects[0].Sessions[i] = b.Sessions[i]
			}
			b.Profiles = []core.LoginProfile{{Harness: "claude", ID: "default", Account: "me@home"}, {Harness: "claude", ID: "work", Account: "me@work"}, {Harness: "codex", ID: "default", Account: "me@openai"}}
			m.board, m.mode, m.detail = b, modeDetail, "p1"
			for _, id := range tc.marks {
				m = press(t, to(t, m, isSession(id)), "space")
			}
			if len(tc.marks) == 0 {
				m = to(t, m, func(r row) bool { return r.dormant != nil })
			}
			m = press(t, m, switchManyKey)
			if m.mode != modeInput || m.inKind != inSwitchMany {
				t.Fatalf("@ did not ask for a login: mode %v, message %q", m.mode, m.message)
			}
			m = press(t, m, strings.Split(tc.typed, "")...)
			next, cmd := m.Update(keyOf("enter"))
			next, _ = next.(Model).Update(cmd())
			m = next.(Model)
			if m.mode != modeConfirm || len(sw.switched) != 0 {
				t.Fatalf("switched before asking: mode %v, %v, %q", m.mode, sw.switched, m.message)
			}
			if len(m.confirmDetails) != len(tc.want)+2 {
				t.Fatalf("listed %q", m.confirmDetails)
			}
			next, cmd = m.Update(keyOf("y"))
			next, _ = next.(Model).Update(cmd())
			m = next.(Model)
			slices.Sort(sw.switched)
			if !slices.Equal(sw.switched, tc.want) {
				t.Fatalf("switched %q, want %q", sw.switched, tc.want)
			}
			if len(m.picked)+len(m.killPicked) != 0 || !strings.Contains(m.message, "switched") {
				t.Fatalf("marks %v, message %q", m.killPicked, m.message)
			}
		})
	}
}
