package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/walls"
)

// browserInstaller keeps the browser of walled builders installed
// (agent.InstallBrowser), always in the background: neither the daemon's
// start nor a session's waits for it. A session that starts before it is
// there has none, says so in its brief, and reads as changed once it is.
type browserInstaller struct {
	ctx     context.Context
	find    func() (runner.Browser, bool)
	install func(context.Context) error
	prune   func()
	now     func() time.Time

	mu      sync.Mutex
	running bool
	tried   time.Time
}

// browserRetry is how long a failed install stands before the next try. A
// session's start and the refresh passes both ask, so it is tried again by
// itself while a session that would have it runs.
const browserRetry = 30 * time.Minute

// newBrowserInstaller also clears what an install cut off by a restart left:
// here, before anything can start one.
func newBrowserInstaller(ctx context.Context, agents *agent.Store) *browserInstaller {
	agents.CleanBrowserInstalls()
	return &browserInstaller{
		ctx: ctx, now: time.Now, install: agents.InstallBrowser,
		find: func() (runner.Browser, bool) {
			b, ok := agents.Browser()
			return runner.Browser{Script: agent.BrowserLauncher(agents.Root), Install: b.Dir, Shell: b.Shell}, ok
		},
		prune: func() {
			inUse, err := specBrowsers(runnerStateDir())
			if err == nil {
				err = agents.PruneBrowsers(inUse)
			}
			if err != nil {
				log.Printf("sandbox browser: old versions were not removed: %v", err)
			}
		},
	}
}

// start is the daemon's start: a browser of this build's version is wanted
// where the sandbox is on, and versions nothing runs from go.
func (b *browserInstaller) start(settings func() (walls.Settings, error)) {
	if _, ok := b.find(); ok {
		b.prune()
		return
	}
	if set, err := settings(); err == nil && set.On {
		b.want()
	}
}

// want installs a missing browser ahead of the first session that would
// have it. Not on a scratch daemon: there nothing is fetched until a session
// asks (get).
func (b *browserInstaller) want() {
	if scratchRoot() == "" {
		b.get()
	}
}

// get is the installed browser (runner.Config.Browser). A missing one is
// sent for.
func (b *browserInstaller) get() (runner.Browser, bool) {
	found, ok := b.find()
	if !ok {
		b.kick()
	}
	return found, ok
}

// kick starts an install unless one runs, or the last try was a moment ago.
func (b *browserInstaller) kick() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.running || (!b.tried.IsZero() && b.now().Sub(b.tried) < browserRetry) {
		return
	}
	b.running, b.tried = true, b.now()
	go b.run()
}

func (b *browserInstaller) run() {
	err := b.install(b.ctx)
	if err != nil {
		log.Printf("sandbox browser: not installed, builders start without one (next try in %s at the earliest): %v", browserRetry, err)
	} else {
		b.prune()
	}
	b.mu.Lock()
	b.running = false
	b.mu.Unlock()
}

// specBrowsers is the browser folder every session's spec in state names, so
// a version a session still runs from is not removed under it. A spec that
// cannot be read is an error, not a session without a browser.
func specBrowsers(state string) ([]string, error) {
	entries, err := os.ReadDir(state)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // no session yet
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		// <id>.json is a spec; <id>.state.json and the like are not.
		id, isJSON := strings.CutSuffix(e.Name(), ".json")
		if !isJSON || strings.Contains(id, ".") {
			continue
		}
		sp, err := runner.ReadSpec(filepath.Join(state, e.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // ended meanwhile
		}
		if err != nil {
			return nil, err
		}
		if dir := sp.BrowserInstall(); dir != "" {
			out = append(out, dir)
		}
	}
	return out, nil
}
