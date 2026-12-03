package cli

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/spf13/cobra"
)

func killSelectionCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	root := &cobra.Command{Use: "kill-selection", Hidden: true}
	root.AddCommand(&cobra.Command{Use: "plan JSON", Args: cobra.ExactArgs(1), RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		var refs []string
		if err := json.Unmarshal([]byte(args[0]), &refs); err != nil {
			return err
		}
		b, err := e.core.Board()
		if err != nil {
			return err
		}
		plan, err := e.core.PlanKillSelection(b, refs)
		if err != nil {
			return err
		}
		if len(plan.Remotes) > 0 {
			return errors.New("bulk kill preview accepts only this host's work")
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(plan)
	})}, &cobra.Command{Use: "execute JSON", Args: cobra.ExactArgs(1), RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		var plan core.KillSelectionPlan
		if err := json.Unmarshal([]byte(args[0]), &plan); err != nil {
			return err
		}
		if plan.Protocol != 1 || len(plan.Remotes) > 0 {
			return errors.New("incompatible bulk kill confirmation; update ym and review again")
		}
		b, err := e.core.Board()
		if err != nil {
			return err
		}
		message, err := e.core.ExecuteKillSelection(b, plan)
		if message != "" {
			fmt.Fprintln(cmd.OutOrStdout(), message)
		}
		return err
	})})
	return root
}
