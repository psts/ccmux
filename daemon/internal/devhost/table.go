// Package devhost serves hosted workspaces' dev servers at stable HTTPS names
// over the tailnet ("dev hostnames"). A Table snapshot maps FQDNs to Targets
// (either plain local loopback ports or in-sandbox dev-mux.sock relays); the
// serving side (custom-domain SNI dispatch or per-hostname tsnet nodes)
// consults it per request. Tables are immutable — mutations build a new one —
// so request-path lookups never take a lock.
package devhost

import (
	"maps"
	"net"
	"sort"
	"strings"
)

// Target describes where a dev hostname routes:
//   - Plain loopback: UnixSocket == "" and Port > 0 (dials 127.0.0.1:Port).
//   - Sandbox reverse bridge: UnixSocket != "" and TargetPort > 0
//     (dials unix UnixSocket, writes "<TargetPort>\n", and relays bytes).
//   - Held / refused: UnixSocket == "" and Port == 0 (answers 503).
type Target struct {
	Port       int
	UnixSocket string
	TargetPort int
}

// IsHeld reports whether the hostname is mapped but refused because another
// workspace's pane holds its port.
func (t Target) IsHeld() bool { return t.UnixSocket == "" && t.Port == 0 }

// EffectivePort returns the target TCP port (TargetPort for dev-mux targets,
// Port for plain loopback targets).
func (t Target) EffectivePort() int {
	if t.UnixSocket != "" {
		return t.TargetPort
	}
	return t.Port
}

// Table is an immutable hostname→Target snapshot.
type Table struct {
	byHost map[string]Target
}

// NewTable builds a Table from FQDN→port. Keys are normalized (lowercase,
// no trailing dot) so construction-time casing can't break request routing.
func NewTable(byHost map[string]int) *Table {
	m := make(map[string]Target, len(byHost))
	for host, port := range byHost {
		m[normalizeHost(host)] = Target{Port: port}
	}
	return &Table{byHost: m}
}

// NewTargetTable builds a Table from FQDN→Target with normalized host keys.
func NewTargetTable(byHost map[string]Target) *Table {
	m := make(map[string]Target, len(byHost))
	for host, target := range byHost {
		m[normalizeHost(host)] = target
	}
	return &Table{byHost: m}
}

// RouteTarget resolves an HTTP Host header (or TLS SNI) to its Target.
func (t *Table) RouteTarget(host string) (Target, bool) {
	target, ok := t.byHost[normalizeHost(host)]
	return target, ok
}

// Route resolves an HTTP Host header (or TLS SNI) to a local port. It accepts
// the forms browsers actually send: optional :port, any casing, trailing dot.
func (t *Table) Route(host string) (port int, ok bool) {
	target, ok := t.RouteTarget(host)
	return target.EffectivePort(), ok
}

// Equal reports whether two tables have identical normalized host→Target entries.
func (t *Table) Equal(other *Table) bool {
	if t == nil || other == nil {
		return t == other
	}
	return maps.Equal(t.byHost, other.byHost)
}

// Hosts returns the routed FQDNs, sorted, for diagnostics (the unknown-host page).
func (t *Table) Hosts() []string {
	hosts := make([]string, 0, len(t.byHost))
	for h := range t.byHost {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	return hosts
}

// normalizeHost lowercases, drops a :port suffix, and trims the FQDN root dot.
func normalizeHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}
