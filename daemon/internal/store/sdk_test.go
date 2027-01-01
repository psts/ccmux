package store

import (
	"path/filepath"
	"testing"
)

func TestRunnerSessionSDK(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Empty SDK on insert reads as claude via SDKName.
	if err := st.AddRunnerSession(RunnerSession{ID: "s1", Cwd: "/tmp", Wanted: SessionRunning, CreatedAt: 1, UpdatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	got, err := st.RunnerSession("s1")
	if err != nil || got == nil {
		t.Fatalf("read s1: %v, %v", got, err)
	}
	if got.SDK != "" || got.SDKName() != SDKClaude {
		t.Fatalf("got sdk=%q name=%q, want empty/claude", got.SDK, got.SDKName())
	}

	// Update SDK + model together.
	if err := st.SetRunnerSessionSDK("s1", SDKAntigravity, "gemini-4-neon", 2); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s1")
	if got.SDKName() != SDKAntigravity || got.Model != "gemini-4-neon" {
		t.Fatalf("after SetRunnerSessionSDK: sdk=%q model=%q", got.SDK, got.Model)
	}

	// SwitchConversationSDK leaves the previous conversation tagged with its SDK.
	left := LeftConversation{ID: "s1", At: 3, Key: "sdk-switch", SDK: SDKClaude}
	if err := st.SwitchConversationSDK("s1", left, "conv-2", SDKAntigravity, "gemini-4-hydrogen", 3); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s1")
	if got.ConversationID() != "conv-2" || got.SDKName() != SDKAntigravity || got.Model != "gemini-4-hydrogen" {
		t.Fatalf("after switch: conv=%q sdk=%q model=%q", got.ConversationID(), got.SDK, got.Model)
	}
	if !got.HasLeft("s1") || got.LeftSDK("s1") != SDKClaude {
		t.Fatalf("left conversation: has=%v sdk=%q", got.HasLeft("s1"), got.LeftSDK("s1"))
	}
	if got.LeftSDK("unknown") != SDKAntigravity {
		t.Fatalf("unknown conv should fall back to session SDK, got %q", got.LeftSDK("unknown"))
	}

	// Non-existent session returns ErrNoSession.
	if err := st.SetRunnerSessionSDK("missing", SDKClaude, "opus", 4); err != ErrNoSession {
		t.Fatalf("missing SetRunnerSessionSDK: got %v, want ErrNoSession", err)
	}

	// OpenCode is a valid runner SDK, while task builder modes stay Claude/Antigravity.
	if !ValidSDK(SDKOpenCode) {
		t.Fatal("ValidSDK(SDKOpenCode) = false, want true")
	}
	if ValidBuilderMode(SDKOpenCode) {
		t.Fatal("ValidBuilderMode(SDKOpenCode) = true, want false")
	}
	if err := st.SetRunnerSessionSDK("s1", SDKOpenCode, "opencode/deepseek-v4.1-flash-free", 5); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s1")
	if got.SDKName() != SDKOpenCode || got.Model != "opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("after OpenCode SetRunnerSessionSDK: sdk=%q model=%q", got.SDK, got.Model)
	}

	// Codex is a valid runner SDK, while task builder modes stay Claude/Antigravity.
	if !ValidSDK(SDKCodex) {
		t.Fatal("ValidSDK(SDKCodex) = false, want true")
	}
	if ValidBuilderMode(SDKCodex) {
		t.Fatal("ValidBuilderMode(SDKCodex) = true, want false")
	}
	if err := st.SetRunnerSessionSDK("s1", SDKCodex, "gpt-6-astra", 6); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s1")
	if got.SDKName() != SDKCodex || got.Model != "gpt-6-astra" {
		t.Fatalf("after Codex SetRunnerSessionSDK: sdk=%q model=%q", got.SDK, got.Model)
	}
}

func TestRunnerSessionLLMAccount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.AddRunnerSession(RunnerSession{
		ID: "s-acct", Cwd: "/tmp", Wanted: SessionRunning, SDK: SDKClaude,
		LLMAccount: "openrouter", Model: "deepseek/deepseek-chat", CreatedAt: 1, UpdatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := st.RunnerSession("s-acct")
	if err != nil || got == nil {
		t.Fatalf("read s-acct: %v, %v", got, err)
	}
	if got.LLMAccount != "openrouter" || got.Model != "deepseek/deepseek-chat" {
		t.Fatalf("got llmAccount=%q model=%q", got.LLMAccount, got.Model)
	}

	// SetRunnerSessionAccount updates llm_account and model.
	if err := st.SetRunnerSessionAccount("s-acct", "zai", "", 2); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s-acct")
	if got.LLMAccount != "zai" || got.Model != "" {
		t.Fatalf("after SetRunnerSessionAccount: llmAccount=%q model=%q", got.LLMAccount, got.Model)
	}
	if err := st.SetRunnerSessionAccount("missing", "zai", "", 2); err != ErrNoSession {
		t.Fatalf("missing SetRunnerSessionAccount: got %v, want ErrNoSession", err)
	}

	// StartCleanConversation preserves llm_account.
	if err := st.StartCleanConversation("s-acct", LeftConversation{ID: "s-acct", At: 3, Key: "k1"}, "conv-clean", 3); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s-acct")
	if got.LLMAccount != "zai" {
		t.Fatalf("StartCleanConversation lost llmAccount: %q", got.LLMAccount)
	}

	// SwitchConversationSDK staying on Claude preserves llm_account.
	if err := st.SwitchConversationSDK("s-acct", LeftConversation{ID: "conv-clean", At: 4, Key: "k2", SDK: SDKClaude}, "conv-c2", SDKClaude, "glm-4.7", 4); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s-acct")
	if got.LLMAccount != "zai" || got.Model != "glm-4.7" {
		t.Fatalf("SwitchConversationSDK(claude) lost llmAccount: %+v", got)
	}

	// Switching to non-Claude SDK via SwitchConversationSDK clears llm_account.
	if err := st.SwitchConversationSDK("s-acct", LeftConversation{ID: "conv-c2", At: 5, Key: "k3", SDK: SDKClaude}, "conv-agy", SDKAntigravity, "gemini-4-neon", 5); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s-acct")
	if got.LLMAccount != "" || got.SDKName() != SDKAntigravity {
		t.Fatalf("SwitchConversationSDK(antigravity) should clear llmAccount: %+v", got)
	}

	// Re-pin on Claude, then switch away via SetRunnerSessionSDK -> clears llm_account.
	if err := st.SetRunnerSessionSDK("s-acct", SDKClaude, "", 6); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunnerSessionAccount("s-acct", "openrouter", "qwen/qwen3-coder", 7); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunnerSessionSDK("s-acct", SDKOpenCode, "opencode/model", 8); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s-acct")
	if got.LLMAccount != "" || got.SDKName() != SDKOpenCode {
		t.Fatalf("SetRunnerSessionSDK(opencode) should clear llmAccount: %+v", got)
	}

	// SupportsLLMAccount allows Claude, OpenCode, and Codex; refuses Antigravity.
	for _, tc := range []struct {
		sdk  string
		want bool
	}{
		{"", true},
		{SDKClaude, true},
		{SDKOpenCode, true},
		{SDKCodex, true},
		{SDKAntigravity, false},
		{"unknown", false},
	} {
		if got := SupportsLLMAccount(tc.sdk); got != tc.want {
			t.Errorf("SupportsLLMAccount(%q) = %v, want %v", tc.sdk, got, tc.want)
		}
	}

	// Pinning on OpenCode, then switching to Codex or Claude clears llm_account.
	if err := st.SetRunnerSessionAccount("s-acct", "zai", "glm-4.7", 9); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunnerSessionSDK("s-acct", SDKCodex, "gpt-6-astra", 10); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s-acct")
	if got.LLMAccount != "" || got.SDKName() != SDKCodex {
		t.Fatalf("SetRunnerSessionSDK(opencode->codex) should clear llmAccount: %+v", got)
	}

	// Pinning on Codex, staying on Codex via SwitchConversationSDK preserves llm_account; switching to Claude clears it.
	if err := st.SetRunnerSessionAccount("s-acct", "openrouter", "deepseek/deepseek-chat", 11); err != nil {
		t.Fatal(err)
	}
	if err := st.SwitchConversationSDK("s-acct", LeftConversation{ID: "conv-agy", At: 12, Key: "k4", SDK: SDKCodex}, "conv-cx2", SDKCodex, "deepseek/deepseek-r1", 12); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s-acct")
	if got.LLMAccount != "openrouter" || got.Model != "deepseek/deepseek-r1" {
		t.Fatalf("SwitchConversationSDK(codex->codex) lost llmAccount: %+v", got)
	}
	if err := st.SwitchConversationSDK("s-acct", LeftConversation{ID: "conv-cx2", At: 13, Key: "k5", SDK: SDKCodex}, "conv-cl3", SDKClaude, "opus", 13); err != nil {
		t.Fatal(err)
	}
	got, _ = st.RunnerSession("s-acct")
	if got.LLMAccount != "" || got.SDKName() != SDKClaude {
		t.Fatalf("SwitchConversationSDK(codex->claude) should clear llmAccount: %+v", got)
	}

	// Re-opening the same DB verifies migrateSessionLLMAccount is idempotent.
	st.Close()
	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen DB: %v", err)
	}
	st2.Close()
}
