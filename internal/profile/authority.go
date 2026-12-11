package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

type PoolBinding struct {
	Harness string `json:"harness"`
	ID      string `json:"id"`
	Account string `json:"account"`
}
type PoolAuthority struct {
	Host       string            `json:"host"`
	Generation string            `json:"generation"`
	Authority  bool              `json:"authority"`
	Accounts   map[string]string `json:"accounts"`
	Bindings   []PoolBinding     `json:"bindings,omitempty"`
}
type AuthorityPool struct {
	Host       string        `json:"host"`
	Generation string        `json:"generation"`
	Logins     []PooledLogin `json:"logins"`
}

func ReadPoolAuthority(dir string) (*PoolAuthority, error) {
	b, err := os.ReadFile(filepath.Join(dir, "pool-authority.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var a PoolAuthority
	if err = json.Unmarshal(b, &a); err != nil {
		return nil, err
	}
	if a.Host == "" || a.Generation == "" || len(a.Accounts) == 0 {
		return nil, fmt.Errorf("invalid pool authority configuration")
	}
	return &a, nil
}
func writePoolAuthority(dir string, a PoolAuthority) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return Write(filepath.Join(dir, "pool-authority.json"), b)
}
func authorityProfile(dir, harness string) Profile {
	return Profile{Harness: harness, ID: "authority", Root: filepath.Join(dir, "pool-authority", harness), Explicit: true}
}

func PoolIdentities(dir string) (map[string]string, error) {
	ps, err := Read(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, p := range ps {
		if p.Harness != "claude" && p.Harness != "codex" {
			continue
		}
		account := Identity(p)
		if account == "" {
			continue
		}
		if prior := out[p.Harness]; prior != "" && prior != account {
			return nil, fmt.Errorf("%s has distinct accounts; explicit authority enrollment cannot replace this profile set", p.Harness)
		}
		out[p.Harness] = account
	}
	return out, nil
}
func ActivatePoolAuthority(dir, host string, accounts map[string]string) (a *PoolAuthority, err error) {
	err = withAuthorityLock(dir, func() error { a, err = activatePoolAuthority(dir, host, accounts); return err })
	return
}
func activatePoolAuthority(dir, host string, accounts map[string]string) (*PoolAuthority, error) {
	if host == "" || len(accounts) == 0 {
		return nil, fmt.Errorf("authority host and expected account identities are required")
	}
	a := PoolAuthority{Host: host, Generation: fmt.Sprintf("%d", time.Now().UnixNano()), Authority: true, Accounts: accounts}
	for harness, expected := range accounts {
		if harness != "claude" && harness != "codex" {
			return nil, fmt.Errorf("unsupported authority harness %s", harness)
		}
		p := authorityProfile(dir, harness)
		if expected == "" || Identity(p) != expected {
			return nil, fmt.Errorf("%s authority login does not match the expected account", harness)
		}
		if !authorityRefreshPresent(p) {
			return nil, fmt.Errorf("%s authority login has no native refresh grant", harness)
		}
	}
	ps, err := Read(dir)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.Harness != "claude" && p.Harness != "codex" {
			continue
		}
		account := Identity(p)
		if account == "" {
			continue
		}
		if accounts[p.Harness] != account {
			return nil, fmt.Errorf("%s/%s existing account is not enrolled; authority activation is incomplete", p.Harness, p.ID)
		}
		a.Bindings = append(a.Bindings, PoolBinding{p.Harness, p.ID, account})
	}
	if _, err := exportAuthority(dir, a); err != nil {
		return nil, err
	}
	if err := writePoolAuthority(dir, a); err != nil {
		return nil, err
	}
	b, err := exportAuthority(dir, a)
	if err != nil {
		return &a, err
	}
	return &a, applyAuthorityBindings(dir, a, b)
}
func authorityRefreshPresent(p Profile) bool {
	if p.Harness == "claude" {
		b, _, err := storeOf(p).read()
		if err != nil {
			return false
		}
		_, o, ok := claudeOAuth(b)
		var r string
		json.Unmarshal(o["refreshToken"], &r)
		return ok && r != ""
	}
	b, err := os.ReadFile(filepath.Join(p.Root, "auth.json"))
	if err != nil {
		return false
	}
	var d struct {
		Tokens struct {
			Refresh string `json:"refresh_token"`
		} `json:"tokens"`
	}
	return json.Unmarshal(b, &d) == nil && d.Tokens.Refresh != ""
}
func ExportAuthorityPool(dir string) (b AuthorityPool, err error) {
	err = withAuthorityLock(dir, func() error { b, err = exportAuthorityPool(dir); return err })
	return
}
func exportAuthorityPool(dir string) (AuthorityPool, error) {
	a, err := ReadPoolAuthority(dir)
	if err != nil {
		return AuthorityPool{}, err
	}
	if a == nil || !a.Authority {
		return AuthorityPool{}, fmt.Errorf("this host is not the configured pool authority")
	}
	return exportAuthority(dir, *a)
}
func exportAuthority(dir string, a PoolAuthority) (AuthorityPool, error) {
	b := AuthorityPool{Host: a.Host, Generation: a.Generation}
	for harness, account := range a.Accounts {
		p := authorityProfile(dir, harness)
		if Identity(p) != account {
			return b, fmt.Errorf("%s authority account changed", harness)
		}
		l := PooledLogin{Harness: harness, ID: "authority-" + harness}
		ok := false
		if harness == "claude" {
			l.Auth, l.Account, _, _, ok = stripClaude(p)
		} else {
			raw, err := os.ReadFile(filepath.Join(p.Root, "auth.json"))
			if err == nil {
				l.Auth, _, _, ok = stripRefresh(raw)
			}
		}
		if !ok || pooledAccount(l) != account || !poolAccessPresent(l) {
			return b, fmt.Errorf("%s authority has no usable access credential", harness)
		}
		b.Logins = append(b.Logins, l)
	}
	sort.Slice(b.Logins, func(i, j int) bool { return b.Logins[i].Harness < b.Logins[j].Harness })
	return b, nil
}
func poolAccessPresent(l PooledLogin) bool {
	if l.Harness == "claude" {
		_, o, ok := claudeOAuth(l.Auth)
		var access string
		json.Unmarshal(o["accessToken"], &access)
		return ok && access != ""
	}
	var d struct {
		Tokens struct {
			Access string `json:"access_token"`
		} `json:"tokens"`
	}
	return json.Unmarshal(l.Auth, &d) == nil && d.Tokens.Access != ""
}
func RefreshAuthorityPool(dir string, codexWithin, claudeWithin time.Duration, now time.Time, client *http.Client) (ids []string, err error) {
	err = withAuthorityLock(dir, func() error { ids, err = refreshAuthorityPool(dir, codexWithin, claudeWithin, now, client); return err })
	return
}
func refreshAuthorityPool(dir string, codexWithin, claudeWithin time.Duration, now time.Time, client *http.Client) ([]string, error) {
	a, err := ReadPoolAuthority(dir)
	if err != nil {
		return nil, err
	}
	if a == nil || !a.Authority {
		return nil, nil
	}
	var out []string
	for harness, account := range a.Accounts {
		p := authorityProfile(dir, harness)
		if Identity(p) != account {
			return out, fmt.Errorf("%s authority account changed", harness)
		}
		var changed bool
		if harness == "claude" {
			changed, err = refreshClaudeStore(storeOf(p), claudeWithin, now, client)
		} else {
			changed, err = refreshCodexFile(filepath.Join(p.Root, "auth.json"), codexWithin, now, client)
		}
		if err != nil {
			return out, err
		}
		if changed {
			out = append(out, harness)
		}
	}
	b, err := exportAuthority(dir, *a)
	if err != nil {
		return out, err
	}
	return out, applyAuthorityBindings(dir, *a, b)
}
func FollowAuthorityPool(dir, host string, b AuthorityPool) error {
	return withAuthorityLock(dir, func() error { return followAuthorityPool(dir, host, b) })
}
func followAuthorityPool(dir, host string, b AuthorityPool) error {
	if b.Host != host || b.Generation == "" {
		return fmt.Errorf("pool publisher does not match requested authority")
	}
	ps, err := Read(dir)
	if err != nil {
		return err
	}
	a := PoolAuthority{Host: host, Generation: b.Generation, Accounts: map[string]string{}}
	for _, p := range ps {
		if p.Harness != "claude" && p.Harness != "codex" {
			continue
		}
		account := Identity(p)
		if account == "" {
			continue
		}
		if prior := a.Accounts[p.Harness]; prior != "" && prior != account {
			return fmt.Errorf("%s has distinct local accounts; refusing to replace them", p.Harness)
		}
		a.Accounts[p.Harness] = account
		a.Bindings = append(a.Bindings, PoolBinding{p.Harness, p.ID, account})
	}
	if len(a.Bindings) == 0 {
		return fmt.Errorf("no existing account identities to bind")
	}
	if err = validateAuthorityPool(a, b); err != nil {
		return err
	}
	if err = writePoolAuthority(dir, a); err != nil {
		return err
	}
	return applyAuthorityBindings(dir, a, b)
}
func validateAuthorityPool(a PoolAuthority, b AuthorityPool) error {
	if a.Host != b.Host || a.Generation != b.Generation {
		return fmt.Errorf("pool authority or generation changed; explicit follow is required")
	}
	seen := map[string]bool{}
	for _, l := range b.Logins {
		account := pooledAccount(l)
		if a.Accounts[l.Harness] == "" || a.Accounts[l.Harness] != account || seen[l.Harness] || !poolAccessPresent(l) {
			return fmt.Errorf("pool account identity does not match configured %s account", l.Harness)
		}
		if l.Harness == "claude" {
			_, o, _ := claudeOAuth(l.Auth)
			var r string
			json.Unmarshal(o["refreshToken"], &r)
			if r != "" {
				return fmt.Errorf("authority exported refresh credentials")
			}
		} else {
			var d struct {
				Tokens struct {
					Refresh string `json:"refresh_token"`
				} `json:"tokens"`
			}
			json.Unmarshal(l.Auth, &d)
			if d.Tokens.Refresh != "" {
				return fmt.Errorf("authority exported refresh credentials")
			}
		}
		seen[l.Harness] = true
	}
	for h := range a.Accounts {
		if !seen[h] {
			return fmt.Errorf("pool omitted configured %s account", h)
		}
	}
	return nil
}
func ApplyAuthorityPool(dir string, b AuthorityPool) error {
	return withAuthorityLock(dir, func() error { return applyAuthorityPool(dir, b) })
}
func applyAuthorityPool(dir string, b AuthorityPool) error {
	a, err := ReadPoolAuthority(dir)
	if err != nil {
		return err
	}
	if a == nil || a.Authority {
		return fmt.Errorf("this host is not a pool follower")
	}
	if err = validateAuthorityPool(*a, b); err != nil {
		return err
	}
	return applyAuthorityBindings(dir, *a, b)
}
func applyAuthorityBindings(dir string, a PoolAuthority, b AuthorityPool) error {
	ps, err := Read(dir)
	if err != nil {
		return err
	}
	for _, binding := range a.Bindings {
		p, err := Find(ps, binding.Harness, binding.ID)
		if err != nil {
			return err
		}
		if Identity(p) != binding.Account {
			return fmt.Errorf("%s/%s account changed; refusing pool replacement", p.Harness, p.ID)
		}
		for _, l := range b.Logins {
			if l.Harness == p.Harness {
				if err = applyAuthorityLogin(p, l); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}
func applyAuthorityLogin(p Profile, l PooledLogin) error {
	if p.Harness == "codex" {
		lock, err := os.OpenFile(filepath.Join(p.Root, "auth.lock"), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return fmt.Errorf("codex login is in use: %w", err)
		}
		if Identity(p) != pooledAccount(l) {
			return fmt.Errorf("codex account changed while acquiring its credential lock")
		}
		return Write(filepath.Join(p.Root, "auth.json"), l.Auth)
	}
	s := storeOf(p)
	held := holdLocks()
	defer held.releaseAll()
	if !s.refreshLocks(held) {
		return fmt.Errorf("claude login is refreshing")
	}
	if _, ok := s.writeLock(held); !ok {
		return fmt.Errorf("claude login is being written")
	}
	if Identity(p) != pooledAccount(l) {
		return fmt.Errorf("claude account changed while acquiring its credential lock")
	}
	if err := takeClaudeLogin(p, l); err != nil {
		return err
	}
	raw, err := os.ReadFile(s.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc, sent map[string]json.RawMessage
	if err = json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if err = json.Unmarshal(l.Auth, &sent); err != nil {
		return err
	}
	doc["claudeAiOauth"] = sent["claudeAiOauth"]
	raw, err = json.Marshal(doc)
	if err != nil {
		return err
	}
	return Write(s.file, raw)
}

func withAuthorityLock(dir string, f func() error) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "pool-authority.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	return f()
}
