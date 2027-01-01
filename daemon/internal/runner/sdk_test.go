package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

func TestBuildSpecAntigravity(t *testing.T) {
	paths := Paths{State: t.TempDir(), Runtime: t.TempDir()}
	cfg := Config{
		Sidecar:       func() (string, string, error) { return "/bin/claude-serve.mjs", "/usr/bin/node", nil },
		AgySidecar:    func() (string, string, error) { return "/bin/agy-serve.mjs", "/usr/bin/node", nil },
		Agy:           "/usr/local/bin/agy",
		AgyRunnerCode: "abc123",
		Peers:         "/usr/local/bin/ccmux-peers",
		Env:           func() []string { return []string{"HOME=/tmp/h", "PATH=/usr/bin"} },
		SessionEnv: func(store.RunnerSession) map[string]string {
			return map[string]string{
				"CCMUX_PANE_ID":           "p1",
				"ANTHROPIC_BASE_URL":      "http://127.0.0.1:7901/llm/pane/p1",
				"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-ccmux-proxy",
			}
		},
	}
	sess := store.RunnerSession{
		ID: "s1", Cwd: t.TempDir(), SDK: store.SDKAntigravity, Model: "gemini-4-neon",
		Effort: "high", PermissionMode: "acceptEdits", PaneID: "p1",
	}
	sp, err := cfg.BuildSpec(sess, paths)
	if err != nil {
		t.Fatal(err)
	}
	if sp.SDK != store.SDKAntigravity || sp.Script != "/bin/agy-serve.mjs" {
		t.Fatalf("spec sdk=%q script=%q", sp.SDK, sp.Script)
	}
	if !strings.Contains(sp.Runs, "agy=/usr/local/bin/agy") || !strings.Contains(sp.Runs, "code=abc123") {
		t.Fatalf("unexpected Runs mark: %q", sp.Runs)
	}
	for _, want := range []string{"--agy", "/usr/local/bin/agy", "--model", "gemini-4-neon", "--effort", "high", "--permission-mode", "acceptEdits", "--peers-command", "/usr/local/bin/ccmux-peers"} {
		if !slices.Contains(sp.Args, want) {
			t.Errorf("missing arg %q in %v", want, sp.Args)
		}
	}
	for _, kv := range sp.Env {
		if strings.HasPrefix(kv, "ANTHROPIC_BASE_URL=") || strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") {
			t.Errorf("Antigravity spec must not carry Claude proxy env: %q", kv)
		}
	}
	if !slices.Contains(sp.Env, "CCMUX_PANE_ID=p1") {
		t.Errorf("missing CCMUX_PANE_ID in env: %v", sp.Env)
	}
	if slices.Contains(sp.Args, "--auto-approve") {
		t.Errorf("personal session must not get --auto-approve: %v", sp.Args)
	}

	// Unattended task builder gets --auto-approve 1.
	builder := sess
	builder.Role = store.RoleBuilder
	bsp, err := cfg.BuildSpec(builder, paths)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(bsp.Args, "--auto-approve") {
		t.Errorf("builder session must get --auto-approve: %v", bsp.Args)
	}
}

func TestBuildSpecEnvDropsPlaceholderOAuthButKeepsUserToken(t *testing.T) {
	paths := Paths{State: t.TempDir(), Runtime: t.TempDir()}
	sess := store.RunnerSession{ID: "s1", Cwd: t.TempDir(), PaneID: "p1"}
	build := func(base []string) []string {
		t.Helper()
		cfg := Config{
			Sidecar: func() (string, string, error) { return "/bin/claude-serve.mjs", "/usr/bin/node", nil },
			Env:     func() []string { return base },
		}
		sp, err := cfg.BuildSpec(sess, paths)
		if err != nil {
			t.Fatal(err)
		}
		return sp.Env
	}
	if env := build([]string{"HOME=/tmp/h", "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-ccmux-proxy"}); slices.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-ccmux-proxy") {
		t.Errorf("inherited placeholder token should be stripped from daemon env: %v", env)
	}
	if env := build([]string{"HOME=/tmp/h", "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-real-user"}); !slices.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-real-user") {
		t.Errorf("user-supplied OAuth token should be preserved: %v", env)
	}
}

