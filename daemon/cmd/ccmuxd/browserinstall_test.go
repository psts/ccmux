package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/runner"
)

func TestABrowserIsInstalledBesideTheSessionsNeverUnderThem(t *testing.T) {
	now := time.Unix(1000, 0)
	installs, release, done := make(chan struct{}, 9), make(chan error), make(chan struct{}, 9)
	installed := false
	b := &browserInstaller{
		ctx: context.Background(), now: func() time.Time { return now },
		find:    func() (runner.Browser, bool) { return runner.Browser{}, installed },
		install: func(context.Context) error { installs <- struct{}{}; err := <-release; return err },
		prune:   func() { done <- struct{}{} },
	}
	idle := func() {
		t.Helper()
		for range 200 {
			b.mu.Lock()
			running := b.running
			b.mu.Unlock()
			if !running {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("the install did not end")
	}
	for range 3 { // answers at once while the install hangs, and starts only one
		if _, ok := b.get(); ok {
			t.Fatal("there is no browser yet")
		}
	}
	<-installs
	release <- errors.New("no network")
	idle()
	b.get()
	if len(installs) != 0 {
		t.Fatal("a failed install is not tried again at once")
	}
	now = now.Add(browserRetry)
	b.get()
	<-installs
	installed = true
	release <- nil
	<-done // old versions go once the new one is there
	idle()
	if _, ok := b.get(); !ok || len(installs) != 0 {
		t.Fatal("an installed browser is given, and not installed again")
	}
}

func TestTheBrowsersInUseAreReadFromEverySpecOrNotAtAll(t *testing.T) {
	if got, err := specBrowsers(filepath.Join(t.TempDir(), "none")); err != nil || got != nil {
		t.Fatalf("a daemon with no session yet: %v %v", got, err)
	}
	state := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(state, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.json", `{"node":"n","script":"s","args":["--model","haiku","--browser","{\"install\":\"/b/1\"}"]}`)
	write("b.json", `{"node":"n","script":"s","args":[]}`)
	for _, other := range []string{"a.state.json", "a.sandbox.json", "a.loadout.json", "a.brief.md"} {
		write(other, "{") // not specs: whatever they hold is no answer
	}
	if got, err := specBrowsers(state); err != nil || !slices.Equal(got, []string{"/b/1"}) {
		t.Fatalf("in use = %v %v, want /b/1", got, err)
	}
	write("c.json", "{")
	if _, err := specBrowsers(state); err == nil {
		t.Fatal("a spec that cannot be read may name a browser: nothing is pruned on a guess")
	}
}
