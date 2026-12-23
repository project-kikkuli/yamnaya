package cli

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya"
	"github.com/project-kikkuli/yamnaya/internal/buildinfo"
	"github.com/project-kikkuli/yamnaya/internal/core"
)

// remoteBin is where ym lives on a remote host, so nothing outside the user's home changes.
const remoteBin = "~/.local/bin/ym"

func remoteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:                "remote <host> [ym args...]",
		Short:              "Run ym on a host, by name or @nickname, over ssh: the board by default, or any ym command",
		Args:               cobra.MinimumNArgs(1),
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] == "-h" || args[0] == "--help" {
				return cmd.Help()
			}
			host, err := sshTarget(args[0])
			if err != nil {
				return err
			}
			rest, err := withSpawner(args[1:])
			if err != nil {
				return err
			}
			c := exec.Command(sshBin(), append(sshArgs(host), remoteCommand(rest))...)
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			if term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) {
				c = (&remoteHosts{ssh: sshBin()}).Attach(host, rest...)
			}
			err = c.Run()
			exit, exited := err.(*exec.ExitError)
			if exited && exit.ExitCode() == 255 {
				(&remoteHosts{ssh: sshBin()}).drop(host)
				os.Exit(255)
			}
			if err != nil && !exited {
				return err
			}
			if !exited || exit.ExitCode() >= 0 {
				if err := rememberHost(host); err != nil {
					return err
				}
			}
			if exited {
				os.Exit(exit.ExitCode())
			}
			return nil
		},
	}
	cmd.AddCommand(remoteInstallCmd(), remoteForgetCmd(), remoteRenameCmd(), remoteRepairCmd())
	return cmd
}

// withSpawner has a remote ym new record the session running it here as its spawner, which that host cannot see.
func withSpawner(args []string) ([]string, error) {
	if len(args) == 0 || args[0] != "new" || slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--"+spawnedByFlag) }) {
		return args, nil
	}
	path, err := core.DefaultStorePath()
	if err != nil {
		return nil, err
	}
	c, err := Wire(path)
	if err != nil {
		return nil, err
	}
	defer c.Store.Close()
	cl, err := c.Calling(os.Getpid(), os.Getenv)
	if errors.Is(err, core.ErrNotFound) || cl.Session == "" {
		return args, nil
	}
	if err != nil {
		return nil, err
	}
	return append([]string{args[0], "--" + spawnedByFlag + "=" + core.RemoteKey(c.SelfName(), cl.Session)}, args[1:]...), nil
}

// sshTarget is what ssh should connect to for ref: the host a @nickname stands for, anything else as written.
func sshTarget(ref string) (string, error) {
	if !strings.HasPrefix(ref, "@") {
		return ref, nil
	}
	path, err := core.DefaultStorePath()
	if err != nil {
		return "", err
	}
	st, err := core.OpenStore(path)
	if err != nil {
		return "", err
	}
	defer st.Close()
	return st.RouteHost(ref)
}

// rememberHost records host so this host's board reads its sessions from now on.
func rememberHost(host string) error {
	path, err := core.DefaultStorePath()
	if err != nil {
		return err
	}
	st, err := core.OpenStore(path)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.RecordHost(host, time.Now())
}

func remoteForgetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "forget <host>",
		Short: "Stop showing a host on this board, by its full name or nickname, until it reports here itself or ym remote reaches it again",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := core.DefaultStorePath()
			if err != nil {
				return err
			}
			st, err := core.OpenStore(path)
			if err != nil {
				return err
			}
			defer st.Close()
			host, err := st.ResolveShownHost(args[0])
			if err != nil {
				return err
			}
			if _, err := st.ForgetHost(host); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "forgot %s\n", host)
			return nil
		},
	}
}

func remoteRenameCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rename <host> [nickname]",
		Short: "Set the nickname the board shows for a host, by its full name or current nickname; no nickname restores the default",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := core.DefaultStorePath()
			if err != nil {
				return err
			}
			st, err := core.OpenStore(path)
			if err != nil {
				return err
			}
			defer st.Close()
			host, err := st.ResolveShownHost(args[0])
			if err != nil {
				return err
			}
			nick, err := st.RenameHost(host, strings.Join(args[1:], ""))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is @%s\n", host, nick)
			return nil
		},
	}
}

