package cli

import (
	"bytes"
	"context"
	"encoding/json"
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
	codexRefreshEvery  = 10 * time.Minute
)

// poolPush keeps every host this one carries on its account pool: it refreshes the Codex logins here, and sends the pool over its
// own ssh call to each host whose relay reply names another pool.
type poolPush struct {
	mu        sync.Mutex
	seen      map[string]string
	running   map[string]bool
	pushed    map[string]string
	pushedAt  map[string]time.Time
	refreshed time.Time
	wg        sync.WaitGroup
	push      func(host string, b profile.Bundle) error
	refresh   func(dir string, now time.Time) ([]string, error)
	again     time.Duration
}

var pools = &poolPush{seen: map[string]string{}, running: map[string]bool{}, pushed: map[string]string{}, pushedAt: map[string]time.Time{},
	push: sendPool, refresh: refreshCodex, again: 10 * time.Minute}

func refreshCodex(dir string, now time.Time) ([]string, error) {
	return profile.RefreshCodex(dir, codexRefreshWithin, now, &http.Client{Timeout: time.Minute})
}

func (p *poolPush) saw(host, digest string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen[host] = digest
}

// check runs on the owner's host only, the one no other host carries; hosts that run another ym build get the pool once they run
// this one, as only it takes a pool.
func (p *poolPush) check(c *core.Core, hosts []string) error {
	self, err := c.Store.RelaySelf()
	if err != nil || self.Courier != "" {
		return err
	}
	now := time.Now()
	p.mu.Lock()
	due := now.Sub(p.refreshed) >= codexRefreshEvery
	if due {
		p.refreshed = now
	}
	p.mu.Unlock()
	var refreshErr error
	if due {
		var ids []string
		ids, refreshErr = p.refresh(c.StateDir, now)
		if len(ids) > 0 && c.Log != nil {
			c.Log(fmt.Sprintf("ym: refreshed codex logins %v", ids))
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	b, err := profile.BuildBundle(c.StateDir, home)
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
			c.Log(fmt.Sprintf("ym: pushed account pool %.12s to %s: %d codex logins, %d rules files", b.Digest, h, len(b.Codex), len(b.Rules)))
		}()
	}
	return refreshErr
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
		fmt.Fprintf(cmd.OutOrStdout(), "took account pool %.12s: %d codex logins, %d rules files\n", b.Digest, len(b.Codex), len(b.Rules))
		return nil
	})}
	var within time.Duration
	refresh := &cobra.Command{Use: "refresh", Short: "Refresh this host's Codex logins whose access token ends within --within", Args: cobra.NoArgs, Hidden: true, RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		ids, err := profile.RefreshCodex(e.core.StateDir, within, time.Now(), &http.Client{Timeout: time.Minute})
		fmt.Fprintf(cmd.OutOrStdout(), "refreshed %v\n", ids)
		return err
	})}
	refresh.Flags().DurationVar(&within, "within", codexRefreshWithin, "refresh logins whose access token ends within this long")
	return []*cobra.Command{accept, refresh}
}
