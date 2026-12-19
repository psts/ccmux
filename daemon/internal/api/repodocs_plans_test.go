package api

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSlugsIn_ReadsOnlyNewCompleteLines(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "c.jsonl")
	if err := os.WriteFile(file, []byte(`{"slug":"one"}`+"\n"+`{"slug":"half`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := slugsIn(file); !got["one"] || len(got) != 1 {
		t.Fatalf("first read: %v", got)
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`-done"}` + "\n" + `{"x":"/home/u/.claude/plans/mention.md","slug":"BAD/../x"}` + "\n")
	f.Close()
	got := slugsIn(file)
	if !got["one"] || !got["half-done"] || len(got) != 2 {
		t.Fatalf("after append: %v", got)
	}
}

func TestSlugsIn_ALinkCarriesNone(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.jsonl")
	if err := os.WriteFile(real, []byte(`{"slug":"one"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if got := slugsIn(link); len(got) != 0 {
		t.Fatalf("a link should carry no slugs: %v", got)
	}
}
