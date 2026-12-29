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
	"time"
)

// MergeGit is the git a merge needs, faked in tests.
type MergeGit interface {
	// TrunkBlocked says why repo's trunk cannot be moved forward now (a
	// zero FolderBlock when it can): git is busy there, the trunk is
	// checked out in another worktree, or in the repo's own folder with
	// uncommitted changes there.
	TrunkBlocked(repo, trunk string) (FolderBlock, error)
	// Uncommitted lists what the worktree holds that is not committed ("" for
	// nothing): the merge takes commits only, so a check that passed on such
	// a file proves nothing about what lands.
	Uncommitted(worktree string) (string, error)
	// Rebase replays the worktree's branch onto trunk, undoing a clash, and
	// returns the commit it ended on: the one checked and merged.
	Rebase(worktree, trunk string) (string, error)
	// Moved says how the worktree differs from the commit rev the checks
	// were run on ("" for not at all): a new commit, or a tracked file
	// changed. The checks graded the folder, and only rev lands. A new
	// untracked file does not count: it never lands, and a check that writes
	// one (a report nobody ignored) would otherwise block the part for good.
	Moved(worktree, rev string) (string, error)
	// FastForward moves repo's trunk to rev, never rewriting it.
	FastForward(repo, rev, trunk string) error
	// ChangedUnder lists the files under dir that rev changes against trunk.
	ChangedUnder(repo, trunk, rev, dir string) ([]string, error)
	// Ahead counts the commits rev has that trunk lacks: 0 for work that
	// is in the trunk already (a person merged it by hand).
	Ahead(repo, trunk, rev string) (int, error)
	// RemoveWorktree removes a merged part's worktree and its branch.
	RemoveWorktree(repo, path, branch, trunk string) error
}

// localSettings is the file the runner copies into every worktree
// (copyLocalSettings); it is never the worker's work.
const localSettings = ".claude/settings.local.json"

