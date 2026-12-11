package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/profile"
	"github.com/spf13/cobra"
)

var authorityChecks = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

func checkPoolAuthority(c *core.Core) error {
	a, err := profile.ReadPoolAuthority(c.StateDir)
	if err != nil || a == nil {
		return err
	}
	authorityChecks.Lock()
	if time.Since(authorityChecks.at[c.StateDir]) < poolRefreshEvery {
		authorityChecks.Unlock()
		return nil
	}
	authorityChecks.at[c.StateDir] = time.Now()
	authorityChecks.Unlock()
	return syncPoolAuthority(c.StateDir)
}
func syncPoolAuthority(dir string) error {
	a, err := profile.ReadPoolAuthority(dir)
	if err != nil {
		return err
	}
	if a == nil {
		return fmt.Errorf("no explicit pool authority configured")
	}
	if a.Authority {
		_, err = profile.RefreshAuthorityPool(dir, codexRefreshWithin, claudeRefreshWithin, time.Now(), &http.Client{Timeout: 20 * time.Second})
		return err
	}
	b, err := fetchAuthorityPool(a.Host)
	if err != nil {
		return err
	}
	return profile.ApplyAuthorityPool(dir, b)
}
func fetchAuthorityPool(host string) (profile.AuthorityPool, error) {
	var b profile.AuthorityPool
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sshBin(), append(sshArgs(host, "-o", "BatchMode=yes"), remoteCommand([]string{"profiles", "pool", "export"}))...)
	cmd.WaitDelay = time.Second
	var errb bytes.Buffer
	cmd.Stderr = &errb
	raw, err := cmd.Output()
	if err != nil {
		return b, fmt.Errorf("read account pool from %s: %w", host, sshErr(err, errb.Bytes()))
	}
	if err = json.Unmarshal(raw, &b); err != nil {
		return b, fmt.Errorf("invalid account pool response from %s", host)
	}
	return b, nil
}
func poolAuthorityCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{Use: "pool", Short: "Manage the subscription refresh host independently of notifications and rules"}
	cmd.RunE = with(func(e *env, cmd *cobra.Command, args []string) error {
		a, err := profile.ReadPoolAuthority(e.core.StateDir)
		if err != nil {
			return err
		}
		if a == nil {
			fmt.Fprintln(cmd.OutOrStdout(), "pool authority: legacy relay-root behavior")
			return nil
		}
		role := "access-only follower"
		if a.Authority {
			role = "refresh authority"
		}
		fmt.Fprintf(cmd.OutOrStdout(), "pool authority: %s; role: %s; generation: %s; %d bound profiles\n", a.Host, role, a.Generation, len(a.Bindings))
		return nil
	})
	identities := &cobra.Command{Use: "identities", Short: "Print existing provider account identities without credentials", Args: cobra.NoArgs, RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		a, err := profile.PoolIdentities(e.core.StateDir)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(a)
	})}
	var host, accounts string
	activate := &cobra.Command{Use: "activate", Short: "Activate independently authenticated private native roots after matching expected account identities", Args: cobra.NoArgs, RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		raw, err := os.ReadFile(accounts)
		if err != nil {
			return err
		}
		var expected map[string]string
		if err = json.Unmarshal(raw, &expected); err != nil {
			return err
		}
		a, err := profile.ActivatePoolAuthority(e.core.StateDir, host, expected)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "activated refresh authority %s; generation %s\n", a.Host, a.Generation)
		return nil
	})}
	activate.Flags().StringVar(&host, "host", "", "this host's SSH name")
	activate.Flags().StringVar(&accounts, "accounts", "", "JSON map of expected harness to provider account identity")
	activate.MarkFlagRequired("host")
	activate.MarkFlagRequired("accounts")
	follow := &cobra.Command{Use: "follow <host>", Short: "Bind existing profile identities to an access-only subscription pool", Args: cobra.ExactArgs(1), RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		b, err := fetchAuthorityPool(args[0])
		if err != nil {
			return err
		}
		if err = profile.FollowAuthorityPool(e.core.StateDir, args[0], b); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "following subscription authority %s without refresh credentials\n", args[0])
		return nil
	})}
	sync := &cobra.Command{Use: "sync", Short: "Refresh the configured authority or fetch its access-only pool now", Args: cobra.NoArgs, RunE: with(func(e *env, cmd *cobra.Command, args []string) error { return syncPoolAuthority(e.core.StateDir) })}
	export := &cobra.Command{Use: "export", Hidden: true, Args: cobra.NoArgs, RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		b, err := profile.ExportAuthorityPool(e.core.StateDir)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(b)
	})}
	cmd.AddCommand(identities, activate, follow, sync, export)
	return cmd
}
