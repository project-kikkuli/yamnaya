package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
)

func itemCmd(with, withHosts func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{Use: "item", Short: "File and manage open items"}
	cmd.AddCommand(itemAddCmd(with), itemReviewCmd(with), itemEscalateCmd(withHosts), itemConsolidateCmd(withHosts), itemListCmd(withHosts), itemShowCmd(withHosts), itemInboxCmd(withHosts), itemPrepareCmd(withHosts))
	with = withHosts
	cmd.AddCommand(&cobra.Command{
		Use:   "answer <id> <text>",
		Short: "Answer an item; an idle agent gets it typed in, a busy one reads it from ym item inbox",
		Args:  cobra.MinimumNArgs(2),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			key, err := e.itemKey(b, args[0])
			if err != nil {
				return err
			}
			it, d, err := e.core.Answer(b, key, strings.Join(args[1:], " "))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s answered, %s\n", it.ID, d)
			return nil
		}),
	}, &cobra.Command{
		Use:   "go <id>",
		Short: "Answer a go item with " + core.GoAhead,
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			key, err := e.itemKey(b, args[0])
			if err != nil {
				return err
			}
			it, d, err := e.core.Go(b, key)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s answered, %s\n", it.ID, d)
			return nil
		}),
	}, &cobra.Command{
		Use:   "approve <id>",
		Short: "Approve a run item: a worker on the owner's host runs exactly its script or block, and its report answers the item; only the owner approves, never an agent session",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if _, err := e.caller(); err == nil {
				return errors.New("only the owner approves a run: press a on its board row, or run ym item approve outside any agent session")
			}
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			key, err := e.itemKey(b, args[0])
			if err != nil {
				return err
			}
			it, out, err := e.core.ApproveRun(key)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s approved, %s\n", it.ID, out)
			return nil
		}),
	}, &cobra.Command{
		Use:     "dismiss <id> <reason>",
		Aliases: []string{"reject"},
		Short:   "Dismiss an item for good; ym item reject does the same for a run, and the reason goes back to its filer",
		Args:    cobra.MinimumNArgs(2),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			key, err := e.itemKey(b, args[0])
			if err != nil {
				return err
			}
			it, d, err := e.core.Dismiss(b, key, strings.Join(args[1:], " "))
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s dismissed, %s\n", it.ID, d)
			return nil
		}),
	}, &cobra.Command{
		Use:   "reopen <id>",
		Short: "Return an item to open",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			key, err := e.itemKey(b, args[0])
			if err != nil {
				return err
			}
			it, err := e.core.Reopen(key)
			if err == nil {
				fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", it.ID, it.State)
			}
			return err
		}),
	}, itemSnoozeCmd(with), itemRankCmd(with), itemQueueCmd(with))
	return cmd
}

func itemSnoozeCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var when string
	cmd := &cobra.Command{
		Use:   "snooze <id|pull request url>",
		Short: "Snooze an open item or a pull request's row; --for 1h, tonight or tomorrow brings it back on its own",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if found := core.PRsIn(args[0]); len(found) == 1 {
				if when == "" {
					return fmt.Errorf("a pull request's row needs --for 1h, tonight or tomorrow")
				}
				return e.core.SnoozeNeed(core.Need{Review: &core.ReviewRequest{URL: found[0].URL}}, when)
			}
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			key, err := e.itemKey(b, args[0])
			if err != nil {
				return err
			}
			it, err := e.core.SnoozeFor(key, when)
			if err == nil {
				fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", it.ID, it.State)
			}
			return err
		}),
	}
	cmd.Flags().StringVar(&when, "for", "", "1h, tonight or tomorrow; omitted, until reopened")
	return cmd
}

func itemQueueCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var width int
	cmd := &cobra.Command{
		Use:   "queue",
		Short: "Print the owner's queue in order, as the board and brief page draw it",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			if b, err = e.core.WithHostRows(b); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintln(w, core.QueueHeader(b.Needs, len(b.Later)))
			for i, label := range core.RankLabels(len(b.Needs)) {
				line, side := core.RowLine(b.Needs[i], label, width, b.At)
				fmt.Fprintln(w, line+side)
			}
			for _, n := range b.Later {
				line, side := core.RowLine(n, core.LaterLabel, width, b.At)
				fmt.Fprintln(w, line+side)
			}
			return nil
		}),
	}
	cmd.Flags().IntVar(&width, "width", core.QueueWidth, "columns; at 100 or more each row adds its why, id and age")
	return cmd
}

func ownerStep(e *env, cmd *cobra.Command, ref, dir string) error {
	b, err := e.core.Board()
	if err != nil {
		return err
	}
	if b, err = e.core.WithHostRows(b); err != nil {
		return err
	}
	match := func(n core.Need) bool {
		return n.PR != nil && n.PR.URL == ref || n.Review != nil && n.Review.URL == ref
	}
	if len(core.PRsIn(ref)) != 1 {
		key, err := e.itemKey(b, ref)
		if err != nil {
			return err
		}
		match = func(n core.Need) bool { return n.Item != nil && n.Item.Key() == key }
	}
	for _, ns := range [][]core.Need{b.Needs, b.Later} {
		if i := slices.IndexFunc(ns, match); i >= 0 {
			if err := e.core.RankNeed(b, ns[i], dir); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s moved %s\n", ns[i].ID(), dir)
			return nil
		}
	}
	return fmt.Errorf("%s is not in the owner's queue", ref)
}

func itemRankCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var chief bool
	cmd := &cobra.Command{
		Use:   "rank <id|pull request url> top|up|down",
		Short: "Pin a row of the owner's queue over or under its score: top over every pin, up or down one step; a session ranks as a chief, and the owner's rank stands over a chief's",
		Args:  cobra.ExactArgs(2),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if _, err := e.caller(); err == nil {
				chief = true
			}
			if !chief && (args[1] == "up" || args[1] == "down") {
				return ownerStep(e, cmd, args[0], args[1])
			}
			if len(core.PRsIn(args[0])) == 1 {
				ok, err := e.core.Store.RankRow("pr:"+args[0], args[1], !chief)
				if err == nil && !ok {
					fmt.Fprintln(cmd.OutOrStdout(), args[0]+" keeps the owner's rank")
				}
				return err
			}
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			key, err := e.itemKey(b, args[0])
			if err != nil {
				return err
			}
			it, ok, err := e.core.Rank(key, args[1], !chief)
			if err != nil {
				return err
			}
			if !ok {
				fmt.Fprintf(cmd.OutOrStdout(), "%s keeps the owner's rank\n", it.ID)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s pin %d\n", it.ID, it.Pin)
			return nil
		}),
	}
	cmd.Flags().BoolVar(&chief, "chief", false, "rank as a chief, for a relay from another host")
	cmd.Flags().MarkHidden("chief")
	return cmd
}

func itemAddCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return itemCreateCmd(with, false)
}

func itemReviewCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return itemCreateCmd(with, true)
}