// attachCommand is remoteCommand for a terminal: the host's tmux takes it for an xterm, so what a session copies or links
// reaches this end whichever terminal or tmux runs here.
func attachCommand(args []string) string {
	return "TERM=xterm-256color " + remoteCommand(args)
}

// remoteCommand runs ym on a host with its own directory on PATH, so what it starts finds ym and the user's tools without a login shell.

func remoteCommand(args []string) string {
	remote := `PATH="$HOME/.local/bin:$PATH" ` + remoteBin
	for _, a := range args {
		remote += " " + shellQuote(a)
	}
	return remote
}

func remoteInstallCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "install <host>",
		Short: "Build ym for a host, copy it to ~/.local/bin/ym there, and run ym install --statusline on it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			host, out := args[0], cmd.OutOrStdout()
			start := time.Now()
			probe, err := exec.Command(sshBin(), host, probeScript).Output()
			if exit, ok := err.(*exec.ExitError); ok {
				return fmt.Errorf("ssh %s: %w: %s", host, err, bytes.TrimSpace(exit.Stderr))
			} else if err != nil {
				return fmt.Errorf("ssh %s: %w", host, err)
			}
			if err := rememberHost(host); err != nil {
				return err
			}
			goos, arch, bin, current, err := hostBuild(probe)
			if err != nil {
				return err
			}
			setup := `mkdir -p ~/.local/bin && ` +
				`{ bash -lc 'command -v ym' >/dev/null 2>&1 || { f=~/.profile; [ -f ~/.bash_profile ] && f=~/.bash_profile; printf '\n[ -d "$HOME/.local/bin" ] && PATH="$HOME/.local/bin:$PATH"\n' >> "$f"; }; }`
			var stdin io.Reader
			if !current {
				stdin = gzipped(bin)
				setup = copyScript + ` && ` + setup
			}
			c := exec.Command(sshBin(), host, setup)
			c.Stdin, c.Stdout, c.Stderr = stdin, out, cmd.ErrOrStderr()
			if err := c.Run(); err != nil {
				return fmt.Errorf("install on %s: %w", host, err)
			}
			if err := seedPool(host); err != nil {
				return fmt.Errorf("account pool for %s: %w", host, err)
			}
			c = exec.Command(sshBin(), host, remoteBin+` install --statusline && { `+remoteBin+` service keep || `+remoteBin+` service ensure; }`)
			c.Stdout, c.Stderr = out, cmd.ErrOrStderr()
			if err := c.Run(); err != nil {
				return fmt.Errorf("install on %s: %w", host, err)
			}
			verb := "copied"
			if current {
				verb = "already current"
			}
			fmt.Fprintf(out, "ym %s/%s %s on %s in %s; run it with: ym remote %s\n", goos, arch, verb, host, time.Since(start).Round(100*time.Millisecond), host)
			return nil
		},
	}
}

// probeScript prints a host's kernel and machine, then the sha256 of the ym there when it has one.
const probeScript = "uname -sm; { sha256sum " + remoteBin + " || shasum -a 256 " + remoteBin + "; } 2>/dev/null; true"

// copyScript puts the gzipped ym on stdin at remoteBin in one rename from a file of its own, so concurrent pushes never
// write into one file and a ym serve running the old one sees one change.
const copyScript = `mkdir -p ~/.local/bin && t=$(mktemp ~/.local/bin/ym.new.XXXXXX) && { gzip -dc > "$t" && chmod 755 "$t" && mv "$t" ` + remoteBin + ` || { rm -f "$t"; false; }; }`

// hostBuild is this ym built for the host probeScript described, and whether that host's ym is exactly it already.
func hostBuild(probe []byte) (goos, arch string, bin []byte, current bool, err error) {
	f := strings.Fields(string(probe))
	if len(f) < 2 {
		return "", "", nil, false, fmt.Errorf("uname -sm printed %q", bytes.TrimSpace(probe))
	}
	if goos, err = goOS(f[0]); err != nil {
		return "", "", nil, false, err
	}
	if arch, err = goArch(f[1]); err != nil {
		return "", "", nil, false, err
	}
	if bin, err = buildFor(goos, arch); err != nil {
		return "", "", nil, false, err
	}
	sum := sha256.Sum256(bin)
	return goos, arch, bin, len(f) > 2 && f[2] == hex.EncodeToString(sum[:]), nil
}

