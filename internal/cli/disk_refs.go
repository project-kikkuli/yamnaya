package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/project-kikkuli/yamnaya/internal/launch"
)

// refLimit bounds how long one question searches live worktrees and the directories live sessions name.
const refLimit = time.Minute

// A directory a session names is searched breadth first, to refDepth levels, over at most refEntries entries, reading only files of
// at most refFileBytes and refDirBytes in all.
const (
	refDepth     = 3
	refEntries   = 2000
	refFileBytes = 256 << 10
	refDirBytes  = 16 << 20
)

var namedPath = regexp.MustCompile("(?:^|[\\s\"'(=:])((?:~/|/)[^\\s\"'()<>|;,`]+)")

// liveRefs is which live work references any of terms, "" when none does: a session ym has not landed naming one in its key, branch,
// goal, prompt or request, a live goal naming one, a file git tracks in a live session's worktree naming one, or a small file or entry
// near a directory a live session's prompt or request names by path. A search that cannot finish counts as a reference.
func liveRefs(recs []launch.Record, goals func(string) bool, home string) func(context.Context, []string) string {
	return func(ctx context.Context, terms []string) string {
		live := slices.DeleteFunc(slices.Clone(recs), func(r launch.Record) bool { return r.IsLanded() })
		for _, rec := range live {
			for _, f := range []struct{ what, text string }{{"key", rec.Key}, {"branch", rec.Worktree.Branch}, {"goal", rec.Goal}, {"prompt", rec.Prompt}, {"request", rec.Request}} {
				if i := slices.IndexFunc(terms, func(t string) bool { return strings.Contains(f.text, t) }); i >= 0 {
					return fmt.Sprintf("%s names %s in its %s", sessionWho(rec), terms[i], f.what)
				}
			}
		}
		if goals != nil {
			if i := slices.IndexFunc(terms, goals); i >= 0 {
				return "a live goal names " + terms[i]
			}
		}
		ctx, cancel := context.WithTimeout(ctx, refLimit)
		defer cancel()
		seen := map[string]bool{}
		for _, rec := range live {
			for _, wt := range []string{rec.Worktree.Path, rec.PreviousWorktree.Path} {
				if wt == "" || seen[wt] {
					continue
				}
				seen[wt] = true
				if why := worktreeRefs(ctx, wt, terms); why != "" {
					return sessionWho(rec) + " " + why
				}
			}
		}
		for _, rec := range live {
			for _, dir := range namedDirs(home, rec.Prompt+"\n"+rec.Request) {
				if seen[dir] {
					continue
				}
				seen[dir] = true
				if why := dirRefs(ctx, dir, terms); why != "" {
					return fmt.Sprintf("%s names %s, %s", sessionWho(rec), dir, why)
				}
			}
		}
		return ""
	}
}

func sessionWho(rec launch.Record) string {
	return fmt.Sprintf("live session %s (%s)", rec.Key, rec.Session[:min(8, len(rec.Session))])
}

// worktreeRefs is which file git tracks in wt names one of terms, as git grep finds it, "" when none does or wt is gone.
func worktreeRefs(ctx context.Context, wt string, terms []string) string {
	if fi, err := os.Stat(wt); err != nil || !fi.IsDir() {
		return ""
	}
	argv := []string{"-C", wt, "grep", "-I", "-l", "-F", "--no-color"}
	for _, t := range terms {
		argv = append(argv, "-e", t)
	}
	out, err := exec.CommandContext(ctx, "git", argv...).Output()
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return fmt.Sprintf("has worktree %s, which could not be searched within %v", wt, refLimit)
	case errors.As(err, &ee) && ee.ExitCode() == 1 && len(out) == 0:
		return ""
	case err != nil:
		return fmt.Sprintf("has worktree %s, which git grep could not search: %v", wt, err)
	}
	file, _, _ := strings.Cut(string(out), "\n")
	return fmt.Sprintf("has worktree %s, whose %s references it", wt, file)
}

// namedDirs are the existing directories text names by absolute or ~/ path, a file naming its directory, leaving out home and above.
func namedDirs(home, text string) []string {
	var out []string
	for _, m := range namedPath.FindAllStringSubmatch(text, -1) {
		p := strings.TrimRight(m[1], ".:")
		if rest, ok := strings.CutPrefix(p, "~/"); ok {
			p = filepath.Join(home, rest)
		}
		p = filepath.Clean(p)
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !fi.IsDir() {
			p = filepath.Dir(p)
		}
		if p == home || strings.HasPrefix(home, p+string(filepath.Separator)) || p == "/" || slices.Contains(out, p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// dirRefs is which entry near dir has one of terms in its name or, for a small file, its content, "" when none does within the bounds.
func dirRefs(ctx context.Context, dir string, terms []string) string {
	has := func(b []byte) bool {
		return slices.ContainsFunc(terms, func(t string) bool { return bytes.Contains(b, []byte(t)) })
	}
	level, entries, read := []string{dir}, 0, 0
	for depth := 0; depth < refDepth && len(level) > 0; depth++ {
		var next []string
		for _, d := range level {
			list, _ := os.ReadDir(d)
			for _, e := range list {
				if entries++; entries > refEntries || ctx.Err() != nil {
					return ""
				}
				path := filepath.Join(d, e.Name())
				if has([]byte(e.Name())) {
					return path + " references it by name"
				}
				switch {
				case e.IsDir():
					next = append(next, path)
				case e.Type().IsRegular():
					fi, err := e.Info()
					if err != nil || fi.Size() > refFileBytes || read+int(fi.Size()) > refDirBytes {
						continue
					}
					read += int(fi.Size())
					if b, err := os.ReadFile(path); err == nil && has(b) {
						return path + " references it"
					}
				}
			}
		}
		level = next
	}
	return ""
}
