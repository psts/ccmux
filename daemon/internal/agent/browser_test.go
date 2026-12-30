package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fakeBrowserTools puts an npm and a node on PATH that install a stand-in,
// or fail when the file "fail" is in the folder returned.
func fakeBrowserTools(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	npm := `#!/bin/sh
[ -e ` + bin + `/fail ] && { echo "registry down" >&2; exit 1; }
echo "$*" >> ` + bin + `/npm.log
mkdir -p node_modules/@playwright/mcp && : > node_modules/@playwright/mcp/cli.js
`
	node := `#!/bin/sh
echo "$*" >> ` + bin + `/node.log
d="$PLAYWRIGHT_BROWSERS_PATH/chromium_headless_shell-7"
mkdir -p "$d/linux64" && : > "$d/linux64/chrome-headless-shell" && : > "$d/INSTALLATION_COMPLETE"
`
	for name, body := range map[string]string{"npm": npm, "node": node} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return bin
}

func TestTheBrowsersPinIsExactAndTheLockAgrees(t *testing.T) {
	v, err := BrowserVersion()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+-[0-9a-f]{8}$`).MatchString(v) {
		t.Fatalf("version = %q, want an exact x.y.z and the pin's hash", v)
	}
	body, err := browserFiles.ReadFile("browser/package-lock.json")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Packages map[string]struct {
			Version   string `json:"version"`
			Integrity string `json:"integrity"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(body, &lock); err != nil {
		t.Fatal(err)
	}
	if got := lock.Packages["node_modules/"+browserPackage].Version; !strings.HasPrefix(v, got+"-") {
		t.Fatalf("the lock resolves %q, the pin is %q: regenerate browser/package-lock.json", got, v)
	}
	for name, p := range lock.Packages {
		if name != "" && p.Integrity == "" {
			t.Errorf("%s has no integrity hash in the lock", name)
		}
	}
}

func TestABrowserInstallRunsNoScriptsAndIsThereOnlyWhenWhole(t *testing.T) {
	bin := fakeBrowserTools(t)
	st := NewStore(t.TempDir())
	if _, ok := st.Browser(); ok {
		t.Fatal("nothing is installed yet")
	}
	if err := os.WriteFile(filepath.Join(bin, "fail"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.InstallBrowser(context.Background()); err == nil || !strings.Contains(err.Error(), "registry down") {
		t.Fatalf("a failed install says why: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(st.Root, BrowserDir)); len(left) != 0 {
		t.Fatalf("a failed install leaves nothing: %v", left)
	}
	os.Remove(filepath.Join(bin, "fail"))
	for range 2 { // the second finds it there
		if err := st.InstallBrowser(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	b, ok := st.Browser()
	if !ok || !strings.HasPrefix(b.Shell, b.Dir) {
		t.Fatalf("Browser() = %+v %v", b, ok)
	}
	npm, _ := os.ReadFile(filepath.Join(bin, "npm.log"))
	if strings.Count(string(npm), "\n") != 1 || !strings.Contains(string(npm), "ci --ignore-scripts") {
		t.Fatalf("npm ran %q, want one ci without scripts", npm)
	}
	node, _ := os.ReadFile(filepath.Join(bin, "node.log"))
	if !strings.Contains(string(node), "install-browser chromium-headless-shell") {
		t.Fatalf("node ran %q", node)
	}
	os.Remove(filepath.Join(b.Dir, "browsers", "chromium_headless_shell-7", "INSTALLATION_COMPLETE"))
	if _, ok := st.Browser(); ok {
		t.Fatal("a browser unpacked in part is not one")
	}
}

func TestOldBrowsersGoUnlessASessionRunsFromThem(t *testing.T) {
	fakeBrowserTools(t)
	st := NewStore(t.TempDir())
	base := filepath.Join(st.Root, BrowserDir)
	old, used, cut := filepath.Join(base, "0.0.1-aa"), filepath.Join(base, "0.0.2-bb"), filepath.Join(base, ".install-x")
	for _, d := range []string{old, used, cut} {
		os.MkdirAll(d, 0o755)
	}
	if err := st.PruneBrowsers(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("with the new one not installed, the old ones stay")
	}
	st.CleanBrowserInstalls()
	if err := st.InstallBrowser(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := st.PruneBrowsers([]string{used}); err != nil {
		t.Fatal(err)
	}
	cur, _ := st.Browser()
	for dir, want := range map[string]bool{old: false, used: true, cut: false, cur.Dir: true} {
		if _, err := os.Stat(dir); (err == nil) != want {
			t.Errorf("%s kept = %v, want %v", dir, err == nil, want)
		}
	}
}
