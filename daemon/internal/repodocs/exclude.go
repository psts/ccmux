package repodocs

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const excludeEntry = ".ccmux/docs/"

// EnsureExcluded makes sure .ccmux/docs/ is listed in the repo's
// .git/info/exclude (resolved via git rev-parse --git-path info/exclude).
// It is idempotent, creates the info/ folder if needed, skips silently for
// non-git directories, and never touches .gitignore.
func EnsureExcluded(repoPath string) error {
	excludePath, ok, err := gitExcludePath(repoPath)
	if err != nil || !ok {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return err
	}
	existing, err := os.ReadFile(excludePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if hasExcludeLine(existing) {
		return nil
	}
	return appendExcludeLine(excludePath, existing)
}

func gitExcludePath(repoPath string) (string, bool, error) {
	cmd := exec.Command("git", "-C", repoPath, "rev-parse", "--git-path", "info/exclude")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && strings.Contains(string(exit.Stderr), "not a git repository") {
			return "", false, nil
		}
		if errors.As(err, &exit) {
			return "", false, fmt.Errorf("git rev-parse --git-path info/exclude: %w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", false, fmt.Errorf("git rev-parse --git-path info/exclude: %w", err)
	}
	p := strings.TrimSpace(string(out))
	if !filepath.IsAbs(p) {
		p = filepath.Join(repoPath, p)
	}
	return filepath.Clean(p), true, nil
}

func hasExcludeLine(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == excludeEntry || trimmed == strings.TrimSuffix(excludeEntry, "/") {
			return true
		}
	}
	return false
}

func appendExcludeLine(path string, existing []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	prefix := ""
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		prefix = "\n"
	}
	_, err = f.WriteString(prefix + excludeEntry + "\n")
	return err
}
