package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

func backlogCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "backlog",
		Short: "List authored open pull requests, ownership and observed next actions without starting work",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			prs, err := e.core.PRBacklog()
			if err != nil {
				return err
			}
			out, now := cmd.OutOrStdout(), time.Now()
			fmt.Fprintf(out, "%d open pull requests in the cached inventory; ym serve refreshes GitHub observations. Ownership reflects this host’s goal records.\n", len(prs))
			for _, pr := range prs {
				fmt.Fprintf(out, "\n%s\n%s\n%s\n", pr.Title, pr.URL, pr.Summary(now))
			}
			return nil
		}),
	}
}
