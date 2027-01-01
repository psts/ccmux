package api

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/buscontext"
	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/runner"
)

// agentInstance is one base agent as seen from one shared window: the base's
// identity plus whether it has been added there and what it is doing.
type agentInstance struct {
	Name        string `json:"name"`
	Icon        string `json:"icon"`
	Description string `json:"description"`
	Version     string `json:"version"`
	// State is "absent" (never added to this window), "asleep" (its session
	// sits at a shell or is archived; a message starts it) or "running".
	State string `json:"state"`
	// Workspace is the agent's own session in the window, Pane its agent
	// pane — what a lens opens to watch it.
	Workspace string `json:"workspace,omitempty"`
	Pane      string `json:"pane,omitempty"`
	// PaneVersion is the base version the instance last started with; Drift
	// says the base has moved since — a restart picks the new one up.
	PaneVersion string `json:"paneVersion,omitempty"`
	Drift       bool   `json:"drift,omitempty"`
	// Session is the agent's runner session, when it runs as one: a lens
	// opens its conversation on the thread page (/?s=<id>).
	Session string `json:"session,omitempty"`
}

// listWindowAgents: GET /v1/windows/{id}/agents.
func (s *Server) listWindowAgents(w http.ResponseWriter, r *http.Request) {
	win, status, msg := s.windowByID(r.PathValue("id"))
	if msg != "" {
		writeError(w, status, msg)
		return
	}
	if !s.agentsReady(w) {
		return
	}
	out, err := s.windowInstances(win)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error()) // names the broken base; 503 is "no agents support"
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

// windowInstances is every base as seen from win.
func (s *Server) windowInstances(win manager.WindowInfo) ([]agentInstance, error) {
	defs, err := s.agents.List()
	if err != nil {
		return nil, err
	}
	out := make([]agentInstance, 0, len(defs))
	for _, d := range defs {
		out = append(out, s.instanceOf(win, d))
	}
	return out, nil
}

// windowByID finds a shared window by id, windowByName by name (the bus knows
// windows by name, lenses by id); both answer an HTTP status and message when
// they cannot. They read the STRICT window list: these are actions, and a
// partial snapshot from a failed store read would show a window with no
// members, which is "the agent was never added" — and a second session.
func (s *Server) windowByID(id string) (manager.WindowInfo, int, string) {
	windows, err := s.mgr.WindowsListStrict()
	if err != nil {
		log.Printf("windows: listing failed: %v", err)
		return manager.WindowInfo{}, http.StatusServiceUnavailable, "window state unreadable — retry"
	}
	for _, win := range windows {
		if win.ID == id {
			return win, 0, ""
		}
	}
	return manager.WindowInfo{}, http.StatusNotFound, "unknown window"
}

func (s *Server) windowByName(name string) (manager.WindowInfo, int, string) {
	// Strict here too: the cached name map goes EMPTY on a failed store
	// read, which would turn "unreadable" into "no such window".
	windows, err := s.mgr.WindowsListStrict()
	if err != nil {
		log.Printf("windows: listing failed: %v", err)
		return manager.WindowInfo{}, http.StatusServiceUnavailable, "window state unreadable — retry"
	}
	for _, win := range windows {
		if strings.EqualFold(win.Name, name) {
			return win, 0, ""
		}
	}
	return manager.WindowInfo{}, http.StatusNotFound, "unknown window " + name
}

// agentWorkspace is the session in win that IS base name's instance, live or
// archived, or nil when the agent was never added there. Agents run on this
// host: a member this daemon has never heard of cannot be one.
func (s *Server) agentWorkspace(win manager.WindowInfo, name string) *model.Workspace {
	for _, id := range win.WorkspaceIDs {
		if ws := s.mgr.Workspace(id); ws != nil && ws.Agent == name {
			return ws
		}
	}
	return nil
}

// windowSessions lists win's ordinary (non-agent) sessions on this host —
// the project's repos, as the bus tells them to every session in the window.
// Each is named as the bus knows it (repoBusName), so the name a session
// reads is one it can message.
func (s *Server) windowSessions(win manager.WindowInfo) []buscontext.Session {
	out := []buscontext.Session{}
	for _, id := range win.WorkspaceIDs {
		if ws := s.mgr.Workspace(id); ws != nil && ws.Agent == "" {
			out = append(out, buscontext.Session{Name: repoBusName(ws.Name, ws.RepoPath), RepoPath: ws.RepoPath, Status: string(ws.Status)})
		}
	}
	return out
}

