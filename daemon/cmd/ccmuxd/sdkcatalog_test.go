package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/store"
)

func TestHostSDKCatalogOpenCode(t *testing.T) {
	if _, err := harness.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	ocBin := filepath.Join(dir, "fake-opencode")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo "opencode v2.2.5"; exit 0; fi
if [ "$1" = "models" ]; then printf "openai/gpt-6-sol\nopencode/deepseek-v4.1-flash-free\n"; exit 0; fi
exit 1
`
	if err := os.WriteFile(ocBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cat := hostSDKCatalog{agents: agent.NewStore(t.TempDir()), opencode: ocBin}
	if !cat.Available(store.SDKOpenCode) {
		t.Fatal("expected OpenCode available when binary is set")
	}
	list := cat.List(context.Background())
	if len(list) != 4 {
		t.Fatalf("expected 4 SDK entries, got %d: %+v", len(list), list)
	}
	oc := list[2]
	if oc.ID != store.SDKOpenCode || oc.Name != "OpenCode" || !oc.Available || oc.Version != "opencode v2.2.5" {
		t.Fatalf("unexpected OpenCode SDKInfo: %+v", oc)
	}
	if len(oc.Models) != 2 || oc.Models[0].Value != "opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("unexpected OpenCode models: %+v", oc)
	}

	empty := hostSDKCatalog{}
	if empty.Available(store.SDKOpenCode) {
		t.Fatal("expected OpenCode unavailable when binary is empty")
	}
}

func TestHostSDKCatalogCodex(t *testing.T) {
	if _, err := harness.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	dir := t.TempDir()
	cxBin := filepath.Join(dir, "fake-codex-acp")
	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo "@agentclientprotocol/codex-acp 2.18.0"; exit 0; fi
exit 1
`
	if err := os.WriteFile(cxBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	codexHome := t.TempDir()
	cache := `{"models":[{"slug":"gpt-6-astra","display_name":"GPT-6-Astra","visibility":"list","supported_reasoning_levels":[{"effort":"high"},{"effort":"ultra"}]}]}`
	if err := os.WriteFile(filepath.Join(codexHome, "models_cache.json"), []byte(cache), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", codexHome)

	cat := hostSDKCatalog{agents: agent.NewStore(t.TempDir()), codexAcp: cxBin}
	if !cat.Available(store.SDKCodex) {
		t.Fatal("expected Codex available when binary is set")
	}
	list := cat.List(context.Background())
	if len(list) != 4 {
		t.Fatalf("expected 4 SDK entries, got %d: %+v", len(list), list)
	}
	cx := list[3]
	if cx.ID != store.SDKCodex || cx.Name != "Codex" || !cx.Available || cx.Version != "@agentclientprotocol/codex-acp 2.18.0" {
		t.Fatalf("unexpected Codex SDKInfo: %+v", cx)
	}
	if len(cx.Models) != 1 || cx.Models[0].Value != "gpt-6-astra" || len(cx.Models[0].Efforts) != 2 {
		t.Fatalf("unexpected Codex models: %+v", cx.Models)
	}

	empty := hostSDKCatalog{}
	if empty.Available(store.SDKCodex) {
		t.Fatal("expected Codex unavailable when binary is empty")
	}
}
