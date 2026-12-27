package devhost

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeTargetState implements both State and TargetState.
type fakeTargetState struct {
	fakeState
	mu        sync.Mutex
	targets   map[string]Target
	stamped   map[string]string
	listening map[string]bool
}

func (f *fakeTargetState) AllHostnameTargets() map[string]Target {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]Target, len(f.targets))
	for k, v := range f.targets {
		out[k] = v
	}
	return out
}

func (f *fakeTargetState) StampHostnameTargetRuntime(urlFor func(string) string, listeningFor func(string, Target) bool) {
	f.mu.Lock()
	targets := make(map[string]Target, len(f.targets))
	for k, v := range f.targets {
		targets[k] = v
	}
	f.mu.Unlock()

	stamped := map[string]string{}
	listening := map[string]bool{}
	for name, target := range targets {
		stamped[name] = urlFor(name)
		listening[name] = listeningFor(name, target)
	}
	f.mu.Lock()
	f.stamped = stamped
	f.listening = listening
	f.mu.Unlock()
}

// startGoDevMux starts a Unix socket implementing the exact dev-mux.sock wire
// protocol ("<port>\n" -> dial 127.0.0.1:<port> and pipe bidirectionally).
func startGoDevMux(t *testing.T, sockPath string) {
	t.Helper()
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix %s: %v", sockPath, err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		ln.Close()
		t.Fatalf("chmod unix %s: %v", sockPath, err)
	}
	t.Cleanup(func() {
		ln.Close()
		os.Remove(sockPath)
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleGoDevMuxConn(c)
		}
	}()
}

func handleGoDevMuxConn(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil || len(line) > 16 {
		return
	}
	port, err := strconv.Atoi(strings.TrimSuffix(line, "\n"))
	if err != nil || port < 1 || port > 65535 {
		return
	}
	up, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 2*time.Second)
	if err != nil {
		return
	}
	defer up.Close()
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(up, br)
		if cw, ok := up.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(c, up)
		if cw, ok := c.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}()
	<-done
	<-done
}

func serverPort(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	_, portStr, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// TestHandler_DevMuxHTTPAndUpgrade exercises real HTTP requests and WebSocket
// upgrade tunneling through devhost.Server.Handler -> Unix dev-mux.sock ->
// local httptest server, plus ProbeTarget / StampHostnameTargetRuntime.
func TestHandler_DevMuxHTTPAndUpgrade(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", http.StatusInternalServerError)
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			_ = rw.Flush()
			line, err := rw.ReadString('\n')
			if err == nil {
				_, _ = rw.WriteString("hmr:" + line)
				_ = rw.Flush()
			}
			return
		}
		fmt.Fprintf(w, "devmux-ok:%s:%s", r.Host, r.URL.Path)
	}))
	defer backend.Close()
	livePort := serverPort(t, backend)
	deadPort := freePort(t)

	// Keep the socket path short (Unix sun_path limit is 108 bytes).
	sockDir, err := os.MkdirTemp("", "dh-dmux-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "dev-mux.sock")
	startGoDevMux(t, sockPath)

	st := &fakeTargetState{
		fakeState: fakeState{domain: "dev.test"},
		targets: map[string]Target{
			"live": {UnixSocket: sockPath, TargetPort: livePort},
			"down": {UnixSocket: sockPath, TargetPort: deadPort},
		},
	}
	s := NewServer(context.Background(), st, t.TempDir(), "tailtest.ts.net", netip.Addr{}, func() bool { return true })
	s.Refresh()

	// Verify StampHostnameTargetRuntime probed through dev-mux.sock accurately.
	st.mu.Lock()
	liveListening := st.listening["live"]
	downListening := st.listening["down"]
	liveURL := st.stamped["live"]
	st.mu.Unlock()
	if !liveListening || downListening || liveURL != "https://live.dev.test" {
		t.Fatalf("stamp = (live=%v, down=%v, url=%q), want (true, false, https://live.dev.test)", liveListening, downListening, liveURL)
	}

	// Serve via real httptest.Server so HTTP/1.1 Upgrade hijacking works end-to-end.
	front := httptest.NewServer(s.Handler(http.NotFoundHandler()))
	defer front.Close()

	// 1. Plain HTTP request through dev-mux.sock preserving Host header.
	req, err := http.NewRequest("GET", front.URL+"/hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "live.dev.test"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("HTTP through dev-mux failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "devmux-ok:live.dev.test:/hello" {
		t.Fatalf("HTTP response = %d %q", resp.StatusCode, body)
	}

	// 2. Closed port behind dev-mux.sock returns 502 Bad Gateway.
	reqDown, _ := http.NewRequest("GET", front.URL+"/", nil)
	reqDown.Host = "down.dev.test"
	respDown, err := http.DefaultClient.Do(reqDown)
	if err != nil {
		t.Fatal(err)
	}
	bodyDown, _ := io.ReadAll(respDown.Body)
	respDown.Body.Close()
	if respDown.StatusCode != 502 || !strings.Contains(string(bodyDown), "isn't answering") {
		t.Fatalf("down dev-mux response = %d %q, want 502", respDown.StatusCode, bodyDown)
	}

	// 3. WebSocket upgrade (Vite HMR) through dev-mux.sock.
	rawConn, err := net.DialTimeout("tcp", strings.TrimPrefix(front.URL, "http://"), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close()
	_ = rawConn.SetDeadline(time.Now().Add(3 * time.Second))
	_, err = fmt.Fprintf(rawConn, "GET /hmr HTTP/1.1\r\nHost: live.dev.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(rawConn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("upgrade status = %q err=%v, want 101", statusLine, err)
	}
	for {
		hdr, err := br.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if hdr == "\r\n" {
			break
		}
	}
	_, _ = fmt.Fprintln(rawConn, "ping-vite")
	gotHMR, err := br.ReadString('\n')
	if err != nil || gotHMR != "hmr:ping-vite\n" {
		t.Fatalf("upgraded stream = %q err=%v, want hmr:ping-vite", gotHMR, err)
	}
}

// TestHandler_RealNodeDevMux verifies Go devhost.Server.Handler talking to the
// actual bundled Node srtwrap/devmux.mjs relay process.
func TestHandler_RealNodeDevMux(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	devmuxScript, err := filepath.Abs(filepath.Join("..", "agent", "srtwrap", "devmux.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(devmuxScript); err != nil {
		t.Skipf("devmux.mjs not found at %s", devmuxScript)
	}
	sockDir, err := os.MkdirTemp("", "dh-node-dmux-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "dev-mux.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, node, devmuxScript, "--socket", sockPath)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start devmux.mjs: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := os.Stat(sockPath); err != nil {
		t.Fatalf("devmux.mjs did not create %s in time", sockPath)
	}

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "node-relay:%s:%s", r.Host, r.URL.Path)
	}))
	defer backend.Close()
	livePort := serverPort(t, backend)

	st := &fakeTargetState{
		fakeState: fakeState{domain: "dev.test"},
		targets:   map[string]Target{"web": {UnixSocket: sockPath, TargetPort: livePort}},
	}
	s := NewServer(context.Background(), st, t.TempDir(), "tailtest.ts.net", netip.Addr{}, func() bool { return true })
	s.Refresh()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "https://web.dev.test/v1", nil)
	req.Host = "web.dev.test"
	s.Handler(http.NotFoundHandler()).ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "node-relay:web.dev.test:/v1" {
		t.Fatalf("node devmux.mjs response = %d %q", rec.Code, rec.Body.String())
	}
	if !ProbeTarget(Target{UnixSocket: sockPath, TargetPort: livePort}) {
		t.Fatal("ProbeTarget(live) = false, want true")
	}
	if ProbeTarget(Target{UnixSocket: sockPath, TargetPort: freePort(t)}) {
		t.Fatal("ProbeTarget(closed) = true, want false")
	}

	// Symlink at dev-mux.sock pointing to a real socket must be refused.
	symPath := filepath.Join(sockDir, "evil-link.sock")
	if err := os.Symlink(sockPath, symPath); err != nil {
		t.Fatal(err)
	}
	if _, err := DialDevMux(context.Background(), symPath, livePort); err == nil {
		t.Fatal("DialDevMux followed symlink at final component, want refusal")
	}
	// Symlinked parent directory must also be refused (not bypassed by trailing slash).
	symDirParent := t.TempDir()
	symDir := filepath.Join(symDirParent, "linked-dir")
	if err := os.Symlink(sockDir, symDir); err != nil {
		t.Fatal(err)
	}
	if _, err := DialDevMux(context.Background(), filepath.Join(symDir, "dev-mux.sock"), livePort); err == nil {
		t.Fatal("DialDevMux followed symlinked parent directory, want refusal")
	}
	// Regular file must be refused as non-socket.
	regFile := filepath.Join(sockDir, "regular.file")
	if err := os.WriteFile(regFile, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DialDevMux(context.Background(), regFile, livePort); err == nil {
		t.Fatal("DialDevMux accepted regular file, want refusal")
	}
}

