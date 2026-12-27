package manager

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
)

// devhostManager builds a store-backed manager with two cold workspaces,
// injected via the package-internal adopt path so no tmux server is touched.
func devhostManager(t *testing.T) (*Manager, *store.SQLite) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := New(context.Background(), &tmux.Server{Socket: "unused"}, st)
	for _, ws := range []*model.Workspace{
		{ID: "w1", Name: "chartlabs", RepoPath: "/r1"},
		{ID: "w2", Name: "gnubok", RepoPath: "/r2"},
	} {
		if err := st.SaveWorkspace(ws); err != nil {
			t.Fatal(err)
		}
		m.adopt(ws, false)
	}
	return m, st
}

func TestSetHostnames_RoundtripAndUniqueness(t *testing.T) {
	m, st := devhostManager(t)

	// Happy path: names normalize to lowercase; persisted through the store.
	ws, err := m.SetHostnames("w1", []model.Hostname{{Name: "ChartLabs-App", Port: 3001}})
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	if len(ws.Hostnames) != 1 || ws.Hostnames[0].Name != "chartlabs-app" {
		t.Fatalf("hostnames = %+v", ws.Hostnames)
	}
	loaded, err := st.Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	for _, l := range loaded {
		if l.ID == "w1" && (len(l.Hostnames) != 1 || l.Hostnames[0].Port != 3001) {
			t.Fatalf("persisted = %+v", l.Hostnames)
		}
	}

	// Cross-workspace uniqueness, then release-and-reclaim.
	if _, err := m.SetHostnames("w2", []model.Hostname{{Name: "chartlabs-app", Port: 4000}}); err == nil {
		t.Fatal("cross-workspace dup accepted")
	}
	if _, err := m.SetHostnames("w1", nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if _, err := m.SetHostnames("w2", []model.Hostname{{Name: "chartlabs-app", Port: 4000}}); err != nil {
		t.Fatalf("reclaim after release: %v", err)
	}

	// AllHostnames reflects the final state.
	if got := m.AllHostnames(); !reflect.DeepEqual(got, map[string]int{"chartlabs-app": 4000}) {
		t.Fatalf("AllHostnames = %v", got)
	}
}

// TestPortSuggestions_MappedPortDedupes: a detected port a row already maps
// is not suggested again; the unmapped service still is.
func TestPortSuggestions_MappedPortDedupes(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := New(context.Background(), &tmux.Server{Socket: "unused"}, st)
	repo := t.TempDir()
	compose := "services:\n  web:\n    ports: [\"3001:3001\"]\n  api:\n    ports: [\"8001:8001\"]\n"
	if err := os.WriteFile(filepath.Join(repo, "docker-compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := &model.Workspace{ID: "w1", Name: "admin", RepoPath: repo}
	if err := st.SaveWorkspace(ws); err != nil {
		t.Fatal(err)
	}
	m.adopt(ws, false)

	if _, err := m.SetHostnames("w1", []model.Hostname{{Name: "admin-api", Port: 8001}}); err != nil {
		t.Fatal(err)
	}
	got, err := m.PortSuggestions("w1")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range got {
		if s.Port == 8001 {
			t.Fatalf("already-mapped port re-suggested: %+v", got)
		}
	}
	if len(got) != 1 || got[0].Port != 3001 {
		t.Fatalf("the unmapped service should still be suggested: %+v", got)
	}
}

// givePanes attaches panes to a fixture workspace in both memory and the store.
func givePanes(t *testing.T, m *Manager, st *store.SQLite, wsID string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		p := &model.Pane{ID: id, WorkspaceID: wsID, CWD: "/r1"}
		if err := st.SavePane(p); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		m.byID[wsID].ws.Panes = append(m.byID[wsID].ws.Panes, p)
		m.mu.Unlock()
	}
}

// persistedPanes reads a workspace's pane rows back out of the store.
func persistedPanes(t *testing.T, st *store.SQLite, wsID string) []*model.Pane {
	t.Helper()
	loaded, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range loaded {
		if l.ID == wsID {
			return l.Panes
		}
	}
	t.Fatalf("workspace %s not in store", wsID)
	return nil
}

// TestKillPane pins the generic close-a-pane path (a hosted tab's ✕ in a lens):
// the pane leaves the workspace and the store; a pane the workspace doesn't
// hold is a no-op and an unknown workspace errors.
func TestKillPane(t *testing.T) {
	m, st := devhostManager(t)
	givePanes(t, m, st, "w1", "pane-1", "pane-2")

	if err := m.KillPane("w1", "pane-1"); err != nil {
		t.Fatalf("kill: %v", err)
	}
	got := m.Workspace("w1").Panes
	if len(got) != 1 || got[0].ID != "pane-2" {
		t.Fatalf("panes = %+v, want only pane-2", got)
	}
	if p := persistedPanes(t, st, "w1"); len(p) != 1 || p[0].ID != "pane-2" {
		t.Fatalf("persisted panes = %+v, want only pane-2", p)
	}

	if err := m.KillPane("w1", "pane-1"); err != nil {
		t.Fatalf("second kill should be a no-op, got %v", err)
	}
	if err := m.KillPane("nope", "pane-1"); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("err = %v, want ErrUnknownWorkspace", err)
	}
}

// TestKillLastPaneArchives pins the fix for the un-revivable zero-pane row:
// closing the final pane ends the session (cold) but KEEPS the pane recipe, so
// the workspace still revives. Dropping the row instead left a cold entry that
// ReviveWorkspace rejects with "has no panes to revive" and that no lens could
// clear except Remove Session.
func TestKillLastPaneArchives(t *testing.T) {
	m, st := devhostManager(t)
	givePanes(t, m, st, "w1", "only-pane")

	if err := m.KillPane("w1", "only-pane"); err != nil {
		t.Fatalf("kill: %v", err)
	}

	ws := m.Workspace("w1")
	if ws == nil {
		t.Fatal("workspace deleted; archiving must keep the row")
	}
	if ws.Status != model.StatusCold {
		t.Fatalf("status = %q, want %q", ws.Status, model.StatusCold)
	}
	if len(ws.Panes) != 1 || ws.Panes[0].ID != "only-pane" {
		t.Fatalf("panes = %+v, want the recipe kept", ws.Panes)
	}
	if p := persistedPanes(t, st, "w1"); len(p) != 1 || p[0].ID != "only-pane" {
		t.Fatalf("persisted panes = %+v, want the recipe kept", p)
	}
	// Holding a pane is exactly ReviveWorkspace's precondition (manager.go: "has no
	// panes to revive"), so the assertions above are what keep the row revivable.
	// Revive itself isn't called here — it would exec tmux against the fixture socket.
}

// TestLensHostname pins the reserved-label invariant both ways: the lens can't
// take a workspace's name, and a workspace can't take the lens's.
func TestLensHostname(t *testing.T) {
	m, _ := devhostManager(t)

	if err := m.SetLensHostname("CCMux"); err != nil {
		t.Fatalf("set: %v", err)
	}
	if got := m.LensHostname(); got != "ccmux" {
		t.Fatalf("lens = %q, want normalized ccmux", got)
	}
	// A workspace claim of the lens label is rejected.
	if _, err := m.SetHostnames("w1", []model.Hostname{{Name: "ccmux", Port: 3000}}); err == nil {
		t.Fatal("workspace claim of the lens label must be rejected")
	}
	// The lens can't take a label a workspace already maps.
	if _, err := m.SetHostnames("w1", []model.Hostname{{Name: "app", Port: 3000}}); err != nil {
		t.Fatalf("workspace hostname: %v", err)
	}
	if err := m.SetLensHostname("app"); err == nil {
		t.Fatal("lens label colliding with a workspace hostname must be rejected")
	}
	// Bad labels are rejected; "" clears.
	if err := m.SetLensHostname("no.dots"); err == nil {
		t.Fatal("dotted lens label must be rejected")
	}
	if err := m.SetLensHostname(""); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if got := m.LensHostname(); got != "" {
		t.Fatalf("lens after clear = %q", got)
	}
	// With the lens cleared, the label is claimable again.
	if _, err := m.SetHostnames("w2", []model.Hostname{{Name: "ccmux", Port: 3100}}); err != nil {
		t.Fatalf("claim after clear: %v", err)
	}
}

func TestSetHostnames_UnknownWorkspace(t *testing.T) {
	m, _ := devhostManager(t)
	_, err := m.SetHostnames("nope", []model.Hostname{{Name: "app", Port: 1}})
	if !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("err = %v, want ErrUnknownWorkspace", err)
	}
}

