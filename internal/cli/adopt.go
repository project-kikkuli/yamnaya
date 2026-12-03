package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/project-kikkuli/yamnaya/internal/core"
	"github.com/project-kikkuli/yamnaya/internal/launch"
	"github.com/project-kikkuli/yamnaya/internal/profile"
)

// Adopt waits until s sits idle, ends its agent in its current terminal and resumes the conversation on ym's server.
func (l launcher) Adopt(s core.Live, say func(string)) (core.Target, error) {
	ps, err := profile.Load(filepath.Dir(l.records.Dir))
	if err != nil {
		return core.Target{}, err
	}
	selected, err := profile.Find(ps, s.Harness, s.Profile)
	if err != nil {
		return core.Target{}, err
	}
	if err = selected.DefaultConstraint(); err != nil {
		return core.Target{}, err
	}
	if why := s.Unadoptable(); why != "" {
		return core.Target{}, errors.New(why)
	}
	if why := launch.Unadoptable(s.Cwd, filepath.Dir(l.records.Dir), !l.everywhere); why != "" {
		return core.Target{}, errors.New(why)
	}
	st := launch.Stopper{
		Look:   func() (core.Live, error) { return l.core.Find(s.ID) },
		Runs:   func(pid int) (bool, bool) { return l.core.Runs(pid, s.Harness, s.ID) },
		Signal: l.core.SignalFunc(),
		Poll:   250 * time.Millisecond,
		Grace:  3 * time.Second,
		Say:    say,
	}
	if err := l.refusal(launch.Adopted(s, time.Now())); err != nil {
		return core.Target{}, err
	}
	last, err := st.Stop(s)
	if err != nil {
		return core.Target{}, err
	}
	if last.Cwd == "" {
		return core.Target{}, fmt.Errorf("%s ended, but ym could not read its directory to resume it in", core.Short(s.ID))
	}
	rec := launch.Adopted(last, time.Now())
	if err := l.records.Save(rec); err != nil {
		return core.Target{}, err
	}
	if _, err := l.revive(rec); err != nil {
		return core.Target{}, err
	}
	pane, state := l.state(rec)
	if state != "running" {
		return core.Target{}, fmt.Errorf("%s %s right after resuming on ym's server", rec.Key, state)
	}
	if say != nil {
		say(fmt.Sprintf("adopted as %s", rec.Key))
	}
	return core.Target{Session: last.Session, Handle: &core.Handle{Host: l.srv.Name(), ID: pane.ID, Label: pane.Session}}, nil
}

// Relaunch resumes session id of harness on ym's server in from's directory, so the board shows it as launched and ym revive brings it back.
func (l launcher) Relaunch(from core.Live, harnessName, id string) (string, error) {
	rec, err := l.takeOver(from, harnessName, id)
	if err != nil {
		return "", err
	}
	return l.revive(rec)
}

// takeOver points from's launch record in from's directory at session id of harness, or records that directory as adopted when there is none.
func (l launcher) takeOver(from core.Live, harnessName, id string) (launch.Record, error) {
	rec, ok := l.records.Find(from.Harness + ":" + profile.ID(from.Profile) + "@" + from.ID)
	if !ok || rec.Worktree.Path != from.Cwd {
		if why := launch.Unadoptable(from.Cwd, filepath.Dir(l.records.Dir), !l.everywhere); why != "" {
			return launch.Record{}, errors.New(why)
		}
		rec = launch.Adopted(from, time.Now())
		rec.Key = launch.AdoptKey(id)
	}
	if harnessName == from.Harness {
		rec.Profile = from.Profile
		rec.ConfigRoot = from.ConfigRoot
	} else {
		selected, err := l.selectProfile(harnessName, "")
		if err != nil {
			return rec, err
		}
		setRecordProfile(&rec, selected)
	}
	rec.Harness, rec.Session = harnessName, id
	return rec, l.records.Save(rec)
}

// Send types the owner's text into s when it runs on ym's server, holding it while a permission prompt or first-run onboarding shows; any other session
// gets it through its own inbox when its harness has one, else from ym item inbox.
func (l launcher) Send(s core.Live, text string) (string, error) { return l.sendFrom(s, text, true) }

