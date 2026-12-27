package devhost

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/certmagic"
	"github.com/libdns/cloudflare"
)

// State is the manager surface the devhost server reconciles against.
// *manager.Manager satisfies it.
type State interface {
	DevDomain() string
	CloudflareToken() string
	TailscaleAuthKey() string
	LensHostname() string
	AllHostnames() map[string]int
	TaskRoutes() map[string]int
	StampHostnameRuntime(urlFor func(name string) string, listeningFor func(port int) bool)
}

// TargetState is an optional extension of State for backends that resolve
// hostnames to rich Targets (including in-sandbox dev-mux.sock relays) and
// probe each hostname through its resolved Target.
type TargetState interface {
	AllHostnameTargets() map[string]Target
	StampHostnameTargetRuntime(urlFor func(name string) string, listeningFor func(name string, target Target) bool)
}

// Server owns dev-hostname serving: it rebuilds the routing table from manager
// state on every Refresh and reconciles the active serving mode — a certmagic
// wildcard cert dispatched by SNI on the daemon's tsnet listener when a dev
// domain is configured, per-hostname tsnet nodes otherwise.
type Server struct {
	ctx      context.Context
	state    State
	dataDir  string     // certmagic storage + fallback tsnet node state live here
	tsSuffix string     // the tailnet's MagicDNS suffix (e.g. tailb9053d.ts.net)
	selfIP   netip.Addr // the daemon node's tailnet IPv4 — the A-record target

	// ownsDNS reports whether THIS daemon is the one allowed to write the
	// wildcard A record for the dev domain. See ensureDNSLocked.
	ownsDNS func() bool

	table      atomic.Pointer[Table]
	domain     atomic.Pointer[string] // "" = ts.net fallback mode
	lensHost   atomic.Pointer[string] // full host serving the web lens ("" = off)
	certStatus atomic.Pointer[string]
	refreshGen atomic.Uint64
	// magicCfg is the handshake-path view of the active certmagic config (nil
	// in fallback mode); separate from s.magic so TLS never takes s.mu.
	magicCfg atomic.Pointer[certmagic.Config]

	mu       sync.Mutex // guards reconcile state below (never taken on the request path)
	magic    *magicState
	nodes    map[string]*fallbackNode
	dnsKey   string        // (domain, token, ip) of the last successful A-record assert
	dnsAt    time.Time     // when that assert landed — see dnsEvery
	dnsEvery time.Duration // how stale an assert may get before a rewrite (0 = DNSReassertInterval)
	dnsMuted bool          // a "not the DNS owner" skip was already logged
	// newNode / newDNS are s.startNode and the Cloudflare provider in
	// production; fakes in tests (reconcile logic must never dial the
	// Tailscale control plane or the Cloudflare API).
	newNode func(name, authKey string) nodeHandle
	newDNS  func(token string) dnsProvider
}

// NewServer builds a devhost server. Call Refresh once at startup (after the
// daemon's tsnet node is up) and wire manager.OnDevhostChange to Refresh.
//
// ownsDNS decides whether this daemon writes the dev domain's wildcard A record.
// It is a func, not a bool, because the answer changes while the daemon runs: a
// member host answers "no" the moment a hub appears on the tailnet. Passing
// `func() bool { return true }` is the single-daemon answer.
func NewServer(ctx context.Context, state State, dataDir, tsSuffix string, selfIP netip.Addr, ownsDNS func() bool) *Server {
	s := &Server{ctx: ctx, state: state, dataDir: dataDir, tsSuffix: tsSuffix, selfIP: selfIP,
		ownsDNS: ownsDNS, nodes: map[string]*fallbackNode{}}
	s.newNode = s.startNode
	s.newDNS = func(token string) dnsProvider { return &cloudflare.Provider{APIToken: token} }
	empty, unset := "", "unset"
	s.table.Store(NewTable(nil))
	s.domain.Store(&empty)
	s.lensHost.Store(&empty)
	s.certStatus.Store(&unset)
	return s
}

// Refresh re-reads manager state and reconciles: routing table, serving mode,
// certs, fallback nodes, and the runtime URL/Listening stamps. Safe to call
// from any goroutine; mutations arrive here via manager.OnDevhostChange.
func (s *Server) Refresh() {
	s.mu.Lock()
	s.refreshGen.Add(1)
	targets := s.readTargets()
	domain := strings.ToLower(strings.TrimSpace(s.state.DevDomain()))
	lens, table := s.buildTable(targets, domain)
	s.table.Store(table)
	s.domain.Store(&domain)
	s.lensHost.Store(&lens)
	if domain != "" {
		token := s.state.CloudflareToken()
		s.ensureCertLocked(domain, token)
		s.ensureDNSLocked(domain, token)
		s.stopNodesLocked()
	} else {
		s.teardownMagicLocked()
		s.reconcileNodesLocked(targets)
	}
	s.mu.Unlock()
	s.stampRuntimeOnly()
}

