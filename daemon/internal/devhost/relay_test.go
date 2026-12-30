package devhost

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSandbox stands for one walled builder: a dev-mux.sock that takes the
// port asked for and, whatever it is, answers from the builder's one server.
// The test and the "sandbox" share a network, so the server inside cannot
// hold the very port the relay listens on, as it does behind real walls.
type fakeSandbox struct {
	sock  string
	mu    sync.Mutex
	asked []int
}

func newFakeSandbox(t *testing.T, says string) *fakeSandbox {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, says) }))
	t.Cleanup(srv.Close)
	dir, err := os.MkdirTemp("", "dh-relay-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	fs := &fakeSandbox{sock: filepath.Join(dir, "dev-mux.sock")}
	ln, err := net.Listen("unix", fs.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go fs.serve(c, srv.Listener.Addr().String())
		}
	}()
	return fs
}

func (fs *fakeSandbox) serve(c net.Conn, backend string) {
	defer c.Close()
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		return
	}
	port, _ := strconv.Atoi(strings.TrimSpace(line))
	fs.mu.Lock()
	fs.asked = append(fs.asked, port)
	fs.mu.Unlock()
	up, err := net.Dial("tcp", backend)
	if err != nil {
		return
	}
	defer up.Close()
	go io.Copy(up, br)
	io.Copy(c, up)
}

func (fs *fakeSandbox) lastAsked() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.asked) == 0 {
		return 0
	}
	return fs.asked[len(fs.asked)-1]
}

func getPort(port int) (string, error) {
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// A walled builder's server answers on this host's own port: the relay
// listens there and carries each connection through the builder's dev-mux
// socket to the same port inside. It goes when the part closes, and a new
// daemon puts it back.
func TestRelayCarriesAHostPortIntoItsSandbox(t *testing.T) {
	app := newFakeSandbox(t, "from-app")
	port := freePort(t)
	r := NewRelay()
	defer r.Close()
	r.Reconcile(map[int]string{port: app.sock})
	if got, err := getPort(port); err != nil || got != "from-app" {
		t.Fatalf("through the relay: %q %v", got, err)
	}
	if app.lastAsked() != port {
		t.Fatalf("the sandbox was asked for port %d, want the same port %d inside", app.lastAsked(), port)
	}
	if !slices.Equal(r.Ports(), []int{port}) {
		t.Fatalf("Ports = %v", r.Ports())
	}
	// The same pass again changes nothing: the listener is not bound twice.
	r.Reconcile(map[int]string{port: app.sock})
	if got, err := getPort(port); err != nil || got != "from-app" {
		t.Fatalf("after a second pass: %q %v", got, err)
	}

	// The part is built again by a new session: same port, another sandbox.
	again := newFakeSandbox(t, "from-app-again")
	r.Reconcile(map[int]string{port: again.sock})
	if got, err := getPort(port); err != nil || got != "from-app-again" {
		t.Fatalf("after its session changed: %q %v", got, err)
	}

	// The part closes: the port is free again for whoever needs it.
	r.Reconcile(map[int]string{})
	if _, err := getPort(port); err == nil {
		t.Fatal("the listener stayed after its part closed")
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("the port is not free after its part closed: %v", err)
	}
	ln.Close()

	// A daemon restart: a new relay, and its first pass puts the listener back.
	r.Close()
	fresh := NewRelay()
	defer fresh.Close()
	fresh.Reconcile(map[int]string{port: again.sock})
	if got, err := getPort(port); err != nil || got != "from-app-again" {
		t.Fatalf("after a restart: %q %v", got, err)
	}
}

// Loopback only: a builder's half-built server is never on the network.
func TestRelayListensOnLoopbackOnly(t *testing.T) {
	app := newFakeSandbox(t, "x")
	port := freePort(t)
	r := NewRelay()
	defer r.Close()
	r.Reconcile(map[int]string{port: app.sock})
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip("interfaces not listed")
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.IsLoopback() || n.IP.To4() == nil {
			continue
		}
		c, err := net.DialTimeout("tcp", net.JoinHostPort(n.IP.String(), strconv.Itoa(port)), time.Second)
		if err == nil {
			c.Close()
			t.Fatalf("the relay answers on %s", n.IP)
		}
	}
}

// A port another program holds is logged once and skipped; the rest of the
// pass goes on, and the port is taken when it comes free.
func TestRelaySkipsATakenPortAndSaysSoOnce(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	app := newFakeSandbox(t, "from-app")
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	taken, free := other.Addr().(*net.TCPAddr).Port, freePort(t)

	r := NewRelay()
	defer r.Close()
	want := map[int]string{taken: app.sock, free: app.sock}
	for range 3 {
		r.Reconcile(want)
	}
	if !slices.Equal(r.Ports(), []int{free}) {
		t.Fatalf("Ports = %v, want only the free one %d", r.Ports(), free)
	}
	if got, err := getPort(free); err != nil || got != "from-app" {
		t.Fatalf("the free port beside a taken one: %q %v", got, err)
	}
	if n := strings.Count(logged.String(), fmt.Sprintf("devhost relay: 127.0.0.1:%d is not relayed", taken)); n != 1 {
		t.Fatalf("the taken port was logged %d times, want once:\n%s", n, logged.String())
	}
	other.Close()
	r.Reconcile(want)
	if got, err := getPort(taken); err != nil || got != "from-app" {
		t.Fatalf("the port, once free: %q %v", got, err)
	}
}

