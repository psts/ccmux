package portdetect

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"unicode"
)

const (
	maxDevCommandBytes = 4096
	maxScanFileBytes   = 256 * 1024
)

var (
	makeDevTargetRe = regexp.MustCompile(`^dev[ \t]*:(?:[^=]|$)`)
	justDevRecipeRe = regexp.MustCompile(`^dev(?:[ \t]*:(?:[^=]|$)|[ \t]+.*:(?:[^=]|$))`)
	justDevAssignRe = regexp.MustCompile(`^dev[ \t]*:=`)
	safeShellWordRe = regexp.MustCompile(`^[A-Za-z0-9_./][A-Za-z0-9_./-]*$`)
)

// DetectCommand guesses the command that starts a repo's dev server, for the
// workspace's ▶ button when no explicit devCommand is stored. Priority order:
//  1. .ccmux/dev-command (repo-owned one-line override)
//  2. Root package.json dev script (or CRA start script)
//  3. Root Makefile / justfile dev target
//  4. Single-app subfolder package.json (skipped if 2+ subfolders match)
//  5. Root docker-compose / compose file
//  6. Root Procfile web: entry
//
// Returns ("", "") when nothing credible is found or .ccmux/dev-command is invalid.
func DetectCommand(dir string) (command, source string) {
	cmd, src, err := DetectCommandStrict(dir)
	if err != nil {
		return "", ""
	}
	return cmd, src
}

// DetectCommandStrict behaves like DetectCommand but returns an error when
// .ccmux/dev-command exists and cannot be read or fails validation (symlink,
// non-regular file/FIFO, oversized, or control characters), so callers never
// silently fall through to a lower-priority command or guess "no command".
func DetectCommandStrict(dir string) (command, source string, err error) {
	cmd, err := ccmuxDevCommand(dir)
	if err != nil {
		return "", "", err
	}
	if cmd != "" {
		return cmd, ".ccmux/dev-command", nil
	}
	if cmd := scriptCommand(dir); cmd != "" {
		return cmd, "package.json", nil
	}
	if cmd, src := taskfileDevCommand(dir); cmd != "" {
		return cmd, src, nil
	}
	if cmd, src := subfolderScriptCommand(dir); cmd != "" {
		return cmd, src, nil
	}
	if cmd, src := composeDevCommand(dir); cmd != "" {
		return cmd, src, nil
	}
	if cmd := procfileWeb(dir); cmd != "" {
		return cmd, "Procfile (verify — often the production command)", nil
	}
	return "", "", nil
}

func composeDevCommand(dir string) (string, string) {
	for _, pattern := range []string{"docker-compose*.yml", "docker-compose*.yaml", "compose.yml", "compose.yaml"} {
		if matches, _ := filepath.Glob(filepath.Join(dir, pattern)); len(matches) > 0 {
			return "docker compose up", filepath.Base(matches[0])
		}
	}
	return "", ""
}

// openRegularInRoot opens a non-symlink regular file beneath dir using
// O_NONBLOCK so a FIFO or device node inside a session-writable repo can
// never deadlock the daemon. Returns (nil, os.ErrNotExist) when absent.
func openRegularInRoot(dir, rel string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	return f, nil
}

// ccmuxDevCommand safely reads the first non-empty, non-comment command line
// from .ccmux/dev-command inside dir without following symlinks or blocking on FIFOs.
func ccmuxDevCommand(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("opening repo root for .ccmux/dev-command: %w", err)
	}
	defer root.Close()
	if err := checkCcmuxDir(root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	f, err := openRegularInRoot(dir, ".ccmux/dev-command")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf(".ccmux/dev-command: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxDevCommandBytes+1))
	if err != nil {
		return "", fmt.Errorf("reading .ccmux/dev-command: %w", err)
	}
	if len(raw) > maxDevCommandBytes {
		return "", fmt.Errorf(".ccmux/dev-command exceeds %d bytes", maxDevCommandBytes)
	}
	return firstCommandLine(string(raw))
}

func checkCcmuxDir(root *os.Root) error {
	info, err := root.Lstat(".ccmux")
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New(".ccmux must be a real directory, not a symlink or file")
	}
	return nil
}

