package launch

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// BuildOutput is one regenerable build output a sweep found in a checkout: Keep is empty when it removed it.
type BuildOutput struct {
	Path string
	// Size is what du would say, which on a filesystem sharing clone blocks overstates what removing it frees.
	Size int64
	Keep string
	Why  string
}

// BuildOutputs removes the regenerable build outputs of every checkout of the repository at root, its main one too: a git-ignored
// cargo target dir beside a tracked Cargo.toml, and the providers a git-ignored .terraform dir downloaded, never its environment
// or state. Each goes only once nothing under it changed for idle and no path in held lies at or under it. With dry it only decides.
func BuildOutputs(root string, now time.Time, idle time.Duration, held []string, dry bool) ([]BuildOutput, error) {
	all, err := worktrees(root)
	if err != nil {
		return nil, err
	}
	var out []BuildOutput
	for _, w := range all {
		if w.locked {
			continue
		}
		entries, err := ignoredEntries(w.path)
		if err != nil {
			out = append(out, BuildOutput{Path: w.path, Keep: KeepFailing, Why: err.Error()})
			continue
		}
		for _, e := range entries {
			path := buildOutput(w.path, e)
			if path == "" {
				continue
			}
			o := BuildOutput{Path: path, Size: Size(path)}
			switch at := newest(path); {
			case heldUnder(path, held) != "":
				o.Keep, o.Why = KeepInUse, "a process holds "+heldUnder(path, held)
			case now.Sub(at) < idle:
				o.Keep, o.Why = KeepActive, "changed "+now.Sub(at).Round(time.Hour).String()+" ago"
			default:
				o.Why = "git-ignored build output unchanged " + now.Sub(at).Round(time.Hour).String() + ", no process holds it"
				if !dry {
					if err := os.RemoveAll(path); err != nil {
						o.Keep, o.Why = KeepFailing, err.Error()
					}
				}
			}
			out = append(out, o)
		}
	}
	return out, nil
}

// buildOutput is the path a git-ignored entry of the checkout at dir lets a sweep remove, or "".
func buildOutput(dir, entry string) string {
	if !strings.HasSuffix(entry, "/") {
		return ""
	}
	rel := strings.TrimSuffix(entry, "/")
	path := filepath.Join(dir, rel)
	switch filepath.Base(rel) {
	case "target":
		if trackedBuildFile(dir, filepath.Dir(rel), []string{"Cargo.toml"}) && !holdsRepo(path) {
			return path
		}
	case ".terraform":
		providers := filepath.Join(path, "providers")
		if fi, err := os.Lstat(providers); err == nil && fi.IsDir() && !holdsRepo(providers) {
			return providers
		}
	}
	return ""
}

// heldUnder is the first of held at or under path, or "".
func heldUnder(path string, held []string) string {
	for _, h := range held {
		if h == path || strings.HasPrefix(h, path+string(filepath.Separator)) {
			return h
		}
	}
	return ""
}

// newest is the latest change to anything under path, path itself included.
func newest(path string) time.Time {
	var at time.Time
	filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().After(at) {
			at = fi.ModTime()
		}
		return nil
	})
	return at
}
