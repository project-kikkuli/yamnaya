package core

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// ErrNoRepo is a repository name that matches no repository on this host.
var ErrNoRepo = errors.New("no repository matches")

// RepoSource is where a host lacking a repository clones it from: the requesting host's origin, and the home-relative path its
// clone lies at there, empty when it lies outside home.
type RepoSource struct {
	Origin string `json:"origin,omitempty"`
	At     string `json:"at,omitempty"`
}

// Args are the flags that carry s to another host's ym.
func (s RepoSource) Args() []string {
	var args []string
	if s.Origin != "" {
		args = append(args, "--origin", s.Origin)
	}
	if s.At != "" {
		args = append(args, "--clone-at", s.At)
	}
	return args
}

// SourceOf is the RepoSource of repo, a path or name of a repository on this host; empty when this host has no clone with an origin.
func (c *Core) SourceOf(repo string) RepoSource {
	if repo == "" {
		return RepoSource{}
	}
	dir := ExpandHome(repo)
	if !IsRepoPath(repo) {
		var err error
		if dir, err = c.ResolveRepo(repo); err != nil {
			return RepoSource{}
		}
	}
	if !repoHere(dir) {
		return RepoSource{}
	}
	dir = MainCheckout(dir)
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return RepoSource{}
	}
	s := RepoSource{Origin: strings.TrimSpace(string(out))}
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, dir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			s.At = "~/" + filepath.ToSlash(rel)
		}
	}
	return s
}

// ResolveOrClone is ResolveRepo that clones a repository this host lacks from src, at src.At or else ~/src/<name>.
func (c *Core) ResolveOrClone(ref string, src RepoSource) (string, error) {
	dir, err := c.ResolveRepo(ref)
	if !errors.Is(err, ErrNoRepo) || src.Origin == "" {
		return dir, err
	}
	dir = ExpandHome(src.At)
	if src.At == "" {
		dir = ExpandHome("~/src/" + strings.TrimSuffix(filepath.Base(src.Origin), ".git"))
	}
	if err := CloneRepo(src.Origin, dir); err != nil {
		return "", err
	}
	return dir, c.Store.PickRepo(dir, c.now())
}

// CloneRepo clones origin into dir, over the protocol this host's gh sets for GitHub.
func CloneRepo(origin, dir string) error {
	out, _ := exec.Command("gh", "config", "get", "git_protocol", "-h", "github.com").Output()
	origin = githubOver(origin, strings.TrimSpace(string(out)))
	if out, err := exec.Command("git", "clone", "--quiet", origin, dir).CombinedOutput(); err != nil {
		return fmt.Errorf("clone %s into %s: %w: %s", origin, dir, err, oneLine(string(out)))
	}
	return nil
}

// githubOver is origin, a GitHub repository's URL, over protocol, https or ssh; any other origin or protocol stays as it is.
func githubOver(origin, protocol string) string {
	path, ok := "", false
	for _, prefix := range []string{"git@github.com:", "ssh://git@github.com/", "https://github.com/"} {
		if rest, cut := strings.CutPrefix(origin, prefix); cut {
			path, ok = strings.TrimSuffix(rest, ".git"), true
		}
	}
	switch {
	case !ok:
		return origin
	case protocol == "https":
		return "https://github.com/" + path + ".git"
	case protocol == "ssh":
		return "git@github.com:" + path + ".git"
	}
	return origin
}

// sourced puts src's flags into args, a ym command that ends with -- and its one argument.
func sourced(args []string, src RepoSource) []string {
	n := len(args) - 2
	return append(append(slices.Clone(args[:n]), src.Args()...), args[n:]...)
}