func gzipped(bin []byte) io.Reader {
	var gz bytes.Buffer
	w, _ := gzip.NewWriterLevel(&gz, gzip.BestSpeed)
	w.Write(bin)
	w.Close()
	return &gz
}

// pushBuild copies this ym's build to host's ~/.local/bin/ym and changes nothing else there; the host's ym serve restarts into it.
func pushBuild(host string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	run := func(stdin io.Reader, script string, opts ...string) ([]byte, error) {
		c := exec.CommandContext(ctx, sshBin(), append(sshArgs(host, append(opts, "-o", "BatchMode=yes")...), script)...)
		c.WaitDelay = time.Second
		c.Stdin = stdin
		var errb bytes.Buffer
		c.Stderr = &errb
		out, err := c.Output()
		if err != nil {
			return nil, sshErr(err, errb.Bytes())
		}
		return out, nil
	}
	probe, err := run(nil, probeScript)
	if err != nil {
		return "", err
	}
	goos, arch, bin, current, err := hostBuild(probe)
	if err != nil || current {
		return "already current", err
	}
	// The copy takes a connection of its own: on the shared one its megabytes queue every relay behind them.
	if _, err := run(gzipped(bin), copyScript, "-o", "ControlPath=none"); err != nil {
		return "", err
	}
	return fmt.Sprintf("copied ym %s/%s", goos, arch), nil
}

func goOS(kernel string) (string, error) {
	switch kernel {
	case "Linux":
		return "linux", nil
	case "Darwin":
		return "darwin", nil
	}
	return "", fmt.Errorf("unsupported host system %q", kernel)
}

func goArch(machine string) (string, error) {
	switch machine {
	case "x86_64", "amd64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	}
	return "", fmt.Errorf("unsupported host architecture %q", machine)
}

// buildFor returns a ym binary for goos/goarch: this executable when it already is one, else a build of ym's embedded source.
func buildFor(goos, goarch string) ([]byte, error) {
	if runtime.GOOS == goos && runtime.GOARCH == goarch {
		if self, err := os.Executable(); err == nil {
			return os.ReadFile(self)
		}
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		return nil, fmt.Errorf("building ym for %s/%s needs the go toolchain on PATH: %w", goos, goarch, err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	return buildSource(gobin, filepath.Join(cache, "yamnaya"), goos, goarch)
}

// buildSource builds ym for goos/goarch from the embedded source in its own directory under dir, so concurrent pushes
// never share one, with the module's directory replaces, which the embedded source cannot carry, dropped for their
// upstream modules.
func buildSource(gobin, dir, goos, goarch string) ([]byte, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp(dir, "build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	src := filepath.Join(work, "src")
	if err := os.CopyFS(src, yamnaya.Source); err != nil {
		return nil, err
	}
	env := append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=-mod=mod")
	run := func(args ...string) ([]byte, error) {
		c := exec.Command(gobin, args...)
		c.Dir, c.Env = src, env
		out, err := c.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("go %s for %s/%s: %w: %s", args[0], goos, goarch, err, bytes.TrimSpace(out))
		}
		return out, nil
	}
	out, err := run("mod", "edit", "-json")
	if err != nil {
		return nil, err
	}
	var mod struct {
		Replace []struct {
			Old, New struct{ Path, Version string }
		}
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		return nil, err
	}
	for _, r := range mod.Replace {
		if r.New.Version == "" {
			if _, err := run("mod", "edit", "-dropreplace="+r.Old.Path); err != nil {
				return nil, err
			}
		}
	}
	bin := filepath.Join(work, "ym")
	if _, err := run("build", "-trimpath", "-ldflags="+buildinfo.Ldflags(buildinfo.Commit(), buildinfo.Time()), "-o", bin, "./cmd/ym"); err != nil {
		return nil, err
	}
	return os.ReadFile(bin)
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || r == '/' || r == '=' || r == ':' || r == ',' || r == '@' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
