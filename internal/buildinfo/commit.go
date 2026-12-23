// Package buildinfo says which commit this ym was built from.
package buildinfo

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/project-kikkuli/yamnaya"
)

// commit is set at build time with -ldflags -X, since cmd/go stamps no vcs.revision in a git worktree or a copied source tree.
var commit string

// searchDepth bounds how many first-parent commits back from HEAD the checkout is searched for the embedded source.
const searchDepth = 20

// Commit is the full commit this ym was built from, suffixed -dirty when its tree was modified, or "" when it carries none.
var Commit = sync.OnceValue(func() string {
	if commit != "" {
		return commit
	}
	if rev := vcsRevision(); rev != "" {
		return rev
	}
	return checkoutCommit()
})

func vcsRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev, modified string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if rev != "" && modified == "true" {
		rev += "-dirty"
	}
	return rev
}

// checkoutCommit finds the commit of the checkout ym was built in whose tree holds exactly ym's embedded source.
func checkoutCommit() string {
	_, file, _, ok := runtime.Caller(0)
	if !ok || !filepath.IsAbs(file) {
		return ""
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	git := func(args ...string) ([]byte, error) {
		return exec.Command("git", append([]string{"-C", root}, args...)...).Output()
	}
	out, err := git("rev-list", "--first-parent", "-n", fmt.Sprint(searchDepth), "HEAD")
	if err != nil {
		return ""
	}
	revs := strings.Fields(string(out))
	if len(revs) == 0 {
		return ""
	}
	want := map[string]string{}
	err = fs.WalkDir(yamnaya.Source, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path == "go.mod" || path == "go.sum" {
			return err
		}
		raw, err := yamnaya.Source.ReadFile(path)
		if err != nil {
			return err
		}
		h := sha1.New()
		fmt.Fprintf(h, "blob %d\x00", len(raw))
		h.Write(raw)
		want[path] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	if err != nil {
		return ""
	}
	for _, rev := range revs {
		out, err := git("ls-tree", "-r", "-z", rev)
		if err != nil {
			return ""
		}
		tree := map[string]string{}
		for _, entry := range bytes.Split(out, []byte{0}) {
			meta, path, ok := strings.Cut(string(entry), "\t")
			if f := strings.Fields(meta); ok && len(f) == 3 {
				tree[path] = f[2]
			}
		}
		if matches(want, tree) {
			return rev
		}
	}
	return revs[0] + "-dirty"
}

func matches(want, tree map[string]string) bool {
	for path, blob := range want {
		if tree[path] != blob {
			return false
		}
	}
	return true
}

// Ldflags is the -ldflags value that stamps c as Commit and at as Time, or "" for no commit.
func Ldflags(c string, at time.Time) string {
	if c == "" {
		return ""
	}
	flags := "-X github.com/project-kikkuli/yamnaya/internal/buildinfo.commit=" + c
	if !at.IsZero() {
		flags += " -X github.com/project-kikkuli/yamnaya/internal/buildinfo.committed=" + strconv.FormatInt(at.Unix(), 10)
	}
	return flags
}
