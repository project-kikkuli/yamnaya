package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

func launchQueueCmd(with, routed func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{Use: "launch", Short: "Inspect queued launches and recover blocked requests"}
	var asJSON bool
	list := &cobra.Command{Use: "list", Args: cobra.NoArgs, RunE: with(func(e *env, cmd *cobra.Command, _ []string) error {
		pending, err := e.core.LaunchQueue()
		if err != nil {
			return err
		}
		remote, err := e.core.Store.RemoteLaunchWaits()
		if err != nil {
			return err
		}
		pending = append(pending, remote...)
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(pending)
		}
		for _, p := range pending {
			reason := p.Reason
			if reason == "" {
				reason = p.Result
			}
			if p.Manager != "" {
				reason = "manager " + p.Launch.Slug + " (" + p.Manager + ") " + reason
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s %s\n", p.ID, p.State, strings.TrimSpace(reason))
		}
		return nil
	})}
	list.Flags().BoolVar(&asJSON, "json", false, "print request identity, preserved launch, and blocking reason")
	retry := &cobra.Command{Use: "retry <id>", Short: "Retry a preserved request after inspecting prior native effects", Args: cobra.ExactArgs(1), RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		message, err := e.core.RetryLaunch(args[0])
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), message)
		return nil
	})}
	var host string
	move := &cobra.Command{Use: "move <id> --host <host>", Short: "Start a queued or blocked request on another host instead, keeping its assignment and manager", Args: cobra.ExactArgs(1), RunE: routed(func(e *env, cmd *cobra.Command, args []string) error {
		to, err := e.core.Store.RouteHost(host)
		if err != nil {
			return err
		}
		message, err := e.core.MoveLaunch(args[0], to)
		if err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), message)
		return nil
	})}
	move.Flags().StringVar(&host, "host", "", "host to start the request on, by name, nickname or owner")
	move.MarkFlagRequired("host")
	target := &cobra.Command{Use: "target [host|here]", Short: "Show, or set, the host ym new and goal managers launch on when none is named", Args: cobra.MaximumNArgs(1), RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		if len(args) == 1 {
			to := ""
			if args[0] != "here" && args[0] != e.core.SelfName() {
				var err error
				if to, err = e.core.Store.RouteHost(args[0]); err != nil {
					return err
				}
			}
			if err := e.core.Store.SetLaunchTarget(to); err != nil {
				return err
			}
		}
		to, err := e.core.Store.LaunchTarget()
		if err != nil {
			return err
		}
		if to == "" {
			to = "this host"
		}
		fmt.Fprintln(cmd.OutOrStdout(), "launches without --host start on "+to)
		return nil
	})}
	cmd.AddCommand(list, retry, move, target)
	return cmd
}
