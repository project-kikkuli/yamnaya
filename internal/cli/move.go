package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/harness/claude"
	"github.com/project-kikkuli/yamnaya/internal/harness/codex"
	"github.com/project-kikkuli/yamnaya/internal/host/tmux"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/project-kikkuli/yamnaya/internal/profile"
)

// moving is what ym move carries to the other host beside the conversation and the bundle: the session's record and where home was.
type moving struct {
	Record launch.Record `json:"record"`
	Home   string        `json:"home"`
	// Origin is the repository's origin, which the other host clones when it has no clone of its own.
	Origin string `json:"origin,omitempty"`
	// Work is the goal work the session's assignment binds, which From, the host it left, held.
	Work *core.RemoteAssignment `json:"work,omitempty"`
	From string                 `json:"from,omitempty"`
}

const (
	movingFile   = "moving.json"
	movingBundle = "work.bundle"
	movingTalk   = "conversation"
)

// Move ends the session ref names once it sits idle, bundles its work as ym kill does, and resumes it with its conversation on host.
func (l launcher) Move(ref, host string, say func(string)) (string, error) {
	if l.core == nil || l.core.Remotes == nil || !slices.Contains(l.core.Remotes.Hosts(), host) {
		return "", fmt.Errorf("ym remote has not reached %s; ym remote %s first", host, host)
	}
	if err := l.core.Reach(host); err != nil {
		return "", err
	}
	rec, err := l.leave(ref, host, say)
	if err != nil {
		return "", err
	}
	rec.Arrival = fmt.Sprintf("%x", time.Now().UnixNano())
	carried := rec
	if carried.Parent, err = l.core.Spawner(rec.Session, rec.Parent); err != nil {
		return "", err
	}
	work, err := l.core.CarryWork(rec.Assignment)
	if err != nil {
		return "", fmt.Errorf("%s ended here with its work kept, but ym could not read its assignment, so ym revive %s resumes it here: %w", rec.Key, rec.Key, err)
	}
	pack, err := packMove(carried, work, l.core.SelfName())
	if err != nil {
		return "", fmt.Errorf("%s ended here with its work kept, but ym could not pack it for %s, so ym revive %s resumes it here: %w", rec.Key, host, rec.Key, err)
	}
	if say != nil {
		say(fmt.Sprintf("sending %s to %s", rec.Key, host))
	}
	out, err := arriveOn(host, pack)
	if err != nil {
		// The other host settles what happened, and an arrival it has not begun can no longer begin.
		switch state, qerr := askArrival(host, rec.Key, rec.Arrival); {
		case qerr != nil:
			return "", fmt.Errorf("%s ended here with its work kept; whether it arrived on %s is unknown (%v, then %v): ym remote %s launch list shows it if it did, else ym revive %s resumes it here",
				rec.Key, host, err, qerr, host, rec.Key)
		case state != arrivedState:
			return "", fmt.Errorf("%s ended here with its work kept, but did not arrive on %s, so ym revive %s resumes it here: %w", rec.Key, host, rec.Key, err)
		}
		out = fmt.Sprintf("arrived, though the connection ended first (%v); ym remote %s launch list shows it", err, host)
	}
	rec.Moved, rec.Arrival = host, ""
	if err := l.records.Save(rec); err != nil {
		return "", err
	}
	if err := l.dropPending(rec, "the session moved to "+host); err != nil {
		return "", err
	}
	if work != nil {
		if err := l.core.LeftWork(*work, host); err != nil {
			out += fmt.Sprintf("; its assignment %s still binds it here: %v", rec.Assignment, err)
		}
	}
	return fmt.Sprintf("moved %s to %s: %s", rec.Key, host, out), nil
}

