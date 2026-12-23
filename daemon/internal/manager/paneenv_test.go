package manager

import (
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/buscontext"
	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/shellint"
)

// TestManager_PaneEnv_InjectsHooksSocket verifies hosted panes are told where the
// daemon's hooks socket is (CCMUX_HOOKS_SOCK), so ccmux-notify.sh routes their
// hooks to the daemon rather than the native app's socket. When unset, the var is
// omitted so a lone app keeps owning the default path.
func TestManager_PaneEnv_InjectsHooksSocket(t *testing.T) {
	const paneID = "pane-env-test"
	t.Cleanup(func() { shellint.Cleanup(paneID) })

	// Not configured → omitted.
	m := &Manager{}
	if _, ok := m.paneEnv(nil, paneID, "")["CCMUX_HOOKS_SOCK"]; ok {
		t.Fatal("CCMUX_HOOKS_SOCK should be omitted when HooksSocket is empty")
	}

	// Configured → injected verbatim.
	m.HooksSocket = "/tmp/ccmuxd-hooks.sock"
	env := m.paneEnv(nil, paneID, "")
	if env["CCMUX_HOOKS_SOCK"] != "/tmp/ccmuxd-hooks.sock" {
		t.Fatalf("CCMUX_HOOKS_SOCK = %q, want /tmp/ccmuxd-hooks.sock", env["CCMUX_HOOKS_SOCK"])
	}
	// The pane id must still be present (the hook needs it to attribute the event).
	if env["CCMUX_PANE_ID"] != paneID {
		t.Fatalf("CCMUX_PANE_ID = %q, want %q", env["CCMUX_PANE_ID"], paneID)
	}
}

// With the proxy in its own service, a pane's LLM address is the service's,
// so that a daemon restart cannot cut a reply being streamed; the daemon's
// own address still goes out as CCMUX_DAEMON_URL, which hooks call. Tmux
// panes and runner sessions take the same address (claudeEnv is shared).
func TestManager_PaneEnv_PointsAtTheProxyService(t *testing.T) {
	const paneID = "pane-proxy-service-test"
	t.Cleanup(func() { shellint.Cleanup(paneID) })
	m := &Manager{LocalURL: "http://127.0.0.1:7900", LLMProxyURL: "http://127.0.0.1:7901"}
	want := "http://127.0.0.1:7901/llm/pane/" + paneID
	for name, env := range map[string]map[string]string{"tmux pane": m.paneEnv(nil, paneID, ""), "runner session": m.RunnerEnv(paneID)} {
		if env["ANTHROPIC_BASE_URL"] != want {
			t.Errorf("%s: ANTHROPIC_BASE_URL = %q, want %q", name, env["ANTHROPIC_BASE_URL"], want)
		}
		if env["CCMUX_DAEMON_URL"] != "http://127.0.0.1:7900" {
			t.Errorf("%s: CCMUX_DAEMON_URL = %q, want the daemon's own", name, env["CCMUX_DAEMON_URL"])
		}
		if env["_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL"] != "1" {
			t.Errorf("%s: the first-party flag did not ride along", name)
		}
	}
	// opencode reads its provider from config, built on the same address.
	if cfg := m.paneEnv(nil, paneID, "")["OPENCODE_CONFIG_CONTENT"]; !strings.Contains(cfg, want) {
		t.Errorf("opencode's config does not point at the proxy service: %s", cfg)
	}
}

// TestManager_PaneEnv_AssumesFirstPartyWithTheProxy pins the pair that has to
// travel together. Claude Code turns off its model catalog and the 1M-context
// beta whenever ANTHROPIC_BASE_URL is not api.anthropic.com, so stamping our
// loopback proxy without the assume-first-party flag silently downgrades every
// hosted pane to a static model list and a 200k window.
//
// The flag is tied to the proxy, not stamped unconditionally: with no daemon
// URL there is no base URL either, the CLI is first-party on its own, and
// asserting it would be a claim we are not making.
func TestManager_PaneEnv_AssumesFirstPartyWithTheProxy(t *testing.T) {
	const paneID = "pane-firstparty-test"
	t.Cleanup(func() { shellint.Cleanup(paneID) })

	// No daemon URL → neither var.
	env := (&Manager{}).paneEnv(nil, paneID, "")
	for _, k := range []string{"ANTHROPIC_BASE_URL", "_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s should be omitted when LocalURL is empty, got %q", k, env[k])
		}
	}

	// Proxy configured → base URL points at it AND the flag rides along.
	env = (&Manager{LocalURL: "http://127.0.0.1:7900"}).paneEnv(nil, paneID, "")
	if want := "http://127.0.0.1:7900/llm/pane/" + paneID; env["ANTHROPIC_BASE_URL"] != want {
		t.Fatalf("ANTHROPIC_BASE_URL = %q, want %q", env["ANTHROPIC_BASE_URL"], want)
	}
	if env["_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL"] != "1" {
		t.Errorf("_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL = %q, want \"1\"; without it the "+
			"proxy base URL costs the pane its model catalog and 1M context",
			env["_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL"])
	}
}

