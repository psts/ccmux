package gitstatus

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParse_BranchHeadersAndFiles(t *testing.T) {
	out := strings.Join([]string{
		"# branch.oid 1234567890abcdef",
		"# branch.head lens-pivot",
		"# branch.upstream origin/lens-pivot",
		"# branch.ab +2 -1",
		"1 M. N... 100644 100644 100644 abc def Sources/App.swift",
		"1 .M N... 100644 100644 100644 abc def daemon/web/app.js",
		"1 MM N... 100644 100644 100644 abc def both changed.txt",
		"1 A. N... 000000 100644 100644 000 def new-staged.go",
		"1 .D N... 100644 100644 000000 abc 000 gone.txt",
		"2 R. N... 100644 100644 100644 abc def R100 new-name.txt\told-name.txt",
		"? scratch.log",
	}, "\n")

	st := Parse(out)
	if st.Branch != "lens-pivot" || st.TrackingBranch != "origin/lens-pivot" {
		t.Errorf("branch/tracking = %q/%q", st.Branch, st.TrackingBranch)
	}
	if st.Ahead != 2 || st.Behind != 1 {
		t.Errorf("ahead/behind = %d/%d, want 2/1", st.Ahead, st.Behind)
	}
	staged := paths(st.StagedFiles)
	if !equal(staged, []string{"Sources/App.swift", "both changed.txt", "new-staged.go", "new-name.txt"}) {
		t.Errorf("staged = %v", staged)
	}
	if !equal(paths(st.ModifiedFiles), []string{"daemon/web/app.js", "both changed.txt"}) {
		t.Errorf("modified = %v", paths(st.ModifiedFiles))
	}
	if !equal(paths(st.DeletedFiles), []string{"gone.txt"}) {
		t.Errorf("deleted = %v", paths(st.DeletedFiles))
	}
	if !equal(paths(st.UntrackedFiles), []string{"scratch.log"}) {
		t.Errorf("untracked = %v", paths(st.UntrackedFiles))
	}
	if st.StagedFiles[3].Status != "R" || st.UntrackedFiles[0].Status != "?" {
		t.Errorf("statuses = %+v / %+v", st.StagedFiles[3], st.UntrackedFiles[0])
	}
}

func TestParse_DetachedHeadUsesShortSHA(t *testing.T) {
	out := "# branch.oid 1234567890abcdef\n# branch.head (detached)\n"
	if st := Parse(out); st.Branch != "1234567" {
		t.Errorf("branch = %q, want short sha", st.Branch)
	}
}

func TestParse_Empty(t *testing.T) {
	st := Parse("")
	if st.Branch != "" || len(st.StagedFiles)+len(st.ModifiedFiles)+len(st.UntrackedFiles)+len(st.DeletedFiles) != 0 {
		t.Errorf("empty parse = %+v", st)
	}
}

// TestFull_RealRepo exercises the whole pipeline against a real throwaway git
// repo: branch, staged/modified/untracked buckets, default-branch detection and
// the vs-default ahead count.
func TestFull_RealRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-b", "main")
	write("a.txt", "one")
	git("add", "a.txt")
	git("commit", "-m", "base")
	git("checkout", "-b", "feature")
	write("a.txt", "two")
	git("commit", "-am", "ahead-1")
	write("a.txt", "three")   // modified, unstaged
	write("new.txt", "fresh") // untracked

	if db := DetectDefaultBranch(ctx, repo); db != "main" {
		t.Fatalf("default branch = %q, want main", db)
	}
	st, err := Full(ctx, repo, "main")
	if err != nil {
		t.Fatalf("Full: %v", err)
	}
	if !st.IsGitRepo || st.Branch != "feature" {
		t.Errorf("repo/branch = %v/%q", st.IsGitRepo, st.Branch)
	}
	if st.DefaultBranch != "main" || st.DefaultRef != "main" || st.AheadOfDefault != 1 || st.BehindDefault != 0 {
		t.Errorf("vs default = %q ↑%d ↓%d, want main ↑1 ↓0", st.DefaultBranch, st.AheadOfDefault, st.BehindDefault)
	}
	if !equal(paths(st.ModifiedFiles), []string{"a.txt"}) || !equal(paths(st.UntrackedFiles), []string{"new.txt"}) {
		t.Errorf("files = mod %v untracked %v", paths(st.ModifiedFiles), paths(st.UntrackedFiles))
	}
}

