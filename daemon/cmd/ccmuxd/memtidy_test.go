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

type fakeTidySettings struct {
	sdk, model, defSDK       string
	sdkErr, modelErr, defErr error
}

func (f fakeTidySettings) MemoryTidySDK() (string, error)     { return f.sdk, f.sdkErr }
func (f fakeTidySettings) MemoryTidyModel() (string, error)   { return f.model, f.modelErr }
func (f fakeTidySettings) DefaultSessionSDK() (string, error) { return f.defSDK, f.defErr }

func TestAnyTidyRunnerInstalled(t *testing.T) {
	none := func(string) (string, error) { return "", errors.New("not found") }
	if anyTidyRunnerInstalled(none) {
		t.Fatal("expected false when no runner binary is installed")
	}
	for bin, want := range map[string]bool{"claude": true, "agy": true, "opencode": true, "codex": false} {
		only := func(name string) (string, error) {
			if name == bin {
				return "/usr/bin/" + bin, nil
			}
			return "", errors.New("not found")
		}
		if got := anyTidyRunnerInstalled(only); got != want {
			t.Fatalf("only %s installed: on = %v, want %v", bin, got, want)
		}
	}
}

func TestResolveTidyRunner(t *testing.T) {
	have := func(bins ...string) func(string) (string, error) {
		return func(name string) (string, error) {
			if slices.Contains(bins, name) {
				return "/bin/" + name, nil
			}
			return "", errors.New("not found")
		}
	}

	// Auto mode follows defaultSessionSdk when its binary is installed.
	sdk, bin, model, err := resolveTidyRunner(fakeTidySettings{defSDK: store.SDKAntigravity, model: "gemini-4-neon"}, have("agy", "claude"))
	if err != nil || sdk != store.SDKAntigravity || bin != "/bin/agy" || model != "gemini-4-neon" {
		t.Fatalf("auto agy: (%q, %q, %q, %v)", sdk, bin, model, err)
	}

	// Auto mode falls back to claude when defaultSessionSdk's binary is missing.
	// The saved model was for the SDK that is not there.
	sdk, bin, model, err = resolveTidyRunner(fakeTidySettings{defSDK: store.SDKAntigravity, model: "gemini-4-neon"}, have("claude"))
	if err != nil || sdk != store.SDKClaude || bin != "/bin/claude" || model != "" {
		t.Fatalf("auto fallback: (%q, %q, %q, %v)", sdk, bin, model, err)
	}
	// Claude as the default itself keeps the model saved for it.
	if sdk, _, model, err = resolveTidyRunner(fakeTidySettings{defSDK: store.SDKClaude, model: "opus"}, have("claude")); err != nil || sdk != store.SDKClaude || model != "opus" {
		t.Fatalf("auto claude: (%q, %q, %v)", sdk, model, err)
	}

	// Explicit SDK does not fall back to claude when missing.
	if _, _, _, err := resolveTidyRunner(fakeTidySettings{sdk: store.SDKOpenCode}, have("claude")); err == nil {
		t.Fatal("explicit missing opencode should fail rather than fall back")
	}

	// Explicit SDK succeeds when installed.
	sdk, bin, model, err = resolveTidyRunner(fakeTidySettings{sdk: store.SDKOpenCode, model: "opencode/x"}, have("opencode"))
	if err != nil || sdk != store.SDKOpenCode || bin != "/bin/opencode" || model != "opencode/x" {
		t.Fatalf("explicit opencode: (%q, %q, %q, %v)", sdk, bin, model, err)
	}

	// Codex's own sandbox does not start inside srt's: refused when chosen,
	// passed over for claude when it is only the default SDK.
	if _, _, _, err := resolveTidyRunner(fakeTidySettings{sdk: store.SDKCodex}, have("codex", "claude")); !errors.Is(err, errCodexTidy) {
		t.Fatalf("explicit codex = %v, want errCodexTidy", err)
	}
	sdk, _, model, err = resolveTidyRunner(fakeTidySettings{defSDK: store.SDKCodex, model: "gpt-6-astra"}, have("codex", "claude"))
	if err != nil || sdk != store.SDKClaude || model != "" {
		t.Fatalf("auto with codex default = (%q, %q, %v); want claude on its own default model", sdk, model, err)
	}
	if _, _, _, err := resolveTidyRunner(fakeTidySettings{defSDK: store.SDKCodex}, have("codex")); !errors.Is(err, errCodexTidy) {
		t.Fatalf("auto on a codex-only host = %v; want it to say why codex is refused", err)
	}

	// DB read errors fail closed.
	if _, _, _, err := resolveTidyRunner(fakeTidySettings{sdkErr: errors.New("db locked")}, have("claude")); err == nil {
		t.Fatal("sdk read error must fail closed")
	}
	if _, _, _, err := resolveTidyRunner(fakeTidySettings{modelErr: errors.New("db locked")}, have("claude")); err == nil {
		t.Fatal("model read error must fail closed")
	}
	if _, _, _, err := resolveTidyRunner(fakeTidySettings{defErr: errors.New("db locked")}, have("claude")); err == nil {
		t.Fatal("defaultSessionSdk read error must fail closed")
	}
}

func TestMemoryTidySrtFailClosedWhenNilSandbox(t *testing.T) {
	if err := memoryTidySrtReady(nil)(); err == nil {
		t.Fatal("nil sandbox SrtReady must fail closed")
	}
	if _, _, err := memoryTidySrtWrap(nil)(); err == nil {
		t.Fatal("nil sandbox SrtWrap must fail closed")
	}
}
