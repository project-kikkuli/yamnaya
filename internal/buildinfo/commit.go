// Package buildinfo says which commit this ym was built from.
package buildinfo

import "runtime/debug"

// commit is set at build time with -ldflags -X, since cmd/go stamps no vcs.revision in a git worktree or a copied source tree.
var commit string

// Commit is the full commit this ym was built from, suffixed -dirty when its tree was modified, or "" when it carries none.
func Commit() string {
	if commit != "" {
		return commit
	}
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

// Ldflags is the -ldflags value that stamps c as Commit, or "" for no commit.
func Ldflags(c string) string {
	if c == "" {
		return ""
	}
	return "-X github.com/project-kikkuli/yamnaya/internal/buildinfo.commit=" + c
}