// TestPortSuggestions pins the sheet-prepopulation flow: detected service
// labels merge with the repo slug, and rows colliding with existing mappings
// (name anywhere, port in this workspace) are dropped.
func TestPortSuggestions(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := New(context.Background(), &tmux.Server{Socket: "unused"}, st)

	// Fixture repo shaped like the admin monorepo: compose names two services.
	repo := filepath.Join(t.TempDir(), "admin")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	compose := "services:\n  web:\n    ports: [\"3001:3001\"]\n  api:\n    ports: [\"8001:8001\"]\n"
	if err := os.WriteFile(filepath.Join(repo, "docker-compose.yml"), []byte(compose), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := &model.Workspace{ID: "w1", Name: "admin", RepoPath: repo}
	if err := st.SaveWorkspace(ws); err != nil {
		t.Fatal(err)
	}
	m.adopt(ws, false)

	got, err := m.PortSuggestions("w1")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"admin-api": 8001, "admin": 3001} // "web" folds into the slug
	if len(got) != 2 || got[0].Port != want[got[0].Name] || got[1].Port != want[got[1].Name] {
		t.Fatalf("suggestions = %+v, want %v", got, want)
	}

	// Mapping one of the ports removes that suggestion; a taken name uniquifies.
	if _, err := m.SetHostnames("w1", []model.Hostname{{Name: "admin", Port: 8001}}); err != nil {
		t.Fatal(err)
	}
	got, err = m.PortSuggestions("w1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Port != 3001 || got[0].Name != "admin-3001" {
		t.Fatalf("after mapping = %+v, want [admin-3001:3001]", got)
	}

	if _, err := m.PortSuggestions("nope"); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("unknown ws err = %v", err)
	}

	// A repo-level detection (empty service label) suggests the bare slug —
	// model.Slug's "repo" fallback must not leak in ("website-repo").
	repo2 := filepath.Join(t.TempDir(), "website")
	if err := os.MkdirAll(repo2, 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := `{"scripts": {"dev": "next dev -p 3003"}}`
	if err := os.WriteFile(filepath.Join(repo2, "package.json"), []byte(pkg), 0o644); err != nil {
		t.Fatal(err)
	}
	ws2 := &model.Workspace{ID: "w9", Name: "website", RepoPath: repo2}
	if err := st.SaveWorkspace(ws2); err != nil {
		t.Fatal(err)
	}
	m.adopt(ws2, false)
	got, err = m.PortSuggestions("w9")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "website" || got[0].Port != 3003 {
		t.Fatalf("repo-level suggestion = %+v, want website:3003", got)
	}
}

