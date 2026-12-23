package main

import (
	"path/filepath"
	"testing"

	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/store"
)

func TestProxyHoldsAuth(t *testing.T) {
	newSvc := func(accs []llmproxy.Account, route string) *llmproxy.Service {
		t.Helper()
		st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		svc := llmproxy.New(st)
		if err := svc.Apply(&accs, &route); err != nil {
			t.Fatalf("Apply: %v", err)
		}
		return svc
	}

	// No accounts configured (synthetic pass-through) -> false.
	if proxyHoldsAuth(newSvc(nil, ""), "p1") {
		t.Error("empty accounts (pass-through) should return false")
	}

	// Single keyed Claude account as default route -> true.
	keyed := []llmproxy.Account{{Name: "sub1", Kind: "claude", APIKey: "sk-ant-oat01-real"}}
	if !proxyHoldsAuth(newSvc(keyed, "sub1"), "p1") {
		t.Error("keyed default claude account should return true")
	}

	// Keyed account literally named "anthropic" with empty default route still
	// hits synthetic pass-through on tier 3 -> false.
	namedAnth := []llmproxy.Account{{Name: "anthropic", Kind: "anthropic", APIKey: "sk-ant-real"}}
	if proxyHoldsAuth(newSvc(namedAnth, ""), "p1") {
		t.Error("empty default route with account named anthropic must return false")
	}

	// Mixed pool (keyed + keyless of the same kind) -> false so failover to the
	// keyless account never forwards the placeholder token.
	mixed := []llmproxy.Account{
		{Name: "a1", Kind: "anthropic", APIKey: "sk-ant-real"},
		{Name: "a2", Kind: "anthropic", APIKey: ""},
	}
	if proxyHoldsAuth(newSvc(mixed, "a1"), "p1") {
		t.Error("mixed keyed+keyless pool should return false")
	}

	// Pane override to a keyless codex account -> false; to a keyed account -> true.
	both := []llmproxy.Account{
		{Name: "sub1", Kind: "claude", APIKey: "sk-ant-oat01-real"},
		{Name: "cx", Kind: "codex"},
	}
	svc := newSvc(both, "sub1")
	if err := svc.SetPaneRoute("p-codex", "cx"); err != nil {
		t.Fatal(err)
	}
	if proxyHoldsAuth(svc, "p-codex") {
		t.Error("codex pass-through pane should return false")
	}
	if !proxyHoldsAuth(svc, "p-claude") {
		t.Error("claude pane on keyed default should return true")
	}
}
