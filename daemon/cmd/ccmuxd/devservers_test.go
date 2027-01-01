package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/devserver"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
	"ccmux.dev/ccmuxd/internal/todos"
	"ccmux.dev/ccmuxd/internal/walls"
)

// devRig is a daemon with two repos in one window, app (port 3000) and
// api (port 8000), and a sandbox whose files are in a folder of the test.
type devRig struct {
	st   *store.SQLite
	mgr  *manager.Manager
	sb   *sandbox
	app  devserver.Repo
	set  *walls.Settings
	root string
}

func newDevRig(t *testing.T) *devRig {
	t.Helper()
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "ccmux.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	appRepo, _ := gitRepo(t, filepath.Join(root, "app"))
	apiRepo, _ := gitRepo(t, filepath.Join(root, "api"))
	for _, ws := range []*model.Workspace{
		{ID: "ws-app", Name: "app", RepoPath: appRepo, Hostnames: []model.Hostname{{Name: "app", Port: 3000}}},
		{ID: "ws-api", Name: "api", RepoPath: apiRepo, Hostnames: []model.Hostname{{Name: "api", Port: 8000}}},
		{ID: "ws-radar", Name: "radar", RepoPath: t.TempDir(), Agent: "radar"},
	} {
		if err := st.SaveWorkspace(ws); err != nil {
			t.Fatal(err)
		}
		if err := st.SetWorkspaceHostnames(ws.ID, model.MarshalHostnames(ws.Hostnames)); err != nil {
			t.Fatal(err)
		}
	}
	mgr := manager.New(context.Background(), &tmux.Server{Socket: "unused"}, st)
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ws-app", "ws-api"} {
		if err := mgr.AssignWorkspace(id, "Shop"); err != nil {
			t.Fatal(err)
		}
	}
	set, srtOK := on(), true
	sb := testSrtSandbox(t, &set, &srtOK)
	sb.mgr, sb.repoKeys = mgr, &todos.Keys{}
	sb.repoSandbox = st.RepoSandbox
	sb.paneState, sb.paneRuntime = filepath.Join(root, "pane-state"), filepath.Join(root, "pane-run")
	return &devRig{st: st, mgr: mgr, sb: sb, set: &set, root: root, app: devserver.Repo{ID: "ws-app", Name: "app", Dir: appRepo}}
}

