package profile

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func authorityFixture(t *testing.T) (string, AuthorityPool) {
	t.Helper()
	dir := isolated(t)
	noKeychain(t)
	p := authorityProfile(dir, "claude")
	claudeLogin(t, p.Root, filepath.Join(p.Root, ".claude.json"), "person", "independent-claude-secret", time.Now().Add(8*time.Hour))
	p = authorityProfile(dir, "codex")
	codexLogin(t, p.Root, "person", "person@example.com", "independent-codex-secret", time.Now().Add(240*time.Hour))
	if _, err := ActivatePoolAuthority(dir, "three", map[string]string{"claude": "claude/person/org-person", "codex": "codex/person/acct-person"}); err != nil {
		t.Fatal(err)
	}
	b, err := ExportAuthorityPool(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, b
}
func followerFixture(t *testing.T) string {
	t.Helper()
	dir := isolated(t)
	root := os.Getenv("CLAUDE_CONFIG_DIR")
	claudeLogin(t, root, filepath.Join(root, ".claude.json"), "person", "old-mac-secret", time.Now().Add(time.Hour))
	root = filepath.Join(t.TempDir(), "alias")
	claudeLogin(t, root, filepath.Join(root, ".claude.json"), "person", "old-alias-secret", time.Now().Add(time.Hour))
	if err := Add(dir, Profile{Harness: "claude", ID: "adaptive", Root: root}); err != nil {
		t.Fatal(err)
	}
	codexLogin(t, os.Getenv("CODEX_HOME"), "person", "person@example.com", "old-codex-secret", time.Now().Add(time.Hour))
	return dir
}
func TestAuthorityPublishesAccessOnlyAndKeepsPrivateGrants(t *testing.T) {
	dir, b := authorityFixture(t)
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "mcpOAuth") {
		t.Fatal("export leaked non-access credentials")
	}
	for _, h := range []string{"claude", "codex"} {
		if !authorityRefreshPresent(authorityProfile(dir, h)) {
			t.Fatalf("lost %s private grant", h)
		}
	}
	ps, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if strings.Contains(p.Root, "pool-authority") {
			t.Fatal("private login became selectable")
		}
	}
}
func TestAuthorityBindsSameAccountAliasesWithoutMovingRules(t *testing.T) {
	_, b := authorityFixture(t)
	dir := followerFixture(t)
	home := t.TempDir()
	rules := filepath.Join(home, ".agents", "AGENTS.md")
	write(t, rules, "local rules")
	if err := FollowAuthorityPool(dir, "three", b); err != nil {
		t.Fatal(err)
	}
	ps, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		if p.Harness == "agy" {
			continue
		}
		if authorityRefreshPresent(p) {
			t.Fatalf("%s/%s kept refresh token", p.Harness, p.ID)
		}
		if Identity(p) != map[string]string{"claude": "claude/person/org-person", "codex": "codex/person/acct-person"}[p.Harness] {
			t.Fatal("identity changed")
		}
	}
	got, _ := os.ReadFile(rules)
	if string(got) != "local rules" {
		t.Fatal("rules changed")
	}
	p, _ := Find(ps, "claude", "default")
	raw, _ := os.ReadFile(filepath.Join(p.Root, ".credentials.json"))
	if !strings.Contains(string(raw), "mcp-secret") {
		t.Fatal("lost MCP credentials")
	}
}
func TestAuthorityRejectsAccountPublisherAndGenerationChanges(t *testing.T) {
	for _, kind := range []string{"account", "publisher", "generation", "refresh token"} {
		t.Run(kind, func(t *testing.T) {
			_, b := authorityFixture(t)
			dir := followerFixture(t)
			if err := FollowAuthorityPool(dir, "three", b); err != nil {
				t.Fatal(err)
			}
			p := os.Getenv("CODEX_HOME")
			before, _ := os.ReadFile(filepath.Join(p, "auth.json"))
			switch kind {
			case "account":
				b.Logins[1].Auth = []byte(`{"tokens":{"id_token":"bad"}}`)
			case "publisher":
				b.Host = "four"
			case "generation":
				b.Generation = "other"
			case "refresh token":
				var d map[string]any
				json.Unmarshal(b.Logins[0].Auth, &d)
				d["claudeAiOauth"].(map[string]any)["refreshToken"] = "unexpected-secret"
				b.Logins[0].Auth, _ = json.Marshal(d)
			}
			if err := ApplyAuthorityPool(dir, b); err == nil {
				t.Fatal("accepted changed pool")
			}
			after, _ := os.ReadFile(filepath.Join(p, "auth.json"))
			if string(before) != string(after) {
				t.Fatal("changed login before validating pool")
			}
		})
	}
}
func TestAuthorityRequiresExpectedIdentityBeforeActivation(t *testing.T) {
	dir := isolated(t)
	noKeychain(t)
	p := authorityProfile(dir, "codex")
	codexLogin(t, p.Root, "other", "same@example.com", "new-secret", time.Now().Add(time.Hour))
	if _, err := ActivatePoolAuthority(dir, "three", map[string]string{"codex": "codex/person/acct-person"}); err == nil {
		t.Fatal("activated another account")
	}
	if a, _ := ReadPoolAuthority(dir); a != nil {
		t.Fatal("wrote authority before validating")
	}
}
func TestFollowerIntentSurvivesLockedCredentialApplication(t *testing.T) {
	_, b := authorityFixture(t)
	dir := followerFixture(t)
	lock, err := os.OpenFile(filepath.Join(os.Getenv("CODEX_HOME"), "auth.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if err = FollowAuthorityPool(dir, "three", b); err == nil {
		t.Fatal("applied while native lock held")
	}
	a, err := ReadPoolAuthority(dir)
	if err != nil || a == nil || a.Authority {
		t.Fatal("lost follower intent")
	}
	syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if err = ApplyAuthorityPool(dir, b); err != nil {
		t.Fatal(err)
	}
}
func TestLegacyPoolCannotOverwriteExplicitAuthorityOrFollower(t *testing.T) {
	for _, authority := range []bool{true, false} {
		t.Run(map[bool]string{true: "authority", false: "follower"}[authority], func(t *testing.T) {
			dir, b := authorityFixture(t)
			if !authority {
				dir = followerFixture(t)
				if err := FollowAuthorityPool(dir, "three", b); err != nil {
					t.Fatal(err)
				}
			}
			home := t.TempDir()
			if err := Apply(dir, home, Bundle{Digest: "owner-rules-digest", Logins: []PooledLogin{{Harness: "codex", ID: "default", Auth: []byte(`{"wrong":true}`)}}, Rules: []RulesFile{{Path: ".agents/AGENTS.md", Content: []byte("owner rules")}}}); err != nil {
				t.Fatal(err)
			}
			if PoolDigest(dir) != "owner-rules-digest" {
				t.Fatal("accepted rules digest not recorded")
			}
			if authority && !authorityRefreshPresent(authorityProfile(dir, "codex")) {
				t.Fatal("authority grant overwritten")
			}
			out, err := BuildBundle(dir, home)
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Logins) != 0 || len(out.Rules) != 1 {
				t.Fatalf("legacy bundle = %d logins, %d rules", len(out.Logins), len(out.Rules))
			}
		})
	}
}

