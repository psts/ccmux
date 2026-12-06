package walls

import (
	"os"
	"path/filepath"
)

// Antigravity's own folders (~/.gemini) behind systemd walls.
//
// Like ClaudeHome (claude.go), ~/.gemini stays read-only so a walled session
// cannot alter global Antigravity settings, hooks, plugins, rules, skills, or
// OAuth credentials. Per-unit private folders cover what a turn writes at
// runtime (logs, cache, crashes, presence, annotations, brain), while
// conversations/ stays writable so sessions can persist and resume trajectories.

var agyPrivate = []string{
	"log", "cache", "crashes", "presence", "annotations", "brain", "implicit",
}

const agyData = "conversations"

func agyConfig(home string) []string {
	cli := filepath.Join(home, ".gemini", "antigravity-cli")
	cfg := filepath.Join(home, ".gemini", "config")
	out := []string{
		filepath.Join(home, ".gemini", "AGENTS.md"),
		filepath.Join(home, ".gemini", "GEMINI.md"),
		filepath.Join(cli, "settings.json"),
		filepath.Join(cli, "antigravity-oauth-token"),
	}
	for _, name := range []string{"config.json", "settings.json", "hooks.json", "mcp_config.json", "rules", "skills", "plugins", "agents", "AGENTS.md", "GEMINI.md"} {
		out = append(out, filepath.Join(cfg, name))
	}
	return out
}

// AntigravityHome walls ~/.gemini into the plan.
func (p *Plan) AntigravityHome(home string) {
	p.Sealed = append(p.Sealed, existing(agyConfig(home)...)...)
	cli := filepath.Join(home, ".gemini", "antigravity-cli")
	if _, err := os.Stat(cli); err != nil {
		return
	}
	p.Caches = append(p.Caches, existing(filepath.Join(cli, agyData))...)
	for _, name := range agyPrivate {
		p.Private = append(p.Private, existing(filepath.Join(cli, name))...)
	}
	p.Outside = append(p.Outside, existing(cli)...)
}

// MakeAntigravityFolders ensures the writable subdirectories an Antigravity
// turn needs exist before a walled start (the parent folder is read-only inside
// the unit).
func MakeAntigravityFolders(home string) error {
	cli := filepath.Join(home, ".gemini", "antigravity-cli")
	if _, err := os.Stat(cli); err != nil {
		return nil
	}
	for _, name := range append([]string{agyData}, agyPrivate...) {
		if err := os.MkdirAll(filepath.Join(cli, name), 0o700); err != nil {
			return err
		}
	}
	return nil
}
