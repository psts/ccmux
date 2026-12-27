package tunnels

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

type fakeProc struct {
	exitCh  chan error
	stopMu  sync.Mutex
	stopped bool
}

func newFakeProc() *fakeProc {
	return &fakeProc{exitCh: make(chan error, 1)}
}

func (p *fakeProc) Wait() error {
	return <-p.exitCh
}

func (p *fakeProc) Stop() error {
	p.stopMu.Lock()
	already := p.stopped
	p.stopped = true
	p.stopMu.Unlock()
	if !already {
		select {
		case p.exitCh <- errors.New("stopped"):
		default:
		}
	}
	return nil
}

func (p *fakeProc) Crash(err error) {
	select {
	case p.exitCh <- err:
	default:
	}
}

func (p *fakeProc) WasStopped() bool {
	p.stopMu.Lock()
	defer p.stopMu.Unlock()
	return p.stopped
}

type fakeRunner struct {
	mu      sync.Mutex
	calls   [][]string
	procs   []*fakeProc
	onStart func(idx int, args []string) (Process, error)
}

func (r *fakeRunner) Start(_ context.Context, args []string) (Process, error) {
	r.mu.Lock()
	idx := len(r.calls)
	r.calls = append(r.calls, slices.Clone(args))
	cb := r.onStart
	r.mu.Unlock()
	if cb != nil {
		return cb(idx, args)
	}
	p := newFakeProc()
	r.mu.Lock()
	r.procs = append(r.procs, p)
	r.mu.Unlock()
	return p, nil
}

func (r *fakeRunner) CallCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *fakeRunner) LastArgs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		return nil
	}
	return r.calls[len(r.calls)-1]
}

func (r *fakeRunner) Proc(idx int) *fakeProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	if idx >= len(r.procs) {
		return nil
	}
	return r.procs[idx]
}

