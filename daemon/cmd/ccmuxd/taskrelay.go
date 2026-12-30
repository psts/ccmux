package main

import (
	"context"
	"log"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/runner"
)

// taskRelay keeps the daemon's loopback listeners (devhost.Relay) true to
// the task builders that run walled: for each of their test-server ports,
// 127.0.0.1:<port> on this host leads into the builder's sandbox. The task
// runner says whose server each port is at every pass (set); a daemon that
// just started is put right by its first pass.
type taskRelay struct {
	relay *devhost.Relay
	// session is the session behind a builder's pane; false for a pane that
	// is no session's (a tmux worker from before, which runs open).
	session func(paneID string) (sessionID string, ok bool)
	// devMux is a session's dev-mux.sock and whether it runs walled
	// (runner.Supervisor.DevMux). An error is "could not tell".
	devMux func(sessionID string) (socket string, walled bool, err error)
}

// set is api.Server.SetTaskServers: servers is port -> the pane of the
// builder whose server it is, for every open part. A walled builder's ports
// get a listener; an open builder's get none, since its own server needs
// the port. A pass in which one builder's walls cannot be told changes
// nothing: closing a listener on a guess would cut a server off, and
// opening one would take an open builder's port.
func (t *taskRelay) set(servers map[int]string) {
	want := make(map[int]string, len(servers))
	for port, pane := range servers {
		id, ok := t.session(pane)
		if !ok {
			continue
		}
		socket, walled, err := t.devMux(id)
		if err != nil {
			log.Printf("tasks: whether session %s runs walled was not read, its servers' relay is left as it is this pass: %v", id, err)
			return
		}
		if walled {
			want[port] = socket
		}
	}
	t.relay.Reconcile(want)
}

// newTaskRelay is the relay of this daemon's walled builders, closed with
// ctx.
func newTaskRelay(ctx context.Context, mgr *manager.Manager, sup *runner.Supervisor) *taskRelay {
	relay := devhost.NewRelay()
	go func() {
		<-ctx.Done()
		_ = relay.Close()
	}()
	return &taskRelay{
		relay: relay,
		session: func(paneID string) (string, bool) {
			info, ok := mgr.RunnerPane(paneID)
			return info.SessionID, ok && info.SessionID != ""
		},
		devMux: sup.DevMux,
	}
}
