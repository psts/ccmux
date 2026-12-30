package agent

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"ccmux.dev/ccmuxd/internal/harness"
)

// The bundled sandbox-runtime (srt) wrapper: a Node ESM launcher that runs any
// harness command inside a single OS-level filesystem, secret, and private-network
// sandbox. Embedded here, written under the agents root on demand, and its
// pinned @anthropic-ai/sandbox-runtime dependency installed once per version.

//go:embed srtwrap/wrap.mjs srtwrap/config.mjs srtwrap/bridge.mjs srtwrap/devmux.mjs srtwrap/github.mjs srtwrap/claude.mjs srtwrap/git-askpass.sh srtwrap/violations.mjs srtwrap/control.mjs srtwrap/selfcheck.mjs srtwrap/browser.mjs srtwrap/browserconfig.mjs srtwrap/package.json srtwrap/package-lock.json
var srtWrapFiles embed.FS

// srtWrapShipped is every file EnsureSrtWrap writes: the wrapper modules, its
// manifest, and the lockfile pinning @anthropic-ai/sandbox-runtime (never tests).
var srtWrapShipped = []string{
	srtWrapFile,
	"config.mjs",
	"bridge.mjs",
	"devmux.mjs",
	"github.mjs",
	"claude.mjs",
	"git-askpass.sh",
	"violations.mjs",
	"control.mjs",
	"selfcheck.mjs",
	browserLauncher,
	"browserconfig.mjs",
	"package.json",
	"package-lock.json",
}

// SrtWrapDir is where the store installs the sandbox wrapper under Root.
const SrtWrapDir = ".ccmux/srt-wrap"

// srtWrapFile is the wrapper's CLI entry point inside SrtWrapDir.
const srtWrapFile = "wrap.mjs"

const srtPackage = "@anthropic-ai/sandbox-runtime"

// SrtWrapScript is the sandbox wrapper's entry point under root.
func SrtWrapScript(root string) string {
	return filepath.Join(root, SrtWrapDir, srtWrapFile)
}

var srtInstallMu sync.Mutex

// EnsureSrtWrap writes the embedded srt wrapper under the agents root and
// installs its pinned dependency when absent or mismatched. Serialized under
// its own mutex so concurrent session starts never race in the same folder.
func (s *Store) EnsureSrtWrap() (script, node string, err error) {
	srtInstallMu.Lock()
	defer srtInstallMu.Unlock()
	dir := filepath.Join(s.Root, SrtWrapDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	for _, name := range srtWrapShipped {
		body, err := srtWrapFiles.ReadFile("srtwrap/" + name)
		if err != nil {
			return "", "", err
		}
		dest := filepath.Join(dir, name)
		if _, err := writeIfChanged(dest, body); err != nil {
			return "", "", err
		}
		if strings.HasSuffix(name, ".sh") {
			if err := os.Chmod(dest, 0o755); err != nil {
				return "", "", err
			}
		}
	}
	node, err = harness.LookPath("node")
	if err != nil {
		return "", "", fmt.Errorf("the srt sandbox wrapper needs node (Node.js 18+) on this host: %w", err)
	}
	if err := installSrtWrapDeps(dir, node); err != nil {
		return "", "", err
	}
	return SrtWrapScript(s.Root), node, nil
}

// installSrtWrapDeps runs npm ci in dir unless the installed sandbox-runtime
// already matches the pinned version. Prefixes node's directory onto PATH so
// npm's `#!/usr/bin/env node` shebang resolves under systemd's bare PATH.
func installSrtWrapDeps(dir, node string) error {
	want, err := pinnedSrtVersion()
	if err != nil {
		return err
	}
	if got := installedSrtVersion(dir); got == want {
		return nil
	}
	npm, err := harness.LookPath("npm")
	if err != nil {
		return fmt.Errorf("the srt sandbox wrapper needs npm on this host to install its dependency: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), installTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, npm, "ci", "--no-audit", "--no-fund", "--loglevel=error")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(node)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("npm ci for the srt sandbox wrapper in %s: %w: %s", dir, err, strings.TrimSpace(string(out)))
	}
	if got := installedSrtVersion(dir); got != want {
		return fmt.Errorf("npm ci for the srt sandbox wrapper left %s %q, wanted %q", srtPackage, got, want)
	}
	return nil
}

func pinnedSrtVersion() (string, error) {
	body, err := srtWrapFiles.ReadFile("srtwrap/package.json")
	if err != nil {
		return "", err
	}
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(body, &pkg); err != nil {
		return "", err
	}
	v := pkg.Dependencies[srtPackage]
	if v == "" {
		return "", errors.New("srtwrap package.json pins no sandbox-runtime version")
	}
	return v, nil
}

func installedSrtVersion(dir string) string {
	body, err := os.ReadFile(filepath.Join(dir, "node_modules", srtPackage, "package.json"))
	if err != nil {
		return ""
	}
	var pkg struct {
		Version string `json:"version"`
	}
	_ = json.Unmarshal(body, &pkg)
	return pkg.Version
}
