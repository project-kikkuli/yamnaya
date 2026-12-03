package profile

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// CodexTokenURL is where Codex itself refreshes a ChatGPT login.
var CodexTokenURL = "https://auth.openai.com/oauth/token"

// RefreshCodex refreshes each of this host's own Codex ChatGPT logins whose access token ends within the given time, the way Codex
// does, and returns the ids it refreshed.
func RefreshCodex(dir string, within time.Duration, now time.Time, client *http.Client) ([]string, error) {
	ps, err := Load(dir)
	if err != nil {
		return nil, err
	}
	var done []string
	var errs []error
	for _, p := range ps {
		if p.Harness != "codex" || p.Pushed {
			continue
		}
		path := filepath.Join(p.Root, "auth.json")
		ok, err := refreshCodexFile(path, within, now, client)
		if err != nil {
			errs = append(errs, fmt.Errorf("refresh codex/%s: %w", p.ID, err))
		}
		if ok {
			done = append(done, p.ID)
		}
	}
	return done, errors.Join(errs...)
}

// refreshCodexFile holds Codex's own auth.lock from the read to the write, as Codex does for each commit, so no Codex process
// writes the login between them.
func refreshCodexFile(path string, within time.Duration, now time.Time, client *http.Client) (bool, error) {
	if _, err := os.Stat(path); err != nil {
		return false, nil
	}
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(path), "auth.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false, nil
	}
	var doc map[string]json.RawMessage
	var tokens map[string]json.RawMessage
	var mode, access, refresh string
	if json.Unmarshal(b, &doc) != nil || json.Unmarshal(doc["auth_mode"], &mode) != nil || mode != "chatgpt" || json.Unmarshal(doc["tokens"], &tokens) != nil {
		return false, nil
	}
	json.Unmarshal(tokens["access_token"], &access)
	json.Unmarshal(tokens["refresh_token"], &refresh)
	var claims struct {
		Exp      int64  `json:"exp"`
		ClientID string `json:"client_id"`
	}
	parts := strings.Split(access, ".")
	if refresh == "" || len(parts) != 3 {
		return false, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(raw, &claims) != nil || claims.ClientID == "" {
		return false, nil
	}
	if time.Unix(claims.Exp, 0).Sub(now) >= within {
		return false, nil
	}
	body, _ := json.Marshal(map[string]string{"client_id": claims.ClientID, "grant_type": "refresh_token", "refresh_token": refresh, "scope": "openid profile email"})
	resp, err := client.Post(CodexTokenURL, "application/json", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return false, err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error any `json:"error"`
		}
		json.Unmarshal(answer, &e)
		return false, fmt.Errorf("token endpoint answered %d: %v", resp.StatusCode, e.Error)
	}
	var fresh struct {
		ID      string `json:"id_token"`
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	if err := json.Unmarshal(answer, &fresh); err != nil || fresh.Access == "" {
		return false, fmt.Errorf("token endpoint answered without an access token")
	}
	for k, v := range map[string]string{"id_token": fresh.ID, "access_token": fresh.Access, "refresh_token": fresh.Refresh} {
		if v != "" {
			tokens[k], _ = json.Marshal(v)
		}
	}
	doc["tokens"], _ = json.Marshal(tokens)
	doc["last_refresh"], _ = json.Marshal(now.UTC().Format(time.RFC3339Nano))
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, err
	}
	return true, Write(path, out)
}
