package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/spf13/cobra"
)

func prReturnCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{Use: "pr-return <url> <feedback>", Hidden: true, Args: cobra.MinimumNArgs(2), RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		if _, err := e.core.Calling(os.Getpid(), os.Getenv); !errors.Is(err, core.ErrNotFound) {
			if err != nil {
				return err
			}
			return fmt.Errorf("only the owner sends PR feedback")
		}
		b, err := e.core.Board()
		if err != nil {
			return err
		}
		n, err := e.core.PRFeedbackNeed(b, args[0])
		if err != nil {
			return err
		}
		out, err := e.core.ReturnPR(b, n, strings.Join(args[1:], " "))
		if err == nil {
			fmt.Fprintln(cmd.OutOrStdout(), out)
		}
		return err
	})}
}
