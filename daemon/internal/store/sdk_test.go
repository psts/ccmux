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
}