func TestForwarderDynamicTargetSwitch(t *testing.T) {
	srvHost := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "from-host")
	}))
	defer srvHost.Close()
	hostPort := serverPort(t, srvHost)

	srvSandbox := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "from-sandbox")
	}))
	defer srvSandbox.Close()
	sandboxPort := serverPort(t, srvSandbox)

	sockDir, err := os.MkdirTemp("", "dh-fwd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "dev-mux.sock")
	startGoDevMux(t, sockPath)

	var useSandbox atomic.Bool
	fwd := NewForwarder(func(wsID string, port int) Target {
		if wsID == "ws-backend" && port == 8008 {
			if useSandbox.Load() {
				return Target{UnixSocket: sockPath, TargetPort: sandboxPort}
			}
			return Target{Port: hostPort}
		}
		return Target{}
	})
	defer fwd.Close()

	if _, ok := fwd.Lookup("ws-backend", 8008); ok {
		t.Fatal("Lookup before Ensure must return false")
	}
	ephemeral, err := fwd.Ensure("ws-backend", 8008)
	if err != nil {
		t.Fatal(err)
	}
	again, err := fwd.Ensure("ws-backend", 8008)
	if err != nil || again != ephemeral {
		t.Fatalf("second Ensure = (%d, %v), want %d", again, err, ephemeral)
	}
	if got, ok := fwd.Lookup("ws-backend", 8008); !ok || got != ephemeral {
		t.Fatalf("Lookup = (%d, %v), want (%d, true)", got, ok, ephemeral)
	}

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	get := func() string {
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", ephemeral))
		if err != nil {
			t.Fatalf("GET forwarder: %v", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}

	if got := get(); got != "from-host" {
		t.Fatalf("unsandboxed sibling = %q, want from-host", got)
	}
	// Sibling transitions into its own srt sandbox — same forwarder port now
	// routes transparently through dev-mux.sock without restarting consumer.
	useSandbox.Store(true)
	if got := get(); got != "from-sandbox" {
		t.Fatalf("sandboxed sibling = %q, want from-sandbox", got)
	}

	// Prune removes unused listeners cleanly.
	fwd.Prune(map[ForwardKey]bool{})
	if _, ok := fwd.Lookup("ws-backend", 8008); ok {
		t.Fatal("Prune must remove unkept forwarder")
	}
}
