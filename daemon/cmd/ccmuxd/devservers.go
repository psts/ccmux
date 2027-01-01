package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/devserver"
	"ccmux.dev/ccmuxd/internal/listeners"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/peers"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// Dev servers. Each repo's dev server is one systemd user unit,
// ccmux-dev@<repo id>, which is this binary as `ccmuxd dev-exec`
// (internal/devserver; docs/dev-server.md). This file is the daemon's
// side: the unit's name, what a repo is, who holds its ports, its walls,
// and the verb.

// cmdDevExec is the unit template's ExecStart: run the server a spec file
// describes. It ends with the command's own exit status.
func cmdDevExec(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: ccmuxd dev-exec SPEC.json")
	}
	os.Exit(devserver.Exec(args[0]))
	return nil
}

// devStateDir holds one folder per repo (spec, log). It outlives a reboot,
// like the sessions' state beside it.
func devStateDir() string { return filepath.Join(filepath.Dir(runnerStateDir()), "dev-server") }

// devPrefix is the name of the unit template this daemon's dev servers run
// under, or "" and why it runs none. A scratch daemon (CCMUXD_ROOT) must
// name its own: the default is the installed daemon's, and a second daemon
// using it would stop and start the person's servers.
func devPrefix(flagValue, scratch string) (prefix, why string) {
	switch {
	case flagValue != "":
		return flagValue, ""
	case scratch != "":
		return "", "a scratch daemon (CCMUXD_ROOT) that named no -dev-unit-prefix of its own"
	}
	return devserver.DefaultPrefix, ""
}

// devStore keeps each repo's record in the daemon's settings, under
// dev_server:<repo id>.
type devStore struct{ st *store.SQLite }

func devKey(id string) string { return "dev_server:" + id }

func (d devStore) Load(id string) (devserver.Record, error) {
	var rec devserver.Record
	text, err := d.st.GetSetting(devKey(id))
	if err != nil || text == "" {
		return rec, err
	}
	if err := json.Unmarshal([]byte(text), &rec); err != nil {
		return devserver.Record{}, fmt.Errorf("the saved record is not readable: %w", err)
	}
	return rec, nil
}

func (d devStore) Save(id string, rec devserver.Record) error {
	text, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return d.st.SetSetting(devKey(id), string(text))
}

func (d devStore) Delete(id string) error { return d.st.DeleteSetting(devKey(id)) }

// devHost is the daemon as the dev servers see it (devserver.Host).
type devHost struct {
	mgr   *manager.Manager
	sb    *sandbox
	st    *store.SQLite
	bus   *peers.Service
	paths runner.Paths
	relay *devhost.Relay
	// sessionSockets is the dev-mux sockets of a repo's walled sessions,
	// and sessionMux one session's and whether it runs walled at all
	// (runner.Supervisor's WorkspaceDevMuxSockets and DevMux).
	sessionSockets func(wsID string) []string
	sessionMux     func(sessionID string) (socket string, walled bool, err error)

	mu sync.Mutex
	// walled is the repos whose server runs behind walls now: their ports
	// answer on this host through the relay, and their hostnames route
	// through the unit's dev-mux socket.
	walled map[string]bool
	// relayed is whose server each relayed port leads into: port -> repo
	// id. A port has one owner, and keeps it while its server answers.
	relayed map[int]string
}

func (h *devHost) Repo(id string) (devserver.Repo, bool) {
	ws := h.mgr.Workspace(id)
	if ws == nil || ws.Agent != "" {
		return devserver.Repo{}, false
	}
	return devserver.Repo{ID: ws.ID, Name: ws.Name, Dir: ws.RepoPath}, true
}

func (h *devHost) Repos() []devserver.Repo {
	list := h.mgr.RepoWorkspaces()
	out := make([]devserver.Repo, 0, len(list))
	for _, ws := range list {
		out = append(out, devserver.Repo{ID: ws.ID, Name: ws.Name, Dir: ws.RepoPath})
	}
	return out
}

func (h *devHost) Command(id string) (string, string, error) {
	return h.mgr.ResolveDevCommand(id)
}

// Env is the login shell's PATH, so the command finds the person's tools,
// and the pane id the listener scan files the unit's ports by. Nothing of
// the daemon's own environment is in it.
func (h *devHost) Env(repo devserver.Repo) map[string]string {
	env := map[string]string{listeners.EnvKey: model.DevServerPane(repo.ID)}
	if path := loginPath(); path != "" {
		env["PATH"] = withLocalBin(path)
	}
	return env
}