// TestDevCommand pins resolution (override beats detection), persistence, and
// the cold-workspace start/stop edges (spawn requires a live tmux session;
// stop without a running pane is a no-op).
func TestDevCommand(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := New(context.Background(), &tmux.Server{Socket: "unused"}, st)

	repo := filepath.Join(t.TempDir(), "website")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := `{"scripts": {"dev": "next dev -p 3003"}}`
	if err := os.WriteFile(filepath.Join(repo, "package.json"), []byte(pkg), 0o644); err != nil {
		t.Fatal(err)
	}
	ws := &model.Workspace{ID: "w1", Name: "website", RepoPath: repo}
	if err := st.SaveWorkspace(ws); err != nil {
		t.Fatal(err)
	}
	m.adopt(ws, false)

	// Detection (no lockfile → npm), then override, then back to detection.
	if cmd, src, _ := m.ResolveDevCommand("w1"); cmd != "npm run dev" || src != "package.json" {
		t.Fatalf("detected = %q/%q", cmd, src)
	}
	if err := m.SetDevCommand("w1", "make dev"); err != nil {
		t.Fatal(err)
	}
	if cmd, src, _ := m.ResolveDevCommand("w1"); cmd != "make dev" || src != "workspace setting" {
		t.Fatalf("override = %q/%q", cmd, src)
	}
	loaded, _ := st.Load()
	if loaded[0].DevCommand != "make dev" {
		t.Fatalf("persisted = %q", loaded[0].DevCommand)
	}
	if err := m.SetDevCommand("w1", ""); err != nil {
		t.Fatal(err)
	}
	if cmd, _, _ := m.ResolveDevCommand("w1"); cmd != "npm run dev" {
		t.Fatalf("after clear = %q", cmd)
	}

	// Start on a cold workspace fails at the spawn (no live tmux session);
	// stop is an idempotent no-op.
	if _, err := m.StartDevServer("w1"); err == nil {
		t.Fatal("start on cold workspace should fail")
	}
	if _, err := m.StopDevServer("w1"); err != nil {
		t.Fatalf("stop without pane: %v", err)
	}
	if _, err := m.StartDevServer("nope"); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("unknown ws start err = %v", err)
	}
}

