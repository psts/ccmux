package buscontext

import (
	"fmt"
	"strings"
	"testing"
)

func TestDocs_ParagraphSectionAndFit(t *testing.T) {
	r := Reader{
		Main:        true,
		Self:        "ccmux",
		DocsDir:     "/ext/projects/ccmux/.ccmux/docs",
		DocsTracked: false,
	}
	sessions := []Session{{Name: "ccmux", RepoPath: "/ext/projects/ccmux", Status: "live"}}

	p := Paragraph(r, sessions, "", nil)
	if !strings.Contains(p, "REPO DOCS FOLDER: /ext/projects/ccmux/.ccmux/docs (excluded from git).") {
		t.Fatalf("Paragraph missing excluded docs folder:\n%s", p)
	}
	if !strings.Contains(p, "YAML frontmatter (title, author, status: draft|active|done, updated)") {
		t.Fatalf("Paragraph missing frontmatter guidance:\n%s", p)
	}
	if !strings.Contains(p, "Prefer this folder over private brain/ or plans/ folders") {
		t.Fatalf("Paragraph missing preference guidance:\n%s", p)
	}

	sec := Section(r, sessions, "", nil)
	if !strings.Contains(sec, "Repo docs folder (excluded from git") || !strings.Contains(sec, r.DocsDir) {
		t.Fatalf("Section missing docs folder:\n%s", sec)
	}

	// Tracked mode switches label
	r.DocsDir = "/ext/projects/ccmux/docs"
	r.DocsTracked = true
	if p2 := Paragraph(r, sessions, "", nil); !strings.Contains(p2, "(tracked in git)") {
		t.Fatalf("Paragraph missing tracked label:\n%s", p2)
	}
	if s2 := Section(r, sessions, "", nil); !strings.Contains(s2, "(tracked in git") {
		t.Fatalf("Section missing tracked label:\n%s", s2)
	}

	// Empty DocsDir emits nothing
	rEmpty := Reader{Agent: true}
	if p3 := Paragraph(rEmpty, sessions, "", nil); strings.Contains(p3, "REPO DOCS FOLDER") {
		t.Fatalf("empty DocsDir emitted block:\n%s", p3)
	}

	// Survives Fit under tight cap (16384 or smaller)
	var many []Session
	for i := 0; i < 40; i++ {
		many = append(many, Session{
			Name:     fmt.Sprintf("repo-%02d", i),
			RepoPath: fmt.Sprintf("/ext/projects/repo-%02d", i),
			Owns:     strings.Repeat("word ", 40),
			Status:   "live",
		})
	}
	fit := Fit(r, many, "/shared", nil, 1500)
	if len(fit) > 1500 {
		t.Fatalf("Fit exceeded room: %d > 1500", len(fit))
	}
	if !strings.Contains(fit, "REPO DOCS FOLDER: /ext/projects/ccmux/docs (tracked in git)") {
		t.Fatalf("Fit dropped docs folder:\n%s", fit)
	}
}
