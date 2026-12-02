package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/proc"
)

func fixture(t *testing.T) *Adapter {
	t.Helper()
	return &Adapter{
		Dir: filepath.Join("testdata", "home"),
		Bin: "claude",
		Cwd: func(int) string { return "" },
		Now: time.Now,
	}
}

func p(pid int, args ...string) proc.Proc {
	return proc.Proc{PID: pid, PPID: 1, TTY: "/dev/ttys00" + string(rune('0'+pid%10)), Args: args}
}

func byPID(sessions []core.Session) map[int]core.Session {
	m := map[int]core.Session{}
	for _, s := range sessions {
		m[s.PID] = s
	}
	return m
}

func TestDiscoverReadsStateTranscriptAndCrew(t *testing.T) {
	a := fixture(t)
	open := filepath.Join(a.Dir, "projects", "-Users-me-src-app", "33333333-cccc-4ccc-8ccc-333333333333.jsonl")
	info, err := os.Stat(open)
	must(t, err)
	a.Now = func() time.Time { return info.ModTime().Add(time.Minute) }
	got := byPID(a.Discover([]proc.Proc{
		p(101, "claude"),
		p(102, "claude", "--continue"),
		p(103, "claude", "--resume", "33333333-cccc-4ccc-8ccc-333333333333"),
		p(104, "claude"),
	}))
	waiting := got[101]
	if waiting.ID != "11111111-aaaa-4aaa-8aaa-111111111111" || waiting.Title != "Flaky login test" || waiting.Status != core.Waiting ||
		waiting.WaitingFor != "permission prompt" || waiting.Cwd != "/Users/me/src/app" {
		t.Errorf("101 = %+v", waiting)
	}
	if len(waiting.Crew) != 3 {
		t.Fatalf("101 crew = %+v, want the three readable agents, workflow agent included", waiting.Crew)
	}
	crew := map[string]core.Member{}
	for _, m := range waiting.Crew {
		crew[m.Name] = m
	}
	if m := crew["reviewer"]; !m.Teammate || m.Status != core.Idle {
		t.Errorf("teammate = %+v", m)
	}
	for _, name := range []string{"Run the test suite", "batch-1"} {
		if m := crew[name]; m.Teammate || m.Status != core.Done {
			t.Errorf("subagent %q = %+v", name, m)
		}
	}
	if s := got[102]; s.Title != "Release notes" || s.Status != core.Idle {
		t.Errorf("102 = %+v", s)
	}
	if s := got[103]; s.ID != "33333333-cccc-4ccc-8ccc-333333333333" || s.Title != "Plan the migration" || s.Status != core.Busy {
		t.Errorf("corrupt state file should fall back to argv and transcript; 103 = %+v", s)
	}
	if s := got[104]; s.ID != "" || s.Status != core.Unknown || s.TTY == "" {
		t.Errorf("unreadable session should stay listed with unknown fields; 104 = %+v", s)
	}
}

func TestBusySessionHasBusyCrewMidToolCall(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "projects", "-Users-me-x", "44444444-dddd-4ddd-8ddd-444444444444", "subagents")
	must(t, os.MkdirAll(sub, 0o755))
	must(t, os.MkdirAll(filepath.Join(dir, "sessions"), 0o755))
	write(t, filepath.Join(dir, "sessions", "7.json"), `{"pid":7,"sessionId":"44444444-dddd-4ddd-8ddd-444444444444","cwd":"/Users/me/x","status":"busy"}`)
	write(t, filepath.Join(dir, "projects", "-Users-me-x", "44444444-dddd-4ddd-8ddd-444444444444.jsonl"), `{"type":"user","message":{"content":"go"}}`+"\n")
	write(t, filepath.Join(sub, "agent-b1.meta.json"), `{"description":"Build it"}`)
	write(t, filepath.Join(sub, "agent-b1.jsonl"), `{"type":"assistant","message":{"content":[],"stop_reason":"tool_use"}}`+"\n")
	a := &Adapter{Dir: dir, Now: time.Now}
	s := a.Discover([]proc.Proc{p(7, "claude")})[0]
	if s.Status != core.Busy || len(s.Crew) != 1 || s.Crew[0].Status != core.Busy {
		t.Fatalf("session = %+v", s)
	}
}

