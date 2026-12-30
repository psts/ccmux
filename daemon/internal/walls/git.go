package walls

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Git is where a folder's git data lives. For a repo's own folder both are
// its .git; for a worktree, Dir is the worktree's own entry
// (<repo>/.git/worktrees/<name>) and Common the repo's .git, which every
// worktree of the repo shares.
type Git struct{ Dir, Common string }

// validateMainCommonDir ensures a real git common directory does not carry a
// symlinked, non-regular, or redirecting commondir file.
func validateMainCommonDir(dot string) error {
	cd := filepath.Join(dot, "commondir")
	fi, err := os.Lstat(cd)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", cd)
	}
	target, err := pointer(cd, "", dot)
	if err != nil {
		return err
	}
	if filepath.Clean(target) != filepath.Clean(dot) {
		return fmt.Errorf("%s redirects git common dir to %s", cd, target)
	}
	return nil
}

// validateGitDir verifies that a gitdir:/commondir target is a real directory
// (never a symlink) containing a regular HEAD file (and objects/ when common).
func validateGitDir(dir string, requireObjects bool) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("git folder %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("git folder %s is not a real directory", dir)
	}
	hfi, err := os.Lstat(filepath.Join(dir, "HEAD"))
	if err != nil || !hfi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a valid git folder (missing regular HEAD)", dir)
	}
	if requireObjects {
		ofi, err := os.Lstat(filepath.Join(dir, "objects"))
		if err != nil || !ofi.IsDir() {
			return fmt.Errorf("%s is not a valid git common folder (missing objects dir)", dir)
		}
	}
	return nil
}

func gitOfPointer(folder, dot string) (Git, error) {
	dir, err := pointer(dot, "gitdir: ", folder)
	if err != nil {
		return Git{}, err
	}
	if err := validateGitDir(dir, false); err != nil {
		return Git{}, err
	}
	cdPath := filepath.Join(dir, "commondir")
	cfi, err := os.Lstat(cdPath)
	if errors.Is(err, os.ErrNotExist) {
		if err := validateGitDir(dir, true); err != nil {
			return Git{}, err
		}
		return Git{Dir: dir, Common: dir}, nil
	}
	if err != nil {
		return Git{}, err
	}
	if !cfi.Mode().IsRegular() {
		return Git{}, fmt.Errorf("%s is not a regular file", cdPath)
	}
	common, err := pointer(cdPath, "", dir)
	if err != nil {
		return Git{}, err
	}
	if err := validateGitDir(common, true); err != nil {
		return Git{}, err
	}
	if err := validateMainCommonDir(common); err != nil {
		return Git{}, err
	}
	return Git{Dir: dir, Common: common}, nil
}

