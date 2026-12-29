// Package tunnels supervises host-side SSH local port-forwarding processes
// owned by ccmuxd outside any sandbox. Sandboxed sessions never see ~/.ssh;
// instead, authorized repos and windows get the tunnel's local loopback port
// bridged into their sandbox.
package tunnels

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os/exec"
	"sync"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

const (
	StateOff          = "off"
	StateConnecting   = "connecting"
	StateConnected    = "connected"
	StateReconnecting = "reconnecting"
	StateError        = "error"
)

const (
	defaultBackoffMin      = 1 * time.Second
	defaultBackoffMax      = 30 * time.Second
	defaultProbeInterval   = 200 * time.Millisecond
	defaultStabilityWindow = 5 * time.Second
)

// Store is the persistence slice Manager needs.
type Store interface {
	ListTunnels() ([]store.Tunnel, error)
	GetTunnel(id string) (*store.Tunnel, error)
	CreateTunnel(t store.Tunnel) (store.Tunnel, error)
	UpdateTunnel(t store.Tunnel) (store.Tunnel, error)
	DeleteTunnel(id string) error
}

// Status is the live runtime state of one managed SSH tunnel.
type Status struct {
	State       string `json:"state"`
	LastError   string `json:"lastError,omitempty"`
	StartedAt   int64  `json:"startedAt,omitempty"`
	ConnectedAt int64  `json:"connectedAt,omitempty"`
}

// ActiveTunnel pairs a stored tunnel definition with its live status.
type ActiveTunnel struct {
	Tunnel store.Tunnel `json:"tunnel"`
	Status Status       `json:"status"`
}

// Active reports whether the tunnel is currently running (connecting,
// connected, or reconnecting).
func (a ActiveTunnel) Active() bool {
	return a.Status.State == StateConnected ||
		a.Status.State == StateConnecting ||
		a.Status.State == StateReconnecting
}

// ConnectionParamsChanged reports whether fields affecting the running ssh
// command changed between two tunnel definitions.
func ConnectionParamsChanged(a, b store.Tunnel) bool {
	return a.SSHTarget != b.SSHTarget ||
		a.RemoteHost != b.RemoteHost ||
		a.RemotePort != b.RemotePort ||
		a.LocalPort != b.LocalPort
}

// Options configures optional hooks and timings (primarily for tests).
type Options struct {
	Runner          Runner
	Probe           func(ctx context.Context, addr string) error
	Now             func() time.Time
	BackoffMin      time.Duration
	BackoffMax      time.Duration
	ProbeInterval   time.Duration
	StabilityWindow time.Duration
}

type tunnelRun struct {
	gen    uint64
	cancel context.CancelFunc
	done   chan struct{}
}

// Manager supervises host-side SSH tunnel processes.
type Manager struct {
	st              Store
	runner          Runner
	probe           func(ctx context.Context, addr string) error
	now             func() time.Time
	backoffMin      time.Duration
	backoffMax      time.Duration
	probeInterval   time.Duration
	stabilityWindow time.Duration

	mu      sync.Mutex
	baseCtx context.Context
	runs    map[string]*tunnelRun
	status  map[string]Status
	gens    map[string]uint64
	nextGen uint64
}

// New constructs a tunnel Manager backed by st.
func New(st Store, opts ...Options) *Manager {
	m := &Manager{
		st:              st,
		runner:          defaultRunner(),
		probe:           defaultTCPProbe,
		now:             time.Now,
		backoffMin:      defaultBackoffMin,
		backoffMax:      defaultBackoffMax,
		probeInterval:   defaultProbeInterval,
		stabilityWindow: defaultStabilityWindow,
		baseCtx:         context.Background(),
		runs:            map[string]*tunnelRun{},
		status:          map[string]Status{},
		gens:            map[string]uint64{},
	}
	if len(opts) > 0 {
		m.applyOptions(opts[0])
	}
	return m
}

func (m *Manager) applyOptions(o Options) {
	if o.Runner != nil {
		m.runner = o.Runner
	}
	if o.Probe != nil {
		m.probe = o.Probe
	}
	if o.Now != nil {
		m.now = o.Now
	}
	if o.BackoffMin > 0 {
		m.backoffMin = o.BackoffMin
	}
	if o.BackoffMax > 0 {
		m.backoffMax = o.BackoffMax
	}
	if o.ProbeInterval > 0 {
		m.probeInterval = o.ProbeInterval
	}
	if o.StabilityWindow > 0 {
		m.stabilityWindow = o.StabilityWindow
	}
}