// TestStartDevServer_ExistingPaneDecisions pins restartDevServer's no-op
// branches on a cold fixture (no controller): a listening server or a busy
// pane must not be touched, and a dead-idle pane without a controller must
// no-op rather than crash — in every case the recorded startup command stays.
func TestStartDevServer_ExistingPaneDecisions(t *testing.T) {
	m, st := devhostManager(t)
	givePanes(t, m, st, "w1", "dev-pane")
	m.mu.Lock()
	p := m.byID["w1"].ws.Panes[0]
	p.DevServer = true
	p.StartupCommand = "npm run dev"
	m.mu.Unlock()

	set := func(raw string, listening bool) {
		m.mu.Lock()
		p.RawCommand = raw
		m.byID["w1"].ws.Hostnames = []model.Hostname{{Name: "app", Port: 21000, Listening: listening}}
		m.mu.Unlock()
	}
	for _, tc := range []struct {
		name      string
		raw       string
		listening bool
	}{
		{"listening server", "node", true},
		{"busy pane still starting", "node", false},
		{"dead idle pane, no controller", "zsh", false},
	} {
		set(tc.raw, tc.listening)
		ws, err := m.StartDevServer("w1")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(ws.Panes) != 1 || ws.Panes[0].StartupCommand != "npm run dev" {
			t.Fatalf("%s: pane mutated: %+v", tc.name, ws.Panes)
		}
	}
}

// TestStopDevServerRefusesWhenItIsTheOnlyPane guards the seam between "stop the
// dev server" and KillPane's last-pane archive: without the refusal, ■ would kill
// the tmux session and still answer 200, so every layer would report success while
// the user's session went cold.
func TestStopDevServerRefusesWhenItIsTheOnlyPane(t *testing.T) {
	m, st := devhostManager(t)
	givePanes(t, m, st, "w1", "dev-pane")
	m.mu.Lock()
	m.byID["w1"].ws.Panes[0].DevServer = true
	m.mu.Unlock()

	if _, err := m.StopDevServer("w1"); err == nil {
		t.Fatal("stop should refuse to close the session's only pane")
	}
	// The pane must survive — a refusal that still killed something is not a refusal.
	if ws := m.Workspace("w1"); len(ws.Panes) != 1 || ws.Panes[0].ID != "dev-pane" {
		t.Fatalf("panes = %+v, want the dev pane still there", ws.Panes)
	}
	if p := persistedPanes(t, st, "w1"); len(p) != 1 {
		t.Fatalf("persisted panes = %+v, want the dev pane still there", p)
	}
}

func TestStampHostnameRuntime(t *testing.T) {
	m, _ := devhostManager(t)
	if _, err := m.SetHostnames("w1", []model.Hostname{{Name: "app", Port: 3001}}); err != nil {
		t.Fatal(err)
	}
	m.StampHostnameRuntime(
		func(name string) string { return "https://" + name + ".dev.sanlabs.io" },
		func(port int) bool { return port == 3001 },
	)
	ws := m.Workspace("w1")
	h := ws.Hostnames[0]
	if h.URL != "https://app.dev.sanlabs.io" || !h.Listening {
		t.Fatalf("stamped = %+v", h)
	}

	// A port one of the workspace's own panes holds is Listening even when
	// the probe says no (the probe dials 127.0.0.1; a server bound to a
	// tailnet address only would refuse it).
	m.mu.Lock()
	m.byID["w1"].ws.Listeners = []model.Listener{{Port: 3001, Process: "node", PaneID: "p1"}}
	m.mu.Unlock()
	m.StampHostnameRuntime(func(name string) string { return "x" }, func(int) bool { return false })
	if !m.Workspace("w1").Hostnames[0].Listening {
		t.Fatal("a pane-held port must stamp Listening without the probe")
	}
}

