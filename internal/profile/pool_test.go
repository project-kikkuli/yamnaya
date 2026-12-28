package profile

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func jwt(t *testing.T, claims map[string]any) string {
	t.Helper()
	b, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return "e30." + base64.RawURLEncoding.EncodeToString(b) + ".sig"
}

func codexLogin(t *testing.T, root, user, email, refresh string, exp time.Time) {
	t.Helper()
	auth := map[string]any{"auth_mode": "chatgpt", "OPENAI_API_KEY": nil, "last_refresh": "2026-01-01T00:00:00Z", "tokens": map[string]any{
		"id_token":      jwt(t, map[string]any{"email": email, "https://api.openai.com/auth": map[string]any{"chatgpt_user_id": user, "chatgpt_account_id": "acct-" + user}}),
		"access_token":  jwt(t, map[string]any{"exp": exp.Unix(), "client_id": "app_test"}),
		"refresh_token": refresh,
		"account_id":    "acct-" + user,
	}}
	b, _ := json.Marshal(auth)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "auth.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func noKeychain(t *testing.T) {
	old := keychain
	keychain = ""
	t.Cleanup(func() { keychain = old })
}

func claudeLogin(t *testing.T, root, configPath, user, refresh string, expires time.Time) {
	t.Helper()
	write(t, filepath.Join(root, ".credentials.json"), fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"at-%s","refreshToken":%q,"expiresAt":%d,"scopes":["user:inference","user:profile"],"subscriptionType":"max"},"mcpOAuth":{"box":"mcp-secret"}}`, user, refresh, expires.UnixMilli()))
	write(t, configPath, fmt.Sprintf(`{"oauthAccount":{"accountUuid":"%s","organizationUuid":"org-%s","emailAddress":"%s@example.com"},"numStartups":3}`, user, user, user))
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPoolReachesAnotherHostWithoutRefreshTokensAndFollowsRemovals(t *testing.T) {
	src := isolated(t)
	noKeychain(t)
	home := t.TempDir()
	claudeWork := filepath.Join(t.TempDir(), "claude-work")
	claudeLogin(t, claudeWork, filepath.Join(claudeWork, ".claude.json"), "cw", "rt-claude-secret", time.Now().Add(7*time.Hour))
	if err := Add(src, Profile{Harness: "claude", ID: "claude-work", Root: claudeWork}); err != nil {
		t.Fatal(err)
	}
	codexLogin(t, os.Getenv("CODEX_HOME"), "u1", "Me@Example.com", "rt-default-secret", time.Now().Add(240*time.Hour))
	work := filepath.Join(t.TempDir(), "work")
	codexLogin(t, work, "u2", "work@example.com", "rt-work-secret", time.Now().Add(240*time.Hour))
	if err := Add(src, Profile{Harness: "codex", ID: "work", Root: work}); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, ".claude", "CLAUDE.md"), "rules\n@~/.agents/AGENTS.md\n@~/../escape.md\n")
	write(t, filepath.Join(home, ".agents", "AGENTS.md"), "shared rules\n")

	b, err := BuildBundle(src, home)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), "secret") {
		t.Fatal("bundle carries a refresh token or an MCP login")
	}
	again, _ := BuildBundle(src, home)
	if again.Digest != b.Digest {
		t.Fatal("unchanged pool changed its digest")
	}
	source, _ := Load(src)

	dst := filepath.Join(t.TempDir(), "host")
	hostHome := t.TempDir()
	own := filepath.Join(t.TempDir(), "own")
	codexLogin(t, own, "u9", "own@example.com", "rt-own", time.Now().Add(240*time.Hour))
	if err := Add(dst, Profile{Harness: "codex", ID: "work", Root: own}); err != nil {
		t.Fatal(err)
	}
	if err := Apply(dst, hostHome, b); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dst)
	if err != nil {
		t.Fatal(err)
	}
	pushed, err := Find(got, "codex", "me-example-com")
	if err != nil {
		t.Fatal(err)
	}
	mine, _ := Find(source, "codex", "")
	if pushed.Account == "" || pushed.Account != Identity(Profile{Harness: "codex", ID: "x", Root: os.Getenv("CODEX_HOME")}) || mine.Root == pushed.Root {
		t.Fatalf("pushed login %+v is not the source's account", pushed)
	}
	info, err := os.Stat(filepath.Join(pushed.Root, "auth.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("pushed auth.json mode %v %v", info, err)
	}
	claude, err := Find(got, "claude", "claude-work")
	if err != nil || claude.Account != "claude/cw/org-cw" || !claude.Pushed {
		t.Fatalf("pushed claude login %+v %v", claude, err)
	}
	if info, err := os.Stat(filepath.Join(claude.Root, ".credentials.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("pushed .credentials.json %v %v", info, err)
	}
	if kept, _ := Find(got, "codex", "work"); kept.Root != canonical(own) || kept.Pushed {
		t.Fatalf("the host's own work login was replaced: %+v", kept)
	}
	for rel, want := range map[string]string{".claude/CLAUDE.md": "rules\n@~/.agents/AGENTS.md\n@~/../escape.md\n", ".agents/AGENTS.md": "shared rules\n"} {
		if b, err := os.ReadFile(filepath.Join(hostHome, rel)); err != nil || string(b) != want {
			t.Fatalf("%s on host: %q %v", rel, b, err)
		}
	}
	if PoolDigest(dst) != b.Digest {
		t.Fatal("host does not report the pool it took")
	}

	if err := os.Remove(filepath.Join(os.Getenv("CODEX_HOME"), "auth.json")); err != nil {
		t.Fatal(err)
	}
	smaller, err := BuildBundle(src, home)
	if err != nil || smaller.Digest == b.Digest {
		t.Fatalf("removing a login left the digest: %v", err)
	}
	if err := Apply(dst, hostHome, smaller); err != nil {
		t.Fatal(err)
	}
	got, _ = Load(dst)
	if _, err := Find(got, "codex", "me-example-com"); err == nil {
		t.Fatal("removed login still offered on the host")
	}
	if _, err := os.Stat(filepath.Join(pushed.Root, "auth.json")); !os.IsNotExist(err) {
		t.Fatalf("removed login's auth.json stayed: %v", err)
	}
	if _, err := Find(got, "codex", "work"); err != nil {
		t.Fatal("the host's own login went with the removal")
	}
	if _, err := Find(got, "claude", "claude-work"); err != nil {
		t.Fatal("a login still in the pool went with the removal")
	}
}

func TestRefreshCodexRotatesOnlyLoginsNearExpiry(t *testing.T) {
	dir := isolated(t)
	var asked []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		asked = append(asked, body)
		json.NewEncoder(w).Encode(map[string]string{"access_token": "new.access.token", "refresh_token": "rt-rotated", "id_token": "new.id.token"})
	}))
	defer srv.Close()
	old := CodexTokenURL
	CodexTokenURL = srv.URL
	defer func() { CodexTokenURL = old }()
	now := time.Now()
	codexLogin(t, os.Getenv("CODEX_HOME"), "u1", "a@example.com", "rt-near", now.Add(48*time.Hour))
	far := filepath.Join(t.TempDir(), "far")
	codexLogin(t, far, "u2", "b@example.com", "rt-far", now.Add(200*time.Hour))
	if err := Add(dir, Profile{Harness: "codex", ID: "far", Root: far}); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(filepath.Join(os.Getenv("CODEX_HOME"), "auth.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if ids, err := RefreshCodex(dir, 72*time.Hour, now, srv.Client()); err != nil || len(ids) != 0 || len(asked) != 0 {
		t.Fatalf("refreshed %v while Codex held its auth lock: %v", ids, err)
	}
	held.Close()
	ids, err := RefreshCodex(dir, 72*time.Hour, now, srv.Client())
	if err != nil || len(ids) != 1 || ids[0] != "default" {
		t.Fatalf("refreshed %v %v", ids, err)
	}
	if len(asked) != 1 || asked[0]["refresh_token"] != "rt-near" || asked[0]["client_id"] != "app_test" || asked[0]["grant_type"] != "refresh_token" {
		t.Fatalf("token request %v", asked)
	}
	var auth struct {
		Mode   string            `json:"auth_mode"`
		Tokens map[string]string `json:"tokens"`
	}
	b, _ := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "auth.json"))
	if err := json.Unmarshal(b, &auth); err != nil || auth.Mode != "chatgpt" || auth.Tokens["refresh_token"] != "rt-rotated" || auth.Tokens["access_token"] != "new.access.token" || auth.Tokens["account_id"] != "acct-u1" {
		t.Fatalf("rewritten login %+v %v", auth, err)
	}
	if b, _ := os.ReadFile(filepath.Join(far, "auth.json")); !strings.Contains(string(b), "rt-far") {
		t.Fatal("a login far from expiry was refreshed")
	}
}

func TestRefreshClaudeFollowsTheCLIsLocksAndKeepsWhatItWroteMeanwhile(t *testing.T) {
	dir := isolated(t)
	noKeychain(t)
	now := time.Now()
	near := filepath.Join(t.TempDir(), "near")
	far := filepath.Join(t.TempDir(), "far")
	var asked []map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		asked = append(asked, body)
		// The CLI saves a new MCP login while the refresh is in flight.
		b, _ := os.ReadFile(filepath.Join(near, ".credentials.json"))
		write(t, filepath.Join(near, ".credentials.json"), strings.Replace(string(b), "mcp-secret", "mcp-fresh", 1))
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at-new", "refresh_token": "rt-rotated", "expires_in": 28800, "scope": "user:inference user:profile"})
	}))
	defer srv.Close()
	old := ClaudeTokenURL
	ClaudeTokenURL = srv.URL
	defer func() { ClaudeTokenURL = old }()
	claudeLogin(t, near, filepath.Join(near, ".claude.json"), "n", "rt-near", now.Add(time.Hour))
	claudeLogin(t, far, filepath.Join(far, ".claude.json"), "f", "rt-far", now.Add(7*time.Hour))
	for id, root := range map[string]string{"near": near, "far": far} {
		if err := Add(dir, Profile{Harness: "claude", ID: id, Root: root}); err != nil {
			t.Fatal(err)
		}
	}
	lock := filepath.Join(near, ".oauth_refresh.lock")
	if err := os.Mkdir(lock, 0o755); err != nil {
		t.Fatal(err)
	}
	if ids, err := RefreshClaude(dir, 6*time.Hour, now, srv.Client()); err != nil || len(ids) != 0 || len(asked) != 0 {
		t.Fatalf("refreshed %v under the CLI's live lock: %v", ids, err)
	}
	abandoned := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(lock, abandoned, abandoned); err != nil {
		t.Fatal(err)
	}
	ids, err := RefreshClaude(dir, 6*time.Hour, now, srv.Client())
	if err != nil || len(ids) != 1 || ids[0] != "near" {
		t.Fatalf("refreshed %v past an abandoned lock: %v", ids, err)
	}
	if len(asked) != 1 || asked[0]["refresh_token"] != "rt-near" || asked[0]["grant_type"] != "refresh_token" || asked[0]["client_id"] == "" || asked[0]["scope"] != "user:inference user:profile" {
		t.Fatalf("token request %v", asked)
	}
	var stored struct {
		OAuth struct {
			Access    string `json:"accessToken"`
			Refresh   string `json:"refreshToken"`
			ExpiresAt int64  `json:"expiresAt"`
			Plan      string `json:"subscriptionType"`
		} `json:"claudeAiOauth"`
		MCP map[string]string `json:"mcpOAuth"`
	}
	b, _ := os.ReadFile(filepath.Join(near, ".credentials.json"))
	if err := json.Unmarshal(b, &stored); err != nil || stored.OAuth.Access != "at-new" || stored.OAuth.Refresh != "rt-rotated" || stored.OAuth.Plan != "max" ||
		(time.UnixMilli(stored.OAuth.ExpiresAt).Sub(now)-8*time.Hour).Abs() > 5*time.Second {
		t.Fatalf("rewritten login %+v %v", stored, err)
	}
	if stored.MCP["box"] != "mcp-fresh" {
		t.Fatalf("the MCP login the CLI saved during the refresh was lost: %v", stored.MCP)
	}
	for _, l := range []string{lock, near + ".lock", filepath.Join(near, ".storage-write.lock")} {
		if _, err := os.Stat(l); !os.IsNotExist(err) {
			t.Fatalf("%s left behind: %v", l, err)
		}
	}
}

func TestKeychainLoginsGoInOnStdinWhileTheyFitOneLineAndWholeAsHexPastIt(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	write(t, filepath.Join(bin, "security"), "#!/bin/sh\necho \"argv: $*\" >> "+log+"\ncat >> "+log+"\n")
	if err := os.Chmod(filepath.Join(bin, "security"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := keychain
	keychain = filepath.Join(bin, "security")
	t.Cleanup(func() { keychain = old })
	s := storeOf(Profile{Harness: "claude", ID: "work", Root: "/r"})
	doc := `{"claudeAiOauth":{"refreshToken":"rt-\"quoted\\secret"},"mcpOAuth":{"x":"` + strings.Repeat("m", 2000) + `"}}`
	if err := s.write([]byte(doc), true); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(log)
	argv, stdin, _ := strings.Cut(string(got), "\n")
	if strings.Contains(argv, "secret") || argv != "argv: -i" {
		t.Fatalf("security ran with %q", argv)
	}
	if !strings.Contains(stdin, `-w "{\"claudeAiOauth\":{\"refreshToken\":\"rt-\\\"quoted\\\\secret\"}`) {
		t.Fatalf("security read %q", stdin[:min(len(stdin), 200)])
	}
	os.Remove(log)
	long := `{"claudeAiOauth":{"refreshToken":"rt"},"mcpOAuth":{"x":"` + strings.Repeat("m", 7200) + `"}}`
	if err := s.write([]byte(long), true); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(log)
	argv, stdin, _ = strings.Cut(string(got), "\n")
	want := "argv: add-generic-password -U -a " + keychainAccount() + " -s " + s.service + " -X " + hex.EncodeToString([]byte(long))
	if argv != want || stdin != "" {
		t.Fatalf("a login past one line went in as %q, stdin %q", argv[:min(len(argv), 120)], stdin)
	}
}

