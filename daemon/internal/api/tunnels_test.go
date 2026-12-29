package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/peers"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tunnels"
)

type apiFakeProc struct {
	exitCh chan error
	once   sync.Once
	onStop func()
}

func newAPIFakeProc(onStop func()) *apiFakeProc {
	return &apiFakeProc{exitCh: make(chan error, 1), onStop: onStop}
}

func (p *apiFakeProc) Wait() error { return <-p.exitCh }
func (p *apiFakeProc) Stop() error {
	p.once.Do(func() {
		if p.onStop != nil {
			p.onStop()
		}
		p.exitCh <- errors.New("stopped")
	})
	return nil
}

type apiFakeTunnelRunner struct {
	mu        sync.Mutex
	starts    int
	listening map[string]int
	args      [][]string
}

func localAddrFromSSHArgs(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-L" {
			parts := strings.Split(args[i+1], ":")
			if len(parts) >= 2 {
				return parts[0] + ":" + parts[1]
			}
		}
	}
	return ""
}

func (r *apiFakeTunnelRunner) Start(_ context.Context, args []string) (tunnels.Process, error) {
	addr := localAddrFromSSHArgs(args)
	r.mu.Lock()
	r.starts++
	if r.listening == nil {
		r.listening = map[string]int{}
	}
	if addr != "" {
		r.listening[addr]++
	}
	r.args = append(r.args, append([]string(nil), args...))
	r.mu.Unlock()
	return newAPIFakeProc(func() {
		r.mu.Lock()
		if addr != "" {
			r.listening[addr]--
		}
		r.mu.Unlock()
	}), nil
}

func (r *apiFakeTunnelRunner) Starts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.starts
}

func (r *apiFakeTunnelRunner) Listening(addr string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.listening[addr] > 0
}

func newTestTunnelManager(t *testing.T, st *store.SQLite) (*tunnels.Manager, *apiFakeTunnelRunner) {
	t.Helper()
	runner := &apiFakeTunnelRunner{}
	tm := tunnels.New(st, tunnels.Options{
		Runner: runner,
		Probe: func(_ context.Context, addr string) error {
			if !runner.Listening(addr) {
				return errors.New("not listening")
			}
			return nil
		},
		BackoffMin:    10 * time.Millisecond,
		BackoffMax:    40 * time.Millisecond,
		ProbeInterval: 5 * time.Millisecond,
	})
	t.Cleanup(tm.StopAll)
	return tm, runner
}

