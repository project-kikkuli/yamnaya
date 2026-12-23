package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/launch"
)

func TestLiveWorkReferencesADeviceThroughItsRecordWorktreeOrTheDirectoriesItNames(t *testing.T) {
	terms := []string{"/avd/demo_device.avd", "demo_device", "warm_start"}
	for _, c := range []struct {
		name  string
		rec   func(home, wt string) launch.Record
		files map[string]string
		track []string
		goal  string
		want  string
	}{
		{"its prompt names a snapshot", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Session: "042d083b-5081", Prompt: "boot from warm_start"}
		}, nil, nil, "", "live session k1 (042d083b) names warm_start in its prompt"},
		{"its branch names the device", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Worktree: launch.Worktree{Branch: "fix-demo_device"}}
		}, nil, nil, "", "names demo_device in its branch"},
		{"a landed session's prompt names it", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "boot demo_device", Landed: time.Now()}
		}, nil, nil, "", ""},
		{"a live goal names it", func(home, wt string) launch.Record { return launch.Record{Key: "k1"} }, nil, nil, "demo_device", "a live goal names demo_device"},
		{"a tracked file in its worktree names it", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Session: "s1", Worktree: launch.Worktree{Path: wt}}
		}, map[string]string{"wt/tools/emu.sh": "avd_name=${AVD:-demo_device}\n"}, []string{"tools/emu.sh"}, "", "whose tools/emu.sh references it"},
		{"only an untracked file in its worktree names it", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Worktree: launch.Worktree{Path: wt}}
		}, map[string]string{"wt/a.txt": "x\n", "wt/notes.txt": "demo_device\n"}, []string{"a.txt"}, "", ""},
		{"its worktree is gone", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Worktree: launch.Worktree{Path: filepath.Join(home, "gone")}}
		}, nil, nil, "", ""},
		{"a run dir its prompt names holds a file naming it", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "read ~/work/journeys/soc.md first"}
		}, map[string]string{"work/journeys/soc.md": "notes\n", "work/journeys/soc/run7/emulator-state.txt": "avd=demo_device\n"}, nil, "",
			"names HOME/work/journeys, HOME/work/journeys/soc/run7/emulator-state.txt references it"},
		{"a run dir its prompt names holds an entry named after a snapshot", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Request: "runs live in " + filepath.Join(home, "work", "runs")}
		}, map[string]string{"work/runs/warm_start-copy/ram.bin": "x"}, nil, "", "HOME/work/runs/warm_start-copy references it by name"},
		{"the mention lies deeper than the walk goes", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "see ~/work/deep"}
		}, map[string]string{"work/deep/a/b/c/state.txt": "demo_device\n"}, nil, "", ""},
		{"the mention is in a file too large to read", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "see ~/work/big"}
		}, map[string]string{"work/big/log.txt": strings.Repeat("x", refFileBytes) + "demo_device"}, nil, "", ""},
		{"its prompt names only home", func(home, wt string) launch.Record {
			return launch.Record{Key: "k1", Prompt: "look under ~/ for it"}
		}, map[string]string{"state.txt": "demo_device\n"}, nil, "", ""},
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
			goals := func(s string) bool { return s == c.goal }
			got := liveRefs([]launch.Record{c.rec(home, wt)}, goals, home)(context.Background(), terms)
			got = strings.ReplaceAll(got, home, "HOME")
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Fatalf("reference %q, want %q", got, c.want)
			}
		})
	}
}
