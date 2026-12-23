package buildinfo

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

// committed is the commit time of commit in Unix seconds, set at build time with -ldflags -X alongside it.
var committed string

// Time is when the commit this ym was built from was made, the zero time when it cannot tell.
var Time = sync.OnceValue(func() time.Time {
	if s, err := strconv.ParseInt(committed, 10, 64); err == nil && s > 0 {
		return time.Unix(s, 0)
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if t, err := time.Parse(time.RFC3339, s.Value); s.Key == "vcs.time" && err == nil {
				return t
			}
		}
	}
	rev := strings.TrimSuffix(Commit(), "-dirty")
	_, file, _, ok := runtime.Caller(0)
	if rev == "" || !ok || !filepath.IsAbs(file) {
		return time.Time{}
	}
	return CommitTime(filepath.Dir(filepath.Dir(filepath.Dir(file))), rev)
})

// CommitTime is when rev was committed in the git checkout dir, the zero time when git cannot tell.
func CommitTime(dir, rev string) time.Time {
	out, err := exec.Command("git", "-C", dir, "show", "-s", "--format=%ct", rev).Output()
	s, perr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || perr != nil || s <= 0 {
		return time.Time{}
	}
	return time.Unix(s, 0)
}
