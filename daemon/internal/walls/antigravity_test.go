package walls

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAntigravityHomeSealsConfigAndPrivatizesRuntimeDirs(t *testing.T) {
	home := t.TempDir()
	cli := filepath.Join(home, ".gemini", "antigravity-cli")
	cfg := filepath.Join(home, ".gemini", "config")
	for _, d := range []string{cli, cfg, filepath.Join(cfg, "skills")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{filepath.Join(cli, "settings.json"), filepath.Join(cli, "antigravity-oauth-token"), filepath.Join(cfg, "hooks.json")} {
		if err := os.WriteFile(f, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := MakeAntigravityFolders(home); err != nil {
		t.Fatal(err)
	}
	var p Plan
	p.AntigravityHome(home)

	if !slices.Contains(p.Caches, filepath.Join(cli, "conversations")) {
		t.Errorf("conversations not opened: %v", p.Caches)
	}
	if !slices.Contains(p.Private, filepath.Join(cli, "log")) {
		t.Errorf("log not privatized: %v", p.Private)
	}
	if !slices.Contains(p.Sealed, filepath.Join(cli, "settings.json")) {
		t.Errorf("settings.json not sealed: %v", p.Sealed)
	}
	if !slices.Contains(p.Sealed, filepath.Join(cli, "antigravity-oauth-token")) {
		t.Errorf("oauth token not sealed: %v", p.Sealed)
	}
	if !slices.Contains(p.Sealed, filepath.Join(cfg, "hooks.json")) {
		t.Errorf("hooks.json not sealed: %v", p.Sealed)
	}
}