// checkedOut names the branch the repo's own folder has checked out, ""
// for a detached HEAD. Any other failure is an error, never a guess: ""
// would read as "the trunk is not checked out here" and pick the path that
// moves the ref under the folder's feet.
func checkedOut(repo string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", repo, "symbolic-ref", "--short", "-q", "HEAD").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil // detached: no branch checked out
	}
	if err != nil {
		return "", fmt.Errorf("reading the branch checked out in %s: %w", repo, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// What holds a repo's folder against a merge (FolderBlock.Kind).
const (
	BlockLock        = "lock"        // git's index lock is there
	BlockElsewhere   = "elsewhere"   // the trunk is checked out in another worktree
	BlockUncommitted = "uncommitted" // the trunk is checked out with uncommitted changes
)

// FolderBlock is why a repo's own folder cannot take a merge now. The zero
// value is "it can".
type FolderBlock struct {
	Kind string
	Repo string // the repo's folder
	Why  string // said plainly, for a note
	// Lock and LockTime: the lock file and when it was last written
	// (BlockLock only).
	Lock     string
	LockTime time.Time
}

// Blocked reports whether there is a block at all.
func (b FolderBlock) Blocked() bool { return b.Why != "" }

func (ExecGit) TrunkBlocked(repo, trunk string) (FolderBlock, error) {
	if b, err := gitBusy(repo); err != nil || b.Blocked() {
		return b, err
	}
	if elsewhere, err := trunkElsewhere(repo, trunk); err != nil || elsewhere != "" {
		return FolderBlock{Kind: BlockElsewhere, Repo: repo, Why: elsewhere}, err
	}
	cur, err := checkedOut(repo)
	if err != nil || cur != trunk {
		return FolderBlock{}, err // another branch: the ref moves without touching anyone's files
	}
	out, err := runGit(repo, "status", "--porcelain", "--untracked-files=no")
	if err != nil || out == "" {
		return FolderBlock{}, err
	}
	return FolderBlock{Kind: BlockUncommitted, Repo: repo, Why: fmt.Sprintf("%s has uncommitted changes on %s", filepath.Base(repo), trunk)}, nil
}

// gitBusy names the repo's index lock when it exists: a git command is
// running there, or one crashed and left it. Either way every write fails
// until it is gone; ClearStaleLock removes one a crash left.
func gitBusy(repo string) (FolderBlock, error) {
	lock, err := LockPath(repo)
	if err != nil {
		return FolderBlock{}, err
	}
	fi, err := os.Lstat(lock)
	if err != nil {
		return FolderBlock{}, nil
	}
	return FolderBlock{
		Kind: BlockLock, Repo: repo, Lock: lock, LockTime: fi.ModTime(),
		Why: fmt.Sprintf("git is busy in %s (%s exists); if that lasts, a crashed git command left it: remove it once no git command is running", filepath.Base(repo), lock),
	}, nil
}

// trunkElsewhere names a worktree other than the repo's own folder that has
// trunk checked out: moving the ref under it would leave its files behind.
func trunkElsewhere(repo, trunk string) (string, error) {
	out, err := runGit(repo, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	path := ""
	for i, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok {
			path = p
			if i == 0 {
				path = "" // the first entry is the repo's own folder
			}
		}
		if line == "branch refs/heads/"+trunk && path != "" {
			return fmt.Sprintf("%s is checked out in %s", trunk, path), nil
		}
	}
	return "", nil
}

// Uncommitted asks git without its optional locks: a plain `git status`
// rewrites the index when a file's timestamp changed, under index.lock, and
// a thread's page asks this every few seconds while a merge runs
// (ReadBranchChanges). A merge's rebase that starts in that moment would
// fail on the lock and read as a clash that is not there.
func (ExecGit) Uncommitted(worktree string) (string, error) {
	out, err := runGit(worktree, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", err
	}
	var left []string
	for _, line := range strings.Split(out, "\n") {
		if line != "" && !strings.HasSuffix(line, " "+localSettings) && !sandboxPlaceholder(worktree, line) {
			left = append(left, strings.TrimSpace(line))
		}
	}
	return strings.Join(left, ", "), nil
}

// sandboxNames are the names the sandbox tool (srt) keeps a session from
// writing in its folder: its DANGEROUS_FILES and getDangerousDirectories().
var sandboxNames = map[string]bool{
	".gitconfig": true, ".gitmodules": true, ".bashrc": true, ".bash_profile": true,
	".zshrc": true, ".zprofile": true, ".profile": true, ".ripgreprc": true,
	".mcp.json": true, ".vscode": true, ".idea": true,
	".claude/commands": true, ".claude/agents": true,
}

// sandboxPlaceholder reports whether a line of git status is not work but
// what the sandbox put there: where one of its names does not exist it
// mounts over an empty read-only file, which stays until the session ends.
// A file with content, or one that can be written, is somebody's.
func sandboxPlaceholder(worktree, line string) bool {
	name, untracked := strings.CutPrefix(line, "?? ")
	if !untracked || !sandboxNames[name] {
		return false
	}
	fi, err := os.Lstat(filepath.Join(worktree, name))
	return err == nil && fi.Mode().IsRegular() && fi.Size() == 0 && fi.Mode().Perm()&0o222 == 0
}

func (ExecGit) Rebase(worktree, trunk string) (string, error) {
	if _, err := runGit(worktree, "rebase", trunk); err != nil {
		if _, abortErr := runGit(worktree, "rebase", "--abort"); abortErr != nil {
			return "", fmt.Errorf("its branch clashes with %s, and undoing the rebase failed, so its worktree is mid-rebase: %w (%v)", trunk, err, abortErr)
		}
		return "", rebaseClash{trunk: trunk, err: err}
	}
	return runGit(worktree, "rev-parse", "HEAD")
}

func (g ExecGit) Moved(worktree, rev string) (string, error) {
	head, err := runGit(worktree, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if head != rev {
		return "it has a commit the checks did not run on", nil
	}
	out, err := runGit(worktree, "status", "--porcelain", "--untracked-files=no")
	if err != nil || out == "" {
		return "", err
	}
	return "tracked files changed (" + cut(strings.ReplaceAll(out, "\n", ", "), 300) + "): a check rewrote them, or its worker kept going", nil
}

// FastForward merges in the repo's own folder when the trunk is checked out
// there (the folder is clean: TrunkBlocked said so); otherwise it moves the
// trunk ref alone, after checking it is a fast-forward, and only from the
// value it checked.
func (ExecGit) FastForward(repo, rev, trunk string) error {
	cur, err := checkedOut(repo)
	if err != nil {
		return err
	}
	if cur == trunk {
		_, err := runGit(repo, "merge", "--ff-only", rev)
		return err
	}
	old, err := runGit(repo, "rev-parse", "refs/heads/"+trunk)
	if err != nil {
		return err
	}
	ahead, err := gitYes(repo, "merge-base", "--is-ancestor", old, rev)
	if err != nil {
		return err
	}
	if !ahead {
		return fmt.Errorf("%s moved since the rebase; try the merge again", trunk)
	}
	_, err = runGit(repo, "update-ref", "refs/heads/"+trunk, rev, old)
	return err
}

// RemoveWorktree removes the worktree and then the branch, forcing
// neither. The local settings the runner copied in go first, when the repo
// does not track them; then git's own remove refuses a worktree with
// anything uncommitted (work written after the merge checked, say). The
// branch goes only when the trunk holds every commit on it: git's own safe
// delete judges against the folder's current branch instead, which is not
// the trunk when the folder sits on another branch.
//
// It can be asked again for a worktree it already removed (a tidy-up that
// was cut off and is run again): a folder that is gone is not an error, and
// what is left of the job, the branch, is finished.
func (ExecGit) RemoveWorktree(repo, path, branch, trunk string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if _, err := runGit(repo, "worktree", "prune"); err != nil {
			return fmt.Errorf("worktree gone, git's record of it not cleared: %w", err)
		}
		return dropMergedBranch(repo, branch, trunk)
	}
	if err := dropCopiedSettings(path); err != nil {
		return fmt.Errorf("kept: %w", err)
	}
	if _, err := runGitFor(removeTimeout, repo, "worktree", "remove", path); errors.Is(err, errGitTimeout) {
		return fmt.Errorf("left half removed: %w", err)
	} else if err != nil {
		return fmt.Errorf("kept, it holds uncommitted files: %w", err)
	}
	return dropMergedBranch(repo, branch, trunk)
}

// DropScratch removes a scratch worktree and its branch, forcing both: a
// side helper's copy (internal/threads side.go), whose files and commits
// are never merged and which its helper was told goes when it ends. A
// worktree that is gone already, or a branch that is, is done. An empty
// path is nothing to remove.
func DropScratch(repo, path, branch string) error {
	if path == "" {
		return nil
	}
	if _, err := os.Stat(path); err == nil {
		if _, err := runGitFor(removeTimeout, repo, "worktree", "remove", "--force", "--force", path); err != nil {
			return fmt.Errorf("scratch copy not removed: %w", err)
		}
	} else if _, err := runGit(repo, "worktree", "prune"); err != nil {
		return fmt.Errorf("scratch copy gone, git's record of it not cleared: %w", err)
	}
	if branch == "" {
		return nil
	}
	if has, err := branchExists(repo, branch); err != nil || !has {
		return err
	}
	if _, err := runGit(repo, "branch", "-D", branch); err != nil {
		return fmt.Errorf("scratch copy removed, branch %s not deleted: %w", branch, err)
	}
	return nil
}

// DropTaskWork removes a task part's worktree, branch, brief (<worktree>.md)
// and rebase mark, forcing the worktree and branch even if they hold
// uncommitted files or unmerged commits: used when a person cancels or deletes
// a task. A missing worktree, branch or file is not an error.
func DropTaskWork(repo, worktree, branch string) error {
	if worktree == "" {
		return nil
	}
	if err := DropScratch(repo, worktree, branch); err != nil {
		return err
	}
	for _, extra := range []string{worktree + ".md", RebaseMark(worktree)} {
		if err := os.Remove(extra); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("worktree removed, %s not removed: %w", filepath.Base(extra), err)
		}
	}
	return nil
}

// dropMergedBranch deletes a removed worktree's branch when the trunk holds
// every commit on it. A branch that is gone already is done.
func dropMergedBranch(repo, branch, trunk string) error {
	if has, err := branchExists(repo, branch); err == nil && !has {
		return nil
	}
	merged, err := gitYes(repo, "merge-base", "--is-ancestor", branch, trunk)
	if err != nil {
		return fmt.Errorf("worktree removed, branch %s kept: comparing it with %s failed: %w", branch, trunk, err)
	}
	if !merged {
		return fmt.Errorf("worktree removed, branch %s kept: it has commits %s does not", branch, trunk)
	}
	if _, err := runGit(repo, "branch", "-D", branch); err != nil {
		return fmt.Errorf("worktree removed, branch %s not deleted: %w", branch, err)
	}
	return nil
}

// dropCopiedSettings removes the local settings the runner copied into the
// worktree, unless the repo tracks that file: then it is the repo's own.
func dropCopiedSettings(path string) error {
	tracked, err := gitYes(path, "ls-files", "--error-unmatch", localSettings)
	if err != nil || tracked {
		return err
	}
	if err := os.Remove(filepath.Join(path, localSettings)); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(filepath.Join(path, ".claude")) // only when that left it empty
	return nil
}

func (ExecGit) Ahead(repo, trunk, rev string) (int, error) {
	out, err := runGit(repo, "rev-list", "--count", trunk+".."+rev)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// ChangedUnder lists the files under dir that differ between trunk and rev:
// a rename as both its paths, names as they are (unquoted).
func (ExecGit) ChangedUnder(repo, trunk, rev, dir string) ([]string, error) {
	out, err := runGit(repo, "diff", "--name-only", "--no-renames", "-z", trunk, rev, "--", dir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}
