package core

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// runSource prefixes the launch source of a worker an owner's approval started; the item's key follows it.
const runSource = "run:"

var (
	ownerRunAsk  = regexp.MustCompile(`(?i)\b(run|execute|paste|apply|invoke)\b.*\b(on|from|in) (your|the owner'?s?|rajat'?s?) (own |local )?(laptop|mac|machine|host|computer|terminal|workstation)\b|\bon the owner'?s? host\b|\bon your (laptop|mac)\b`)
	browserLogin = regexp.MustCompile(`(?i)\b(log ?in|sign ?in|browser|sso|2fa|mfa|password|oauth)\b`)
)

// checkRun refuses a run whose payload is missing or ambiguous.
func checkRun(it Item) error {
	payload := strings.TrimSpace(it.RunScript) != "" || strings.TrimSpace(it.RunBlock) != ""
	switch {
	case it.RunOn == "" && payload:
		return errors.New("--script and --block need --run-on " + OwnerRef)
	case it.RunOn == "":
		return nil
	case it.RunOn != OwnerRef:
		return fmt.Errorf("--run-on must be %s", OwnerRef)
	case it.Kind != KindChore:
		return errors.New("a run on the owner's host is a chore: file it with --kind chore")
	case (strings.TrimSpace(it.RunScript) == "") == (strings.TrimSpace(it.RunBlock) == ""):
		return errors.New("a run on the owner's host carries exactly one of --script <path on the owner's host> or --block '<commands>'")
	}
	return nil
}

// checkOwnerRunChore refuses a plain chore that asks the owner to run something on their own host: it must carry what to run.
func checkOwnerRunChore(it Item) error {
	if it.Kind != KindChore || it.RunOn != "" || it.Action != "" {
		return nil
	}
	text := strings.Join([]string{it.Question, it.DoLine, it.Rec}, " ")
	if !ownerRunAsk.MatchString(text) || browserLogin.MatchString(text) {
		return nil
	}
	return Final(fmt.Errorf("%w: this chore asks the owner to run something on their own host; refile it with --run-on %s and --script <path on the owner's host> or --block '<commands>', so the owner approves it with one key and ym runs exactly that there. A login in the owner's own browser stays a plain chore", ErrNotReady, OwnerRef))
}

// RunPayload is what a run item runs, as the owner reads it before approving.
func (it Item) RunPayload() string {
	if it.RunScript != "" {
		return "the script " + it.RunScript
	}
	return it.RunBlock
}

// Runnable reports a run item still waiting for the owner's approval.
func (it Item) Runnable() bool {
	return it.RunOn != "" && it.State == ItemOpen && it.Approved.IsZero()
}

// ApproveRun is the owner's approval of a run item: a worker on the owner's host runs exactly its payload, and the worker's report
// answers the item to the agent that filed it.
func (c *Core) ApproveRun(id string) (Item, string, error) {
	if it, _, ok, err := c.remoteItem(id, "approve"); ok {
		return it, "approved on " + it.Host, err
	}
	it, err := c.Store.Item(id)
	if err != nil {
		return it, "", err
	}
	if it.RunOn == "" {
		return it, "", Final(fmt.Errorf("%s carries nothing to run; answer it instead", it.ID))
	}
	if it.State != ItemOpen {
		return it, "", Final(fmt.Errorf("%s is %s; only an open run is approved", it.ID, it.State))
	}
	host, err := c.Store.RouteHost(OwnerRef)
	if err != nil {
		return it, "", err
	}
	ref := it.Key()
	if host != c.SelfName() {
		ref = RemoteKey(c.SelfName(), ref)
	}
	repo := strings.TrimSuffix(strings.TrimSuffix(it.Scope, "/"), "/.git")
	if host == c.SelfName() {
		if repo, err = c.ResolveRepo(repo); err != nil {
			return it, "", err
		}
	}
	out, err := c.StartNew(NewLaunch{Host: host, Parent: c.Resolve(it.Session), Repo: repo, Harness: "claude", Prompt: runPrompt(it, ref),
		Source: runSource + it.Key(), Slug: "run-" + strings.ToLower(it.ID)})
	if err != nil {
		return it, "", err
	}
	if err := c.Store.approveRun(it, "approved by the owner; running on "+host); err != nil {
		return it, out, err
	}
	it, err = c.Store.Item(it.Key())
	return it, "running on " + host + ": " + strings.TrimSpace(out), err
}

func runPrompt(it Item, ref string) string {
	what := "Run exactly this block, as written, on this host:\n\n" + it.RunBlock + "\n"
	if it.RunScript != "" {
		what = "Run exactly the commands in " + it.RunScript + " on this host, as written there. Read the file first; if it does not exist here, run nothing.\n"
	}
	return fmt.Sprintf("The owner approved item %s (%s) to run on this host, the host the owner sits at. %s\n"+
		"Change, add, retry or skip nothing. If a command fails, stop there. Do no other work.\n"+
		"Your terminal report is the item's answer to the agent that filed it: give each command's exit status and the output that matters. "+
		"If ym gave you no assignment, answer with ym item answer %s '<that outcome>' instead.", ref, it.Question, what, ref)
}

func (s *Store) approveRun(it Item, text string) error {
	defer s.invalidate()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE ym_items SET approved_at = coalesce(approved_at, ?) WHERE seq = ?`, time.Now().UTC().Format(time.RFC3339Nano), it.Seq); err != nil {
		return err
	}
	if err := addEvent(tx, it.Key(), it.State, it.State, text); err != nil {
		return err
	}
	return tx.Commit()
}

// answerRun answers the run item a worker's report settles, so the outcome reaches the agent that filed it.
func (c *Core) answerRun(source, summary string) error {
	key, ok := strings.CutPrefix(source, runSource)
	if !ok {
		return nil
	}
	it, err := c.Store.Item(key)
	if err != nil || it.State != ItemOpen || it.RunOn == "" {
		return err
	}
	_, err = c.Store.Transition(key, ItemAnswered, "ran on the owner's host: "+summary)
	return err
}