func itemCreateCmd(with func(runFunc) func(*cobra.Command, []string) error, review bool) *cobra.Command {
	var it core.Item
	var options []string
	var to string
	cmd := &cobra.Command{
		Use:   "add",
		Short: "File an item against the calling session and print its id; ym attaches the goal, its pull requests and recent activity, and refuses a decision or default bound for the owner that lacks --rec (and a decision without two --option)",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if to != "" && to != "owner" {
				return fmt.Errorf("--to must be owner; omit it for normal manager routing")
			}
			c, err := e.caller()
			if err != nil {
				return err
			}
			it.Session, it.Harness = c.Session, c.Harness
			if review {
				it.Kind = core.KindReview
				it.Evidence = append([]string{args[0]}, it.Evidence...)
			}
			for _, o := range options {
				label, effect, _ := strings.Cut(o, "=")
				it.Options = append(it.Options, core.Option{Label: strings.TrimSpace(label), Effect: strings.TrimSpace(effect)})
			}
			added, err := e.core.AddItem(it)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), added.ID)
			if added.Recipient != core.Owner {
				if _, _, remote := core.SplitRemote(added.Recipient); remote {
					fmt.Fprintf(e.nicked(cmd.ErrOrStderr()), "sent to %s, who owns the answer; it comes back through ym item inbox\n", e.core.RefName(added.Recipient))
				} else if o, err := e.core.LoadOrg(); err == nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "sent to %s, who owns the answer; it comes back through ym item inbox\n", o.Managers[added.Recipient].Label())
				}
			}
			return nil
		}),
	}
	cmd.Flags().StringVar(&it.Action, "action", "", "chat when the owner must act in the originating conversation")
	cmd.Flags().StringVar(&it.RunOn, "run-on", "", core.OwnerRef+" for a chore the owner approves with one key and ym runs on the owner's host; needs --script or --block")
	cmd.Flags().StringVar(&it.RunScript, "script", "", "with --run-on: the path, on the owner's host, of the commands to run")
	cmd.Flags().StringVar(&it.RunBlock, "block", "", "with --run-on: the commands to run, exactly as the owner approves them")
	cmd.Flags().StringVar(&to, "to", "", "owner marks an ask only the owner can settle; it still climbs through your manager and chiefs, and the top one escalates it")
	if review {
		cmd.Use, cmd.Short, cmd.Args = "review <document>", "Request the owner's review of a document link or path; keeps one durable item until answered or dismissed", cobra.ExactArgs(1)
	} else {
		cmd.Flags().StringVar(&it.Kind, "kind", "", "decision, default, chore, go, or review")
		cmd.MarkFlagRequired("kind")
	}
	cmd.Flags().StringVar(&it.Question, "question", "", "one-line question")
	cmd.Flags().StringVar(&it.Rec, "rec", "", "what you recommend")
	cmd.Flags().StringArrayVar(&options, "option", nil, "option as label=effect (repeatable)")
	cmd.Flags().StringVar(&it.Assumption, "assumption", "", "what you are assuming meanwhile")
	cmd.Flags().StringArrayVar(&it.Evidence, "evidence", nil, "a PR, CI run, commit, file or other link the call rests on (repeatable)")
	cmd.Flags().StringVar(&it.Tried, "tried", "", "what you tried before asking")
	cmd.Flags().IntVar(&it.Blocks, "blocks", 0, "how many pieces of work wait on this")
	cmd.Flags().StringVar(&it.DoLine, "do", "", "the row's words: an imperative of at most 28 characters that states the rec")
	cmd.Flags().StringVar(&it.Impact, "impact", "", "prod, clinical, agents or routine; prod and clinical rank first")
	cmd.Flags().IntVar(&it.Minutes, "minutes", 0, "minutes it takes the owner, when the kind's default is wrong")
	cmd.MarkFlagRequired("question")
	if review {
		cmd.MarkFlagRequired("rec")
	}
	return cmd
}

func itemEscalateCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var owner bool
	cmd := &cobra.Command{Use: "escalate <id>", Short: "Send an open item one step up, to the chief above its manager, or to the owner when no chief is above; keeps its id, source and history", Args: cobra.ExactArgs(1), RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
		b, err := e.core.Board()
		if err != nil {
			return err
		}
		key, err := e.itemKey(b, args[0])
		if err != nil {
			return err
		}
		escalate := e.core.Escalate
		if owner {
			escalate = e.core.EscalateToOwner
		}
		it, err := escalate(key)
		if err != nil {
			return err
		}
		to := "the owner"
		if it.Recipient != core.Owner {
			to = e.core.RefName(it.Recipient)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s escalated to %s\n", it.ID, to)
		return nil
	})}
	cmd.Flags().BoolVar(&owner, "owner", false, "straight to the owner, for the owner's own escalation")
	cmd.Flags().MarkHidden("owner")
	return cmd
}

func itemPrepareCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var p core.Prepared
	var options []string
	cmd := &cobra.Command{
		Use:   "prepare <id>",
		Short: "Add a recommendation, options, evidence or what was tried to an open ask, so the owner can decide it; an ask bound for the owner must end up with --rec and, for a decision, two --option",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			key, err := e.itemKey(b, args[0])
			if err != nil {
				return err
			}
			for _, o := range options {
				label, effect, _ := strings.Cut(o, "=")
				p.Options = append(p.Options, core.Option{Label: strings.TrimSpace(label), Effect: strings.TrimSpace(effect)})
			}
			it, err := e.core.Prepare(b, key, p)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s prepared\n", it.ID)
			if p.Do == "" && it.DoLine == "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s has no do-line, so its row shows the question cut to fit and no check mark; add --do '<imperative, at most %d characters>'\n", it.ID, core.MaxDoLine)
			}
			return nil
		}),
	}
	cmd.Flags().StringVar(&p.Rec, "rec", "", "what you recommend and why")
	cmd.Flags().StringArrayVar(&options, "option", nil, "option as label=effect (repeatable; replaces the ask's options)")
	cmd.Flags().StringArrayVar(&p.Evidence, "evidence", nil, "a PR, CI run, commit, file or other link the call rests on (repeatable)")
	cmd.Flags().StringVar(&p.Tried, "tried", "", "what was tried before asking")
	cmd.Flags().StringVar(&p.Assumption, "assumption", "", "what is assumed meanwhile")
	cmd.Flags().StringVar(&p.Do, "do", "", "the row's words: an imperative of at most 28 characters that states the rec")
	cmd.Flags().StringVar(&p.Impact, "impact", "", "prod, clinical, agents or routine")
	cmd.Flags().IntVar(&p.Minutes, "minutes", 0, "minutes it takes the owner")
	return cmd
}

func itemListCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var all, asJSON, everywhere, toMe bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List open items of the calling session's project (--all for every state, --everywhere for every project, --to-me for the asks routed to the calling manager)",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			if toMe {
				c, err := e.caller()
				if err != nil {
					return err
				}
				m, ok := b.Org.ManagerOf(e.core.Resolve(c.Session))
				if !ok {
					return fmt.Errorf("session %s is not a manager or chief", core.Short(c.Session))
				}
				mine, err := e.core.ToMe(b, m)
				if err != nil {
					return err
				}
				return printItems(e.textOut(cmd.OutOrStdout(), asJSON), mine, asJSON)
			}
			key := ""
			if !everywhere {
				if key, err = e.projectKey(b); err != nil {
					return err
				}
			}
			items, err := e.core.ItemsIn(b, key, all)
			if err != nil {
				return err
			}
			return printItems(e.textOut(cmd.OutOrStdout(), asJSON), items, asJSON)
		}),
	}
	cmd.Flags().BoolVar(&all, "all", false, "include answered, dismissed and snoozed items")
	cmd.Flags().BoolVar(&everywhere, "everywhere", false, "items of every project")
	cmd.Flags().BoolVar(&toMe, "to-me", false, "open items routed to the calling manager or chief")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func itemInboxCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "inbox",
		Short: "Print answers, dismissals and source-labeled messages for the calling session, and mark them received",
		Args:  cobra.NoArgs,
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			c, err := e.caller()
			if err != nil {
				return err
			}
			items, err := e.core.Inbox(c.Session)
			if err != nil {
				return err
			}
			asks, err := e.core.NewAsks(c.Session)
			if err != nil {
				return err
			}
			nudge, err := e.core.VibeNudge(c)
			if err != nil {
				return err
			}
			msgs, err := e.core.TakeMessages(c.Session)
			if err != nil {
				return err
			}
			if asJSON {
				out := struct {
					Messages []inboxMessageJSON `json:"messages,omitempty"`
					Items    []itemJSON         `json:"items"`
					Asks     []itemJSON         `json:"asks,omitempty"`
					Vibe     string             `json:"vibe,omitempty"`
				}{Items: []itemJSON{}, Vibe: nudge}
				for _, m := range msgs {
					out.Messages = append(out.Messages, inboxMessage(m))
				}
				for _, it := range items {
					out.Items = append(out.Items, toJSON(it))
				}
				for _, it := range asks {
					out.Asks = append(out.Asks, toJSON(it))
				}
				return writeJSON(cmd.OutOrStdout(), out)
			}
			out := e.nicked(cmd.OutOrStdout())
			for _, it := range items {
				if it.State == core.ItemAnswered {
					fmt.Fprintf(out, "re %s: %s\n", it.Spoken(), it.Answer)
				} else {
					fmt.Fprintf(out, "re %s: dismissed: %s\n", it.Spoken(), it.Reason)
				}
			}
			for _, it := range asks {
				fmt.Fprintf(out, "ask: %s: %s\n", it.Ref(), it.Question)
			}
			for _, m := range msgs {
				fmt.Fprintf(out, "msg: [%s] %s\n", m.SourceLabel(), m.Text)
			}
			changes, changesErr := e.core.ChangesDue(c.Session)
			for _, line := range changes {
				fmt.Fprintf(out, "changes: %s\n", line)
			}
			err = errors.Join(err, changesErr)
			if nudge != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "vibe: %s\n", nudge)
			}
			return err
		}),
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func itemShowCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show one item with its history",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			b, err := e.core.Board()
			if err != nil {
				return err
			}
			host, rest, remote, err := e.remoteItemRef(args[0])
			if err != nil {
				return err
			}
			var it core.Item
			if !remote || !e.reaches(host) {
				it, err = e.item(b, args[0])
				if err != nil {
					return err
				}
				host, rest = it.Host, "#"+fmt.Sprint(it.Seq)
			}
			if host != "" && e.reaches(host) {
				remoteArgs := []string{"item", "show", rest}
				if asJSON {
					remoteArgs = append(remoteArgs, "--json")
				}
				out := ""
				err = e.core.Silent(host)
				if err == nil {
					out, err = e.core.RunRemote(host, remoteArgs...)
				}
				if err == nil {
					fmt.Fprintln(cmd.OutOrStdout(), out)
					return nil
				}
				if !errors.Is(err, core.ErrUnreachable) {
					return err
				}
			}
			if it.ID == "" {
				it, err = e.item(b, args[0])
				if err != nil {
					return err
				}
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), toJSON(it))
			}
			fmt.Fprint(e.nicked(cmd.OutOrStdout()), e.core.ItemText(it))
			return nil
		}),
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