func (h *devHost) Mode(repo devserver.Repo) (string, string, error) {
	return h.sb.devMode(repo)
}

func (h *devHost) Walls(repo devserver.Repo) (devserver.Walls, error) {
	return h.sb.devWalls(repo)
}

// Changed stamps the state on the repo's workspace for the lists, and
// keeps the relay true to the servers that run walled.
func (h *devHost) Changed(id string, st *devserver.Status) {
	var raw json.RawMessage
	live := false
	if st != nil {
		raw, _ = json.Marshal(st)
		live = st.Walls != "" && (st.State == devserver.Running || st.State == devserver.Starting)
	}
	if st != nil && st.State == devserver.Unknown {
		// systemd did not answer. Whether the server runs, and behind what,
		// is not known: the dot says so, and the relay and the routes stay
		// as they are. "Could not ask" is not "runs open".
		h.mgr.SetDevServer(id, raw)
		return
	}
	h.mu.Lock()
	was := h.walled[id]
	if live {
		h.walled[id] = true
	} else {
		delete(h.walled, id)
	}
	h.mu.Unlock()
	h.mgr.SetDevServer(id, raw)
	if was || live {
		h.syncRelay()
	}
	if was != live {
		h.mgr.NotifyDevhost()
	}
}

// Gone removes what a forgotten repo's walled server left behind.
func (h *devHost) Gone(id string) { h.sb.cleanupDevSandbox(id) }

// Tell gives the repo's own sessions (its main session and co-workers) a
// quiet notice: it wakes nobody and costs no turn.
func (h *devHost) Tell(id, text string) {
	if h.bus == nil {
		return
	}
	rows, err := h.st.RunnerSessions()
	if err != nil {
		log.Printf("dev server: the sessions of %s were not read, so they were not told: %v", id, err)
		return
	}
	for _, sess := range rows {
		if !repoOwnSession(sess, id) || sess.PaneID == "" {
			continue
		}
		if err := h.bus.NotifyPaneNotice(sess.PaneID, "", text, true); err != nil && !errors.Is(err, peers.ErrNoPeerOnPane) {
			log.Printf("dev server: notice to session %s: %v", sess.ID, err)
		}
	}
}

// repoOwnSession reports a running session of the repo's own: its main
// session, a co-worker or a thread, not a builder, a helper, a planner or
// a role agent.
func repoOwnSession(sess store.RunnerSession, wsID string) bool {
	if sess.WorkspaceID != wsID || sess.Wanted != store.SessionRunning || sess.Role != "" {
		return false
	}
	return sess.Kind != store.SessionAgent && sess.Kind != store.SessionPlanner
}

// devMuxOf is where a repo's walled dev server takes connections for its
// own loopback.
func (h *devHost) devMuxOf(id string) string { return h.sb.devPaths(id).devMux }

// devMuxSockets is manager.Manager.WorkspaceDevMux: the repo's dev server
// first, when it runs walled, then its walled sessions.
func (h *devHost) devMuxSockets(wsID string) []string {
	h.mu.Lock()
	walled := h.walled[wsID]
	h.mu.Unlock()
	sockets := h.sessionSockets(wsID)
	if !walled {
		return sockets
	}
	return append([]string{h.devMuxOf(wsID)}, sockets...)
}

// syncRelay makes 127.0.0.1:<port> on this host lead into each walled dev
// server, for every port its repo maps a hostname to and that answers
// inside: the port then answers here as an open server's does.
//
// A port has one owner. Two repos that map the same port cannot both have
// it: the one whose server holds it keeps it for as long as that server
// answers, and among newcomers the order is the repos' ids, never a map's.
// The other repo's start is refused by name (heldPort).
func (h *devHost) syncRelay() {
	h.mu.Lock()
	ids := make([]string, 0, len(h.walled))
	for id := range h.walled {
		ids = append(ids, id)
	}
	held := h.relayed
	h.mu.Unlock()
	sort.Strings(ids)
	answering := map[string][]int{}
	for _, id := range ids {
		answering[id] = h.answeringPorts(id)
	}
	want, owner := map[int]string{}, map[int]string{}
	for _, keep := range []bool{true, false} {
		for _, id := range ids {
			for _, port := range answering[id] {
				if _, taken := owner[port]; !taken && (held[port] == id) == keep {
					owner[port], want[port] = id, h.devMuxOf(id)
				}
			}
		}
	}
	h.mu.Lock()
	h.relayed = owner
	h.mu.Unlock()
	h.relay.Reconcile(want)
}

