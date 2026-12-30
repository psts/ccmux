package agent

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/harness"
)

// The browser a walled builder runs inside its own sandbox
// (docs/sandbox.md): @playwright/mcp, pinned with its lock here, and the
// headless shell of the revision that version names. Each pin is a folder of
// its own under BrowserDir, package and browser both, so a session that runs
// from one is not touched when the next is installed:
//
//	<root>/.ccmux/browser/<version>-<hash of the pin>/node_modules
//	<root>/.ccmux/browser/<version>-<hash of the pin>/browsers
//
// ~/.cache/ms-playwright is not used: other tools prune it.

//go:embed browser/package.json browser/package-lock.json
var browserFiles embed.FS

// BrowserDir holds the installs under the agents root.
const BrowserDir = ".ccmux/browser"

// browserLauncher is the srt wrapper's file that starts the browser's MCP
// server (srtwrap/browser.mjs).
const browserLauncher = "browser.mjs"

const browserPackage = "@playwright/mcp"

// browserInstallTimeout bounds one install: about 120 MB to fetch.
const browserInstallTimeout = 15 * time.Minute

// Browser is one installed browser: its folder and the program in it.
type Browser struct {
	Dir   string
	Shell string
}

// BrowserLauncher is the launcher's path under root. EnsureSrtWrap writes it.
func BrowserLauncher(root string) string {
	return filepath.Join(root, SrtWrapDir, browserLauncher)
}

// BrowserVersion names the pin of this build: the package's version and a
// hash of the manifest and the lock, so a changed lock is a new install too.
func BrowserVersion() (string, error) {
	manifest, err := browserFiles.ReadFile("browser/package.json")
	if err != nil {
		return "", err
	}
	lock, err := browserFiles.ReadFile("browser/package-lock.json")
	if err != nil {
		return "", err
	}
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(manifest, &pkg); err != nil {
		return "", err
	}
	v := pkg.Dependencies[browserPackage]
	if v == "" {
		return "", errors.New("browser/package.json pins no " + browserPackage)
	}
	sum := sha256.Sum256(append(manifest, lock...))
	return v + "-" + hex.EncodeToString(sum[:4]), nil
}

func (s *Store) browserDir(version string) string {
	return filepath.Join(s.Root, BrowserDir, version)
}

// Browser is the installed browser of this build's pin; false when it is not
// installed. It only reads.
func (s *Store) Browser() (Browser, bool) {
	version, err := BrowserVersion()
	if err != nil {
		return Browser{}, false
	}
	return browserIn(s.browserDir(version))
}

// browserIn finds the headless shell in an install. Playwright marks a
// browser it has unpacked whole with INSTALLATION_COMPLETE; the program's
// own name differs by platform.
func browserIn(dir string) (Browser, bool) {
	done, _ := filepath.Glob(filepath.Join(dir, "browsers", "chromium_headless_shell-*", "INSTALLATION_COMPLETE"))
	if len(done) != 1 {
		return Browser{}, false
	}
	for _, name := range []string{"chrome-headless-shell", "headless_shell"} {
		if shells, _ := filepath.Glob(filepath.Join(filepath.Dir(done[0]), "*", name)); len(shells) == 1 {
			return Browser{Dir: dir, Shell: shells[0]}, true
		}
	}
	return Browser{}, false
}

// InstallBrowser installs this build's pin, unless it is there. It works in
// a temporary folder and renames it into place, so a half install is never
// taken for one, and it takes no lock a session's start waits on: call it in
// the background.
func (s *Store) InstallBrowser(ctx context.Context) error {
	if _, ok := s.Browser(); ok {
		return nil
	}
	version, err := BrowserVersion()
	if err != nil {
		return err
	}
	tmp, err := s.stageBrowser()
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp) // gone once renamed; a failed one goes here
	ctx, cancel := context.WithTimeout(ctx, browserInstallTimeout)
	defer cancel()
	if err := fetchBrowser(ctx, tmp); err != nil {
		return err
	}
	if _, ok := browserIn(tmp); !ok {
		return errors.New("the install of " + browserPackage + " left no headless shell")
	}
	dir := s.browserDir(version)
	if err := os.RemoveAll(dir); err != nil { // what is there is not whole
		return err
	}
	return os.Rename(tmp, dir)
}

func (s *Store) stageBrowser() (string, error) {
	base := filepath.Join(s.Root, BrowserDir)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(base, ".install-")
	if err != nil {
		return "", err
	}
	if err := writeEmbeddedGroup(browserFiles, "browser", []string{"package.json", "package-lock.json"}, tmp); err != nil {
		os.RemoveAll(tmp)
		return "", err
	}
	return tmp, nil
}

// fetchBrowser runs the two steps of an install in dir: the package, with no
// install script of any package run, then the package's own fetch of the
// headless shell it was built for.
func fetchBrowser(ctx context.Context, dir string) error {
	node, err := harness.LookPath("node")
	if err != nil {
		return err
	}
	npm, err := harness.LookPath("npm")
	if err != nil {
		return err
	}
	cli := filepath.Join("node_modules", filepath.FromSlash(browserPackage), "cli.js")
	for _, argv := range [][]string{
		{npm, "ci", "--ignore-scripts", "--no-audit", "--no-fund", "--loglevel=error"},
		{node, cli, "install-browser", "chromium-headless-shell"},
	} {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = dir
		cmd.Env = browserInstallEnv(os.Environ(), node, dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%s %s: %w: %s", filepath.Base(argv[0]), argv[1], err, lastBytes(strings.TrimSpace(string(out)), 500))
		}
	}
	return nil
}

// browserInstallEnv is env with node's folder first on PATH (npm's own
// shebang needs it under systemd's bare PATH), the browser's folder, and no
// other setting of Playwright's.
func browserInstallEnv(env []string, node, dir string) []string {
	out := slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "PLAYWRIGHT_") })
	return append(out,
		"PATH="+filepath.Dir(node)+string(os.PathListSeparator)+os.Getenv("PATH"),
		"PLAYWRIGHT_BROWSERS_PATH="+filepath.Join(dir, "browsers"))
}

// lastBytes is the end of a text, where a failed command says why.
func lastBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + strings.ToValidUTF8(s[len(s)-n:], "")
}

// CleanBrowserInstalls removes what an install cut off by a daemon restart
// left. Only at start, before any install: one in progress looks the same.
func (s *Store) CleanBrowserInstalls() {
	left, _ := filepath.Glob(filepath.Join(s.Root, BrowserDir, ".install-*"))
	for _, dir := range left {
		_ = os.RemoveAll(dir)
	}
}

// PruneBrowsers deletes the installs of other pins, but for those a
// session still runs from (inUse, their folders). With this build's own pin
// not installed yet it deletes nothing.
func (s *Store) PruneBrowsers(inUse []string) error {
	cur, ok := s.Browser()
	if !ok {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(s.Root, BrowserDir))
	if err != nil {
		return err
	}
	for _, e := range entries {
		dir := filepath.Join(s.Root, BrowserDir, e.Name())
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || dir == cur.Dir || slices.Contains(inUse, dir) {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}