func TestSessionIDFromStateThenArgv(t *testing.T) {
	a := fixture(t)
	cases := []struct {
		proc proc.Proc
		want string
	}{
		{p(101, "claude"), "11111111-aaaa-4aaa-8aaa-111111111111"},
		{p(103, "claude", "-r", "abc"), "abc"},
		{p(105, "claude", "--session-id=def"), "def"},
		{p(106, "claude"), ""},
	}
	for _, c := range cases {
		if got := a.SessionID(c.proc); got != c.want {
			t.Errorf("SessionID(%v) = %q, want %q", c.proc.Args, got, c.want)
		}
	}
}

func TestOwnsSessionProcessesOnly(t *testing.T) {
	a := fixture(t)
	a.Dir = t.TempDir()
	writeState(t, a.Dir, 2, map[string]any{"pid": 2, "sessionId": "job", "kind": "bg"})
	cases := map[string]struct {
		args []string
		want bool
		pid  int
	}{
		"interactive":     {[]string{"/opt/bin/claude", "--resume", "x"}, true, 1},
		"headless":        {[]string{"claude", "-p", "do it"}, true, 1},
		"node launcher":   {[]string{"node", "/usr/lib/claude", "--continue"}, true, 1},
		"prompt words":    {[]string{"claude", "fix", "it", "then", "update", "mcp"}, true, 1},
		"subcommand":      {[]string{"claude", "update"}, false, 1},
		"chrome host":     {[]string{"claude", "--chrome-native-host"}, false, 1},
		"mcp server":      {[]string{"claude", "mcp", "serve"}, false, 1},
		"other program":   {[]string{"codex"}, false, 1},
		"claimed spare":   {[]string{"claude bg-spare", "--bg-spare", "/tmp/s.claim.sock"}, true, 2},
		"unclaimed spare": {[]string{"claude bg-spare", "--bg-spare", "/tmp/t.claim.sock"}, false, 3},
		"background pty":  {[]string{"claude bg-pty-host", "--bg-pty-host", "/tmp/s.pty.sock"}, false, 2},
		"other titled":    {[]string{"claude daemon", "run"}, false, 2},
	}
	for name, c := range cases {
		if got := a.Owns(proc.Proc{PID: c.pid, Args: c.args}); got != c.want {
			t.Errorf("%s: Owns = %v, want %v", name, got, c.want)
		}
	}
}

func TestResumeNamesTheSessionWithPermissionPromptsOff(t *testing.T) {
	got := fixture(t).Resume("abc")
	if !slices.Contains(got, "--dangerously-skip-permissions") || got[len(got)-2] != "--resume" || got[len(got)-1] != "abc" {
		t.Fatalf("Resume = %v", got)
	}
}

func dialog(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name+".txt"))
	must(t, err)
	return string(b)
}

func TestParsePromptFromRealDialogs(t *testing.T) {
	cases := map[string]core.Prompt{
		"claude-bash":     {Tool: "Bash", Detail: "rm -rf build/ && mkdir build"},
		"claude-write":    {Tool: "Write", Detail: "notes.txt"},
		"claude-trust":    {Tool: "trust folder", Detail: "/private/tmp/ymperm.yY4Y"},
		"claude-subagent": {Tool: "Bash", Detail: "rm -rf build/ && mkdir build", From: "general-purpose agent"},
	}
	for name, want := range cases {
		got, ok := ParsePrompt(dialog(t, name))
		if !ok || got != want {
			t.Errorf("%s: ParsePrompt = %+v, %v; want %+v", name, got, ok, want)
		}
	}
}