// TestManager_PaneEnv_RaisesClaudeCodesInstructionsCap: Claude Code keeps
// only so much of an MCP server's instructions, and at its default the peers
// bus's window lists were cut out of nearly every session. Every pane's
// Claude Code is told to keep the raised length, with or without the proxy
// (the cap has nothing to do with it), and in the form the shim reads back.
func TestManager_PaneEnv_RaisesClaudeCodesInstructionsCap(t *testing.T) {
	const paneID = "pane-cap-test"
	t.Cleanup(func() { shellint.Cleanup(paneID) })

	for _, m := range []*Manager{{}, {LocalURL: "http://127.0.0.1:7900"}} {
		env := m.paneEnv(nil, paneID, "")
		if got := buscontext.Cap(env[buscontext.CapEnv]); got != buscontext.RaisedCap {
			t.Fatalf("%s = %q, which reads back as a cap of %d, want %d (daemon URL %q)",
				buscontext.CapEnv, env[buscontext.CapEnv], got, buscontext.RaisedCap, m.LocalURL)
		}
	}
}

func TestManager_PaneEnv_OAuthPlaceholderOnlyWhenProxyHoldsAuth(t *testing.T) {
	const paneID = "pane-oauth-placeholder-test"
	t.Cleanup(func() { shellint.Cleanup(paneID) })

	// Nil hook or false -> omitted so pass-through panes keep using their own login.
	for _, m := range []*Manager{
		{LocalURL: "http://127.0.0.1:7900"},
		{LocalURL: "http://127.0.0.1:7900", ProxyHoldsAuth: func(string, string) bool { return false }},
		{ProxyHoldsAuth: func(string, string) bool { return true }}, // no LocalURL, no proxy
	} {
		for _, env := range []map[string]string{m.paneEnv(nil, paneID, harness.Builtin), m.RunnerEnv(paneID)} {
			if got, ok := env["CLAUDE_CODE_OAUTH_TOKEN"]; ok {
				t.Fatalf("CLAUDE_CODE_OAUTH_TOKEN = %q; want omitted", got)
			}
		}
	}

	// Proxy holds auth -> placeholder stamped and harness name passed through
	// (so newly spawned tmux panes resolve tier-2 before being saved).
	var gotPane, gotHarness string
	m := &Manager{
		LocalURL:    "http://127.0.0.1:7900",
		LLMProxyURL: "http://127.0.0.1:7901",
		ProxyHoldsAuth: func(id, h string) bool {
			gotPane, gotHarness = id, h
			return true
		},
	}
	if env := m.paneEnv(nil, paneID, "custom-harness"); env["CLAUDE_CODE_OAUTH_TOKEN"] != ProxyOAuthPlaceholder {
		t.Errorf("tmux pane: CLAUDE_CODE_OAUTH_TOKEN = %q, want %q", env["CLAUDE_CODE_OAUTH_TOKEN"], ProxyOAuthPlaceholder)
	}
	if gotPane != paneID || gotHarness != "custom-harness" {
		t.Errorf("tmux pane: ProxyHoldsAuth saw (%q, %q), want (%q, %q)", gotPane, gotHarness, paneID, "custom-harness")
	}
	if env := m.RunnerEnv(paneID); env["CLAUDE_CODE_OAUTH_TOKEN"] != ProxyOAuthPlaceholder {
		t.Errorf("runner session: CLAUDE_CODE_OAUTH_TOKEN = %q, want %q", env["CLAUDE_CODE_OAUTH_TOKEN"], ProxyOAuthPlaceholder)
	}
	if gotPane != paneID || gotHarness != harness.Builtin {
		t.Errorf("runner session: ProxyHoldsAuth saw (%q, %q), want (%q, %q)", gotPane, gotHarness, paneID, harness.Builtin)
	}
}
