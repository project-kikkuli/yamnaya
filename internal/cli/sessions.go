package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/project-kikkuli/yamnaya/internal/profile"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/skill"
)

type sessionJSON struct {
	Parent       string          `json:"parent,omitempty"`
	ConfigRoot   string          `json:"config_root,omitempty"`
	Profile      string          `json:"profile,omitempty"`
	ProfileLabel string          `json:"profile_label,omitempty"`
	Account      string          `json:"account,omitempty"`
	Ref          string          `json:"ref,omitempty"`
	Harness      string          `json:"harness"`
	ID           string          `json:"id"`
	PID          int             `json:"pid"`
	TTY          string          `json:"tty"`
	Cwd          string          `json:"cwd"`
	Repo         string          `json:"repo"`
	RepoKey      string          `json:"repo_key,omitempty"`
	RepoID       string          `json:"repo_id,omitempty"`
	Worktree     string          `json:"worktree,omitempty"`
	Branch       string          `json:"branch"`
	Title        string          `json:"title"`
	Status       string          `json:"status"`
	WaitingFor   string          `json:"waiting_for,omitempty"`
	Since        string          `json:"since,omitempty"`
	Background   bool            `json:"background,omitempty"`
	Prompt       string          `json:"prompt,omitempty"`
	Switching    *core.Switching `json:"switching,omitempty"`
	Host         string          `json:"host"`
	Remote       string          `json:"remote,omitempty"`
	Project      string          `json:"project"`
	Crew         int             `json:"crew"`
	Copies       int             `json:"copies"`
	CopyPIDs     []int           `json:"copy_pids,omitempty"`
	Resume       []string        `json:"resume,omitempty"`
	// Adrift are the signs that the session, or a crew member of it, is busy going nowhere.
	Adrift []string `json:"adrift,omitempty"`
	// Last is the last line of the session's latest reply, written at LastAt.
	Last   string `json:"last,omitempty"`
	LastAt string `json:"last_at,omitempty"`
}

func sessionsCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var asJSON, local bool
	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "List every live Claude Code and Codex session, on this host and the hosts ym remote reached, with its host and project",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if local {
				e.core.Remotes = nil
			}
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			out := sessionsJSON(e.core, b)
			if asJSON {
				for _, r := range b.Remotes {
					if r.Err != nil || r.At.IsZero() {
						state := "checking"
						if r.Err != nil {
							state = "contact failed"
						}
						out = append(out, sessionJSON{Remote: r.Host, Host: r.Host, Status: state, Title: r.State()})
					}
				}
				return writeJSON(cmd.OutOrStdout(), out)
			}
			width := 6
			for _, j := range out {
				width = max(width, len(core.LoginName(b.Profiles, j.Harness, j.Profile)))
			}
			for _, j := range out {
				line := fmt.Sprintf("%-*s %-8s %-8s %-22s %s", width, core.LoginName(b.Profiles, j.Harness, j.Profile), core.Short(j.ID), j.Status, j.Host, oneLine(j.Title))
				if j.Copies > 1 {
					line += fmt.Sprintf("  [%d COPIES %v]", j.Copies, j.CopyPIDs)
				}
				if j.Prompt != "" {
					line += "  [" + j.Prompt + "]"
				}
				if j.Switching != nil {
					line += "  [" + j.Switching.String() + "]"
				}
				for _, d := range j.Adrift {
					line += "  [adrift " + d + "]"
				}
				fmt.Fprintln(cmd.OutOrStdout(), line)
			}
			for _, n := range b.Launched {
				if _, live := b.Session(n.Session); n.Switching != nil && !live {
					fmt.Fprintf(cmd.OutOrStdout(), "%-*s %-8s %-8s %-22s [%s]\n", width, core.LoginName(b.Profiles, n.Harness, n.Profile), core.Short(n.Session), n.State, "", n.Switching)
				}
			}
			for _, r := range b.Remotes {
				if r.Err != nil || r.At.IsZero() {
					fmt.Fprintf(cmd.OutOrStdout(), "host   %s %s\n", r.Host, r.State())
				}
			}
			return nil
		}),
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.Flags().BoolVar(&local, "local", false, "only this host's sessions")
	return cmd
}