func TestParsePromptIgnoresScreensWithoutLiveDialog(t *testing.T) {
	scrolled := dialog(t, "claude-bash")
	for range footerLines + 1 {
		scrolled += "⏺ later output\n"
	}
	for name, text := range map[string]string{
		"empty":    "",
		"working":  "❯ fix the tests\n⏺ Running the suite\n  ⎿  ok\n",
		"scrolled": scrolled,
	} {
		if got, ok := ParsePrompt(text); ok {
			t.Errorf("%s: found %+v", name, got)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, data string) {
	t.Helper()
	must(t, os.WriteFile(path, []byte(data), 0o644))
}

func TestALeadWhoseTurnEndedIsIdleWhileItsCrewWorks(t *testing.T) {
	busySince := time.Date(2026, 10, 15, 15, 22, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		reply time.Time
		next  string
		want  core.Status
	}{
		{"reply after claude went busy", busySince.Add(25 * time.Minute), "", core.Idle},
		{"reply before claude went busy", busySince.Add(-time.Minute), "", core.Busy},
		{"next prompt written before the reply", busySince.Add(25 * time.Minute), "teammate message", core.Busy},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			sub := filepath.Join(dir, "projects", "-Users-me-x", "55555555-eeee-4eee-8eee-555555555555", "subagents")
			must(t, os.MkdirAll(sub, 0o755))
			must(t, os.MkdirAll(filepath.Join(dir, "sessions"), 0o755))
			write(t, filepath.Join(dir, "sessions", "8.json"), fmt.Sprintf(`{"pid":8,"sessionId":"55555555-eeee-4eee-8eee-555555555555","cwd":"/Users/me/x","status":"busy","statusUpdatedAt":%d}`, busySince.UnixMilli()))
			write(t, filepath.Join(dir, "projects", "-Users-me-x", "55555555-eeee-4eee-8eee-555555555555.jsonl"),
				transcript(c.reply, c.next))
			write(t, filepath.Join(sub, "agent-b1.meta.json"), `{"description":"Build it"}`)
			write(t, filepath.Join(sub, "agent-b1.jsonl"), `{"type":"assistant","message":{"content":[],"stop_reason":"tool_use"}}`+"\n")
			a := &Adapter{Dir: dir, Now: time.Now}
			s := a.Discover([]proc.Proc{p(8, "claude")})[0]
			if s.Status != c.want || len(s.Crew) != 1 || s.Crew[0].Status != core.Busy {
				t.Fatalf("lead %v since %v, crew %+v; want lead %v and its agent busy", s.Status, s.Since, s.Crew, c.want)
			}
		})
	}
}

