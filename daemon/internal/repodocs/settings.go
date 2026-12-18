// Package repodocs manages each repo workspace's shared Markdown docs shelf:
// either <repo>/.ccmux/docs/ (excluded via .git/info/exclude) or <repo>/docs/
// (tracked in git), toggled per repo in the daemon's settings table.
package repodocs

import (
	"fmt"
	"path/filepath"
)

// Settings is where per-repo git-tracking switches are kept: the daemon's
// settings table.
type Settings interface {
	GetSetting(key string) (string, error)
	SetSetting(key, value string) error
}

// Switches reads and writes the per-repo docs-in-git setting. Worktrees of
// one repo share a single setting through Key (todos.Keys.Of).
type Switches struct {
	Settings Settings
	Key      func(path string) (string, error)
}

const settingPrefix = "docs-in-git:"

// Dir is the docs folder for repoPath: <repo>/docs when tracked in git,
// <repo>/.ccmux/docs otherwise.
func Dir(repoPath string, tracked bool) string {
	return filepath.Join(repoPath, relDir(tracked))
}

func relDir(tracked bool) string {
	if tracked {
		return "docs"
	}
	return filepath.Join(".ccmux", "docs")
}

func (s *Switches) key(path string) (string, error) {
	if s.Key == nil {
		return filepath.Clean(path), nil
	}
	return s.Key(path)
}

// Tracked reports whether repoPath stores its shared docs in <repo>/docs/
// (tracked in git). Unset defaults to false (<repo>/.ccmux/docs/).
func (s *Switches) Tracked(repoPath string) (bool, error) {
	k, err := s.key(repoPath)
	if err != nil {
		return false, err
	}
	v, err := s.Settings.GetSetting(settingPrefix + k)
	if err != nil {
		return false, err
	}
	switch v {
	case "", "false", "0":
		return false, nil
	case "true", "1":
		return true, nil
	}
	return false, fmt.Errorf("invalid docs-in-git setting %q", v)
}

// SetTracked saves the per-repo git-tracking setting without moving or
// deleting any files on disk.
func (s *Switches) SetTracked(repoPath string, tracked bool) error {
	k, err := s.key(repoPath)
	if err != nil {
		return err
	}
	v := "false"
	if tracked {
		v = "true"
	}
	return s.Settings.SetSetting(settingPrefix+k, v)
}