// leave ends the session ref names here, once idle, and returns its landed record with the work its worktree held bundled.
func (l launcher) leave(ref, host string, say func(string)) (launch.Record, error) {
	why := "moved to " + host
	s, err := l.core.Find(ref)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return launch.Record{}, err
	}
	live := err == nil
	if live && s.Remote != "" {
		return launch.Record{}, fmt.Errorf("%s runs on %s, not here", core.Short(s.Key()), s.Remote)
	}
	var rec launch.Record
	recorded := false
	if live {
		rec, recorded = l.records.Find(s.Harness + ":" + profile.ID(s.Profile) + "@" + s.ID)
		recorded = recorded && rec.Session == s.ID
	} else if rec, err = l.find(ref); err != nil {
		return rec, err
	}
	if rec.Moved != "" && (!live || recorded) {
		return rec, fmt.Errorf("%s lives on %s since ym moved it there; move it from there: ym remote %s move %s --host <host>", rec.Key, rec.Moved, rec.Moved, rec.Key)
	}
	path := rec.Worktree.Path
	if path == "" && live {
		path = s.Cwd
	}
	if _, err := os.Stat(path); err == nil && path != "" {
		if keep, why := launch.Pinned(path); keep != "" {
			return rec, fmt.Errorf("ym move cannot carry all of %s: it %s; move that out first", path, why)
		}
	}
	if live {
		if !recorded {
			if why := launch.Unadoptable(s.Cwd, filepath.Dir(l.records.Dir), !l.everywhere); why != "" {
				return rec, errors.New(why)
			}
		} else if err := l.OwnStopped(rec.Key); err != nil {
			return rec, err
		}
		st := launch.Stopper{
			Look:     func() (core.Live, error) { return l.core.Find(s.ID) },
			Runs:     func(pid int) (bool, bool) { return l.core.Runs(pid, s.Harness, s.ID) },
			Signal:   l.core.SignalFunc(),
			Poll:     250 * time.Millisecond,
			Grace:    3 * time.Second,
			Patience: moveIdleWait,
			Say:      say,
		}
		last, err := st.Stop(s)
		if err != nil {
			if recorded {
				l.forgetOwnStop(rec.Key)
			}
			return rec, err
		}
		if !recorded {
			if last.Cwd == "" {
				last.Cwd = s.Cwd
			}
			rec = launch.Adopted(last, time.Now())
			if err := l.records.Save(rec); err != nil {
				return rec, err
			}
		}
	}
	switch {
	case rec.IsLanded():
	case rec.Adopted:
		// The directory stays the owner's, so its work is bundled without removing it.
		if rec.Recovery, err = launch.Stash(rec.Worktree.Path, rec.Key, l.recoveryDir()); err != nil {
			return rec, err
		}
		if head := launch.Head(rec.Worktree.Path); head != "" {
			rec.Head = head
		}
		if err := l.srv.Kill(tmux.SessionName(rec.Key)); err != nil {
			return rec, err
		}
		if err := l.landed(rec, why); err != nil {
			return rec, err
		}
	default:
		if _, err := l.end(rec, "", why); err != nil {
			return rec, err
		}
		if _, err := os.Stat(rec.Worktree.Path); err == nil {
			return rec, fmt.Errorf("%s ended here but its worktree %s stays, holding what a bundle cannot carry, so ym did not move it; ym revive %s resumes it here",
				rec.Key, rec.Worktree.Path, rec.Key)
		}
	}
	rec, _ = l.records.Find(rec.Key)
	return rec, nil
}

// moveIdleWait bounds how long ym move waits for a session to sit idle before giving up and leaving it running.
const moveIdleWait = 15 * time.Minute