func TestAuthorityApplicationChecksAccountInsideNativeLock(t *testing.T) {
	for _, h := range []string{"claude", "codex"} {
		t.Run(h, func(t *testing.T) {
			_, b := authorityFixture(t)
			dir := followerFixture(t)
			ps, err := Read(dir)
			if err != nil {
				t.Fatal(err)
			}
			p, err := Find(ps, h, "default")
			if err != nil {
				t.Fatal(err)
			}
			var l PooledLogin
			for _, entry := range b.Logins {
				if entry.Harness == h {
					l = entry
				}
			}
			if h == "claude" {
				claudeLogin(t, p.Root, claudeConfigPath(p), "different", "other-secret", time.Now().Add(time.Hour))
			} else {
				codexLogin(t, p.Root, "different", "different@example.com", "other-secret", time.Now().Add(time.Hour))
			}
			file := filepath.Join(p.Root, loginFile(h))
			before, _ := os.ReadFile(file)
			if err := applyAuthorityLogin(p, l); err == nil {
				t.Fatal("overwrote a changed identity")
			}
			after, _ := os.ReadFile(file)
			if string(before) != string(after) {
				t.Fatal("changed credential bytes")
			}
		})
	}
}

func TestAuthorityRefreshesItsIndependentGrantAndFeedsAnOfflineOwnersWorker(t *testing.T) {
	dir, b := authorityFixture(t)
	private := authorityProfile(dir, "codex")
	codexLogin(t, private.Root, "person", "person@example.com", "authority-refresh-secret", time.Now().Add(time.Hour))
	calls := 0
	freshAccess := jwt(t, map[string]any{"exp": time.Now().Add(240 * time.Hour).Unix(), "client_id": "app_test"})
	id := jwt(t, map[string]any{"email": "person@example.com", "https://api.openai.com/auth": map[string]any{"chatgpt_user_id": "person", "chatgpt_account_id": "acct-person"}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		json.NewEncoder(w).Encode(map[string]string{"id_token": id, "access_token": freshAccess, "refresh_token": "authority-rotated-secret"})
	}))
	defer srv.Close()
	old := CodexTokenURL
	CodexTokenURL = srv.URL
	defer func() { CodexTokenURL = old }()
	worker := followerFixture(t)
	if err := FollowAuthorityPool(worker, "three", b); err != nil {
		t.Fatal(err)
	}
	if _, err := RefreshAuthorityPool(dir, 30*time.Minute, 30*time.Minute, time.Now(), srv.Client()); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatal("refreshed outside requested threshold")
	}
	if _, err := RefreshAuthorityPool(dir, 2*time.Hour, 30*time.Minute, time.Now(), srv.Client()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("authority refresh calls %d", calls)
	}
	fresh, err := ExportAuthorityPool(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = ApplyAuthorityPool(worker, fresh); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), freshAccess) || strings.Contains(string(raw), "authority-rotated-secret") {
		t.Fatal("worker did not receive only refreshed access")
	}
}

func TestAuthorityActivationCannotDisableAnUnenrolledExistingHarness(t *testing.T) {
	dir := isolated(t)
	noKeychain(t)
	codexLogin(t, os.Getenv("CODEX_HOME"), "person", "person@example.com", "access-copy", time.Now().Add(time.Hour))
	private := authorityProfile(dir, "claude")
	claudeLogin(t, private.Root, filepath.Join(private.Root, ".claude.json"), "person", "independent-grant", time.Now().Add(time.Hour))
	if _, err := ActivatePoolAuthority(dir, "three", map[string]string{"claude": "claude/person/org-person"}); err == nil {
		t.Fatal("activated Claude-only authority while existing Codex profile loses legacy updates")
	}
	if a, _ := ReadPoolAuthority(dir); a != nil {
		t.Fatal("partial authority activation persisted")
	}
}
