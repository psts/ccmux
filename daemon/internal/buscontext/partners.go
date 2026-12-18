package buscontext

import (
	"fmt"
	"strings"
)

// Coworker is another peer session (lead or co-worker) sharing the reader's
// repo checkout: its addressable bus name, display title, and SDK/harness.
type Coworker struct {
	Name  string `json:"name"`
	Title string `json:"title,omitempty"`
	SDK   string `json:"sdk,omitempty"`
}

const (
	sharedCheckoutRule = "You share this repo's working tree with these peer sessions. " +
		"Message a partner by bus name (send_message with to_name=<name>). " +
		"File big code changes as Tasks (which build in isolated worktrees), stage small direct edits by explicit file path (never git add -A or git add .), " +
		"and never revert a partner's uncommitted edits.\n"
	sharedCheckoutShort = "Shared working tree: file big code changes as Tasks, stage small direct edits by explicit file path, and never revert a partner's uncommitted edits. Partners: "
)

func partnersParagraph(r Reader, full bool) string {
	if len(r.Partners) == 0 {
		return ""
	}
	if !full {
		names := make([]string, 0, len(r.Partners))
		for _, p := range r.Partners {
			names = append(names, p.Name)
		}
		return "\n\nCO-WORKERS IN THIS REPO: " + sharedCheckoutShort + strings.Join(names, ", ") + ".\n"
	}
	return "\n\nCO-WORKERS IN THIS REPO: " + sharedCheckoutRule + partnerLines(r.Partners)
}

func partnersSection(r Reader) string {
	if len(r.Partners) == 0 {
		return ""
	}
	return "\n\nCo-workers in this repo (shared working tree; message by bus name):\n" + partnerLines(r.Partners)
}

func partnerLines(list []Coworker) string {
	var b strings.Builder
	for _, p := range list {
		b.WriteString(partnerLine(p))
	}
	return b.String()
}

func partnerLine(p Coworker) string {
	var meta []string
	if p.Title != "" {
		meta = append(meta, p.Title)
	}
	if p.SDK != "" {
		meta = append(meta, p.SDK)
	}
	if len(meta) == 0 {
		return fmt.Sprintf("- %s\n", p.Name)
	}
	return fmt.Sprintf("- %s (%s)\n", p.Name, strings.Join(meta, ", "))
}