// sendFrom is Send for text that is the owner's own words only when owner is set.
func (l launcher) sendFrom(s core.Live, text string, owner bool) (string, error) {
	if !owner {
		if s.Remote != "" {
			return "", errors.New("supervisor control requires a supported machine control route")
		}
		if l.core.Off(s.ID) {
			return "", errors.New("supervisor control is off for this session")
		}
		if len(s.Copies) > 1 {
			return "", errors.New("supervisor control requires one live session copy")
		}
		for _, h := range l.core.Harnesses {
			if h.Name() == s.Harness {
				m, ok := h.(core.Messenger)
				if !ok {
					return "", errors.New("harness has no supervisor control transport")
				}
				if err := m.Message(s.Session, text, false); err != nil {
					return "", err
				}
				return "supervisor action accepted", nil
			}
		}
		return "", errors.New("supervisor harness unavailable")
	}
	if s.Remote != "" {
		return l.core.RunOrRelay(s.Remote, "send", s.Key(), text)
	}
	if s.ID == "" {
		return "", fmt.Errorf("pid %d has no session id yet", s.PID)
	}
	var pane *serverPane
	if s.Handle != nil && s.Handle.Host == l.srv.Name() {
		pane = l.pane(s.Handle.ID, s.Harness)
	}
	var inbox func(string) error
	if len(s.Copies) <= 1 {
		inbox = func(text string) error { return l.core.Direct(s.Session, "msg: "+text, owner) }
	}
	return l.send(s.ID, pane, text, inbox)
}

func (l launcher) send(session string, pane *serverPane, text string, inbox func(string) error) (string, error) {
	off := l.core.Off(session)
	if off {
		pane, inbox = nil, nil
	}
	snd := launch.Sender{Box: l.core.Store, Inbox: inbox}
	var p launch.Pane
	if pane != nil {
		p = pane
	}
	m, out, err := snd.Send(session, p, text)
	if err != nil {
		return "", err
	}
	if off {
		return fmt.Sprintf("held for %s: ym is off for it; it gets this once ym is on again", core.Short(session)), nil
	}
	if out == launch.Held {
		if err := detach("send-hold", strconv.FormatInt(m.Seq, 10), pane.id, pane.harness.Name()); err != nil {
			return "", err
		}
		if step, ok := pane.onboarding(); ok {
			return fmt.Sprintf("sent to %s, held until its first-run onboarding (%s) is finished", core.Short(session), step), nil
		}
	}
	return fmt.Sprintf("sent to %s, %s", core.Short(session), out), nil
}

// serverPane is a pane on ym's server, read and typed into through tmux.
type serverPane struct {
	l       launcher
	id      string
	harness core.Harness
}

func (l launcher) pane(id, harnessName string) *serverPane {
	for _, h := range l.core.Harnesses {
		if h.Name() == harnessName {
			return &serverPane{l: l, id: id, harness: h}
		}
	}
	return nil
}

func (p *serverPane) Prompt() (bool, bool, error) {
	pid, ok, err := p.l.srv.Running(p.id)
	if err != nil || !ok {
		return false, false, err
	}
	if w, ok := p.harness.(core.Waiter); ok && w.Waiting(pid) {
		return true, true, nil
	}
	screen, err := p.l.srv.Screen(core.Handle{ID: p.id})
	if err != nil {
		return false, true, err
	}
	if _, shown := p.harness.ParsePrompt(screen); shown {
		return true, true, nil
	}
	_, onboarding := onboardingStep(p.harness, screen)
	return onboarding, true, nil
}

// onboarding is the first-run setup step the pane shows, which no typed text may answer.
func (p *serverPane) onboarding() (string, bool) {
	screen, err := p.l.srv.Screen(core.Handle{ID: p.id})
	if err != nil {
		return "", false
	}
	return onboardingStep(p.harness, screen)
}

func onboardingStep(h core.Harness, screen string) (string, bool) {
	o, ok := h.(core.Onboarder)
	if !ok {
		return "", false
	}
	return o.Onboarding(screen)
}

// Type types into the pane one ym at a time, so one sender's Enter never submits another's paste before it sees it land.
func (p *serverPane) Type(text string) error {
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(p.l.conf), "type-"+strings.TrimPrefix(p.id, "%")+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	pid, ok, err := p.l.srv.Running(p.id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("pane %s no longer runs its agent", p.id)
	}
	return core.Type(p.l.srv, core.Handle{ID: p.id}, p.harness, pid, text)
}

func adoptCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "adopt <session>",
		Short: "Move a session running in another terminal onto ym's server: once idle, end it there and resume it here",
		Args:  cobra.ExactArgs(1),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			if e.core.Launches == nil {
				return errors.New("ym's launcher is unavailable")
			}
			s, err := e.core.Find(args[0])
			if err != nil {
				return err
			}
			if why := s.Unadoptable(); why != "" {
				fmt.Fprintln(out, why)
				return nil
			}
			t, err := e.core.Launches.Adopt(s, func(msg string) { fmt.Fprintln(out, msg) })
			if err != nil {
				return err
			}
			c, err := e.core.AttachCmd(t)
			if err != nil {
				return err
			}
			if c == nil || !term.IsTerminal(os.Stdin.Fd()) {
				fmt.Fprintf(out, "open: ym open %s\n", core.Short(s.ID))
				return nil
			}
			return e.attach(c)
		}),
	}
}

func sendCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   "send <session> <message>",
		Short: "Send a session a follow-up: typed in on ym's server even mid-turn, otherwise read from ym item inbox on its next turn",
		Args:  cobra.MinimumNArgs(2),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			_, callErr := e.core.Calling(os.Getpid(), os.Getenv)
			owner := errors.Is(callErr, core.ErrNotFound)
			if callErr != nil && !owner {
				return callErr
			}
			l, ok := e.core.Launches.(launcher)
			if !ok {
				return errors.New("ym's launcher is unavailable")
			}
			text := strings.Join(args[1:], " ")
			if _, callErr := e.core.Calling(os.Getpid(), os.Getenv); !errors.Is(callErr, core.ErrNotFound) {
				held, err := e.core.HoldForLimit(args[0], text)
				if err != nil {
					return err
				}
				if held {
					fmt.Fprintf(cmd.OutOrStdout(), "queued: %s is stopped by its usage limit and gets this once the limit resets\n", args[0])
					return nil
				}
			}
			var msg string
			rec, lookupErr := l.lookup(args[0])
			if lookupErr != nil && !errors.Is(lookupErr, core.ErrNotFound) {
				return lookupErr
			}
			if !owner {
				target := rec.Session
				if lookupErr != nil || target == "" {
					live, err := e.core.Find(args[0])
					if err == nil {
						target = live.Key()
					} else if errors.Is(err, core.ErrNotFound) && len(args[0]) >= 32 {
						target = args[0]
					} else {
						return err
					}
				}
				if err := e.core.RequestDirective(target, text); err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "supervisor action queued for %s\n", core.Short(target))
				return nil
			}
			if lookupErr == nil && rec.Session != "" {
				pane, state := l.state(rec)
				var p *serverPane
				if state == "running" {
					p = l.pane(pane.ID, rec.Harness)
				}
				msg, err := l.send(rec.Session, p, text, nil)
				if err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), msg)
				return nil
			}
			s, err := e.core.Find(args[0])
			switch {
			case err == nil:
				if msg, err = l.sendFrom(s, text, owner); err == nil && owner && s.Result != "" {
					err = e.core.Store.DismissWaiting(s.Key(), s.Result)
				}
			case errors.Is(err, core.ErrNotFound) && len(args[0]) >= 32:
				msg, err = l.send(args[0], nil, text, nil)
			}
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		}),
	}
}

func sendHoldCmd(with func(runFunc) func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{
		Use:    "send-hold <seq> <pane> <harness>",
		Hidden: true,
		Args:   cobra.ExactArgs(3),
		RunE: with(func(e *env, cmd *cobra.Command, args []string) error {
			l, ok := e.core.Launches.(launcher)
			if !ok {
				return errors.New("ym's launcher is unavailable")
			}
			seq, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return err
			}
			p := l.pane(args[1], args[2])
			if p == nil {
				return fmt.Errorf("unknown harness %q", args[2])
			}
			_, err = launch.Sender{Box: l.core.Store, Poll: 500 * time.Millisecond, Off: l.core.Off}.Hold(seq, p)
			return err
		}),
	}
}

func (l launcher) RelaunchProfile(from core.Live, target core.Session) (string, error) {
	rec, ok := l.records.Find(from.Harness + ":" + profile.ID(from.Profile) + "@" + from.ID)
	if !ok || rec.Worktree.Path != from.Cwd {
		rec = launch.Adopted(from, time.Now())
		rec.Key = launch.AdoptKey(target.ID)
	}
	selected, err := l.selectProfile(target.Harness, target.Profile)
	if err != nil {
		return "", err
	}
	if selected.Root != target.ConfigRoot {
		return "", fmt.Errorf("ported profile root changed")
	}
	rec.Harness, rec.Session = target.Harness, target.ID
	setRecordProfile(&rec, selected)
	if err = l.records.Save(rec); err != nil {
		return "", err
	}
	return l.revive(rec)
}