type itemJSON struct {
	Seq         int64         `json:"seq"`
	Action      string        `json:"action,omitempty"`
	ID          string        `json:"id"`
	Project     string        `json:"project"`
	Scope       string        `json:"scope"`
	Alias       string        `json:"alias,omitempty"`
	Kind        string        `json:"kind"`
	State       string        `json:"state"`
	Question    string        `json:"question"`
	Rec         string        `json:"rec"`
	Options     []core.Option `json:"options"`
	Assumption  string        `json:"assumption"`
	Evidence    []string      `json:"evidence"`
	Tried       string        `json:"tried,omitempty"`
	Dossier     *core.Dossier `json:"dossier,omitempty"`
	Missing     []string      `json:"missing,omitempty"`
	Preparer    string        `json:"preparer,omitempty"`
	Do          string        `json:"do,omitempty"`
	Impact      string        `json:"impact,omitempty"`
	Minutes     int           `json:"minutes,omitempty"`
	Pin         int           `json:"pin,omitempty"`
	SnoozeUntil string        `json:"snooze_until,omitempty"`
	Blocks      int           `json:"blocks"`
	Session     string        `json:"session"`
	Harness     string        `json:"harness"`
	Answer      string        `json:"answer,omitempty"`
	Reason      string        `json:"reason,omitempty"`
	CreatedAt   string        `json:"created_at"`
	AnsweredAt  string        `json:"answered_at,omitempty"`
	Received    bool          `json:"received"`
	Recipient   string        `json:"recipient"`
	Path        []string      `json:"path,omitempty"`
	Host        string        `json:"host,omitempty"`
	History     []core.Event  `json:"history,omitempty"`
}

