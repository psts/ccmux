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
	if len(list) != 3 {
		t.Fatalf("expected 3 SDK entries, got %d: %+v", len(list), list)
	}
	oc := list[2]
	if oc.ID != store.SDKOpenCode || oc.Name != "OpenCode" || !oc.Available || oc.Version != "opencode v2.2.5" {
		t.Fatalf("unexpected OpenCode SDKInfo: %+v", oc)
	}
	if len(oc.Models) != 2 || oc.Models[0].Value != "opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("unexpected OpenCode models: %+v", oc.Models)
	}

	empty := hostSDKCatalog{}
	if empty.Available(store.SDKOpenCode) {
		t.Fatal("expected OpenCode unavailable when binary is empty")
	}
}
