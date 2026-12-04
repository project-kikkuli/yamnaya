package launch

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Idle is how long a worktree goes untouched before gc removes it.
const Idle = 3 * 24 * time.Hour

// Why gc leaves a worktree in place.
const (
	KeepDirty   = "dirty"
	KeepLocal   = "local-only commits"
	KeepActive  = "active"
	KeepInUse   = "in use"
	KeepLocked  = "locked"
	KeepFailing = "unreadable"
	KeepIgnored = "ignored files"
	KeepEnough  = "enough free"
	KeepNested  = "nested repository"
	KeepRecord  = "session not landed"
	KeepModules = "submodules"
	KeepGoal    = "goal reference"
	KeepFetch   = "fetch failed"
)

// Policy is how hard a gc reaps: Idle replaces the default idle time, Enough keeps a worktree whose filesystem has enough
// free, and Fresh reads what is in use again just before a removal, keeping the worktree when it cannot.
type Policy struct {
	Idle   time.Duration
	Enough func(path string) bool
	Fresh  func() ([]string, error)
	// Recorded are worktrees of sessions ym means to resume though none has a pane, as after a restart: never reaped, may be stripped.
	Recorded []string
	// Held, when set, reads the paths live processes hold in place of their working directories alone.
	Held func() ([]string, error)
	// Strict fetches every remote first and keeps any worktree with a commit on none of them, a merged pull request no excuse.
	Strict bool
	// Referenced reports whether a goal names a worktree, which keeps it.
	Referenced func(path string) bool
	// Sessions reads the paths of live sessions afresh; under Strict one at, above, below or nesting a worktree keeps it.
	Sessions func() ([]string, error)
}

// Sweep is what gc decided about one linked worktree: Keep is empty when it removes it.
type Sweep struct {
	Path   string
	Branch string
	Keep   string
	Why    string
	Size   int64
	// Head is the commit the worktree had checked out when gc decided.
	Head string
	// PR is the merged pull request that squashed the worktree's local-only commits, or 0.
	PR int
	// Idle is how long the worktree went untouched and User a cwd inside it, whatever gc decided.
	Idle time.Duration
	User string
	// Forced says it has submodules, all proven to lose nothing, so git needs --force to remove it.
	Forced bool
}

// Pinned says gc keeps it for what it holds beyond its commits, which only someone looking inside can settle.
func (s Sweep) Pinned() bool {
	return s.Keep == KeepIgnored || s.Keep == KeepNested || s.Keep == KeepModules
}

// Swept is one repository's gc: its worktrees, the branches it deleted, and what failed.
type Swept struct {
	Root     string
	Trees    []Sweep
	Branches []Dropped
	Errors   []string
}

// Dropped is a branch gc deleted, the commit it pointed at and why.
type Dropped struct {
	Name, Head, Why string
}

// Owned limits gc to the worktrees at Paths and the branches named in Branches; a nil *Owned limits nothing.
type Owned struct {
	Paths, Branches map[string]bool
}

func (o *Owned) tree(path string) bool { return o == nil || o.Paths[path] }

func (o *Owned) branch(name string) bool { return o == nil || o.Branches[name] }

// Keep says why gc leaves a worktree, or "" when removing it loses nothing and nobody works in it.
func Keep(dirty bool, local int, idle, limit time.Duration, user string) (string, string) {
	switch {
	case dirty:
		return KeepDirty, "has uncommitted or untracked changes"
	case local > 0:
		return KeepLocal, fmt.Sprintf("%d commits on no remote", local)
	case idle < limit:
		return KeepActive, "touched " + idle.Round(time.Hour).String() + " ago"
	case user != "":
		return KeepInUse, "a process works in " + user
	}
	return "", ""
}

