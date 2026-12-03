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
	"strings"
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
	pack, err := packMove(rec)
	if err != nil {
		return "", fmt.Errorf("%s ended here with its work kept, but ym could not pack it for %s, so ym revive %s resumes it here: %w", rec.Key, host, rec.Key, err)
	}
	if say != nil {
		say(fmt.Sprintf("sending %s to %s", rec.Key, host))
	}
	out, err := arriveOn(host, pack)
	if err != nil {
		return "", fmt.Errorf("%s ended here with its work kept, but did not start on %s, so ym revive %s resumes it here: %w", rec.Key, host, rec.Key, err)
	}
	rec.Moved = host
	if err := l.records.Save(rec); err != nil {
		return "", err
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
	if live {
		if !recorded {
			if why := launch.Unadoptable(s.Cwd, filepath.Dir(l.records.Dir), !l.everywhere); why != "" {
				return rec, errors.New(why)
			}
		} else if err := l.OwnStopped(rec.Key); err != nil {
			return rec, err
		}
		st := launch.Stopper{
			Look:   func() (core.Live, error) { return l.core.Find(s.ID) },
			Runs:   func(pid int) (bool, bool) { return l.core.Runs(pid, s.Harness, s.ID) },
			Signal: l.core.SignalFunc(),
			Poll:   250 * time.Millisecond,
			Grace:  3 * time.Second,
			Say:    say,
		}
		last, err := st.Stop(s)
		if err != nil {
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
	}
	rec, _ = l.records.Find(rec.Key)
	return rec, nil
}

// packMove is rec's record, bundle and conversation files as a gzipped tar.
func packMove(rec launch.Record) ([]byte, error) {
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
	meta, err := json.Marshal(moving{Record: rec, Home: home, Origin: origin})
	if err != nil {
		return nil, err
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
	if err := add(movingFile, meta); err != nil {
		return nil, err
	}
	if rec.Recovery.Bundle != "" {
		files[movingBundle] = rec.Recovery.Bundle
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
	if l.records.Has(rec.Key) {
		if now, ok := l.records.Find(rec.Key); ok && now.Key == rec.Key && !now.IsLanded() {
			return "", fmt.Errorf("%s already runs here", rec.Key)
		}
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
		if out, err := exec.Command("git", "clone", "--quiet", m.Origin, filepath.Dir(rec.Worktree.GitDir)).CombinedOutput(); err != nil {
			return "", fmt.Errorf("clone %s for %s: %w: %s", m.Origin, rec.Key, err, strings.TrimSpace(string(out)))
		}
	}
	rec.Moved, rec.Adopted, rec.Landed = "", false, time.Now()
	rec.Running, rec.Revive, rec.NativePID, rec.Seen, rec.Killed, rec.OwnStop = false, false, 0, time.Time{}, time.Time{}, false
	rec.PreviousWorktree, rec.Goal, rec.Blocked, rec.Stamp, rec.Shelved = launch.Worktree{}, "", "", "", nil
	if err := l.records.Save(rec); err != nil {
		return "", err
	}
	msg, err := l.revive(rec)
	if errors.Is(err, core.ErrLaunchDeferred) {
		rec.Landed, rec.Revive = time.Time{}, true
		if err := l.records.Save(rec); err != nil {
			return "", err
		}
		msg = fmt.Sprintf("arrived as %s; ym serve resumes it once this host has room (%v)", rec.Key, err)
	} else if err != nil {
		return "", err
	}
	os.RemoveAll(dir)
	return msg, nil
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
	return &cobra.Command{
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
			msg, err := l.arrive(args[0])
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.OutOrStdout(), msg+"\n")
			return err
		},
	}
}