func ts(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func toJSON(it core.Item) itemJSON {
	var d *core.Dossier
	if !it.Dossier.Empty() {
		d = &it.Dossier
	}
	ev := it.Evidence
	if ev == nil {
		ev = []string{}
	}
	return itemJSON{Path: it.Path, Do: it.DoLine, Impact: it.Impact, Minutes: it.Minutes, Pin: it.Pin, SnoozeUntil: ts(it.SnoozeUntil), Missing: core.Unprepared(it), Preparer: it.Preparer, Evidence: ev, Tried: it.Tried, Dossier: d, Seq: it.Seq, Recipient: it.Recipient, Host: it.Host, Action: it.Action, ID: it.ID, Project: core.ScopeName(it.Scope), Scope: it.Scope, Alias: it.Alias, Kind: it.Kind, State: it.State, Question: it.Question, Rec: it.Rec, Options: it.Options,
		Assumption: it.Assumption, Blocks: it.Blocks, Session: it.Session, Harness: it.Harness, Answer: it.Answer,
		Reason: it.Reason, CreatedAt: ts(it.CreatedAt), AnsweredAt: ts(it.AnsweredAt), Received: !it.Delivered.IsZero(), History: it.History}
}

func printItems(w io.Writer, items []core.Item, asJSON bool) error {
	if asJSON {
		out := make([]itemJSON, 0, len(items))
		for _, it := range items {
			out = append(out, toJSON(it))
		}
		return writeJSON(w, out)
	}
	scopes := map[string]bool{}
	for _, it := range items {
		scopes[it.Scope] = true
	}
	for _, it := range items {
		id := it.ID
		if len(scopes) > 1 {
			id = it.Ref()
		}
		if it.Host != "" {
			id = it.Key()
		}
		line := fmt.Sprintf("%-5s %-8s %-9s %s", id, it.Kind, it.State, it.Question)
		if it.Rec != "" {
			line += "  rec: " + it.Rec
		}
		if it.Answer != "" {
			line += "  answer: " + it.Answer
		}
		fmt.Fprintln(w, line)
	}
	return nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// item resolves an item ID within the scope of -p, else of the calling session; from outside any session, within no scope.
func (e *env) item(b core.Board, ref string) (core.Item, error) {
	if _, _, _, err := e.remoteItemRef(ref); err != nil {
		return core.Item{}, err
	}
	return e.core.FindItem(e.itemScope(b), ref)
}

// itemKey is the key core acts on: another host's ref as given, which core carries to that host, else the local item's key.
func (e *env) itemKey(b core.Board, ref string) (string, error) {
	if _, _, ok, err := e.remoteItemRef(ref); ok || err != nil {
		return ref, err
	}
	it, err := e.core.FindItem(e.itemScope(b), ref)
	return it.Key(), err
}

// remoteItemRef splits a ref naming another host's item; an @nickname no host answers to is an error.
func (e *env) remoteItemRef(ref string) (host, rest string, ok bool, err error) {
	if strings.HasPrefix(ref, e.core.SelfName()+"/") {
		return "", "", false, nil
	}
	if host, rest, ok := e.core.RemoteRef(ref); ok {
		return host, rest, true, nil
	}
	if host, _, ok := core.SplitRemote(ref); ok && strings.HasPrefix(host, "@") {
		return "", "", false, notRemote(ref, strings.TrimPrefix(host, "@"))
	}
	return "", "", false, nil
}

func (e *env) reaches(host string) bool {
	return e.core.Remotes != nil && slices.Contains(e.core.Remotes.Hosts(), host)
}

func notRemote(ref, host string) error {
	return fmt.Errorf("item %s: host %s is not a configured remote: %w", ref, host, core.ErrNotFound)
}

func (e *env) itemScope(b core.Board) string {
	if e.project != "" {
		for _, r := range b.Repos {
			if r.Key == e.project || strings.EqualFold(r.Name, e.project) {
				return r.Dir
			}
		}
		if key, err := b.ProjectKey(e.project); err == nil {
			if p, ok := b.Project(key); ok && p.RepoDir != "" {
				return p.RepoDir
			}
			return e.core.ScopeOf(b, key)
		}
		return e.project
	}
	if c, err := e.caller(); err == nil {
		return e.core.ScopeOf(b, c.Session)
	}
	return ""
}
