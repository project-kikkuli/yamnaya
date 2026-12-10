package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/harness/codex"
)

func goalCmd(with, hosts func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var repo, selected, under, host, name string
	var src core.RepoSource
	var useCodex, useAgy bool
	cmd := &cobra.Command{
		Use:   "goal [--codex] [--host HOST] [--repo NAME|PATH] [--under CHIEF] [--name NAME] <ask>",
		Short: "Hand a goal to a new manager that owns it until it is done; its agents report to it, not to you",
		Args:  goalArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if host == "" {
				var err error
				host, err = e.core.Store.LaunchTarget()
				if err != nil {
					return err
				}
			}
			under = e.core.Store.Unnicked(under)
			underOn, _, underHost := core.SplitRemote(under)
			readHosts := sync.OnceValue(func() error { return e.readRemotes(remoteWait, true) })
			if host != "" || underHost && underOn != e.core.SelfName() {
				if err := readHosts(); err != nil {
					return err
				}
			}
			var requester string
			if cl, err := e.caller(); err == nil {
				requester = cl.Session
				if under == "" {
					under = e.core.ChiefOf(cl.Session)
				}
			}
			if host != "" {
				to, err := e.core.Store.RouteHost(host)
				if errors.Is(err, core.ErrNotFound) && strings.EqualFold(strings.TrimPrefix(host, "@"), e.core.SelfName()) {
					to, err = e.core.SelfName(), nil
				}
				if err != nil {
					return err
				}
				if to != e.core.SelfName() {
					g, err := e.core.NewGoalOn(to, name, args[0], repo, harnessChoice(useCodex, useAgy), under, requester, selected)
					if err != nil {
						return err
					}
					fmt.Fprintf(cmd.OutOrStdout(), "goal for %s on %s: %s\n", repo, to, g.Evidence)
					return nil
				}
			}
			if repo != "" && core.IsRepoPath(repo) {
				if _, err := os.Stat(core.ExpandHome(repo)); err != nil {
					if err := readHosts(); err != nil {
						return err
					}
				}
			}
			dir, err := e.repoArg(repo, src)
			if err != nil {
				return err
			}
			g, m, err := e.core.NewGoalNamed(name, args[0], dir, harnessChoice(useCodex, useAgy), under, selected)
			if err != nil {
				return err
			}
			if g.Host != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "%s is on %s, so the goal runs there: %s\n", dir, g.Host, g.Evidence)
				return nil
			}
			if err := startService(); err != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "%s recorded, but ym serve did not start: %v\n", g.Shown(), err)
			}
			if m.LastError != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "%s recorded, but its manager did not start: %s\n", g.Shown(), notStarted(e.core, m))
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: its manager runs as %s\nbrief: %s (%s)\nopen: o on the board, or ym open %s\n", g.Shown(), core.Short(m.Session), e.core.BriefURL(g.Shown()), g.BriefPath, m.Session)
			return nil
		}),
	}
	cmd.Flags().StringVar(&repo, "repo", "", "repository the goal is in, by path or by any part of its name (default: the current directory's)")
	cmd.Flags().StringVar(&src.Origin, "origin", "", "clone the repository from this origin when this host has none")
	cmd.Flags().StringVar(&src.At, "clone-at", "", "where under home that clone goes (default: ~/src/<name>)")
	cmd.Flags().StringVar(&selected, "profile", "", "login profile for the manager and verifiers")
	cmd.Flags().BoolVar(&useCodex, "codex", false, "run the manager, and the goal's verifiers, on codex instead of claude")
	cmd.Flags().BoolVar(&useAgy, "agy", false, "run the manager and verifiers on Antigravity")
	cmd.MarkFlagsMutuallyExclusive("codex", "agy")
	cmd.Flags().StringVar(&under, "under", "", "chief the goal's manager reports to, or host/chief on another host (default: the calling chief, else you)")
	cmd.Flags().StringVar(&name, "name", "", "the goal's name, kebab-case, with a numeric suffix if it is in use (default: a short name made from the ask)")
	cmd.Flags().StringVar(&host, "host", "", "start the goal on this host, by name, @nickname or owner, in the repository --repo names there; one ym reaches only through relays gets it when it next syncs")
	cmd.AddCommand(goalListCmd(hosts), goalShowCmd(hosts), goalDoneCmd(with), goalVerdictCmd(with), goalArtifactCmd(with), goalSendCmd(hosts),
		goalRelaunchCmd(hosts), goalAckCmd(hosts), goalCloseCmd(hosts), goalAuthorityCmd(with), goalUpdateCmd(with), goalWakeCmd(with), goalFeedCmd(hosts), goalEventCmd(hosts),
		goalBindCmd(with), goalResumeCmd(with), goalAssignCmd(with), goalAssignmentsCmd(with), goalReportCmd(with), goalAcceptCmd(with), goalSteerCmd(hosts), goalAdoptCmd(with), goalContextCmd(hosts), goalBriefCmd(with), goalPRCmd(hosts), goalRenameCmd(hosts))
	return cmd
}

// startService is what a new goal or chief starts ym serve with.
var startService = ensureWorkService

