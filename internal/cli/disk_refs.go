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

// refLimit bounds how long one pass searches live worktrees and the directories live sessions name.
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

// ref is live work referencing term, or every term when term is "", as a search that could not finish does.
type ref struct{ term, why string }

// liveRefs searches live work once for every term in all and answers which live work references any of one thing's terms, "" when
// none does: a session ym has not landed naming one in its key, branch, goal, prompt or request, a live goal naming one, a file git
// tracks in a live session's worktree naming one, or a small file or entry near a directory a live session's prompt or request names
// by path, outside ym's state and agent transcripts. Records that cannot be read, and a search that cannot finish, reference
// everything.
func liveRefs(records func() ([]launch.Record, error), goals func(string) bool, home, state string) func(context.Context, []string) func([]string) string {
	return func(ctx context.Context, all []string) func([]string) string {
		recs, err := records()
		if err != nil {
			why := "session records cannot be read: " + err.Error()
			return func([]string) string { return why }
		}
		live := slices.DeleteFunc(slices.Clone(recs), func(r launch.Record) bool { return r.IsLanded() })
		ctx, cancel := context.WithTimeout(ctx, refLimit)
		defer cancel()
		var refs []ref
		seen := map[string]bool{}
		for _, rec := range live {
			for _, wt := range []string{rec.Worktree.Path, rec.PreviousWorktree.Path} {
				if wt != "" && !seen[wt] {
					seen[wt] = true
					refs = append(refs, worktreeRefs(ctx, sessionWho(rec), wt, all)...)
				}
			}
		}
		skip := func(p string) bool { return refExcluded(home, state, p) }
		for _, rec := range live {
			for _, dir := range namedDirs(home, rec.Prompt+"\n"+rec.Request, skip) {
				if !seen[dir] {
					seen[dir] = true
					refs = append(refs, dirRefs(ctx, fmt.Sprintf("%s names %s,", sessionWho(rec), dir), dir, all, skip)...)
				}
			}
		}
		return func(terms []string) string {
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
			for _, specific := range []bool{true, false} {
				for _, r := range refs {
					if (r.term != "") == specific && (r.term == "" || slices.Contains(terms, r.term)) {
						return r.why
					}
				}
			}
			return ""
		}
	}
}

func sessionWho(rec launch.Record) string {
	return fmt.Sprintf("live session %s (%s)", rec.Key, rec.Session[:min(8, len(rec.Session))])
}

// refExcluded reports whether p lies in ym's state dir or an agent's transcripts and config, which mention what ym itself reported.
func refExcluded(home, state string, p string) bool {
	under := func(dir string) bool { return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator)) }
	if state != "" && under(state) {
		return true
	}
	rel, err := filepath.Rel(home, p)
	if err != nil || strings.HasPrefix(rel, "..") {
		return false
	}
	top, _, _ := strings.Cut(rel, string(filepath.Separator))
	return strings.HasPrefix(top, ".claude") || strings.HasPrefix(top, ".codex") || top == ".gemini" || top == ".agents"
}

// worktreeRefs are the terms files git tracks in wt name, each with the first file naming it: one git grep lists the files naming
// any term, and each is read to see which terms it names, as one match can hide another inside it. Nothing when wt is gone; a
// reference to everything when git grep cannot finish or a listed file cannot be read within the size bounds.
func worktreeRefs(ctx context.Context, who, wt string, terms []string) []ref {
	if fi, err := os.Stat(wt); err != nil || !fi.IsDir() {
		return nil
	}
	argv := []string{"-C", wt, "grep", "-I", "-l", "-z", "-F", "--no-color"}
	for _, t := range terms {
		argv = append(argv, "-e", t)
	}
	out, err := exec.CommandContext(ctx, "git", argv...).Output()
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return []ref{{"", fmt.Sprintf("%s has worktree %s, which could not be searched within %v", who, wt, refLimit)}}
	case errors.As(err, &ee) && ee.ExitCode() == 1 && len(out) == 0:
		return nil
	case err != nil:
		return []ref{{"", fmt.Sprintf("%s has worktree %s, which git grep could not search: %v", who, wt, err)}}
	}
	var refs []ref
	read := 0
	for _, file := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		path := filepath.Join(wt, file)
		fi, err := os.Stat(path)
		if err == nil && (fi.Size() > refFileBytes || read+int(fi.Size()) > refDirBytes) {
			err = fmt.Errorf("past the %d KiB a file or %d MiB a worktree read", refFileBytes>>10, refDirBytes>>20)
		}
		var b []byte
		if err == nil {
			b, err = os.ReadFile(path)
		}
		if err != nil {
			return append(refs, ref{"", fmt.Sprintf("%s has worktree %s, whose %s names it but could not be read: %v", who, wt, file, err)})
		}
		read += len(b)
		for _, t := range terms {
			if bytes.Contains(b, []byte(t)) && !slices.ContainsFunc(refs, func(r ref) bool { return r.term == t }) {
				refs = append(refs, ref{t, fmt.Sprintf("%s has worktree %s, whose %s references it", who, wt, file)})
			}
		}
	}
	return refs
}

// namedDirs are the existing directories text names by absolute or ~/ path, a file naming its directory, leaving out home, what lies
// above it, and what skip reports.
func namedDirs(home, text string, skip func(string) bool) []string {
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
		if p == home || strings.HasPrefix(home, p+string(filepath.Separator)) || p == "/" || skip(p) || slices.Contains(out, p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// dirRefs are the terms entries near dir have in their names or, for a small file, their content, each with the first entry; a
// reference to everything when the walk runs out of entries, bytes or time before every term is found.
func dirRefs(ctx context.Context, who, dir string, terms []string, skip func(string) bool) []ref {
	var refs []ref
	found := func(b []byte, why string) {
		for _, t := range terms {
			if bytes.Contains(b, []byte(t)) && !slices.ContainsFunc(refs, func(r ref) bool { return r.term == t }) {
				refs = append(refs, ref{t, why})
			}
		}
	}
	short := func(what string) []ref {
		return append(refs, ref{"", fmt.Sprintf("%s which could not be searched: the walk ran out of %s", who, what)})
	}
	level, entries, read := []string{dir}, 0, 0
	for depth := 0; depth < refDepth && len(level) > 0 && len(refs) < len(terms); depth++ {
		var next []string
		for _, d := range level {
			list, _ := os.ReadDir(d)
			for _, e := range list {
				switch entries++; {
				case ctx.Err() != nil:
					return short(fmt.Sprintf("its %v", refLimit))
				case entries > refEntries:
					return short(fmt.Sprintf("its %d entries", refEntries))
				}
				path := filepath.Join(d, e.Name())
				if skip(path) {
					continue
				}
				found([]byte(e.Name()), fmt.Sprintf("%s where %s references it by name", who, path))
				switch {
				case e.IsDir():
					next = append(next, path)
				case e.Type().IsRegular():
					fi, err := e.Info()
					if err != nil || fi.Size() > refFileBytes {
						continue
					}
					if read+int(fi.Size()) > refDirBytes {
						return short(fmt.Sprintf("its %d MiB", refDirBytes>>20))
					}
					read += int(fi.Size())
					if b, err := os.ReadFile(path); err == nil {
						found(b, fmt.Sprintf("%s where %s references it", who, path))
					}
				}
			}
		}
		level = next
	}
	return refs
}
