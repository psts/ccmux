package taskq

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Git is the runner's view of git, faked in tests.
type Git interface {
	// Trunk names the branch a task builds from and merges back to.
	Trunk(repo string) (string, error)
	// AddWorktree makes path a worktree of repo on branch, creating the
	// branch from base when it does not exist yet. A path that is already
	// a worktree is kept as it is: a retried task carries on from its work.
	AddWorktree(repo, path, branch, base string) error
	// Unpushed counts the commits trunk has that its upstream lacks, as far
	// as repo last fetched, and names the upstream ("" for none).
	Unpushed(repo, trunk string) (n int, upstream string, err error)
}

// ExecGit runs the git binary.
type ExecGit struct{}

const (
	gitTimeout = time.Minute
	// removeTimeout is for removing a worktree: git deletes the folder
	// itself, and a JS repo's worktree holds a node_modules of a gigabyte
	// or two. At gitTimeout it was killed half way on a busy disk, leaving
	// a folder git no longer knew and a branch nobody deleted.
	removeTimeout = 10 * time.Minute
)

// errGitTimeout marks a git command stopped for taking too long.
var errGitTimeout = errors.New("git took too long")

func runGit(dir string, args ...string) (string, error) {
	return runGitFor(gitTimeout, dir, args...)
}

// runGitFor is runGit with its own time limit. A command stopped at the
// limit says so: git's own "signal: killed" names no cause.
func runGitFor(limit time.Duration, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil && ctx.Err() != nil {
		return "", fmt.Errorf("git %s took longer than %s and was stopped: %w", strings.Join(args, " "), limit, errGitTimeout)
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// gitYes runs a git command that answers by its exit code: 0 is yes, 1 is
// no, and anything else (a bad ref, a lock, a timeout) is an error, never
// read as no.
func gitYes(dir string, args ...string) (bool, error) {
	_, err := runGit(dir, args...)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	}
	return false, err
}

func branchExists(repo, branch string) (bool, error) {
	return gitYes(repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
}

// Trunk is dev where the repo has one (work happens on dev and only /ship
// goes to main), else main, else master, else the branch checked out.
func (ExecGit) Trunk(repo string) (string, error) {
	for _, b := range []string{"dev", "main", "master"} {
		ok, err := branchExists(repo, b)
		if err != nil {
			return "", err
		}
		if ok {
			return b, nil
		}
	}
	return runGit(repo, "symbolic-ref", "--short", "HEAD")
}

func (ExecGit) Unpushed(repo, trunk string) (int, string, error) {
	upstream, err := runGit(repo, "rev-parse", "--abbrev-ref", "--symbolic-full-name", trunk+"@{upstream}")
	if err != nil && strings.Contains(err.Error(), "no upstream") {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	count, err := runGit(repo, "rev-list", "--count", upstream+".."+trunk)
	if err != nil {
		return 0, upstream, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(count))
	return n, upstream, err
}

func unlinkPlaceholderFile(path string) error {
	err := syscall.Unlink(path)
	if err == nil || errors.Is(err, syscall.ENOENT) {
		return nil
	}
	if fi, serr := os.Lstat(path); serr == nil && fi.IsDir() {
		return nil
	}
	return err
}

// clearWorktreePlaceholder removes a 0-byte regular file at <repo>/.git/worktrees
// if a pre-v217 Standard-mode bwrap sandbox created one as a denyWrite mount point.
// Only acts when <repo>/.git is a real directory (never follows a redirected
// commondir or symlink) and uses syscall.Unlink so a directory is never removed.
func clearWorktreePlaceholder(repo string) error {
	dotGit := filepath.Join(repo, ".git")
	gfi, err := os.Lstat(dotGit)
	if err != nil || !gfi.IsDir() {
		return nil
	}
	wt := filepath.Join(dotGit, "worktrees")
	fi, err := os.Lstat(wt)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() != 0 {
		return nil
	}
	if err := unlinkPlaceholderFile(wt); err != nil {
		return fmt.Errorf("clearing sandbox placeholder %s: %w", wt, err)
	}
	return nil
}

func (ExecGit) AddWorktree(repo, path, branch, base string) error {
	if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := clearWorktreePlaceholder(repo); err != nil {
		return err
	}
	// A worktree folder deleted by hand is still registered with git, and
	// git refuses to add one at that path again until it is pruned.
	if _, err := runGit(repo, "worktree", "prune"); err != nil {
		return err
	}
	exists, err := branchExists(repo, branch)
	if err != nil {
		return err
	}
	if exists {
		_, err := runGit(repo, "worktree", "add", path, branch)
		return err
	}
	_, err = runGit(repo, "worktree", "add", "-b", branch, path, base)
	return err
}

// copyLocalSettings gives the worktree the repo's untracked Claude settings,
// which is where a repo turns its plugins and quality gates on. Without it
// a worker would build with none of the gates its human works under.
func copyLocalSettings(repo, worktree string) error {
	src := filepath.Join(repo, ".claude", "settings.local.json")
	dst := filepath.Join(worktree, ".claude", "settings.local.json")
	data, err := os.ReadFile(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
