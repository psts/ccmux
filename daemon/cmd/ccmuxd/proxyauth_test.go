package main

import (
	"path/filepath"
	"testing"

	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/llmserve"
	"ccmux.dev/ccmuxd/internal/store"
)

func TestProxyHoldsAuth(t *testing.T) {
	newEnv := func(accs []llmproxy.Account, route string) (*llmproxy.Service, llmserve.Registry, *store.SQLite) {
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
		return svc, harness.New(st), st
	}

	// No accounts configured (synthetic pass-through) -> false for both tier 3 and tier 2.
	svc, reg, _ := newEnv(nil, "")
	if proxyHoldsAuth(svc, reg, "p1", "") {
		t.Error("empty accounts (tier 3 pass-through) should return false")
	}
	if proxyHoldsAuth(svc, reg, "p1", harness.Builtin) {
		t.Error("empty accounts (tier 2 pass-through) should return false")
	}

	// Single keyed Claude account as default route -> true.
	keyed := []llmproxy.Account{{Name: "sub1", Kind: "claude", APIKey: "sk-ant-oat01-real"}}
	svc, reg, _ = newEnv(keyed, "sub1")
	if !proxyHoldsAuth(svc, reg, "p1", "") {
		t.Error("keyed default claude account should return true")
	}

	// Empty default route with a keyed claude account:
	// - tier 3 (no harness, e.g. shell/memory-tidy) hits synthetic pass-through -> false.
	// - tier 2 (claude harness, even before pane row exists) uses keyed claude pool -> true.
	svc, reg, _ = newEnv(keyed, "")
	if proxyHoldsAuth(svc, reg, "p1", "") {
		t.Error("tier 3 with empty default route must return false")
	}
	if !proxyHoldsAuth(svc, reg, "p1", harness.Builtin) {
		t.Error("tier 2 claude harness with keyed claude account should return true even when default route is empty")
	}

	// Keyed account literally named "anthropic" with empty default route:
	// - tier 3 still hits synthetic pass-through -> false.
	// - tier 2 (claude harness) selects that real keyed account -> true.
	namedAnth := []llmproxy.Account{{Name: "anthropic", Kind: "anthropic", APIKey: "sk-ant-real"}}
	svc, reg, _ = newEnv(namedAnth, "")
	if proxyHoldsAuth(svc, reg, "p1", "") {
		t.Error("tier 3 with empty default route and account named anthropic must return false")
	}
	if !proxyHoldsAuth(svc, reg, "p1", harness.Builtin) {
		t.Error("tier 2 claude harness with real keyed account named anthropic should return true")
	}

	// Cross-kind mixed pool: keyed claude default + keyless anthropic account.
	// - tier 3 pools only same-kind (claude) -> true.
	// - tier 2 claude harness pools both claude and anthropic -> false (never leak on failover).
	crossMixed := []llmproxy.Account{
		{Name: "sub1", Kind: "claude", APIKey: "sk-ant-oat01-real"},
		{Name: "local", Kind: "anthropic", APIKey: ""},
	}
	svc, reg, _ = newEnv(crossMixed, "sub1")
	if !proxyHoldsAuth(svc, reg, "p1", "") {
		t.Error("tier 3 same-kind keyed claude pool should return true")
	}
	if proxyHoldsAuth(svc, reg, "p1", harness.Builtin) {
		t.Error("tier 2 cross-kind mixed pool (keyed claude + keyless anthropic) must return false")
	}

	// Same-kind mixed pool (keyed + keyless anthropic) -> false.
	mixed := []llmproxy.Account{
		{Name: "a1", Kind: "anthropic", APIKey: "sk-ant-real"},
		{Name: "a2", Kind: "anthropic", APIKey: ""},
	}
	svc, reg, _ = newEnv(mixed, "a1")
	if proxyHoldsAuth(svc, reg, "p1", "") {
		t.Error("mixed keyed+keyless pool should return false")
	}

	// Pane override to a keyless codex account -> false; to a keyed account -> true.
	both := []llmproxy.Account{
		{Name: "sub1", Kind: "claude", APIKey: "sk-ant-oat01-real"},
		{Name: "cx", Kind: "codex"},
	}
	svc, reg, _ = newEnv(both, "sub1")
	if err := svc.SetPaneRoute("p-codex", "cx"); err != nil {
		t.Fatal(err)
	}
	if proxyHoldsAuth(svc, reg, "p-codex", "") {
		t.Error("codex pass-through pane should return false")
	}
	if !proxyHoldsAuth(svc, reg, "p-claude", harness.Builtin) {
		t.Error("claude pane on keyed pool should return true")
	}

	// Error path: closed DB fails closed (false), never true.
	svc, reg, st := newEnv(keyed, "sub1")
	_ = st.Close()
	if proxyHoldsAuth(svc, reg, "p1", harness.Builtin) {
		t.Error("unreadable store must fail closed (false)")
	}
}
