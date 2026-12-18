package buscontext

func docsMode(tracked bool) string {
	if tracked {
		return "tracked in git"
	}
	return "excluded from git"
}

func docsParagraph(r Reader, full bool) string {
	if r.DocsDir == "" {
		return ""
	}
	mode := docsMode(r.DocsTracked)
	if !full {
		return "\n\nREPO DOCS FOLDER: " + r.DocsDir + " (" + mode + "). Save shared repo plans, research, audits, and drafts here as .md files with YAML frontmatter.\n"
	}
	return "\n\nREPO DOCS FOLDER: " + r.DocsDir + " (" + mode + "). " +
		"Save plans, research, audits, and drafts here as plain .md files with YAML frontmatter (title, author, status: draft|active|done, updated) so all co-workers and the Repo Dashboard see them. " +
		"Prefer this folder over private brain/ or plans/ folders for shared repo docs.\n"
}

func docsSection(r Reader) string {
	if r.DocsDir == "" {
		return ""
	}
	return "\n\nRepo docs folder (" + docsMode(r.DocsTracked) + "; save shared plans, research, audits, and drafts here as .md with YAML frontmatter): " + r.DocsDir + "\n"
}