func (r *devRig) policy(t *testing.T, p walls.RepoPolicy) {
	t.Helper()
	key, err := r.sb.repoKeys.Of(r.app.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.SetRepoSandbox(key, p); err != nil {
		t.Fatal(err)
	}
}

func readSrtSpec(t *testing.T, path string) walls.SrtSpec {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("sandbox spec %s: %v, %v", path, info, err)
	}
	data, _ := os.ReadFile(path)
	var spec walls.SrtSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

// A repo's dev server runs behind the walls its repo's own sessions run
// behind, and never wider.
func TestADevServerRunsBehindItsReposWalls(t *testing.T) {
	r := newDevRig(t)
	r.sb.host.Probe()
	if !r.sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}
	r.sb.chromePoolURL = "http://127.0.0.1:8930"
	r.policy(t, walls.RepoPolicy{Mode: walls.RepoModeStandard, AllowedPorts: []int{3000, 5432}, SSHOptIn: walls.SSHOptInAgent})
	// A session of the same repo is bridged to chrome-pool: the server's
	// sandbox is built from the same plan and must still leave it out.
	res, _, err := r.sb.devPolicy(r.app)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := r.sb.loopbackPlan(devSession(r.app), res)
	if err != nil || !slices.Contains(plan.ports, 8930) {
		t.Fatalf("the repo's sessions are not bridged to chrome-pool in this rig: %v, %v", plan.ports, err)
	}

	mode, sig, err := r.sb.devMode(r.app)
	if err != nil || mode != "standard" || sig == "" {
		t.Fatalf("mode = %q %q, %v", mode, sig, err)
	}
	w, err := r.sb.devWalls(r.app)
	if err != nil {
		t.Fatal(err)
	}
	dp := r.sb.devPaths("ws-app")
	wantArgv := []string{"/usr/bin/node", "/agents/.ccmux/srt-wrap/wrap.mjs", "--spec", dp.pane.specFile, "--"}
	if w.Mode != "standard" || w.Sig != sig || !slices.Equal(w.Argv, wantArgv) || w.Env["TMPDIR"] == "" {
		t.Errorf("walls = %+v", w)
	}
	spec := readSrtSpec(t, dp.pane.specFile)
	if spec.GitHubPush || spec.AllowSSHAgent || spec.ClaudeLoginFile != "" {
		t.Errorf("the server's sandbox is wider than a session's: push %v, ssh %v, login %q", spec.GitHubPush, spec.AllowSSHAgent, spec.ClaudeLoginFile)
	}
	// Its own port is never carried out (the server must bind it inside);
	// the repo's other allowed port, the daemon and the sibling repo's are.
	if slices.Contains(spec.AllowedLoopbackPorts, 3000) {
		t.Errorf("its own port 3000 is bridged: %v", spec.AllowedLoopbackPorts)
	}
	if slices.Contains(spec.AllowedLoopbackPorts, 8930) {
		t.Errorf("chrome-pool's port is bridged into a dev server: %v", spec.AllowedLoopbackPorts)
	}
	for _, port := range []int{5432, 7900, 8000} {
		if !slices.Contains(spec.AllowedLoopbackPorts, port) {
			t.Errorf("port %d is not bridged: %v", port, spec.AllowedLoopbackPorts)
		}
	}
	if spec.DevMuxSocket != dp.devMux || !slices.Contains(spec.AllowUnixSockets, dp.devMux) {
		t.Errorf("dev-mux socket = %q, allowed %v", spec.DevMuxSocket, spec.AllowUnixSockets)
	}
	if len(dp.devMux) > 100 {
		t.Errorf("socket path is %d long", len(dp.devMux))
	}
	if !slices.Contains(spec.AllowWrite, r.app.Dir) {
		t.Errorf("a Standard repo's server cannot write its repo: %v", spec.AllowWrite)
	}
	if !slices.Contains(spec.DenyRead, filepath.Join(r.sb.home, ".ssh")) {
		t.Errorf("~/.ssh is readable: %v", spec.DenyRead)
	}

	// Strict: the repo is not writable, and only the daemon's ports cross.
	r.policy(t, walls.RepoPolicy{Mode: walls.RepoModeStrict})
	if w, err = r.sb.devWalls(r.app); err != nil || w.Mode != "strict" || w.Sig == sig {
		t.Fatalf("strict walls = %+v, %v", w, err)
	}
	spec = readSrtSpec(t, dp.pane.specFile)
	if slices.Contains(spec.AllowWrite, r.app.Dir) || slices.Contains(spec.AllowedLoopbackPorts, 8000) {
		t.Errorf("strict spec = write %v, ports %v", spec.AllowWrite, spec.AllowedLoopbackPorts)
	}

	// Off, for the repo or for the whole daemon: open, and said so.
	r.policy(t, walls.RepoPolicy{Mode: walls.RepoModeOff})
	if w, err = r.sb.devWalls(r.app); err != nil || w.Mode != "" || len(w.Argv) != 0 {
		t.Errorf("a repo switched off = %+v, %v", w, err)
	}
	r.policy(t, walls.RepoPolicy{Mode: walls.RepoModeStandard})
	r.set.On = false
	if mode, _, err := r.sb.devMode(r.app); err != nil || mode != "" {
		t.Errorf("sandbox off = %q, %v", mode, err)
	}
}