// windowRepos is the folders of windowSessions — what a claude agent reaches
// through --add-dir (its base's permissions say whether it may edit there).
func (s *Server) windowRepos(win manager.WindowInfo) []string {
	var dirs []string
	for _, e := range s.windowSessions(win) {
		dirs = append(dirs, e.RepoPath)
	}
	return dirs
}

// windowDirs is what an agent start needs from its window: the repo folders
// and the shared folder, created here (with its README, once) so it exists
// from the first start and the bus can name it. Callers have resolved the
// window already; a session outside any window never reaches this.
func (s *Server) windowDirs(win manager.WindowInfo) (repos []string, shared string, msg string) {
	shared, err := s.agents.EnsureShared(win.ID, win.Name)
	if err != nil {
		return nil, "", "shared folder: " + err.Error()
	}
	return s.windowRepos(win), shared, ""
}

func (s *Server) instanceOf(win manager.WindowInfo, d agent.Definition) agentInstance {
	inst := agentInstance{Name: d.Name, Icon: d.Icon, Description: d.Description, Version: d.Version, State: "absent"}
	ws := s.agentWorkspace(win, d.Name)
	if ws == nil {
		return inst
	}
	inst.Workspace, inst.State = ws.ID, "asleep"
	p := s.mgr.AgentPane(ws.ID, d.Name)
	if p == nil {
		return inst
	}
	inst.Pane, inst.PaneVersion, inst.Drift = p.ID, p.AgentVersion, agent.Drifted(p.AgentVersion, d.Version)
	inst.Session = p.SessionID
	if agentPaneUp(s.mgr, ws, p) {
		inst.State = "running"
	}
	return inst
}

// agentPaneUp says whether an instance's pane has its agent running: a
// session that is not asleep, or a tmux pane in a live session whose
// foreground is not the shell.
func agentPaneUp(mgr *manager.Manager, ws *model.Workspace, p *model.Pane) bool {
	if p.Runtime == model.RuntimeRunner {
		return p.Status == model.StatusLive
	}
	return ws.Status == model.StatusLive && !mgr.PaneAtShell(p.ID)
}

type startAgentReq struct {
	Prompt    string `json:"prompt"`
	CreatedBy string `json:"createdBy"`
	// Resume, when given, says whether this start continues the instance's
	// last conversation; absent, the base's start setting decides.
	Resume *bool `json:"resume,omitempty"`
}

// startWindowAgentRoute: POST /v1/windows/{id}/agents/{name} adds the base
// to the window as its own session (instance folder bootstrapped once,
// opencode config regenerated) and starts it with the prompt as its first
// message, or wakes an asleep instance the same way. 409 when the instance
// is already running (type into its pane instead) or the concurrency cap is
// reached.
func (s *Server) startWindowAgentRoute(w http.ResponseWriter, r *http.Request) {
	win, status, msg := s.windowByID(r.PathValue("id"))
	if msg != "" {
		writeError(w, status, msg)
		return
	}
	var req startAgentReq
	if !decodeJSON(w, r, &req) {
		return
	}
	out := s.startWindowAgent(win, r.PathValue("name"), req.Prompt, req.CreatedBy, req.Resume)
	if out.msg != "" {
		writeError(w, out.status, out.msg)
		return
	}
	writeJSON(w, out.status, out.pane)
}

// startWindowAgent is the ONE add-or-wake flow for a window: an instance
// already there is woken through startAgent, a missing one is created as a
// new session in the window. The HTTP route and the bus are adapters over it.
func (s *Server) startWindowAgent(win manager.WindowInfo, name, prompt, createdBy string, resume *bool) startOutcome {
	if s.agents == nil {
		return startOutcome{status: http.StatusServiceUnavailable, msg: agentsUnavailable}
	}
	d, status, msg := s.agentDefinition(name)
	if msg != "" {
		return startOutcome{status: status, msg: msg}
	}
	if ws := s.agentWorkspace(win, name); ws != nil {
		return s.startExistingInstance(ws, d, prompt, resume)
	}
	if s.onSession(d, nil) {
		return s.addAgentSession(win, d, prompt, createdBy, resume)
	}
	return s.addAgentPane(win, d, prompt, createdBy, resume)
}

