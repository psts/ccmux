package agent

import (
	"slices"
	"testing"
)

func TestRulesForCarriesGatesAndRules(t *testing.T) {
	r, left := RulesFor(Definition{
		Permissions: Permissions{Read: "allow", Edit: "ask", Bash: "ask", Webfetch: "deny", BashAllow: []string{"ls:*", "git status*"}},
		ToolAllow:   []string{"mcp__hq__send", "mcp__kb", "Bash(date)", "Write", "WebSearch", "mcp__plugin_x_y__z"},
		ToolDeny:    []string{"Grep", "Bash(git push:*)", "mcp__hq__delete*", "AskUserQuestion"},
		Plugins:     []string{"some-plugin"},
	})
	if len(left) != 0 {
		t.Fatalf("not carried: %v", left)
	}
	for kind, want := range map[string]string{
		"read": "allow", "glob": "allow", "grep": "deny", "bash": "ask", "task": "allow",
		"edit":      "ask",  // Write alone would open Edit too
		"websearch": "deny", // the gate stays shut
		"webfetch":  "deny",
		"question":  "deny",
	} {
		if r.Tools[kind] != want {
			t.Errorf("%s = %q, want %q", kind, r.Tools[kind], want)
		}
	}
	for what, pair := range map[string][2][]string{
		"bashAllow": {r.BashAllow, {"ls", "ls *", "git status*", "date"}},
		"bashDeny":  {r.BashDeny, {"git push", "git push *"}},
		"mcpAllow":  {r.MCPAllow, {"hq/send", "kb"}},
		"mcpDeny":   {r.MCPDeny, {"hq/delete*"}},
		"plugins":   {r.Plugins, {"some-plugin"}},
	} {
		if !slices.Equal(pair[0], pair[1]) {
			t.Errorf("%s = %v, want %v", what, pair[0], pair[1])
		}
	}
}

func TestRulesForNamesDeniesItCannotCarry(t *testing.T) {
	deny := []string{"Read(./secret)", "WebFetch(domain:x.com)", "SomeNewTool", "mcp__plugin_a_b__c", "mcp__*", "Bash", "Write"}
	r, left := RulesFor(Definition{Permissions: Permissions{Read: "allow", Edit: "allow", Bash: "allow", Webfetch: "allow"}, ToolDeny: deny})
	if !slices.Equal(left, deny[:5]) {
		t.Fatalf("not carried = %v, want %v", left, deny[:5])
	}
	if r.Tools["bash"] != "deny" || r.Tools["edit"] != "deny" {
		t.Fatalf("tools = %v", r.Tools)
	}
}

func TestRulesForEditAndWriteTogetherOpenEdits(t *testing.T) {
	r, _ := RulesFor(Definition{Permissions: Permissions{Edit: "ask"}, ToolAllow: []string{"Edit", "Write"}})
	if r.Tools["edit"] != "allow" {
		t.Fatalf("edit = %q", r.Tools["edit"])
	}
}
