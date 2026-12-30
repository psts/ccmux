package devhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"strconv"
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

// Forwarder manages host loopback listeners that relay connections from one
// sandboxed session to a same-window sibling workspace's dev server. Each
// (workspace, port) gets a host port of its own, chosen by the kernel
// (127.0.0.1:0) the first time. Resolving the sibling's Target per
// connection lets siblings start, restart, or switch between sandboxed and
// unsandboxed modes without restarting consumer sessions.
//
// The choice of host port is kept across daemon restarts (Restore): a
// running sandbox's bridge names the host port it was started with, and a
// daemon that chose again at every start would leave every such bridge
// pointing at nothing until someone restarted the session.
type Forwarder struct {
	resolve TargetFunc
	mu      sync.Mutex
	entries map[ForwardKey]*forwardEntry
	closed  bool
	// chosen is the host port of every key, listening now or not. Only
	// Prune forgets one: not a shutdown, not a listener that broke.
	chosen map[ForwardKey]int
	// save writes chosen where it outlives the daemon; nil keeps it in
	// memory only.
	save func(map[ForwardKey]int) error
}

// NewForwarder creates a sibling-port forwarder backed by resolve.
func NewForwarder(resolve TargetFunc) *Forwarder {
	return &Forwarder{
		resolve: resolve,
		entries: map[ForwardKey]*forwardEntry{},
		chosen:  map[ForwardKey]int{},
	}
}

// Restore gives the forwarder the choices an earlier daemon saved, opens
// each of them again on the same host port, and has every later change
// written with save. A saved port that cannot be opened (another program
// took it meanwhile) is logged and left closed: Lookup then finds nothing
// for it, so the sessions that used it read stale, and the next Ensure
// chooses a new port.
func (f *Forwarder) Restore(saved map[ForwardKey]int, save func(map[ForwardKey]int) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.save = save
	if f.closed {
		return
	}
	for key, hostPort := range saved {
		if key.WorkspaceID == "" || !validPort(key.Port) || !validPort(hostPort) {
			continue
		}
		f.chosen[key] = hostPort
		if _, open := f.entries[key]; open {
			continue
		}
		ln, err := listenLoopback(hostPort)
		if err != nil {
			log.Printf("devhost forwarder: host port %d of %s:%d was not opened again, so a running sandbox that uses it reaches nothing until it is restarted: %v", hostPort, key.WorkspaceID, key.Port, err)
			continue
		}
		f.entries[key] = &forwardEntry{ln: ln, hostPort: hostPort}
		go f.serve(ln, key)
	}
}

func validPort(port int) bool { return port >= 1 && port <= 65535 }

// listenLoopback listens on 127.0.0.1:port; 0 lets the kernel choose.
func listenLoopback(port int) (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

// Ensure returns the host loopback port of (wsID, port), opening its
// listener if there is none: on the port chosen before when it is still
// free, else on a new one.
func (f *Forwarder) Ensure(wsID string, port int) (int, error) {
	if wsID == "" || !validPort(port) {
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
	ln, err := f.listenFor(key)
	if err != nil {
		return 0, err
	}
	hostPort := ln.Addr().(*net.TCPAddr).Port
	f.entries[key] = &forwardEntry{ln: ln, hostPort: hostPort}
	go f.serve(ln, key)
	if f.chosen[key] != hostPort {
		f.chosen[key] = hostPort
		f.persist()
	}
	return hostPort, nil
}

// listenFor opens key's listener on the port chosen before, or on a new one
// when there is none or it is taken. Under the lock.
func (f *Forwarder) listenFor(key ForwardKey) (net.Listener, error) {
	if before := f.chosen[key]; before != 0 {
		if ln, err := listenLoopback(before); err == nil {
			return ln, nil
		}
	}
	return listenLoopback(0)
}

// persist writes the choices with save. Under the lock, so two saves land
// in the order they were made. A failed save is logged: the choice still
// holds for this daemon's life.
func (f *Forwarder) persist() {
	if f.save == nil {
		return
	}
	if err := f.save(maps.Clone(f.chosen)); err != nil {
		log.Printf("devhost forwarder: host ports not saved, a daemon restart may choose others: %v", err)
	}
}

// Lookup returns the host loopback port (wsID, port) is listening on now,
// without creating a listener.
func (f *Forwarder) Lookup(wsID string, port int) (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[ForwardKey{WorkspaceID: wsID, Port: port}]
	if !ok {
		return 0, false
	}
	return e.hostPort, true
}

// Prune closes and forgets every key not present in keep: its listener and
// its saved choice.
func (f *Forwarder) Prune(keep map[ForwardKey]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, e := range f.entries {
		if !keep[k] {
			_ = e.ln.Close()
			delete(f.entries, k)
		}
	}
	forgot := false
	for k := range f.chosen {
		if !keep[k] {
			delete(f.chosen, k)
			forgot = true
		}
	}
	if forgot {
		f.persist()
	}
}

// Close shuts down every managed listener. The choices stay saved: the next
// daemon opens the same ports again.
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