func TestDevServerWallsThatCannotBeReadRefuse(t *testing.T) {
	r := newDevRig(t)
	r.sb.settings = func() (walls.Settings, error) { return walls.Settings{}, errors.New("database is locked") }
	if _, _, err := r.sb.devMode(r.app); err == nil {
		t.Error("unreadable settings read as a mode")
	}
	if w, err := r.sb.devWalls(r.app); err == nil {
		t.Errorf("unreadable settings built walls: %+v", w)
	}
	set := on()
	r.sb.settings = func() (walls.Settings, error) { return set, nil }
	r.sb.repoSandbox = func(string) (walls.RepoPolicy, bool, error) {
		return walls.RepoPolicy{}, false, errors.New("no such table")
	}
	if w, err := r.sb.devWalls(r.app); err == nil {
		t.Errorf("an unreadable repo policy built walls: %+v", w)
	}
	// A host that cannot wall: refused, never started open.
	r.sb.repoSandbox = r.st.RepoSandbox
	r.sb.srtWrap = nil
	if w, err := r.sb.devWalls(r.app); err == nil || len(w.Argv) != 0 {
		t.Errorf("no launcher = %+v, %v", w, err)
	}
}

// fakeDevMux is a sandbox's dev-mux socket: it takes a port on the first
// line and keeps the connection only for the ports something serves inside.
func fakeDevMux(t *testing.T, path string, serves ...int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				line, _ := bufio.NewReader(conn).ReadString('\n')
				port, _ := strconv.Atoi(strings.TrimSpace(line))
				if !slices.Contains(serves, port) {
					conn.Close()
					return
				}
				t.Cleanup(func() { conn.Close() })
			}()
		}
	}()
}

func (r *devRig) host(t *testing.T) *devHost {
	t.Helper()
	paths := runner.Paths{State: filepath.Join(r.root, "sessions"), Runtime: filepath.Join(r.root, "s")}
	if err := os.MkdirAll(paths.State, 0o700); err != nil {
		t.Fatal(err)
	}
	return &devHost{
		mgr: r.mgr, sb: r.sb, st: r.st, paths: paths, walled: map[string]bool{},
		sessionSockets: func(string) []string { return nil },
		sessionMux: func(id string) (string, bool, error) {
			_, err := os.Stat(paths.SandboxFile(id))
			return paths.DevMuxSocket(id), err == nil, nil
		},
	}
}