func startFakeDevMux(t *testing.T, sockPath string) {
	t.Helper()
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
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
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				line, err := br.ReadString('\n')
				if err != nil {
					return
				}
				port, err := strconv.Atoi(strings.TrimSuffix(line, "\n"))
				if err != nil || port < 1 || port > 65535 {
					return
				}
				up, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), time.Second)
				if err != nil {
					return
				}
				defer up.Close()
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(up, br); done <- struct{}{} }()
				go func() { _, _ = io.Copy(c, up); done <- struct{}{} }()
				<-done
			}(c)
		}
	}()
}

func TestTargetStateResolvesDevMuxAndHostFallback(t *testing.T) {
	m, _ := devhostManager(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	livePort, _ := strconv.Atoi(portStr)

	if _, err := m.SetHostnames("w1", []model.Hostname{{Name: "app", Port: livePort}}); err != nil {
		t.Fatal(err)
	}

	// 1. Unsandboxed (no dev-mux sockets): resolves to plain host loopback.
	targets := m.AllHostnameTargets()
	if got := targets["app"]; got != (devhost.Target{Port: livePort}) {
		t.Fatalf("unsandboxed target = %+v, want {Port:%d}", got, livePort)
	}

	// 2. Active srt session with dev-mux.sock: resolves through dev-mux.sock
	// even if another workspace holds the same port on the host (HeldBy set).
	sockDir, err := os.MkdirTemp("", "mgr-dmux-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "dev-mux.sock")
	startFakeDevMux(t, sock)

	m.WorkspaceDevMux = func(wsID string) []string {
		if wsID == "w1" {
			return []string{sock}
		}
		return nil
	}
	m.InvalidateTargetCache()
	m.mu.Lock()
	m.byID["w1"].ws.Hostnames[0].HeldBy = "other-ws"
	m.mu.Unlock()

	targets = m.AllHostnameTargets()
	wantMux := devhost.Target{UnixSocket: sock, TargetPort: livePort}
	if got := targets["app"]; got != wantMux {
		t.Fatalf("sandboxed target = %+v, want %+v", got, wantMux)
	}

	// StampHostnameTargetRuntime probes through dev-mux.sock and marks Listening=true.
	m.StampHostnameTargetRuntime(
		func(name string) string { return "https://" + name + ".dev.test" },
		func(_ string, target devhost.Target) bool { return devhost.ProbeTarget(target) },
	)
	if h := m.Workspace("w1").Hostnames[0]; h.URL != "https://app.dev.test" || !h.Listening {
		t.Fatalf("stamped sandbox hostname = %+v, want Listening=true", h)
	}

	// 3. When workspace's own host pane holds livePort, host listener takes precedence.
	m.mu.Lock()
	m.byID["w1"].ws.Hostnames[0].HeldBy = ""
	m.byID["w1"].ws.Listeners = []model.Listener{{Port: livePort, Process: "node", PaneID: "p1"}}
	m.mu.Unlock()
	m.InvalidateTargetCache()

	if got := m.ResolveWorkspaceTarget("w1", livePort); got != (devhost.Target{Port: livePort}) {
		t.Fatalf("host-pane precedence target = %+v, want {Port:%d}", got, livePort)
	}

	// 4. Unmapped port or unknown workspace fails closed (IsHeld=true) even when
	// the workspace has an active dev-mux.sock.
	if got := m.ResolveWorkspaceTarget("w1", livePort+1); !got.IsHeld() {
		t.Fatalf("unmapped port target = %+v, want held/refused", got)
	}
	if got := m.ResolveWorkspaceTarget("no-such-ws", livePort); !got.IsHeld() {
		t.Fatalf("unknown workspace target = %+v, want held/refused", got)
	}
}
