package runner

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// The browser of a task builder or a helper behind the middle level's walls
// (docs/sandbox.md, "A browser inside the sandbox"). Such a session must
// never reach chrome-pool, so it gets a browser in its own sandbox, as its
// MCP server ccmux-browser. One look at what is installed, at each start,
// settles the server, what the session's brief says of it and its runs mark,
// so the three cannot disagree.

// Browser is an installed browser and how to start it: absolute paths, as
// the runners' --browser flag takes them (claudeserve/browsertools.mjs).
type Browser struct {
	Script  string `json:"script"`  // the launcher
	Install string `json:"install"` // the package's folder, one per pinned version
	Shell   string `json:"shell"`   // the browser
	Dir     string `json:"dir"`     // the session's own folder for it
}

// browserFlag names the browser on a session's start line.
const browserFlag = "--browser"

// getsBrowser says whether a session started from sp has a browser of its
// own: one that runs at the middle level. A Strict one gets none, and a
// repo's own sessions keep chrome-pool.
func getsBrowser(sp Spec) bool {
	return sp.Srt != nil && sp.SandboxMode == string(walls.RepoModeBuilder)
}

// addBrowser gives a session that is to have one its browser. One that is
// not installed fails nothing: the session starts without, and its brief
// says so.
func (c Config) addBrowser(sp *Spec, sess store.RunnerSession, paths Paths) error {
	if c.Browser == nil || !getsBrowser(*sp) {
		return nil
	}
	b, ok := c.Browser()
	if sp.Brief != "" && c.BrowserBrief != nil {
		sp.Brief += "\n\n" + c.BrowserBrief(ok)
	}
	if !ok {
		return nil
	}
	b.Dir = filepath.Join(paths.OwnDir(sess.ID), "browser")
	flag, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("session runner: its browser: %w", err)
	}
	sp.Args = append(sp.Args, browserFlag, string(flag))
	sp.Runs = withBrowserMark(sp.Runs, b)
	return nil
}

// withBrowserMark adds the browser's version to a runs mark: its folder is
// one per version.
func withBrowserMark(mark string, b Browser) string {
	return mark + " browser=" + filepath.Base(b.Install)
}

// browserMarkNow is mark as a start of sp's session now would have it. While
// this build's browser is not installed (yet) it is the one the session has:
// a restart then would only take a working browser away.
func (c Config) browserMarkNow(mark string, sp Spec) string {
	if c.Browser == nil || !getsBrowser(sp) {
		return mark
	}
	b, ok := c.Browser()
	if !ok {
		b.Install = sp.BrowserInstall()
	}
	if b.Install == "" {
		return mark
	}
	return withBrowserMark(mark, b)
}

// BrowserInstall is the folder of the browser a spec's session runs from, ""
// for none: that one is not to be pruned.
func (sp Spec) BrowserInstall() string {
	for i := 0; i+1 < len(sp.Args); i += 2 {
		if sp.Args[i] != browserFlag {
			continue
		}
		var b Browser
		if json.Unmarshal([]byte(sp.Args[i+1]), &b) == nil {
			return b.Install
		}
	}
	return ""
}