func TestARejectedClaudeRefreshTokenIsReportedOnceAndNotTriedAgain(t *testing.T) {
	dir := isolated(t)
	noKeychain(t)
	now := time.Now()
	root := filepath.Join(t.TempDir(), "expired")
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]any{"error": "invalid_grant", "error_description": "Invalid refresh token"})
	}))
	defer srv.Close()
	old := ClaudeTokenURL
	ClaudeTokenURL = srv.URL
	defer func() { ClaudeTokenURL = old }()
	claudeLogin(t, root, filepath.Join(root, ".claude.json"), "x", "rt-rejected-"+t.Name(), now.Add(-time.Hour))
	if err := Add(dir, Profile{Harness: "claude", ID: "expired", Root: root}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false, false} {
		_, err := RefreshClaude(dir, 6*time.Hour, now, srv.Client())
		if (err != nil) != want || (want && !errors.Is(err, errClaudeRejected)) {
			t.Fatalf("cycle %d: %v", i, err)
		}
	}
	if asked != 1 {
		t.Fatalf("the rejected refresh token was sent %d times", asked)
	}
	claudeLogin(t, root, filepath.Join(root, ".claude.json"), "x", "rt-signed-in-again-"+t.Name(), now.Add(-time.Hour))
	if _, err := RefreshClaude(dir, 6*time.Hour, now, srv.Client()); err == nil || asked != 2 {
		t.Fatalf("a new login was not tried: asked %d, %v", asked, err)
	}
}

