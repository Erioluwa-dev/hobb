// Package gitinfo maps directories to git worktrees and answers whether a
// worktree is merged, by shelling out to git. Results are cached because one
// project can have dozens of worktrees and many processes share a cwd.
package gitinfo

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Erioluwa-dev/hobb/internal/model"
	"github.com/Erioluwa-dev/hobb/internal/pathkey"
)

type ownerResult struct {
	owner *model.Owner
	err   error
}

type mergeResult struct {
	merged bool
	base   string
	err    error
}

type baseResult struct {
	base string
	err  error
}

// Resolver is not safe for concurrent use.
type Resolver struct {
	owners map[string]ownerResult
	bases  map[string]baseResult
	merges map[string]mergeResult
}

func New() *Resolver {
	return &Resolver{
		owners: map[string]ownerResult{},
		bases:  map[string]baseResult{},
		merges: map[string]mergeResult{},
	}
}

// Owner returns the worktree containing path, or nil when path is not inside
// a repo. A file path or a path that no longer exists resolves through its
// nearest existing directory.
func (r *Resolver) Owner(path string) (*model.Owner, error) {
	dir := nearestDir(path)
	if dir == "" {
		return nil, nil
	}
	if res, ok := r.owners[dir]; ok {
		return res.owner, res.err
	}
	o, err := lookupOwner(dir)
	r.owners[dir] = ownerResult{o, err}
	return o, err
}

func lookupOwner(dir string) (*model.Owner, error) {
	out, err := git(dir, "rev-parse",
		"--show-toplevel", "--path-format=absolute", "--git-common-dir", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return nil, fmt.Errorf("run git: %w", err)
		}
		stderr := strings.TrimSpace(string(exitErr.Stderr))
		if notARepo(stderr) {
			return nil, nil
		}
		// Anything else (dubious ownership, a broken .git file) means the
		// directory may well be a repo we cannot read; reporting it as "not a
		// repo" would silently turn the process unattributed.
		return nil, fmt.Errorf("git in %s: %s", dir, cmp.Or(stderr, err.Error()))
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 {
		return nil, fmt.Errorf("git rev-parse in %s: unexpected output %q", dir, out)
	}
	worktree := filepath.Clean(filepath.FromSlash(strings.TrimSpace(lines[0])))
	// The common dir is <project>/.git for every worktree of a repo, which is
	// what groups worktrees under one project.
	project := filepath.Dir(filepath.Clean(filepath.FromSlash(strings.TrimSpace(lines[1]))))
	return &model.Owner{
		Worktree: worktree,
		Branch:   strings.TrimSpace(lines[2]),
		Project:  project,
		Main:     pathkey.Equal(worktree, project),
	}, nil
}

// Merged reports whether the worktree's HEAD is contained in its project's
// base branch and the worktree has no uncommitted changes. The base is
// resolved once per project; the answer is cached per worktree.
func (r *Resolver) Merged(o model.Owner) (bool, string, error) {
	if res, ok := r.merges[o.Worktree]; ok {
		return res.merged, res.base, res.err
	}
	res := r.merged(o)
	r.merges[o.Worktree] = res
	return res.merged, res.base, res.err
}

func (r *Resolver) merged(o model.Owner) mergeResult {
	base, err := r.base(o.Project)
	if err != nil {
		return mergeResult{err: err}
	}
	err = git(o.Worktree, "merge-base", "--is-ancestor", "HEAD", base).Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		// A fresh worktree with no commits of its own is also contained in
		// base. Uncommitted work is what tells live work from a leftover, and
		// stale feeds `kill --stale`, so a dirty worktree must not read as merged.
		out, err := git(o.Worktree, "status", "--porcelain").Output()
		if err != nil {
			return mergeResult{base: base, err: fmt.Errorf("status of %s: %w", o.Worktree, err)}
		}
		return mergeResult{merged: len(strings.TrimSpace(string(out))) == 0, base: base}
	case errors.As(err, &exitErr) && exitErr.ExitCode() == 1:
		return mergeResult{base: base}
	default:
		return mergeResult{base: base, err: fmt.Errorf("merge status of %s against %s: %w", o.Worktree, base, err)}
	}
}

func (r *Resolver) base(project string) (string, error) {
	if res, ok := r.bases[project]; ok {
		return res.base, res.err
	}
	base, err := lookupBase(project)
	r.bases[project] = baseResult{base, err}
	return base, err
}

func lookupBase(project string) (string, error) {
	out, err := git(project, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD").Output()
	if err == nil {
		if ref := strings.TrimSpace(string(out)); ref != "" {
			return ref, nil
		}
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return "", fmt.Errorf("run git: %w", err)
	}
	out, err = git(project, "for-each-ref", "--format=%(refname)", "refs/heads/main", "refs/heads/master").Output()
	if err != nil {
		if !errors.As(err, &exitErr) {
			return "", fmt.Errorf("run git: %w", err)
		}
		out = nil
	}
	hasMaster := false
	for _, ref := range strings.Split(string(out), "\n") {
		switch ref {
		case "refs/heads/main":
			return "main", nil
		case "refs/heads/master":
			hasMaster = true
		}
	}
	if hasMaster {
		return "master", nil
	}
	return "", fmt.Errorf("no base branch in %s (tried origin/HEAD, main, master)", project)
}

// WorktreeEntry is one record of `git worktree list --porcelain`.
type WorktreeEntry struct {
	Path string
	// Branch is the short branch name; empty when Detached or Bare.
	Branch   string
	Detached bool
	Bare     bool
	Prunable bool
}

// Worktrees lists every worktree of the repo containing dir, main first, or
// returns nil, nil when dir is not inside a repo.
func Worktrees(dir string) ([]WorktreeEntry, error) {
	out, err := git(dir, "worktree", "list", "--porcelain").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return nil, fmt.Errorf("run git: %w", err)
		}
		stderr := strings.TrimSpace(string(exitErr.Stderr))
		if notARepo(stderr) {
			return nil, nil
		}
		return nil, fmt.Errorf("git worktree list in %s: %s", dir, cmp.Or(stderr, err.Error()))
	}
	return parseWorktrees(string(out)), nil
}

func parseWorktrees(out string) []WorktreeEntry {
	var list []WorktreeEntry
	for line := range strings.Lines(out) {
		line = strings.TrimRight(line, "\r\n")
		key, val, _ := strings.Cut(line, " ")
		if key == "worktree" {
			list = append(list, WorktreeEntry{Path: filepath.Clean(filepath.FromSlash(val))})
			continue
		}
		if len(list) == 0 {
			continue
		}
		e := &list[len(list)-1]
		switch key {
		case "branch":
			e.Branch = strings.TrimPrefix(val, "refs/heads/")
		case "detached":
			e.Detached = true
		case "bare":
			e.Bare = true
		case "prunable":
			e.Prunable = true
		}
	}
	return list
}

// notARepo matches git's message for a directory with no repository at or
// above it. "not a git repository: <path>" without "(or any" is a broken
// .git file pointing nowhere, which is a real failure, so it does not match.
func notARepo(stderr string) bool {
	return strings.Contains(strings.ToLower(stderr), "not a git repository (or any")
}

// git builds a git command whose messages are in English, since notARepo
// reads them.
func git(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANGUAGE=C")
	return cmd
}

func nearestDir(path string) string {
	if path == "" {
		return ""
	}
	for {
		if st, err := os.Stat(path); err == nil && st.IsDir() {
			return path
		}
		parent := filepath.Dir(path)
		if parent == path {
			return ""
		}
		path = parent
	}
}
