package manager

import (
	"time"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/model"
)

const targetCacheTTL = 2 * time.Second

type cachedDevTarget struct {
	target  devhost.Target
	expires time.Time
}

type wsHostnameSnap struct {
	wsID      string
	held      map[int]bool
	hostnames []model.Hostname
}

// InvalidateTargetCache drops cached workspace devhost target resolutions so
// the next connection or refresh re-evaluates active dev-mux.sock endpoints.
func (m *Manager) InvalidateTargetCache() {
	m.targetCacheMu.Lock()
	m.targetCache = nil
	m.targetCacheMu.Unlock()
}

func (m *Manager) lookupCachedTarget(wsID string, port int) (devhost.Target, bool) {
	m.targetCacheMu.Lock()
	defer m.targetCacheMu.Unlock()
	c, ok := m.targetCache[devhost.ForwardKey{WorkspaceID: wsID, Port: port}]
	if !ok || time.Now().After(c.expires) {
		return devhost.Target{}, false
	}
	return c.target, true
}

func (m *Manager) storeCachedTarget(wsID string, port int, target devhost.Target) {
	m.targetCacheMu.Lock()
	if m.targetCache == nil {
		m.targetCache = map[devhost.ForwardKey]cachedDevTarget{}
	}
	m.targetCache[devhost.ForwardKey{WorkspaceID: wsID, Port: port}] = cachedDevTarget{
		target:  target,
		expires: time.Now().Add(targetCacheTTL),
	}
	m.targetCacheMu.Unlock()
}

func (m *Manager) workspaceDevMux(wsID string) []string {
	if m.WorkspaceDevMux == nil || wsID == "" {
		return nil
	}
	return m.WorkspaceDevMux(wsID)
}

// socketsFor is the dev-mux sockets a port may be routed through: every
// one but those whose sandbox carries the port out to the host. Behind
// such a socket the port answers whether or not anything serves it, and
// what answers is not the sandbox's own server.
func (m *Manager) socketsFor(port int, sockets []string) []string {
	if m.DevMuxBridges == nil {
		return sockets
	}
	var out []string
	for _, sock := range sockets {
		if !m.DevMuxBridges(sock, port) {
			out = append(out, sock)
		}
	}
	return out
}

func (m *Manager) snapshotHostnames() []wsHostnameSnap {
	m.mu.RLock()
	defer m.mu.RUnlock()
	snaps := make([]wsHostnameSnap, 0, len(m.byID))
	for id, e := range m.byID {
		if len(e.ws.Hostnames) == 0 {
			continue
		}
		snaps = append(snaps, wsHostnameSnap{
			wsID:      id,
			held:      listenerPorts(e.ws),
			hostnames: append([]model.Hostname(nil), e.ws.Hostnames...),
		})
	}
	return snaps
}

// resolvePortTarget chooses where (wsID, configPort) routes right now:
//   - A host pane of this workspace holding routePort always wins.
//   - With no active srt dev-mux.sock, plain loopback routePort (0 if held by
//     another workspace) is used.
//   - With active srt dev-mux.sock(s), prefer any socket answering on
//     configPort; else fall back to host routePort if a non-held host listener
//     (e.g. Docker) answers; else route to the primary sandbox socket so newly
//     started in-sandbox dev servers work immediately.
func resolvePortTarget(configPort, routePort int, heldBy string, held map[int]bool, sockets []string) devhost.Target {
	if routePort != 0 && held[routePort] {
		return devhost.Target{Port: routePort}
	}
	if len(sockets) == 0 {
		return devhost.Target{Port: routePort}
	}
	for _, sock := range sockets {
		t := devhost.Target{UnixSocket: sock, TargetPort: configPort}
		if devhost.ProbeTarget(t) {
			return t
		}
	}
	if heldBy == "" && routePort > 0 && devhost.ProbeTarget(devhost.Target{Port: routePort}) {
		return devhost.Target{Port: routePort}
	}
	return devhost.Target{UnixSocket: sockets[0], TargetPort: configPort}
}