func TestHeldLocksStayFreshAndAreNeverRemovedOnceTakenOver(t *testing.T) {
	old := lockRenew
	lockRenew = 20 * time.Millisecond
	t.Cleanup(func() { lockRenew = old })
	path := filepath.Join(t.TempDir(), ".oauth_refresh.lock")
	l, ok := takeDir(path, time.Minute)
	if !ok {
		t.Fatal("free lock not taken")
	}
	past := time.Now().Add(-30 * time.Second).Truncate(time.Second)
	os.Chtimes(path, past, past)
	l.stamp = past
	h := holdLocks()
	h.add(l)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if info, _ := os.Stat(path); time.Since(info.ModTime()) < 10*time.Second {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if info, _ := os.Stat(path); time.Since(info.ModTime()) > 10*time.Second || !h.intact() {
		t.Fatal("held lock was not renewed")
	}
	other := time.Now().Add(time.Hour)
	os.Chtimes(path, other, other)
	time.Sleep(100 * time.Millisecond)
	h.releaseAll()
	if h.intact() {
		t.Fatal("a lock another process took over still reads as held")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("released a lock another process holds")
	}
}

func TestOwnersDefaultLoginsBecomeEveryHostsDefaultAsOneAccount(t *testing.T) {
	src := isolated(t)
	noKeychain(t)
	home := t.TempDir()
	claudeLogin(t, os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), ".claude.json"), "me", "rt-claude-secret", time.Now().Add(7*time.Hour))
	codexLogin(t, os.Getenv("CODEX_HOME"), "u1", "me@example.com", "rt-codex-secret", time.Now().Add(240*time.Hour))
	b, err := BuildBundle(src, home)
	if err != nil {
		t.Fatal(err)
	}
	source, _ := Load(src)

	dst := isolated(t)
	hostClaude := os.Getenv("CLAUDE_CONFIG_DIR")
	write(t, filepath.Join(hostClaude, ".credentials.json"), `{"mcpOAuth":{"box":"host-mcp"}}`)
	write(t, filepath.Join(hostClaude, ".claude.json"), `{"numStartups":9}`)
	if err := Apply(dst, t.TempDir(), b); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"claude", "codex"} {
		mine, _ := Find(source, h, "")
		def, _ := Find(got, h, "")
		if def.Account == "" || def.Account != mine.Account || def.Root == mine.Root {
			t.Fatalf("host %s default %q is not the owner's default %q", h, def.Account, mine.Account)
		}
		same := 0
		for _, p := range got {
			if p.Harness == h && p.Account == def.Account {
				same++
			}
		}
		if same != 2 {
			t.Fatalf("%s: %d profiles carry the owner's default account, want the default and its pooled id", h, same)
		}
	}
	creds, _ := os.ReadFile(filepath.Join(hostClaude, ".credentials.json"))
	auth, _ := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "auth.json"))
	if strings.Contains(string(creds)+string(auth), "secret") || !strings.Contains(string(creds), "host-mcp") || !strings.Contains(string(creds), "at-me") {
		t.Fatalf("host default logins carry a refresh token or lost the host's MCP logins: %s", creds)
	}
	if cfg, _ := os.ReadFile(filepath.Join(hostClaude, ".claude.json")); !strings.Contains(string(cfg), "numStartups") {
		t.Fatalf("host config lost its own keys: %s", cfg)
	}
}