func openTestStore(t *testing.T) *store.SQLite {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func waitForState(t *testing.T, m *Manager, id, want string) Status {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st := m.Status(id)
		if st.State == want {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	got := m.Status(id)
	t.Fatalf("tunnel %s state = %q (%q), want %q", id, got.State, got.LastError, want)
	return got
}

func TestSSHArgsFormat(t *testing.T) {
	got := SSHArgs(store.Tunnel{
		SSHTarget:  "ubuntu@bastion.example.com",
		RemoteHost: "127.0.0.1",
		RemotePort: 5432,
		LocalPort:  15432,
	})
	want := []string{
		"-N",
		"-L", "127.0.0.1:15432:127.0.0.1:5432",
		"-o", "BatchMode=yes",
		"-o", "ExitOnForwardFailure=yes",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=3",
		"-o", "ConnectTimeout=10",
		"--",
		"ubuntu@bastion.example.com",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("SSHArgs = %v, want %v", got, want)
	}

	// IPv6 remote host must be bracketed by net.JoinHostPort.
	got6 := SSHArgs(store.Tunnel{
		SSHTarget:  "host",
		RemoteHost: "::1",
		RemotePort: 6379,
		LocalPort:  16379,
	})
	if got6[2] != "127.0.0.1:16379:[::1]:6379" {
		t.Fatalf("IPv6 forward = %q", got6[2])
	}
}

func TestManagerLifecycleAndReconnect(t *testing.T) {
	st := openTestStore(t)
	tun, err := st.CreateTunnel(store.Tunnel{
		Name:       "prod-db",
		SSHTarget:  "deploy@bastion",
		RemoteHost: "10.0.0.5",
		RemotePort: 5432,
		LocalPort:  15432,
		AutoStart:  true,
		Scopes:     []store.TunnelScope{{Kind: store.TunnelScopeRepo, Value: "/repos/app"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{}
	var probeMu sync.Mutex
	probeOK := false
	mgr := New(st, Options{
		Runner:        runner,
		BackoffMin:    10 * time.Millisecond,
		BackoffMax:    40 * time.Millisecond,
		ProbeInterval: 5 * time.Millisecond,
		Probe: func(context.Context, string) error {
			probeMu.Lock()
			ok := probeOK
			probeMu.Unlock()
			if ok {
				return nil
			}
			return errors.New("not ready")
		},
	})
	t.Cleanup(mgr.StopAll)

	if err := mgr.StartAuto(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForState(t, mgr, tun.ID, StateConnecting)

	// Allow TCP probe to succeed -> connected.
	probeMu.Lock()
	probeOK = true
	probeMu.Unlock()
	connected := waitForState(t, mgr, tun.ID, StateConnected)
	if connected.ConnectedAt == 0 || connected.StartedAt == 0 {
		t.Fatalf("expected timestamps on connected status: %+v", connected)
	}

	// Crash child process -> reconnects with backoff -> connected again.
	probeMu.Lock()
	probeOK = false
	probeMu.Unlock()
	runner.Proc(0).Crash(errors.New("connection reset by peer"))
	reconnecting := waitForState(t, mgr, tun.ID, StateReconnecting)
	if reconnecting.LastError == "" {
		t.Fatalf("expected LastError while reconnecting: %+v", reconnecting)
	}

	probeMu.Lock()
	probeOK = true
	probeMu.Unlock()
	waitForState(t, mgr, tun.ID, StateConnected)
	if runner.CallCount() < 2 {
		t.Fatalf("expected reconnect spawn, calls = %d", runner.CallCount())
	}

	// StopAll terminates the running child cleanly.
	lastProc := runner.Proc(runner.CallCount() - 1)
	mgr.StopAll()
	if got := mgr.Status(tun.ID); got.State != StateOff {
		t.Fatalf("state after StopAll = %q, want off", got.State)
	}
	if !lastProc.WasStopped() {
		t.Fatal("expected running child process to be stopped on StopAll")
	}
}

func TestManagerFatalStartEntersErrorState(t *testing.T) {
	st := openTestStore(t)
	tun, err := st.CreateTunnel(store.Tunnel{
		Name: "missing-ssh", SSHTarget: "host", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: 15433,
	})
	if err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{
		onStart: func(int, []string) (Process, error) {
			return nil, exec.ErrNotFound
		},
	}
	mgr := New(st, Options{
		Runner:        runner,
		BackoffMin:    5 * time.Millisecond,
		ProbeInterval: 5 * time.Millisecond,
	})
	t.Cleanup(mgr.StopAll)

	if err := mgr.Start(tun.ID); err != nil {
		t.Fatal(err)
	}
	got := waitForState(t, mgr, tun.ID, StateError)
	if got.LastError == "" {
		t.Fatalf("expected LastError on error state: %+v", got)
	}
	if mgr.IsRunning(tun.ID) {
		t.Fatal("fatal start error should stop supervisor loop")
	}
}

func TestManagerAllowedForAndAutoStartSelective(t *testing.T) {
	st := openTestStore(t)
	autoTun, err := st.CreateTunnel(store.Tunnel{
		Name: "auto-db", SSHTarget: "h1", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: 15432, AutoStart: true,
		Scopes: []store.TunnelScope{{Kind: store.TunnelScopeRepo, Value: "/repos/app"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	manualTun, err := st.CreateTunnel(store.Tunnel{
		Name: "manual-redis", SSHTarget: "h2", RemoteHost: "127.0.0.1", RemotePort: 6379, LocalPort: 16379, AutoStart: false,
		Scopes: []store.TunnelScope{{Kind: store.TunnelScopeWindow, Value: "win-1"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{}
	mgr := New(st, Options{
		Runner:        runner,
		Probe:         func(context.Context, string) error { return nil },
		ProbeInterval: 5 * time.Millisecond,
	})
	t.Cleanup(mgr.StopAll)

	if err := mgr.StartAuto(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForState(t, mgr, autoTun.ID, StateConnected)
	if mgr.Status(manualTun.ID).State != StateOff {
		t.Fatalf("manual tunnel should stay off, got %q", mgr.Status(manualTun.ID).State)
	}

	allowed := mgr.AllowedFor("/repos/app", "win-1")
	if len(allowed) != 2 {
		t.Fatalf("AllowedFor len = %d, want 2: %+v", len(allowed), allowed)
	}
	if len(mgr.AllowedFor("/repos/other", "win-2")) != 0 {
		t.Fatal("unrelated repo/window must see no tunnels")
	}
}