// Store returns the underlying tunnel store.
func (m *Manager) Store() Store { return m.st }

// StartAuto starts every tunnel configured with AutoStart=true.
func (m *Manager) StartAuto(ctx context.Context) error {
	if ctx != nil {
		m.mu.Lock()
		m.baseCtx = ctx
		m.mu.Unlock()
	}
	list, err := m.st.ListTunnels()
	if err != nil {
		return err
	}
	for _, t := range list {
		if !t.AutoStart {
			continue
		}
		if err := m.startTunnel(t); err != nil {
			m.recordStartError(t.ID, err)
			log.Printf("tunnels: auto-start %q (%s) failed: %v", t.Name, t.ID, err)
		}
	}
	return nil
}

// Start launches the tunnel with id if it is not already running.
func (m *Manager) Start(id string) error {
	t, err := m.st.GetTunnel(id)
	if err != nil {
		if !errors.Is(err, store.ErrTunnelNotFound) {
			m.recordStartError(id, err)
		}
		return err
	}
	if err := m.startTunnel(*t); err != nil {
		m.recordStartError(id, err)
		return err
	}
	return nil
}

func (m *Manager) recordStartError(id string, err error) {
	if id == "" || err == nil {
		return
	}
	m.mu.Lock()
	if m.runs[id] == nil {
		m.status[id] = Status{State: StateError, LastError: err.Error()}
	}
	m.mu.Unlock()
}

func (m *Manager) startTunnel(t store.Tunnel) error {
	if err := t.NormalizeAndValidate(); err != nil {
		return err
	}
	m.mu.Lock()
	if m.runs[t.ID] != nil {
		m.mu.Unlock()
		return nil
	}
	m.nextGen++
	gen := m.nextGen
	ctx, cancel := context.WithCancel(m.baseCtx)
	run := &tunnelRun{gen: gen, cancel: cancel, done: make(chan struct{})}
	m.runs[t.ID] = run
	m.gens[t.ID] = gen
	m.status[t.ID] = Status{State: StateConnecting, StartedAt: m.now().UnixMilli()}
	m.mu.Unlock()

	go m.supervise(ctx, run, t)
	return nil
}

// Stop terminates a running tunnel and waits for its child process to exit.
func (m *Manager) Stop(id string) error {
	m.mu.Lock()
	run := m.runs[id]
	delete(m.runs, id)
	if run == nil {
		if _, ok := m.status[id]; ok {
			m.status[id] = Status{State: StateOff}
		}
		m.mu.Unlock()
		return nil
	}
	run.cancel()
	m.mu.Unlock()

	<-run.done
	m.mu.Lock()
	if m.gens[id] == run.gen {
		m.status[id] = Status{State: StateOff}
	}
	m.mu.Unlock()
	return nil
}

// Restart stops id if running, then starts it again from the latest store row.
func (m *Manager) Restart(id string) error {
	if err := m.Stop(id); err != nil {
		return err
	}
	return m.Start(id)
}

// StopAll cleanly stops every running tunnel and waits for all children.
func (m *Manager) StopAll() {
	m.mu.Lock()
	runs := make([]*tunnelRun, 0, len(m.runs))
	for id, run := range m.runs {
		runs = append(runs, run)
		delete(m.runs, id)
		m.status[id] = Status{State: StateOff}
	}
	m.mu.Unlock()

	for _, run := range runs {
		run.cancel()
	}
	for _, run := range runs {
		<-run.done
	}
}

// Status returns the current live status of one tunnel.
func (m *Manager) Status(id string) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.status[id]
	if !ok || st.State == "" {
		return Status{State: StateOff}
	}
	return st
}

// IsRunning reports whether id currently has an active supervisor loop.
func (m *Manager) IsRunning(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runs[id] != nil
}

// List returns every stored tunnel paired with its live status.
func (m *Manager) List() ([]ActiveTunnel, error) {
	list, err := m.st.ListTunnels()
	if err != nil {
		return nil, err
	}
	out := make([]ActiveTunnel, 0, len(list))
	for _, t := range list {
		out = append(out, ActiveTunnel{Tunnel: t, Status: m.Status(t.ID)})
	}
	return out, nil
}