func TestAProxyBaseURLKeepsTheDefaultLoginsIdentityAndAKeyHidesIt(t *testing.T) {
	for _, c := range []struct {
		env  string
		want bool
	}{{"ANTHROPIC_BASE_URL", true}, {"ANTHROPIC_API_KEY", false}} {
		t.Run(c.env, func(t *testing.T) {
			dir := isolated(t)
			root := os.Getenv("CLAUDE_CONFIG_DIR")
			claudeLogin(t, root, filepath.Join(root, ".claude.json"), "me", "rt", time.Now().Add(7*time.Hour))
			t.Setenv(c.env, "http://127.0.0.1:8484/anthropic")
			ps, err := Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			def, _ := Find(ps, "claude", "")
			if again, _ := Load(dir); (def.Account != "") != c.want || again[0].Account != def.Account {
				t.Fatalf("with %s the default reads account %q", c.env, def.Account)
			}
		})
	}
}

func TestALoginOnTheOwnersDefaultMovesNoHostOffTheAccountItRan(t *testing.T) {
	src := isolated(t)
	noKeychain(t)
	home := t.TempDir()
	mine := os.Getenv("CLAUDE_CONFIG_DIR")
	claudeLogin(t, mine, filepath.Join(mine, ".claude.json"), "personal", "rt-p", time.Now().Add(7*time.Hour))
	adaptive := filepath.Join(t.TempDir(), "adaptive")
	claudeLogin(t, adaptive, filepath.Join(adaptive, ".claude.json"), "work", "rt-w", time.Now().Add(7*time.Hour))
	kept := filepath.Join(t.TempDir(), "kept")
	claudeLogin(t, kept, filepath.Join(kept, ".claude.json"), "personal", "rt-p2", time.Now().Add(7*time.Hour))
	for id, root := range map[string]string{"claude-adaptive": adaptive, "personal": kept} {
		if err := Add(src, Profile{Harness: "claude", ID: id, Root: root}); err != nil {
			t.Fatal(err)
		}
	}
	b, err := BuildBundle(src, home)
	if err != nil {
		t.Fatal(err)
	}
	hostClaude := filepath.Join(t.TempDir(), "host-claude")
	t.Setenv("CLAUDE_CONFIG_DIR", hostClaude)
	dst := filepath.Join(t.TempDir(), "host")
	if err := Apply(dst, t.TempDir(), b); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLAUDE_CONFIG_DIR", mine)
	claudeLogin(t, mine, filepath.Join(mine, ".claude.json"), "work", "rt-w2", time.Now().Add(8*time.Hour))
	after, err := BuildBundle(src, home)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", hostClaude)
	if err := Apply(dst, t.TempDir(), after); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dst)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"claude-adaptive": "claude/work/org-work", "work-example-com": "claude/work/org-work",
		"personal": "claude/personal/org-personal", "personal-example-com": "claude/personal/org-personal"}
	for id, account := range want {
		p, err := Find(got, "claude", id)
		if err != nil || p.Account != account {
			t.Fatalf("host claude/%s = %+v %v, want account %s", id, p, err, account)
		}
		if _, err := os.Stat(filepath.Join(p.Root, ".credentials.json")); err != nil {
			t.Fatalf("host claude/%s has no login: %v", id, err)
		}
	}
	if def, _ := Find(got, "claude", ""); def.Account != "claude/personal/org-personal" {
		t.Fatalf("host default moved to %q with the owner's login", def.Account)
	}
}

