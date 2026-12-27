package buscontext

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// Tunnel is one active host-managed SSH port-forwarding tunnel granted to the
// reader's repo or window. The session connects to 127.0.0.1:LocalPort directly
// without touching ~/.ssh or running ssh -L itself.
type Tunnel struct {
	Name       string `json:"name"`
	LocalPort  int    `json:"localPort"`
	RemoteHost string `json:"remoteHost"`
	RemotePort int    `json:"remotePort"`
}

func (t Tunnel) target() string {
	return net.JoinHostPort(t.RemoteHost, strconv.Itoa(t.RemotePort))
}

func tunnelsParagraph(r Reader, full bool) string {
	if len(r.Tunnels) == 0 {
		return ""
	}
	if !full {
		parts := make([]string, 0, len(r.Tunnels))
		for _, t := range r.Tunnels {
			parts = append(parts, fmt.Sprintf("%s=127.0.0.1:%d", t.Name, t.LocalPort))
		}
		return "\n\nSSH TUNNELS (already open; connect directly, do not run ssh -L; list_peers has full targets): " + strings.Join(parts, ", ") + ".\n"
	}
	return "\n\nSSH TUNNELS: host-managed tunnels already open for this session. Connect to the local address directly; do not run ssh -L yourself.\n" + tunnelLines(r.Tunnels)
}

func tunnelsCountParagraph(r Reader) string {
	if len(r.Tunnels) == 0 {
		return ""
	}
	return fmt.Sprintf("\n\nSSH TUNNELS: %d open (connect to their local ports directly; list_peers lists each).\n", len(r.Tunnels))
}

func tunnelsSection(r Reader) string {
	if len(r.Tunnels) == 0 {
		return ""
	}
	return "\n\nHost-managed SSH tunnels open for this session (connect directly; do not run ssh -L):\n" + tunnelLines(r.Tunnels)
}

func tunnelLines(list []Tunnel) string {
	var b strings.Builder
	for _, t := range list {
		fmt.Fprintf(&b, "- %s: 127.0.0.1:%d -> %s\n", t.Name, t.LocalPort, t.target())
	}
	return b.String()
}
