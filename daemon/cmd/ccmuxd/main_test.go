package main

import (
	"os"
	"testing"

	"ccmux.dev/ccmuxd/internal/tmux/tmuxtest"
	"ccmux.dev/ccmuxd/internal/walls"
)

// TestMain gives this package's tests tmux servers of their own (tmuxtest):
// the loadout and runner wiring tests name theirs with fixed names, so a
// second test run on the host could kill them mid-test.
//
// It also answers the walls probe as the daemon does. The live sandbox test
// (TestSrtEndToEndSandbox) asks the host through walls.Prober, whose trial
// unit runs selfExecutable() with the probe verb, and here that is this test
// binary. Without this the trial ran the whole suite inside the unit: half a
// minute, at the edge of the probe's limit, and any failing test read as
// "this host cannot wall a unit".
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == walls.ProbeVerb {
		os.Exit(walls.RunProbe(os.Args[2:]))
	}
	freeServers := tmuxtest.PrivateServers()
	code := m.Run()
	freeServers()
	os.Exit(code)
}