func firstCommandLine(text string) (string, error) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if hasControlChar(line) {
			return "", errors.New(".ccmux/dev-command contains a control character")
		}
		return line, nil
	}
	return "", nil
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// taskfileDevCommand checks root Makefiles and justfiles for a dev target/recipe.
func taskfileDevCommand(dir string) (string, string) {
	for _, name := range []string{"Makefile", "makefile", "GNUmakefile"} {
		if fileHasLine(dir, name, isMakefileDevLine) {
			return "make dev", "Makefile"
		}
	}
	for _, name := range []string{"justfile", "Justfile"} {
		if fileHasLine(dir, name, isJustfileDevLine) {
			return "just dev", "justfile"
		}
	}
	return "", ""
}

func isMakefileDevLine(line string) bool {
	return makeDevTargetRe.MatchString(line)
}

func isJustfileDevLine(line string) bool {
	return !justDevAssignRe.MatchString(line) && justDevRecipeRe.MatchString(line)
}

func fileHasLine(dir, name string, match func(string) bool) bool {
	f, err := openRegularInRoot(dir, name)
	if err != nil {
		return false
	}
	defer f.Close()
	scanner := bufio.NewScanner(io.LimitReader(f, maxScanFileBytes))
	for scanner.Scan() {
		if match(strings.TrimSuffix(scanner.Text(), "\r")) {
			return true
		}
	}
	return false
}

// subfolderScriptCommand detects a single-app subfolder package.json dev script.
// If two or more subdirectories define one, it returns ("", "") instead of guessing.
func subfolderScriptCommand(dir string) (string, string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", ""
	}
	var foundName, foundCmd string
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, ".") || name == "node_modules" {
			continue
		}
		if cmd := scriptCommand(filepath.Join(dir, name)); cmd != "" {
			if foundCmd != "" {
				return "", ""
			}
			foundName, foundCmd = name, cmd
		}
	}
	if foundCmd == "" {
		return "", ""
	}
	return "cd -- " + shellQuote(foundName) + " && " + foundCmd, foundName + "/package.json"
}

func shellQuote(s string) string {
	if safeShellWordRe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// packageScripts reads a package.json's scripts map; nil on any failure.
func packageScripts(dir string) map[string]string {
	f, err := openRegularInRoot(dir, "package.json")
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxScanFileBytes))
	if err != nil {
		return nil
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(raw, &pkg) != nil {
		return nil
	}
	return pkg.Scripts
}

// scriptCommand maps a package.json to its runner invocation: a "dev" script
// via the lockfile-detected package manager, or "start" when it's the CRA-style
// dev server. "" when the manifest has no dev entrypoint.
func scriptCommand(dir string) string {
	scripts := packageScripts(dir)
	if scripts == nil {
		return ""
	}
	runner := packageRunner(dir)
	if scripts["dev"] != "" {
		if runner == "npm" {
			return "npm run dev"
		}
		return runner + " dev"
	}
	if strings.Contains(scripts["start"], "react-scripts start") {
		return runner + " start"
	}
	return ""
}

// packageRunner picks the package manager from the lockfile present.
func packageRunner(dir string) string {
	for lock, runner := range map[string]string{
		"pnpm-lock.yaml": "pnpm",
		"yarn.lock":      "yarn",
		"bun.lock":       "bun",
		"bun.lockb":      "bun",
	} {
		if _, err := os.Stat(filepath.Join(dir, lock)); err == nil {
			return runner
		}
	}
	return "npm"
}

// procfileWeb returns the Procfile's web entry, the weakest signal — heroku
// Procfiles usually hold the production command.
func procfileWeb(dir string) string {
	f, err := openRegularInRoot(dir, "Procfile")
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(io.LimitReader(f, maxScanFileBytes))
	for scanner.Scan() {
		if cmd, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "web:"); ok {
			return strings.TrimSpace(cmd)
		}
	}
	return ""
}