// placeWhole makes the file name in root with all of its content or not at
// all: a full disk or a stop midway leaves nothing under that name. One that
// is there already, or that another start places first, is left as it is.
func placeWhole(root *os.Root, name string, write func(*os.File) error) error {
	tmp := fmt.Sprintf("%s.ccmux-%d-%d", name, os.Getpid(), time.Now().UnixNano())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	if err := errors.Join(write(f), f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("%s was not written: %w", filepath.Join(root.Name(), name), err)
	}
	if err := root.Link(tmp, name); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// ensureGitMainCommonDir ensures <gitCommon>/commondir exists as a regular
// file pointing to "." so sealing it read-only prevents a walled session from
// redirecting host git commands via a crafted commondir file while keeping
// every git command working cleanly (an empty 0-byte commondir breaks git).
func ensureGitMainCommonDir(gitCommon string) (string, error) {
	root, err := os.OpenRoot(gitCommon)
	if err != nil {
		return "", err
	}
	defer root.Close()
	_, err = root.Lstat("commondir")
	if errors.Is(err, os.ErrNotExist) {
		err = placeWhole(root, "commondir", func(f *os.File) error {
			_, werr := f.WriteString(".\n")
			return werr
		})
	}
	if err != nil {
		return "", err
	}
	if err := validateMainCommonDir(gitCommon); err != nil {
		return "", err
	}
	return filepath.Join(gitCommon, "commondir"), nil
}

// GitOf reads where folder's git data lives from the files git itself
// follows (the .git file of a worktree and its commondir), without running
// git: the answer names what gets walled, so it must not depend on a
// config the walled work could have changed.
func GitOf(folder string) (Git, error) {
	dot := filepath.Join(folder, ".git")
	fi, err := os.Lstat(dot)
	if err != nil {
		return Git{}, fmt.Errorf("%s is not a git folder: %w", folder, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return Git{}, fmt.Errorf("%s is a symlink, which walls refuse to follow", dot)
	}
	if fi.IsDir() {
		if err := validateMainCommonDir(dot); err != nil {
			return Git{}, err
		}
		return Git{Dir: dot, Common: dot}, nil
	}
	if !fi.Mode().IsRegular() {
		return Git{}, fmt.Errorf("%s is neither a directory nor a regular file", dot)
	}
	return gitOfPointer(folder, dot)
}

// pointer reads a one-line file that names a folder, after prefix, and
// resolves a relative name against base.
func pointer(file, prefix, base string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	line, ok := strings.CutPrefix(strings.TrimSpace(string(b)), prefix)
	if !ok || line == "" {
		return "", fmt.Errorf("%s does not name a git folder", file)
	}
	if !filepath.IsAbs(line) {
		line = filepath.Join(base, line)
	}
	return filepath.Clean(line), nil
}

// WorktreeWalls opens a worktree for the session that works in it: the
// worktree, and of the repo's .git only what a commit, a rebase and a
// stash write (the objects, the refs, their logs and the worktree's own
// entry). The rest of .git stays read-only, and with it everything that
// would run later outside the walls: the hooks, and the config (hooksPath,
// fsmonitor and filter commands live there). The three files that say
// where the worktree's git data is are sealed too: repointed, they would
// lead the next git command in the worktree (the daemon's own) to a config
// of the session's making.
//
// packed-refs is not opened: git replaces that file through a rename in
// .git itself, never in place, so only all of .git would do. What needs it
// (deleting a packed branch, a gc) is not a session's work.
func (p *Plan) WorktreeWalls(worktree string) error {
	git, err := GitOf(worktree)
	if err != nil {
		return err
	}
	if git.Dir == git.Common {
		return fmt.Errorf("%s is a repo's own folder, not a worktree: a session is walled into a worktree only", worktree)
	}
	p.Write = append(p.Write, worktree, git.Dir, filepath.Join(git.Common, "objects"), filepath.Join(git.Common, "refs"))
	p.Caches = append(p.Caches, filepath.Join(git.Common, "logs"))
	p.Sealed = append(p.Sealed, existing(filepath.Join(worktree, ".git"), filepath.Join(git.Dir, "commondir"), filepath.Join(git.Dir, "gitdir"))...)
	p.Outside = append(p.Outside, existing(filepath.Join(git.Common, "hooks"), filepath.Join(git.Common, "config"))...)
	return nil
}

// RepoWalls opens a repo's own folder for a job that lands work in it (a
// fast-forward rewrites its files, and removing a merged worktree rewrites
// .git), with the hooks and the config sealed. The repo's .git is named as
// a folder of its own: that makes it a mount of its own, which cannot be
// renamed out of the way to put another .git in its place.
func (p *Plan) RepoWalls(repo string) error {
	git, err := GitOf(repo)
	if err != nil {
		return err
	}
	hooks := filepath.Join(git.Common, "hooks")
	if err := ensureGitSealedDir(hooks); err != nil {
		return fmt.Errorf("%s has no hooks folder to seal, and none could be made: %w", repo, err)
	}
	commondir, err := ensureGitMainCommonDir(git.Common)
	if err != nil {
		return fmt.Errorf("%s has no commondir file to seal, and none could be made: %w", repo, err)
	}
	p.Write = append(p.Write, repo, git.Common)
	p.Sealed = append(p.Sealed, hooks, commondir)
	p.Sealed = append(p.Sealed, existing(filepath.Join(git.Common, "config"))...)
	if filepath.Clean(git.Dir) != filepath.Clean(filepath.Join(repo, ".git")) {
		p.Sealed = append(p.Sealed, filepath.Join(repo, ".git"))
	}
	return nil
}

// existing keeps the paths that are there: systemd fails a unit on a
// sealed path that is missing, and the check cannot try a write at one.
func existing(paths ...string) []string {
	var out []string
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			out = append(out, path)
		}
	}
	return out
}

// Existing is the folders of paths that are there, for a list systemd must
// find whole (Plan.Write).
func Existing(paths []string) []string { return existing(paths...) }

// Caches are the folders under home a check writes besides its own work,
// on any host that has them. Traced on a real run of this repo's checks
// behind walls (2026-11-19, strace, every write refused as read-only): the
// Go build and module caches and ~/.cache, with npm's cache beside them.
// What was still refused and is left closed, since nothing failed on it:
// Go's telemetry counters (~/.config/go), the shell's history, and a hook
// trace under ~/Library. ~/go/bin is not in the list: it is on the PATH,
// so what lands there runs later, outside the walls.
func Caches(home string) []string {
	return []string{
		filepath.Join(home, ".cache"),
		filepath.Join(home, "go", "pkg", "mod"),
		filepath.Join(home, ".npm"),
	}
}

// ApartCaches gives the plan's unit the caches under home, but not the
// person's own: in the place of each one that is there it sees a folder
// under root, which every walled unit shares and nothing outside the walls
// reads. The folders are made here.
//
// The person's caches hold what their other sessions run and build from:
// the Python environment an MCP server starts in (~/.cache/uv, seen on
// this host), browsers a test drives, compiled Go packages a later build
// links. A walled unit that could write them would run code outside its
// walls, as surely as through a git hook. The price is one cold cache: the
// first walled build compiles and downloads everything, the ones after it
// do not.
func (p *Plan) ApartCaches(home, root string) error {
	for _, cache := range existing(Caches(home)...) {
		rel, err := filepath.Rel(home, cache)
		if err != nil {
			return err
		}
		from := filepath.Join(root, strings.ReplaceAll(rel, string(filepath.Separator), "_"))
		if err := os.MkdirAll(from, 0o700); err != nil {
			return fmt.Errorf("a cache of the walled units' own for %s: %w", cache, err)
		}
		p.Apart = append(p.Apart, Apart{From: from, To: cache})
	}
	return nil
}