func (s *Server) readTargets() map[string]Target {
	if ts, ok := s.state.(TargetState); ok {
		return ts.AllHostnameTargets()
	}
	names := s.state.AllHostnames()
	out := make(map[string]Target, len(names))
	for name, port := range names {
		out[name] = Target{Port: port}
	}
	return out
}

func (s *Server) buildTable(targets map[string]Target, domain string) (string, *Table) {
	suffix := domain
	if suffix == "" {
		suffix = s.tsSuffix
	}
	byHost := make(map[string]Target, len(targets))
	for name, target := range targets {
		byHost[name+"."+suffix] = target
	}
	// The reserved lens alias only exists in custom-domain mode — the ts.net
	// fallback already serves the lens at the daemon node's own name.
	lens := ""
	if label := strings.ToLower(strings.TrimSpace(s.state.LensHostname())); label != "" && domain != "" {
		lens = label + "." + domain
	}
	if domain != "" {
		addTaskRoutes(byHost, s.state.TaskRoutes(), domain, lens)
	}
	return lens, NewTargetTable(byHost)
}

// addTaskRoutes adds the task workers' own servers to the routing table.
// Custom-domain mode only: the wildcard cert and DNS record already cover any
// name there, while in the ts.net fallback every name is a tailnet node of its
// own, too much to register and remove for each task. A session's name, or
// the lens, keeps a name a task route also claims.
func addTaskRoutes(byHost map[string]Target, routes map[string]int, domain, lens string) {
	for name, port := range routes {
		host := name + "." + domain
		if _, taken := byHost[host]; taken || host == lens {
			continue
		}
		byHost[host] = Target{Port: port}
	}
}

// CertStatus reports the wildcard-cert lifecycle for the settings UI:
// unset | pending | ready | error: <cause>.
func (s *Server) CertStatus() string {
	if *s.domain.Load() == "" {
		return "unset"
	}
	return *s.certStatus.Load()
}

// urlFor maps a bare hostname label to its https URL under the active mode.
func (s *Server) urlFor(name string) string {
	suffix := *s.domain.Load()
	if suffix == "" {
		suffix = s.tsSuffix
	}
	return "https://" + name + "." + suffix
}

// probe reports whether a local port currently accepts TCP connections.
func probe(port int) bool {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func (s *Server) stampRuntime() {
	if ts, ok := s.state.(TargetState); ok {
		s.refreshTableOnly(ts)
		ts.StampHostnameTargetRuntime(s.urlFor, func(_ string, target Target) bool {
			return ProbeTarget(target)
		})
		return
	}
	s.state.StampHostnameRuntime(s.urlFor, probe)
}

func (s *Server) stampRuntimeOnly() {
	if ts, ok := s.state.(TargetState); ok {
		ts.StampHostnameTargetRuntime(s.urlFor, func(_ string, target Target) bool {
			return ProbeTarget(target)
		})
		return
	}
	s.state.StampHostnameRuntime(s.urlFor, probe)
}

// refreshTableOnly updates the lock-free routing table if any hostname's
// resolved Target changed (e.g. a co-worker started a server on a mapped port
// or a host fallback listener came up) without re-running cert/DNS reconcile.
// Guards against overwriting a concurrent Refresh() via refreshGen.
func (s *Server) refreshTableOnly(ts TargetState) {
	gen := s.refreshGen.Load()
	targets := ts.AllHostnameTargets()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refreshGen.Load() != gen {
		return
	}
	domain := *s.domain.Load()
	_, next := s.buildTable(targets, domain)
	if !next.Equal(s.table.Load()) {
		s.table.Store(next)
	}
}

// StartProbe re-stamps the Listening bits on an interval (the stamp only
// broadcasts when something changed, so quiet ticks are free). Mirrors the
// git collector's polling loop.
func (s *Server) StartProbe(interval time.Duration) {
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-t.C:
				if len(s.state.AllHostnames()) > 0 {
					s.stampRuntime()
				}
			}
		}
	}()
}

// StartDNSHeal re-runs the reconcile so the DNS owner rewrites its wildcard A
// record every `every`. Refresh is otherwise only called on a settings,
// hostname or listener change, which is why a record another daemon stomped
// used to stay stomped until someone restarted the owner. Everything Refresh touches is keyed and
// idempotent, so a quiet cycle does no work.
func (s *Server) StartDNSHeal(every time.Duration) {
	s.mu.Lock()
	s.dnsEvery = every
	s.mu.Unlock()
	go func() {
		// Half the interval, so a tick reliably finds the last assert stale.
		// Ticking AT the interval never does: the assert is stamped when the
		// tick fires, leaving every later tick a hair too early and halving the
		// real heal rate.
		t := time.NewTicker(every / 2)
		defer t.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-t.C:
				s.Refresh()
			}
		}
	}()
}