// shown is how the goal, manager or chief with this id shows.
func (e *env) shown(id string) string {
	o, err := e.core.LoadOrg()
	if err != nil {
		return id
	}
	return o.ShownOf(id)
}

// goalArgs takes the ask as one quoted argument, so a subcommand this ym does not have is refused rather than started as a goal. A
// single word before any -- reads as a mistyped subcommand; after -- it is an ask.
func goalArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return errors.New(`a goal needs the ask in your words: ym goal "<ask>"`)
	}
	if len(args) == 1 && (cmd.ArgsLenAtDash() == 0 || strings.ContainsFunc(args[0], unicode.IsSpace)) {
		return nil
	}
	var subs []string
	for _, c := range cmd.Commands() {
		subs = append(subs, c.Name())
	}
	return fmt.Errorf(`ym goal has no subcommand %q (it has %s); to start a goal, quote the whole ask: ym goal "<ask>", or ym goal -- <ask> for a one-word ask`, args[0], strings.Join(subs, ", "))
}

// harnessFlag is the harness --codex picks, empty for the default.
func harnessFlag(useCodex bool) string {
	if useCodex {
		return codex.Name
	}
	return ""
}

func (e *env) repoArg(repo string, src core.RepoSource) (string, error) {
	if repo == "" {
		return os.Getwd()
	}
	return e.core.ResolveOrClone(repo, src)
}

type goalRow struct {
	LastActivityAt time.Time `json:"last_activity_at,omitzero"`
	ID             string    `json:"id"`
	Role           string    `json:"role"`
	Name           string    `json:"name"`
	Parent         string    `json:"parent,omitempty"`
	Goal           string    `json:"goal,omitempty"`
	Title          string    `json:"title,omitempty"`
	Ask            string    `json:"ask,omitempty"`
	State          string    `json:"state"`
	Session        string    `json:"session"`
	Brief          string    `json:"brief"`
	Artifact       string    `json:"artifact,omitempty"`
	Agents         int       `json:"agents"`
	// Finished counts the subagents that ended.
	Finished int         `json:"finished"`
	Workers  []workerRow `json:"workers,omitempty"`
	BriefURL string      `json:"brief_url"`
	// BriefVersion is 0 when no brief was recorded.
	BriefVersion int    `json:"brief_version"`
	BriefStale   bool   `json:"brief_stale"`
	Revision     int    `json:"revision"`
	Adopted      bool   `json:"adopted"`
	Host         string `json:"host,omitempty"`
	// HostState says why another host's row may be out of date: it is unreachable, or not read yet.
	HostState string `json:"host_state,omitempty"`
	Depth     int    `json:"-"`
	fresh     core.Freshness
	// ref is the name hiddenRow found the row by.
	ref string
}

type workerRow struct {
	Session  string    `json:"session"`
	Subagent string    `json:"subagent,omitempty"`
	Name     string    `json:"name"`
	State    string    `json:"state"`
	Activity string    `json:"activity,omitempty"`
	At       time.Time `json:"at"`
	Branch   string    `json:"branch,omitempty"`
	Ahead    int       `json:"ahead,omitempty"`
	PRs      []string  `json:"prs,omitempty"`
	// Slot is the shared slot the worker holds or waits for and the command it runs there.
	Slot string `json:"slot,omitempty"`
}

func treeRows(b core.Board, under string) []goalRow {
	away := map[string]string{}
	for _, r := range b.Remotes {
		if r.Err != nil || r.Stale {
			away[r.Host] = r.State()
		}
	}
	var out []goalRow
	var walk func(core.Node, int)
	walk = func(n core.Node, depth int) {
		m := n.Manager
		r := goalRow{ID: m.ID, Role: m.Role, Name: m.Shown(), Parent: m.ParentID, State: n.Standing, Session: m.Session, Brief: m.BriefPath, Artifact: m.ArtifactURL, Depth: depth,
			BriefURL: core.BriefURL(m.Shown()), BriefStale: n.Fresh.Stale(), Adopted: true, fresh: n.Fresh, Host: m.Host, HostState: away[m.Host]}
		if m.Host != "" {
			r.BriefURL = ""
		}
		for _, w := range n.Workers {
			if !w.Active() {
				r.Finished++
				continue
			}
			r.Agents++
			wr := workerRow{Session: w.Session, Name: w.Name, State: w.State, Activity: w.Activity, At: w.At, Branch: w.Branch, Ahead: w.Ahead}
			if w.Member != nil {
				wr.Subagent = w.Member.ID
			} else if u, waiting, ok := b.Machine.Use(w.Session); ok {
				wr.Slot = fmt.Sprintf("slot %d: %s, %s", u.Slot, clip(u.Claim.Line(), 60), core.Span(b.At.Sub(u.Since)))
				if waiting {
					wr.Slot = fmt.Sprintf("waits for a slot: %s, %s", clip(u.Claim.Line(), 60), core.Span(b.At.Sub(u.Since)))
				}
			}
			for _, pr := range w.PRs {
				wr.PRs = append(wr.PRs, prLabel(pr))
			}
			r.Workers = append(r.Workers, wr)
		}
		if n.Fresh.Brief != nil {
			r.BriefVersion = n.Fresh.Brief.Version
		}
		if n.Steer != nil {
			r.Revision, r.Adopted = n.Steer.Revision, n.Steer.Adopted()
		}
		if n.Goal != nil {
			r.Goal, r.Ask, r.Brief, r.Artifact = n.Goal.ID, n.Goal.Ask, n.Goal.BriefPath, n.Goal.ArtifactURL
			r.Name = n.Goal.Shown()
			r.LastActivityAt = n.Goal.LastMovedAt
		}
		out = append(out, r)
		for _, c := range n.Children {
			walk(c, depth+1)
		}
	}
	if under != "" {
		if m, err := b.Org.Lookup(under); err == nil {
			if n, ok := b.Node(m.ID); ok {
				for _, c := range n.Children {
					walk(c, 0)
				}
			}
		}
		return out
	}
	for _, n := range b.Tree {
		walk(n, 0)
	}
	return out
}

func goalListCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var under string
	var asJSON, full, archived, all bool
	cmd := &cobra.Command{
		Use:   "list [--under CHIEF] [--all] [--full] [--archived] [--json]",
		Short: "List goals, managers and chiefs as a tree, each goal under a one-line title, with their state and brief; --archived lists ended goals with how they ended",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			if archived {
				return printArchived(cmd.OutOrStdout(), b, asJSON)
			}
			if under != "" {
				m, err := b.Org.Lookup(under)
				if err != nil {
					return err
				}
				if m.Role != core.RoleChief {
					return fmt.Errorf("%s is a goal, not a chief; --under takes a chief", m.Ref())
				}
			} else if !all {
				if cl, err := e.caller(); err == nil {
					if m, ok := b.Org.ManagerOf(e.core.Resolve(cl.Session)); ok && m.Role == core.RoleChief {
						under = m.ID
					}
				}
			}
			rows := titled(treeRows(b, under), full)
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(rows)
			}
			printMachine(cmd.OutOrStdout(), b.Machine, b.At)
			if len(rows) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no goals; start one with ym goal \"<ask>\"")
			}
			for _, r := range rows {
				printGoalRow(cmd.OutOrStdout(), r)
			}
			return nil
		}),
	}
	cmd.Flags().StringVar(&under, "under", "", "only the reports below this chief (default: from a chief's session, its own reports)")
	cmd.Flags().BoolVar(&all, "all", false, "every goal, from a chief's session too")
	cmd.Flags().BoolVar(&full, "full", false, "print each goal's whole ask instead of its title")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.Flags().BoolVar(&archived, "archived", false, "list ended goals with how, why, who and when, newest first")
	return cmd
}

// titled gives each row a one-line title from its ask: the first sentence no other two goals share, since standing instructions
// open many asks. It keeps the ask itself only with full.
func titled(rows []goalRow, full bool) []goalRow {
	shared := map[string]int{}
	for _, r := range rows {
		seen := map[string]bool{}
		for _, s := range askSentences(r.Ask) {
			if !seen[s] {
				seen[s] = true
				shared[s]++
			}
		}
	}
	for i := range rows {
		sentences := askSentences(rows[i].Ask)
		for _, s := range sentences {
			if shared[s] < 3 {
				rows[i].Title = clip(s, titleMax)
				break
			}
		}
		if rows[i].Title == "" && len(sentences) > 0 {
			rows[i].Title = clip(sentences[0], titleMax)
		}
		if !full {
			rows[i].Ask = ""
		}
	}
	return rows
}

// titleMax caps a goal's title in ym goal list.
const titleMax = 80

var sentenceEnd = regexp.MustCompile(`[.!?:;]\s+|\n+`)

