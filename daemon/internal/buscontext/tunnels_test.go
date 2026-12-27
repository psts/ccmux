package buscontext

import (
	"fmt"
	"strings"
	"testing"
)

func TestTunnelsParagraphAndSection(t *testing.T) {
	r := Reader{
		Self: "app",
		Tunnels: []Tunnel{
			{Name: "prod-db", LocalPort: 15432, RemoteHost: "127.0.0.1", RemotePort: 5432},
			{Name: "cache", LocalPort: 16379, RemoteHost: "redis.internal", RemotePort: 6379},
		},
	}
	sessions := []Session{{Name: "app", RepoPath: "/r/app", Status: "live"}}

	p := Paragraph(r, sessions, "", nil)
	for _, want := range []string{
		"SSH TUNNELS:",
		"do not run ssh -L",
		"- prod-db: 127.0.0.1:15432 -> 127.0.0.1:5432",
		"- cache: 127.0.0.1:16379 -> redis.internal:6379",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("Paragraph missing %q:\n%s", want, p)
		}
	}

	sec := Section(r, sessions, "", nil)
	if !strings.Contains(sec, "- prod-db: 127.0.0.1:15432 -> 127.0.0.1:5432") {
		t.Errorf("Section missing tunnel line:\n%s", sec)
	}
}

func TestFitKeepsTunnelsUnderCap(t *testing.T) {
	var tuns []Tunnel
	for i := 0; i < 40; i++ {
		tuns = append(tuns, Tunnel{
			Name:       fmt.Sprintf("service-tunnel-%02d", i),
			LocalPort:  20000 + i,
			RemoteHost: fmt.Sprintf("db-%02d.prod.internal.example.com", i),
			RemotePort: 5432,
		})
	}
	r := Reader{Self: "repo-0", Tunnels: tuns}
	sessions, shared, agents := fitWindow()

	// Must always fit under the 16384-char MCP instructions cap.
	got16k := Fit(r, sessions, shared, agents, RaisedCap)
	if len(got16k) > RaisedCap {
		t.Fatalf("Fit exceeded RaisedCap (%d > %d)", len(got16k), RaisedCap)
	}
	if !strings.Contains(got16k, "SSH TUNNELS") {
		t.Fatalf("Fit dropped SSH TUNNELS:\n%s", got16k)
	}

	// Under a very tight room, Fit falls back to the compact count pointing at list_peers.
	tight := Fit(r, sessions, shared, agents, 800)
	if !strings.Contains(tight, "SSH TUNNELS: 40 open") || !strings.Contains(tight, "list_peers") {
		t.Fatalf("tight Fit did not compact tunnels:\n%s", tight)
	}
}