func TestBuildSpecClaudeDefaultsToOpus(t *testing.T) {
	paths := Paths{State: "/st", Runtime: "/run/s"}
	cfg := Config{Sidecar: func() (string, string, error) { return "/bin/claude-serve.mjs", "/usr/bin/node", nil }}

	sp, err := cfg.BuildSpec(store.RunnerSession{ID: "s-dflt", Cwd: "/repo", Kind: store.SessionLead}, paths)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sp.Args, " "); !strings.Contains(got, "--model opus") {
		t.Fatalf("empty Claude model should default to --model opus, got: %s", got)
	}

	pinned, err := cfg.BuildSpec(store.RunnerSession{ID: "s-pin", Cwd: "/repo", Kind: store.SessionLead, Model: "sonnet"}, paths)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pinned.Args, " "); !strings.Contains(got, "--model sonnet") {
		t.Fatalf("explicit Claude model pin should be preserved, got: %s", got)
	}
}

func TestAgyRunsMarkTracksInPlaceUpgrade(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(bin, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	m1 := AgyRunsMark(bin, "/s/serve.mjs", "code1")
	if err := os.WriteFile(bin, []byte("v2-longer"), 0o755); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(bin, future, future)
	m2 := AgyRunsMark(bin, "/s/serve.mjs", "code1")
	if m1 == m2 {
		t.Fatalf("AgyRunsMark did not change after in-place binary upgrade: %q", m1)
	}
}

func TestBuildSpecOpenCode(t *testing.T) {
	paths := Paths{State: t.TempDir(), Runtime: t.TempDir()}
	cfg := Config{
		Sidecar:       func() (string, string, error) { return "/bin/claude-serve.mjs", "/usr/bin/node", nil },
		AgySidecar:    func() (string, string, error) { return "/bin/agy-serve.mjs", "/usr/bin/node", nil },
		OpenCode:      "/usr/local/bin/opencode",
		AgyRunnerCode: "oc123",
		Peers:         "/usr/local/bin/ccmux-peers",
		Env:           func() []string { return []string{"HOME=/tmp/h", "PATH=/usr/bin"} },
		SessionEnv: func(store.RunnerSession) map[string]string {
			return map[string]string{
				"CCMUX_PANE_ID":           "p2",
				"ANTHROPIC_BASE_URL":      "http://127.0.0.1:7901/llm/pane/p2",
				"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-ccmux-proxy",
			}
		},
	}
	sess := store.RunnerSession{
		ID: "s-oc", Cwd: t.TempDir(), SDK: store.SDKOpenCode, Model: "opencode/deepseek-v4.1-flash-free",
		Effort: "high", PermissionMode: "acceptEdits", PaneID: "p2",
	}
	sp, err := cfg.BuildSpec(sess, paths)
	if err != nil {
		t.Fatal(err)
	}
	if sp.SDK != store.SDKOpenCode || sp.Script != "/bin/agy-serve.mjs" {
		t.Fatalf("spec sdk=%q script=%q", sp.SDK, sp.Script)
	}
	if !strings.Contains(sp.Runs, "opencode=/usr/local/bin/opencode") || !strings.Contains(sp.Runs, "code=oc123") {
		t.Fatalf("unexpected Runs mark: %q", sp.Runs)
	}
	for _, want := range []string{
		"--runtime", "opencode", "--opencode", "/usr/local/bin/opencode",
		"--model", "opencode/deepseek-v4.1-flash-free", "--effort", "high",
		"--permission-mode", "acceptEdits", "--peers-command", "/usr/local/bin/ccmux-peers",
	} {
		if !slices.Contains(sp.Args, want) {
			t.Errorf("missing arg %q in %v", want, sp.Args)
		}
	}
	for _, kv := range sp.Env {
		if strings.HasPrefix(kv, "ANTHROPIC_BASE_URL=") || strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") {
			t.Errorf("OpenCode spec must not carry Claude proxy env: %q", kv)
		}
	}
	if !slices.Contains(sp.Env, "CCMUX_PANE_ID=p2") {
		t.Errorf("missing CCMUX_PANE_ID in env: %v", sp.Env)
	}

	// Missing opencode binary returns a clear error.
	cfg.OpenCode = ""
	if _, err := cfg.BuildSpec(sess, paths); err == nil || !strings.Contains(err.Error(), "OpenCode") {
		t.Fatalf("missing opencode binary error = %v", err)
	}

	// OpenCode untoldTTL matches Antigravity's 1-hour quiet wait.
	if got := untoldTTL(&sess); got != agyQuiet {
		t.Fatalf("untoldTTL(opencode) = %v, want %v", got, agyQuiet)
	}
}

