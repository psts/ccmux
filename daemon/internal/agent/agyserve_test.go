package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/harness"
)

func TestAgyLoggedIn(t *testing.T) {
	dir := t.TempDir()
	mk := func(name, script string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	okBin := mk("agy-ok", "exit 0")
	noBin := mk("agy-no", "echo 'Not signed in.' >&2; exit 1")
	oldBin := mk("agy-old", "echo 'unknown command \"login\"' >&2; exit 1")
	ctx := context.Background()
	if !AgyLoggedIn(ctx, okBin) {
		t.Error("expected AgyLoggedIn=true on exit 0")
	}
	if AgyLoggedIn(ctx, noBin) {
		t.Error("expected AgyLoggedIn=false when signed out")
	}
	// A check that could not be made is no answer, and is not kept as one.
	if brokenBin := mk("agy-broken", "kill -9 $$"); !AgyLoggedIn(ctx, brokenBin) {
		t.Error("a killed check read as signed out")
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if !AgyLoggedIn(gone, mk("agy-ok2", "exit 0")) {
		t.Error("a caller that went away read as signed out")
	}
	if !AgyLoggedIn(ctx, oldBin) {
		t.Error("expected AgyLoggedIn=true fallback for older agy without login --status")
	}
}

func TestAgyServeEmbedAndShippedListsAgree(t *testing.T) {
	entries, err := agyServeFiles.ReadDir("agyserve")
	if err != nil {
		t.Fatal(err)
	}
	var embedded []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".test.mjs") {
			embedded = append(embedded, e.Name())
		}
	}
	slices.Sort(embedded)
	shipped := slices.Clone(agyServeShipped)
	slices.Sort(shipped)
	if !slices.Equal(embedded, shipped) {
		t.Errorf("embedded %v, shipped %v", embedded, shipped)
	}
	if AgyServeCodeHash() == "" {
		t.Error("AgyServeCodeHash() is empty")
	}
}

func TestEnsureAgyServeExtractsRunnableSidecar(t *testing.T) {
	if _, err := harness.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	st := NewStore(t.TempDir())
	script, node, err := st.EnsureAgyServe()
	if err != nil {
		t.Fatal(err)
	}
	// Running with no verb loads every imported module and reaches main()'s usage error.
	out, err := exec.Command(node, script).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "usage: serve.mjs") {
		t.Fatalf("extracted sidecar did not reach usage: err=%v out=%s", err, out)
	}
}
