package portdetect

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

const maxDevCommandBytes = 4096

var (
	makeDevTargetRe = regexp.MustCompile(`^dev[ \t]*:(?:[^=]|$)`)
	justDevRecipeRe = regexp.MustCompile(`^dev(?:[ \t]*:(?:[^=]|$)|[ \t]+.*:(?:[^=]|$))`)
	justDevAssignRe = regexp.MustCompile(`^dev[ \t]*:=`)
	safeShellWordRe = regexp.MustCompile(`^[A-Za-z0-9_./-]+$`)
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
// Returns ("", "") when nothing credible is found.
func DetectCommand(dir string) (command, source string) {
	if cmd := ccmuxDevCommand(dir); cmd != "" {
		return cmd, ".ccmux/dev-command"
	}
	if cmd := scriptCommand(dir); cmd != "" {
		return cmd, "package.json"
	}
	if cmd, src := taskfileDevCommand(dir); cmd != "" {
		return cmd, src
	}
	if cmd, src := subfolderScriptCommand(dir); cmd != "" {
		return cmd, src
	}
	for _, pattern := range []string{"docker-compose*.yml", "docker-compose*.yaml", "compose.yml", "compose.yaml"} {
		if matches, _ := filepath.Glob(filepath.Join(dir, pattern)); len(matches) > 0 {
			return "docker compose up", filepath.Base(matches[0])
		}
	}
	if cmd := procfileWeb(dir); cmd != "" {
		return cmd, "Procfile (verify — often the production command)"
	}
	return "", ""
}

// ccmuxDevCommand safely reads the first non-empty, non-comment command line
// from .ccmux/dev-command inside dir without following symlinks.
func ccmuxDevCommand(dir string) string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer root.Close()
	for _, rel := range []string{".ccmux", ".ccmux/dev-command"} {
		info, err := root.Lstat(rel)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return ""
		}
		if rel == ".ccmux/dev-command" && info.IsDir() {
			return ""
		}
	}
	f, err := root.Open(".ccmux/dev-command")
	if err != nil {
		return ""
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxDevCommandBytes))
	if err != nil {
		return ""
	}
	return firstCommandLine(string(raw))
}

func firstCommandLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if hasControlChar(line) {
			return ""
		}
		return line
	}
	return ""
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
		if fileHasLine(filepath.Join(dir, name), isMakefileDevLine) {
			return "make dev", "Makefile"
		}
	}
	for _, name := range []string{"justfile", "Justfile"} {
		if fileHasLine(filepath.Join(dir, name), isJustfileDevLine) {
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

func fileHasLine(path string, match func(string) bool) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	scanner := bufio.NewScanner(io.LimitReader(f, 256*1024))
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
	return "cd " + shellQuote(foundName) + " && " + foundCmd, foundName + "/package.json"
}

func shellQuote(s string) string {
	if safeShellWordRe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// packageScripts reads a package.json's scripts map; nil on any failure.
func packageScripts(dir string) map[string]string {
	raw, err := os.ReadFile(filepath.Join(dir, "package.json"))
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
	f, err := os.Open(filepath.Join(dir, "Procfile"))
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if cmd, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "web:"); ok {
			return strings.TrimSpace(cmd)
		}
	}
	return ""
}
