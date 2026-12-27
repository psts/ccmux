package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

func openTunnelStore(t *testing.T) *SQLite {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestTunnelsCRUD(t *testing.T) {
	st := openTunnelStore(t)

	list, err := st.ListTunnels()
	if err != nil || len(list) != 0 {
		t.Fatalf("empty ListTunnels: got %v, err %v", list, err)
	}

	created, err := st.CreateTunnel(Tunnel{
		Name:       " prod-db ",
		SSHTarget:  "ubuntu@bastion.example.com",
		RemoteHost: "127.0.0.1",
		RemotePort: 5432,
		LocalPort:  15432,
		AutoStart:  true,
		Scopes: []TunnelScope{
			{Kind: TunnelScopeWindow, Value: "win-1"},
			{Kind: TunnelScopeRepo, Value: "/repos/app"},
			{Kind: TunnelScopeRepo, Value: "/repos/app"},
		},
	})
	if err != nil {
		t.Fatalf("CreateTunnel: %v", err)
	}
	if created.ID == "" || created.Name != "prod-db" || !created.AutoStart {
		t.Fatalf("unexpected created tunnel: %+v", created)
	}
	wantScopes := []TunnelScope{
		{Kind: TunnelScopeRepo, Value: "/repos/app"},
		{Kind: TunnelScopeWindow, Value: "win-1"},
	}
	if !slices.Equal(created.Scopes, wantScopes) {
		t.Fatalf("scopes = %+v, want %+v", created.Scopes, wantScopes)
	}

	got, err := st.GetTunnel(created.ID)
	if err != nil {
		t.Fatalf("GetTunnel: %v", err)
	}
	if got.Name != "prod-db" || got.LocalPort != 15432 || !got.AutoStart {
		t.Fatalf("GetTunnel mismatch: %+v", got)
	}

	// Duplicate name and duplicate local port must fail with ErrTunnelConflict.
	if _, err := st.CreateTunnel(Tunnel{
		Name: "prod-db", SSHTarget: "host2", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: 15433,
	}); !errors.Is(err, ErrTunnelConflict) {
		t.Fatalf("duplicate name: want ErrTunnelConflict, got %v", err)
	}
	if _, err := st.CreateTunnel(Tunnel{
		Name: "other-db", SSHTarget: "host2", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: 15432,
	}); !errors.Is(err, ErrTunnelConflict) {
		t.Fatalf("duplicate localPort: want ErrTunnelConflict, got %v", err)
	}

	// Update tunnel.
	created.RemoteHost = "db.internal"
	created.RemotePort = 5433
	created.AutoStart = false
	created.Scopes = nil
	updated, err := st.UpdateTunnel(created)
	if err != nil {
		t.Fatalf("UpdateTunnel: %v", err)
	}
	if updated.RemoteHost != "db.internal" || updated.RemotePort != 5433 || updated.AutoStart || len(updated.Scopes) != 0 {
		t.Fatalf("unexpected updated tunnel: %+v", updated)
	}
	if updated.CreatedAt != created.CreatedAt {
		t.Fatalf("CreatedAt changed: %d vs %d", updated.CreatedAt, created.CreatedAt)
	}

	list, err = st.ListTunnels()
	if err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("ListTunnels after update: %+v, err=%v", list, err)
	}

	// Delete tunnel.
	if err := st.DeleteTunnel(created.ID); err != nil {
		t.Fatalf("DeleteTunnel: %v", err)
	}
	if err := st.DeleteTunnel(created.ID); !errors.Is(err, ErrTunnelNotFound) {
		t.Fatalf("second DeleteTunnel: want ErrTunnelNotFound, got %v", err)
	}
	if _, err := st.GetTunnel(created.ID); !errors.Is(err, ErrTunnelNotFound) {
		t.Fatalf("GetTunnel after delete: want ErrTunnelNotFound, got %v", err)
	}
}

