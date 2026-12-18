package repodocs

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type memSettings map[string]string

func (m memSettings) GetSetting(k string) (string, error) { return m[k], nil }
func (m memSettings) SetSetting(k, v string) error        { m[k] = v; return nil }

func initGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-q", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return dir
}

func TestSwitches_DefaultAndToggle(t *testing.T) {
	st := memSettings{}
	sw := &Switches{
		Settings: st,
		Key:      func(p string) (string, error) { return "/repo/main", nil },
	}
	got, err := sw.Tracked("/repo/worktree-1")
	if err != nil || got {
		t.Fatalf("default Tracked = (%v, %v), want (false, nil)", got, err)
	}
	if err := sw.SetTracked("/repo/worktree-1", true); err != nil {
		t.Fatal(err)
	}
	got, err = sw.Tracked("/repo/main")
	if err != nil || !got {
		t.Fatalf("shared Tracked = (%v, %v), want (true, nil)", got, err)
	}
	if err := sw.SetTracked("/repo/main", false); err != nil {
		t.Fatal(err)
	}
	got, err = sw.Tracked("/repo/worktree-1")
	if err != nil || got {
		t.Fatalf("toggled back Tracked = (%v, %v), want (false, nil)", got, err)
	}
	st["docs-in-git:/repo/main"] = "maybe"
	if _, err := sw.Tracked("/repo/main"); err == nil {
		t.Fatal("expected error for invalid setting value")
	}
}

func TestEnsureExcluded_GitAndNonGit(t *testing.T) {
	repo := initGitRepo(t)
	gitignore := filepath.Join(repo, ".gitignore")
	if err := os.WriteFile(gitignore, []byte("node_modules/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// First call appends .ccmux/docs/
	if err := EnsureExcluded(repo); err != nil {
		t.Fatalf("EnsureExcluded: %v", err)
	}
	// Second call is idempotent
	if err := EnsureExcluded(repo); err != nil {
		t.Fatalf("EnsureExcluded second call: %v", err)
	}
	excludeFile := filepath.Join(repo, ".git", "info", "exclude")
	data, err := os.ReadFile(excludeFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), ".ccmux/docs/") != 1 {
		t.Fatalf("expected .ccmux/docs/ once in exclude, got:\n%s", data)
	}
	// .gitignore untouched
	gi, err := os.ReadFile(gitignore)
	if err != nil || string(gi) != "node_modules/\n" {
		t.Fatalf(".gitignore was modified: %q %v", gi, err)
	}
	// Non-git folder skips silently
	plain := t.TempDir()
	if err := EnsureExcluded(plain); err != nil {
		t.Fatalf("EnsureExcluded on non-git folder: %v", err)
	}
}

func TestParseFrontmatter_Cases(t *testing.T) {
	mod := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	t.Run("full yaml frontmatter", func(t *testing.T) {
		head := "---\ntitle: \"Architecture Plan\"\nauthor: ccmux-agy\nstatus: Active\nupdated: 2026-12-10\n---\n\n# Ignored Heading\n"
		m := ParseFrontmatter([]byte(head), "plan.md", mod)
		if m.Title != "Architecture Plan" || m.Author != "ccmux-agy" || m.Status != "active" {
			t.Fatalf("got %+v", m)
		}
		wantUpdated := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC).UnixMilli()
		if m.Updated != wantUpdated {
			t.Fatalf("Updated = %d, want %d", m.Updated, wantUpdated)
		}
	})

	t.Run("partial frontmatter falls back to heading and modTime", func(t *testing.T) {
		head := "---\nauthor: 'alice'\nstatus: unknown\n---\n\n# Real Heading\nBody\n"
		m := ParseFrontmatter([]byte(head), "notes.md", mod)
		if m.Title != "Real Heading" || m.Author != "alice" || m.Status != "" || m.Updated != mod.UnixMilli() {
			t.Fatalf("got %+v", m)
		}
	})

	t.Run("no frontmatter uses heading", func(t *testing.T) {
		head := "\n# Research Summary\nSome details\n"
		m := ParseFrontmatter([]byte(head), "research.md", mod)
		if m.Title != "Research Summary" || m.Updated != mod.UnixMilli() {
			t.Fatalf("got %+v", m)
		}
	})

	t.Run("no heading falls back to filename", func(t *testing.T) {
		head := "Just plain text with no heading.\n"
		m := ParseFrontmatter([]byte(head), "audit-notes.markdown", mod)
		if m.Title != "audit-notes" || m.Updated != mod.UnixMilli() {
			t.Fatalf("got %+v", m)
		}
	})
}

