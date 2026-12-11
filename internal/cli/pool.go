package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/profile"
)

const (
	// codexRefreshWithin is how much access-token life a Codex login keeps before the owner's host refreshes it, which is how long
	// the other hosts keep working while the owner's host is off.
	codexRefreshWithin = 72 * time.Hour
	// claudeRefreshWithin is the same for a Claude login, whose access token lasts about 8 hours.
	claudeRefreshWithin = 6 * time.Hour
	poolRefreshEvery    = 10 * time.Minute
	poolReadEvery       = 30 * time.Second
)

// poolPush keeps every host this one carries on its account pool: it refreshes the logins here, and sends the pool over its
// own ssh call to each host whose relay reply names another pool.
type poolPush struct {
	mu        sync.Mutex
	seen      map[string]string
	running   map[string]bool
	pushed    map[string]string
	pushedAt  map[string]time.Time
	refreshed time.Time
	bundle    profile.Bundle
	built     time.Time
	wg        sync.WaitGroup
	push      func(host string, b profile.Bundle) error
	refresh   func(dir string, now time.Time) ([]string, error)
	again     time.Duration
}

var pools = &poolPush{seen: map[string]string{}, running: map[string]bool{}, pushed: map[string]string{}, pushedAt: map[string]time.Time{},
	push: sendPool, refresh: refreshPool, again: 10 * time.Minute}

func refreshPool(dir string, now time.Time) ([]string, error) {
	return refreshLogins(dir, codexRefreshWithin, claudeRefreshWithin, now)
}

func refreshLogins(dir string, codexWithin, claudeWithin time.Duration, now time.Time) ([]string, error) {
	if a, err := profile.ReadPoolAuthority(dir); err != nil || a != nil {
		if err != nil {
			return nil, err
		}
		return profile.RefreshAuthorityPool(dir, codexWithin, claudeWithin, now, &http.Client{Timeout: 20 * time.Second})
	}
	client := &http.Client{Timeout: 20 * time.Second}
	codex, codexErr := profile.RefreshCodex(dir, codexWithin, now, client)
	claude, claudeErr := profile.RefreshClaude(dir, claudeWithin, now, client)
	var out []string
	for _, id := range codex {
		out = append(out, "codex/"+id)
	}
	for _, id := range claude {
		out = append(out, "claude/"+id)
	}
	return out, errors.Join(codexErr, claudeErr)
}

func (p *poolPush) saw(host, digest string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen[host] = digest
}

// check runs on the owner's host only, the one no other host carries; hosts that run another ym build get the pool once they run
// this one, as only it takes a pool.
func (p *poolPush) check(c *core.Core, hosts []string) error {
	if a, err := profile.ReadPoolAuthority(c.StateDir); err != nil || (a != nil && a.Authority) {
		return err
	}
	self, err := c.Store.RelaySelf()
	if err != nil || self.Courier != "" {
		return err
	}
	now := time.Now()
	p.mu.Lock()
	due := now.Sub(p.refreshed) >= poolRefreshEvery
	if due {
		p.refreshed = now
	}
	p.mu.Unlock()
	var refreshErr error
	if due {
		var ids []string
		ids, refreshErr = p.refresh(c.StateDir, now)
		if len(ids) > 0 && c.Log != nil {
			c.Log(fmt.Sprintf("ym: refreshed logins %v", ids))
		}
	}
	b, err := p.current(c.StateDir, now, due)
	if err != nil {
		return err
	}
	versions, err := c.Store.HostVersions()
	if err != nil {
		return err
	}
	mine := sourceVersion()
	for _, h := range hosts {
		p.mu.Lock()
		digest, heard := p.seen[h]
		skip := !heard || digest == b.Digest || versions[h].Version != mine || p.running[h] ||
			(p.pushed[h] == b.Digest && now.Sub(p.pushedAt[h]) < p.again)
		if !skip {
			p.running[h] = true
		}
		p.mu.Unlock()
		if skip {
			continue
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			err := p.push(h, b)
			p.mu.Lock()
			delete(p.running, h)
			p.pushed[h], p.pushedAt[h] = b.Digest, time.Now()
			p.mu.Unlock()
			if c.Log == nil {
				return
			}
			if err != nil {
				c.Log(fmt.Sprintf("ym: account pool push to %s failed: %v", h, err))
				return
			}
			c.Log(fmt.Sprintf("ym: pushed account pool %.12s to %s: %d logins, %d rules files", b.Digest, h, len(b.Logins), len(b.Rules)))
		}()
	}
	return refreshErr
}