func TestOpenCodeRunsMarkTracksInPlaceUpgrade(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "opencode")
	if err := os.WriteFile(bin, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	m1 := OpenCodeRunsMark(bin, "/s/serve.mjs", "code1")
	if err := os.WriteFile(bin, []byte("v2-longer"), 0o755); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(bin, future, future)
	m2 := OpenCodeRunsMark(bin, "/s/serve.mjs", "code1")
	if m1 == m2 {
		t.Fatalf("OpenCodeRunsMark did not change after in-place binary upgrade: %q", m1)
	}
}

func TestBuildSpecCodex(t *testing.T) {
	paths := Paths{State: t.TempDir(), Runtime: t.TempDir()}
	cfg := Config{
		Sidecar:       func() (string, string, error) { return "/bin/claude-serve.mjs", "/usr/bin/node", nil },
		AgySidecar:    func() (string, string, error) { return "/bin/agy-serve.mjs", "/usr/bin/node", nil },
		CodexAcp:      "/usr/local/bin/codex-acp",
		AgyRunnerCode: "cx123",
		Peers:         "/usr/local/bin/ccmux-peers",
		Env:           func() []string { return []string{"HOME=/tmp/h", "PATH=/usr/bin"} },
		SessionEnv: func(store.RunnerSession) map[string]string {
			return map[string]string{
				"CCMUX_PANE_ID":           "p3",
				"ANTHROPIC_BASE_URL":      "http://127.0.0.1:7901/llm/pane/p3",
				"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-ccmux-proxy",
			}
		},
	}
	sess := store.RunnerSession{
		ID: "s-cx", Cwd: t.TempDir(), SDK: store.SDKCodex, Model: "gpt-6-astra",
		Effort: "ultra", PermissionMode: "auto", PaneID: "p3",
	}
	sp, err := cfg.BuildSpec(sess, paths)
	if err != nil {
		t.Fatal(err)
	}
	if sp.SDK != store.SDKCodex || sp.Script != "/bin/agy-serve.mjs" {
		t.Fatalf("spec sdk=%q script=%q", sp.SDK, sp.Script)
	}
	if !strings.Contains(sp.Runs, "codex-acp=/usr/local/bin/codex-acp") || !strings.Contains(sp.Runs, "code=cx123") {
		t.Fatalf("unexpected Runs mark: %q", sp.Runs)
	}
	for _, want := range []string{
		"--runtime", "codex", "--codex-acp", "/usr/local/bin/codex-acp",
		"--model", "gpt-6-astra", "--effort", "ultra",
		"--permission-mode", "auto", "--peers-command", "/usr/local/bin/ccmux-peers",
	} {
		if !slices.Contains(sp.Args, want) {
			t.Errorf("missing arg %q in %v", want, sp.Args)
		}
	}
	for _, kv := range sp.Env {
		if strings.HasPrefix(kv, "ANTHROPIC_BASE_URL=") || strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") {
			t.Errorf("Codex spec must not carry Claude proxy env: %q", kv)
		}
	}
	if !slices.Contains(sp.Env, "CCMUX_PANE_ID=p3") {
		t.Errorf("missing CCMUX_PANE_ID in env: %v", sp.Env)
	}

	// Missing codex-acp binary returns a clear error.
	cfg.CodexAcp = ""
	if _, err := cfg.BuildSpec(sess, paths); err == nil || !strings.Contains(err.Error(), "Codex") {
		t.Fatalf("missing codex-acp binary error = %v", err)
	}

	// Codex untoldTTL matches Antigravity's 1-hour quiet wait.
	if got := untoldTTL(&sess); got != agyQuiet {
		t.Fatalf("untoldTTL(codex) = %v, want %v", got, agyQuiet)
	}
}