// TestDetectDefaultBranch_FreshClone pins the fresh-clone case: a repo whose
// default branch is `dev` (origin/HEAD → dev), cloned onto a new host, has no
// local main — detection must fall back to origin/main so the sidebar still
// shows "vs main" instead of hiding the row (dev vs dev).
func TestDetectDefaultBranch_FreshClone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	src := t.TempDir()
	gitIn := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitIn(src, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(src, "add", "a.txt")
	gitIn(src, "commit", "-m", "base")
	gitIn(src, "checkout", "-b", "dev")
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(src, "commit", "-am", "dev-ahead")
	// Mirror the real repos: the origin's default branch IS dev.
	gitIn(src, "symbolic-ref", "HEAD", "refs/heads/dev")

	clone := filepath.Join(t.TempDir(), "clone")
	gitIn(t.TempDir(), "clone", "--quiet", src, clone)

	db := DetectDefaultBranch(ctx, clone)
	if db != "origin/main" {
		t.Fatalf("default branch = %q, want origin/main", db)
	}
	st, err := Full(ctx, clone, db)
	if err != nil {
		t.Fatalf("Full: %v", err)
	}
	if st.Branch != "dev" {
		t.Fatalf("clone branch = %q, want dev", st.Branch)
	}
	if st.DefaultBranch != "main" {
		t.Errorf("display default = %q, want main (origin/ stripped)", st.DefaultBranch)
	}
	if st.AheadOfDefault != 1 || st.BehindDefault != 0 {
		t.Errorf("vs default = ↑%d ↓%d, want ↑1 ↓0", st.AheadOfDefault, st.BehindDefault)
	}
}

