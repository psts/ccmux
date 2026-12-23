package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/store"
)

type storedValues struct {
	list []store.KeyValue
	err  error
}

func (s storedValues) KeyValues() ([]store.KeyValue, error) { return s.list, s.err }

func TestTheStoredKeysAreNeverWrittenIntoMemory(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("CCMUXD_ROOT", t.TempDir())
	got, err := memoryTidySecrets(storedValues{list: []store.KeyValue{{Name: "LONG", Value: "12345678"}, {Name: "SHORT", Value: "1234567"}}})
	if err != nil || !slices.Contains(got, "12345678") || slices.Contains(got, "1234567") {
		t.Fatalf("%d values, %v", len(got), err)
	}
	if _, err := memoryTidySecrets(storedValues{err: errors.New("locked")}); err == nil {
		t.Fatal("keys that cannot be read are an error, not none")
	}
}

func envMap(env []string) (map[string]string, map[string]int) {
	m := make(map[string]string, len(env))
	counts := make(map[string]int, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
			counts[k]++
		}
	}
	return m, counts
}

func TestMemoryTidyEnvKeyedProxy(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"ANTHROPIC_BASE_URL=http://old",
		"_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL=0",
		"CLAUDE_CODE_OAUTH_TOKEN=old-token",
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=0",
	}
	got, counts := envMap(memoryTidyEnv(base, "http://127.0.0.1:7901/", true))
	if got["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:7901/llm/pane/memory-tidy" {
		t.Fatalf("ANTHROPIC_BASE_URL = %q", got["ANTHROPIC_BASE_URL"])
	}
	if got["_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL"] != "1" {
		t.Fatalf("first-party flag = %q", got["_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL"])
	}
	if got["CLAUDE_CODE_OAUTH_TOKEN"] != manager.ProxyOAuthPlaceholder {
		t.Fatalf("CLAUDE_CODE_OAUTH_TOKEN = %q", got["CLAUDE_CODE_OAUTH_TOKEN"])
	}
	if got["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Fatalf("CLAUDE_CODE_DISABLE_AUTO_MEMORY = %q", got["CLAUDE_CODE_DISABLE_AUTO_MEMORY"])
	}
	for _, k := range []string{"ANTHROPIC_BASE_URL", "_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_DISABLE_AUTO_MEMORY"} {
		if counts[k] != 1 {
			t.Fatalf("%s appeared %d times, want 1", k, counts[k])
		}
	}
}

func TestMemoryTidyEnvPassThrough(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"CLAUDE_CODE_OAUTH_TOKEN=" + manager.ProxyOAuthPlaceholder,
	}
	got, _ := envMap(memoryTidyEnv(base, "http://127.0.0.1:7901", false))
	if got["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:7901/llm/pane/memory-tidy" {
		t.Fatalf("ANTHROPIC_BASE_URL = %q", got["ANTHROPIC_BASE_URL"])
	}
	if _, ok := got["CLAUDE_CODE_OAUTH_TOKEN"]; ok {
		t.Fatalf("placeholder token leaked on pass-through: %q", got["CLAUDE_CODE_OAUTH_TOKEN"])
	}

	real := []string{"PATH=/usr/bin", "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-real-user"}
	gotReal, _ := envMap(memoryTidyEnv(real, "http://127.0.0.1:7901", false))
	if gotReal["CLAUDE_CODE_OAUTH_TOKEN"] != "sk-ant-oat01-real-user" {
		t.Fatalf("real user token dropped on pass-through: %q", gotReal["CLAUDE_CODE_OAUTH_TOKEN"])
	}
}

func TestMemoryTidyEnvWithoutProxy(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"CLAUDE_CODE_OAUTH_TOKEN=" + manager.ProxyOAuthPlaceholder,
	}
	got, _ := envMap(memoryTidyEnv(base, "", true))
	if _, ok := got["ANTHROPIC_BASE_URL"]; ok {
		t.Fatalf("unexpected ANTHROPIC_BASE_URL without proxy: %q", got["ANTHROPIC_BASE_URL"])
	}
	if _, ok := got["CLAUDE_CODE_OAUTH_TOKEN"]; ok {
		t.Fatalf("placeholder token leaked without proxy: %q", got["CLAUDE_CODE_OAUTH_TOKEN"])
	}
	if got["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] != "1" {
		t.Fatalf("CLAUDE_CODE_DISABLE_AUTO_MEMORY = %q", got["CLAUDE_CODE_DISABLE_AUTO_MEMORY"])
	}
}

func TestProxyBaseURL(t *testing.T) {
	if got := proxyBaseURL("http://127.0.0.1:7901", "http://127.0.0.1:7900"); got != "http://127.0.0.1:7901" {
		t.Fatalf("got %q, want LLMProxyURL", got)
	}
	if got := proxyBaseURL("", "http://127.0.0.1:7900"); got != "http://127.0.0.1:7900" {
		t.Fatalf("got %q, want LocalURL fallback", got)
	}
}

func TestMemoryTidyProxyHoldsAuth(t *testing.T) {
	keyed := []llmproxy.Account{{Name: "sub1", Kind: "claude", APIKey: "sk-ant-oat01-real"}}
	if !proxyHoldsAuth(newTestLLMSvc(t, keyed, "sub1"), nil, memoryTidyPaneID, "") {
		t.Fatal("keyed default account should hold auth for memory-tidy")
	}
	if proxyHoldsAuth(newTestLLMSvc(t, nil, ""), nil, memoryTidyPaneID, "") {
		t.Fatal("pass-through route must not hold auth for memory-tidy")
	}
}

func newTestLLMSvc(t *testing.T, accs []llmproxy.Account, route string) *llmproxy.Service {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := llmproxy.New(st)
	if err := svc.Apply(&accs, &route); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return svc
}
