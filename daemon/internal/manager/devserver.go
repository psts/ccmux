package manager

import (
	"bytes"
	"encoding/json"

	"ccmux.dev/ccmuxd/internal/model"
)

// A repo's dev server is a systemd unit of its own (internal/devserver),
// not a pane. The manager only carries its state on the workspace for the
// lists, and files the unit's ports under the repo (listeners.go), so
// hostnames route to them as they do to a pane's.

// SetDevServer stamps a repo's dev server state on its workspace (nil: its
// server is off) and tells the lenses when it changed. Runtime-only, like
// the hostnames' Listening.
func (m *Manager) SetDevServer(wsID string, state json.RawMessage) {
	m.mu.Lock()
	e := m.byID[wsID]
	if e == nil || bytes.Equal(e.ws.DevServer, state) {
		m.mu.Unlock()
		return
	}
	e.ws.DevServer = state
	m.mu.Unlock()
	m.events.publish(Event{Kind: "workspace-status", WorkspaceID: wsID})
}

// DevPorts is what the manager knows of a repo's ports: its hostname rows
// as they resolve now, and what its panes, its sessions and its dev server
// unit listen on.
type DevPorts struct {
	Hostnames []model.Hostname
	Listeners []model.Listener
}

// DevPorts snapshots a repo's ports; false for an unknown repo.
func (m *Manager) DevPorts(wsID string) (DevPorts, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e := m.byID[wsID]
	if e == nil {
		return DevPorts{}, false
	}
	return DevPorts{
		Hostnames: append([]model.Hostname(nil), e.ws.Hostnames...),
		Listeners: append([]model.Listener(nil), e.ws.Listeners...),
	}, true
}

// RepoWorkspaces is every workspace that is a repo (not a role agent's
// instance): its id, name and folder.
func (m *Manager) RepoWorkspaces() []model.Workspace {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]model.Workspace, 0, len(m.byID))
	for _, e := range m.byID {
		if e.ws.Agent == "" {
			out = append(out, model.Workspace{ID: e.ws.ID, Name: e.ws.Name, RepoPath: e.ws.RepoPath})
		}
	}
	return out
}

// devServerGone tells the dev servers a repo was removed or archived.
func (m *Manager) devServerGone(wsID string) {
	if m.DevServerGone != nil {
		m.DevServerGone(wsID)
	}
}
