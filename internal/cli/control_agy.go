package cli

import (
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/project-kikkuli/yamnaya/internal/harness/agy"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/spf13/cobra"
)

func managedAgyArgv(rec launch.Record, binary, prompt, model string, resume bool) ([]string, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	args := []string{self, "control", "agy", "--binary", binary, "--state-dir", filepath.Join(dir, "agy"), "--session", rec.Session}
	if resume {
		args = append(args, "--resume")
	}
	if prompt != "" {
		args = append(args, "--action", prompt)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return scopedArgv(rec, args), nil
}
func agyControlCmd() *cobra.Command {
	r := agy.Runner{}
	cmd := &cobra.Command{Use: "agy", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGTERM, syscall.SIGHUP, os.Interrupt)
		defer stop()
		r.Stdin, r.Stdout, r.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
		return r.Run(ctx)
	}}
	cmd.Flags().StringVar(&r.Binary, "binary", "agy", "Native Antigravity executable")
	cmd.Flags().StringVar(&r.Dir, "state-dir", "", "Managed native state directory")
	cmd.Flags().StringVar(&r.Session, "session", "", "Stable ym session identity")
	cmd.Flags().StringVar(&r.Action, "action", "", "Initial assignment")
	cmd.Flags().StringVar(&r.Model, "model", "", "Native model slug")
	cmd.Flags().BoolVar(&r.Resume, "resume", false, "Resume the saved native conversation")
	return cmd
}
func recordAgy(rec launch.Record) *agy.Adapter { dir, _ := stateDir(); return agy.New(dir) }