// packMove is rec's record, bundle and conversation files as a gzipped tar.
func packMove(rec launch.Record, work *core.RemoteAssignment, from string) ([]byte, error) {
	files, err := conversationFiles(rec)
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	origin := ""
	if rec.Worktree.GitDir != "" {
		out, _ := exec.Command("git", "--git-dir="+rec.Worktree.GitDir, "remote", "get-url", "origin").Output()
		origin = strings.TrimSpace(string(out))
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	add := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	tmp, err := os.MkdirTemp("", "ym-move-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	if rec.Recovery, err = moveBundle(rec, tmp); err != nil {
		return nil, err
	}
	if rec.Recovery.Bundle != "" {
		files[movingBundle] = rec.Recovery.Bundle
	}
	meta, err := json.Marshal(moving{Record: rec, Home: home, Origin: origin, Work: work, From: from})
	if err != nil {
		return nil, err
	}
	if err := add(movingFile, meta); err != nil {
		return nil, err
	}
	for name, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if err := add(name, data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// moveBundle bundles into dir rec's work down to what origin holds now. A kill's bundle also leaves out what this clone's remote
// branches and default branch hold, which origin may have dropped and the other host then cannot fetch.
func moveBundle(rec launch.Record, dir string) (launch.Recovery, error) {
	r := rec.Recovery
	r.Bundle = ""
	tip := r.Work
	if tip == "" {
		tip = rec.Head
	}
	if rec.Worktree.GitDir == "" || tip == "" {
		return r, nil
	}
	gd := "--git-dir=" + rec.Worktree.GitDir
	heads, err := exec.Command("git", gd, "ls-remote", "--heads", "--tags", "origin").Output()
	if err != nil {
		return r, fmt.Errorf("read what origin holds: %w", err)
	}
	var ids strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(string(heads)), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			ids.WriteString(f[0] + "\n")
		}
	}
	check := exec.Command("git", gd, "cat-file", "--batch-check=%(objectname) %(objecttype)")
	check.Stdin = strings.NewReader(ids.String())
	known, err := check.Output()
	if err != nil {
		return r, err
	}
	var not strings.Builder
	for _, line := range strings.Split(string(known), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] != "missing" {
			not.WriteString("^" + f[0] + "\n")
		}
	}
	count := exec.Command("git", gd, "rev-list", "--count", "--stdin", tip)
	count.Stdin = strings.NewReader(not.String())
	n, err := count.Output()
	if err != nil {
		return r, err
	}
	commits, _ := strconv.Atoi(strings.TrimSpace(string(n)))
	if commits == 0 {
		return r, nil
	}
	if r.Commits = commits; r.Work != "" {
		r.Commits--
	}
	// The other host fetches the bundle by the ref a kill's bundle uses, so it borrows that ref and puts back what it held.
	ref := "refs/ym-recovery/" + rec.Key
	held, _ := exec.Command("git", gd, "rev-parse", "--verify", "--quiet", ref).Output()
	if out, err := exec.Command("git", gd, "update-ref", ref, tip).CombinedOutput(); err != nil {
		return r, fmt.Errorf("%w: %s", err, out)
	}
	defer func() {
		if was := strings.TrimSpace(string(held)); was != "" {
			exec.Command("git", gd, "update-ref", ref, was).Run()
		} else {
			exec.Command("git", gd, "update-ref", "-d", ref).Run()
		}
	}()
	bundle := filepath.Join(dir, rec.Key+".bundle")
	create := exec.Command("git", gd, "bundle", "create", "--quiet", bundle, "--stdin")
	create.Stdin = strings.NewReader(ref + "\n" + not.String())
	if out, err := create.CombinedOutput(); err != nil {
		return r, fmt.Errorf("bundle %s: %w: %s", rec.Key, err, out)
	}
	r.Bundle = bundle
	return r, nil
}

// conversationFiles are rec's transcript files by their name in the pack: a Claude transcript with the directory of its subagents
// beside it, or a Codex rollout and those of the threads it spawned, under their path in Codex's home.
func conversationFiles(rec launch.Record) (map[string]string, error) {
	path, err := conversation(rec)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return nil, fmt.Errorf("%s has no conversation to move", rec.Key)
	}
	out := map[string]string{}
	if rec.Harness == codex.Name {
		a := recordCodex(rec)
		for _, p := range a.ConversationArtifacts(rec.Session) {
			rel, err := filepath.Rel(a.Home, p)
			if err != nil || strings.HasPrefix(rel, "..") {
				rel = filepath.Join("sessions", filepath.Base(p))
			}
			out[filepath.Join(movingTalk, rel)] = p
		}
		return out, nil
	}
	out[filepath.Join(movingTalk, filepath.Base(path))] = path
	side := strings.TrimSuffix(path, ".jsonl")
	err = filepath.WalkDir(side, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(filepath.Dir(path), p)
		out[filepath.Join(movingTalk, rel)] = p
		return nil
	})
	return out, err
}

