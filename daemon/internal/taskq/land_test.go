package taskq

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func runGitTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
}

// A builder that committed on a detached HEAD inside its worktree leaves
// w.Branch at 0 commits ahead of trunk while HEAD is ahead. BlockOf must check
// the worktree's HEAD so a dirty trunk blocks immediately instead of bouncing
// through prepare -> trunksBlocked in a loop.
func TestLander_BlockOfDetachedHEADWithDirtyTrunk(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	repo := filepath.Join(root, "app")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, repo, "add", "f.txt")
	runGitTest(t, repo, "commit", "-q", "-m", "init")

	wt := filepath.Join(root, "wt-1")
	runGitTest(t, repo, "worktree", "add", "-q", "-b", "task/1-detached", wt, "main")

	// Dirty the trunk folder so TrunkBlocked returns BlockUncommitted.
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := ExecGit{}
	l := Lander{Git: g, MergeGit: g, Tag: "test"}
	w := Work{RepoPath: repo, Worktree: wt, Branch: "task/1-detached", Label: "#1"}

	// With 0 commits ahead on HEAD, dirty trunk does not block.
	if b := l.BlockOf([]Work{w}); b.Blocked() {
		t.Fatalf("0 commits ahead should not block on dirty trunk, got %+v", b)
	}

	// Detach HEAD in the worktree and commit: task/1-detached stays at 0 ahead,
	// while worktree HEAD is 1 commit ahead of main.
	runGitTest(t, wt, "checkout", "-q", "--detach", "HEAD")
	if err := os.WriteFile(filepath.Join(wt, "work.txt"), []byte("done\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, wt, "add", "work.txt")
	runGitTest(t, wt, "commit", "-q", "-m", "detached commit")

	b := l.BlockOf([]Work{w})
	if !b.Blocked() || b.Kind != BlockUncommitted {
		t.Fatalf("detached HEAD commit with dirty trunk: got %+v, want BlockUncommitted", b)
	}
}
