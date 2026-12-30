package devhost

import (
	"context"
	"errors"
	"log"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Relay makes a walled task builder's own test servers answer on this host.
//
// Each part of a task has ports of its own, unique on this host
// (taskq.PartRoutes), and its hostnames route to 127.0.0.1:<port>. A walled
// builder's server listens in its sandbox's own network, so nothing on the
// host is behind that address: neither the person's browser nor a teammate
// reaches it. For each such port the relay listens on 127.0.0.1:<port> and
// carries every connection through the builder's dev-mux.sock to the same
// port inside. The task's hostnames then work as they are, and a teammate
// needs only the port in its own sandbox's allowed loopback ports.
//
// Loopback only, never every interface: a half-built server is not for the
// network. A builder that runs open gets no listener: its own server needs
// the port.
type Relay struct {
	mu     sync.Mutex
	open   map[int]*relayEntry
	taken  map[int]bool // ports another program holds, each logged once
	closed bool
}

type relayEntry struct {
	ln net.Listener
	// socket is the dev-mux.sock connections go through now. A part built
	// again by a new session keeps its port and changes this.
	socket string
}

// NewRelay makes a relay with no listeners.
func NewRelay() *Relay {
	return &Relay{open: map[int]*relayEntry{}, taken: map[int]bool{}}
}

// Reconcile makes the listeners what want says: port -> the dev-mux.sock of
// the sandbox whose server it is. A port not in want is closed, a new one is
// opened, and one that stays keeps its listener. A port another program
// holds is logged once and skipped, and tried again at every later call.
// The caller sends the whole truth each time, so a relay made by a daemon
// that just started is put right by its first call.
func (r *Relay) Reconcile(want map[int]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	for port, e := range r.open {
		if _, keep := want[port]; !keep {
			_ = e.ln.Close()
			delete(r.open, port)
		}
	}
	for port := range r.taken {
		if _, still := want[port]; !still {
			delete(r.taken, port)
		}
	}
	for port, socket := range want {
		if e, ok := r.open[port]; ok {
			e.socket = socket
			continue
		}
		r.listen(port, socket)
	}
}

// listen opens the listener of one port. Under the lock.
func (r *Relay) listen(port int, socket string) {
	if port < 1 || port > 65535 || socket == "" {
		return
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		if !r.taken[port] {
			log.Printf("devhost relay: %s is not relayed into its builder's sandbox, the port is taken or cannot be bound; tried again every pass: %v", addr, err)
			r.taken[port] = true
		}
		return
	}
	delete(r.taken, port)
	r.open[port] = &relayEntry{ln: ln, socket: socket}
	go r.serve(ln, port)
}

// Ports is the ports the relay listens on now, in order.
func (r *Relay) Ports() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]int, 0, len(r.open))
	for port := range r.open {
		out = append(out, port)
	}
	sort.Ints(out)
	return out
}

// Close closes every listener; later calls of Reconcile open none.
func (r *Relay) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	var errs []error
	for port, e := range r.open {
		if err := e.ln.Close(); err != nil {
			errs = append(errs, err)
		}
		delete(r.open, port)
	}
	return errors.Join(errs...)
}

func (r *Relay) serve(ln net.Listener, port int) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if r.acceptFailed(ln, port, err) {
				return
			}
			continue
		}
		go r.handle(conn, ln, port)
	}
}

// acceptFailed reports whether the listener is done for: closed by
// Reconcile or Close, or broken. A broken one is forgotten, so the next
// pass opens it again.
func (r *Relay) acceptFailed(ln net.Listener, port int, err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		time.Sleep(50 * time.Millisecond)
		return false
	}
	if !errors.Is(err, net.ErrClosed) {
		log.Printf("devhost relay: accept on 127.0.0.1:%d failed, the listener is opened again at the next pass: %v", port, err)
		_ = ln.Close()
	}
	r.mu.Lock()
	if e, ok := r.open[port]; ok && e.ln == ln {
		delete(r.open, port)
	}
	r.mu.Unlock()
	return true
}

// socketOf is where port's connections go now; "" when ln is no longer the
// port's listener.
func (r *Relay) socketOf(ln net.Listener, port int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.open[port]; ok && e.ln == ln {
		return e.socket
	}
	return ""
}

func (r *Relay) handle(client net.Conn, ln net.Listener, port int) {
	defer client.Close()
	socket := r.socketOf(ln, port)
	if socket == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	upstream, err := DialDevMux(ctx, socket, port)
	cancel()
	if err != nil {
		return // no sandbox behind it now (asleep, between two starts)
	}
	defer upstream.Close()
	pipeBidirectional(client, upstream)
}