// arriveOn unpacks pack on host and has its ym resume the session there, in one ssh call of its own.
func arriveOn(host string, pack []byte) (string, error) {
	target, err := sshTarget(host)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	script := `d=$(mktemp -d) && tar -xzf - -C "$d" && ` + remoteCommand([]string{"arrive"}) + ` "$d"`
	c := exec.CommandContext(ctx, sshBin(), append(sshArgs(target, "-o", "BatchMode=yes"), script)...)
	c.Stdin = bytes.NewReader(pack)
	var errb bytes.Buffer
	c.Stderr = &errb
	out, err := c.Output()
	if err != nil {
		return "", sshErr(err, errb.Bytes())
	}
	return strings.TrimSpace(string(out)), nil
}

// arrive resumes here the session ym move packed into dir on another host: in this host's clone of its repository, under the
// login of the same name, its conversation moved to where its harness looks for the new directory.
func (l launcher) arrive(dir string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(dir, movingFile))
	if err != nil {
		return "", err
	}
	var m moving
	if err := json.Unmarshal(raw, &m); err != nil {
		return "", err
	}
	rec := m.Record
	unlock, err := l.arrivalLock(rec.Key, time.Minute)
	if err != nil {
		return "", err
	}
	defer unlock()
	if _, err := os.Stat(l.abandoned(rec)); err == nil {
		return "", fmt.Errorf("the host %s left gave up on this arrival after losing the connection, and resumes it there", rec.Key)
	}
	if now, ok := l.records.Find(rec.Key); ok && now.Key == rec.Key && (!now.IsLanded() || now.Moved == "") {
		return "", fmt.Errorf("%s already has a record here that ym did not move away, newer than what arrived; ym revive %s here, or ym kill it first", rec.Key, rec.Key)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	from := rec.Worktree.Path
	rec.Worktree = l.placeMoved(rec, m.Home, home)
	if _, err := os.Stat(rec.Worktree.Path); err == nil {
		return "", fmt.Errorf("%s already exists here; move it aside and ym move again", rec.Worktree.Path)
	}
	p, err := l.arrivalLogin(rec.Harness, rec.Profile)
	if err != nil {
		return "", err
	}
	setRecordProfile(&rec, p)
	if err := placeConversation(rec, filepath.Join(dir, movingTalk), from); err != nil {
		return "", err
	}
	if rec.Recovery.Bundle != "" {
		bundle := filepath.Join(l.recoveryDir(), rec.Key+".bundle")
		if err := os.MkdirAll(l.recoveryDir(), 0o755); err != nil {
			return "", err
		}
		if err := os.Rename(filepath.Join(dir, movingBundle), bundle); err != nil {
			return "", err
		}
		rec.Recovery.Bundle = bundle
	}
	if _, err := os.Stat(rec.Worktree.GitDir); err == nil && rec.Worktree.GitDir != "" {
		// The bundle holds only what no remote did, so the clone needs what the remote holds now.
		exec.Command("git", "--git-dir="+rec.Worktree.GitDir, "fetch", "--quiet", "origin").Run()
	} else if rec.Worktree.GitDir != "" && m.Origin != "" {
		// A clone of its own keeps the worktree a worktree, which ym kill removes alone.
		if err := core.CloneRepo(m.Origin, filepath.Dir(rec.Worktree.GitDir)); err != nil {
			return "", fmt.Errorf("%s: %w", rec.Key, err)
		}
	}
	if rec.Parent, err = l.core.Arrived(rec.Session, rec.Parent); err != nil {
		return "", err
	}
	rec.Moved, rec.Adopted, rec.Landed = "", false, time.Now()
	rec.Running, rec.Revive, rec.NativePID, rec.Seen, rec.Killed, rec.OwnStop = false, false, 0, time.Time{}, time.Time{}, false
	rec.PreviousWorktree, rec.Goal, rec.Blocked, rec.Stamp, rec.Shelved = launch.Worktree{}, "", "", "", nil
	// Saving the record is the arrival: from then on the session lives here, whether or not it starts now.
	if err := l.records.Save(rec); err != nil {
		return "", err
	}
	if err := l.dropPending(rec, "the session arrived from another host"); err != nil {
		return "", err
	}
	rebound := ""
	if m.Work != nil && l.core != nil {
		if err := l.core.ArriveWork(*m.Work, m.From); err != nil {
			rebound = fmt.Sprintf("; its assignment %s did not bind here: %v", rec.Assignment, err)
		}
	}
	msg, err := l.revive(rec)
	if errors.Is(err, core.ErrLaunchDeferred) {
		rec.Landed, rec.Revive = time.Time{}, true
		if err := l.records.Save(rec); err != nil {
			return "", err
		}
		msg = fmt.Sprintf("arrived as %s; ym serve resumes it once this host has room (%v)", rec.Key, err)
	} else if err != nil {
		msg = fmt.Sprintf("arrived as %s but did not start: %v; ym revive %s here starts it", rec.Key, err, rec.Key)
	}
	os.RemoveAll(dir)
	return msg + rebound, nil
}