// addAgentPane adds base d to window win as a tmux session whose first pane
// runs it: the way of every harness but claude, and of claude on a daemon
// with no session runners.
func (s *Server) addAgentPane(win manager.WindowInfo, d agent.Definition, prompt, createdBy string, resume *bool) startOutcome {
	name := d.Name
	if msg := s.agentCapMessage(); msg != "" {
		return startOutcome{status: http.StatusConflict, msg: msg, err: manager.ErrAgentCap}
	}
	dirs, shared, msg := s.windowDirs(win)
	if msg != "" {
		return startOutcome{status: http.StatusInternalServerError, msg: msg}
	}
	l, status, msg := s.resolveAgentLaunch(d, s.agents.InstanceDir(win.ID, win.Name, name), dirs, shared, "", prompt, resume)
	if msg != "" {
		return startOutcome{status: status, msg: msg}
	}
	ws, err := s.mgr.CreateAgentWorkspace(agentSessionName(d), createdBy, win.Name, l)
	if err != nil {
		return startOutcome{status: agentErrStatus(err), msg: err.Error(), err: err}
	}
	if err := s.mgr.SeedWindowMembership(ws.ID, win.Name); err != nil {
		// Without the membership row the window never finds this session
		// again (it walks members), and the next add would make a second one
		// on the same folder: undo, and say so.
		if kerr := s.mgr.KillWorkspace(ws.ID); kerr != nil {
			log.Printf("agent %s: session %s left behind after a membership failure: %v", name, ws.ID, kerr)
		}
		return startOutcome{status: http.StatusInternalServerError, msg: "window membership: " + err.Error(), err: err}
	}
	s.pushPromptLater(ws.Panes[0].ID, l, 0)
	return startOutcome{pane: ws.Panes[0], status: http.StatusCreated}
}

// startExistingInstance wakes an instance already in the window. Saving a
// base renames its instances at once (renameInstances), but that can fail
// or be bypassed by an on-disk edit, and the naming rule itself can change;
// every start repairs the name first as a backstop.
func (s *Server) startExistingInstance(ws *model.Workspace, d agent.Definition, prompt string, resume *bool) startOutcome {
	if err := s.mgr.RenameWorkspace(ws.ID, agentSessionName(d)); err != nil {
		log.Printf("agent %s: session name not refreshed on start: %v", d.Name, err)
	}
	return s.startAgent(ws.ID, d.Name, prompt, resume)
}

// agentSessionName is the session row's title: the base's icon and name,
// or just the name. No icon means no icon — a lens marks the row as an
// agent on its own (the Mac's spark, the web's "agent" tag), so a stand-in
// glyph here would only read as an icon the user never picked.
func agentSessionName(d agent.Definition) string {
	if d.Icon == "" {
		return d.Name
	}
	return d.Icon + " " + d.Name
}

// agentDefinition reads base name: 404 for a name with no base, 503 when
// the base exists but cannot be read (or agents are off on this daemon).
func (s *Server) agentDefinition(name string) (agent.Definition, int, string) {
	if s.agents == nil {
		return agent.Definition{}, http.StatusServiceUnavailable, agentsUnavailable
	}
	d, err := s.agents.Get(name)
	if errors.Is(err, agent.ErrNotFound) {
		return agent.Definition{}, http.StatusNotFound, "no such agent"
	}
	if err != nil {
		return agent.Definition{}, http.StatusServiceUnavailable, err.Error()
	}
	return d, 0, ""
}

// launchOpts is what one start of d in home adds to its base: the window's
// folders plus its shared folder, the env files in load order (the
// instance's last, so it wins), and a walled agent's write roots.
func launchOpts(d agent.Definition, harnessName, home string, dirs []string, shared, prompt string, port int) (agent.LaunchOpts, error) {
	var envFiles []string
	if shared != "" {
		dirs = append(dirs, shared)
		envFiles = append(envFiles, filepath.Join(shared, agent.EnvFile))
	}
	envFiles = append(envFiles, filepath.Join(home, agent.EnvFile))
	opts := agent.LaunchOpts{Dirs: dirs, EnvFiles: envFiles, Prompt: prompt, Port: port}
	roots, err := wallRoots(d, harnessName, home, shared)
	if err != nil {
		return opts, fmt.Errorf("walls: %w", err)
	}
	opts.WriteRoots = roots
	return opts, nil
}

