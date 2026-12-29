package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"ccmux.dev/ccmuxd/internal/harness"
)

func TestCodexVersion(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex-acp")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo '@agentclientprotocol/codex-acp 2.18.0'; exit 0; fi\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := CodexVersion(context.Background(), bin); got != "@agentclientprotocol/codex-acp 2.18.0" {
		t.Fatalf("CodexVersion = %q, want %q", got, "@agentclientprotocol/codex-acp 2.18.0")
	}
	if got := CodexVersion(context.Background(), ""); got != "" {
		t.Fatalf("empty binary CodexVersion = %q, want empty", got)
	}
}

func TestCodexAvailableModels(t *testing.T) {
	if _, err := harness.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	codexHome := t.TempDir()
	cache := `{"models":[
		{"slug":"gpt-6-astra","display_name":"GPT-6-Astra","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"},{"effort":"ultra"}]},
		{"slug":"secret-hidden","display_name":"Secret","visibility":"hide"},
		{"slug":"gpt-5.6-sol","display_name":"GPT-5.6-Sol","visibility":"list","supported_reasoning_levels":[{"effort":"medium"}]}
	]}`
	if err := os.WriteFile(filepath.Join(codexHome, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexHome)

	bin := filepath.Join(t.TempDir(), "codex-acp")
	root := t.TempDir()
	models, err := CodexAvailableModels(context.Background(), root, bin)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 || models[0].Value != "gpt-6-astra" || models[1].Value != "gpt-5.6-sol" {
		t.Fatalf("unexpected models: %+v", models)
	}
	if len(models[0].Efforts) != 3 || models[0].Efforts[2] != "ultra" {
		t.Fatalf("unexpected efforts on gpt-6-astra: %+v", models[0].Efforts)
	}

	// Remove cache file; second call within TTL still returns cached list.
	if err := os.Remove(filepath.Join(codexHome, "models_cache.json")); err != nil {
		t.Fatal(err)
	}
	cached, err := CodexAvailableModels(context.Background(), root, bin)
	if err != nil || len(cached) != 2 || cached[0].Value != "gpt-6-astra" {
		t.Fatalf("cached call: %+v err=%v", cached, err)
	}
}

func TestCodexOfflineSessionsAndMessages(t *testing.T) {
	nodeBin, err := harness.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	workDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fake-codex-acp")
	acpStub := `#!` + nodeBin + `
import { createInterface } from "node:readline";
if (process.argv.length > 2) {
  process.stderr.write("unexpected args: " + JSON.stringify(process.argv.slice(2)) + "\n");
  process.exit(2);
}
const workDir = ` + mustJSON(t, workDir) + `;
const rl = createInterface({ input: process.stdin });
rl.on("line", (line) => {
  if (!line.trim()) return;
  const msg = JSON.parse(line);
  if (msg.method === "initialize") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { protocolVersion: 1, agentInfo: { name: "codex-acp", version: "2.18.0" } } }) + "\n");
  } else if (msg.method === "session/list") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { sessions: [
      { sessionId: "cx-1", title: "Codex Chat", cwd: workDir, updatedAt: "2026-12-28T10:00:00Z" },
      { sessionId: "cx-other", title: "Other", cwd: "/elsewhere", updatedAt: "2026-12-29T10:00:00Z" },
    ] } }) + "\n");
  } else if (msg.method === "session/load") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", method: "session/update", params: { sessionId: msg.params.sessionId, update: { sessionUpdate: "user_message_chunk", content: { type: "text", text: "Hi Codex" } } } }) + "\n");
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", method: "session/update", params: { sessionId: msg.params.sessionId, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Hello from Codex!" } } } }) + "\n");
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: {} }) + "\n");
  } else if (msg.method === "session/close") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: {} }) + "\n");
  }
});
`
	if err := os.WriteFile(bin, []byte(acpStub), 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	sessions, err := CodexOfflineSessions(context.Background(), root, bin, workDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != "cx-1" || sessions[0].Title != "Codex Chat" {
		t.Fatalf("CodexOfflineSessions = %+v, want [cx-1]", sessions)
	}

	raw, err := CodexOfflineMessages(context.Background(), root, bin, workDir, "cx-1")
	if err != nil {
		t.Fatal(err)
	}
	var msgs []struct {
		Info  struct{ Role string }   `json:"info"`
		Parts []struct{ Text string } `json:"parts"`
	}
	if err := json.Unmarshal(raw, &msgs); err != nil {
		t.Fatalf("unmarshal messages: %v (%s)", err, raw)
	}
	if len(msgs) != 2 || msgs[0].Parts[0].Text != "Hi Codex" || msgs[1].Parts[0].Text != "Hello from Codex!" {
		t.Fatalf("unexpected exported messages: %s", raw)
	}
}
