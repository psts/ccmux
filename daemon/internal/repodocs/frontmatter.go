package repodocs

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Meta is the lightweight metadata parsed from a markdown file's first 2 KB.
type Meta struct {
	Title   string
	Author  string
	Status  string
	Updated int64 // unix ms
}

// SaveMeta carries optional metadata to inject when saving a doc that has no
// YAML frontmatter yet.
type SaveMeta struct {
	Title  string
	Author string
	Status string
}

// ParseFrontmatter extracts title, author, status (draft|active|done), and
// updated (unix ms) from the first 2 KB of a markdown file. Falls back to the
// first "# Heading", then filename without extension, for title, and modTime
// (unix ms) for updated.
func ParseFrontmatter(head []byte, filename string, modTime time.Time) Meta {
	text := strings.ReplaceAll(string(head), "\r\n", "\n")
	fm, body := splitFrontmatter(text)
	meta := parseYAMLFields(fm)
	if meta.Title == "" {
		meta.Title = firstHeading(body)
	}
	if meta.Title == "" {
		meta.Title = baseTitle(filename)
	}
	if meta.Updated == 0 {
		meta.Updated = modTime.UnixMilli()
	}
	return meta
}

// HasFrontmatter reports whether content starts with a YAML frontmatter block.
func HasFrontmatter(content string) bool {
	text := strings.ReplaceAll(content, "\r\n", "\n")
	fm, _ := splitFrontmatter(text)
	return fm != ""
}

// WithFrontmatter prepends a minimal YAML frontmatter block to content if it
// does not already have one.
func WithFrontmatter(content, filename string, meta SaveMeta, now time.Time) string {
	if HasFrontmatter(content) {
		return content
	}
	title := strings.TrimSpace(meta.Title)
	if title == "" {
		title = firstHeading(strings.ReplaceAll(content, "\r\n", "\n"))
	}
	if title == "" {
		title = baseTitle(filename)
	}
	status := normalizeStatus(meta.Status)
	if status == "" {
		status = "draft"
	}
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("title: " + yamlQuote(title) + "\n")
	if author := strings.TrimSpace(meta.Author); author != "" {
		b.WriteString("author: " + yamlQuote(author) + "\n")
	}
	b.WriteString("status: " + status + "\n")
	b.WriteString("updated: " + now.UTC().Format("2006-01-02") + "\n")
	b.WriteString("---\n\n")
	b.WriteString(content)
	return b.String()
}

func splitFrontmatter(text string) (fm, body string) {
	if !strings.HasPrefix(text, "---\n") {
		return "", text
	}
	rest := text[len("---\n"):]
	lines := strings.Split(rest, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" || trimmed == "..." {
			return strings.Join(lines[:i], "\n"), strings.Join(lines[i+1:], "\n")
		}
	}
	return "", text
}

func parseYAMLFields(fm string) Meta {
	if fm == "" {
		return Meta{}
	}
	var m Meta
	for _, line := range strings.Split(fm, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := unquoteYAML(strings.TrimSpace(v))
		switch key {
		case "title":
			m.Title = val
		case "author":
			m.Author = val
		case "status":
			m.Status = normalizeStatus(val)
		case "updated":
			m.Updated = parseUpdated(val)
		}
	}
	return m
}

func unquoteYAML(v string) string {
	if len(v) < 2 {
		return v
	}
	if v[0] == '"' && v[len(v)-1] == '"' {
		if u, err := strconv.Unquote(v); err == nil {
			return u
		}
		return v[1 : len(v)-1]
	}
	if v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

func yamlQuote(s string) string {
	clean := strings.Join(strings.Fields(s), " ")
	return fmt.Sprintf("%q", clean)
}

func normalizeStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "draft", "active", "done":
		return strings.ToLower(strings.TrimSpace(s))
	}
	return ""
}

func parseUpdated(v string) int64 {
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
		if n >= 1_000_000_000_000 {
			return n
		}
		if n >= 1_000_000_000 {
			return n * 1000
		}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UnixMilli()
		}
	}
	return 0
}

func firstHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(trimmed, "# "); ok {
			if title := strings.TrimSpace(strings.TrimRight(rest, "#")); title != "" {
				return title
			}
		}
	}
	return ""
}

func baseTitle(filename string) string {
	base := filepath.Base(filename)
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext)
}