func TestCodexRunsMarkTracksInPlaceUpgrade(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "codex-acp")
	if err := os.WriteFile(bin, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	m1 := CodexRunsMark(bin, "/s/serve.mjs", "code1")
	if err := os.WriteFile(bin, []byte("v2-longer"), 0o755); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(bin, future, future)
	m2 := CodexRunsMark(bin, "/s/serve.mjs", "code1")
	if m1 == m2 {
		t.Fatalf("CodexRunsMark did not change after in-place binary upgrade: %q", m1)
	}
}

func TestRestartRotatesConversationOnSDKSwitch(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	units := newUnits()
	paths := Paths{State: t.TempDir(), Runtime: t.TempDir()}
	cfg := Config{
		Sidecar:    func() (string, string, error) { return "/bin/claude.mjs", "/usr/bin/node", nil },
		AgySidecar: func() (string, string, error) { return "/bin/agy.mjs", "/usr/bin/node", nil },
		Agy:        "/usr/bin/agy",
	}
	sup := New(st, units, paths, cfg)
	sup.soon = func(string) {}

	sess, err := sup.Create(NewSession{Cwd: t.TempDir(), Model: "opus"})
	if err != nil {
		t.Fatal(err)
	}
	origConv := sess.ConversationID()

	// Switching SDK saves row without cutting the running spec yet.
	if err := sup.SetSDK(sess.ID, store.SDKAntigravity, "gemini-4-neon"); err != nil {
		t.Fatal(err)
	}
	spBefore, _ := ReadSpec(paths.SpecFile(sess.ID))
	if store.NormalizeSDK(spBefore.SDK) != store.SDKClaude {
		t.Fatalf("spec changed before restart: %q", spBefore.SDK)
	}

	// Restart detects SDK change, records Claude conversation in Left, and writes Antigravity spec.
	if err := sup.Restart(sess.ID); err != nil {
		t.Fatal(err)
	}
	row, _ := st.RunnerSession(sess.ID)
	if row.ConversationID() == origConv {
		t.Fatal("expected a new conversation id after SDK switch restart")
	}
	if !row.HasLeft(origConv) || row.LeftSDK(origConv) != store.SDKClaude {
		t.Fatalf("expected original Claude conv in Left: %+v", row.Left)
	}
	spAfter, _ := ReadSpec(paths.SpecFile(sess.ID))
	if spAfter.SDK != store.SDKAntigravity || spAfter.Script != "/bin/agy.mjs" {
		t.Fatalf("spec after restart: sdk=%q script=%q", spAfter.SDK, spAfter.Script)
	}

	// A failing spec build during SDK switch must not mutate SQLite or left_conversations.
	if err := sup.SetSDK(sess.ID, store.SDKClaude, "opus"); err != nil {
		t.Fatal(err)
	}
	sup.cfg.Sidecar = func() (string, string, error) { return "", "", errBoom }
	beforeFail, _ := st.RunnerSession(sess.ID)
	if err := sup.Restart(sess.ID); err == nil {
		t.Fatal("expected restart to fail when Sidecar errors")
	}
	afterFail, _ := st.RunnerSession(sess.ID)
	if afterFail.ConversationID() != beforeFail.ConversationID() || len(afterFail.Left) != len(beforeFail.Left) {
		t.Fatalf("failed SDK switch mutated DB: before=%+v after=%+v", beforeFail.Left, afterFail.Left)
	}
}

var errBoom = store.ErrNoSession