// session adds a running session of app; with a spec it runs walled, and
// bridges the ports named.
func (r *devRig) session(t *testing.T, h *devHost, sess store.RunnerSession, walled bool, bridged ...int) {
	t.Helper()
	sess.WorkspaceID, sess.Wanted, sess.Cwd = "ws-app", store.SessionRunning, r.app.Dir
	if err := r.st.AddRunnerSession(sess); err != nil {
		t.Fatal(err)
	}
	r.mgr.SyncRunnerPane(sess)
	if walled {
		data, _ := json.Marshal(walls.SrtSpec{AllowedLoopbackPorts: bridged})
		if err := os.WriteFile(h.paths.SandboxFile(sess.ID), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWhoHoldsARepoPort(t *testing.T) {
	r := newDevRig(t)
	h := r.host(t)
	r.session(t, h, store.RunnerSession{ID: "s-main", PaneID: "p-main", Kind: store.SessionLead, Title: "app"}, false)
	mapped := []model.Hostname{{Name: "app", Port: 3000}}
	unit := model.Listener{Port: 3000, Process: "node", PaneID: model.DevServerPane("ws-app")}

	// Its own unit holds the port: that is the server, not somebody else.
	dp := manager.DevPorts{Hostnames: mapped, Listeners: []model.Listener{unit, {Port: 9229, Process: "node", PaneID: model.DevServerPane("ws-app")}}}
	if held, err := h.heldPort("ws-app", dp); held != nil || err != nil {
		t.Errorf("the unit's own port reads held: %+v, %v", held, err)
	}
	if own := h.ownPorts("ws-app", dp, false); !slices.Equal(own, []int{3000, 9229}) {
		t.Errorf("own ports = %v", own)
	}
	// A session of the repo holds it: named. Its other ports are its own
	// business.
	dp = manager.DevPorts{Hostnames: mapped, Listeners: []model.Listener{{Port: 6006, Process: "storybook", PaneID: "p-main"}}}
	if held, err := h.heldPort("ws-app", dp); held != nil || err != nil {
		t.Errorf("a port no hostname maps reads held: %+v, %v", held, err)
	}
	dp.Listeners = append(dp.Listeners, model.Listener{Port: 3000, Process: "next-server", PaneID: "p-main"})
	held, err := h.heldPort("ws-app", dp)
	if err != nil || held == nil || held.By != devserver.Session || held.Port != 3000 || held.Name == "" {
		t.Errorf("held by a session = %+v, %v", held, err)
	}
	// Another repo holds it: named by the repo.
	dp = manager.DevPorts{Hostnames: []model.Hostname{{Name: "app", Port: 3000, HeldBy: "api"}}}
	held, err = h.heldPort("ws-app", dp)
	if err != nil || held == nil || held.By != "repo" || held.Name != "api" || held.Port != 3000 {
		t.Errorf("held by another repo = %+v, %v", held, err)
	}
}

func TestAWalledSessionsOwnServerIsFound(t *testing.T) {
	r := newDevRig(t)
	h := r.host(t)
	dp := manager.DevPorts{Hostnames: []model.Hostname{{Name: "app", Port: 3000}, {Name: "docs", Port: 4000}}}
	// One walled session serves nothing; one only carries 3000 out to the
	// host (its socket answers there whoever serves it); one serves 4000.
	r.session(t, h, store.RunnerSession{ID: "s-idle", PaneID: "p-idle", Kind: store.SessionLead, Title: "app"}, true)
	r.session(t, h, store.RunnerSession{ID: "s-bridge", PaneID: "p-bridge", Kind: store.SessionCoworker, Title: "app-agy"}, true, 3000)
	fakeDevMux(t, h.paths.DevMuxSocket("s-idle"))
	fakeDevMux(t, h.paths.DevMuxSocket("s-bridge"), 3000)
	if held, err := h.heldPort("ws-app", dp); held != nil || err != nil {
		t.Fatalf("nobody serves a mapped port, and it reads held: %+v, %v", held, err)
	}
	if !h.bridges(h.paths.DevMuxSocket("s-bridge"), 3000) || h.bridges(h.paths.DevMuxSocket("s-bridge"), 4000) || h.bridges(h.paths.DevMuxSocket("s-idle"), 3000) {
		t.Error("bridges does not follow the sessions' specs")
	}
	if h.bridges(h.sb.devPaths("ws-app").devMux, 3000) {
		t.Error("the dev server's own socket reads as a session's bridge")
	}
	r.session(t, h, store.RunnerSession{ID: "s-hand", PaneID: "p-hand", Kind: store.SessionCoworker, Title: "app-codex"}, true)
	fakeDevMux(t, h.paths.DevMuxSocket("s-hand"), 4000)
	held, err := h.heldPort("ws-app", dp)
	if err != nil || held == nil || held.By != devserver.Session || held.Name != "app-codex" || held.Port != 4000 {
		t.Errorf("held = %+v, %v", held, err)
	}
	// A walled unit's own ports are asked through its socket.
	fakeDevMux(t, h.devMuxOf("ws-app"), 3000)
	if own := h.ownPorts("ws-app", dp, true); !slices.Equal(own, []int{3000}) {
		t.Errorf("a walled unit's ports = %v", own)
	}
	// A session whose spec is there and cannot be read: an error, since
	// which ports it carries out is unknown. One whose spec is gone is on
	// its way down and serves nothing.
	r.session(t, h, store.RunnerSession{ID: "s-a-broken", PaneID: "p-broken", Kind: store.SessionCoworker, Title: "app-broken"}, true)
	if err := os.WriteFile(h.paths.SandboxFile("s-a-broken"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if held, err := h.heldPort("ws-app", dp); err == nil {
		t.Errorf("a sandbox spec that cannot be read passed as %+v", held)
	}
	if err := os.Remove(h.paths.SandboxFile("s-a-broken")); err != nil {
		t.Fatal(err)
	}
	if held, err := h.heldPort("ws-app", dp); err != nil || held == nil || held.Name != "app-codex" {
		t.Errorf("with that session gone: %+v, %v", held, err)
	}
	// Sessions that cannot be read at all: an error, never "nobody".
	h.sessionMux = func(string) (string, bool, error) { return "", false, errors.New("stat: permission denied") }
	if _, err := h.heldPort("ws-app", dp); err == nil {
		t.Error("sessions that could not be read passed as nobody holding the port")
	}
}

func TestDevHostKnowsReposNotAgents(t *testing.T) {
	r := newDevRig(t)
	h := r.host(t)
	if repo, ok := h.Repo("ws-app"); !ok || repo.Name != "app" || repo.Dir != r.app.Dir {
		t.Errorf("app = %+v, %v", repo, ok)
	}
	if _, ok := h.Repo("ws-radar"); ok {
		t.Error("a role agent has a dev server")
	}
	if _, ok := h.Repo("nope"); ok {
		t.Error("an unknown repo has a dev server")
	}
	if got := len(h.Repos()); got != 2 {
		t.Errorf("%d repos, want 2", got)
	}
	env := h.Env(r.app)
	if env["CCMUX_PANE_ID"] != "dev-ws-app" {
		t.Errorf("env = %v", env)
	}
	for k := range env {
		if k != "CCMUX_PANE_ID" && k != "PATH" {
			t.Errorf("the server's environment carries %s", k)
		}
	}
}

func TestDevRecordsAreKeptInTheSettings(t *testing.T) {
	r := newDevRig(t)
	store := devStore{st: r.st}
	if rec, err := store.Load("ws-app"); err != nil || rec.Wanted || rec.Last != nil {
		t.Errorf("no record = %+v, %v", rec, err)
	}
	want := devserver.Record{Wanted: true, Boot: "b1", Last: &devserver.Change{Action: "start", By: "Pat", Kind: devserver.Person, At: 5}}
	if err := store.Save("ws-app", want); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load("ws-app")
	if err != nil || !got.Wanted || got.Boot != "b1" || got.Last == nil || *got.Last != *want.Last {
		t.Errorf("record = %+v, %v", got, err)
	}
	if rec, _ := store.Load("ws-api"); rec.Wanted {
		t.Error("another repo reads on")
	}
	if err := r.st.SetSetting(devKey("ws-api"), "{broken"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load("ws-api"); err == nil {
		t.Error("a record that cannot be read passed as off")
	}
	if err := store.Delete("ws-app"); err != nil {
		t.Fatal(err)
	}
	if rec, _ := store.Load("ws-app"); rec.Wanted {
		t.Error("a deleted record still reads on")
	}
}

func TestAScratchDaemonRunsNoDevServersUnlessItNamesItsOwnPrefix(t *testing.T) {
	if p, why := devPrefix("", "/run/user/1000/t402"); p != "" || why == "" {
		t.Errorf("scratch with no flag = %q, %q", p, why)
	}
	if p, _ := devPrefix("ccmux-dev-t402", "/run/user/1000/t402"); p != "ccmux-dev-t402" {
		t.Errorf("scratch with its own = %q", p)
	}
	if p, _ := devPrefix("", ""); p != devserver.DefaultPrefix {
		t.Errorf("the installed daemon = %q", p)
	}
}

// Two repos that map the same port cannot both have it on this host. The
// one whose walled server answers there keeps it, and the other's start is
// refused by name: the listener scan sees neither a walled server nor the
// relay, so nothing else would say so.
func TestARelayedPortHasOneOwner(t *testing.T) {
	r := newDevRig(t)
	h := r.host(t)
	h.relay = devhost.NewRelay()
	t.Cleanup(func() { _ = h.relay.Close() })
	port := freePort(t)
	for id, name := range map[string]string{"ws-app": "app", "ws-api": "api"} {
		if _, err := r.mgr.SetHostnames(id, []model.Hostname{{Name: name, Port: port}}); err != nil {
			t.Fatal(err)
		}
	}
	dp := func(id string) manager.DevPorts {
		ports, _ := r.mgr.DevPorts(id)
		return ports
	}
	// app's walled server is up and answers on the port.
	fakeDevMux(t, h.devMuxOf("ws-app"), port)
	h.walled["ws-app"] = true
	h.syncRelay()
	if got := h.relayOwner(port); got != "ws-app" {
		t.Fatalf("the port's owner = %q, want ws-app", got)
	}
	// api maps the same port: its start must be refused, naming app.
	held, err := h.heldPort("ws-api", dp("ws-api"))
	if err != nil || held == nil || held.By != "repo" || held.Name != "app" || held.Port != port {
		t.Fatalf("api's view of the port = %+v, %v", held, err)
	}
	// app itself is not refused by its own relay.
	if held, err := h.heldPort("ws-app", dp("ws-app")); held != nil || err != nil {
		t.Errorf("the owner reads its own port as held: %+v, %v", held, err)
	}
	// Were api's server to come up walled on the same port all the same,
	// the owner stays: "ws-api" sorts first, but app held the port first.
	fakeDevMux(t, h.devMuxOf("ws-api"), port)
	h.walled["ws-api"] = true
	for i := 0; i < 5; i++ {
		h.syncRelay()
		if got := h.relayOwner(port); got != "ws-app" {
			t.Fatalf("sync %d handed the port to %q", i, got)
		}
	}
	// The owner's server goes: the one that is left takes the port.
	delete(h.walled, "ws-app")
	h.syncRelay()
	if got := h.relayOwner(port); got != "ws-api" {
		t.Errorf("after the owner stopped the port is %q's, want ws-api", got)
	}
	// Nobody walled: the port is nobody's, and nobody is refused.
	delete(h.walled, "ws-api")
	h.syncRelay()
	if got := h.relayOwner(port); got != "" {
		t.Errorf("a stopped server still owns the port: %q", got)
	}
	if held, _ := h.heldPort("ws-app", dp("ws-app")); held != nil {
		t.Errorf("a port nobody relays reads held: %+v", held)
	}
}

// freePort is a loopback port nothing listens on right now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// A state nobody could read (systemd did not answer) does not take a
// walled server's relay and routes away: "could not ask" is not "runs
// open". A server that is known to be off loses them.
func TestAnUnknownStateKeepsAWalledServersRoutes(t *testing.T) {
	r := newDevRig(t)
	h := r.host(t)
	h.relay = devhost.NewRelay()
	t.Cleanup(func() { _ = h.relay.Close() })
	port := freePort(t)
	if _, err := r.mgr.SetHostnames("ws-app", []model.Hostname{{Name: "app", Port: port}}); err != nil {
		t.Fatal(err)
	}
	fakeDevMux(t, h.devMuxOf("ws-app"), port)
	h.Changed("ws-app", &devserver.Status{State: devserver.Running, Walls: "standard", Ports: []int{port}})
	if got := h.relayOwner(port); got != "ws-app" || len(h.devMuxSockets("ws-app")) != 1 {
		t.Fatalf("a walled running server: owner %q, sockets %v", got, h.devMuxSockets("ws-app"))
	}
	h.Changed("ws-app", &devserver.Status{State: devserver.Unknown, Why: "systemd did not say"})
	if got := h.relayOwner(port); got != "ws-app" || len(h.devMuxSockets("ws-app")) != 1 {
		t.Errorf("after an unknown state: owner %q, sockets %v", got, h.devMuxSockets("ws-app"))
	}
	if stamp := string(r.mgr.Workspace("ws-app").DevServer); !strings.Contains(stamp, `"unknown"`) {
		t.Errorf("the lists were not told the state is unknown: %s", stamp)
	}
	// A running server whose walls are unknown (its spec could not be read)
	// is routed as a walled one: its sandbox is tried first.
	h.Changed("ws-app", &devserver.Status{State: devserver.Running, Walls: devserver.WallsUnknown})
	if got := h.relayOwner(port); got != "ws-app" || len(h.devMuxSockets("ws-app")) != 1 {
		t.Errorf("with its walls unknown: owner %q, sockets %v", got, h.devMuxSockets("ws-app"))
	}
	h.Changed("ws-app", &devserver.Status{State: devserver.Failed, Walls: "standard", ExitCode: 1})
	if got := h.relayOwner(port); got != "" || len(h.devMuxSockets("ws-app")) != 0 {
		t.Errorf("a server that is off keeps its routes: owner %q, sockets %v", got, h.devMuxSockets("ws-app"))
	}
}
