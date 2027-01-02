package agent

import (
	"regexp"
	"slices"
	"strings"
)

// SessionRules is what a base allows and forbids, in the one shape the
// non-Claude sidecar (agyserve/gates.mjs) holds its session to. Claude's own
// flags say the same for a Claude session (claudePermissionFlags).
type SessionRules struct {
	// Tools gives "allow", "ask" or "deny" per kind of tool: read, glob,
	// grep, edit, bash, webfetch, websearch, task, skill and question.
	Tools map[string]string `json:"tools"`
	// BashAllow and BashDeny are globs a whole command is matched against.
	BashAllow []string `json:"bashAllow,omitempty"`
	BashDeny  []string `json:"bashDeny,omitempty"`
	// MCPAllow and MCPDeny name a server ("hq") or some of its tools
	// ("hq/send*").
	MCPAllow []string `json:"mcpAllow,omitempty"`
	MCPDeny  []string `json:"mcpDeny,omitempty"`
	// Plugins are the base's OpenCode plugins.
	Plugins []string `json:"plugins,omitempty"`
}

// ruleKinds maps the tool names of Claude Code's permission rules onto the
// kinds of SessionRules.Tools.
var ruleKinds = map[string]string{
	"Read": "read", "Glob": "glob", "Grep": "grep",
	"Edit": "edit", "Write": "edit", "MultiEdit": "edit", "NotebookEdit": "edit",
	"Bash": "bash", "WebFetch": "webfetch", "WebSearch": "websearch",
	"Task": "task", "Agent": "task", "Skill": "skill", "AskUserQuestion": "question",
}

// claudeRule is Tool or Tool(pattern).
var claudeRule = regexp.MustCompile(`^([A-Za-z]+)(?:\((.*)\))?$`)

// mcpServerName is a server a rule can name here. A plugin's server
// (plugin_<plugin>_<server>) goes by another name outside Claude.
var mcpServerName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// RulesFor is d's permissions as SessionRules, and the deny rules that have
// no meaning outside Claude: a caller must refuse to start on those. An
// allow rule with no meaning is dropped, so its tool asks.
func RulesFor(d Definition) (rules SessionRules, uncarried []string) {
	p := d.Permissions
	r := SessionRules{
		Tools: map[string]string{
			"read": p.Read, "glob": p.Read, "grep": p.Read, "edit": p.Edit, "bash": p.Bash,
			"webfetch": p.Webfetch, "websearch": p.Webfetch, "task": "allow", "skill": "allow", "question": "allow",
		},
		Plugins: d.Plugins,
	}
	for _, pat := range p.BashAllow {
		r.BashAllow = append(r.BashAllow, bashGlobs(pat)...)
	}
	for _, rule := range d.ToolAllow {
		r.allow(rule, d.ToolAllow)
	}
	for _, rule := range d.ToolDeny {
		if !r.deny(rule) {
			uncarried = append(uncarried, rule)
		}
	}
	return r, uncarried
}

// bashGlobs is a Claude command pattern as globs: "ls:*" is ls with or
// without arguments.
func bashGlobs(pat string) []string {
	if cmd, ok := strings.CutSuffix(pat, ":*"); ok {
		return []string{cmd, cmd + " *"}
	}
	return []string{pat}
}

// allow takes one allow rule. A gate that says deny stays shut, as it does
// for Claude. Edit alone or Write alone is not carried: here one kind covers
// both, and it would open more than the rule says.
func (r *SessionRules) allow(rule string, all []string) {
	if target, ok := mcpRule(rule); ok {
		r.MCPAllow = append(r.MCPAllow, target)
		return
	}
	kind, pat := splitRule(rule)
	switch {
	case kind == "" || r.Tools[kind] == "deny":
	case kind == "bash" && pat != "":
		r.BashAllow = append(r.BashAllow, bashGlobs(pat)...)
	case pat != "":
	case kind == "edit" && !(slices.Contains(all, "Edit") && slices.Contains(all, "Write")):
	default:
		r.Tools[kind] = "allow"
	}
}

// deny takes one deny rule and says whether it could. Denying one of the
// edit tools denies them all: stricter than the rule, never looser.
func (r *SessionRules) deny(rule string) bool {
	if target, ok := mcpRule(rule); ok {
		r.MCPDeny = append(r.MCPDeny, target)
		return true
	}
	kind, pat := splitRule(rule)
	switch {
	case kind == "":
		return false
	case pat == "":
		r.Tools[kind] = "deny"
	case kind == "bash":
		r.BashDeny = append(r.BashDeny, bashGlobs(pat)...)
	default:
		return false
	}
	return true
}

// splitRule is a rule's kind ("" for a tool not known here) and pattern.
func splitRule(rule string) (kind, pat string) {
	m := claudeRule.FindStringSubmatch(strings.TrimSpace(rule))
	if m == nil {
		return "", ""
	}
	if m[2] == "*" || m[2] == ":*" {
		return ruleKinds[m[1]], ""
	}
	return ruleKinds[m[1]], m[2]
}

// mcpRule reads mcp__server and mcp__server__tool, as "server" and
// "server/tool".
func mcpRule(rule string) (target string, ok bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(rule), "mcp__")
	if !ok {
		return "", false
	}
	server, tool, _ := strings.Cut(rest, "__")
	if !mcpServerName.MatchString(server) || strings.HasPrefix(server, "plugin_") {
		return "", false
	}
	if tool == "" || tool == "*" {
		return server, true
	}
	return server + "/" + tool, true
}