func sessionsJSON(c *core.Core, b core.Board) []sessionJSON {
	out := []sessionJSON{}
	for _, s := range b.Sessions {
		j := sessionJSON{Parent: b.ParentOf(s.Ref()), ConfigRoot: s.ConfigRoot, Harness: s.Harness, Profile: s.Profile, ProfileLabel: s.ProfileLabel, Account: s.Account, Ref: s.Ref(), ID: s.ID, PID: s.PID, TTY: s.TTY, Cwd: s.Cwd, Repo: s.Repo, RepoKey: s.RepoKey, RepoID: s.RepoID, Worktree: s.Worktree,
			Branch: s.Branch, Title: s.Title, Status: s.Status.String(), WaitingFor: s.WaitingFor, Since: ts(s.Since), Background: s.Background,
			Host: s.Location(), Remote: s.Remote, Project: s.Project, Crew: len(s.Crew), Copies: len(s.Copies), Last: s.LastLine(), LastAt: ts(s.ResultAt)}
		if s.Prompt != nil {
			j.Prompt = s.Prompt.String()
		}
		j.Switching = s.Switching
		for _, cp := range s.Copies {
			j.CopyPIDs = append(j.CopyPIDs, cp.PID)
		}
		for _, d := range s.Drift {
			j.Adrift = append(j.Adrift, d.String())
		}
		for _, m := range s.Crew {
			for _, d := range m.Drift {
				j.Adrift = append(j.Adrift, m.Name+": "+d.String())
			}
		}
		if s.Handle == nil && s.Remote == "" {
			for _, t := range c.Targets(b, s.ExactRef(), s.Harness) {
				j.Resume = t.Resume
			}
		}
		out = append(out, j)
	}
	return out
}

func switchCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var to, selected, reason string
	var sc core.SwitchScope
	var relaunch, asJSON, yes, dry bool
	cmd := &cobra.Command{
		Use:   "switch [<session|goal|chief>[,...]] [--from LOGIN] [--host HOST] [--goal ID] [--profile ID] [--to claude|codex] [--relaunch]",
		Short: "Move sessions to another login or harness, keeping their conversations; several sessions, --from, --host or --goal move every match at once",
		Long: "One session: --profile ID resumes it under that login, at once when idle or exited, otherwise when it ends its turn; --to alone\n" +
			"ports it to the other harness with cs, and --relaunch also ends it and starts the port on ym's server.\n\n" +
			"Many: name sessions, goals or chiefs (comma-separated), or pick them with --from (a login id, label or account; every login of\n" +
			"that account on every host matches), --host and --goal. Each moves to --profile, or to the login with the most quota left of\n" +
			"--to's harness or its own. ym lists every move and asks y/n first; --dry-run only lists, --yes skips the question.",
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			var refs []string
			for _, a := range args {
				refs = append(refs, strings.Split(a, ",")...)
			}
			if len(refs) != 1 || sc.From != "" || sc.Host != "" || sc.Goal != "" {
				if relaunch {
					return errors.New("--relaunch moves one session at a time")
				}
				sc.Refs = refs
				return switchMany(e.core, sc, core.SwitchTarget{Harness: to, Profile: selected}, cmp.Or(reason, ownerSwitchReason), yes, dry, stdinTTY(), cmd.InOrStdin(), cmd.OutOrStdout())
			}
			if selected != "" && !relaunch {
				l, ok := e.core.Launches.(launcher)
				if !ok {
					return fmt.Errorf("launcher unavailable")
				}
				out, err := l.QueueProfileSwitchTo(refs[0], to, selected, cmp.Or(reason, ownerSwitchReason))
				if err != nil {
					return err
				}
				if asJSON {
					return writeJSON(cmd.OutOrStdout(), out)
				}
				fmt.Fprintln(cmd.OutOrStdout(), out.Message)
				return nil
			}
			if to == "" {
				return errors.New("name --profile, --to or both")
			}
			return switchSessionProfile(e.core, refs[0], to, selected, relaunch, cmd.OutOrStdout())
		}),
	}
	cmd.Flags().StringVar(&to, "to", "", "claude or codex")
	cmd.Flags().BoolVar(&relaunch, "relaunch", false, "end the session and resume the port on ym's server in the same directory")
	cmd.Flags().StringVar(&selected, "profile", "", "switch to this login and resume, at once when idle or exited, otherwise when it ends its turn")
	cmd.Flags().StringVar(&reason, "reason", "", "why, for the note the resumed session reads")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the --profile outcome as JSON")
	cmd.Flags().StringVar(&sc.From, "from", "", "every session on this login id, label or account, on every host")
	cmd.Flags().StringVar(&sc.Host, "host", "", "only sessions on this host, by any part of its name; local is this one")
	cmd.Flags().StringVar(&sc.Goal, "goal", "", "only sessions under this goal or chief")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "switch without asking")
	cmd.Flags().BoolVar(&dry, "dry-run", false, "list the moves and change nothing")
	return cmd
}

