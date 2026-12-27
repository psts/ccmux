package devhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"sync"
	"time"
)

// ForwardKey identifies one sibling workspace's exposed hostname port.
type ForwardKey struct {
	WorkspaceID string
	Port        int
}

// TargetFunc resolves a sibling workspace and port to its current Target
// (either host 127.0.0.1:<port> or an active sandbox dev-mux.sock relay).
type TargetFunc func(wsID string, port int) Target

type forwardEntry struct {
	ln       net.Listener
	hostPort int
}

// Forwarder manages ephemeral host loopback listeners (127.0.0.1:0) that relay
// connections from one sandboxed session to a same-window sibling workspace's
// dev server. Resolving the sibling's Target per connection lets siblings
// start, restart, or switch between sandboxed and unsandboxed modes without
// restarting consumer sessions.
type Forwarder struct {
	resolve TargetFunc
	mu      sync.Mutex
	entries map[ForwardKey]*forwardEntry
	closed  bool
}

// NewForwarder creates a sibling-port forwarder backed by resolve.
func NewForwarder(resolve TargetFunc) *Forwarder {
	return &Forwarder{
		resolve: resolve,
		entries: map[ForwardKey]*forwardEntry{},
	}
}

// Ensure returns the ephemeral host loopback port allocated for (wsID, port),
// binding a new 127.0.0.1:0 listener if one does not exist yet.
func (f *Forwarder) Ensure(wsID string, port int) (int, error) {
	if wsID == "" || port < 1 || port > 65535 {
		return 0, fmt.Errorf("devhost forwarder: invalid target (%q, %d)", wsID, port)
	}
	key := ForwardKey{WorkspaceID: wsID, Port: port}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, errors.New("devhost forwarder: closed")
	}
	if e, ok := f.entries[key]; ok {
		return e.hostPort, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	hostPort := ln.Addr().(*net.TCPAddr).Port
	f.entries[key] = &forwardEntry{ln: ln, hostPort: hostPort}
	go f.serve(ln, key)
	return hostPort, nil
}

// Lookup returns the already-allocated host loopback port for (wsID, port)
// without creating a new listener.
func (f *Forwarder) Lookup(wsID string, port int) (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[ForwardKey{WorkspaceID: wsID, Port: port}]
	if !ok {
		return 0, false
	}
	return e.hostPort, true
}

// Prune closes and removes any listeners not present in keep.
func (f *Forwarder) Prune(keep map[ForwardKey]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, e := range f.entries {
		if !keep[k] {
			_ = e.ln.Close()
			delete(f.entries, k)
		}
	}
}

// Close shuts down every managed listener.
func (f *Forwarder) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	var errs []error
	for k, e := range f.entries {
		if err := e.ln.Close(); err != nil {
			errs = append(errs, err)
		}
		delete(f.entries, k)
	}
	return errors.Join(errs...)
}

func (f *Forwarder) serve(ln net.Listener, key ForwardKey) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if f.handleAcceptErr(ln, key, err) {
				return
			}
			continue
		}
		go f.handleConn(conn, key)
	}
}

func (f *Forwarder) handleAcceptErr(ln net.Listener, key ForwardKey, err error) bool {
	if errors.Is(err, net.ErrClosed) || f.isClosed() {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		time.Sleep(50 * time.Millisecond)
		return false
	}
	log.Printf("devhost forwarder: accept on %s:%d failed: %v", key.WorkspaceID, key.Port, err)
	_ = ln.Close()
	f.mu.Lock()
	if cur, ok := f.entries[key]; ok && cur.ln == ln {
		delete(f.entries, key)
	}
	f.mu.Unlock()
	return true
}

func (f *Forwarder) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

func (f *Forwarder) handleConn(client net.Conn, key ForwardKey) {
	defer client.Close()
	if f.resolve == nil {
		return
	}
	target := f.resolve(key.WorkspaceID, key.Port)
	if target.IsHeld() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	upstream, err := DialTarget(ctx, target)
	cancel()
	if err != nil {
		return
	}
	defer upstream.Close()
	pipeBidirectional(client, upstream)
}

type closeWriter interface {
	CloseWrite() error
}

func pipeBidirectional(a, b net.Conn) {
	done := make(chan struct{}, 2)
	copyDir := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go copyDir(b, a)
	go copyDir(a, b)
	<-done
	<-done
}