func TestAConversationCompactedBetweenTurnsIsIdleThoughClaudeSaysBusy(t *testing.T) {
	boundary := time.Date(2026, 11, 3, 23, 10, 53, 0, time.UTC)
	at := func(d time.Duration) string { return boundary.Add(d).Format(time.RFC3339) }
	ended := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"content":[{"type":"text","text":"Done"}],"stop_reason":"end_turn"}}`, at(-time.Hour))
	calling := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{}}],"stop_reason":"tool_use"}}`, at(-time.Minute))
	compact := fmt.Sprintf(`{"type":"system","subtype":"compact_boundary","timestamp":%q}`, at(0))
	summary := fmt.Sprintf(`{"type":"user","isCompactSummary":true,"timestamp":%q,"message":{"content":"This session is being continued"}}`, at(0))
	prompt := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"next"}}`, at(time.Minute))
	for _, c := range []struct {
		name  string
		lines []string
		want  core.Status
	}{
		{"compacted after its turn ended", []string{ended, compact, summary}, core.Idle},
		{"compacted mid-turn", []string{calling, compact, summary}, core.Busy},
		{"a turn started after the compaction", []string{ended, compact, summary, prompt}, core.Busy},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			id := "55555555-eeee-4eee-8eee-555555555555"
			must(t, os.MkdirAll(filepath.Join(dir, "projects", "-Users-me-x"), 0o755))
			must(t, os.MkdirAll(filepath.Join(dir, "sessions"), 0o755))
			write(t, filepath.Join(dir, "sessions", "8.json"), fmt.Sprintf(`{"pid":8,"sessionId":%q,"cwd":"/Users/me/x","status":"busy","statusUpdatedAt":%d}`, id, boundary.UnixMilli()))
			write(t, filepath.Join(dir, "projects", "-Users-me-x", id+".jsonl"), strings.Join(c.lines, "\n")+"\n")
			a := &Adapter{Dir: dir, Now: time.Now}
			if s := a.Discover([]proc.Proc{p(8, "claude")})[0]; s.Status != c.want {
				t.Fatalf("status %v since %v, want %v", s.Status, s.Since, c.want)
			}
		})
	}
}

func TestAUsageLimitStopShowsOnTheSession(t *testing.T) {
	stop := time.Date(2026, 11, 3, 18, 11, 30, 0, time.UTC)
	limit := func(sidechain bool) string {
		return fmt.Sprintf(`{"type":"assistant","isApiErrorMessage":true,"error":"rate_limit","isSidechain":%v,"timestamp":%q,"message":{"model":"<synthetic>","content":[{"type":"text","text":"You've hit your weekly limit · resets Nov 5, 3am (UTC)"}],"stop_reason":"stop_sequence"}}`, sidechain, stop.Format(time.RFC3339))
	}
	prompt := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"carry on"}}`, stop.Add(time.Hour).Format(time.RFC3339))
	for _, c := range []struct {
		name  string
		lines []string
		want  time.Time
	}{
		{"its turn ended on the limit", []string{limit(false)}, stop},
		{"a subagent hit it", []string{limit(true)}, time.Time{}},
		{"a later turn started", []string{limit(false), prompt}, time.Time{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			id := "55555555-eeee-4eee-8eee-555555555555"
			must(t, os.MkdirAll(filepath.Join(dir, "projects", "-Users-me-x"), 0o755))
			must(t, os.MkdirAll(filepath.Join(dir, "sessions"), 0o755))
			write(t, filepath.Join(dir, "sessions", "8.json"), fmt.Sprintf(`{"pid":8,"sessionId":%q,"cwd":"/Users/me/x","status":"idle","statusUpdatedAt":%d}`, id, stop.UnixMilli()))
			write(t, filepath.Join(dir, "projects", "-Users-me-x", id+".jsonl"), strings.Join(c.lines, "\n")+"\n")
			a := &Adapter{Dir: dir, Now: time.Now}
			if s := a.Discover([]proc.Proc{p(8, "claude")})[0]; !s.QuotaAt.Equal(c.want) {
				t.Fatalf("QuotaAt %v, want %v", s.QuotaAt, c.want)
			}
		})
	}
}

