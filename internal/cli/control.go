package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/harness/codex"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/spf13/cobra"
)

func managedCodexArgv(rec launch.Record, binary, session, action, model string) ([]string, error) {
	ym, err := os.Executable()
	if err != nil {
		return nil, err
	}
	args := []string{ym, "control", "codex", "--binary", binary}
	if session != "" {
		args = append(args, "--session", session)
	}
	if action != "" {
		args = append(args, "--action", action)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	args = append(args, "--", "--yolo")
	for _, arg := range codexDirs(rec) {
		if arg != "--no-daemon" {
			args = append(args, arg)
		}
	}
	return scopedArgv(rec, args), nil
}

func controlCmd() *cobra.Command {
	root := &cobra.Command{Use: "control", Short: "Native supervisor control transport", Hidden: true}
	var binary, session, action, model string
	cmd := &cobra.Command{Use: "codex", Args: cobra.ArbitraryArgs, RunE: func(cmd *cobra.Command, args []string) error {
		return runCodexControl(cmd.Context(), binary, session, action, model, args)
	}}
	cmd.Flags().StringVar(&binary, "binary", "codex", "Native Codex executable")
	cmd.Flags().StringVar(&session, "session", "", "Existing thread")
	cmd.Flags().StringVar(&action, "action", "", "Supervisor assignment")
	cmd.Flags().StringVar(&model, "model", "", "Model override")
	root.AddCommand(cmd, agyControlCmd())
	return root
}

func runCodexControl(parent context.Context, binary, session, action, model string, nativeArgs []string) error {
	ctx, stop := signal.NotifyContext(parent, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	// Darwin Unix sockets have a short path limit even when TMPDIR is deeply nested.
	dir, err := os.MkdirTemp("/tmp", "ym-control-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	socket := filepath.Join(dir, "s")
	env := nativeControlEnv(codex.ControlSocketEnv + "=" + socket)
	serverArgs := []string{"app-server", "--listen", "unix://" + socket}
	for i := 0; i < len(nativeArgs); i++ {
		if nativeArgs[i] == "-c" && i+1 < len(nativeArgs) {
			serverArgs = append(serverArgs, "-c", nativeArgs[i+1])
			i++
		}
	}
	server := exec.CommandContext(ctx, binary, serverArgs...)
	server.Env, server.Stderr = env, os.Stderr
	server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	nativeControlShutdown(server, true)
	if err := server.Start(); err != nil {
		return fmt.Errorf("start native control: %w", err)
	}
	done := make(chan struct{})
	var serverErr error
	go func() { serverErr = server.Wait(); close(done) }()
	defer func() { _ = syscall.Kill(-server.Process.Pid, syscall.SIGKILL); <-done }()
	client, err := awaitControl(ctx, socket, done, 10*time.Second)
	if errors.Is(err, errControlExited) {
		return fmt.Errorf("native Codex control exited before readiness: %v", serverErr)
	}
	if err != nil {
		return err
	}
	defer client.Close()
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	params := struct {
		ThreadID       string `json:"threadId,omitempty"`
		Cwd            string `json:"cwd"`
		Model          string `json:"model,omitempty"`
		ApprovalPolicy string `json:"approvalPolicy"`
		Sandbox        string `json:"sandbox"`
	}{ThreadID: session, Cwd: cwd, Model: model, ApprovalPolicy: "never", Sandbox: "danger-full-access"}
	method := "thread/start"
	if session != "" {
		method = "thread/resume"
	}
	var thread codex.ControlThread
	if err := client.Call(method, params, &thread); err != nil {
		return err
	}
	if thread.Thread.ID == "" {
		return errors.New("native control returned no thread identity")
	}
	if session != "" && thread.Thread.ID != session {
		return errors.New("native control resumed a different thread")
	}
	if action != "" {
		if err := client.Supervisor(thread.Thread.ID, action); err != nil {
			if !errors.Is(err, core.ErrSubmissionUncertain) {
				return err
			}
			fmt.Fprintf(os.Stderr, "Yamnaya startup submission is uncertain for %s: %v\n", thread.Thread.ID, err)
		}
	}
	// The thread already runs with full access; Codex refuses permission flags on a remote resume.
	args := []string{"--remote", "unix://" + socket, "resume"}
	for i := 0; i < len(nativeArgs); i++ {
		if nativeArgs[i] == "-c" && i+1 < len(nativeArgs) {
			args = append(args, "-c", nativeArgs[i+1])
			i++
		}
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	args = append(args, thread.Thread.ID)
	tui := exec.CommandContext(ctx, binary, args...)
	nativeControlShutdown(tui, false)
	tui.Env, tui.Stdin, tui.Stdout, tui.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	return tui.Run()
}

var errControlExited = errors.New("native Codex control exited")

// awaitControl connects to the native server on socket once it accepts: the socket appears when the server binds it, a moment before it
// listens, and a connection refused then means not yet.
func awaitControl(ctx context.Context, socket string, done <-chan struct{}, limit time.Duration) (*codex.ControlClient, error) {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return nil, errControlExited
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, errors.New("native Codex control socket did not become ready")
		case <-ticker.C:
			// Codex may leave a link to its shared daemon's socket there instead of binding its own.
			if info, err := os.Stat(socket); err != nil || info.Mode()&os.ModeSocket == 0 {
				continue
			}
			if err := os.Chmod(socket, 0600); err != nil {
				return nil, err
			}
			client, err := codex.ConnectControl(socket)
			if errors.Is(err, syscall.ECONNREFUSED) {
				continue
			}
			return client, err
		}
	}
}