func TestSave_CollisionAndFrontmatter(t *testing.T) {
	repo := initGitRepo(t)
	d1, err := Save(repo, false, "My Plan!.md", "# First Plan\nHello\n", SaveMeta{Author: "lead", Status: "active"})
	if err != nil {
		t.Fatalf("Save 1: %v", err)
	}
	if d1.Name != "my-plan.md" || d1.Title != "First Plan" || d1.Author != "lead" || d1.Status != "active" || d1.Tracked {
		t.Fatalf("unexpected doc 1: %+v", d1)
	}
	// .git/info/exclude should now contain .ccmux/docs/
	ex, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if !strings.Contains(string(ex), ".ccmux/docs/") {
		t.Fatalf("expected .ccmux/docs/ in exclude after Save")
	}

	// Second save with same desired name gets -2 suffix and preserves existing frontmatter
	raw := "---\ntitle: Keep Me\nstatus: done\n---\n\nBody\n"
	d2, err := Save(repo, false, "My Plan.md", raw, SaveMeta{Author: "other", Status: "draft"})
	if err != nil {
		t.Fatalf("Save 2: %v", err)
	}
	if d2.Name != "my-plan-2.md" || d2.Title != "Keep Me" || d2.Status != "done" {
		t.Fatalf("unexpected doc 2: %+v", d2)
	}
	read2, err := Read(repo, false, "my-plan-2.md")
	if err != nil || read2.Content != raw {
		t.Fatalf("Read 2 = (%q, %v), want exact preserved content", read2.Content, err)
	}

	// Third save gets -3 suffix
	d3, err := Save(repo, false, "my-plan", "plain body", SaveMeta{})
	if err != nil || d3.Name != "my-plan-3.md" || d3.Status != "draft" {
		t.Fatalf("Save 3 = (%+v, %v)", d3, err)
	}
}

func TestListReadDelete_AndSymlinkEscapes(t *testing.T) {
	repo := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(secret, []byte("# Secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Missing docs dir returns empty list, no error
	empty, err := List(repo, false)
	if err != nil || len(empty) != 0 {
		t.Fatalf("List missing dir = (%v, %v)", empty, err)
	}

	docsDir := Dir(repo, false)
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docsDir, "good.md"), []byte("# Good\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docsDir, ".hidden.md"), []byte("# Hidden\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(docsDir, "escape.md")); err != nil {
		t.Fatal(err)
	}

	// List skips symlinks and hidden files
	list, err := List(repo, false)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].Name != "good.md" {
		t.Fatalf("List = %+v, want only good.md", list)
	}

	// Read refuses symlink escape and traversal names
	if _, err := Read(repo, false, "escape.md"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("Read symlink = %v, want ErrSymlink", err)
	}
	for _, bad := range []string{"../secret.md", "sub/a.md", ".hidden.md", "note.txt", ""} {
		if _, err := Read(repo, false, bad); !errors.Is(err, ErrInvalidName) {
			t.Errorf("Read(%q) = %v, want ErrInvalidName", bad, err)
		}
	}

	// Delete refuses symlink, deletes regular file
	if err := Delete(repo, false, "escape.md"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("Delete symlink = %v, want ErrSymlink", err)
	}
	if err := Delete(repo, false, "good.md"); err != nil {
		t.Fatalf("Delete good.md: %v", err)
	}
	if _, err := Read(repo, false, "good.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read after delete = %v, want ErrNotFound", err)
	}

	// Dir-level symlink escape (docs -> outside) refused on List, Read, Save, Delete
	if err := os.Symlink(outside, filepath.Join(repo, "docs")); err != nil {
		t.Fatal(err)
	}
	if _, err := List(repo, true); !errors.Is(err, ErrSymlink) {
		t.Fatalf("List dir symlink = %v, want ErrSymlink", err)
	}
	if _, err := Read(repo, true, "secret.md"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("Read dir symlink = %v, want ErrSymlink", err)
	}
	if _, err := Save(repo, true, "new.md", "# Hi", SaveMeta{}); !errors.Is(err, ErrSymlink) {
		t.Fatalf("Save dir symlink = %v, want ErrSymlink", err)
	}
	if err := Delete(repo, true, "secret.md"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("Delete dir symlink = %v, want ErrSymlink", err)
	}
}

func TestRead_RejectsLargeAndNonUTF8(t *testing.T) {
	repo := t.TempDir()
	docsDir := Dir(repo, true)
	if err := os.MkdirAll(docsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(docsDir, "bin.md"), []byte{0xff, 0xfe, 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(repo, true, "bin.md"); !errors.Is(err, ErrNotUTF8) {
		t.Fatalf("Read non-UTF-8 = %v, want ErrNotUTF8", err)
	}
	big := bytes.Repeat([]byte("a"), MaxBytes+1)
	if err := os.WriteFile(filepath.Join(docsDir, "big.md"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(repo, true, "big.md"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Read >5MB = %v, want ErrTooLarge", err)
	}
}
