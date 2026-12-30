package walls

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repoWithWorktree makes a real repo with one commit and one worktree.
func repoWithWorktree(t *testing.T) (repo, worktree string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	repo, worktree = filepath.Join(dir, "repo"), filepath.Join(dir, "wt", "task-1")
	git := func(in string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = in
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(repo, "init", "-q", "-b", "main")
	git(repo, "commit", "-q", "--allow-empty", "-m", "init")
	git(repo, "worktree", "add", "-q", "-b", "task/1", worktree)
	return repo, worktree
}

func TestAWorktreesGitDataIsFoundWithoutRunningGit(t *testing.T) {
	repo, worktree := repoWithWorktree(t)
	got, err := GitOf(worktree)
	if err != nil {
		t.Fatal(err)
	}
	if got.Common != filepath.Join(repo, ".git") || got.Dir != filepath.Join(repo, ".git", "worktrees", "task-1") {
		t.Fatalf("worktree: %+v", got)
	}
	own, err := GitOf(repo)
	if err != nil || own.Dir != own.Common || own.Dir != filepath.Join(repo, ".git") {
		t.Fatalf("repo: %+v %v", own, err)
	}
	if _, err := GitOf(t.TempDir()); err == nil {
		t.Fatal("a folder with no .git is not a git folder")
	}
}

func TestASessionIsWalledIntoItsWorktreeAndTheNarrowPartsOfGit(t *testing.T) {
	repo, worktree := repoWithWorktree(t)
	var p Plan
	if err := p.WorktreeWalls(worktree); err != nil {
		t.Fatal(err)
	}
	dot := filepath.Join(repo, ".git")
	entry := filepath.Join(dot, "worktrees", "task-1")
	for _, want := range []string{worktree, entry, filepath.Join(dot, "objects"), filepath.Join(dot, "refs")} {
		if !slices.Contains(p.Write, want) {
			t.Errorf("not opened: %s (%v)", want, p.Write)
		}
	}
	for _, never := range []string{dot, repo, filepath.Join(dot, "hooks"), filepath.Join(dot, "config")} {
		if slices.Contains(p.Write, never) || slices.Contains(p.Caches, never) {
			t.Errorf("%s must stay closed: opening it lets the session plant what runs outside the walls", never)
		}
	}
	for _, want := range []string{filepath.Join(dot, "hooks"), filepath.Join(dot, "config")} {
		if !slices.Contains(p.Outside, want) {
			t.Errorf("the check must try %s: %v", want, p.Outside)
		}
	}
	for _, want := range []string{filepath.Join(worktree, ".git"), filepath.Join(entry, "commondir"), filepath.Join(entry, "gitdir")} {
		if !slices.Contains(p.Sealed, want) {
			t.Errorf("%s says where the worktree's git data is and must be sealed: %v", want, p.Sealed)
		}
	}
	if err := p.Validate(); err != nil && !strings.Contains(err.Error(), "temporary folder") {
		t.Fatal(err) // the test's own folders are under /tmp, which is all Validate may say
	}
}

func TestASessionIsNeverWalledIntoARepoItself(t *testing.T) {
	repo, _ := repoWithWorktree(t)
	var p Plan
	if err := p.WorktreeWalls(repo); err == nil {
		t.Fatal("a repo's own folder is not a worktree")
	}
}

func TestAJobsRepoIsOpenWithItsHooksAndConfigSealed(t *testing.T) {
	repo, _ := repoWithWorktree(t)
	dot := filepath.Join(repo, ".git")
	if err := os.RemoveAll(filepath.Join(dot, "hooks")); err != nil {
		t.Fatal(err)
	}
	var p Plan
	if err := p.RepoWalls(repo); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.Write, repo) || !slices.Contains(p.Write, dot) {
		t.Errorf("the repo and its .git (a mount of its own) are opened: %v", p.Write)
	}
	if !slices.Contains(p.Sealed, filepath.Join(dot, "hooks")) || !slices.Contains(p.Sealed, filepath.Join(dot, "config")) || !slices.Contains(p.Sealed, filepath.Join(dot, "commondir")) {
		t.Errorf("sealed: %v", p.Sealed)
	}
	if _, err := os.Stat(filepath.Join(dot, "hooks")); err != nil {
		t.Errorf("a missing hooks folder is made, so it can be sealed and not made by the job: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dot, "commondir")); err != nil || strings.TrimSpace(string(got)) != "." {
		t.Errorf("commondir = %q %v, want '.'", got, err)
	}
}

func TestGitOfRejectsSymlinksRedirectsAndArbitraryTargets(t *testing.T) {
	realRepo, _ := repoWithWorktree(t)

	// 1. Symlinked .git (valid or dangling) is rejected.
	symRepo := filepath.Join(t.TempDir(), "sym-repo")
	if err := os.MkdirAll(symRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(realRepo, ".git"), filepath.Join(symRepo, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := GitOf(symRepo); err == nil {
		t.Fatal("symlinked .git must be rejected")
	}

	// 2. Main repo with redirecting .git/commondir is rejected.
	redirRepo := filepath.Join(t.TempDir(), "redir-repo")
	if err := os.MkdirAll(filepath.Join(redirRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(redirRepo, ".git", "commondir"), []byte("../evil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := GitOf(redirRepo); err == nil {
		t.Fatal("redirecting .git/commondir on main repo must be rejected")
	}

	// 3. gitdir: pointing to an arbitrary non-git host directory is rejected.
	fakeTarget := filepath.Join(t.TempDir(), "not-a-git-dir")
	if err := os.MkdirAll(fakeTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	craftRepo := filepath.Join(t.TempDir(), "crafted")
	if err := os.MkdirAll(craftRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(craftRepo, ".git"), []byte("gitdir: "+fakeTarget+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := GitOf(craftRepo); err == nil {
		t.Fatal("gitdir pointing to arbitrary non-git dir must be rejected")
	}

	// 4. Separate-git-dir (standalone git dir with HEAD + objects) succeeds and seals <repo>/.git.
	sepGit := filepath.Join(t.TempDir(), "sep-git")
	if err := os.MkdirAll(filepath.Join(sepGit, "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sepGit, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sepRepo := filepath.Join(t.TempDir(), "sep-repo")
	if err := os.MkdirAll(sepRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sepRepo, ".git"), []byte("gitdir: "+sepGit+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g, err := GitOf(sepRepo)
	if err != nil || g.Dir != sepGit || g.Common != sepGit {
		t.Fatalf("separate-git-dir GitOf = %+v %v", g, err)
	}
	deny, err := SrtRepoStandardDenyWrite(sepRepo)
	if err != nil {
		t.Fatalf("separate-git-dir SrtRepoStandardDenyWrite: %v", err)
	}
	for _, want := range []string{filepath.Join(sepRepo, ".git"), filepath.Join(sepGit, "commondir"), filepath.Join(sepGit, "worktrees")} {
		if !slices.Contains(deny, want) {
			t.Errorf("separate-git-dir denyWrite missing %s: %v", want, deny)
		}
	}
	var p Plan
	if err := p.RepoWalls(sepRepo); err != nil {
		t.Fatalf("separate-git-dir RepoWalls: %v", err)
	}
	if !slices.Contains(p.Sealed, filepath.Join(sepRepo, ".git")) || !slices.Contains(p.Sealed, filepath.Join(sepGit, "commondir")) {
		t.Errorf("separate-git-dir RepoWalls sealed missing .git or commondir: %v", p.Sealed)
	}
}

func TestTheCachesBehindWallsAreNotThePersonsOwn(t *testing.T) {
	home, root := t.TempDir(), filepath.Join(t.TempDir(), "walled-caches")
	for _, dir := range []string{filepath.Join(home, ".cache"), filepath.Join(home, "go", "pkg", "mod")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var p Plan
	if err := p.ApartCaches(home, root); err != nil {
		t.Fatal(err)
	}
	if len(p.Apart) != 2 {
		t.Fatalf("one for each cache this host has (it has no ~/.npm): %+v", p.Apart)
	}
	want := map[string]string{filepath.Join(home, ".cache"): filepath.Join(root, ".cache"), filepath.Join(home, "go", "pkg", "mod"): filepath.Join(root, "go_pkg_mod")}
	for _, a := range p.Apart {
		if want[a.To] != a.From {
			t.Errorf("%s stands apart in %s, want %s", a.To, a.From, want[a.To])
		}
		if fi, err := os.Stat(a.From); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s is made, and this user's alone: %v %v", a.From, fi, err)
		}
	}
	if len(p.Caches) != 0 || len(p.Write) != 0 {
		t.Fatalf("the person's caches are not opened: %+v", p)
	}
	// The same folders the second time: every walled unit shares them.
	var again Plan
	if err := again.ApartCaches(home, root); err != nil || len(again.Apart) != 2 || again.Apart[0] != p.Apart[0] {
		t.Fatalf("a second unit gets the same folders: %+v %v", again.Apart, err)
	}
}

// git reads .git/commondir at every command, so half a file there breaks the
// person's repo: a write that fails must leave no trace.
func TestAFileIsPlacedWholeOrNotAtAll(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	names := func() (out []string) {
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			out = append(out, e.Name())
		}
		return out
	}
	full := errors.New("no space left on device")
	err = placeWhole(root, "commondir", func(f *os.File) error {
		f.WriteString(".")
		return full
	})
	if !errors.Is(err, full) || len(names()) != 0 {
		t.Fatalf("a failed write: %v, left %v", err, names())
	}
	text := func(s string) func(*os.File) error {
		return func(f *os.File) error { _, err := f.WriteString(s); return err }
	}
	if err := placeWhole(root, "commondir", text(".\n")); err != nil {
		t.Fatal(err)
	}
	// One that is there is somebody's: it keeps its content.
	if err := placeWhole(root, "commondir", text("other")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "commondir"))
	if string(got) != ".\n" || err != nil || !slices.Equal(names(), []string{"commondir"}) {
		t.Fatalf("commondir = %q %v, folder holds %v", got, err, names())
	}
}
