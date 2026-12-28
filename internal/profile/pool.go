package profile

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Bundle is what the owner's host sends every other host: its Claude and Codex logins without refresh tokens, and its rules files.
type Bundle struct {
	Logins []PooledLogin `json:"logins"`
	Rules  []RulesFile   `json:"rules"`
	Digest string        `json:"digest"`
}

// PooledLogin is one login as its harness stores it on disk; Account is a Claude login's oauthAccount, which names it. Default is
// the owner's host's default login, which every host also takes as its own default.
type PooledLogin struct {
	Harness string          `json:"harness"`
	ID      string          `json:"id"`
	Label   string          `json:"label"`
	Auth    json.RawMessage `json:"auth"`
	Account json.RawMessage `json:"account,omitempty"`
	Default bool            `json:"default,omitempty"`
}

// RulesFile is a file under the home directory, by its path relative to home.
type RulesFile struct {
	Path    string `json:"path"`
	Content []byte `json:"content"`
}

// RulesList is the configured rules files, one per line in ~/.config/yamnaya/rules, else each harness's user rules entry point.
func RulesList(home string) []string {
	b, err := os.ReadFile(filepath.Join(home, ".config", "yamnaya", "rules"))
	if err != nil {
		return []string{"~/.claude/CLAUDE.md", "~/.agents/AGENTS.md"}
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

var include = regexp.MustCompile(`^@(\S+)\s*$`)

// rulesFiles reads each listed file and every file it @-includes, keeping those under home.
func rulesFiles(home string, list []string) ([]RulesFile, error) {
	var out []RulesFile
	seen := map[string]bool{}
	var visit func(name, from string) error
	visit = func(name, from string) error {
		if rest, ok := strings.CutPrefix(name, "~/"); ok {
			name = filepath.Join(home, rest)
		} else if !filepath.IsAbs(name) {
			name = filepath.Join(from, name)
		}
		rel, err := filepath.Rel(home, filepath.Clean(name))
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") || seen[rel] {
			return nil
		}
		seen[rel] = true
		b, err := os.ReadFile(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		out = append(out, RulesFile{Path: rel, Content: b})
		s := bufio.NewScanner(bytes.NewReader(b))
		for s.Scan() {
			if m := include.FindStringSubmatch(strings.TrimSpace(s.Text())); m != nil {
				if err := visit(m[1], filepath.Dir(name)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, name := range list {
		if err := visit(name, home); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// loginPool is this host's own logins that a pool carries. Each account goes under the id its email names, whichever of this
// host's profiles holds it, and again under the id of each named profile that holds it, so logging a profile into another account
// moves no other host's profile off the account it ran.
func loginPool(ps []Profile) []PooledLogin {
	var out []PooledLogin
	ids := map[string]bool{}
	add := func(l PooledLogin) {
		if l.ID == "" || ids[l.Harness+"/"+l.ID] {
			return
		}
		ids[l.Harness+"/"+l.ID] = true
		out = append(out, l)
	}
	for _, p := range ps {
		if p.Pushed || p.Harness == "agy" {
			continue
		}
		var l PooledLogin
		var email string
		ok := false
		if p.Harness == "codex" {
			b, err := os.ReadFile(filepath.Join(p.Root, "auth.json"))
			if err == nil {
				l.Auth, _, email, ok = stripRefresh(b)
			}
		} else {
			l.Auth, l.Account, _, email, ok = stripClaude(p)
		}
		if !ok {
			continue
		}
		l.Harness, l.Default = p.Harness, p.ID == "default"
		byAccount := l
		byAccount.ID, byAccount.Label = slug(email), email
		add(byAccount)
		if p.ID != "default" {
			l.Default, l.ID, l.Label = false, p.ID, p.Label
			add(l)
		}
	}
	return out
}

// pooledAccount is the account a pooled login carries, as Identity names it.
func pooledAccount(l PooledLogin) string {
	if l.Harness == "codex" {
		account, _ := codexAccount(l.Auth)
		return account
	}
	raw, _ := json.Marshal(map[string]json.RawMessage{"oauthAccount": l.Account})
	account, _ := claudeAccount(raw)
	return account
}

// stripClaude is a Claude login with its refresh token blanked and its MCP logins left out, with the oauthAccount that names it.
func stripClaude(p Profile) (json.RawMessage, json.RawMessage, string, string, bool) {
	b, _, err := storeOf(p).read()
	if err != nil || b == nil {
		return nil, nil, "", "", false
	}
	_, oauth, ok := claudeOAuth(b)
	if !ok || len(oauth["accessToken"]) == 0 {
		return nil, nil, "", "", false
	}
	var config struct {
		Account json.RawMessage `json:"oauthAccount"`
	}
	raw, err := os.ReadFile(claudeConfigPath(p))
	if err != nil || json.Unmarshal(raw, &config) != nil || len(config.Account) == 0 {
		return nil, nil, "", "", false
	}
	account, _ := claudeAccount(raw)
	var who struct {
		Email string `json:"emailAddress"`
	}
	json.Unmarshal(config.Account, &who)
	if account == "" {
		return nil, nil, "", "", false
	}
	oauth["refreshToken"] = json.RawMessage(`""`)
	inner, _ := json.Marshal(oauth)
	out, err := json.Marshal(map[string]json.RawMessage{"claudeAiOauth": inner})
	return out, config.Account, account, who.Email, err == nil
}

// stripRefresh is a ChatGPT login with its refresh token blanked, which Codex reads as logged in but can never rotate.
func stripRefresh(b []byte) (json.RawMessage, string, string, bool) {
	var doc map[string]json.RawMessage
	if json.Unmarshal(b, &doc) != nil {
		return nil, "", "", false
	}
	var mode string
	json.Unmarshal(doc["auth_mode"], &mode)
	var tokens map[string]json.RawMessage
	if mode != "chatgpt" || json.Unmarshal(doc["tokens"], &tokens) != nil || len(tokens["access_token"]) == 0 {
		return nil, "", "", false
	}
	account, _ := codexAccount(b)
	if account == "" {
		return nil, "", "", false
	}
	var idToken string
	json.Unmarshal(tokens["id_token"], &idToken)
	var claims struct {
		Email string `json:"email"`
	}
	if parts := strings.Split(idToken, "."); len(parts) == 3 {
		if raw, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
			json.Unmarshal(raw, &claims)
		}
	}
	tokens["refresh_token"] = json.RawMessage(`""`)
	doc["tokens"], _ = json.Marshal(tokens)
	out, err := json.Marshal(doc)
	return out, account, claims.Email, err == nil
}

func slug(s string) string {
	s = strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(s), "-"), "-")
	if !validID.MatchString(s) {
		return ""
	}
	return s
}

// BuildBundle is what this host's pool sends: its Codex logins and its rules files, with a digest of both.
func BuildBundle(dir, home string) (Bundle, error) {
	ps, err := Load(dir)
	if err != nil {
		return Bundle{}, err
	}
	rules, err := rulesFiles(home, RulesList(home))
	if err != nil {
		return Bundle{}, err
	}
	b := Bundle{Logins: loginPool(ps), Rules: rules}
	if a, err := ReadPoolAuthority(dir); err != nil {
		return Bundle{}, err
	} else if a != nil {
		b.Logins = nil
	}
	if b.Logins == nil {
		b.Logins = []PooledLogin{}
	}
	if b.Rules == nil {
		b.Rules = []RulesFile{}
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return Bundle{}, err
	}
	sum := sha256.Sum256(raw)
	b.Digest = hex.EncodeToString(sum[:])
	return b, nil
}

func digestPath(dir string) string { return filepath.Join(dir, "pool-digest") }

// PoolDigest is the digest of the last bundle this host applied, "" when it holds none.
func PoolDigest(dir string) string {
	b, _ := os.ReadFile(digestPath(dir))
	return strings.TrimSpace(string(b))
}

// Apply makes this host's pushed logins and rules files those of b, then records b's digest.
func Apply(dir, home string, b Bundle) error {
	if a, err := ReadPoolAuthority(dir); err != nil {
		return err
	} else if a != nil {
		if err := applyPoolRules(home, b.Rules); err != nil {
			return err
		}
		return Write(digestPath(dir), []byte(b.Digest+"\n"))
	}
	for _, l := range b.Logins {
		if (l.Harness != "claude" && l.Harness != "codex") || !validID.MatchString(l.ID) || l.ID == "default" {
			return fmt.Errorf("pooled login %s/%s is not a profile", l.Harness, l.ID)
		}
	}
	for _, f := range b.Rules {
		if !filepath.IsLocal(f.Path) {
			return fmt.Errorf("rules file %q is not under home", f.Path)
		}
	}
	key := func(harness, id string) string { return harness + "/" + id }
	err := locked(dir, func(ps []Profile) ([]Profile, error) {
		sent := map[string]PooledLogin{}
		for _, l := range b.Logins {
			sent[key(l.Harness, l.ID)] = l
		}
		saved := []Profile{}
		for _, q := range ps {
			if q.ID == "default" {
				continue
			}
			l, ok := sent[key(q.Harness, q.ID)]
			switch {
			case q.Pushed && !ok:
				if err := os.Remove(filepath.Join(q.Root, loginFile(q.Harness))); err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
				continue
			case ok && !q.Pushed:
				delete(sent, key(q.Harness, q.ID))
			case ok:
				q.Label = l.Label
			}
			saved = append(saved, q)
		}
		for _, l := range b.Logins {
			if _, ok := sent[key(l.Harness, l.ID)]; !ok {
				continue
			}
			root := filepath.Join(dir, "profiles", l.Harness, l.ID)
			if err := os.MkdirAll(root, 0o700); err != nil {
				return nil, err
			}
			if err := Write(filepath.Join(root, loginFile(l.Harness)), l.Auth); err != nil {
				return nil, err
			}
			if l.Harness == "claude" {
				if err := keepAccount(filepath.Join(root, ".claude.json"), l.Account); err != nil {
					return nil, err
				}
			}
			if !slices.ContainsFunc(saved, func(q Profile) bool { return q.Harness == l.Harness && q.ID == l.ID }) {
				saved = append(saved, Profile{Harness: l.Harness, ID: l.ID, Label: l.Label, Root: canonical(root), Explicit: true, Pushed: true})
			}
		}
		return saved, nil
	})
	if err != nil {
		return err
	}
	if err := applyDefaults(dir, b); err != nil {
		return err
	}
	if err := applyPoolRules(home, b.Rules); err != nil {
		return err
	}
	return Write(digestPath(dir), []byte(b.Digest+"\n"))
}

func applyPoolRules(home string, rules []RulesFile) error {
	for _, f := range rules {
		if !filepath.IsLocal(f.Path) {
			return fmt.Errorf("rules file %q is not under home", f.Path)
		}
		if err := Write(filepath.Join(home, f.Path), f.Content); err != nil {
			return err
		}
		if err := os.Chmod(filepath.Join(home, f.Path), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// applyDefaults keeps each harness's default login on the account it holds while the pool carries that account, refreshing its
// token from the pool; a default whose account the pool lacks takes the owner's host's default.
func applyDefaults(dir string, b Bundle) error {
	ps, err := Load(dir)
	if err != nil {
		return err
	}
	for _, harness := range []string{"claude", "codex"} {
		p, err := Find(ps, harness, "default")
		if err != nil {
			return err
		}
		var take *PooledLogin
		for i, l := range b.Logins {
			if l.Harness != harness {
				continue
			}
			if p.Account != "" && pooledAccount(l) == p.Account {
				take = &b.Logins[i]
				break
			}
			if l.Default && take == nil {
				take = &b.Logins[i]
			}
		}
		if take == nil {
			continue
		}
		if harness == "codex" {
			if err := Write(filepath.Join(p.Root, "auth.json"), take.Auth); err != nil {
				return err
			}
			continue
		}
		if err := takeClaudeLogin(p, *take); err != nil {
			return err
		}
	}
	return nil
}

// takeClaudeLogin replaces p's Claude login with l's, keeping the MCP logins p's store holds.
func takeClaudeLogin(p Profile, l PooledLogin) error {
	s := storeOf(p)
	old, inKeychain, err := s.read()
	if err != nil {
		return err
	}
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(l.Auth, &sent); err != nil {
		return fmt.Errorf("pooled login %s/%s: %w", l.Harness, l.ID, err)
	}
	doc := map[string]json.RawMessage{}
	if old != nil {
		if err := json.Unmarshal(old, &doc); err != nil {
			return fmt.Errorf("claude/%s: the stored login does not read as JSON, so ym leaves it as it is rather than drop the MCP logins in it: %w", p.ID, err)
		}
	}
	doc["claudeAiOauth"] = sent["claudeAiOauth"]
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if err := s.write(out, inKeychain); err != nil {
		return err
	}
	return keepAccount(claudeConfigPath(p), l.Account)
}

func loginFile(harness string) string {
	if harness == "claude" {
		return ".credentials.json"
	}
	return "auth.json"
}

// keepAccount sets the oauthAccount Claude Code names its login by, keeping the rest of the config it writes there.
func keepAccount(path string, account json.RawMessage) error {
	doc := map[string]json.RawMessage{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	if bytes.Equal(doc["oauthAccount"], account) {
		return nil
	}
	doc["oauthAccount"] = account
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return Write(path, b)
}
