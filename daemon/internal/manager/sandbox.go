package manager

import (
	"encoding/json"
	"errors"
	"fmt"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/walls"
)

// settingSandbox holds the Sandbox tab's choices (walls.Settings) as JSON:
// whether task and thread work is walled, and the caps every session and
// job service runs under. Unset, the defaults hold (walls.Defaults).
const settingSandbox = "sandbox"

// Sandbox returns the sandbox settings, the defaults for a daemon that
// never saved any. A read error is the caller's to act on: a unit is then
// not started rather than started open on a guess that the sandbox is off.
func (m *Manager) Sandbox() (walls.Settings, error) {
	set := walls.Defaults()
	if m.store == nil {
		return set, nil
	}
	v, err := m.store.GetSetting(settingSandbox)
	if err != nil || v == "" {
		return set, err
	}
	// Over the defaults: a setting added later reads as its default in a
	// row saved before it.
	if err := json.Unmarshal([]byte(v), &set); err != nil {
		return walls.Defaults(), fmt.Errorf("stored sandbox settings: %w", err)
	}
	if set.ExtraWrite == nil {
		set.ExtraWrite = []string{}
	}
	return set, nil
}

// SetSandbox stores the sandbox settings.
func (m *Manager) SetSandbox(set walls.Settings) error {
	if err := set.Validate(); err != nil {
		return err
	}
	if m.store == nil {
		return errors.New("no store: settings are not available")
	}
	if set.ExtraWrite == nil {
		set.ExtraWrite = []string{}
	}
	b, err := json.Marshal(set)
	if err != nil {
		return err
	}
	return m.store.SetSetting(settingSandbox, string(b))
}

// wrapPaneCommand asks m.PaneSandbox to wrap a tmux-hosted harness launch
// command through srtwrap. Plain shells (empty harness), empty commands, role
// agents, and managers with no PaneSandbox wired pass through unchanged.
func (m *Manager) wrapPaneCommand(ws *model.Workspace, p *model.Pane, cmd string) (string, bool, error) {
	if m.PaneSandbox == nil || p == nil || p.Harness == "" || p.Agent != "" || cmd == "" {
		return cmd, false, nil
	}
	if ws != nil && ws.Agent != "" {
		return cmd, false, nil
	}
	wrapped, err := m.PaneSandbox(ws, p, cmd)
	if err != nil {
		return "", false, err
	}
	return wrapped, wrapped != cmd, nil
}

// wrapReviveCommands prepares wrapped launch commands for every harness pane
// in ws before NewSession runs so a sandbox error fails closed cleanly.
func (m *Manager) wrapReviveCommands(ws *model.Workspace, deliver map[string]string) (map[string]string, []string, error) {
	if m.PaneSandbox == nil || ws == nil || ws.Agent != "" {
		return deliver, nil, nil
	}
	out := make(map[string]string, len(deliver))
	for k, v := range deliver {
		out[k] = v
	}
	var wrappedIDs []string
	for _, p := range ws.Panes {
		cmd := startupFor(p, deliver)
		wrapped, didWrap, err := m.wrapPaneCommand(ws, p, cmd)
		if err != nil {
			m.cleanupPaneSandboxes(wrappedIDs, false)
			return nil, nil, err
		}
		if didWrap {
			out[p.ID] = wrapped
			wrappedIDs = append(wrappedIDs, p.ID)
		}
	}
	return out, wrappedIDs, nil
}

func (m *Manager) cleanupPaneSandbox(paneID string, permanent bool) {
	if m.CleanupPaneSandbox != nil && paneID != "" {
		m.CleanupPaneSandbox(paneID, permanent)
	}
}

func (m *Manager) cleanupPaneSandboxes(paneIDs []string, permanent bool) {
	for _, id := range paneIDs {
		m.cleanupPaneSandbox(id, permanent)
	}
}

func (m *Manager) cleanupWorkspaceSandboxes(panes []*model.Pane, permanent bool) {
	if m.CleanupPaneSandbox == nil {
		return
	}
	for _, p := range panes {
		m.cleanupPaneSandbox(p.ID, permanent)
	}
}