func TestASignedOutLoginShowsOnTheSessionUntilALaterTurn(t *testing.T) {
	at := time.Date(2026, 12, 2, 17, 30, 20, 0, time.UTC)
	expired := fmt.Sprintf(`{"type":"assistant","isApiErrorMessage":true,"error":"authentication_failed","isSidechain":false,"timestamp":%q,"message":{"model":"<synthetic>","content":[{"type":"text","text":"Login expired · Please run /login"}],"stop_reason":"stop_sequence"}}`, at.Format(time.RFC3339))
	prompt := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"carry on"}}`, at.Add(time.Hour).Format(time.RFC3339))
	for _, c := range []struct {
		name  string
		lines []string
		want  time.Time
	}{
		{"its turn ended signed out", []string{expired}, at},
		{"a later turn started", []string{expired, prompt}, time.Time{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			id := "55555555-eeee-4eee-8eee-555555555555"
			must(t, os.MkdirAll(filepath.Join(dir, "projects", "-Users-me-x"), 0o755))
			must(t, os.MkdirAll(filepath.Join(dir, "sessions"), 0o755))
			write(t, filepath.Join(dir, "sessions", "8.json"), fmt.Sprintf(`{"pid":8,"sessionId":%q,"cwd":"/Users/me/x","status":"idle","statusUpdatedAt":%d}`, id, at.UnixMilli()))
			write(t, filepath.Join(dir, "projects", "-Users-me-x", id+".jsonl"), strings.Join(c.lines, "\n")+"\n")
			a := &Adapter{Dir: dir, Now: time.Now}
			if s := a.Discover([]proc.Proc{p(8, "claude")})[0]; !s.SignedOutAt.Equal(c.want) {
				t.Fatalf("SignedOutAt %v, want %v", s.SignedOutAt, c.want)
			}
		})
	}
}

func transcript(reply time.Time, next string) string {
	out := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":"go"}}`+"\n", reply.Add(-time.Minute).Format(time.RFC3339))
	if next != "" {
		out += fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"content":%q}}`+"\n", reply.Add(time.Second).Format(time.RFC3339), next)
	}
	return out + fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"content":[{"type":"text","text":"Open for you"}],"stop_reason":"end_turn"}}`+"\n", reply.Format(time.RFC3339))
}

