package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/harness"
)

func TestSrtPinIsAnExactVersionAndTheLockAgrees(t *testing.T) {
	v, err := pinnedSrtVersion()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(v) {
		t.Fatalf("srtwrap/package.json pins %q; it must be an exact x.y.z", v)
	}
	if got := installedSrtVersion(t.TempDir()); got != "" {
		t.Fatalf("no node_modules reads as %q, want empty", got)
	}
	body, err := srtWrapFiles.ReadFile("srtwrap/package-lock.json")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Packages map[string]struct {
			Version      string            `json:"version"`
			Dependencies map[string]string `json:"dependencies"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(body, &lock); err != nil {
		t.Fatal(err)
	}
	if got := lock.Packages[""].Dependencies[srtPackage]; got != v {
		t.Errorf("the lock's root wants %q, package.json pins %q: regenerate package-lock.json", got, v)
	}
	if got := lock.Packages["node_modules/"+srtPackage].Version; got != v {
		t.Errorf("the lock resolves %q, package.json pins %q: regenerate package-lock.json", got, v)
	}
}

func TestSrtWrapEmbedAndShippedListsAgree(t *testing.T) {
	entries, err := srtWrapFiles.ReadDir("srtwrap")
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
	shipped := slices.Clone(srtWrapShipped)
	slices.Sort(shipped)
	if !slices.Equal(embedded, shipped) {
		t.Errorf("embedded %v, shipped %v", embedded, shipped)
	}
	if !slices.Contains(srtWrapShipped, "package-lock.json") {
		t.Error("package-lock.json must ship with srtwrap")
	}
}

func TestSrtWrapShipsEveryImportedModule(t *testing.T) {
	shipped := map[string]bool{}
	for _, name := range srtWrapShipped {
		shipped[name] = true
	}
	localImport := regexp.MustCompile(`from "\./([^"/]+\.mjs)"`)
	for _, name := range srtWrapShipped {
		if strings.HasSuffix(name, ".test.mjs") {
			t.Errorf("%s is a test file and must not ship", name)
		}
		if !strings.HasSuffix(name, ".mjs") {
			continue
		}
		src, err := srtWrapFiles.ReadFile("srtwrap/" + name)
		if err != nil {
			t.Fatalf("%s is shipped but not embedded: %v", name, err)
		}
		for _, m := range localImport.FindAllStringSubmatch(string(src), -1) {
			if !shipped[m[1]] {
				t.Errorf("%s imports ./%s, which is not in srtWrapShipped", name, m[1])
			}
		}
	}
}

func TestSrtWrapCodeHash(t *testing.T) {
	a, b := SrtWrapCodeHash(), SrtWrapCodeHash()
	if a == "" || a != b || len(a) != 16 {
		t.Fatalf("SrtWrapCodeHash() = %q, again %q", a, b)
	}
}

func TestInstallSrtWrapDepsPutsNodeOnNpmsPath(t *testing.T) {
	want, err := pinnedSrtVersion()
	if err != nil {
		t.Fatal(err)
	}
	nodeDir, npmDir, dir := t.TempDir(), t.TempDir(), t.TempDir()
	node := filepath.Join(nodeDir, "node")
	os.WriteFile(node, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	fakeNpm := `#!/bin/sh
command -v node >/dev/null 2>&1 || { echo "/usr/bin/env: 'node': No such file or directory" >&2; exit 127; }
/bin/mkdir -p node_modules/` + srtPackage + ` && printf '{"version":"` + want + `"}' > node_modules/` + srtPackage + `/package.json
`
	os.WriteFile(filepath.Join(npmDir, "npm"), []byte(fakeNpm), 0o755)
	t.Setenv("PATH", npmDir)
	if err := installSrtWrapDeps(dir, node); err != nil {
		t.Fatalf("npm must run with node's folder on its PATH: %v", err)
	}
	os.WriteFile(filepath.Join(npmDir, "npm"), []byte("#!/bin/sh\nexit 9\n"), 0o755)
	if err := installSrtWrapDeps(dir, node); err != nil {
		t.Fatalf("a matching install must skip npm: %v", err)
	}
}

func TestEnsureSrtWrapWritesFilesAndSkipsAnInstalledPackage(t *testing.T) {
	if _, err := harness.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	want, err := pinnedSrtVersion()
	if err != nil {
		t.Fatal(err)
	}
	st := NewStore(t.TempDir())
	marker := filepath.Join(st.Root, SrtWrapDir, "node_modules", srtPackage, "package.json")
	os.MkdirAll(filepath.Dir(marker), 0o755)
	os.WriteFile(marker, []byte(`{"version":"`+want+`"}`), 0o644)

	script, node, err := st.EnsureSrtWrap()
	if err != nil {
		t.Fatal(err)
	}
	if script != SrtWrapScript(st.Root) || node == "" {
		t.Errorf("script %q node %q", script, node)
	}
	for _, name := range srtWrapShipped {
		info, err := os.Stat(filepath.Join(st.Root, SrtWrapDir, name))
		if err != nil {
			t.Errorf("%s not written: %v", name, err)
			continue
		}
		if strings.HasSuffix(name, ".sh") && info.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s must be executable, got mode %o", name, info.Mode().Perm())
		}
	}
	// Overwrite shipped files with stale contents; EnsureSrtWrap must refresh them
	// while leaving node_modules untouched.
	notes := filepath.Join(st.Root, SrtWrapDir, "node_modules", ".package-lock.json")
	os.WriteFile(notes, []byte("{}"), 0o644)
	for _, name := range srtWrapShipped {
		os.WriteFile(filepath.Join(st.Root, SrtWrapDir, name), []byte("// stale\n"), 0o644)
	}
	if _, _, err := st.EnsureSrtWrap(); err != nil {
		t.Fatalf("over stale files: %v", err)
	}
	for _, name := range srtWrapShipped {
		wantBody, _ := srtWrapFiles.ReadFile("srtwrap/" + name)
		gotBody, _ := os.ReadFile(filepath.Join(st.Root, SrtWrapDir, name))
		if string(gotBody) != string(wantBody) {
			t.Errorf("%s was not refreshed from embedded copy", name)
		}
	}
	if got, _ := os.ReadFile(notes); string(got) != "{}" {
		t.Error("node_modules files must not be touched")
	}
	for _, name := range []string{"config.test.mjs", "bridge.test.mjs", "devmux.test.mjs", "github.test.mjs", "violations.test.mjs", "control.test.mjs", "selfcheck.test.mjs"} {
		if _, err := os.Stat(filepath.Join(st.Root, SrtWrapDir, name)); err == nil {
			t.Errorf("%s is a test and must not ship", name)
		}
	}
}