func TestBuildSpecClaudeThirdPartyCompatEnv(t *testing.T) {
	paths := Paths{State: t.TempDir(), Runtime: t.TempDir()}
	accounts := map[string]AccountMeta{
		"openrouter": {Kind: "openai", ManualOnly: true, APIKeySet: true},
		"zai":        {Kind: "anthropic", ManualOnly: true, APIKeySet: true},
		"backup-sub": {Kind: "claude", ManualOnly: true, APIKeySet: true},
		"org-key":    {Kind: "anthropic", ManualOnly: false, APIKeySet: true},
	}
	cfg := Config{
		Sidecar: func() (string, string, error) { return "/bin/claude.mjs", "/usr/bin/node", nil },
		Env:     func() []string { return []string{"HOME=/tmp/h", "PATH=/usr/bin"} },
		AccountInfo: func(name string) (AccountMeta, bool, error) {
			if name == "broken" {
				return AccountMeta{}, false, errors.New("db locked")
			}
			a, ok := accounts[name]
			return a, ok, nil
		},
	}

	// OpenRouter with explicit model sets betas flag + all model/subagent env vars.
	spOR, err := cfg.BuildSpec(store.RunnerSession{
		ID: "s-or", Cwd: t.TempDir(), LLMAccount: "openrouter", Model: "deepseek/deepseek-chat",
	}, paths)
	if err != nil {
		t.Fatal(err)
	}
	if spOR.LLMAccount != "openrouter" {
		t.Fatalf("spOR.LLMAccount = %q, want openrouter", spOR.LLMAccount)
	}
	for _, want := range []string{
		"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1",
		"ANTHROPIC_MODEL=deepseek/deepseek-chat",
		"ANTHROPIC_DEFAULT_OPUS_MODEL=deepseek/deepseek-chat",
		"ANTHROPIC_DEFAULT_SONNET_MODEL=deepseek/deepseek-chat",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=deepseek/deepseek-chat",
		"CLAUDE_CODE_SUBAGENT_MODEL=deepseek/deepseek-chat",
	} {
		if !slices.Contains(spOR.Env, want) {
			t.Errorf("openrouter spec missing %q in %v", want, spOR.Env)
		}
	}

	// Z.ai with empty model sets betas flag, leaves ANTHROPIC_DEFAULT_* unset so provider maps tiers.
	spZai, err := cfg.BuildSpec(store.RunnerSession{
		ID: "s-zai", Cwd: t.TempDir(), LLMAccount: "zai", Model: "",
	}, paths)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(spZai.Env, "CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1") {
		t.Errorf("zai spec missing CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1: %v", spZai.Env)
	}
	for _, kv := range spZai.Env {
		if strings.HasPrefix(kv, "ANTHROPIC_MODEL=") ||
			strings.HasPrefix(kv, "ANTHROPIC_DEFAULT_") ||
			strings.HasPrefix(kv, "CLAUDE_CODE_SUBAGENT_MODEL=") {
			t.Errorf("zai spec with empty model should not set %q", kv)
		}
	}

	// Unreadable account metadata fails closed instead of silently dropping compat env.
	if _, err := cfg.BuildSpec(store.RunnerSession{ID: "s-broken", Cwd: t.TempDir(), LLMAccount: "broken"}, paths); err == nil {
		t.Fatal("expected BuildSpec error when AccountInfo fails")
	}

	// First-party Claude subscription (even manualOnly) and non-manual anthropic get no third-party compat env.
	for _, acct := range []string{"backup-sub", "org-key", ""} {
		sp, err := cfg.BuildSpec(store.RunnerSession{
			ID: "s-1p", Cwd: t.TempDir(), LLMAccount: acct, Model: "sonnet",
		}, paths)
		if err != nil {
			t.Fatal(err)
		}
		for _, kv := range sp.Env {
			if strings.HasPrefix(kv, "CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=") ||
				strings.HasPrefix(kv, "ANTHROPIC_DEFAULT_") ||
				strings.HasPrefix(kv, "CLAUDE_CODE_SUBAGENT_MODEL=") {
				t.Errorf("account %q should not receive third-party compat env %q", acct, kv)
			}
		}
	}
}