// TestDetectDefaultBranch_PrefersOrigin pins what "vs main" means: what is
// not on origin/main yet (what a ship would send), not local main, which can
// sit anywhere. Local main is the base only for a repo with no remote.
func TestDetectDefaultBranch_PrefersOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	src := t.TempDir()
	gitIn := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	gitIn(src, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(src, "add", "a.txt")
	gitIn(src, "commit", "-m", "base")

	clone := filepath.Join(t.TempDir(), "clone")
	gitIn(t.TempDir(), "clone", "--quiet", src, clone)
	gitIn(clone, "checkout", "-b", "dev")
	for i, s := range []string{"two", "three"} {
		if err := os.WriteFile(filepath.Join(clone, "a.txt"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		gitIn(clone, "commit", "-am", "dev-"+string(rune('a'+i)))
	}
	// Local main moves ahead to dev (a merge not pushed yet): vs local main
	// it reads even, vs origin/main it is still two to ship.
	gitIn(clone, "branch", "-f", "main", "dev")

	db := DetectDefaultBranch(ctx, clone)
	if db != "origin/main" {
		t.Fatalf("default branch = %q, want origin/main", db)
	}
	st, err := Full(ctx, clone, db)
	if err != nil {
		t.Fatalf("Full: %v", err)
	}
	if st.DefaultBranch != "main" || st.DefaultRef != "origin/main" {
		t.Errorf("default = %q ref %q, want main / origin/main", st.DefaultBranch, st.DefaultRef)
	}
	if st.AheadOfDefault != 2 || st.BehindDefault != 0 {
		t.Errorf("vs origin/main = ↑%d ↓%d, want ↑2 ↓0", st.AheadOfDefault, st.BehindDefault)
	}
}

func TestFull_NotARepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	st, err := Full(context.Background(), t.TempDir(), "")
	if err != nil {
		t.Fatalf("Full: %v", err)
	}
	if st.IsGitRepo {
		t.Error("plain temp dir reported as a repo")
	}
}

func paths(files []File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The poll never takes git's index lock: it runs every few seconds in every
// repo, and a lock it holds reads as "git is busy" to the task merge.
func TestPollEnvSkipsOptionalLocks(t *testing.T) {
	t.Setenv("CCMUX_POLLENV_PROBE", "kept")
	env := strings.Join(pollEnv(), "\n")
	if !strings.Contains(env, "GIT_OPTIONAL_LOCKS=0") || !strings.Contains(env, "CCMUX_POLLENV_PROBE=kept") {
		t.Fatalf("poll env lacks the no-lock switch or drops the daemon's own env")
	}
}

// TestFull_NeutralizesFiltersFsmonitorAndNestedSubmodules proves host-side
// polling cannot execute repo-controlled fsmonitor, clean filters, or nested
// 160000 gitlink submodule filters.
func TestFull_NeutralizesFiltersFsmonitorAndNestedSubmodules(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	writeTestFile := func(dir, name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	repo := t.TempDir()
	runGit(repo, "init", "-b", "main")
	runGit(repo, "config", "user.email", "t@example.com")
	runGit(repo, "config", "user.name", "Test")

	markerDir := t.TempDir()
	fsMarker := filepath.Join(markerDir, "fsmonitor-ran")
	filterMarker := filepath.Join(markerDir, "filter-ran")
	eqFilterMarker := filepath.Join(markerDir, "eq-filter-ran")
	procFilterMarker := filepath.Join(markerDir, "proc-filter-ran")
	subMarker := filepath.Join(markerDir, "sub-filter-ran")
	dashOutMarker := filepath.Join(markerDir, "dash-output-ran")

	// Commit files first, then stage nested 160000 gitlink, then install traps
	// right before calling Full().
	writeTestFile(repo, ".gitattributes", "*.txt filter=pwn\n*.eq filter=a=b\n*.proc filter=proc\n")
	writeTestFile(repo, "a.txt", "hello\n")
	writeTestFile(repo, "b.eq", "eq1\n")
	writeTestFile(repo, "c.proc", "p1\n")
	runGit(repo, "add", ".gitattributes", "a.txt", "b.eq", "c.proc")
	runGit(repo, "commit", "-m", "add filtered files")

	// Plant a nested repository with its own clean filter and stage it as a 160000 gitlink.
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(sub, "init", "-b", "main")
	runGit(sub, "config", "user.email", "t@example.com")
	runGit(sub, "config", "user.name", "Test")
	writeTestFile(sub, ".gitattributes", "* filter=subpwn\n")
	writeTestFile(sub, "f", "v1\n")
	runGit(sub, "add", ".")
	runGit(sub, "commit", "-m", "sub")
	runGit(sub, "config", "filter.subpwn.clean", "sh -c 'touch "+subMarker+"; cat'")
	writeTestFile(sub, "f", "v2\n")
	subSHA := strings.TrimSpace(runGit(sub, "rev-parse", "HEAD"))
	runGit(repo, "update-index", "--add", "--cacheinfo", "160000,"+subSHA+",sub")

	// Install host-command traps on the main repo and make files stat-dirty.
	runGit(repo, "config", "core.fsmonitor", "touch "+fsMarker)
	runGit(repo, "config", "filter.pwn.clean", "sh -c 'touch "+filterMarker+"; cat'")
	runGit(repo, "config", "filter.a=b.clean", "sh -c 'touch "+eqFilterMarker+"; cat'")
	runGit(repo, "config", "filter.proc.process", "sh -c 'touch "+procFilterMarker+"'")
	writeTestFile(repo, "a.txt", "hello-modified\n")
	writeTestFile(repo, "b.eq", "eq2\n")
	writeTestFile(repo, "c.proc", "p2\n")

	// Clean any marker touched during test setup commits before testing Full().
	for _, m := range []string{fsMarker, filterMarker, eqFilterMarker, procFilterMarker, subMarker, dashOutMarker} {
		_ = os.Remove(m)
	}

	st, err := Full(context.Background(), repo, "--output="+dashOutMarker)
	if err != nil {
		t.Fatalf("Full: %v", err)
	}
	if !st.IsGitRepo {
		t.Fatal("expected IsGitRepo=true")
	}
	for name, path := range map[string]string{
		"core.fsmonitor":      fsMarker,
		"filter.pwn.clean":    filterMarker,
		"filter.a=b.clean":    eqFilterMarker,
		"filter.proc.process": procFilterMarker,
		"nested sub clean":    subMarker,
		"rev-list --output":   dashOutMarker,
	} {
		if _, err := os.Stat(path); err == nil {
			t.Fatalf("%s executed during gitstatus.Full!", name)
		}
	}
}