// resolveAgentLaunch turns base d into a ready AgentLaunch for the instance
// folder dir (written here) with dirs as the project folders and shared the
// window's shared folder ("" outside a window), or an HTTP status and
// message explaining why not. The shared folder rides along as one more
// --add-dir, and its .env plus the instance's own are loaded at start by
// ccmuxd env-exec (instance last, so it wins). wsID is the instance's existing session when
// it has one (its chat port is reused), "" for a fresh add.
func (s *Server) resolveAgentLaunch(d agent.Definition, dir string, dirs []string, shared, wsID, prompt string, resume *bool) (manager.AgentLaunch, int, string) {
	h, status, msg := s.resolvePaneAgentHarness(d)
	if msg != "" {
		return manager.AgentLaunch{}, status, msg
	}
	route, status, msg := s.agentRoute(d, h)
	if msg != "" {
		return manager.AgentLaunch{}, status, msg
	}
	if _, err := agent.Bootstrap(dir, d); err != nil {
		return manager.AgentLaunch{}, http.StatusInternalServerError, "instance folder: " + err.Error()
	}
	if err := s.agents.WriteInstanceConfig(d, dir); err != nil {
		return manager.AgentLaunch{}, http.StatusInternalServerError, "instance config: " + err.Error()
	}
	port, status, msg := s.agentPort(wsID, d.Name, h)
	if msg != "" {
		return manager.AgentLaunch{}, status, msg
	}
	opts, err := launchOpts(d, h.Name, dir, dirs, shared, prompt, port)
	if err != nil {
		return manager.AgentLaunch{}, http.StatusInternalServerError, err.Error()
	}
	// The sidecar first: resumeSession reads history through it, so on a
	// fresh host a "continue" start would otherwise refuse before the
	// sidecar ever landed.
	if status, msg = s.claudeStart(d, h, dir, &opts); msg != "" {
		return manager.AgentLaunch{}, status, msg
	}
	if opts.Session, err = s.resumeSession(d, h, dir, resume); err != nil {
		return manager.AgentLaunch{}, http.StatusBadGateway, err.Error()
	}
	l := agent.LaunchCommand(d, h, s.agents.Dir(d.Name), opts)
	return manager.AgentLaunch{Name: d.Name, Version: d.Version, Harness: h, Persist: l.Persist, Deliver: l.Deliver, CWD: dir, RouteAccount: route, Prompt: prompt, Port: port}, 0, ""
}

func (s *Server) resolvePaneAgentHarness(d agent.Definition) (harness.Harness, int, string) {
	if s.mgr.Harnesses == nil {
		return harness.Harness{}, http.StatusServiceUnavailable, agentsUnavailable
	}
	h, err := s.mgr.Harnesses.Resolve(d.Harness)
	if err != nil {
		return harness.Harness{}, http.StatusBadRequest, "agent harness: " + err.Error()
	}
	if d.Walls && h.Name != harness.Builtin {
		return harness.Harness{}, http.StatusBadRequest, "walls on " + h.Name + " require session runners (systemd)"
	}
	return h, 0, ""
}

// claudeStart fills a claude start's sidecar (sidecarFor) and, for an
// isolated base, what its capabilities load (isolatedFor); nothing for
// another harness.
func (s *Server) claudeStart(d agent.Definition, h harness.Harness, dir string, opts *agent.LaunchOpts) (int, string) {
	var status int
	var msg string
	if opts.Serve, opts.Node, status, msg = s.sidecarFor(h, dir); msg != "" || h.Name != harness.Builtin || !d.Isolated {
		return status, msg
	}
	if opts.Isolated, msg = s.isolatedFor(d); msg != "" {
		return http.StatusServiceUnavailable, msg
	}
	return 0, ""
}