// answeringPorts is the mapped ports of a repo that answer inside its
// walled dev server. Only those get a listener here: one takes every
// connection, and would read as a server that is up.
func (h *devHost) answeringPorts(id string) []int {
	dp, ok := h.mgr.DevPorts(id)
	if !ok {
		return nil
	}
	socket := h.devMuxOf(id)
	var out []int
	for _, hn := range dp.Hostnames {
		if hn.HeldBy == "" && devhost.ProbeTarget(devhost.Target{UnixSocket: socket, TargetPort: hn.Port}) {
			out = append(out, hn.Port)
		}
	}
	return out
}

// relayOwner is the repo whose walled server a relayed port leads into,
// "" for a port the relay does not hold.
func (h *devHost) relayOwner(port int) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.relayed[port]
}

// bridges reports whether the sandbox whose dev-mux socket this is carries
// port out to the host: what answers there is the host's, not a server of
// the session's own. A spec that cannot be read bridges nothing.
func (h *devHost) bridges(socket string, port int) bool {
	id := strings.TrimSuffix(filepath.Base(filepath.Dir(socket)), ".d")
	if filepath.Dir(filepath.Dir(socket)) != h.paths.Runtime {
		return false
	}
	ports, err := bridgedPorts(h.paths.SandboxFile(id))
	return err == nil && ports[port]
}

// bridgedPorts is the loopback ports a sandbox spec carries out to the
// host.
func bridgedPorts(specFile string) (map[int]bool, error) {
	data, err := os.ReadFile(specFile)
	if err != nil {
		return nil, err
	}
	var spec walls.SrtSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, err
	}
	out := map[int]bool{}
	for _, p := range spec.AllowedLoopbackPorts {
		out[p] = true
	}
	for _, m := range spec.LoopbackPortMaps {
		out[m.LocalPort] = true
	}
	return out, nil
}

// devWiring is what wireDevServers needs of the daemon.
type devWiring struct {
	st    *store.SQLite
	mgr   *manager.Manager
	bus   *peers.Service
	sb    *sandbox
	sup   *runner.Supervisor
	paths runner.Paths
	flag  string
}

// wireDevServers makes the dev servers' service and starts its watch. A
// daemon that runs none still answers for each repo, and says why.
func wireDevServers(ctx context.Context, w devWiring) *devserver.Service {
	host := &devHost{
		mgr: w.mgr, sb: w.sb, st: w.st, bus: w.bus, paths: w.paths, relay: devhost.NewRelay(), walled: map[string]bool{},
		sessionSockets: w.sup.WorkspaceDevMuxSockets, sessionMux: w.sup.DevMux,
	}
	prefix, why := devPrefix(w.flag, scratchRoot())
	cfg := devserver.Config{
		Paths: devserver.Paths{Prefix: prefix, State: devStateDir(), UnitDir: systemdUserDir(), Off: why},
		Host:  host, Store: devStore{st: w.st}, Exe: selfExecutable(),
		Caps: func() string { return w.sb.caps().Lines() },
	}
	if prefix == "" {
		log.Printf("dev servers off: %s", why)
		return devserver.New(cfg)
	}
	cfg.Units = devserver.Systemctl{}
	svc := devserver.New(cfg)
	if err := svc.Ensure(); err != nil {
		log.Printf("dev servers: unit template: %v", err)
	}
	w.mgr.WorkspaceDevMux = host.devMuxSockets
	w.mgr.DevMuxBridges = host.bridges
	w.mgr.DevServerGone = func(id string) {
		go func() {
			if err := svc.Forget(id); err != nil {
				log.Printf("dev server of %s: %v", id, err)
			}
		}()
	}
	go func() {
		<-ctx.Done()
		_ = host.relay.Close()
	}()
	go svc.Watch(ctx, 3*time.Second)
	go every(ctx, 10*time.Second, host.syncRelay) // a hostname saved while a walled server runs
	return svc
}

// every runs fn each interval until ctx ends.
func every(ctx context.Context, interval time.Duration, fn func()) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn()
		}
	}
}