// A sandbox that is not there (asleep, or between two starts) closes the
// connection; the listener stays for when it is back.
func TestRelayWithNoSandboxBehindItClosesTheConnection(t *testing.T) {
	port := freePort(t)
	r := NewRelay()
	defer r.Close()
	r.Reconcile(map[int]string{port: filepath.Join(t.TempDir(), "no-such.sock")})
	if _, err := getPort(port); err == nil {
		t.Fatal("an answer with no sandbox behind the relay")
	}
	if !slices.Equal(r.Ports(), []int{port}) {
		t.Fatalf("the listener went with a failed connection: %v", r.Ports())
	}
}

// forwardBook is a forwarder's saved choices as the daemon's database would
// keep them.
type forwardBook struct {
	mu    sync.Mutex
	saved map[ForwardKey]int
	saves int
}

func (b *forwardBook) save(m map[ForwardKey]int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.saved = map[ForwardKey]int{}
	for k, v := range m {
		b.saved[k] = v
	}
	b.saves++
	return nil
}

func (b *forwardBook) load() map[ForwardKey]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[ForwardKey]int{}
	for k, v := range b.saved {
		out[k] = v
	}
	return out
}

// A sandbox that runs across a daemon restart still points at the host port
// it was started with: the forwarder keeps its choices and a new daemon
// opens the same ports again, before any session asks.
func TestForwarderKeepsItsHostPortsAcrossARestart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "from-backend") }))
	defer srv.Close()
	backend := serverPort(t, srv)
	resolve := func(wsID string, port int) Target {
		if wsID == "ws-back" && port == 8008 {
			return Target{Port: backend}
		}
		return Target{}
	}
	book := &forwardBook{}

	first := NewForwarder(resolve)
	first.Restore(book.load(), book.save)
	hostPort, err := first.Ensure("ws-back", 8008)
	if err != nil {
		t.Fatal(err)
	}
	other, err := first.Ensure("ws-back", 8009)
	if err != nil {
		t.Fatal(err)
	}
	if book.load()[ForwardKey{"ws-back", 8008}] != hostPort || book.load()[ForwardKey{"ws-back", 8009}] != other {
		t.Fatalf("choices not saved: %v", book.load())
	}
	saves := book.saves
	if again, _ := first.Ensure("ws-back", 8008); again != hostPort || book.saves != saves {
		t.Fatalf("a second Ensure chose again or saved again: %d, %d saves", again, book.saves-saves)
	}
	// The daemon stops. Closing is not forgetting.
	first.Close()
	if len(book.load()) != 2 {
		t.Fatalf("a shutdown erased the saved choices: %v", book.load())
	}

	second := NewForwarder(resolve)
	defer second.Close()
	second.Restore(book.load(), book.save)
	// Before any session's spec is built: the port answers, and Lookup (what
	// a session's signature hashes) gives it, so no session reads stale.
	if got, ok := second.Lookup("ws-back", 8008); !ok || got != hostPort {
		t.Fatalf("Lookup after a restart = (%d, %v), want (%d, true)", got, ok, hostPort)
	}
	if got, err := getPort(hostPort); err != nil || got != "from-backend" {
		t.Fatalf("the old host port after a restart: %q %v", got, err)
	}
	if got, err := second.Ensure("ws-back", 8008); err != nil || got != hostPort {
		t.Fatalf("Ensure after a restart = (%d, %v), want the same %d", got, err, hostPort)
	}

	// A hostname that is gone is pruned, and only then forgotten.
	second.Prune(map[ForwardKey]bool{{"ws-back", 8008}: true})
	if _, kept := book.load()[ForwardKey{"ws-back", 8009}]; kept || len(book.load()) != 1 {
		t.Fatalf("after a prune the book holds %v, want only 8008", book.load())
	}
}

// A saved port another program took meanwhile: nothing answers for it until
// a session asks, which gets a new port (and the old sandbox reads stale).
func TestForwarderChoosesAgainWhenItsSavedPortIsTaken(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	squatter, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer squatter.Close()
	taken := squatter.Addr().(*net.TCPAddr).Port
	book := &forwardBook{saved: map[ForwardKey]int{{"ws-back", 8008}: taken}}

	f := NewForwarder(func(string, int) Target { return Target{} })
	defer f.Close()
	f.Restore(book.load(), book.save)
	if _, ok := f.Lookup("ws-back", 8008); ok {
		t.Fatal("Lookup gives a port the forwarder does not hold")
	}
	if !strings.Contains(logged.String(), strconv.Itoa(taken)) {
		t.Fatalf("a saved port that could not be opened again was not logged:\n%s", logged.String())
	}
	if book.load()[ForwardKey{"ws-back", 8008}] != taken {
		t.Fatalf("a failed reopen erased the choice: %v", book.load())
	}
	got, err := f.Ensure("ws-back", 8008)
	if err != nil || got == taken || got == 0 {
		t.Fatalf("Ensure with its saved port taken = (%d, %v), want a new port", got, err)
	}
	if book.load()[ForwardKey{"ws-back", 8008}] != got {
		t.Fatalf("the new choice was not saved: %v", book.load())
	}
}
