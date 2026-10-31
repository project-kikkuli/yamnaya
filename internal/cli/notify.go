package cli

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

// desktopNotify raises a macOS notification through terminal-notifier when it is installed, else through osascript.
func desktopNotify(title, body string) error {
	if bin, err := exec.LookPath("terminal-notifier"); err == nil {
		return exec.Command(bin, "-title", title, "-message", body, "-group", "ym").Run()
	}
	return exec.Command("osascript", "-e", "on run argv", "-e", "display notification (item 2 of argv) with title (item 1 of argv)", "-e", "end run", title, body).Run()
}

// ownerNotify raises the owner's notification on this host: on the desktop when desktop is set, and at every target st holds.
func ownerNotify(st *core.Store, desktop func(title, body string) error) func(title, body string) error {
	return func(title, body string) error {
		t, err := st.NotifyTargets()
		if err != nil {
			return err
		}
		var errs []error
		if desktop != nil {
			errs = append(errs, desktop(title, body))
		}
		if t.Push != "" {
			_, err := push(t, title, body)
			errs = append(errs, err)
		}
		if t.Command != "" {
			errs = append(errs, notifyCommand(t.Command, title, body))
		}
		return errors.Join(errs...)
	}
}

// hostDesktop raises desktop notifications on this host; nil where ym has no way to.
var hostDesktop = map[string]func(title, body string) error{"darwin": desktopNotify}[runtime.GOOS]

var pushClient = &http.Client{Timeout: 15 * time.Second}

// push posts the notification to t.Push the way ntfy reads it, and returns the server's status.
func push(t core.NotifyTargets, title, body string) (string, error) {
	req, err := http.NewRequest(http.MethodPost, t.Push, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Title", mime.QEncoding.Encode("utf-8", title))
	req.Header.Set("Tags", "ym")
	if strings.HasSuffix(title, " "+core.EventStuck) {
		req.Header.Set("Priority", "high")
	}
	if t.Click != "" {
		req.Header.Set("Click", t.Click)
	}
	resp, err := pushClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode/100 != 2 {
		return resp.Status, fmt.Errorf("push to %s: %s: %s", t.Push, resp.Status, strings.TrimSpace(string(reply)))
	}
	return resp.Status, nil
}

func notifyCommand(command, title, body string) error {
	cmd := exec.Command("sh", "-c", command)
	cmd.Env = append(os.Environ(), "YM_NOTIFY_TITLE="+title, "YM_NOTIFY_BODY="+body)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("notify command: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func notifyCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	show := func(e *env, w io.Writer) error {
		t, err := e.core.Store.NotifyTargets()
		if err != nil {
			return err
		}
		if hostDesktop != nil {
			fmt.Fprintln(w, "desktop: on")
		} else {
			fmt.Fprintln(w, "desktop: none on "+runtime.GOOS)
		}
		fmt.Fprintln(w, "push: "+orOff(t.Push))
		if t.Push != "" {
			fmt.Fprintln(w, "click: "+orOff(t.Click))
		}
		fmt.Fprintln(w, "command: "+orOff(t.Command))
		return nil
	}
	cmd := &cobra.Command{
		Use:   "notify",
		Short: "Show where this host sends the owner's done and stuck notifications",
		Long: "Show where this host sends the owner's done and stuck notifications. Only the host the owner sits at sends them, as ym owner-host shows: " +
			"the desktop on macOS, plus a push topic and a command when set.",
		Args: cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, _ []string) error { return show(e, cmd.OutOrStdout()) }),
	}
	var click string
	pushCmd := &cobra.Command{
		Use:   "push <url>|off",
		Short: "Post every owner notification to an ntfy-style topic URL, such as https://ntfy.sh/<topic>",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			t, err := e.core.Store.NotifyTargets()
			if err != nil {
				return err
			}
			t.Push, t.Click = args[0], click
			if t.Push == "off" {
				t.Push, t.Click = "", ""
			} else if !strings.HasPrefix(t.Push, "https://") && !strings.HasPrefix(t.Push, "http://") {
				return fmt.Errorf("push target %q is not an http or https URL", t.Push)
			}
			if err := e.core.Store.SetNotifyTargets(t); err != nil {
				return err
			}
			return show(e, cmd.OutOrStdout())
		}),
	}
	pushCmd.Flags().StringVar(&click, "click", "", "URL a tap on the push opens, such as the board's")
	commandCmd := &cobra.Command{
		Use:   "command <shell command>|off",
		Short: "Run a shell command for every owner notification, with YM_NOTIFY_TITLE and YM_NOTIFY_BODY set",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			t, err := e.core.Store.NotifyTargets()
			if err != nil {
				return err
			}
			t.Command = args[0]
			if t.Command == "off" {
				t.Command = ""
			}
			if err := e.core.Store.SetNotifyTargets(t); err != nil {
				return err
			}
			return show(e, cmd.OutOrStdout())
		}),
	}
	testCmd := &cobra.Command{
		Use:   "test",
		Short: "Send a test notification to every target on this host and show what each answered",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, _ []string) error {
			t, err := e.core.Store.NotifyTargets()
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			const title, body = "ym: test", "ym can reach you here"
			var errs []error
			if hostDesktop != nil {
				errs = append(errs, report(w, "desktop", "sent", hostDesktop(title, body)))
			}
			if t.Push != "" {
				status, err := push(t, title, body)
				errs = append(errs, report(w, "push", status, err))
			}
			if t.Command != "" {
				errs = append(errs, report(w, "command", "ran", notifyCommand(t.Command, title, body)))
			}
			if hostDesktop == nil && t.Push == "" && t.Command == "" {
				return errors.New("no notification target on this host; set one with ym notify push <url>")
			}
			return errors.Join(errs...)
		}),
	}
	cmd.AddCommand(pushCmd, commandCmd, testCmd)
	return cmd
}

func report(w io.Writer, target, ok string, err error) error {
	if err != nil {
		fmt.Fprintf(w, "%s: failed: %v\n", target, err)
		return err
	}
	fmt.Fprintf(w, "%s: %s\n", target, ok)
	return nil
}

func orOff(s string) string {
	if s == "" {
		return "off"
	}
	return s
}
