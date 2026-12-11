package cli

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/profile"
)

func TestExplicitFollowerNeverRefreshesItsRemainingLegacyGrant(t *testing.T) {
	dir := t.TempDir()
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	claims, _ := json.Marshal(map[string]any{"exp": time.Now().Add(-time.Hour).Unix(), "client_id": "fixture"})
	auth, _ := json.Marshal(map[string]any{"auth_mode": "chatgpt", "tokens": map[string]string{"access_token": "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig", "refresh_token": "remaining-legacy-secret"}})
	if err := os.WriteFile(filepath.Join(root, "auth.json"), auth, 0600); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(profile.PoolAuthority{Host: "three", Generation: "one", Accounts: map[string]string{"codex": "account"}})
	if err := os.WriteFile(filepath.Join(dir, "pool-authority.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; t.Error("follower requested token rotation") }))
	defer srv.Close()
	old := profile.CodexTokenURL
	profile.CodexTokenURL = srv.URL
	defer func() { profile.CodexTokenURL = old }()
	got, err := refreshLogins(dir, time.Hour, time.Hour, time.Now())
	if err != nil || len(got) != 0 || calls != 0 {
		t.Fatalf("refresh %v: %v, calls %d", got, err, calls)
	}
}

func TestExplicitAuthorityDoesNotPublishLegacyRulesOrUseRelayOwnership(t *testing.T) {
	for _, courier := range []string{"", "five"} {
		t.Run("courier="+courier, func(t *testing.T) {
			dir := t.TempDir()
			st, err := core.OpenStore(filepath.Join(dir, "ym.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			c := &core.Core{Store: st, StateDir: dir}
			if courier != "" {
				if _, err = c.ServeSync(core.RelaySync{From: courier, As: "three"}); err != nil {
					t.Fatal(err)
				}
			}
			raw, _ := json.Marshal(profile.PoolAuthority{Host: "three", Generation: "one", Authority: true, Accounts: map[string]string{"codex": "account"}})
			if err = os.WriteFile(filepath.Join(dir, "pool-authority.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			p := &poolPush{refresh: func(string, time.Time) ([]string, error) {
				t.Fatal("authority used legacy refresh loop")
				return nil, nil
			}}
			if err = p.check(c, []string{"four"}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
