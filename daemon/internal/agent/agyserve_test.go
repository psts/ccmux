package agent

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/harness"
)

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