// AllowedFor returns all configured tunnels authorized for repoKey or windowID,
// paired with their live status.
func (m *Manager) AllowedFor(repoKey, windowID string) ([]ActiveTunnel, error) {
	if repoKey == "" && windowID == "" {
		return nil, nil
	}
	list, err := m.st.ListTunnels()
	if err != nil {
		return nil, err
	}
	var out []ActiveTunnel
	for _, t := range list {
		if t.Matches(repoKey, windowID) {
			out = append(out, ActiveTunnel{Tunnel: t, Status: m.Status(t.ID)})
		}
	}
	return out, nil
}

// Delete stops a tunnel (if running), clears its live status, and removes it
// from the store.
func (m *Manager) Delete(id string) error {
	_ = m.Stop(id)
	err := m.st.DeleteTunnel(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.status, id)
	delete(m.gens, id)
	m.mu.Unlock()
	return nil
}

func (m *Manager) setStatus(id string, gen uint64, st Status) {
	m.mu.Lock()
	if m.gens[id] == gen {
		m.status[id] = st
	}
	m.mu.Unlock()
}

func (m *Manager) finishRun(id string, gen uint64, finalStatus Status) {
	m.mu.Lock()
	if run := m.runs[id]; run != nil && run.gen == gen {
		delete(m.runs, id)
	}
	if m.gens[id] == gen {
		m.status[id] = finalStatus
	}
	m.mu.Unlock()
}

func (m *Manager) supervise(ctx context.Context, run *tunnelRun, t store.Tunnel) {
	defer close(run.done)
	backoff := m.backoffMin
	for attempt := 0; ; attempt++ {
		stable, fatal, err := m.runAttempt(ctx, run.gen, t, attempt)
		if ctx.Err() != nil {
			m.finishRun(t.ID, run.gen, Status{State: StateOff})
			return
		}
		if fatal {
			m.finishRun(t.ID, run.gen, Status{State: StateError, LastError: errText(err)})
			return
		}
		if stable {
			backoff = m.backoffMin
		}
		m.setStatus(t.ID, run.gen, Status{
			State:     StateReconnecting,
			LastError: errText(err),
		})
		if !sleepCtx(ctx, backoff) {
			m.finishRun(t.ID, run.gen, Status{State: StateOff})
			return
		}
		backoff = nextBackoff(backoff, m.backoffMax)
	}
}

func (m *Manager) runAttempt(ctx context.Context, gen uint64, t store.Tunnel, attempt int) (stable, fatal bool, err error) {
	state := StateConnecting
	if attempt > 0 {
		state = StateReconnecting
	}
	startedAt := m.now().UnixMilli()
	m.setStatus(t.ID, gen, Status{State: state, StartedAt: startedAt})

	addr := fmt.Sprintf("127.0.0.1:%d", t.LocalPort)
	if m.probe != nil && m.probe(ctx, addr) == nil {
		return false, false, fmt.Errorf("local port %s is already in use", addr)
	}

	proc, err := m.runner.Start(ctx, SSHArgs(t))
	if err != nil {
		return false, isFatalStartErr(err), err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- proc.Wait() }()

	stable, err = m.monitorAttempt(ctx, gen, t, addr, startedAt, proc, waitCh)
	return stable, false, err
}

func (m *Manager) monitorAttempt(ctx context.Context, gen uint64, t store.Tunnel, addr string, startedAt int64, proc Process, waitCh <-chan error) (bool, error) {
	ticker := time.NewTicker(m.probeInterval)
	defer ticker.Stop()

	var connectedAt time.Time
	for {
		if connectedAt.IsZero() && m.probeOnce(ctx, addr) {
			connectedAt = m.now()
			m.setStatus(t.ID, gen, Status{
				State:       StateConnected,
				StartedAt:   startedAt,
				ConnectedAt: connectedAt.UnixMilli(),
			})
			ticker.Stop()
		}
		select {
		case err := <-waitCh:
			return !connectedAt.IsZero() && m.now().Sub(connectedAt) >= m.stabilityWindow, err
		case <-ctx.Done():
			_ = proc.Stop()
			<-waitCh
			return false, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (m *Manager) probeOnce(ctx context.Context, addr string) bool {
	if m.probe == nil {
		return true
	}
	return m.probe(ctx, addr) == nil
}

func isFatalStartErr(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, store.ErrBadTunnel)
}

func errText(err error) string {
	if err == nil {
		return "ssh exited unexpectedly"
	}
	return err.Error()
}

func nextBackoff(cur, max time.Duration) time.Duration {
	next := cur * 2
	if next > max {
		return max
	}
	return next
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
