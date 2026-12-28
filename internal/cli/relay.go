package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/buildinfo"
	"github.com/project-kikkuli/yamnaya/internal/core"
)

func relayCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "relay",
		Short: "List what this host still has to carry to other hosts: asks, messages and commands for managers and chiefs there",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			pending, err := e.core.Store.PendingRelays()
			if err != nil {
				return err
			}
			self, err := e.core.Store.RelaySelf()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if self.Courier != "" {
				fmt.Fprintf(out, "%s carries this host's relays as %s; last at %s\n", self.Courier, self.Name, self.At.Local().Format(time.DateTime))
			}
			fmt.Fprintln(out, ownerLine(e.core))
			if err := printVersions(e.core, out); err != nil {
				return err
			}
			if len(pending) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "nothing waiting")
			}
			for _, r := range pending {
				fmt.Fprintf(cmd.OutOrStdout(), "%-5d to %-20s %-7s since %s  %s\n", r.Seq, r.Dest, r.Kind, r.Created.Local().Format(time.DateTime), oneLine(r.Body))
				if r.Error != "" {
					fmt.Fprintf(cmd.OutOrStdout(), "      refused there: %s; sent again each cycle, ym relay drop %d stops it\n", oneLine(r.Error), r.Seq)
				}
			}
			return nil
		}),
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "drop <seq>",
		Short: "Stop carrying a relay another host keeps refusing",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			seq, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("%q is not a relay number from ym relay", args[0])
			}
			ok, err := e.core.Store.DropRelay(seq)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("no relay %d waits to be carried", seq)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "dropped relay %d\n", seq)
			return nil
		}),
	}, &cobra.Command{
		Use:    "sync",
		Short:  "Trade relays with the host that reaches this one: read its request on stdin, print what this host holds",
		Args:   cobra.NoArgs,
		Hidden: true,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			var req core.RelaySync
			if err := json.NewDecoder(cmd.InOrStdin()).Decode(&req); err != nil {
				return fmt.Errorf("relay sync request: %w", err)
			}
			dir, err := stateDir()
			if err != nil {
				return err
			}
			e.core.OwnReport = func() *core.RelayUsage { return snapshotReport(dir) }
			reply, err := e.core.ServeSync(req)
			if err != nil {
				fmt.Fprintln(cmd.ErrOrStderr(), err)
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(reply)
		}),
	})
	return cmd
}

// snapshotReport is this host's own usage as its ym serve last wrote it, which a relay sync reads rather than scan transcripts; nil
// with no snapshot, or one from a ym that names no machine.
func snapshotReport(dir string) *core.RelayUsage {
	raw, err := os.ReadFile(snapshotPath(dir))
	if err != nil {
		return nil
	}
	var j boardJSON
	if json.Unmarshal(raw, &j) != nil || j.Machine == "" {
		return nil
	}
	f := usageFromWire(j.Usage)
	if f == nil {
		return nil
	}
	return &core.RelayUsage{Machine: j.Machine, Ready: f.Ready, At: f.At, Limits: f.Limits, Today: f.Today, Week: f.Week}
}

// relayHosts carries relays between this host and every host ym remote reached that is due a round trip.
func relayHosts(ctx context.Context, c *core.Core) error {
	authorityErr := checkPoolAuthority(c)
	hosts, err := c.Store.KnownHosts()
	if err != nil || len(hosts) == 0 {
		return errors.Join(err, authorityErr)
	}
	names := make([]string, len(hosts))
	for i, h := range hosts {
		names[i] = h.Name
	}
	due := relayBackoff.due(names, time.Now())
	if len(due) == 0 {
		return authorityErr
	}
	r := newRemoteHosts(due, 0, nil)
	r.ctx = ctx
	r.synced = func(host string, err error) { relayBackoff.note(host, err, time.Now()) }
	c.SawPool = pools.saw
	err = c.SyncRelays(due, r)
	return errors.Join(authorityErr, err, pushes.check(c, due), pools.check(c, due))
}

const (
	// relayRetry is how long a host ssh could not reach waits for its next round trip after its first failure; each failure in a
	// row doubles it, up to relayRetryMax.
	relayRetry    = 2 * time.Minute
	relayRetryMax = 30 * time.Minute
)

