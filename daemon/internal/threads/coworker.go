package threads

import (
	"fmt"
	"path/filepath"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// CoworkerBusName returns a unique stable bus name "<repo>-<slug>" (appending
// -2, -3 on collision) for a peer co-worker of repoPath. It uses hint when
// non-empty (stripping a leading "<repo>-" prefix if already present), else
// derives a short slug from sdk ("agy" for antigravity, "opencode" for
// opencode, "codex" for codex, "claude" for claude).
// taken reports names already in use or matching any repo's plain folder name;
// "<repo>-planner", "<repo>-for", "<repo>-for-*", "<repo>-task", and
// "<repo>-task-*" are always reserved so co-workers never collide with repo
// planners, side helpers, or task builders.
func CoworkerBusName(repoPath, hint, sdk string, taken func(string) bool) string {
	repo := filepath.Base(repoPath)
	base := repo + "-" + safeCoworkerSlug(coworkerSlug(repo, hint, sdk))
	reserved := repo + "-planner"
	clash := func(name string) bool {
		return name == reserved || (taken != nil && taken(name))
	}
	candidate := base
	for n := 2; clash(candidate); n++ {
		candidate = fmt.Sprintf("%s-%d", base, n)
	}
	return candidate
}

func safeCoworkerSlug(slug string) string {
	if slug == "for" || strings.HasPrefix(slug, "for-") || slug == "task" || strings.HasPrefix(slug, "task-") {
		return "cw-" + slug
	}
	return slug
}

func coworkerSlug(repo, hint, sdk string) string {
	if trimmed := strings.TrimSpace(hint); trimmed != "" {
		if rest, ok := strings.CutPrefix(trimmed, repo+"-"); ok && rest != "" {
			trimmed = rest
		}
		if s := slugifyBus(trimmed); s != "" {
			return s
		}
	}
	switch store.NormalizeSDK(sdk) {
	case store.SDKAntigravity:
		return "agy"
	case store.SDKOpenCode:
		return "opencode"
	case store.SDKCodex:
		return "codex"
	case store.SDKClaude:
		return "claude"
	default:
		if s := slugifyBus(sdk); s != "" {
			return s
		}
		return "claude"
	}
}

func slugifyBus(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 24 {
			break
		}
	}
	return strings.TrimRight(b.String(), "-")
}