// look runs a read-only git command that neither rewrites the index nor starts an fsmonitor daemon, so gc leaves no trace.
func look(dir string, args ...string) (string, error) {
	return git(dir, append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false"}, args...)...)
}

type linked struct {
	path, branch string
	locked, main bool
}

// worktrees lists the worktrees git knows for the repository at root, its main checkout first.
func worktrees(root string) ([]linked, error) {
	out, err := look(root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var all []linked
	for i, block := range strings.Split(out, "\n\n") {
		var w linked
		for _, line := range strings.Split(block, "\n") {
			key, val, _ := strings.Cut(line, " ")
			switch key {
			case "worktree":
				w.path = val
			case "branch":
				w.branch = strings.TrimPrefix(val, "refs/heads/")
			case "locked", "prunable":
				w.locked = true
			case "bare":
				w.main = true
			}
		}
		w.main = w.main || i == 0
		if w.path != "" {
			all = append(all, w)
		}
	}
	return all, nil
}

// Base is the remote default branch merges are judged against: origin/HEAD, else origin/main or origin/master, else "".
func Base(root string) string {
	if ref, err := git(root, "rev-parse", "--abbrev-ref", "origin/HEAD"); err == nil && ref != "origin/HEAD" {
		return ref
	}
	for _, ref := range []string{"origin/main", "origin/master"} {
		if _, err := git(root, "rev-parse", "--verify", "--quiet", ref); err == nil {
			return ref
		}
	}
	return ""
}

// touched is the newest change to the worktree's directory, its HEAD or its newest reflog entry. The index and the
// reflog file's own mtime are left out because any git status rewrites the one and git gc's reflog expiry the other.
func touched(path string) time.Time {
	var newest time.Time
	see := func(t time.Time) {
		if t.After(newest) {
			newest = t
		}
	}
	stat := func(p string) {
		if fi, err := os.Stat(p); err == nil {
			see(fi.ModTime())
		}
	}
	stat(path)
	if b, err := os.ReadFile(filepath.Join(path, ".git")); err == nil {
		if admin, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: "); ok {
			stat(filepath.Join(admin, "HEAD"))
			see(lastEntry(filepath.Join(admin, "logs", "HEAD")))
		}
	}
	return newest
}

// lastEntry is when the reflog at path last recorded a move: each line is "old new who <unix> <zone>\tmessage".
func lastEntry(path string) time.Time {
	b, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	who, _, _ := strings.Cut(lines[len(lines)-1], "\t")
	f := strings.Fields(who)
	if len(f) < 2 {
		return time.Time{}
	}
	sec, err := strconv.ParseInt(f[len(f)-2], 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

// Size is the bytes of every file under path, not following links.
func Size(path string) int64 {
	var n int64
	filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// Inside is the first of cwds at or under path, or "".
func Inside(path string, cwds []string) string {
	for _, c := range cwds {
		if c == path || strings.HasPrefix(c, path+string(filepath.Separator)) {
			return c
		}
	}
	return ""
}

// GC removes the linked worktrees of the repository at root that are clean, have every commit on a remote or in a
// merged pull request, went untouched for Idle, hold no cwd in cwds and nothing ignored off the regenerable allowlist, then deletes local branches merged into Base or
// squashed by a merged pull request that no worktree has checked out. With dry it only decides; with sizes it measures
// every worktree it removes or keeps for dirt or local commits, and it always measures one it keeps for what it holds. A non-nil own leaves every other worktree and branch alone.
func GC(root string, now time.Time, cwds []string, q *Squash, own *Owned, dry, sizes bool) (Swept, error) {
	return GCWith(root, now, cwds, q, own, dry, sizes, Policy{Idle: Idle})
}

// GCWith is GC under policy p.
func GCWith(root string, now time.Time, cwds []string, q *Squash, own *Owned, dry, sizes bool, p Policy) (Swept, error) {
	s := Swept{Root: root}
	all, err := worktrees(root)
	if err != nil {
		return s, err
	}
	var fetchErr error
	if p.Strict {
		q = nil
		if len(all) > 1 {
			_, fetchErr = gitEnv(root, []string{"GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=ssh -o BatchMode=yes"}, nil, "fetch", "--quiet", "--all", "--prune")
		}
	}
	used := map[string]bool{"main": true, "master": true}
	for _, w := range all {
		if w.main || !own.tree(w.path) {
			used[w.branch] = true
			continue
		}
		sw := Sweep{Path: w.path, Branch: w.branch, Head: Head(w.path), User: Inside(w.path, cwds)}
		idle, local := now.Sub(touched(w.path)), 0
		if p.Strict {
			idle = now.Sub(activity(w.path))
		}
		sw.Idle = idle
		status, err := look(w.path, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
		if err == nil {
			var n string
			n, err = look(w.path, "rev-list", "--count", "HEAD", "--not", "--remotes")
			local, _ = strconv.Atoi(n)
		}
		if err == nil && local > 0 && status == "" && !w.locked {
			pr, err := q.Merged(root, w.branch, sw.Head)
			if err != nil {
				s.Errors = append(s.Errors, err.Error())
			}
			if sw.PR = pr; pr > 0 {
				local = 0
			}
		}
		switch {
		case w.locked:
			sw.Keep, sw.Why = KeepLocked, "locked or missing"
		case err != nil:
			sw.Keep, sw.Why = KeepFailing, err.Error()
		default:
			sw.Keep, sw.Why = Keep(status != "", local, idle, p.Idle, sw.User)
			if sw.Keep == KeepActive && p.Strict {
				sw.Why = recent(idle)
			}
		}
		if sw.Keep == "" && slices.Contains(p.Recorded, w.path) {
			sw.Keep, sw.Why = KeepRecord, "its session is not landed"
		}
		if sw.Keep == "" && p.Strict {
			sw.Keep, sw.Why = liveSession(w.path, p)
		}
		if sw.Keep == "" && p.Referenced != nil && p.Referenced(w.path) {
			sw.Keep, sw.Why = KeepGoal, "a goal names it"
		}
		if sw.Keep == "" && fetchErr != nil {
			sw.Keep, sw.Why = KeepFetch, "fetch failed: "+fetchErr.Error()
		}
		if sw.Keep == "" {
			sw.Keep, sw.Why, sw.Forced = keepContents(w.path)
		}
		if sw.Keep == "" && p.Enough != nil && p.Enough(w.path) {
			sw.Keep, sw.Why = KeepEnough, "its filesystem has enough free"
		}
		if sw.Keep == "" && !dry && p.Fresh != nil {
			if now, err := p.Fresh(); err != nil {
				sw.Keep, sw.Why = KeepFailing, "cannot read what is in use: "+err.Error()
			} else if sw.User = Inside(w.path, now); sw.User != "" {
				sw.Keep, sw.Why = KeepInUse, "a process works in "+sw.User
			}
		}
		if sw.Keep == "" {
			sw.Why = "clean, every commit on a remote, untouched " + idle.Round(time.Hour).String() + ", unused"
			if sw.PR > 0 {
				sw.Why = fmt.Sprintf("clean, squash-merged in #%d, untouched %s, unused", sw.PR, idle.Round(time.Hour))
			}
			if p.Strict {
				sw.Why = "clean, every commit on a fetched remote, no live session, goal or process holds it"
			}
		}
		if sw.Pinned() || sizes && (sw.Keep == "" || sw.Keep == KeepDirty || sw.Keep == KeepLocal) {
			sw.Size = Size(w.path)
		}
		if sw.Keep == "" && !dry && p.Strict {
			sw.Keep, sw.Why = strictRecheck(w.path, now, p)
		}
		if sw.Keep == "" && !dry {
			if keep, why, err := removeWorktree(root, w.path, sw.PR > 0, p); err != nil {
				if keep = KeepFailing; strings.Contains(err.Error(), "locked working tree") {
					keep = KeepLocked
				}
				sw.Keep, sw.Why = keep, err.Error()
				s.Errors = append(s.Errors, err.Error())
			} else if keep != "" {
				sw.Keep, sw.Why = keep, why
			}
		}
		if sw.Keep != "" {
			sw.Forced = false
			used[w.branch] = true
		}
		s.Trees = append(s.Trees, sw)
	}
	base := Base(root)
	if base == "" || p.Strict {
		return s, nil
	}
	skip := func(b string) bool { return used[b] || !own.branch(b) }
	merged, err := look(root, "for-each-ref", "--format=%(refname:short) %(objectname)", "--merged", base, "refs/heads")
	if err != nil {
		return s, err
	}
	tips, err := look(root, "for-each-ref", "--format=%(refname:short) %(objectname)", "--no-merged", base, "refs/heads")
	if err != nil {
		return s, err
	}
	var gone []Dropped
	for _, line := range strings.Split(merged, "\n") {
		if b, sha, ok := strings.Cut(line, " "); ok && !skip(b) {
			gone = append(gone, Dropped{Name: b, Head: sha, Why: "merged into " + base})
		}
	}
	squashed, errs := squashedBranches(root, tips, skip, q)
	s.Errors = append(s.Errors, errs...)
	for _, b := range append(gone, squashed...) {
		if !dry {
			if _, err := git(root, "branch", "-D", b.Name); err != nil {
				s.Errors = append(s.Errors, err.Error())
				continue
			}
		}
		s.Branches = append(s.Branches, b)
	}
	return s, nil
}

// activity is the newest change to the worktree at path counting its index too, which an agent's git add or commit rewrites.
func activity(path string) time.Time {
	at := touched(path)
	if admin, err := look(path, "rev-parse", "--absolute-git-dir"); err == nil {
		if fi, err := os.Stat(filepath.Join(admin, "index")); err == nil && fi.ModTime().After(at) {
			at = fi.ModTime()
		}
	}
	return at
}

func recent(age time.Duration) string {
	return "recent activity " + max(age, 0).Round(time.Minute).String() + " ago"
}

// liveSession keeps a worktree a live session works at, above, below or beside as a nested worktree named parent-wt-child, where the
// parent is a linked worktree itself.
func liveSession(path string, p Policy) (string, string) {
	if p.Sessions == nil {
		return "", ""
	}
	live, err := p.Sessions()
	if err != nil {
		return KeepFailing, "cannot read live sessions: " + err.Error()
	}
	sep := string(filepath.Separator)
	for _, l := range live {
		if l != "" && (l == path || strings.HasPrefix(path, l+sep) || strings.HasPrefix(l, path+sep) || strings.HasPrefix(path, l+"-wt-") && !mainCheckout(l) || strings.HasPrefix(l, path+"-wt-")) {
			return KeepRecord, "a live session works in " + l
		}
	}
	return "", ""
}

// mainCheckout reports whether path holds a repository's own .git directory, whose worktrees all share its name as a prefix.
func mainCheckout(path string) bool {
	fi, err := os.Stat(filepath.Join(path, ".git"))
	return err == nil && fi.IsDir()
}

// strictRecheck asks again, just before a strict removal, everything the scan decided on: clean, every commit on the refs this pass
// fetched, no recent activity, and no process, live session or goal holding it.
func strictRecheck(path string, now time.Time, p Policy) (string, string) {
	status, err := look(path, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil {
		return KeepFailing, err.Error()
	}
	if status != "" {
		return KeepDirty, "has uncommitted or untracked changes"
	}
	local, err := look(path, "rev-list", "--count", "HEAD", "--not", "--remotes")
	if err != nil {
		return KeepFailing, err.Error()
	}
	if local != "0" {
		return KeepLocal, local + " commits on no remote"
	}
	if age := now.Sub(activity(path)); age < p.Idle {
		return KeepActive, recent(age)
	}
	if p.Fresh != nil {
		held, err := p.Fresh()
		if err != nil {
			return KeepFailing, "cannot read what is in use: " + err.Error()
		}
		if user := Inside(path, held); user != "" {
			return KeepInUse, "a process works in " + user
		}
	}
	if keep, why := liveSession(path, p); keep != "" {
		return keep, why
	}
	if p.Referenced != nil && p.Referenced(path) {
		return KeepGoal, "a goal names it"
	}
	return "", ""
}

// submoduleRefusal is how git refuses a worktree whose only obstacle --force may lift is its submodules. It refuses that before
// looking for dirt, so the refusal says nothing about the parent.
const submoduleRefusal = "working trees containing submodules cannot be moved or removed"

// removeWorktree removes the worktree at path, taking --force only after git's own refusal names submodules, and only once every
// check that decided on it passes again in this step: --force would also take a dirty parent. keep says why it stayed.
func removeWorktree(root, path string, squashed bool, p Policy) (keep, why string, err error) {
	_, err = gitEnv(root, []string{"LC_ALL=C"}, nil, "worktree", "remove", path)
	if err == nil || !strings.Contains(err.Error(), submoduleRefusal) {
		return "", "", err
	}
	if keep, why := recheck(root, path, squashed, p); keep != "" {
		return keep, why, nil
	}
	_, err = git(root, "worktree", "remove", "--force", path)
	return "", "", err
}

func recheck(root, path string, squashed bool, p Policy) (string, string) {
	all, err := worktrees(root)
	if err != nil {
		return KeepFailing, err.Error()
	}
	if i := slices.IndexFunc(all, func(w linked) bool { return w.path == path }); i < 0 || all[i].locked {
		return KeepLocked, "locked or missing"
	}
	status, err := look(path, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil {
		return KeepFailing, err.Error()
	}
	if status != "" {
		return KeepDirty, "has uncommitted or untracked changes"
	}
	local, err := look(path, "rev-list", "--count", "HEAD", "--not", "--remotes")
	if err != nil {
		return KeepFailing, err.Error()
	}
	if local != "0" && !squashed {
		return KeepLocal, local + " commits on no remote"
	}
	if keep, why, forced := keepContents(path); keep != "" {
		return keep, why
	} else if !forced {
		return KeepModules, "git refused for submodules the index does not record"
	}
	if p.Fresh != nil {
		now, err := p.Fresh()
		if err != nil {
			return KeepFailing, "cannot read what is in use: " + err.Error()
		}
		if user := Inside(path, now); user != "" {
			return KeepInUse, "a process works in " + user
		}
	}
	return "", ""
}

// squashedBranches are the branches in tips, "name sha" lines, that skip passes over and a merged pull request squashed,
// asked of q a few at a time.
func squashedBranches(root, tips string, skip func(string) bool, q *Squash) ([]Dropped, []string) {
	lines := strings.Split(tips, "\n")
	found := make([]Dropped, len(lines))
	fails := make([]string, len(lines))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, line := range lines {
		b, sha, ok := strings.Cut(line, " ")
		if !ok || skip(b) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			n, err := q.Merged(root, b, sha)
			switch {
			case err != nil:
				fails[i] = err.Error()
			case n > 0:
				found[i] = Dropped{Name: b, Head: sha, Why: fmt.Sprintf("squash-merged in #%d", n)}
			}
		}()
	}
	wg.Wait()
	return slices.DeleteFunc(found, func(d Dropped) bool { return d.Name == "" }), slices.DeleteFunc(fails, func(v string) bool { return v == "" })
}

// DropMerged deletes branch from the repository at root when it is merged into Base or squashed by a merged pull
// request; ok reports a deletion.
func DropMerged(root, branch string, q *Squash) (bool, error) {
	base := Base(root)
	if base == "" || branch == "" {
		return false, nil
	}
	if _, err := git(root, "merge-base", "--is-ancestor", "refs/heads/"+branch, base); err != nil {
		tip, err := look(root, "rev-parse", "refs/heads/"+branch)
		if err != nil {
			return false, nil
		}
		if pr, err := q.Merged(root, branch, tip); pr == 0 {
			return false, err
		}
	}
	if _, err := git(root, "branch", "-D", branch); err != nil {
		return false, err
	}
	return true, nil
}