const arrivedState, absentState = "arrived", "absent"

// arrivalLock holds key's arrival on this host, for up to wait while another holds it.
func (l launcher) arrivalLock(key string, wait time.Duration) (func(), error) {
	if err := os.MkdirAll(l.recoveryDir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(l.recoveryDir(), key+".arriving"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for end := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return func() { f.Close() }, nil
		}
		if time.Now().After(end) {
			f.Close()
			return nil, fmt.Errorf("another arrival of %s still runs here after %s", key, wait)
		}
	}
}

func (l launcher) abandoned(rec launch.Record) string {
	return filepath.Join(l.recoveryDir(), rec.Key+"."+rec.Arrival+".abandoned")
}

// arrival says whether the move with token arrival brought key here; one that has not arrived is barred from arriving later.
func (l launcher) arrival(key, arrival string) (string, error) {
	unlock, err := l.arrivalLock(key, 10*time.Minute)
	if err != nil {
		return "", err
	}
	defer unlock()
	if now, ok := l.records.Find(key); ok && now.Key == key && arrival != "" && now.Arrival == arrival {
		return arrivedState, nil
	}
	return absentState, os.WriteFile(l.abandoned(launch.Record{Key: key, Arrival: arrival}), nil, 0o600)
}

// askArrival asks host, over its own ssh call, whether the move with token arrival brought key there.
func askArrival(host, key, arrival string) (string, error) {
	target, err := sshTarget(host)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, sshBin(), append(sshArgs(target, "-o", "BatchMode=yes"), remoteCommand([]string{"arrive", "--status", arrival, key}))...)
	var errb bytes.Buffer
	c.Stderr = &errb
	out, err := c.Output()
	if err != nil {
		return "", sshErr(err, errb.Bytes())
	}
	return strings.TrimSpace(string(out)), nil
}

// arrivalLogin is the login a moved session resumes under here: the one of the same name when ym knows whose it is, else the first
// with a known account and no recorded limit, since a default login here is often signed out while the pool's are not.
func (l launcher) arrivalLogin(harness, id string) (profile.Profile, error) {
	dir := filepath.Dir(l.records.Dir)
	ps, err := profile.Load(dir)
	if err != nil {
		return profile.Profile{}, err
	}
	if p, err := profile.Find(ps, harness, id); err == nil && p.Account != "" {
		return p, nil
	}
	limits, now := l.limits(), l.now()
	for _, p := range ps {
		if p.Harness == harness && p.Account != "" && p.DefaultConstraint() == nil && barredUntil(dir, p, limits, now).IsZero() {
			return p, nil
		}
	}
	return l.selectProfile(harness, "")
}

// placeMoved is where rec's worktree goes on this host: beside this host's clone of its repository, found at the same place
// under home or by the repository's identity; a session that ran in the main checkout gets a worktree of its own.
func (l launcher) placeMoved(rec launch.Record, fromHome, home string) launch.Worktree {
	w := rec.Worktree
	mapped := func(p string) string {
		if rel, err := filepath.Rel(fromHome, p); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.Join(home, rel)
		}
		return p
	}
	if w.GitDir == "" {
		w.Path = mapped(w.Path)
		return w
	}
	inMain := w.Path == filepath.Dir(w.GitDir)
	w.GitDir = mapped(w.GitDir)
	if _, err := os.Stat(w.GitDir); err != nil {
		probe := rec
		probe.Worktree.GitDir = w.GitDir
		if clones := l.clones(probe); len(clones) > 0 {
			w.GitDir = clones[0]
		}
	}
	root := filepath.Dir(w.GitDir)
	if inMain {
		w.Path, w.Branch = root+"-wt-"+rec.Key, rec.Key
		return w
	}
	w.Path = filepath.Join(filepath.Dir(root), filepath.Base(w.Path))
	return w
}