// isolatedFor resolves an isolated base's capabilities against the
// catalog and this host's installed plugins, and names the peers shim the
// session gets in place of the one the user's config would bring.
func (s *Server) isolatedFor(d agent.Definition) (*agent.IsolatedLaunch, string) {
	claudeDir, err := agent.ClaudeConfigDir()
	if err != nil {
		return nil, "isolated agent: " + err.Error()
	}
	peers, err := lookPeersShim()
	if err != nil {
		return nil, "isolated agent: the peers shim (ccmux-peers) is not installed: " + err.Error()
	}
	in, err := s.agents.IsolatedLaunchFor(d, claudeDir, peers)
	if err != nil {
		return nil, "isolated agent: " + err.Error()
	}
	return in, ""
}

// lookPeersShim finds the peers shim an isolated start runs; tests stub it.
var lookPeersShim = func() (string, error) { return harness.LookPath("ccmux-peers") }

// sidecarFor is the claude sidecar for a claude start, nothing for another
// harness. The sidecar and its SDK land under the agents root at every
// start (a version bump installs once); a host without node or npm gets
// that said here, not a pane that dies on its first line. The instance
// folder dir is also marked trusted with external includes approved in the
// user's Claude Code config: the headless session asks nobody and would
// otherwise drop the instance's @-imports without a word.
func (s *Server) sidecarFor(h harness.Harness, dir string) (serve, node string, status int, msg string) {
	if h.Name != harness.Builtin {
		return "", "", 0, ""
	}
	serve, node, err := s.ensureSidecar()
	if err != nil {
		return "", "", http.StatusServiceUnavailable, err.Error()
	}
	if err := agent.ApproveClaudeProject(s.claudeConfig, dir); err != nil {
		return "", "", http.StatusServiceUnavailable, err.Error()
	}
	return serve, node, 0, ""
}