func TestTunnelValidation(t *testing.T) {
	base := Tunnel{
		Name:       "db",
		SSHTarget:  "deploy@bastion-1.example.com",
		RemoteHost: "127.0.0.1",
		RemotePort: 5432,
		LocalPort:  15432,
		Scopes:     []TunnelScope{{Kind: TunnelScopeRepo, Value: "/repos/a"}},
	}
	if err := base.NormalizeAndValidate(); err != nil {
		t.Fatalf("valid tunnel rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Tunnel)
	}{
		{"empty name", func(x *Tunnel) { x.Name = "   " }},
		{"control char in name", func(x *Tunnel) { x.Name = "db\nname" }},
		{"empty sshTarget", func(x *Tunnel) { x.SSHTarget = "" }},
		{"ssh option injection leading dash", func(x *Tunnel) { x.SSHTarget = "-oProxyCommand=sh" }},
		{"ssh option injection after @", func(x *Tunnel) { x.SSHTarget = "user@-oProxyCommand=sh" }},
		{"ssh target whitespace", func(x *Tunnel) { x.SSHTarget = "host -o ProxyCommand=id" }},
		{"ssh target shell char", func(x *Tunnel) { x.SSHTarget = "host;id" }},
		{"ssh target control char", func(x *Tunnel) { x.SSHTarget = "host\x00evil" }},
		{"ssh target empty user", func(x *Tunnel) { x.SSHTarget = "@host" }},
		{"ssh target empty host", func(x *Tunnel) { x.SSHTarget = "user@" }},
		{"ssh target double @", func(x *Tunnel) { x.SSHTarget = "a@b@c" }},
		{"empty remoteHost", func(x *Tunnel) { x.RemoteHost = "" }},
		{"remoteHost leading dash", func(x *Tunnel) { x.RemoteHost = "-bad" }},
		{"remoteHost whitespace", func(x *Tunnel) { x.RemoteHost = "127.0.0.1 foo" }},
		{"remoteHost shell char", func(x *Tunnel) { x.RemoteHost = "db`id`" }},
		{"remotePort zero", func(x *Tunnel) { x.RemotePort = 0 }},
		{"remotePort too high", func(x *Tunnel) { x.RemotePort = 70000 }},
		{"localPort privileged", func(x *Tunnel) { x.LocalPort = 80 }},
		{"localPort 1023", func(x *Tunnel) { x.LocalPort = 1023 }},
		{"localPort too high", func(x *Tunnel) { x.LocalPort = 65536 }},
		{"localPort reserved 7900", func(x *Tunnel) { x.LocalPort = 7900 }},
		{"localPort reserved 7901", func(x *Tunnel) { x.LocalPort = 7901 }},
		{"bad scope kind", func(x *Tunnel) { x.Scopes = []TunnelScope{{Kind: "global", Value: "x"}} }},
		{"empty scope value", func(x *Tunnel) { x.Scopes = []TunnelScope{{Kind: "repo", Value: "  "}} }},
		{"control char scope value", func(x *Tunnel) { x.Scopes = []TunnelScope{{Kind: "repo", Value: "/a\nb"}} }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp := base
			cp.Scopes = slices.Clone(base.Scopes)
			tc.mutate(&cp)
			if err := cp.NormalizeAndValidate(); !errors.Is(err, ErrBadTunnel) {
				t.Fatalf("%s: want ErrBadTunnel, got %v", tc.name, err)
			}
		})
	}
}

func TestTunnelMatches(t *testing.T) {
	tun := Tunnel{
		Scopes: []TunnelScope{
			{Kind: TunnelScopeRepo, Value: "/repos/app"},
			{Kind: TunnelScopeWindow, Value: "win-42"},
		},
	}
	if !tun.Matches("/repos/app", "") {
		t.Fatal("expected repo match")
	}
	if !tun.Matches("", "win-42") {
		t.Fatal("expected window match")
	}
	if tun.Matches("/repos/other", "win-99") {
		t.Fatal("unexpected match for unrelated repo/window")
	}
	if (Tunnel{}).Matches("/repos/app", "win-42") {
		t.Fatal("empty scopes must match nothing")
	}
}