// AllHostnameTargets implements devhost.TargetState: resolves every workspace
// hostname to its active Target (host loopback or sandbox dev-mux.sock).
func (m *Manager) AllHostnameTargets() map[string]devhost.Target {
	snaps := m.snapshotHostnames()
	out := map[string]devhost.Target{}
	for _, snap := range snaps {
		sockets := m.workspaceDevMux(snap.wsID)
		for _, h := range snap.hostnames {
			target := resolvePortTarget(h.Port, h.RoutePort(), h.HeldBy, snap.held, m.socketsFor(h.Port, sockets))
			out[h.Name] = target
			m.storeCachedTarget(snap.wsID, h.Port, target)
		}
	}
	return out
}

// ResolveWorkspaceTarget resolves a sibling workspace's port to its current
// Target for host-side sibling forwarding (cached briefly to avoid per-request
// probe overhead, invalidated whenever sessions, listeners, or hostnames change).
func (m *Manager) ResolveWorkspaceTarget(wsID string, port int) devhost.Target {
	if cached, ok := m.lookupCachedTarget(wsID, port); ok {
		return cached
	}
	routePort, heldBy, held, found := m.workspacePortState(wsID, port)
	if !found {
		target := devhost.Target{}
		m.storeCachedTarget(wsID, port, target)
		return target
	}
	sockets := m.workspaceDevMux(wsID)
	target := resolvePortTarget(port, routePort, heldBy, held, m.socketsFor(port, sockets))
	m.storeCachedTarget(wsID, port, target)
	return target
}

func (m *Manager) workspacePortState(wsID string, port int) (routePort int, heldBy string, held map[int]bool, found bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	e := m.byID[wsID]
	if e == nil {
		return 0, "", nil, false
	}
	held = listenerPorts(e.ws)
	for _, h := range e.ws.Hostnames {
		if h.Port == port {
			return h.RoutePort(), h.HeldBy, held, true
		}
	}
	return 0, "", nil, false
}

type hostnameStamp struct {
	name      string
	url       string
	listening bool
}

// StampHostnameTargetRuntime implements devhost.TargetState: stamps URL and
// Listening on every workspace hostname, probing sandboxed hostnames through
// their resolved dev-mux.sock Target without holding m.mu during network I/O.
func (m *Manager) StampHostnameTargetRuntime(urlFor func(name string) string, listeningFor func(name string, target devhost.Target) bool) {
	snaps := m.snapshotHostnames()
	stampsByWS := make(map[string][]hostnameStamp, len(snaps))
	for _, snap := range snaps {
		sockets := m.workspaceDevMux(snap.wsID)
		stamps := make([]hostnameStamp, 0, len(snap.hostnames))
		for _, h := range snap.hostnames {
			routePort := h.RoutePort()
			target := resolvePortTarget(h.Port, routePort, h.HeldBy, snap.held, m.socketsFor(h.Port, sockets))
			m.storeCachedTarget(snap.wsID, h.Port, target)
			listening := (routePort != 0 && snap.held[routePort]) || (!target.IsHeld() && listeningFor(h.Name, target))
			stamps = append(stamps, hostnameStamp{name: h.Name, url: urlFor(h.Name), listening: listening})
		}
		stampsByWS[snap.wsID] = stamps
	}
	m.applyHostnameStamps(stampsByWS)
}

func (m *Manager) applyHostnameStamps(stampsByWS map[string][]hostnameStamp) {
	changed := map[string]bool{}
	m.mu.Lock()
	for id, stamps := range stampsByWS {
		e := m.byID[id]
		if e == nil {
			continue
		}
		byName := make(map[string]hostnameStamp, len(stamps))
		for _, st := range stamps {
			byName[st.name] = st
		}
		for i, h := range e.ws.Hostnames {
			st, ok := byName[h.Name]
			if !ok {
				continue
			}
			if h.URL != st.url || h.Listening != st.listening {
				e.ws.Hostnames[i].URL, e.ws.Hostnames[i].Listening = st.url, st.listening
				changed[id] = true
			}
		}
	}
	m.mu.Unlock()
	for id := range changed {
		m.events.publish(Event{Kind: "workspace-status", WorkspaceID: id})
	}
}
