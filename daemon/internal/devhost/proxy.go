package devhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type targetKey struct{}

// DialDevMux opens a connection through an in-sandbox dev-mux.sock Unix relay
// to 127.0.0.1:<targetPort> inside the sandbox's network namespace.
func DialDevMux(ctx context.Context, socketPath string, targetPort int) (net.Conn, error) {
	if targetPort < 1 || targetPort > 65535 {
		return nil, fmt.Errorf("devmux: target port out of range: %d", targetPort)
	}
	conn, err := dialDevMuxUnix(ctx, socketPath)
	if err != nil {
		return nil, err
	}
	deadline, hasDeadline := ctx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(5 * time.Second)
	}
	_ = conn.SetWriteDeadline(deadline)
	_, err = fmt.Fprintf(conn, "%d\n", targetPort)
	_ = conn.SetWriteDeadline(time.Time{})
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// DialTarget connects to target: either directly to 127.0.0.1:Port or via
// target.UnixSocket (dev-mux.sock) to target.TargetPort inside a sandbox.
func DialTarget(ctx context.Context, target Target) (net.Conn, error) {
	if target.IsHeld() {
		return nil, errors.New("devhost: target port is held by another workspace")
	}
	if target.UnixSocket != "" {
		return DialDevMux(ctx, target.UnixSocket, target.TargetPort)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(target.Port))
}

// ProbeTarget reports whether target currently accepts connections.
func ProbeTarget(target Target) bool {
	if target.IsHeld() {
		return false
	}
	if target.UnixSocket == "" {
		return probe(target.Port)
	}
	return probeDevMux(target.UnixSocket, target.TargetPort)
}

func probeDevMux(socketPath string, port int) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	conn, err := DialDevMux(ctx, socketPath, port)
	if err != nil {
		return false
	}
	defer conn.Close()
	// If nothing listens on 127.0.0.1:<port> inside the sandbox, devmux.mjs
	// gets loopback ECONNREFUSED within ~1ms and closes the Unix socket.
	// If a server accepted the connection, it either sends bytes immediately
	// or waits for a client request until our short read deadline fires.
	_ = conn.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	var b [1]byte
	n, err := conn.Read(b[:])
	if n > 0 {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// WithTarget names the Target a request made with ctx goes to, for a
// NewTargetTransport to dial.
func WithTarget(ctx context.Context, target Target) context.Context {
	return context.WithValue(ctx, targetKey{}, target)
}

// TargetURL is the address a reverse proxy sends a request for target to.
func TargetURL(target Target) *url.URL {
	return &url.URL{Scheme: "http", Host: targetUpstreamHost(target)}
}

func targetUpstreamHost(t Target) string {
	if t.UnixSocket == "" {
		return "127.0.0.1:" + strconv.Itoa(t.Port)
	}
	sum := sha256.Sum256([]byte(t.UnixSocket))
	return fmt.Sprintf("devmux-%s:%d", hex.EncodeToString(sum[:6]), t.TargetPort)
}

// NewTargetTransport dials the Target of a request's context (WithTarget),
// whatever address the request names. Without one it dials that address.
func NewTargetTransport() *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	// Every target is on this machine. Through a proxy from the environment,
	// two targets would share its pooled connections and get each other's
	// answers.
	tr.Proxy = nil
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if target, ok := ctx.Value(targetKey{}).(Target); ok {
			return DialTarget(ctx, target)
		}
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	return tr
}

// Handler wraps next with dev-hostname dispatch: a Host in the routing table
// reverse-proxies to its Target (local loopback port or sandbox dev-mux.sock);
// an unrouted host under the dev domain gets a friendly 404 (so a typo doesn't
// land on the ccmux web lens); anything else falls through to next (the daemon
// API + web lens).
func (s *Server) Handler(next http.Handler) http.Handler {
	proxy := &httputil.ReverseProxy{
		Transport: NewTargetTransport(),
		Rewrite: func(pr *httputil.ProxyRequest) {
			target := pr.In.Context().Value(targetKey{}).(Target)
			pr.SetURL(TargetURL(target))
			pr.SetXForwarded()
			pr.Out.Host = pr.In.Host // dev servers vhost on the public name
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, fmt.Sprintf("ccmux devhost: %s is mapped but its dev server isn't answering (%v)", r.Host, err), http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The lens alias is RESERVED: checked before the workspace table so a
		// later workspace claim can never shadow the settings UI you'd need to
		// fix the collision (the manager rejects such claims anyway).
		if lh := *s.lensHost.Load(); lh != "" && normalizeHost(r.Host) == lh {
			next.ServeHTTP(w, r)
			return
		}
		if target, ok := s.table.Load().RouteTarget(r.Host); ok {
			// Port 0 (with no UnixSocket) = mapped, but another workspace's pane
			// holds the port. Refuse rather than serve that workspace's app.
			if target.IsHeld() {
				http.Error(w, fmt.Sprintf("ccmux devhost: %s is mapped, but its port is held by another workspace's dev server — see the hostname's context menu", r.Host), http.StatusServiceUnavailable)
				return
			}
			proxy.ServeHTTP(w, r.WithContext(WithTarget(r.Context(), target)))
			return
		}
		if s.underDevDomain(r.Host) {
			s.unknownHost(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// underDevDomain reports whether host is inside the configured dev domain
// (always false in ts.net fallback mode — there, unrouted names never reach us).
func (s *Server) underDevDomain(host string) bool {
	domain := *s.domain.Load()
	return domain != "" && strings.HasSuffix(normalizeHost(host), "."+domain)
}

func (s *Server) unknownHost(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprintf(w, "ccmux devhost: no workspace maps %s\n\nknown hostnames:\n", r.Host)
	for _, h := range s.table.Load().Hosts() {
		fmt.Fprintf(w, "  https://%s\n", h)
	}
}
