package tunnels

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	for deadline := time.Now().Add(2 * time.Second); runner.CallCount() < 1; time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for initial spawn")
		}
	}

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

	// Wait until the reconnect attempt has spawned ssh before marking the port ready.
	for deadline := time.Now().Add(2 * time.Second); runner.CallCount() < 2; time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for reconnect spawn")
		}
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
		Runner: runner,
		Probe: func(context.Context, string) error {
			if runner.CallCount() == 0 {
				return errors.New("not started")
			}
			return nil
		},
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

	allowed, err := mgr.AllowedFor("/repos/app", "win-1")
	if err != nil {
		t.Fatalf("AllowedFor: %v", err)
	}
	if len(allowed) != 2 {
		t.Fatalf("AllowedFor len = %d, want 2: %+v", len(allowed), allowed)
	}
	other, err := mgr.AllowedFor("/repos/other", "win-2")
	if err != nil || len(other) != 0 {
		t.Fatalf("unrelated repo/window = (%d, %v), want (0, nil)", len(other), err)
	}
}

func TestManagerPortConflictPreservesBackoff(t *testing.T) {
	st := openTestStore(t)
	tun, err := st.CreateTunnel(store.Tunnel{
		Name: "busy-port", SSHTarget: "h1", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: 15434,
	})
	if err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{}
	var probeTimesMu sync.Mutex
	var probeTimes []time.Time
	mgr := New(st, Options{
		Runner:        runner,
		BackoffMin:    15 * time.Millisecond,
		BackoffMax:    60 * time.Millisecond,
		ProbeInterval: 5 * time.Millisecond,
		Probe: func(context.Context, string) error {
			probeTimesMu.Lock()
			probeTimes = append(probeTimes, time.Now())
			probeTimesMu.Unlock()
			return nil // another process already holds LocalPort
		},
	})
	t.Cleanup(mgr.StopAll)

	if err := mgr.Start(tun.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		probeTimesMu.Lock()
		n := len(probeTimes)
		probeTimesMu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The text is cleared for a moment as each attempt begins.
	got := mgr.Status(tun.ID)
	for got.LastError == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
		got = mgr.Status(tun.ID)
	}
	mgr.StopAll()

	if runner.CallCount() != 0 {
		t.Fatalf("ssh started %d times despite port already in use", runner.CallCount())
	}
	if !strings.Contains(got.LastError, "already in use") {
		t.Fatalf("LastError = %q, want port-in-use message", got.LastError)
	}
	probeTimesMu.Lock()
	defer probeTimesMu.Unlock()
	if len(probeTimes) < 3 {
		t.Fatalf("expected at least 3 attempts, got %d", len(probeTimes))
	}
	d1 := probeTimes[1].Sub(probeTimes[0])
	d2 := probeTimes[2].Sub(probeTimes[1])
	if d2 < d1 {
		t.Fatalf("backoff did not grow on port conflict: d1=%v d2=%v", d1, d2)
	}
}

func TestManagerQuickExitDoesNotResetBackoff(t *testing.T) {
	st := openTestStore(t)
	tun, err := st.CreateTunnel(store.Tunnel{
		Name: "flapping", SSHTarget: "h1", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: 15435,
	})
	if err != nil {
		t.Fatal(err)
	}

	var startedTimesMu sync.Mutex
	var startedTimes []time.Time
	var inAttempt atomic.Bool
	runner := &fakeRunner{
		onStart: func(int, []string) (Process, error) {
			startedTimesMu.Lock()
			startedTimes = append(startedTimes, time.Now())
			startedTimesMu.Unlock()
			inAttempt.Store(true)
			p := newFakeProc()
			go func() {
				time.Sleep(8 * time.Millisecond)
				inAttempt.Store(false)
				p.Crash(errors.New("exited quickly"))
			}()
			return p, nil
		},
	}
	mgr := New(st, Options{
		Runner:          runner,
		BackoffMin:      15 * time.Millisecond,
		BackoffMax:      60 * time.Millisecond,
		ProbeInterval:   2 * time.Millisecond,
		StabilityWindow: 5 * time.Second,
		Probe: func(context.Context, string) error {
			if inAttempt.Load() {
				return nil
			}
			return errors.New("not listening")
		},
	})
	t.Cleanup(mgr.StopAll)

	if err := mgr.Start(tun.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runner.CallCount() >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mgr.StopAll()

	startedTimesMu.Lock()
	defer startedTimesMu.Unlock()
	if len(startedTimes) < 3 {
		t.Fatalf("expected 3 attempts, got %d", len(startedTimes))
	}
	d1 := startedTimes[1].Sub(startedTimes[0])
	d2 := startedTimes[2].Sub(startedTimes[1])
	if d2 < d1 {
		t.Fatalf("quick exit reset backoff: d1=%v d2=%v", d1, d2)
	}
}

func TestManagerAllowedForStoreError(t *testing.T) {
	st := openTestStore(t)
	mgr := New(st)
	_ = st.Close()
	if _, err := mgr.AllowedFor("/repos/app", "win-1"); err == nil {
		t.Fatal("AllowedFor on closed store should return an error")
	}
}
