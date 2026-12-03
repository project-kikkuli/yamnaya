package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var (
	// ClaudeTokenURL and claudeClientID are where and as whom Claude Code itself refreshes a claude.ai login.
	ClaudeTokenURL = "https://platform.claude.com/v1/oauth/token"
	claudeClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
)

// RefreshClaude refreshes each of this host's own Claude logins whose access token ends within the given time, under Claude
// Code's own refresh locks and into the store the CLI reads, and returns the ids it refreshed.
func RefreshClaude(dir string, within time.Duration, now time.Time, client *http.Client) ([]string, error) {
	ps, err := Load(dir)
	if err != nil {
		return nil, err
	}
	var done []string
	var errs []error
	for _, p := range ps {
		if p.Harness != "claude" || p.Pushed {
			continue
		}
		ok, err := refreshClaudeStore(storeOf(p), within, now, client)
		if err != nil {
			errs = append(errs, fmt.Errorf("refresh claude/%s: %w", p.ID, err))
		}
		if ok {
			done = append(done, p.ID)
		}
	}
	return done, errors.Join(errs...)
}

func claudeOAuth(b []byte) (map[string]json.RawMessage, map[string]json.RawMessage, bool) {
	var doc, oauth map[string]json.RawMessage
	if json.Unmarshal(b, &doc) != nil || json.Unmarshal(doc["claudeAiOauth"], &oauth) != nil {
		return nil, nil, false
	}
	return doc, oauth, true
}

func claudeDue(b []byte, within time.Duration, now time.Time) (string, []string, bool) {
	_, oauth, ok := claudeOAuth(b)
	if !ok {
		return "", nil, false
	}
	var refresh string
	var expires int64
	var scopes []string
	json.Unmarshal(oauth["refreshToken"], &refresh)
	json.Unmarshal(oauth["expiresAt"], &expires)
	json.Unmarshal(oauth["scopes"], &scopes)
	return refresh, scopes, refresh != "" && time.UnixMilli(expires).Sub(now) < within
}

func refreshClaudeStore(s claudeStore, within time.Duration, now time.Time, client *http.Client) (bool, error) {
	b, _, err := s.read()
	if err != nil || b == nil {
		return false, err
	}
	if _, _, due := claudeDue(b, within, now); !due {
		return false, nil
	}
	release, ok := s.lock(now)
	if !ok {
		return false, nil
	}
	defer release()
	b, inKeychain, err := s.read()
	if err != nil {
		return false, err
	}
	refresh, scopes, due := claudeDue(b, within, now)
	if !due {
		return false, nil
	}
	body, _ := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": refresh, "client_id": claudeClientID, "scope": strings.Join(scopes, " ")})
	resp, err := client.Post(ClaudeTokenURL, "application/json", bytes.NewReader(body))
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
		Access        string `json:"access_token"`
		Refresh       string `json:"refresh_token"`
		ExpiresIn     int64  `json:"expires_in"`
		RefreshExpiry int64  `json:"refresh_token_expires_in"`
		Scope         string `json:"scope"`
	}
	if err := json.Unmarshal(answer, &fresh); err != nil || fresh.Access == "" || fresh.ExpiresIn <= 0 {
		return false, fmt.Errorf("token endpoint answered without an access token")
	}
	doc, oauth, _ := claudeOAuth(b)
	oauth["accessToken"], _ = json.Marshal(fresh.Access)
	if fresh.Refresh != "" {
		oauth["refreshToken"], _ = json.Marshal(fresh.Refresh)
	}
	oauth["expiresAt"], _ = json.Marshal(now.Add(time.Duration(fresh.ExpiresIn) * time.Second).UnixMilli())
	if fresh.RefreshExpiry > 0 {
		oauth["refreshTokenExpiresAt"], _ = json.Marshal(now.Add(time.Duration(fresh.RefreshExpiry) * time.Second).UnixMilli())
	}
	if fresh.Scope != "" {
		oauth["scopes"], _ = json.Marshal(strings.Fields(fresh.Scope))
	}
	doc["claudeAiOauth"], _ = json.Marshal(oauth)
	out, err := json.Marshal(doc)
	if err != nil {
		return false, err
	}
	return true, s.write(out, inKeychain)
}