func TestComposerReadsTheInputBoxOnlyWhenNoDialogShows(t *testing.T) {
	cases := map[string]struct {
		box string
		ok  bool
	}{
		"claude-idle":         {"", true},
		"claude-busy-pasted":  {"marker alpha $HOME `pwd` \"quoted\" 'single' end", true},
		"claude-busy-long":    {"marker alpha $HOME `pwd` \"quoted\" 'single' end[Pasted text #1]", true},
		"claude-fetch-dialog": {"", false},
		"claude-bash":         {"", false},
		"claude-trust":        {"", false},
	}
	for name, want := range cases {
		b, err := os.ReadFile(filepath.Join("testdata", name+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		if box, ok := Composer(string(b)); box != want.box || ok != want.ok {
			t.Errorf("%s: Composer = %q, %v; want %q, %v", name, box, ok, want.box, want.ok)
		}
	}
}

func TestOnlyATranscriptWithATurnIsResumedAndAnEmptyOneMovesAside(t *testing.T) {
	for _, tc := range []struct {
		name, body   string
		resumable    bool
		movedAside   bool
		noTranscript bool
	}{
		{name: "a conversation", body: `{"type":"mode","mode":"normal"}` + "\n" + `{"type":"user","message":{"content":"hi"}}` + "\n", resumable: true},
		{name: "bookkeeping only, as a session ended before its first turn leaves", body: `{"type":"mode","mode":"normal"}` + "\n" + `{"type":"last-prompt","lastPrompt":"hi"}` + "\n", movedAside: true},
		{name: "no transcript", noTranscript: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "projects", "-repo", "s1.jsonl")
			if !tc.noTranscript {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			a := &Adapter{Dir: dir, Now: time.Now}
			if got := a.Transcript("s1") != ""; got != tc.resumable {
				t.Fatalf("resumable %v, want %v", got, tc.resumable)
			}
			if err := a.Unstart("s1"); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(path + ".noturn")
			if moved := err == nil; moved != tc.movedAside {
				t.Fatalf("moved aside %v, want %v", moved, tc.movedAside)
			}
			if _, err := os.Stat(path); (err == nil) != tc.resumable {
				t.Fatalf("transcript kept %v, want %v", err == nil, tc.resumable)
			}
		})
	}
}

func TestOnboardingScreensAreToldApartFromPromptsAndIdle(t *testing.T) {
	for _, c := range []struct {
		screen     string
		onboarding string
		prompt     bool
	}{
		{"claude-onboarding-theme", "theme", false},
		{"claude-onboarding-api-key", "api key", false},
		{"claude-onboarding-login", "login", false},
		{"claude-onboarding-security", "security notes", false},
		{"claude-onboarding-terminal-setup", "terminal setup", false},
		{"claude-onboarding-chrome", "chrome", false},
		{"claude-onboarding-chrome-50-cols", "chrome", false},
		{"claude-onboarding-oauth", "login", false},
		{"claude-onboarding-theme-50-cols", "theme", false},
		{"claude-onboarding-api-key-40-cols", "api key", false},
		{"claude-onboarding-security-40-cols", "security notes", false},
		{"claude-quoted-security-help", "", false},
		{"claude-quoted-security-resume", "", false},
		{"claude-quoted-login-composer", "", false},
		{"claude-quoted-login-dialog", "", false},
		{"claude-quoted-login-cut-off", "", false},
		{"claude-quoted-chrome-dialog", "", false},
		{"claude-quoted-theme-reversed", "", false},
		{"claude-idle", "", false},
		{"claude-busy-pasted", "", false},
		{"claude-bash", "", true},
		{"claude-trust", "", true},
	} {
		t.Run(c.screen, func(t *testing.T) {
			text := dialog(t, c.screen)
			step, ok := ParseOnboarding(text)
			if step != c.onboarding || ok != (c.onboarding != "") {
				t.Errorf("ParseOnboarding = %q, %v; want %q", step, ok, c.onboarding)
			}
			if _, shown := ParsePrompt(text); shown != c.prompt {
				t.Errorf("ParsePrompt shown = %v; want %v", shown, c.prompt)
			}
		})
	}
	for name, text := range map[string]string{"pane with nothing drawn": "", "pane of blank lines": "\n  \n\n"} {
		t.Run(name, func(t *testing.T) {
			if step, ok := ParseOnboarding(text); ok {
				t.Errorf("ParseOnboarding = %q; want no step", step)
			}
		})
	}
	withExtension := strings.ReplaceAll(dialog(t, "claude-onboarding-chrome"), "Requires the Chrome extension. Get started at https://claude.ai/chrome", "")
	if step, ok := ParseOnboarding(withExtension); step != "chrome" || !ok {
		t.Errorf("Chrome modal without its install line, as the bundle draws it once the extension is installed: %q, %v", step, ok)
	}
	if step, ok := ParseOnboarding("Logged in as me@example.com\n\nLogin successful. Press Enter to continue…\n"); step != "login" || !ok {
		t.Errorf("login success screen, from the bundle's text: %q, %v", step, ok)
	}
	if step, ok := ParseOnboarding(dialog(t, "claude-onboarding-security") + dialog(t, "claude-idle")); ok {
		t.Errorf("security notes scrolled above a live input box read as onboarding %q", step)
	}
}

func TestOnlyASessionWithoutItsStateFileAsksForAScreenCheck(t *testing.T) {
	const state = `{"pid":4242,"sessionId":"s1","cwd":"/repo","status":"idle"}`
	for _, c := range []struct {
		name   string
		config string
		state  bool
		check  bool
	}{
		{"on setup, flag never written", `{"theme":null}`, false, true},
		{"on setup, another start wrote the flag", `{"hasCompletedOnboarding":true}`, false, true},
		{"at its prompt", `{"hasCompletedOnboarding":true}`, true, false},
		{"at its prompt, login change reset the flag", `{"hasCompletedOnboarding":false}`, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := fixture(t)
			a.Dir = t.TempDir()
			must(t, os.WriteFile(filepath.Join(a.Dir, ".claude.json"), []byte(c.config), 0o600))
			if c.state {
				must(t, os.MkdirAll(filepath.Join(a.Dir, "sessions"), 0o700))
				must(t, os.WriteFile(filepath.Join(a.Dir, "sessions", "4242.json"), []byte(state), 0o600))
			}
			ss := a.Discover([]proc.Proc{p(4242, "claude", "--session-id", "s1")})
			if len(ss) != 1 || ss[0].CheckScreen != c.check {
				t.Fatalf("Discover = %+v; want CheckScreen %v", ss, c.check)
			}
		})
	}
}