// resumeSession is the session this start continues: the instance's
// newest, when the caller asked to resume or (asked nothing) the base says
// start: continue; "" for a fresh conversation, for a harness with no chat,
// and for an instance with no session yet.
func (s *Server) resumeSession(d agent.Definition, h harness.Harness, dir string, resume *bool) (string, error) {
	want := d.Start == "continue"
	if resume != nil {
		want = *resume
	}
	if !want || !agent.HasChat(h.Name) {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sessions, err := s.offlineSessions(ctx, h.Name, dir)
	if err != nil {
		// Asked to continue and unable to find what: refuse rather than
		// start a fresh conversation the caller did not ask for.
		return "", fmt.Errorf("cannot find the conversation to continue: %w", err)
	}
	if len(sessions) == 0 {
		return "", nil
	}
	return sessions[0].ID, nil
}

// agentPort is the chat server port for an instance: the one its pane was
// started with before (read back from the persisted command, so a wake
// keeps the address), else a fresh free port. 0 for a harness with no chat.
func (s *Server) agentPort(wsID, name string, h harness.Harness) (int, int, string) {
	if !agent.HasChat(h.Name) {
		return 0, 0, ""
	}
	if p := s.mgr.AgentPane(wsID, name); p != nil {
		if port := agent.ChatPort(p.StartupCommand); port != 0 {
			return port, 0, ""
		}
	}
	port, err := agent.FreePort()
	if err != nil {
		return 0, http.StatusInternalServerError, "no free port for the agent's chat server: " + err.Error()
	}
	return port, 0, ""
}

// pushPromptLater delivers a chat-serving instance's first message through
// its server once it is up. Runs off the request: the pane is already live
// and the human sees the harness come up; a push failure is logged, not a
// 5xx. notices is the last quiet notice folded into the prompt (0: none),
// marked delivered only once the prompt is.
func (s *Server) pushPromptLater(paneID string, l manager.AgentLaunch, notices int64) {
	if l.Port == 0 || l.Prompt == "" {
		// The prompt rode on the launch line, which went through.
		s.markQuietNotices(paneID, notices)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		// Under the pane's push lock: a bus message retried during this start
		// must queue behind the first prompt, not interleave with it.
		err := s.mgr.PushLocked(paneID, func() error { return agent.PushPrompt(ctx, l.Port, l.Prompt) })
		if err != nil {
			log.Printf("agent %s: first prompt not delivered: %v", l.Name, err)
			return // the quiet notices in it keep waiting for the next handover
		}
		s.markQuietNotices(paneID, notices)
	}()
}

// agentRoute picks the instance's llm account: the base's pin when it names
// one (and the harness may use that kind), else no override at all — the
// proxy resolves the pane against the harness's own kinds and order, which
// is the same answer without freezing today's choice into the pane.
func (s *Server) agentRoute(d agent.Definition, h harness.Harness) (string, int, string) {
	if d.Account == "" {
		if err := s.checkHarnessAccounts(h); err != nil {
			return "", http.StatusConflict, err.Error()
		}
		return "", 0, ""
	}
	if s.llm == nil {
		return "", http.StatusServiceUnavailable, "the agent pins an llm account but llm routing is not available on this daemon"
	}
	kind, err := s.llm.KindOf(d.Account)
	if err != nil {
		return "", http.StatusBadRequest, "agent account: " + err.Error()
	}
	if !kindAllowed(h.AccountKinds, kind) {
		return "", http.StatusBadRequest, "agent account " + d.Account + " is kind " + kind + ", which the " + h.Name + " harness cannot use"
	}
	return d.Account, 0, ""
}

// startAgent is the ONE wake flow for an existing agent session wsID: cap
// and "already running" first (before any side effect), then launch
// resolution (which refreshes the instance folder's generated config), then
// the start into its pane, then the first prompt. An archived session is
// revived instead, with this launch and its prompt typed in place of the
// persisted line. Returns the pane, the HTTP status a transport would answer
// with (200 woken) and the refusal message, "" when it went through. The
// window route, the bus and the lifecycle loop are all adapters over this.
//
// An instance that runs as a session, not in a pane, is started by its own
// flow (agentsessions.go); what follows here is the pane's.
func (s *Server) startAgent(wsID, name, prompt string, resume *bool) startOutcome {
	if out, ok := s.startAgentSession(wsID, name, prompt, resume); ok {
		return out
	}
	return s.startAgentPane(wsID, name, prompt, resume)
}

func (s *Server) startAgentPane(wsID, name, prompt string, resume *bool) startOutcome {
	ws, existing, refusal := s.agentSessionReady(wsID, name)
	if refusal.msg != "" {
		return refusal
	}
	d, status, msg := s.agentDefinition(name)
	if msg != "" {
		return startOutcome{status: status, msg: msg}
	}
	dirs, shared, status, msg := s.windowDirsOfPane(existing.ID)
	if msg != "" {
		return startOutcome{status: status, msg: msg}
	}
	prompt, notices := s.withQuietNotices(existing.ID, prompt)
	l, status, msg := s.resolveAgentLaunch(d, ws.RepoPath, dirs, shared, wsID, prompt, resume)
	if msg != "" {
		return startOutcome{status: status, msg: msg}
	}
	if out := s.launchIntoAgentSession(ws, existing.ID, l); out.msg != "" {
		return out
	}
	s.pushPromptLater(existing.ID, l, notices)
	return startOutcome{pane: s.mgr.AgentPane(wsID, name), status: http.StatusOK}
}

// agentSessionReady is startAgent's pre-flight: the session must be base
// name's, still have its agent pane, not be running, and the cap must have
// room. The refusal's msg is "" when every check passed.
func (s *Server) agentSessionReady(wsID, name string) (*model.Workspace, *model.Pane, startOutcome) {
	ws := s.mgr.Workspace(wsID)
	if ws == nil || ws.Agent != name {
		return nil, nil, startOutcome{status: http.StatusNotFound, msg: "no session for agent " + name + " here"}
	}
	existing := s.mgr.AgentPane(wsID, name)
	if existing == nil {
		return nil, nil, startOutcome{status: http.StatusConflict, msg: "agent " + name + "'s session lost its agent pane — remove the session and add the agent again"}
	}
	if ws.Status == model.StatusLive && !s.mgr.PaneAtShell(existing.ID) {
		return nil, nil, startOutcome{pane: existing, status: http.StatusConflict, msg: "agent " + name + " is running in this window — type into its pane", err: manager.ErrAgentRunning}
	}
	if msg := s.agentCapMessage(); msg != "" {
		return nil, nil, startOutcome{status: http.StatusConflict, msg: msg, err: manager.ErrAgentCap}
	}
	return ws, existing, startOutcome{}
}

// launchIntoAgentSession types the launch into a live agent session's pane,
// or revives an archived session with it (the replay carries the prompt).
// The outcome's msg is "" when it went through.
func (s *Server) launchIntoAgentSession(ws *model.Workspace, paneID string, l manager.AgentLaunch) startOutcome {
	if ws.Status != model.StatusLive {
		if _, err := s.mgr.ReviveAgentWorkspace(ws.ID, l); err != nil {
			return startOutcome{status: agentErrStatus(err), msg: "revive agent session: " + err.Error(), err: err}
		}
		return startOutcome{}
	}
	if err := s.mgr.StartAgentInPane(paneID, l); err != nil {
		return startOutcome{status: agentErrStatus(err), msg: err.Error(), err: err}
	}
	return startOutcome{}
}

// windowDirsOfPane is windowDirs for the window the pane's session sits in
// (its RESOLVED window, not the legacy column). A session outside any
// window launches with no project folders and no shared folder, and the
// log says so at every such start; an unreadable window table is a refusal
// (status, message), because a launch with no folders would be persisted as
// the agent's recipe.
func (s *Server) windowDirsOfPane(paneID string) ([]string, string, int, string) {
	group, ok := s.mgr.GroupForPane(paneID)
	if !ok || group == "" {
		log.Printf("agent pane %s: its session is in no shared window; launching without project folders", paneID)
		return nil, "", 0, ""
	}
	win, status, msg := s.windowByName(group)
	if status == http.StatusNotFound {
		log.Printf("agent pane %s: group %q is not a shared window; launching without project folders", paneID, group)
		return nil, "", 0, ""
	}
	if msg != "" {
		return nil, "", status, msg
	}
	dirs, shared, msg := s.windowDirs(win)
	if msg != "" {
		return nil, "", http.StatusInternalServerError, msg
	}
	return dirs, shared, 0, ""
}

// startOutcome is what startAgent hands its adapters: the pane, the HTTP
// status a transport answers with, the refusal message ("" = went through),
// and the manager's sentinel when one caused the refusal — so a non-HTTP
// caller can tell "already running" from a real failure without parsing text.
type startOutcome struct {
	pane   *model.Pane
	status int
	msg    string
	err    error
}

// agentErrStatus maps the manager's refusals to HTTP: the cap and a duplicate
// instance are 409 (try again later / it is running), the rest 400.
func agentErrStatus(err error) int {
	if errors.Is(err, manager.ErrAgentRunning) || errors.Is(err, manager.ErrAgentCap) || errors.Is(err, manager.ErrPaneBusy) {
		return http.StatusConflict
	}
	return http.StatusBadRequest
}

// sleepErrStatus is 409 for a sleep that is refused for now (a message the
// agent has not read yet), 500 for one that failed.
func sleepErrStatus(err error) int {
	if errors.Is(err, runner.ErrPromptWaiting) {
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

// agentCapMessage is "" while another agent may start.
func (s *Server) agentCapMessage() string {
	if s.agentsMax > 0 && s.mgr.RunningAgents() >= s.agentsMax {
		return "agent concurrency cap reached (" + strconv.Itoa(s.agentsMax) + " running) — wait for one to go idle, or raise -agents-max"
	}
	return ""
}

// sleepWindowAgent: DELETE /v1/windows/{id}/agents/{name} puts the instance
// to sleep the way idle exit does: the session and its folder stay (the
// project's own instructions, memory and log for that agent), the pane drops
// to its shell. Removing the session is the session's own Remove.
func (s *Server) sleepWindowAgent(w http.ResponseWriter, r *http.Request) {
	win, status, msg := s.windowByID(r.PathValue("id"))
	if msg != "" {
		writeError(w, status, msg)
		return
	}
	ws := s.agentWorkspace(win, r.PathValue("name"))
	if ws == nil {
		writeError(w, http.StatusNotFound, "agent not added to this window")
		return
	}
	if p := s.mgr.AgentPane(ws.ID, ws.Agent); p != nil && (p.Runtime == model.RuntimeRunner || ws.Status == model.StatusLive) {
		if err := s.mgr.SleepAgent(p.ID); err != nil {
			writeError(w, sleepErrStatus(err), err.Error())
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