func waitTunnelConnected(t *testing.T, tm *tunnels.Manager, id string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if tm.Status(id).State == tunnels.StateConnected {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("tunnel %s state = %q, want connected", id, tm.Status(id).State)
}

func TestTunnelRoutes_CRUDLifecycleAndRestart(t *testing.T) {
	repo := t.TempDir()
	s, _, st := sessionsServer(t, repo)

	// Unwired service returns 503.
	if w := repoSandboxReq(t, s, "GET", "/v1/tunnels", "", nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired GET /v1/tunnels = %d", w.Code)
	}

	tm, runner := newTestTunnelManager(t, st)
	s.SetTunnels(tm)

	// Create auto_start tunnel -> starts immediately.
	createBody := `{"name":"prod-db","sshTarget":"ubuntu@bastion","remoteHost":"127.0.0.1","remotePort":5432,"localPort":15432,"autoStart":true,"scopes":[{"kind":"repo","value":"` + repo + `"}]}`
	w := repoSandboxReq(t, s, "POST", "/v1/tunnels", createBody, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /v1/tunnels = %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Tunnel tunnelView `json:"tunnel"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Tunnel.ID
	waitTunnelConnected(t, tm, id)
	if runner.Starts() != 1 {
		t.Fatalf("expected 1 start on autoStart create, got %d", runner.Starts())
	}

	// GET /v1/tunnels returns list paired with live status + repos/windows options.
	w = repoSandboxReq(t, s, "GET", "/v1/tunnels", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/tunnels = %d %s", w.Code, w.Body.String())
	}
	var list tunnelsListView
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Tunnels) != 1 || list.Tunnels[0].Status.State != tunnels.StateConnected {
		t.Fatalf("unexpected list: %+v", list)
	}

	// Update non-connection field (name only) -> does NOT restart running tunnel.
	updateSameConn := `{"name":"prod-db-renamed","sshTarget":"ubuntu@bastion","remoteHost":"127.0.0.1","remotePort":5432,"localPort":15432,"autoStart":true,"scopes":[{"kind":"repo","value":"` + repo + `"}]}`
	w = repoSandboxReq(t, s, "PUT", "/v1/tunnels/"+id, updateSameConn, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT same conn = %d %s", w.Code, w.Body.String())
	}
	if runner.Starts() != 1 {
		t.Fatalf("updating name alone should not restart tunnel, starts = %d", runner.Starts())
	}

	// Update connection param (remotePort) while running -> restarts tunnel.
	updateDiffConn := `{"name":"prod-db-renamed","sshTarget":"ubuntu@bastion","remoteHost":"127.0.0.1","remotePort":5433,"localPort":15432,"autoStart":true,"scopes":[{"kind":"repo","value":"` + repo + `"}]}`
	w = repoSandboxReq(t, s, "PUT", "/v1/tunnels/"+id, updateDiffConn, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT diff conn = %d %s", w.Code, w.Body.String())
	}
	waitTunnelConnected(t, tm, id)
	if runner.Starts() != 2 {
		t.Fatalf("updating remotePort while running should restart tunnel, starts = %d", runner.Starts())
	}

	// Stop -> off.
	w = repoSandboxReq(t, s, "POST", "/v1/tunnels/"+id+"/stop", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST stop = %d %s", w.Code, w.Body.String())
	}
	if tm.Status(id).State != tunnels.StateOff {
		t.Fatalf("state after stop = %q, want off", tm.Status(id).State)
	}

	// Start -> connected.
	w = repoSandboxReq(t, s, "POST", "/v1/tunnels/"+id+"/start", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("POST start = %d %s", w.Code, w.Body.String())
	}
	waitTunnelConnected(t, tm, id)

	// Invalid SSH target rejected with 400.
	badBody := `{"name":"bad","sshTarget":"-oProxyCommand=id","remoteHost":"127.0.0.1","remotePort":5432,"localPort":15433}`
	if w := repoSandboxReq(t, s, "POST", "/v1/tunnels", badBody, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("bad sshTarget: want 400, got %d %s", w.Code, w.Body.String())
	}

	// Delete stops and removes tunnel.
	w = repoSandboxReq(t, s, "DELETE", "/v1/tunnels/"+id, "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE = %d %s", w.Code, w.Body.String())
	}
	if tm.IsRunning(id) {
		t.Fatal("deleted tunnel must be stopped")
	}
	if w := repoSandboxReq(t, s, "DELETE", "/v1/tunnels/"+id, "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("second DELETE: want 404, got %d", w.Code)
	}
}

func TestTunnelRoutes_RequireDaemonAPIToken(t *testing.T) {
	repo := t.TempDir()
	s, _, st := sessionsServer(t, repo)
	tm, _ := newTestTunnelManager(t, st)
	s.SetTunnels(tm)
	s.SetAPIToken("daemon-api-secret")

	// Wire peers service so we can also prove a pane token is NOT accepted.
	ps := peers.NewService(st, s.mgr, []byte("test-peers-secret-32-bytes-long!"))
	s.EnablePeers(ps)
	paneTok := ps.MintPaneToken("p-main")

	routes := []struct {
		method, path, body string
	}{
		{"GET", "/v1/tunnels", ""},
		{"POST", "/v1/tunnels", `{"name":"db","sshTarget":"host","remoteHost":"127.0.0.1","remotePort":5432,"localPort":15432}`},
		{"PUT", "/v1/tunnels/tun_1", `{"name":"db","sshTarget":"host","remoteHost":"127.0.0.1","remotePort":5432,"localPort":15432}`},
		{"DELETE", "/v1/tunnels/tun_1", ""},
		{"POST", "/v1/tunnels/tun_1/start", ""},
		{"POST", "/v1/tunnels/tun_1/stop", ""},
	}
	for _, rt := range routes {
		if w := repoSandboxReq(t, s, rt.method, rt.path, rt.body, nil); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without token = %d, want 401", rt.method, rt.path, w.Code)
		}
		if w := repoSandboxReq(t, s, rt.method, rt.path, rt.body, map[string]string{
			"Authorization": "Bearer " + paneTok,
		}); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with pane token = %d, want 401", rt.method, rt.path, w.Code)
		}
	}

	// With daemon API token, GET /v1/tunnels succeeds.
	w := repoSandboxReq(t, s, "GET", "/v1/tunnels", "", map[string]string{
		"Authorization": "Bearer daemon-api-secret",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/tunnels with API token = %d %s", w.Code, w.Body.String())
	}
}

func TestBusContextIncludesActiveAuthorizedTunnels(t *testing.T) {
	repo := t.TempDir()
	s, _, st := sessionsServer(t, repo)
	tm, _ := newTestTunnelManager(t, st)
	s.SetTunnels(tm)

	if err := st.CreateWindow("win-main", "Main"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetWindowMember("ws-app", "win-main"); err != nil {
		t.Fatal(err)
	}
	// Register a runner pane on ws-app so busContextOfPane resolves it.
	s.mgr.SyncRunnerPane(store.RunnerSession{
		ID: "s-main", WorkspaceID: "ws-app", PaneID: "p-main", Kind: store.SessionLead, Cwd: repo, Repo: repo,
	})

	activeTun, err := st.CreateTunnel(store.Tunnel{
		Name: "prod-db", SSHTarget: "ubuntu@bastion", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: 15432,
		Scopes: []store.TunnelScope{{Kind: store.TunnelScopeRepo, Value: repo}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Off tunnel for same window should NOT appear.
	_, err = st.CreateTunnel(store.Tunnel{
		Name: "off-cache", SSHTarget: "ubuntu@bastion", RemoteHost: "127.0.0.1", RemotePort: 6379, LocalPort: 16379,
		Scopes: []store.TunnelScope{{Kind: store.TunnelScopeWindow, Value: "win-main"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Active tunnel for another repo should NOT appear.
	otherTun, err := st.CreateTunnel(store.Tunnel{
		Name: "other-db", SSHTarget: "ubuntu@bastion", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: 15433,
		Scopes: []store.TunnelScope{{Kind: store.TunnelScopeRepo, Value: "/repos/unrelated"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.Start(activeTun.ID); err != nil {
		t.Fatal(err)
	}
	if err := tm.Start(otherTun.ID); err != nil {
		t.Fatal(err)
	}
	waitTunnelConnected(t, tm, activeTun.ID)
	waitTunnelConnected(t, tm, otherTun.ID)

	text, status, msg := s.busContextOfPane("p-main")
	if status != 0 || msg != "" {
		t.Fatalf("busContextOfPane error: %d %q", status, msg)
	}
	if !strings.Contains(text, "SSH TUNNELS:") || !strings.Contains(text, "- prod-db: 127.0.0.1:15432 -> 127.0.0.1:5432") {
		t.Fatalf("busContextOfPane missing active authorized tunnel:\n%s", text)
	}
	if strings.Contains(text, "off-cache") {
		t.Fatalf("busContextOfPane should omit stopped tunnel:\n%s", text)
	}
	if strings.Contains(text, "other-db") {
		t.Fatalf("busContextOfPane should omit unauthorized tunnel:\n%s", text)
	}
}
