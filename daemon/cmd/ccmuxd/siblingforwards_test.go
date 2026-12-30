package main

import (
	"path/filepath"
	"testing"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/store"
)

// The forwarder's host ports are in the daemon's own database: a daemon
// that starts again opens the same ones, before any session asks.
func TestSiblingForwardsSurviveADaemonRestart(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	resolve := func(string, int) devhost.Target { return devhost.Target{} }

	first := devhost.NewForwarder(resolve)
	restoreSiblingForwards(first, st)
	hostPort, err := first.Ensure("ws-back", 8008)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := loadSiblingForwards(st)
	if err != nil || saved[devhost.ForwardKey{WorkspaceID: "ws-back", Port: 8008}] != hostPort || len(saved) != 1 {
		t.Fatalf("saved = %v %v, want ws-back:8008 -> %d", saved, err, hostPort)
	}
	first.Close()

	second := devhost.NewForwarder(resolve)
	defer second.Close()
	restoreSiblingForwards(second, st)
	if got, ok := second.Lookup("ws-back", 8008); !ok || got != hostPort {
		t.Fatalf("after a restart Lookup = (%d, %v), want (%d, true)", got, ok, hostPort)
	}

	// A hostname removed: its choice leaves the database with its listener.
	second.Prune(map[devhost.ForwardKey]bool{})
	if saved, err := loadSiblingForwards(st); err != nil || len(saved) != 0 {
		t.Fatalf("after a prune the database holds %v %v", saved, err)
	}

	// Choices that cannot be read are an error to the reader, and the
	// forwarder still works, on new ports.
	if err := st.SetSetting(siblingForwardsKey, "{not json"); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSiblingForwards(st); err == nil {
		t.Fatal("an unreadable setting read as no choices")
	}
	third := devhost.NewForwarder(resolve)
	defer third.Close()
	restoreSiblingForwards(third, st)
	if _, err := third.Ensure("ws-back", 8008); err != nil {
		t.Fatalf("a forwarder with unreadable saved choices must still work: %v", err)
	}
}