// current is this host's pool, read again at most every poolReadEvery or after a refresh, as reading a keychain login runs a process.
func (p *poolPush) current(dir string, now time.Time, refreshed bool) (profile.Bundle, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !refreshed && p.bundle.Digest != "" && now.Sub(p.built) < poolReadEvery {
		return p.bundle, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return profile.Bundle{}, err
	}
	b, err := profile.BuildBundle(dir, home)
	if err != nil {
		return profile.Bundle{}, err
	}
	p.bundle, p.built = b, now
	return b, nil
}

// sendPool hands host the pool on stdin of its own ssh call, never inside a relay, whose contents other hosts carry on.
func sendPool(host string, b profile.Bundle) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, sshBin(), append(sshArgs(host, "-o", "BatchMode=yes"), remoteCommand([]string{"profiles", "accept"}))...)
	c.WaitDelay = time.Second
	c.Stdin = bytes.NewReader(raw)
	var errb bytes.Buffer
	c.Stderr = &errb
	if _, err := c.Output(); err != nil {
		return sshErr(err, errb.Bytes())
	}
	return nil
}

// seedPool gives a host this one's account pool as ym remote install sets it up, when no other host carries this one.
func seedPool(host string) error {
	path, err := core.DefaultStorePath()
	if err != nil {
		return err
	}
	st, err := core.OpenStore(path)
	if err != nil {
		return err
	}
	self, err := st.RelaySelf()
	st.Close()
	if err != nil || self.Courier != "" {
		return err
	}
	dir := filepath.Dir(path)
	if a, err := profile.ReadPoolAuthority(dir); err != nil || (a != nil && a.Authority) {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	b, err := profile.BuildBundle(dir, home)
	if err != nil {
		return err
	}
	return sendPool(host, b)
}

func poolCmds(with func(runFunc) func(*cobra.Command, []string) error) []*cobra.Command {
	accept := &cobra.Command{Use: "accept", Short: "Take the owner's host account pool on stdin", Args: cobra.NoArgs, Hidden: true, RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		var b profile.Bundle
		if err := json.NewDecoder(cmd.InOrStdin()).Decode(&b); err != nil {
			return fmt.Errorf("account pool: %w", err)
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		if err := profile.Apply(e.core.StateDir, home, b); err != nil {
			return err
		}
		ps, err := profile.Load(e.core.StateDir)
		if err != nil {
			return err
		}
		for _, p := range ps {
			if err := provisionProfile(p); err != nil {
				return err
			}
		}
		fmt.Fprintf(cmd.OutOrStdout(), "took account pool %.12s: %d logins, %d rules files\n", b.Digest, len(b.Logins), len(b.Rules))
		return nil
	})}
	var codexWithin, claudeWithin time.Duration
	refresh := &cobra.Command{Use: "refresh", Short: "Refresh this host's logins whose access token ends within the given time", Args: cobra.NoArgs, Hidden: true, RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		ids, err := refreshLogins(e.core.StateDir, codexWithin, claudeWithin, time.Now())
		fmt.Fprintf(cmd.OutOrStdout(), "refreshed %v\n", ids)
		return err
	})}
	refresh.Flags().DurationVar(&codexWithin, "codex-within", codexRefreshWithin, "refresh Codex logins whose access token ends within this long")
	refresh.Flags().DurationVar(&claudeWithin, "claude-within", claudeRefreshWithin, "refresh Claude logins whose access token ends within this long")
	return []*cobra.Command{accept, refresh, poolAuthorityCmd(with)}
}
