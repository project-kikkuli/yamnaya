package profile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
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

// refreshClaudeStore follows Claude Code's own refresh: under its two refresh locks it reads the login again and refreshes it
// only if it is still due, then under its write lock it reads the document again and replaces only the tokens, so MCP logins
// and anything else the CLI wrote meanwhile stay.
func refreshClaudeStore(s claudeStore, within time.Duration, now time.Time, client *http.Client) (bool, error) {
	b, _, err := s.read()
	if err != nil || b == nil {
		return false, err
	}
	if refresh, _, due := claudeDue(b, within, now); !due || claudeRejected.has(refresh) {
		return false, nil
	}
	held := holdLocks()
	defer held.releaseAll()
	if !s.refreshLocks(held) {
		return false, nil
	}
	b, _, err = s.read()
	if err != nil || b == nil {
		return false, err
	}
	refresh, scopes, due := claudeDue(b, within, now)
	if !due {
		return false, nil
	}
	got, ok := claudeUnwritten.get(s, refresh)
	if !ok {
		fresh, err := claudeTokens(client, refresh, scopes)
		if errors.Is(err, errClaudeRejected) {
			claudeRejected.add(refresh)
		}
		if err != nil {
			return false, err
		}
		got = unwritten{fresh: fresh, at: time.Now()}
		claudeUnwritten.put(s, refresh, got)
	}
	fresh, at := got.fresh, got.at
	lock, ok := s.writeLock(held)
	if !ok || !held.intact() {
		return false, fmt.Errorf("refreshed, but could not hold Claude Code's locks to write the login back")
	}
	defer held.drop(lock)
	latest, inKeychain, err := s.read()
	if err != nil || latest == nil {
		return false, fmt.Errorf("refreshed, but the login could not be read again to write it back: %v", err)
	}
	doc, oauth, ok := claudeOAuth(latest)
	if !ok {
		return false, fmt.Errorf("refreshed, but the stored login is no longer readable")
	}
	oauth["accessToken"], _ = json.Marshal(fresh.Access)
	if fresh.Refresh != "" {
		oauth["refreshToken"], _ = json.Marshal(fresh.Refresh)
	}
	oauth["expiresAt"], _ = json.Marshal(at.Add(time.Duration(fresh.ExpiresIn) * time.Second).UnixMilli())
	if fresh.RefreshExpiry > 0 {
		oauth["refreshTokenExpiresAt"], _ = json.Marshal(at.Add(time.Duration(fresh.RefreshExpiry) * time.Second).UnixMilli())
	}
	if fresh.Scope != "" {
		oauth["scopes"], _ = json.Marshal(strings.Fields(fresh.Scope))
	}
	doc["claudeAiOauth"], _ = json.Marshal(oauth)
	out, err := json.Marshal(doc)
	if err != nil {
		return false, err
	}
	if err := s.write(out, inKeychain); err != nil {
		return false, fmt.Errorf("refreshed, but writing the login back failed, so the store still holds the refresh token the endpoint just replaced; ym keeps the new tokens and writes them on its next refresh: %w", err)
	}
	claudeUnwritten.drop(s, refresh)
	return true, nil
}

// unwritten is a refresh the token endpoint answered that ym has not yet written to the store, so the next cycle writes it
// instead of sending a refresh token the endpoint already replaced.
type unwritten struct {
	fresh claudeFresh
	at    time.Time
}

type unwrittenTokens struct {
	mu   sync.Mutex
	held map[string]unwritten
}

var claudeUnwritten = &unwrittenTokens{held: map[string]unwritten{}}

func unwrittenKey(s claudeStore, refresh string) string {
	sum := sha256.Sum256([]byte(refresh))
	return s.service + "\x00" + s.file + "\x00" + string(sum[:])
}

func (u *unwrittenTokens) get(s claudeStore, refresh string) (unwritten, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	got, ok := u.held[unwrittenKey(s, refresh)]
	return got, ok
}

func (u *unwrittenTokens) put(s claudeStore, refresh string, got unwritten) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.held[unwrittenKey(s, refresh)] = got
}

func (u *unwrittenTokens) drop(s claudeStore, refresh string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.held, unwrittenKey(s, refresh))
}

type claudeFresh struct {
	Access        string `json:"access_token"`
	Refresh       string `json:"refresh_token"`
	ExpiresIn     int64  `json:"expires_in"`
	RefreshExpiry int64  `json:"refresh_token_expires_in"`
	Scope         string `json:"scope"`
}

func claudeTokens(client *http.Client, refresh string, scopes []string) (claudeFresh, error) {
	var fresh claudeFresh
	body, _ := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": refresh, "client_id": claudeClientID, "scope": strings.Join(scopes, " ")})
	ctx, cancel := context.WithTimeout(context.Background(), claudeRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ClaudeTokenURL, bytes.NewReader(body))
	if err != nil {
		return fresh, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return fresh, err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fresh, err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error any `json:"error"`
		}
		json.Unmarshal(answer, &e)
		if resp.StatusCode == http.StatusBadRequest && e.Error == "invalid_grant" {
			return fresh, fmt.Errorf("%w (token endpoint answered %d: invalid_grant)", errClaudeRejected, resp.StatusCode)
		}
		return fresh, fmt.Errorf("token endpoint answered %d: %v", resp.StatusCode, e.Error)
	}
	if err := json.Unmarshal(answer, &fresh); err != nil || fresh.Access == "" || fresh.ExpiresIn <= 0 {
		return fresh, fmt.Errorf("token endpoint answered without an access token")
	}
	return fresh, nil
}

var errClaudeRejected = errors.New("the token endpoint rejected the refresh token, so ym stops refreshing this login until Claude Code signs in again")

// rejectedTokens remembers refresh tokens the token endpoint rejected, by hash, so each is tried and reported once.
type rejectedTokens struct {
	mu   sync.Mutex
	seen map[[32]byte]bool
}

var claudeRejected = &rejectedTokens{seen: map[[32]byte]bool{}}

func (r *rejectedTokens) add(token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen[sha256.Sum256([]byte(token))] = true
}

func (r *rejectedTokens) has(token string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen[sha256.Sum256([]byte(token))]
}

// claudeRequestTimeout keeps a refresh well inside the minute after which Claude Code may take over a refresh lock.
const claudeRequestTimeout = 20 * time.Second
