package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/harness"
)

func TestOpenCodeVersion(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "opencode")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo 'opencode v2.2.5'; exit 0; fi\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := OpenCodeVersion(context.Background(), bin); got != "opencode v2.2.5" {
		t.Fatalf("OpenCodeVersion = %q, want %q", got, "opencode v2.2.5")
	}
	if got := OpenCodeVersion(context.Background(), ""); got != "" {
		t.Fatalf("empty binary OpenCodeVersion = %q, want empty", got)
	}
}

func TestOpenCodeAvailableModels(t *testing.T) {
	if _, err := harness.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	countFile := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "fake-opencode")
	script := `#!/bin/sh
echo x >> ` + countFile + `
if [ "$1" = "models" ]; then
  printf 'openai/gpt-6-sol\nopencode/flint-v1.1-free\nopencode/deepseek-v4.1-flash-free\nopenai/gpt-5.6-max\n'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	models, err := OpenCodeAvailableModels(context.Background(), root, bin)
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 4 {
		t.Fatalf("got %d models: %+v", len(models), models)
	}
	wantOrder := []string{
		"opencode/deepseek-v4.1-flash-free",
		"opencode/flint-v1.1-free",
		"openai/gpt-5.6-max",
		"openai/gpt-6-sol",
	}
	for i, want := range wantOrder {
		if models[i].Value != want || models[i].Model != want {
			t.Errorf("model[%d] = %+v, want %q", i, models[i], want)
		}
	}

	// Second call within TTL hits cache without re-running binary.
	cached, err := OpenCodeAvailableModels(context.Background(), root, bin)
	if err != nil || len(cached) != 4 {
		t.Fatalf("cached call: len=%d err=%v", len(cached), err)
	}
	rawCalls, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(strings.Fields(string(rawCalls))); got != 1 {
		t.Fatalf("expected 1 binary invocation (cached), got %d", got)
	}
}

func TestOpenCodeOfflineSessionsAndMessages(t *testing.T) {
	nodeBin, err := harness.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	workDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fake-opencode-acp")
	acpStub := `#!` + nodeBin + `
import { createInterface } from "node:readline";
const workDir = ` + mustJSON(t, workDir) + `;
const rl = createInterface({ input: process.stdin });
rl.on("line", (line) => {
  if (!line.trim()) return;
  const msg = JSON.parse(line);
  if (msg.method === "initialize") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { protocolVersion: 1, agentInfo: { name: "opencode", version: "2.2.5" } } }) + "\n");
  } else if (msg.method === "session/list") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: msg.id, result: { sessions: [
      { sessionId: "oc-1", title: "First", cwd: workDir, updatedAt: "2026-12-20T10:00:00Z" },
      { sessionId: "oc-other", title: "Other", cwd: "/elsewhere", updatedAt: "2026-12-21T10:00:00Z" },
    ] } }) + "\n");
  } else if (msg.method === "session/load") {
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", method: "session/update", params: { sessionId: msg.params.sessionId, update: { sessionUpdate: "user_message_chunk", content: { type: "text", text: "Hi OpenCode" } } } }) + "\n");
    process.stdout.write(JSON.stringify({ jsonrpc: "2.0", method: "session/update", params: { sessionId: msg.params.sessionId, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Hello back!" } } } }) + "\n");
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
	sessions, err := OpenCodeOfflineSessions(context.Background(), root, bin, workDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != "oc-1" || sessions[0].Title != "First" {
		t.Fatalf("OpenCodeOfflineSessions = %+v, want [oc-1]", sessions)
	}

	raw, err := OpenCodeOfflineMessages(context.Background(), root, bin, workDir, "oc-1")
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
	if len(msgs) != 2 || msgs[0].Parts[0].Text != "Hi OpenCode" || msgs[1].Parts[0].Text != "Hello back!" {
		t.Fatalf("unexpected exported messages: %s", raw)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
