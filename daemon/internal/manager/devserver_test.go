package manager

import (
	"encoding/json"
	"testing"

	"ccmux.dev/ccmuxd/internal/listeners"
	"ccmux.dev/ccmuxd/internal/model"
)

// A repo's dev server unit has no pane, but the ports it holds are its
// repo's: they are filed there by the pane id the unit carries, so its
// hostnames route to them, and another repo that maps one reads it held.
func TestTheDevServerUnitsPortsAreItsRepos(t *testing.T) {
	m, st := devhostManager(t)
	givePanes(t, m, st, "w1", "pane-1")
	if _, err := m.SetHostnames("w1", []model.Hostname{{Name: "app", Port: 3000}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetHostnames("w2", []model.Hostname{{Name: "other", Port: 3000}}); err != nil {
		t.Fatal(err)
	}
	m.applyListeners([]listeners.Listener{
		{Port: 3000, Process: "node", PaneID: model.DevServerPane("w1")},
		{Port: 4000, Process: "node", PaneID: model.DevServerPane("gone-repo")},
		{Port: 5000, Process: "stray", PaneID: "dev-"},
	})
	ports, ok := m.DevPorts("w1")
	if !ok || len(ports.Listeners) != 1 || ports.Listeners[0] != (model.Listener{Port: 3000, Process: "node", PaneID: "dev-w1"}) {
		t.Fatalf("w1's listeners = %+v", ports.Listeners)
	}
	if ports.Hostnames[0].HeldBy != "" || ports.Hostnames[0].RoutePort() != 3000 {
		t.Errorf("w1's own hostname = %+v", ports.Hostnames[0])
	}
	other, _ := m.DevPorts("w2")
	if len(other.Listeners) != 0 || other.Hostnames[0].HeldBy == "" {
		t.Errorf("w2 = %+v: the port w1's dev server holds must read held there", other)
	}
	if _, ok := m.DevPorts("nope"); ok {
		t.Error("an unknown repo has ports")
	}
}

func TestSetDevServerStampsAndBroadcastsOnlyAChange(t *testing.T) {
	m, _ := devhostManager(t)
	id, events := m.SubscribeEvents()
	defer m.UnsubscribeEvents(id)
	count := func() int {
		n := 0
		for {
			select {
			case <-events:
				n++
			default:
				return n
			}
		}
	}
	running := json.RawMessage(`{"state":"running","ports":[3000]}`)
	m.SetDevServer("w1", running)
	m.SetDevServer("w1", running)
	m.SetDevServer("nope", running)
	if n := count(); n != 1 {
		t.Errorf("%d events for one change", n)
	}
	if got := string(m.Workspace("w1").DevServer); got != string(running) {
		t.Errorf("stamp = %s", got)
	}
	if m.Workspace("w2").DevServer != nil {
		t.Error("another repo was stamped")
	}
	m.SetDevServer("w1", nil)
	if n := count(); n != 1 || m.Workspace("w1").DevServer != nil {
		t.Errorf("clearing: %d events, stamp %s", n, m.Workspace("w1").DevServer)
	}
}

// A hostname is never routed through a sandbox that carries its port out
// to the host: behind that socket the port answers whoever serves it.
func TestSocketsForLeavesOutASandboxThatBridgesThePort(t *testing.T) {
	m, _ := devhostManager(t)
	all := []string{"/run/s/a.d/dev-mux.sock", "/run/s/b.d/dev-mux.sock"}
	if got := m.socketsFor(3000, all); len(got) != 2 {
		t.Errorf("with no hook = %v", got)
	}
	m.DevMuxBridges = func(socket string, port int) bool { return socket == all[0] && port == 3000 }
	if got := m.socketsFor(3000, all); len(got) != 1 || got[0] != all[1] {
		t.Errorf("port 3000 = %v", got)
	}
	if got := m.socketsFor(8000, all); len(got) != 2 {
		t.Errorf("port 8000 = %v", got)
	}
}

// A repo that is removed tells the dev servers, so its unit is stopped and
// its files go. A repo that stays tells nothing.
func TestARemovedRepoTellsTheDevServers(t *testing.T) {
	m, _ := devhostManager(t)
	var gone []string
	m.DevServerGone = func(id string) { gone = append(gone, id) }
	if _, err := m.ArchiveWorkspace("w2"); err != nil {
		t.Fatal(err)
	}
	if len(gone) != 0 {
		t.Fatalf("archiving a repo that has no live tmux session told the dev servers: %v", gone)
	}
	if err := m.KillWorkspace("w1"); err != nil {
		t.Fatal(err)
	}
	if len(gone) != 1 || gone[0] != "w1" {
		t.Errorf("gone = %v, want w1 alone", gone)
	}
}