// fakeKeychain stands in for security: find-generic-password prints the file item as it is, and any other call fails while the
// file fail exists, else appends its arguments and stdin to the file log.
func fakeKeychain(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	write(t, filepath.Join(bin, "security"), fmt.Sprintf(`#!/bin/sh
case "$1" in
find-generic-password) cat %[1]s/item;;
*) [ -e %[1]s/fail ] && { echo "write refused" >&2; exit 1; }; echo "argv: $*" >> %[1]s/log; cat >> %[1]s/log;;
esac
`, bin))
	if err := os.Chmod(filepath.Join(bin, "security"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := keychain
	keychain = filepath.Join(bin, "security")
	t.Cleanup(func() { keychain = old })
	return bin
}

func TestTakingALoginKeepsTheMCPLoginsHoweverSecurityPrintsTheItemAndLeavesAnItemItCannotRead(t *testing.T) {
	stored := `{"claudeAiOauth":{"refreshToken":"rt-old"},"mcpOAuth":{"box":"mcp-secret-é"}}`
	for _, c := range []struct {
		name, printed string
		kept          bool
	}{
		{"printable", `{"claudeAiOauth":{"refreshToken":"rt-old"},"mcpOAuth":{"box":"mcp-secret"}}`, true},
		{"hex for a non-ASCII byte", hex.EncodeToString([]byte(stored)), true},
		{"hex for a newline", hex.EncodeToString([]byte(strings.Replace(stored, ",", ",\n", 1))), true},
		{"not JSON", `{"claudeAiOauth":`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin := fakeKeychain(t)
			write(t, filepath.Join(bin, "item"), c.printed+"\n")
			root := t.TempDir()
			p := Profile{Harness: "claude", ID: "work", Root: root}
			l := PooledLogin{Harness: "claude", ID: "work", Auth: json.RawMessage(`{"claudeAiOauth":{"refreshToken":"rt-new"}}`), Account: json.RawMessage(`{"accountUuid":"u"}`)}
			err := takeClaudeLogin(p, l)
			got, _ := os.ReadFile(filepath.Join(bin, "log"))
			if !c.kept {
				if err == nil || len(got) != 0 {
					t.Fatalf("an unreadable item was rewritten as %q: %v", got, err)
				}
				return
			}
			if err != nil || !strings.Contains(string(got), "rt-new") || !strings.Contains(string(got), "mcp-secret") {
				t.Fatalf("the item was rewritten as %q: %v", got, err)
			}
		})
	}
}

func TestARefreshWhoseWriteFailedIsWrittenNextCycleWithoutRefreshingAgain(t *testing.T) {
	dir := isolated(t)
	bin := fakeKeychain(t)
	now := time.Now()
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at-new", "refresh_token": "rt-rotated-" + t.Name(), "expires_in": 28800})
	}))
	defer srv.Close()
	old := ClaudeTokenURL
	ClaudeTokenURL = srv.URL
	defer func() { ClaudeTokenURL = old }()
	write(t, filepath.Join(bin, "item"), fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"at","refreshToken":"rt-%s","expiresAt":%d},"mcpOAuth":{"box":"mcp-secret"}}`, t.Name(), now.Add(time.Hour).UnixMilli()))
	if err := Add(dir, Profile{Harness: "claude", ID: "mac", Root: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		fail    bool
		written bool
	}{{true, false}, {true, false}, {false, true}} {
		os.Remove(filepath.Join(bin, "fail"))
		if c.fail {
			write(t, filepath.Join(bin, "fail"), "")
		}
		ids, err := RefreshClaude(dir, 6*time.Hour, now, srv.Client())
		if (err == nil) != c.written || (len(ids) == 1) != c.written {
			t.Fatalf("cycle %d: refreshed %v: %v", i, ids, err)
		}
	}
	got, _ := os.ReadFile(filepath.Join(bin, "log"))
	if asked != 1 || !strings.Contains(string(got), "rt-rotated-"+t.Name()) || !strings.Contains(string(got), "mcp-secret") {
		t.Fatalf("asked the endpoint %d times; wrote %q", asked, got)
	}
}