// hostBackoff spaces out round trips to hosts ssh cannot reach, so a dark host costs one ssh timeout per wait instead of holding
// every serve cycle for it. A host that answers is due every cycle again.
type hostBackoff struct {
	mu    sync.Mutex
	fails map[string]int
	next  map[string]time.Time
}

var relayBackoff = &hostBackoff{fails: map[string]int{}, next: map[string]time.Time{}}

// due is hosts without the ones still waiting out a failure.
func (h *hostBackoff) due(hosts []string, now time.Time) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, host := range hosts {
		if !now.Before(h.next[host]) {
			out = append(out, host)
		}
	}
	return out
}

// note records how a round trip to host went: unreachable pushes its next one out, anything else makes it due again.
func (h *hostBackoff) note(host string, err error, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !errors.Is(err, core.ErrUnreachable) {
		delete(h.fails, host)
		delete(h.next, host)
		return
	}
	h.fails[host]++
	wait := relayRetryMax
	if n := h.fails[host] - 1; n < 5 && relayRetry<<n < relayRetryMax {
		wait = relayRetry << n
	}
	h.next[host] = now.Add(wait)
}

// buildPush brings the hosts this one carries up to its own ym build, pushing to each host one at a time in the background.
type buildPush struct {
	mu      sync.Mutex
	running map[string]bool
	wg      sync.WaitGroup
	push    func(host string) (string, error)
	// build names this host's build and when its commit was made; nil is the running ym's.
	build func() (string, time.Time)
	// again is how long a host that still runs another build after a push of this one waits for the next.
	again time.Duration
}

var pushes = &buildPush{running: map[string]bool{}, push: pushBuild, again: 10 * time.Minute}

// check pushes this host's build to each of hosts that last reported a build from an older commit, or one that does not say when
// its commit was made, except the host carrying this one's relays, whose own build this host runs. A host whose own build does not
// say when its commit was made pushes to none, so carriers on different builds never undo each other.
func (p *buildPush) check(c *core.Core, hosts []string) error {
	versions, err := c.Store.HostVersions()
	if err != nil {
		return err
	}
	self, _ := c.Store.RelaySelf()
	mine, built := sourceVersion(), buildinfo.Time()
	if p.build != nil {
		mine, built = p.build()
	}
	for _, h := range hosts {
		v, ok := versions[h]
		if !ok || v.Seen.IsZero() || v.Version == mine || h == self.Courier || built.IsZero() || !v.Built.Before(built) {
			continue
		}
		if v.PushedVersion == mine && time.Since(v.Pushed) < p.again {
			continue
		}
		p.mu.Lock()
		busy := p.running[h]
		p.running[h] = true
		p.mu.Unlock()
		if busy {
			continue
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			start := time.Now()
			what, err := p.push(h)
			c.Store.NotePush(h, mine, time.Now(), err)
			p.mu.Lock()
			delete(p.running, h)
			p.mu.Unlock()
			if c.Log == nil {
				return
			}
			was := v.Version
			if was == "" {
				was = "a build too old to name itself"
			}
			if err != nil {
				c.Log(fmt.Sprintf("ym: push of ym %s to %s, which runs %s, failed: %v", mine, h, was, err))
				return
			}
			c.Log(fmt.Sprintf("ym: pushed ym %s to %s, which ran %s: %s in %s", mine, h, was, what, time.Since(start).Round(time.Second)))
		}()
	}
	return nil
}

// exitFinal is ym's exit status for a refusal no later attempt changes, so a relay that ran the command ends instead of retrying;
// exitGone is a kill whose target already ended, which a relay counts as done.
const (
	exitFinal = 3
	exitGone  = 4
)

// ExitCode is the status ym exits with for err.
func ExitCode(err error) int {
	var status exitStatus
	if errors.As(err, &status) {
		return int(status)
	}
	if errors.Is(err, core.ErrFinal) {
		return exitFinal
	}
	if errors.Is(err, core.ErrGone) {
		return exitGone
	}
	return 1
}

// runSelf runs this executable with args, as a relay that asks for a ym command does.
func runSelf(args ...string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	out, err := exec.Command(self, args...).CombinedOutput()
	if err != nil {
		err = fmt.Errorf("ym %s: %w: %s", core.CommandName(args), err, strings.TrimSpace(string(out)))
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit) && exit.ExitCode() == exitFinal:
			err = core.Final(err)
		case errors.As(err, &exit) && exit.ExitCode() == exitGone:
			err = fmt.Errorf("%w: %w", core.ErrGone, err)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
