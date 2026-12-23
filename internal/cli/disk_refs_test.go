package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/launch"
)

func TestLiveWorkReferencesADeviceThroughItsRecordWorktreeOrTheDirectoriesItNames(t *testing.T) {
	terms := []string{"/avd/demo_device.avd", "demo_device", "warm_start"}
	many := map[string]string{}
	for i := range refEntries + 1 {
		many[fmt.Sprintf("work/big-run/%05d.log", i)] = "x"
	}
	for _, c := range []struct {
		name     string
		rec      func(home, wt string) launch.Record
		files    map[string]string
		track    []string
		goal     string
		unread   bool
		canceled bool
		only     []string
		want     string
	}{
		{name: "its prompt names a snapshot", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Session: "042d083b-5081", Prompt: "boot from warm_start"}
		}, want: "live session k1 (042d083b) names warm_start in its prompt"},
		{name: "its branch names the device", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Worktree: launch.Worktree{Branch: "fix-demo_device"}}
		}, want: "names demo_device in its branch"},
		{name: "a landed session's prompt names it", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "boot demo_device", Landed: time.Now()}
		}},
		{name: "a live goal names it", rec: func(home, wt string) launch.Record { return launch.Record{Key: "k1"} }, goal: "demo_device",
			want: "a live goal names demo_device"},
		{name: "session records cannot be read", rec: func(home, wt string) launch.Record { return launch.Record{Key: "k1"} }, unread: true,
			want: "session records cannot be read: disk on fire"},
		{name: "a tracked file in its worktree names it", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Session: "s1", Worktree: launch.Worktree{Path: wt}}
		}, files: map[string]string{"wt/tools/emu.sh": "avd_name=${AVD:-demo_device}\n"}, track: []string{"tools/emu.sh"},
			want: "whose tools/emu.sh references it"},
		{name: "a tracked file names a snapshot only inside a longer name", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Worktree: launch.Worktree{Path: wt}}
		}, files: map[string]string{"wt/boot.sh": "snap=/avd/demo_device.avd/snapshots/x\n"}, track: []string{"boot.sh"},
			only: []string{"demo_device"}, want: "whose boot.sh references it"},
		{name: "a tracked file naming it cannot be read whole", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Worktree: launch.Worktree{Path: wt}}
		}, files: map[string]string{"wt/big.txt": "demo_device\n" + strings.Repeat("x", refFileBytes)}, track: []string{"big.txt"},
			want: "whose big.txt names it but could not be read"},
		{name: "only an untracked file in its worktree names it", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Worktree: launch.Worktree{Path: wt}}
		}, files: map[string]string{"wt/a.txt": "x\n", "wt/notes.txt": "demo_device\n"}, track: []string{"a.txt"}},
		{name: "its worktree is gone", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Worktree: launch.Worktree{Path: filepath.Join(home, "gone")}}
		}},
		{name: "git grep cannot search its worktree", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Worktree: launch.Worktree{Path: wt}}
		}, files: map[string]string{"wt/.git": "gitdir: /nowhere\n"}, want: "which git grep could not search"},
		{name: "a run dir its prompt names holds a file naming it", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "read ~/work/journeys/soc.md first"}
		}, files: map[string]string{"work/journeys/soc.md": "notes\n", "work/journeys/soc/run7/emulator-state.txt": "avd=demo_device\n"},
			want: "names HOME/work/journeys, where HOME/work/journeys/soc/run7/emulator-state.txt references it"},
		{name: "a run dir its prompt names holds an entry named after a snapshot", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Request: "runs live in " + filepath.Join(home, "work", "runs")}
		}, files: map[string]string{"work/runs/warm_start-copy/ram.bin": "x"}, want: "HOME/work/runs/warm_start-copy references it by name"},
		{name: "the walk runs out of entries before finding it", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "see ~/work/big-run"}
		}, files: many, want: fmt.Sprintf("names HOME/work/big-run, which could not be searched: the walk ran out of its %d entries", refEntries)},
		{name: "the walk runs out of time", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "see ~/work/runs"}
		}, files: map[string]string{"work/runs/a.txt": "x\n"}, canceled: true, want: "which could not be searched: the walk ran out of its 1m0s"},
		{name: "the mention lies deeper than the walk goes", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "see ~/work/deep"}
		}, files: map[string]string{"work/deep/a/b/c/state.txt": "demo_device\n"}},
		{name: "the mention is in a file too large to read", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "see ~/work/big"}
		}, files: map[string]string{"work/big/log.txt": strings.Repeat("x", refFileBytes) + "demo_device"}},
		{name: "its prompt names only home", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "look under ~/ for it"}
		}, files: map[string]string{"state.txt": "demo_device\n"}},
		{name: "its prompt names an agent transcript dir", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "see ~/.claude/projects/p and ~/.codex-work/sessions and ~/.gemini/tmp"}
		}, files: map[string]string{".claude/projects/p/t.jsonl": "demo_device\n", ".codex-work/sessions/s.jsonl": "demo_device\n", ".gemini/tmp/x": "demo_device\n"}},
		{name: "its prompt names a dir holding ym's state", rec: func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "see ~/.local"}
		}, files: map[string]string{".local/state/yamnaya/disk.json": "freed /avd/demo_device.avd/snapshots/warm_start\n", ".local/bin/ym": "x"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			wt := filepath.Join(home, "wt")
			for rel, body := range c.files {
				p := filepath.Join(home, rel)
				os.MkdirAll(filepath.Dir(p), 0o755)
				os.WriteFile(p, []byte(body), 0o644)
			}
			if c.track != nil {
				git(t, wt, "init", "-q")
				git(t, wt, append([]string{"add"}, c.track...)...)
			}
			records := func() ([]launch.Record, error) { return []launch.Record{c.rec(home, wt)}, nil }
			if c.unread {
				records = func() ([]launch.Record, error) { return nil, errors.New("disk on fire") }
			}
			ctx, cancel := context.WithCancel(context.Background())
			if c.canceled {
				cancel()
			}
			defer cancel()
			goals := func(s string) bool { return s == c.goal }
			asked := terms
			if c.only != nil {
				asked = c.only
			}
			got := liveRefs(records, goals, home, filepath.Join(home, ".local", "state", "yamnaya"))(ctx, terms)(asked)
			got = strings.ReplaceAll(got, home, "HOME")
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Fatalf("reference %q, want %q", got, c.want)
			}
		})
	}
}

func TestOneWorktreeSearchAnswersEachDeviceWithItsOwnReference(t *testing.T) {
	home := t.TempDir()
	wt := filepath.Join(home, "wt")
	os.MkdirAll(wt, 0o755)
	os.WriteFile(filepath.Join(wt, "phone.sh"), []byte("avd=demo_phone\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "tablet.sh"), []byte("avd=demo_tablet_2\n"), 0o644)
	git(t, wt, "init", "-q")
	git(t, wt, "add", "phone.sh", "tablet.sh")
	records := func() ([]launch.Record, error) {
		return []launch.Record{{Key: "k1", Worktree: launch.Worktree{Path: wt}}}, nil
	}
	ask := liveRefs(records, nil, home, "")(context.Background(), []string{"demo_phone", "demo_tablet", "demo_watch", "demo_tablet_2", "tablet_2"})
	for device, want := range map[string]string{
		"demo_phone": "whose phone.sh references it", "demo_tablet": "whose tablet.sh references it", "demo_watch": "",
		"tablet_2": "whose tablet.sh references it",
	} {
		if got := ask([]string{device}); want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%s: reference %q, want %q", device, got, want)
		}
	}
}