func askSentences(ask string) []string {
	var out []string
	for _, s := range sentenceEnd.Split(ask, -1) {
		if s = strings.TrimRight(strings.Join(strings.Fields(s), " "), ".!?:;"); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func printGoalRow(w io.Writer, r goalRow) {
	what := r.Title
	if r.Ask != "" {
		what = r.Ask
	}
	if r.Role == core.RoleChief || r.Role == core.RoleSupervisor {
		what = r.Role
	}
	id := r.Name
	indent := strings.Repeat("  ", r.Depth)
	status := []string{r.fresh.String()}
	if r.Host != "" {
		status = []string{"on " + r.Host, r.fresh.String()}
	}
	if r.HostState != "" {
		status = []string{"on " + r.Host + " (" + r.HostState + ")", r.fresh.String()}
	}
	if r.Revision > 0 && !r.Adopted {
		status = append(status, fmt.Sprintf("steer r%d not adopted", r.Revision))
	}
	if !r.LastActivityAt.IsZero() {
		status = append(status, "last activity "+r.LastActivityAt.Local().Format("Jan 2 15:04:05"))
	}
	count := fmt.Sprintf("%d agents", r.Agents)
	if r.Agents == 1 {
		count = "1 agent"
	}
	if r.Finished > 0 {
		count += fmt.Sprintf(", %d done", r.Finished)
	}
	fmt.Fprintf(w, "%s%-14s %-7s %s  %s\n%s  %s  %s\n", indent, id, r.State, count, oneLine(what), indent, strings.Join(status, ", "), r.BriefURL)
	for _, a := range r.Workers {
		name := a.Name
		if a.Subagent != "" {
			name = "sub " + name
		}
		line := fmt.Sprintf("%s    %-7s %s  %s", indent, a.State, clip(oneLine(name), 40), clip(a.Activity, 90))
		if !a.At.IsZero() {
			line += " (" + ago(a.At) + ")"
		}
		var marks []string
		if a.Ahead > 0 {
			marks = append(marks, fmt.Sprintf("%s +%d", a.Branch, a.Ahead))
		}
		marks = append(marks, a.PRs...)
		if a.Slot != "" {
			marks = append(marks, "["+a.Slot+"]")
		}
		if len(marks) > 0 {
			line += "  " + strings.Join(marks, " ")
		}
		fmt.Fprintln(w, line)
	}
}

// printMachine prints the slot summary, the slots held and waited for, and any overload, above the goal tree.
func printMachine(w io.Writer, m core.Machine, now time.Time) {
	if m.Slots.Capacity == 0 {
		return
	}
	fmt.Fprintln(w, m.Summary())
	for _, u := range m.Holders {
		fmt.Fprintf(w, "  slot %d  %s\n", u.Slot, u.Line(now))
	}
	for _, u := range m.Waiters {
		fmt.Fprintf(w, "  waiting  %s\n", u.Line(now))
	}
	if o := m.Overload(); o != "" {
		fmt.Fprintln(w, o)
	}
	fmt.Fprintln(w)
}

func prLabel(pr core.PR) string {
	label := fmt.Sprintf("#%d", pr.Number)
	if pr.Number == 0 {
		label = pr.URL
	}
	if pr.Status != nil && pr.Status.State != "" {
		label += " " + strings.ToLower(pr.Status.State)
	}
	return label
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func ago(t time.Time) string {
	d := time.Since(t).Round(time.Minute)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func goalShowCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "show <goal|manager|chief>",
		Short: "Show a goal or chief and print its brief",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			if host, rest, ok := core.SplitRemote(args[0]); ok && e.core.Remotes != nil {
				out, err := e.core.RunRemote(host, "goal", "show", rest)
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), out)
				return nil
			}
			rows := treeRows(b, "")
			if r, ok := hiddenRow(e.core, b, args[0], rows); ok {
				rows = append(rows, r)
			}
			for _, r := range rows {
				if strings.EqualFold(r.ID, args[0]) || strings.EqualFold(r.Goal, args[0]) || r.ref == args[0] || r.Name == strings.ToLower(args[0]) {
					r.Depth = 0
					printGoalRow(cmd.OutOrStdout(), r)
					if line := core.ClosedLine(b.Org.Goals[r.Goal]); line != "" {
						fmt.Fprintln(cmd.OutOrStdout(), "  "+line)
					}
					if r.Artifact != "" {
						fmt.Fprintln(cmd.OutOrStdout(), "  artifact "+r.Artifact)
					}
					if r.Goal != "" {
						if err := printVerifications(cmd.OutOrStdout(), e.core, r.Goal); err != nil {
							return err
						}
						assignments, err := e.core.Store.Assignments(r.Goal)
						if err != nil {
							return err
						}
						for _, a := range assignments {
							fmt.Fprintf(cmd.OutOrStdout(), "  assignment %s generation %d: %s, worker %s, terminal report #%d\n", a.ID, a.Generation, a.State, a.Session, a.Report)
						}
					}
					if r.Revision > 0 {
						fmt.Fprintf(cmd.OutOrStdout(), "  plan revision %d, %s; ym goal context %s prints it\n", r.Revision, map[bool]string{true: "adopted", false: "not adopted"}[r.Adopted], r.Name)
					}
					if r.fresh.Brief == nil {
						if brief, err := os.ReadFile(r.Brief); err == nil {
							fmt.Fprintf(cmd.OutOrStdout(), "\n%s", brief)
						}
					}
					briefLines(cmd.OutOrStdout(), r.fresh)
					return nil
				}
			}
			return fmt.Errorf("no goal, manager or chief %q on the board: %w", args[0], core.ErrNotFound)
		}),
	}
}

func printVerifications(w io.Writer, c *core.Core, goal string) error {
	all, err := c.Store.Verifications(goal)
	if err != nil {
		return err
	}
	for _, v := range all {
		verdict := v.Verdict
		if verdict == "" {
			verdict = "under way"
			if v.LaunchedAt.IsZero() {
				verdict = "checking facts"
			} else if v.Session != "" {
				verdict = "verifier " + core.Short(v.Session) + " checking"
			}
		}
		fmt.Fprintf(w, "  verification %d: %s (work revision %d)\n", v.Attempt, verdict, v.WorkRevision)
		for _, f := range v.Facts {
			fmt.Fprintln(w, "    fact "+f.String())
		}
		for _, f := range v.Findings {
			fmt.Fprintln(w, "    finding "+f)
		}
		if v.Verdict == "" && v.LastError != "" {
			fmt.Fprintln(w, "    last error "+v.LastError)
		}
	}
	return nil
}

func goalDoneCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var summary string
	var evidence []string
	cmd := &cobra.Command{
		Use:   "done --summary <line> [--evidence <line>]...",
		Short: "Hand the calling manager's goal to verification; the owner sees it done once a fresh verifier passes it",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			c, err := e.caller()
			if err != nil {
				return err
			}
			g, v, err := e.core.FinishGoal(c.Session, summary, evidence)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s verifying (attempt %d): ym checks its pull requests, then a fresh verifier session checks the work; its findings come back here\n", g.Shown(), v.Attempt)
			return nil
		}),
	}
	cmd.Flags().StringVar(&summary, "summary", "", "one line on what was done")
	cmd.Flags().StringArrayVar(&evidence, "evidence", nil, "a line of proof the verifier should check, such as a pull request URL or a commit on main; repeatable")
	cmd.MarkFlagRequired("summary")
	return cmd
}

func goalVerdictCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var pass, fail bool
	var findings []string
	cmd := &cobra.Command{
		Use:   "verdict [<goal>] --pass|--fail [--finding <line>]...",
		Short: "Record a verifier session's verdict on the goal it was launched to check",
		Args:  cobra.MaximumNArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if pass == fail {
				return errors.New("pass exactly one of --pass or --fail")
			}
			if e.session != "" {
				return errors.New("a verdict comes only from the verifier session itself; run ym goal verdict inside it, without --session")
			}
			c, err := e.core.Calling(os.Getpid(), os.Getenv)
			if err != nil {
				return err
			}
			verdict := core.VerdictPass
			if fail {
				verdict = core.VerdictFail
			}
			goal := ""
			if len(args) == 1 {
				goal = args[0]
			}
			v, err := e.core.RecordVerdict(c.Session, goal, verdict, findings)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s attempt %d: %s recorded; ym ends this session now\n", e.shown(v.Goal), v.Attempt, verdict)
			return nil
		}),
	}
	cmd.Flags().BoolVar(&pass, "pass", false, "the goal is done as the owner asked")
	cmd.Flags().BoolVar(&fail, "fail", false, "the goal is not done; name each gap with --finding")
	cmd.Flags().StringArrayVar(&findings, "finding", nil, "one concrete, checkable line; repeatable")
	return cmd
}

func goalArtifactCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "artifact <url>",
		Short: "Register the richer brief the calling manager or chief publishes; V on the board opens it",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			c, err := e.caller()
			if err != nil {
				return err
			}
			return e.core.SetArtifact(c.Session, args[0])
		}),
	}
}

func goalSendCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var subtree, relayed bool
	cmd := &cobra.Command{
		Use:   "send [--subtree] <id>[,<id>...] <message>",
		Short: "Send managers or chiefs a message; --subtree also reaches everyone below a chief",
		Args:  cobra.MinimumNArgs(2),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			_, callErr := e.core.Calling(os.Getpid(), os.Getenv)
			owner := errors.Is(callErr, core.ErrNotFound) && !relayed
			said, err := e.core.Steer(b, strings.Split(args[0], ","), subtree, owner, strings.Join(args[1:], " "))
			for _, line := range said {
				fmt.Fprintln(cmd.OutOrStdout(), line)
			}
			return err
		}),
	}
	cmd.Flags().BoolVar(&subtree, "subtree", false, "also send to every manager and chief below each chief named")
	cmd.Flags().BoolVar(&relayed, "relayed", false, "the message comes from a chief on another host, not the owner")
	cmd.Flags().MarkHidden("relayed")
	return cmd
}

func goalRelaunchCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "relaunch <goal|manager|chief>",
		Short: "End a manager's or chief's session and start a fresh one from its prompt and brief",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			m, err := e.core.ReplaceManager(b, args[0])
			if err != nil && m.LastError != "" {
				return errors.New(notStarted(e.core, m))
			}
			if err != nil {
				return err
			}
			if m.Host != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "%s relaunched on %s\n", m.Shown(), m.Host)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s relaunched as %s\n", m.Shown(), core.Short(m.Session))
			return nil
		}),
	}
}

func goalRenameCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "rename <goal|chief> <name>",
		Short: "Rename a goal or chief, as N does on the board; its old name and id stop showing but its id still names it",
		Args:  cobra.ExactArgs(2),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			old, err := e.core.Rename(args[0], args[1])
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s is now %s\n", old, args[1])
			return nil
		}),
	}
}

func goalCloseCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var order core.CloseOrder
	var by string
	cmd := &cobra.Command{
		Use:   "close <goal> --as finished|superseded|abandoned --why TEXT [--override-verifier]",
		Short: "(chief above the goal, or the owner) End a goal with a recorded reason, as d does on the board; ym revive reopens it",
		Long: "Ends the goal's manager, agents and verifier as ym kill does, keeping their unpushed and uncommitted work for ym revive, and\n" +
			"dismisses its open items with the reason. Pull requests are left as they are, and open ones are listed. A live goal becomes\n" +
			"dropped; a done or killed one keeps its state and clears from the tree. --as finished needs a verifier pass at the goal's\n" +
			"current work, or --override-verifier, recorded as finished-override with no pass or done written.",
		Args: cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if e.session != "" {
				return errors.New("a close comes only from the chief itself or the owner; run ym goal close there, without --session")
			}
			session := ""
			c, err := e.core.Calling(os.Getpid(), os.Getenv)
			if err == nil {
				session = c.Session
			} else if !errors.Is(err, core.ErrNotFound) {
				return err
			}
			if order.Author, err = e.core.CloseAuthor(session, by); err != nil {
				return err
			}
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			order.Ref = args[0]
			closed, err := e.core.CloseGoal(b, order)
			if err != nil {
				return err
			}
			if closed.Pending != "" {
				host, _, _ := core.SplitRemote(closed.Pending)
				fmt.Fprintf(cmd.OutOrStdout(), "the close of %s lands once %s confirms you are above it; you hear if not\n", closed.Goal, host)
				return nil
			}
			if line := closed.String(); line != "" {
				fmt.Fprintln(cmd.OutOrStdout(), line)
			}
			return nil
		}),
	}
	cmd.Flags().StringVar(&order.As, "as", "", "how it ended: finished, superseded or abandoned")
	cmd.Flags().StringVar(&order.Why, "why", "", "the reason, in words")
	cmd.Flags().BoolVar(&order.Override, "override-verifier", false, "with --as finished, close without a verifier pass at its current work")
	cmd.Flags().StringVar(&by, "by", "", "the chief on another host that closes, as host/id")
	cmd.Flags().StringVar(&order.AuthorName, "by-name", "", "how that chief shows")
	cmd.Flags().MarkHidden("by-name")
	cmd.Flags().MarkHidden("by")
	cmd.MarkFlagRequired("as")
	cmd.MarkFlagRequired("why")
	return cmd
}

// printArchived prints every ended goal, newest first.
func printArchived(w io.Writer, b core.Board, asJSON bool) error {
	goals := b.ArchivedGoals()
	if asJSON {
		return json.NewEncoder(w).Encode(goals)
	}
	if len(goals) == 0 {
		fmt.Fprintln(w, "no ended goals")
		return nil
	}
	for _, a := range goals {
		id := a.Name
		if a.Host != "" {
			id = a.Host + "/" + a.Name
		}
		who := a.Actor
		if who == "" {
			who = "-"
		}
		fmt.Fprintf(w, "%-28s %-18s %-16s %s ago  %s\n", id, a.Disposition, who, core.Span(b.At.Sub(a.At)), oneLine(a.Ask))
		if a.Reason != "" {
			fmt.Fprintf(w, "  why: %s\n", oneLine(a.Reason))
		}
	}
	return nil
}

// hiddenRow is the row ref names when the goal tree does not show it: a goal that ended and left it, or a retired manager or chief.
func hiddenRow(c *core.Core, b core.Board, ref string, rows []goalRow) (goalRow, bool) {
	for _, r := range rows {
		if strings.EqualFold(r.ID, ref) || strings.EqualFold(r.Goal, ref) {
			return goalRow{}, false
		}
	}
	m, err := c.OrgManager(ref)
	if err != nil {
		return goalRow{}, false
	}
	r := goalRow{ID: m.ID, Role: m.Role, Name: m.Name, Parent: m.ParentID, State: "retired", Session: m.Session, Brief: m.BriefPath, Artifact: m.ArtifactURL, BriefURL: core.BriefURL(m.ID), Adopted: true, ref: ref}
	if briefs, err := c.Store.Briefs(m.ID); err == nil && len(briefs) > 0 {
		r.fresh.Brief = &briefs[len(briefs)-1]
		r.BriefVersion = r.fresh.Brief.Version
	}
	if g, ok := b.Org.Goals[m.GoalID]; ok {
		r.Goal, r.Ask, r.State = g.ID, g.Ask, g.State
		r.Brief, r.Artifact = g.BriefPath, g.ArtifactURL
	}
	return r, true
}

func goalAckCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "ack <goal>",
		Short: "Clear a stuck goal from your queue, or a done goal from the goal tree, as x does on the board",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if err := e.core.AckGoal(args[0]); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), args[0]+" cleared")
			return nil
		}),
	}
}

func goalAuthorityCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var merge, noMerge bool
	cmd := &cobra.Command{
		Use:   "authority [<repo> --merge|--no-merge]",
		Short: "Show, or set, the repositories whose managers may merge their own pull requests",
		Args:  cobra.MaximumNArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				if merge == noMerge {
					return errors.New("pass --merge or --no-merge")
				}
				if err := e.core.Store.SetAuthority(args[0], merge); err != nil {
					return err
				}
			}
			all, err := e.core.Store.Authority()
			if err != nil {
				return err
			}
			repos := make([]string, 0, len(all))
			for r := range all {
				repos = append(repos, r)
			}
			sort.Strings(repos)
			for _, r := range repos {
				can := "may not merge"
				if all[r] {
					can = "may merge"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%-20s managers %s\n", r, can)
			}
			return nil
		}),
	}
	cmd.Flags().BoolVar(&merge, "merge", false, "let managers merge their own pull requests in the repository")
	cmd.Flags().BoolVar(&noMerge, "no-merge", false, "send the repository's merge-ready pull requests to the owner")
	return cmd
}