// switchMany lists where every session the scope picks would go, asks once, then moves them and says how each went.
func switchMany(c *core.Core, sc core.SwitchScope, t core.SwitchTarget, reason string, yes, dry, tty bool, in io.Reader, out io.Writer) error {
	sw, ok := c.Launches.(core.ProfileSwitcher)
	if !ok {
		return errors.New("launcher unavailable")
	}
	b, err := c.Board()
	if err != nil {
		return err
	}
	ss, err := c.SelectForSwitch(b, sc)
	if err != nil {
		return err
	}
	plan := c.PlanSwitch(b, ss, t)
	moving := 0
	for _, p := range plan {
		fmt.Fprintln(out, p)
		if p.Skip == "" {
			moving++
		}
	}
	if moving == 0 {
		return errors.New("no session to switch")
	}
	if dry {
		return nil
	}
	if !yes {
		if !tty {
			return errors.New("ym switch asks y/n on a terminal; pass --yes to switch without asking")
		}
		fmt.Fprintf(out, "switch %d sessions? y/n ", moving)
		answer, _ := bufio.NewReader(in).ReadString('\n')
		if strings.TrimSpace(strings.ToLower(answer)) != "y" {
			fmt.Fprintln(out, "not switched")
			return nil
		}
	}
	lines, failed := core.RunSwitches(sw, plan, reason)
	for _, l := range lines {
		fmt.Fprintln(out, l)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d switches failed", failed, moving)
	}
	return nil
}

func switchSession(k *core.Core, ref, to string, relaunch bool, out io.Writer) error {
	return switchSessionProfile(k, ref, to, "", relaunch, out)
}

func switchSessionProfile(k *core.Core, ref, to, selected string, relaunch bool, out io.Writer) error {
	b, err := k.Board()
	if err != nil {
		return err
	}
	s, err := sessionByPrefix(b, ref)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	if err != nil {
		r, err := k.Find(ref)
		if err != nil {
			return fmt.Errorf("no live session %q", ref)
		}
		s = r
	}
	var msg string
	if relaunch {
		msg, err = k.RelaunchWithProfile(s, to, selected)
	} else {
		msg, err = k.SwitchWithProfile(b, s, to, selected)
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(out, msg)
	return nil
}

// port rebuilds a session in the other harness with cs and returns the new session id.
func port(cwd, id, to string) (string, error) {
	code, err := csCode()
	if err != nil {
		return "", err
	}
	script, err := os.CreateTemp("", "ym-cs-*.py")
	if err != nil {
		return "", err
	}
	defer os.Remove(script.Name())
	if _, err = script.Write(code); err != nil {
		return "", errors.Join(err, script.Close())
	}
	if err = script.Close(); err != nil {
		return "", err
	}
	c := exec.Command("python3", script.Name(), "port", id, "--to", to)
	c.Dir = cwd
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("cs port %s --to %s: %w: %s", id, to, err, strings.TrimSpace(errb.String()))
	}
	f := strings.Fields(out.String())
	if len(f) == 0 {
		return "", fmt.Errorf("cs port %s printed no session id", id)
	}
	return f[len(f)-1], nil
}

func installCmd() *cobra.Command {
	var statusline bool
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install the ym skill for Claude Code, Codex and Antigravity",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			src := filepath.Join(home, ".local", "share", "yamnaya", "skills", "ym")
			if err := os.RemoveAll(src); err != nil {
				return err
			}
			if err := writeSkill(src); err != nil {
				return err
			}
			shared := filepath.Join(home, ".agents", "skills", "ym")
			for _, l := range [][2]string{
				{shared, src},
				{filepath.Join(home, ".claude", "skills", "ym"), shared},
				{filepath.Join(home, ".codex", "skills", "ym"), shared},
				{filepath.Join(home, ".gemini", "skills", "ym"), shared},
			} {
				if err := symlink(l[0], l[1]); err != nil {
					return err
				}
				fmt.Fprintf(out, "skill: %s -> %s\n", l[0], l[1])
			}
			if dir, err := stateDir(); err == nil {
				ps, err := profile.Load(dir)
				if err != nil {
					return err
				}
				for _, p := range ps {
					if p.ID == "default" {
						continue
					}
					if err := provisionProfile(p); err != nil {
						return fmt.Errorf("profile %s/%s: %w", p.Harness, p.ID, err)
					}
					fmt.Fprintf(out, "profile: %s/%s readied in %s\n", p.Harness, p.ID, p.Root)
				}
			}
			keepDefault(out)
			old := filepath.Join(home, ".config", "yamnaya", "tmux.conf")
			if err := os.Remove(old); err == nil {
				fmt.Fprintf(out, "removed %s; drop any source-file line for it from your tmux config\n", old)
			}
			if !statusline {
				return nil
			}
			self, err := os.Executable()
			if err != nil {
				return err
			}
			msg, err := wireStatusline(home, self)
			if err != nil {
				return err
			}
			fmt.Fprintln(out, msg)
			return nil
		},
	}
	cmd.Flags().BoolVar(&statusline, "statusline", false, "also make Claude Code's statusline record limits with ym")
	return cmd
}

func writeSkill(dst string) error {
	return fs.WalkDir(skill.FS, "ym", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dst, strings.TrimPrefix(path, "ym"))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := skill.FS.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// symlink points link at target, replacing a symlink but never a real file or directory.
func symlink(link, target string) error {
	if info, err := os.Lstat(link); err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("%s exists and is not a symlink", link)
		}
		if err := os.Remove(link); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	return os.Symlink(target, link)
}