func TestSupervisorSetAccountAndSDKClear(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	units := newUnits()
	paths := Paths{State: t.TempDir(), Runtime: t.TempDir()}
	var synced []string
	cfg := Config{
		Sidecar:    func() (string, string, error) { return "/bin/claude.mjs", "/usr/bin/node", nil },
		AgySidecar: func() (string, string, error) { return "/bin/agy.mjs", "/usr/bin/node", nil },
		Agy:        "/usr/bin/agy",
		OpenCode:   "/usr/bin/opencode",
		CodexAcp:   "/usr/bin/codex-acp",
		SessionEnv: func(sess store.RunnerSession) map[string]string {
			return map[string]string{"ANTHROPIC_BASE_URL": "http://127.0.0.1:7901/llm/pane/" + sess.PaneID}
		},
		AccountInfo: func(name string) (AccountMeta, bool, error) {
			switch name {
			case "openrouter":
				return AccountMeta{Kind: "openai", ManualOnly: true, APIKeySet: true}, true, nil
			case "zai":
				return AccountMeta{Kind: "anthropic", ManualOnly: true, APIKeySet: true}, true, nil
			}
			return AccountMeta{}, false, nil
		},
		SyncPaneRoute: func(paneID, account string) error {
			synced = append(synced, paneID+"="+account)
			return nil
		},
	}
	sup := New(st, units, paths, cfg)
	sup.soon = func(string) {}

	if err := sup.SetAccount("missing", "openrouter", "deepseek/deepseek-chat"); err != store.ErrNoSession {
		t.Fatalf("SetAccount(missing) = %v, want ErrNoSession", err)
	}

	sess, err := sup.Create(NewSession{Cwd: t.TempDir(), WorkspaceID: "ws-app", LLMAccount: "openrouter", Model: "deepseek/deepseek-chat"})
	if err != nil {
		t.Fatal(err)
	}
	sp, _ := ReadSpec(paths.SpecFile(sess.ID))
	if sp.LLMAccount != "openrouter" || !slices.Contains(sp.Env, "ANTHROPIC_DEFAULT_HAIKU_MODEL=deepseek/deepseek-chat") {
		t.Fatalf("initial spec missing openrouter compat env: %+v", sp)
	}
	if len(synced) != 1 || synced[0] != sess.PaneID+"=openrouter" {
		t.Fatalf("initial SyncPaneRoute = %v, want [%s=openrouter]", synced, sess.PaneID)
	}

	// SetAccount updates row without mutating pane route until restart.
	if err := sup.SetAccount(sess.ID, "", "opus"); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 {
		t.Fatalf("SetAccount must not mutate pane route before restart, got %v", synced)
	}
	if err := sup.Restart(sess.ID); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 2 || synced[1] != sess.PaneID+"=" {
		t.Fatalf("Restart after clearing account should clear pane route, got %v", synced)
	}
	sp2, _ := ReadSpec(paths.SpecFile(sess.ID))
	if sp2.LLMAccount != "" || slices.Contains(sp2.Env, "CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1") {
		t.Fatalf("after clearing account + restart, spec still had third-party env: %+v", sp2)
	}

	// Re-pin account, then switch SDK away from Claude -> clears LLMAccount and syncs empty route on restart.
	if err := sup.SetAccount(sess.ID, "openrouter", "qwen/qwen3-coder"); err != nil {
		t.Fatal(err)
	}
	if err := sup.SetSDK(sess.ID, store.SDKAntigravity, "gemini-4-neon"); err != nil {
		t.Fatal(err)
	}
	row, _ := st.RunnerSession(sess.ID)
	if row.LLMAccount != "" {
		t.Fatalf("SetSDK(antigravity) left LLMAccount=%q, want empty", row.LLMAccount)
	}
	if err := sup.Restart(sess.ID); err != nil {
		t.Fatal(err)
	}
	if len(synced) != 3 || synced[2] != sess.PaneID+"=" {
		t.Fatalf("Restart after SDK switch should clear pane route, got %v", synced)
	}

	// Restart failure in BuildSpec (e.g. deleted pinned account) leaves live pane route untouched.
	if err := sup.SetSDK(sess.ID, store.SDKClaude, "opus"); err != nil {
		t.Fatal(err)
	}
	if err := sup.SetAccount(sess.ID, "deleted-acct", "deepseek/deepseek-r1"); err != nil {
		t.Fatal(err)
	}
	beforeFail := len(synced)
	if err := sup.Restart(sess.ID); err == nil {
		t.Fatal("Restart with deleted pinned account should fail BuildSpec")
	}
	if len(synced) != beforeFail {
		t.Fatalf("failed Restart must not call SyncPaneRoute, got %v", synced)
	}

	// Done session refuses SetAccount.
	if err := sup.SetWanted(sess.ID, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	if err := sup.SetAccount(sess.ID, "openrouter", ""); err != ErrSessionDone {
		t.Fatalf("SetAccount(done) = %v, want ErrSessionDone", err)
	}

	// OpenCode and Codex sessions sync their pinned LLM account routes and clear on unpin.
	ocSess, err := sup.Create(NewSession{Cwd: t.TempDir(), WorkspaceID: "ws-app", SDK: store.SDKOpenCode, LLMAccount: "zai", Model: "glm-4.7"})
	if err != nil {
		t.Fatal(err)
	}
	if synced[len(synced)-1] != ocSess.PaneID+"=zai" {
		t.Fatalf("OpenCode Create SyncPaneRoute = %v, want %s=zai", synced, ocSess.PaneID)
	}
	cxSess, err := sup.Create(NewSession{Cwd: t.TempDir(), WorkspaceID: "ws-app", SDK: store.SDKCodex, LLMAccount: "openrouter", Model: "deepseek/deepseek-chat"})
	if err != nil {
		t.Fatal(err)
	}
	if synced[len(synced)-1] != cxSess.PaneID+"=openrouter" {
		t.Fatalf("Codex Create SyncPaneRoute = %v, want %s=openrouter", synced, cxSess.PaneID)
	}
	if err := sup.SetAccount(cxSess.ID, "", "gpt-6-astra"); err != nil {
		t.Fatal(err)
	}
	if err := sup.Restart(cxSess.ID); err != nil {
		t.Fatal(err)
	}
	if synced[len(synced)-1] != cxSess.PaneID+"=" {
		t.Fatalf("Codex unpin Restart SyncPaneRoute = %v, want %s=", synced, cxSess.PaneID)
	}
}

func TestBuildSpecOpenCodeAndCodexPinnedLLMAccount(t *testing.T) {
	paths := Paths{State: t.TempDir(), Runtime: t.TempDir()}
	accounts := map[string]AccountMeta{
		"openrouter": {Kind: "openai", ManualOnly: true, APIKeySet: true},
		"zai":        {Kind: "anthropic", ManualOnly: true, APIKeySet: true},
		"sub":        {Kind: "claude", ManualOnly: false, APIKeySet: true},
		"keyless":    {Kind: "openai", ManualOnly: true, APIKeySet: false},
		"codex-pass": {Kind: "codex", ManualOnly: false, APIKeySet: false},
	}
	cfg := Config{
		AgySidecar: func() (string, string, error) { return "/bin/agy-serve.mjs", "/usr/bin/node", nil },
		OpenCode:   "/usr/local/bin/opencode",
		CodexAcp:   "/usr/local/bin/codex-acp",
		Env: func() []string {
			return []string{"HOME=/tmp/h", "CCMUX_OPENCODE_PROXY_URL=http://stale", "CODEX_CONFIG={\"stale\":true}"}
		},
		SessionEnv: func(sess store.RunnerSession) map[string]string {
			return map[string]string{
				"CCMUX_PANE_ID":           sess.PaneID,
				"ANTHROPIC_BASE_URL":      "http://127.0.0.1:7901/llm/pane/" + sess.PaneID,
				"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-ccmux-proxy",
			}
		},
		AccountInfo: func(name string) (AccountMeta, bool, error) {
			if name == "broken" {
				return AccountMeta{}, false, errors.New("db error")
			}
			a, ok := accounts[name]
			return a, ok, nil
		},
	}

	// OpenCode pinned to OpenRouter sets CCMUX_OPENCODE_PROXY_* and strips Claude proxy vars.
	ocOR, err := cfg.BuildSpec(store.RunnerSession{
		ID: "oc-or", Cwd: t.TempDir(), SDK: store.SDKOpenCode, PaneID: "p-oc", LLMAccount: "openrouter", Model: "deepseek/deepseek-chat",
	}, paths)
	if err != nil {
		t.Fatal(err)
	}
	if ocOR.LLMAccount != "openrouter" {
		t.Fatalf("ocOR.LLMAccount = %q, want openrouter", ocOR.LLMAccount)
	}
	for _, want := range []string{
		"CCMUX_OPENCODE_PROXY_URL=http://127.0.0.1:7901/llm/pane/p-oc",
		"CCMUX_OPENCODE_PROXY_KIND=openai",
		"CCMUX_OPENCODE_PROXY_ACCOUNT=openrouter",
	} {
		if !slices.Contains(ocOR.Env, want) {
			t.Errorf("ocOR.Env missing %q: %v", want, ocOR.Env)
		}
	}
	for _, kv := range ocOR.Env {
		if strings.HasPrefix(kv, "ANTHROPIC_BASE_URL=") || strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") || strings.HasPrefix(kv, "CODEX_CONFIG=") {
			t.Errorf("ocOR.Env leaked forbidden var %q", kv)
		}
	}

	// OpenCode pinned to anthropic-kind Z.ai sets kind=anthropic.
	ocZai, err := cfg.BuildSpec(store.RunnerSession{
		ID: "oc-zai", Cwd: t.TempDir(), SDK: store.SDKOpenCode, PaneID: "p-zai", LLMAccount: "zai",
	}, paths)
	if err != nil || !slices.Contains(ocZai.Env, "CCMUX_OPENCODE_PROXY_KIND=anthropic") {
		t.Fatalf("ocZai = %+v err=%v", ocZai.Env, err)
	}

	// Unpinned OpenCode drops stale daemon CCMUX_OPENCODE_PROXY_URL and sets none.
	ocUnpinned, err := cfg.BuildSpec(store.RunnerSession{
		ID: "oc-none", Cwd: t.TempDir(), SDK: store.SDKOpenCode, PaneID: "p-none",
	}, paths)
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range ocUnpinned.Env {
		if strings.HasPrefix(kv, "CCMUX_OPENCODE_PROXY_") {
			t.Errorf("unpinned OpenCode should not carry %q", kv)
		}
	}

	// Codex pinned to OpenRouter sets CCMUX_CODEX_PROXY_* and records LLMAccount.
	cxOR, err := cfg.BuildSpec(store.RunnerSession{
		ID: "cx-or", Cwd: t.TempDir(), SDK: store.SDKCodex, PaneID: "p-cx", LLMAccount: "openrouter", Model: "deepseek/deepseek-chat",
	}, paths)
	if err != nil {
		t.Fatal(err)
	}
	if cxOR.LLMAccount != "openrouter" {
		t.Fatalf("cxOR.LLMAccount = %q, want openrouter", cxOR.LLMAccount)
	}
	for _, want := range []string{
		"CCMUX_CODEX_PROXY_URL=http://127.0.0.1:7901/llm/pane/p-cx",
		"CCMUX_CODEX_PROXY_ACCOUNT=openrouter",
	} {
		if !slices.Contains(cxOR.Env, want) {
			t.Errorf("cxOR.Env missing %q: %v", want, cxOR.Env)
		}
	}

	// Invalid / missing / keyless / incompatible accounts fail BuildSpec closed.
	for _, tc := range []struct{ sdk, acct string }{
		{store.SDKOpenCode, "missing"},
		{store.SDKOpenCode, "broken"},
		{store.SDKOpenCode, "keyless"},
		{store.SDKOpenCode, "codex-pass"},
		{store.SDKCodex, "missing"},
		{store.SDKCodex, "broken"},
		{store.SDKCodex, "keyless"},
		{store.SDKCodex, "zai"},
		{store.SDKCodex, "sub"},
	} {
		if _, err := cfg.BuildSpec(store.RunnerSession{
			ID: "s-bad", Cwd: t.TempDir(), SDK: tc.sdk, PaneID: "p-bad", LLMAccount: tc.acct,
		}, paths); err == nil {
			t.Errorf("BuildSpec(%s, %s) succeeded, want error", tc.sdk, tc.acct)
		}
	}

	// Missing proxy URL fails BuildSpec closed for pinned OpenCode/Codex.
	cfgNoProxy := cfg
	cfgNoProxy.SessionEnv = func(sess store.RunnerSession) map[string]string {
		return map[string]string{"CCMUX_PANE_ID": sess.PaneID}
	}
	for _, sdk := range []string{store.SDKOpenCode, store.SDKCodex} {
		if _, err := cfgNoProxy.BuildSpec(store.RunnerSession{
			ID: "s-noproxy", Cwd: t.TempDir(), SDK: sdk, PaneID: "p-np", LLMAccount: "openrouter",
		}, paths); err == nil {
			t.Errorf("BuildSpec(%s) without proxy URL succeeded, want error", sdk)
		}
	}
}