func chiefCmd(with, hosts func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var repo, remit, over, selected, host string
	var src core.RepoSource
	var useCodex, useAgy bool
	cmd := &cobra.Command{
		Use:   "chief [--codex] [--repo R] [--remit TEXT] [--over ID,ID] <name>",
		Short: "Start a chief that oversees managers and other chiefs, reads their briefs and steers them",
		Args:  cobra.MinimumNArgs(1),
		RunE: hosts(func(e *env, cmd *cobra.Command, args []string) error {
			var err error
			if host == "" {
				host, err = e.core.Store.LaunchTarget()
				if err != nil {
					return err
				}
			}
			if host != "" && host != e.core.SelfName() {
				if host, err = e.core.Store.RouteHost(host); err != nil {
					return err
				}
			}
			if to := host; to != "" && to != e.core.SelfName() {
				var children []string
				if over != "" {
					children = strings.Split(over, ",")
				}
				out, err := e.core.NewChiefOn(to, strings.Join(args, " "), remit, repo, harnessChoice(useCodex, useAgy), selected, children)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "chief on %s: %s\n", to, out)
				return nil
			}
			dir := ""
			if repo != "" {
				var err error
				dir, err = e.repoArg(repo, src)
				if err != nil {
					return err
				}
			}
			var children []string
			if over != "" {
				children = strings.Split(over, ",")
			}
			m, err := e.core.NewChief(strings.Join(args, " "), remit, dir, harnessChoice(useCodex, useAgy), children, selected)
			if err != nil {
				return err
			}
			if m.Host != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "%s is on %s, so the chief runs there\n", dir, m.Host)
				return nil
			}
			if err := startService(); err != nil {
				fmt.Fprintf(cmd.OutOrStdout(), "chief %s recorded, but ym serve did not start: %v\n", m.Shown(), err)
			}
			if m.LastError != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "chief %s recorded, but it did not start: %s\n", m.Shown(), notStarted(e.core, m))
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "chief %s runs as %s\nbrief: %s (%s)\n", m.Shown(), core.Short(m.Session), e.core.BriefURL(m.Shown()), m.BriefPath)
			return nil
		}),
	}
	cmd.Flags().StringVar(&host, "host", "", "host to launch on, owner for the host the owner sits at (default: the board's selected host)")
	cmd.Flags().StringVar(&repo, "repo", "", "optional repository the chief can access; its session runs in a coordination workspace")
	cmd.Flags().StringVar(&src.Origin, "origin", "", "clone the repository from this origin when this host has none")
	cmd.Flags().StringVar(&src.At, "clone-at", "", "where under home that clone goes (default: ~/src/<name>)")
	cmd.Flags().StringVar(&remit, "remit", "", "what the chief oversees, in your words")
	cmd.Flags().StringVar(&over, "over", "", "managers, goals or chiefs it starts over, comma separated")
	cmd.Flags().StringVar(&selected, "profile", "", "login profile for the chief")
	cmd.Flags().BoolVar(&useCodex, "codex", false, "run the chief on codex instead of claude")
	cmd.Flags().BoolVar(&useAgy, "agy", false, "run the chief on Antigravity")
	cmd.MarkFlagsMutuallyExclusive("codex", "agy")
	cmd.AddCommand(&cobra.Command{
		Use:   "attach <child> <chief>",
		Short: "Put a manager or chief under a chief; either may run on another host, named host/id",
		Args:  cobra.ExactArgs(2),
		RunE: hosts(func(e *env, cmd *cobra.Command, args []string) error {
			return e.core.Attach(args[0], args[1])
		}),
	}, &cobra.Command{
		Use:   "detach <child>",
		Short: "Make a manager or chief report to you again",
		Args:  cobra.ExactArgs(1),
		RunE: hosts(func(e *env, cmd *cobra.Command, args []string) error {
			return e.core.Attach(args[0], "")
		}),
	})
	return cmd
}

func goalUpdateCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "update <line>",
		Short: "Tell the owner and your chiefs, in one line, where the calling manager's goal stands",
		Args:  cobra.MinimumNArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			c, err := e.caller()
			if err != nil {
				return err
			}
			ev, err := e.core.UpdateGoal(c.Session, strings.Join(args, " "))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s updated\n", e.shown(ev.Goal))
			return nil
		}),
	}
}

func goalWakeCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "wake <when> <why>",
		Short: "Have ym wake the calling manager or chief at a time: 30m, 2h, 15:04 or RFC 3339",
		Args:  cobra.MinimumNArgs(2),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			c, err := e.caller()
			if err != nil {
				return err
			}
			due, err := core.ParseWhen(args[0], time.Now())
			if err != nil {
				return err
			}
			t, err := e.core.SetWake(c.Session, due, strings.Join(args[1:], " "))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "ym wakes %s at %s\n", e.shown(t.Manager), t.Due.Local().Format(time.DateTime))
			return nil
		}),
	}
}

func goalFeedCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var keep bool
	cmd := &cobra.Command{
		Use:   "feed <goal|manager>",
		Short: "Print everything that happened on a goal, oldest first, and mark it read",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if host, rest, ok := core.SplitRemote(args[0]); ok && e.core.Remotes != nil {
				remote := []string{"goal", "feed", rest}
				if keep {
					remote = append(remote, "--keep-unread")
				}
				out, err := e.core.RunRemote(host, remote...)
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), out)
				return nil
			}
			g, err := e.core.GoalByRef(args[0])
			if err != nil {
				return err
			}
			events, err := e.core.Store.GoalEvents(g.ID)
			if err != nil {
				return err
			}
			if len(events) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), g.Shown()+": nothing yet")
			}
			out := e.nicked(cmd.OutOrStdout())
			for _, ev := range events {
				mark := " "
				if ev.OwnerNews() && ev.Seen.IsZero() {
					mark = "*"
				}
				fmt.Fprintf(out, "%s %s  %-14s %s\n", mark, ev.Created.Local().Format(time.DateTime), ev.Kind, ev.Payload)
			}
			if keep {
				return nil
			}
			return e.core.Looked(g.ID)
		}),
	}
	cmd.Flags().BoolVar(&keep, "keep-unread", false, "leave the news unread")
	return cmd
}

func goalEventCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "event <n>...",
		Short: "Print goal events whole, by the numbers a wake shows (#<n>, or #<host>/<n> for another host's)",
		Args:  cobra.MinimumNArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			for _, arg := range args {
				arg = strings.TrimPrefix(arg, "#")
				if host, rest, ok := core.SplitRemote(arg); ok && e.core.Remotes != nil {
					out, err := e.core.RunRemote(host, "goal", "event", rest)
					if err != nil {
						return err
					}
					fmt.Fprintln(cmd.OutOrStdout(), out)
					continue
				}
				seq, err := strconv.ParseInt(arg, 10, 64)
				if err != nil {
					return fmt.Errorf("%q is not an event number", arg)
				}
				ev, err := e.core.Store.GoalEvent(seq)
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "#%d %s %s %s\n%s\n", ev.Seq, e.shown(ev.Goal), ev.Created.Local().Format(time.DateTime), ev.Kind, ev.Payload)
			}
			return nil
		}),
	}
}

func goalPRCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{Use: "pr", Short: "Manage the pull requests tied to a goal"}
	var why string
	drop := &cobra.Command{
		Use:   "drop <goal> <pr-url> --why <line>",
		Short: "Untie a pull request from a goal for good, so its verification never waits on it; the goal's manager or the owner may",
		Args:  cobra.ExactArgs(2),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if host, rest, ok := core.SplitRemote(args[0]); ok && e.core.Remotes != nil {
				out, err := e.core.RunRemote(host, "goal", "pr", "drop", rest, args[1], "--why", why)
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), out)
				return nil
			}
			session := ""
			if c, err := e.caller(); err == nil {
				session = c.Session
			} else if e.session != "" || !errors.Is(err, core.ErrNotFound) {
				return err
			}
			ev, tied, err := e.core.DropGoalPR(session, args[0], args[1], why)
			if err != nil {
				return err
			}
			if !tied {
				fmt.Fprintf(cmd.OutOrStdout(), "%s did not have %s; ym never ties it to the goal now\n", e.shown(ev.Goal), args[1])
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "dropped %s from %s; run ym goal done again to re-verify\n", args[1], e.shown(ev.Goal))
			return nil
		}),
	}
	drop.Flags().StringVar(&why, "why", "", "one line on why the pull request is not the goal's")
	drop.MarkFlagRequired("why")
	cmd.AddCommand(drop)
	return cmd
}

func digestCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "digest",
		Short: "Print the changes that have not reached the calling chief or manager, one line per goal; a chief's are marked read",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			c, err := e.caller()
			if err != nil {
				return err
			}
			lines, err := e.core.Digest(c.Session)
			if err != nil {
				return err
			}
			if len(lines) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "no changes")
			}
			out := e.nicked(cmd.OutOrStdout())
			for _, line := range lines {
				fmt.Fprintln(out, line)
			}
			return nil
		}),
	}
}

// notStarted says why m did not start and, when it waits in the launch queue, its place in line.
func notStarted(c *core.Core, m core.Manager) string {
	place, queued, err := c.ManagerLaunchPlace(m.ID)
	if err != nil {
		return m.LastError + "; reading the launch queue failed: " + err.Error()
	}
	if place == 0 {
		return m.LastError
	}
	return fmt.Sprintf("%s; it is queued, %d of %d in ym launch list, and ym serve starts it in its turn", m.LastError, place, queued)
}

func harnessChoice(useCodex, useAgy bool) string {
	if useAgy {
		return "agy"
	}
	return harnessFlag(useCodex)
}