// placeConversation copies the transcript files in src to where rec's harness keeps them under its login, each path from in them
// now naming rec's worktree.
func placeConversation(rec launch.Record, src, from string) error {
	dst := rec.ConfigRoot
	if rec.Harness == claude.Name {
		dst = claude.ProjectDir(rec.ConfigRoot, rec.Worktree.Path)
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.HasSuffix(p, ".jsonl") {
			data = rehome(data, from, rec.Worktree.Path)
		}
		out := filepath.Join(dst, rel)
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			return err
		}
		return os.WriteFile(out, data, 0o600)
	})
}

// rehome rewrites every path at or under from in data to the same path under to, leaving a longer name that starts with from.
func rehome(data []byte, from, to string) []byte {
	if from == "" || from == to {
		return data
	}
	re := regexp.MustCompile(regexp.QuoteMeta(from) + `([^A-Za-z0-9._-]|$)`)
	return re.ReplaceAll(data, []byte(strings.ReplaceAll(to, "$", "$$")+"${1}"))
}

func moveCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	var host string
	cmd := &cobra.Command{
		Use: "move <key|session> --host <host>",
		Short: "Move a session to another host ym remote reaches: once idle, end it here, bundle its work as ym kill does, and resume " +
			"it there with its conversation, beside that host's clone of its repository",
		Args: cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			if host == "" {
				return errors.New("ym move needs --host, one of the hosts ym remote reaches")
			}
			to, err := e.core.Store.ResolveHost(host)
			if err != nil {
				return err
			}
			mv, ok := e.core.Launches.(core.Mover)
			if !ok {
				return errors.New("ym's launcher is unavailable")
			}
			out := cmd.OutOrStdout()
			msg, err := mv.Move(args[0], to, func(s string) { fmt.Fprintln(out, s) })
			if err != nil {
				return err
			}
			fmt.Fprintln(out, msg)
			return nil
		}),
	}
	cmd.Flags().StringVar(&host, "host", "", "the host to resume it on, by name, nickname or owner")
	return cmd
}

func arriveCmd() *cobra.Command {
	var status string
	cmd := &cobra.Command{
		Use:    "arrive <dir>",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := core.DefaultStorePath()
			if err != nil {
				return err
			}
			c, err := Wire(path)
			if err != nil {
				return err
			}
			defer c.Store.Close()
			l, ok := c.Launches.(launcher)
			if !ok {
				return errors.New("ym's launcher is unavailable")
			}
			arrive := l.arrive
			if status != "" {
				arrive = func(key string) (string, error) { return l.arrival(key, status) }
			}
			msg, err := arrive(args[0])
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.OutOrStdout(), msg+"\n")
			return err
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "say whether the move with this token arrived, given its key, and bar it from arriving later if not")
	return cmd
}

// elsewhere is why ym resumes rec on no host but the one ym move sent it to.
func elsewhere(rec launch.Record) error {
	if rec.Moved == "" {
		return nil
	}
	return fmt.Errorf("%s lives on %s since ym moved it there; resume it there: ym remote %s revive %s", rec.Key, rec.Moved, rec.Moved, rec.Key)
}

// dropPending ends the switch and failover this host held for rec, which would otherwise resume it here.
func (l launcher) dropPending(rec launch.Record, why string) error {
	dir := filepath.Dir(l.records.Dir)
	if err := os.Remove(migrationPath(dir, rec.Harness, rec.Session)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	a, err := loadFailover(dir, rec.Harness, rec.Session)
	if err != nil || a.State.Session == "" || a.State.Status == "closed" && !a.Returning {
		return err
	}
	a.State.Status, a.State.Reason, a.Returning = "closed", why, false
	return saveFailover(dir, rec.Harness, a)
}
