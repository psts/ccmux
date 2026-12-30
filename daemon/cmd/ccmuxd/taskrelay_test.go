package main

import (
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"ccmux.dev/ccmuxd/internal/devhost"
)

func unusedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// A walled builder's ports get a listener, an open builder's and an old tmux
// worker's get none, and a pass that cannot tell changes nothing.
func TestTaskRelayListensForWalledBuildersOnly(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "dev-mux.sock")
	walled, open, tmuxWorker := unusedPort(t), unusedPort(t), unusedPort(t)
	var devMuxErr error
	relay := devhost.NewRelay()
	defer relay.Close()
	tr := &taskRelay{
		relay: relay,
		session: func(pane string) (string, bool) {
			if pane == "pane-tmux" {
				return "", false
			}
			return "sess-" + pane, true
		},
		devMux: func(id string) (string, bool, error) {
			if id == "sess-pane-unknown" {
				return "", false, devMuxErr
			}
			return sock, id == "sess-pane-walled", nil
		},
	}
	servers := map[int]string{walled: "pane-walled", open: "pane-open", tmuxWorker: "pane-tmux"}
	tr.set(servers)
	if !slices.Equal(relay.Ports(), []int{walled}) {
		t.Fatalf("listeners = %v, want only the walled builder's %d", relay.Ports(), walled)
	}
	// The open builder's own server can still take its port.
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(open)))
	if err != nil {
		t.Fatalf("an open builder's port is held by the daemon: %v", err)
	}
	ln.Close()

	// A pass that cannot tell whether one builder is walled changes nothing:
	// the walled builder's listener stays though this pass does not name it.
	devMuxErr = errors.New("permission denied")
	tr.set(map[int]string{open: "pane-unknown"})
	if !slices.Equal(relay.Ports(), []int{walled}) {
		t.Fatalf("a pass that could not read its inputs changed the listeners: %v", relay.Ports())
	}

	// The part closes: its listener goes.
	tr.set(map[int]string{open: "pane-open"})
	if len(relay.Ports()) != 0 {
		t.Fatalf("a closed part's listener stayed: %v", relay.Ports())
	}
}
