// Package manager orchestrates the daemon: it owns the tmux Server, the durable
// Store, and one live session.Controller per hosted workspace, and exposes the
// operations the API serves (create/spawn/list/attach/kill).
package manager

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/autoconfirm"
	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/session"
	"ccmux.dev/ccmuxd/internal/shellint"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
)

const defaultCols, defaultRows = 80, 24

// maxCols/maxRows bound what a lens may drive a pane to. Measured on tmux 3.6b:
// `resize-window -x 20000` fails outright with "width too large" and leaves the
// size unchanged, so anything past 10000 is not a size tmux will ever hold. (The
// `new-session` path behaves differently — it clamps 20000 to 10000 and only
// errors at 65536 — which is why the limit is stated in terms of resize-window,
// the call ResizePane actually makes.) Rejecting here turns a per-resize tmux
// error into one clear rejection at the API edge.
const maxCols, maxRows = 10000, 10000

type entry struct {
	ws   *model.Workspace
	ctrl *session.Controller // nil when cold
	// runners are the workspace's runner sessions' panes, held beside
	// ws.Panes, which stays tmux's own list (runnerpanes.go).
	runners []*model.Pane
	// mainPane is the runner pane of the repo's main session (its session
	// on the thread page: kind lead, in no thread), "" when it has none.
	mainPane string
	// plannerPane is the runner pane of the repo's planner (kind planner),
	// "" when it has none.
	plannerPane string
	// coworkerPanes are the runner panes of the repo's peer co-worker
	// sessions (kind coworker, in no thread).
	coworkerPanes map[string]bool
}

// Manager is the daemon's core. Safe for concurrent use.
type Manager struct {
	server *tmux.Server
	store  store.Store
	// drivers remembers who last typed in each workspace (drivers.go).
	drivers drivers
	ctx     context.Context
	events  *firehose
	// taskSigs is each task worker's last hook signal (tasks.go).
	taskSigs taskSignals
	// taskRoutes are the task workers' own dev-server routes, name → port,
	// and taskPorts the ports worker panes listen on now (taskserve.go).
	// Both guarded by mu.
	taskRoutes map[string]int
	taskPorts  map[int]bool

	// LocalURL is the daemon's own loopback base URL (e.g. http://127.0.0.1:7890),
	// injected into every hosted pane's env as CCMUX_DAEMON_URL so on-host hooks
	// (the git co-author trailer) reach the daemon with zero config. Empty = omit.
	LocalURL string
	// LLMProxyURL is the base URL of the LLM proxy when it runs as its own
	// service (internal/llmserve), e.g. http://127.0.0.1:7901. "" means the
	// proxy runs in this daemon, at LocalURL. A pane's ANTHROPIC_BASE_URL is
	// built on it (claudeEnv).
	LLMProxyURL string

	// HooksSocket is the daemon's Claude Code hooks Unix socket path, injected into
	// every hosted pane's env as CCMUX_HOOKS_SOCK so ccmux-notify.sh sends hosted
	// panes' attention to the DAEMON — not to the native app, which listens on its
	// own /tmp/ccmux-hooks.sock for local panes. This keeps the two hook streams
	// separate: without it the last binder of a shared path stole the other's
	// hooks (hosted attention flash died whenever the app ran). Empty = omit.
	HooksSocket string
	// SessionSink receives Claude session lifecycle signals once a hook has been
	// resolved to a pane (wired to the peers bus at startup). A plain func keeps
	// the manager from importing the bus for one call.
	SessionSink func(paneID, sessionID string, sig model.SessionSignal)
	// SessionLiveFn asks the peers bus whether a pane holds a running Claude
	// session, which is how a non-shell foreground is told apart: Claude at work,
	// or the pane repurposed for something else entirely.
	SessionLiveFn func(paneID string) bool

	// ExtraPaneEnv, when set, contributes additional per-pane env vars (the peers
	// bus injects its bearer token here). Set once at startup, before any pane is
	// created. Nil = no extras.
	ExtraPaneEnv func(paneID string) map[string]string
	// OpencodePlugin returns the path of the Meridian opencode plugin when
	// Meridian is installed, else "" (main wires meridian.PluginPath). Stamped
	// into every pane's OPENCODE_CONFIG_CONTENT at creation; see opencode.go.
	OpencodePlugin func() string
	// Agents is the base-agent store the lifecycle loop reads policy from
	// (idle exit, keep-alive, version); nil disables the loop.
	Agents *agent.Store
	// WakeAgent restarts an asleep instance; wired by the api layer, which
	// owns launch resolution (harness, route, instance config).
	WakeAgent func(wsID, name string) error
	// OpenTasksForPane reports the open delegations a pane owes (worker side
	// only; a requester may sleep and is woken by the update). An agent with
	// open work is never put to sleep. Wired from the peers bus; nil = 0.
	OpenTasksForPane func(paneID string) int
	// Watched reports whether a lens at a screen is looking at this workspace
	// right now; a pane that finishes under someone's eyes never starts to
	// flash (see attention_seen.go). Wired from the api's presence hub; nil
	// means nobody is ever watching.
	Watched func(wsID string) bool
	// AgentsMax caps running agent panes daemon-wide (0 = no cap); checked
	// inside CreateAgentWorkspace/StartAgentInPane/ReviveAgentWorkspace under
	// agentStartMu.
	AgentsMax    int
	activity     agentActivity
	restart      autoRestart // Claude auto restart after an update (autorestart.go)
	agentStartMu sync.Mutex
	wakeBackoff  wakeBackoff
	starting     startMarks

	// PaneLLMRoute, when set, points a pane's llm route at a named account
	// (wired to llmproxy.SetPaneRoute in main). Harness starts use it for
	// harnesses that can only talk to one kind of upstream — the route must
	// hold BEFORE the startup command types, or the harness's first request
	// races the routing decision.
	PaneLLMRoute func(paneID, account string) error

	// ProxyHoldsAuth, when set, reports whether every account in paneID's
	// resolved LLM proxy pool holds its own credential (no pass-through),
	// given the pane's harness name (which may not be persisted yet).
	// When true, claudeEnv stamps ProxyOAuthPlaceholder into
	// CLAUDE_CODE_OAUTH_TOKEN so Claude Code never blocks on an expired
	// ~/.claude/.credentials.json before reaching the proxy.
	ProxyHoldsAuth func(paneID, harnessName string) bool

	// OnMembershipChange hears every workspace entering or leaving a shared
	// window (membership.go), in the order they happen; nil hears nothing.
	// Called inline with no lock held: it must not block.
	OnMembershipChange func(MembershipChange)

	// Harnesses resolves named harnesses for spawn and revive (see
	// internal/harness). Set once at startup; nil disables harness spawns and
	// makes revive treat every pane as legacy (autoconfirm armed).
	Harnesses *harness.Service

	// PaneSandbox wraps a tmux-hosted harness launch command through srtwrap
	// when global Sandbox is on and the workspace's repo policy is not "off".
	// Returns an error to fail closed before opening or mutating a pane.
	PaneSandbox func(ws *model.Workspace, pane *model.Pane, cmd string) (string, error)
	// CleanupPaneSandbox removes per-pane sandbox files (spec, control socket,
	// violations log) when a tmux pane closes or goes cold, and removes ownDir
	// when permanent is true.
	CleanupPaneSandbox func(paneID string, permanent bool)

	// RunnerLiveness asks the session supervisor where a runner session is
	// ("running", "asleep", "done"); nil, or an error from it, answers from
	// the pane's last row. EndRunnerSession ends one, for a workspace deleted
	// under it. Both are wired at startup when session runners are on.
	RunnerLiveness   func(sessionID string) (string, error)
	EndRunnerSession func(sessionID string) error
	// SleepAgentSession puts a role agent's session to sleep (the api's one
	// door, which knows whether its base starts fresh the next time). Nil on
	// a daemon with no session supervisor.
	SleepAgentSession func(sessionID string) error

	// OnDevhostChange, when set, is invoked (on its own goroutine) after any
	// dev-hostname or dev-setting mutation so the devhost server reconciles.
	// Set once at startup. Nil = no dev serving.
	OnDevhostChange func()
	// WorkspaceDevMux, when set, returns the dev-mux.sock paths of active
	// srt-walled interactive sessions belonging to wsID (lead first). Wired at
	// startup when session runners are on.
	WorkspaceDevMux func(wsID string) []string
	// DevMuxBridges, when set, reports whether the sandbox behind a dev-mux
	// socket carries port out to the host. Such a socket answers on that
	// port whoever serves it, so a hostname is never routed through it.
	DevMuxBridges func(socket string, port int) bool
	// DevServerGone, when set, is told a repo was removed or archived: its
	// dev server unit is stopped and its files go (internal/devserver).
	DevServerGone func(wsID string)

	targetCacheMu sync.Mutex
	targetCache   map[devhost.ForwardKey]cachedDevTarget

	// paneTitleDefaults holds the #{pane_title} values that mean "no program set
	// a title" (the tmux host's name) — see panetitle.go.
	paneTitleDefaults map[string]bool

	mu   sync.RWMutex
	byID map[string]*entry
	// runnerIDs is every pane id a runner session has or had, ended ones
	// included (runnerpanes.go). Guarded by mu.
	runnerIDs map[string]bool
	// runnerReminders are the runner panes' pending idle reminders
	// (runnerremind.go).
	runnerReminders reminders

	// viewsMu guards windowCache — the store-backed snapshot the group
	// resolver reads, kept so resolution never does I/O under the peers bus
	// mutex. See windows.go.
	viewsMu     sync.Mutex
	windowCache *windowState
}

// New builds a Manager. ctx bounds the lifetime of spawned control connections.
func New(ctx context.Context, server *tmux.Server, st store.Store) *Manager {
	m := &Manager{
		server: server, store: st, ctx: ctx, events: newFirehose(),
		byID: map[string]*entry{}, paneTitleDefaults: defaultPaneTitles(), runnerIDs: map[string]bool{},
	}
	m.activity.save = m.persistActivity
	m.taskSigs.save = m.persistTaskSignal
	return m
}

// SubscribeEvents registers a global firehose consumer (the /v1/events endpoint).
// The returned channel is closed by UnsubscribeEvents.
func (m *Manager) SubscribeEvents() (int, <-chan Event) { return m.events.subscribe() }

// UnsubscribeEvents drops a firehose consumer.
func (m *Manager) UnsubscribeEvents(id int) { m.events.unsubscribe(id) }

// Start brings up the tmux server and reconciles the registry against live
// sessions: existing managed sessions are adopted (control connection reopened),
// the rest are marked cold and await an explicit revive.
func (m *Manager) Start() error {
	if err := m.server.EnsureStarted(); err != nil {
		return err
	}
	// The server may predate this daemon (it survives restarts/upgrades) and
	// -f only applies at spawn: re-source so config changes reach it. Non-fatal
	// — a sourcing error must not keep sessions dark.
	if err := m.server.SourceConfig(); err != nil {
		log.Printf("tmux source-file: %v", err)
	}
	saved, err := m.store.Load()
	if err != nil {
		return err
	}
	m.loadActivity()
	m.loadTaskSignals()
	live := map[string]bool{}
	metas, _ := m.server.ListManaged()
	for _, meta := range metas {
		live[meta.WorkspaceID] = true
	}
	for _, ws := range saved {
		// Agents first in sessions saved before that rule; the store catches
		// up on the next change to the order.
		ws.Panes = agentsFirst(ws.Panes)
		renumber(ws.Panes)
		m.adopt(ws, live[ws.ID])
	}
	return nil
}

func (m *Manager) adopt(ws *model.Workspace, isLive bool) {
	if !isLive {
		ws.Status = model.StatusCold
		_ = m.store.SetWorkspaceStatus(ws.ID, model.StatusCold)
		m.mu.Lock()
		m.byID[ws.ID] = &entry{ws: ws}
		m.mu.Unlock()
		return
	}
	ctrl, err := session.Open(m.ctx, m.server, ws.TmuxSession, ws.ID)
	if err != nil {
		// The tmux session IS alive — we just could not attach to it. Saying
		// nothing here is how a workspace full of running Claudes disappears from
		// every lens with no trace of why; the reconciler retries it shortly.
		log.Printf("adopt: workspace %s (%s) is live in tmux but attach failed: %v",
			ws.ID, ws.TmuxSession, err)
		ws.Status = model.StatusCold
		m.mu.Lock()
		m.byID[ws.ID] = &entry{ws: ws}
		m.mu.Unlock()
		return
	}
	ws.Status = model.StatusLive
	// Persist it. Only the cold branch used to write, so a workspace that ever
	// went cold stayed cold in the registry forever — every later boot adopted it
	// as live in memory while the database kept insisting otherwise.
	_ = m.store.SetWorkspaceStatus(ws.ID, model.StatusLive)
	m.mu.Lock()
	m.byID[ws.ID] = &entry{ws: ws, ctrl: ctrl}
	m.mu.Unlock()
	go m.watch(ws.ID, ctrl)
}

// CreateWorkspace creates a new hosted workspace with an initial pane. group
// ("" = none) is the shared sidebar group it starts in — set before the
// workspace-added publish so a Mac's adoption sweep can honor it immediately.
func (m *Manager) CreateWorkspace(name, repoPath, cwd, startupCmd, createdBy, group string) (*model.Workspace, error) {
	wsID := uuid.NewString()
	sessionName := model.SessionName(model.Slug(repoPath), wsID)
	if cwd == "" {
		cwd = repoPath
	}
	pane0 := m.newPane(wsID, cwd, startupCmd, createdBy)
	ws := &model.Workspace{
		ID: wsID, Name: name, RepoPath: repoPath, CreatedBy: createdBy,
		CreatedAt: nowMillis(), TmuxSession: sessionName, Status: model.StatusLive,
		Group: group, Panes: []*model.Pane{pane0},
	}
	deliverCmd, wrapped, err := m.wrapPaneCommand(ws, pane0, pane0.StartupCommand)
	if err != nil {
		return nil, err
	}
	ctrl, err := m.openSession(wsID, sessionName, cwd, pane0)
	if err != nil {
		if wrapped {
			m.cleanupPaneSandbox(pane0.ID, true)
		}
		return nil, err
	}
	m.deliverStartup(ctrl, pane0.ID, deliverCmd, true)
	if err := m.registerWorkspace(ws, ctrl); err != nil {
		if wrapped {
			m.cleanupPaneSandbox(pane0.ID, true)
		}
		return nil, err
	}
	return ws, nil
}

// openSession creates a new workspace's tmux session with pane0 adopted as
// its first window, sized like every other pane start.
func (m *Manager) openSession(wsID, sessionName, cwd string, pane0 *model.Pane) (*session.Controller, error) {
	if err := m.server.NewSession(sessionName, cwd, defaultCols, defaultRows, m.paneEnv(nil, pane0.ID, pane0.Harness)); err != nil {
		return nil, err
	}
	ctrl, err := session.Open(m.ctx, m.server, sessionName, wsID)
	if err != nil {
		return nil, err
	}
	win, tmuxPane, err := ctrl.FirstWindow()
	if err != nil {
		ctrl.Close()
		return nil, err
	}
	if err := ctrl.AdoptWindow(pane0.ID, win, tmuxPane); err != nil {
		ctrl.Close()
		return nil, err
	}
	_ = ctrl.Resize(pane0.ID, defaultCols, defaultRows)
	return ctrl, nil
}

// registerWorkspace persists a freshly opened workspace, starts watching its
// session and announces it. A workspace that cannot be saved is not
// registered: the lens must never see a session the next restart forgets.
func (m *Manager) registerWorkspace(ws *model.Workspace, ctrl *session.Controller) error {
	if err := m.store.SaveWorkspace(ws); err != nil {
		return err
	}
	for _, p := range ws.Panes {
		_ = m.savePane(p)
	}
	m.mu.Lock()
	m.byID[ws.ID] = &entry{ws: ws, ctrl: ctrl}
	m.mu.Unlock()
	go m.watch(ws.ID, ctrl)
	m.events.publish(Event{Kind: "workspace-added", WorkspaceID: ws.ID})
	return nil
}

// SpawnPane adds a pane (tmux window) to a live workspace.
func (m *Manager) SpawnPane(wsID, cwd, startupCmd, createdBy string) (*model.Pane, error) {
	return m.spawnPane(wsID, cwd, startupCmd, startupCmd, createdBy, "", true, "")
}

// SpawnHarnessPane adds a pane that runs a named harness: the harness's
// command is typed into the new shell and its NAME is recorded on the pane,
// so revive and the lenses know what this pane is without guessing from
// command text. A non-empty routeAccount points the new pane's llm route at
// that account before the command types (the api layer resolves it — codex
// panes must reach the ChatGPT upstream, not the default Anthropic one).
func (m *Manager) SpawnHarnessPane(wsID, cwd, createdBy string, h harness.Harness, routeAccount string) (*model.Pane, error) {
	return m.spawnPane(wsID, cwd, h.Command, h.Command, createdBy, h.Name, h.Autoconfirm, routeAccount)
}

// routeLLM applies a harness's llm account pairing to a pane. Empty account
// is "leave routing alone"; a pairing with no wired hook is a loud error —
// starting a harness whose traffic would silently go to the wrong upstream
// is worse than refusing.
func (m *Manager) routeLLM(paneID, account string) error {
	if account == "" {
		return nil
	}
	if m.PaneLLMRoute == nil {
		return fmt.Errorf("pane needs llm route %q but llm routing is not available on this daemon", account)
	}
	return m.PaneLLMRoute(paneID, account)
}

// ErrPaneBusy refuses a harness start into a pane whose foreground is not a
// bare shell: keystrokes into a running program are input, not startup.
var ErrPaneBusy = errors.New("pane is busy")

// StartHarnessInPane types a harness's command into an EXISTING pane's shell
// and records the pane as that harness — the picker's "start it here", as
// opposed to SpawnHarnessPane's new tab. The harness command also becomes the
// pane's startup command, so a revive brings the harness back. routeAccount
// as in SpawnHarnessPane, applied before the command types.
func (m *Manager) StartHarnessInPane(paneID string, h harness.Harness, routeAccount string) error {
	return m.startInPane(paneID, h, h.Command, h.Command, routeAccount)
}

// startInPane is StartHarnessInPane with the persisted and delivered
// commands split: an agent start records the plain launch line but types
// it with a one-shot first prompt appended (internal/agent.Launch).
func (m *Manager) startInPane(paneID string, h harness.Harness, persist, deliver, routeAccount string) error {
	m.mu.Lock()
	e, p := m.findPaneLocked(paneID)
	if p == nil {
		m.mu.Unlock()
		return fmt.Errorf("unknown pane %s", paneID)
	}
	if e.ctrl == nil {
		m.mu.Unlock()
		return fmt.Errorf("workspace %s not live", e.ws.ID)
	}
	if !atBareShell(p) {
		m.mu.Unlock()
		return fmt.Errorf("%w (%s is running)", ErrPaneBusy, strings.TrimSpace(p.RawCommand))
	}
	ctrl, wsID := e.ctrl, e.ws.ID
	wsCopy, probe := *e.ws, *p
	probe.Harness = h.Name
	m.mu.Unlock()
	// Route before recording anything: a pane must not claim a harness whose
	// start was refused.
	if err := m.routeLLM(paneID, routeAccount); err != nil {
		return err
	}
	wrappedDeliver, _, err := m.wrapPaneCommand(&wsCopy, &probe, deliver)
	if err != nil {
		return err
	}
	m.mu.Lock()
	p.Harness = h.Name
	p.StartupCommand = persist
	// A terminal that becomes an agent moves up with the other agents.
	e.ws.Panes = agentsFirst(e.ws.Panes)
	ordered := renumber(e.ws.Panes)
	saved := *p
	m.mu.Unlock()
	_ = m.savePane(&saved)
	if err := m.store.UpdatePanePositions(wsID, ordered); err != nil {
		log.Printf("workspace %s: pane order not persisted (lenses still follow it until restart): %v", wsID, err)
	}
	m.deliverStartup(ctrl, paneID, wrappedDeliver, h.Autoconfirm)
	m.events.publish(Event{Kind: "workspace-status", WorkspaceID: wsID})
	return nil
}

// HarnessForPane returns the harness recorded on a pane ("" for a plain
// shell or an unknown pane) — what the llm-route API checks a route change
// against, so a dialect mismatch is refused at click time, not discovered as
// 404s in the pane.
func (m *Manager) HarnessForPane(paneID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, p := m.findPaneLocked(paneID); p != nil {
		return p.Harness
	}
	return ""
}

// KillPane kills one pane (SIGTERM through tmux) and drops it from the
// workspace — the generic close-a-pane path behind a hosted tab's ✕ in any
// lens. Idempotent: a pane the workspace doesn't hold is a no-op.
//
// The last pane is the exception: rather than drop it and leave a paneless
// workspace, the session is archived and the pane row stays on as its revive
// recipe. See the isLast branch below.
func (m *Manager) KillPane(wsID, paneID string) error {
	e := m.entry(wsID)
	if e == nil {
		return fmt.Errorf("%w %s", ErrUnknownWorkspace, wsID)
	}
	m.mu.RLock()
	held := false
	for _, p := range e.ws.Panes {
		if p.ID == paneID {
			held = true
			break
		}
	}
	isLast := held && len(e.ws.Panes) == 1
	m.mu.RUnlock()
	if !held {
		return nil
	}
	// Closing the last pane ends the session instead of leaving a paneless
	// workspace behind. A zero-pane row cannot be revived (ReviveWorkspace reads
	// pane 0 for the session's cwd) so it lingers in every lens as a cold row
	// that does nothing when clicked. Archiving kills the tmux session and keeps
	// the recipe, which is the same end state as "Close Session" — and unlike a
	// delete it does not destroy the layout, hostnames, or dev command.
	if isLast {
		// Re-checked under the write lock: a pane may have been spawned since the
		// read above, and archiving on the stale count would kill a live session.
		// If it raced, fall through and close the pane the ordinary way.
		_, err := m.archiveIf(wsID, func(e *entry) bool {
			return len(e.ws.Panes) == 1 && e.ws.Panes[0].ID == paneID
		})
		if !errors.Is(err, errArchiveRaced) {
			return err
		}
	}
	if e.ctrl != nil {
		if err := e.ctrl.KillPane(paneID); err != nil {
			return err
		}
	}
	m.dropPane(wsID, paneID)
	m.events.publish(Event{Kind: "workspace-status", WorkspaceID: wsID})
	return nil
}

// SpawnEphemeralPane adds a pane whose startup command is delivered once but
// never persisted: a revive brings the pane back as a plain shell. This is the
// peers-bus teammate spawn — the birth prompt must fire exactly once.
func (m *Manager) SpawnEphemeralPane(wsID, cwd, oneShotCmd, createdBy string) error {
	_, err := m.spawnPane(wsID, cwd, "", oneShotCmd, createdBy, "", true, "")
	return err
}

// spawnPane creates the pane with persistCmd on record while deliverCmd is what
// actually types into the new shell — equal for normal panes, split for
// ephemeral ones. harnessName overrides the startup-command guess when the
// caller knows what this pane is for; confirm gates the autoconfirm watcher.
func (m *Manager) spawnPane(wsID, cwd, persistCmd, deliverCmd, createdBy, harnessName string, confirm bool, routeAccount string) (*model.Pane, error) {
	e := m.entry(wsID)
	if e == nil || e.ctrl == nil {
		return nil, fmt.Errorf("workspace %s not live", wsID)
	}
	if cwd == "" {
		cwd = e.ws.RepoPath
	}
	p := m.newPane(wsID, cwd, persistCmd, createdBy)
	if harnessName != "" {
		p.Harness = harnessName
	}
	// Route before the window exists: no pane to clean up on refusal, and the
	// startup command below must already see the right upstream.
	if err := m.routeLLM(p.ID, routeAccount); err != nil {
		return nil, err
	}
	wrappedCmd, wrapped, err := m.wrapPaneCommand(e.ws, p, deliverCmd)
	if err != nil {
		return nil, err
	}
	if err := e.ctrl.SpawnWindow(p.ID, cwd, m.paneEnv(e.ws, p.ID, p.Harness)); err != nil {
		if wrapped {
			m.cleanupPaneSandbox(p.ID, true)
		}
		return nil, err
	}
	_ = e.ctrl.Resize(p.ID, defaultCols, defaultRows)
	m.deliverStartup(e.ctrl, p.ID, wrappedCmd, confirm)

	m.mu.Lock()
	// A new agent tab goes after the other agents and before the terminals; a
	// new terminal goes last. Either way the rest may shift, so all of them
	// are renumbered and saved.
	e.ws.Panes = agentsFirst(append(e.ws.Panes, p))
	ordered := renumber(e.ws.Panes)
	m.mu.Unlock()
	_ = m.savePane(p)
	if err := m.store.UpdatePanePositions(wsID, ordered); err != nil {
		log.Printf("workspace %s: pane order not persisted (lenses still follow it until restart): %v", wsID, err)
	}
	return p, nil
}

// ReviveWorkspace recreates a cold workspace's tmux session and replays each
// pane's startup command (panes[0] becomes the session's first window). This is
// the resurrection path: tmux died, the SQLite recipe brings it back.
func (m *Manager) ReviveWorkspace(wsID string) (*model.Workspace, error) {
	return m.reviveWorkspace(wsID, nil)
}

// reviveWorkspace is ReviveWorkspace with deliver overriding what gets typed
// into the named panes (keyed by pane id) instead of their persisted startup
// command — an agent wake replays the launch WITH its one-shot first prompt,
// which must never be the persisted line.
func (m *Manager) reviveWorkspace(wsID string, deliver map[string]string) (*model.Workspace, error) {
	ws, _, err := m.reviveIfClosed(wsID, deliver)
	return ws, err
}

// reviveIfClosed is reviveWorkspace saying whether it reopened the session
// (and so typed deliver) or found it open already (and typed nothing).
func (m *Manager) reviveIfClosed(wsID string, deliver map[string]string) (*model.Workspace, bool, error) {
	e := m.entry(wsID)
	if e == nil {
		return nil, false, fmt.Errorf("unknown workspace %s", wsID)
	}
	if e.ctrl != nil {
		return e.ws, false, nil // already live
	}
	ws := e.ws
	if len(ws.Panes) == 0 {
		return nil, false, fmt.Errorf("workspace %s has no panes to revive", wsID)
	}
	// A revive is a new session in every pane: no agent clock from the one
	// that died carries over, or a revived agent idle-exits on its first tick.
	for _, p := range ws.Panes {
		if p.Agent != "" {
			m.activity.reset(p.ID)
		}
	}

	deliver, wrappedIDs, err := m.wrapReviveCommands(ws, deliver)
	if err != nil {
		return nil, false, err
	}

	pane0 := ws.Panes[0]
	want := m.wantedSizes(ws)
	first := sizeFor(want, pane0.ID)
	if err := m.server.NewSession(ws.TmuxSession, pane0.CWD, first.cols, first.rows, m.paneEnv(ws, pane0.ID, pane0.Harness)); err != nil {
		m.cleanupPaneSandboxes(wrappedIDs, false)
		return nil, false, err
	}
	ctrl, err := session.Open(m.ctx, m.server, ws.TmuxSession, wsID)
	if err != nil {
		m.cleanupPaneSandboxes(wrappedIDs, false)
		return nil, false, err
	}
	applied, err := m.revivePanes(ctrl, ws, want, deliver)
	if err != nil {
		ctrl.Close()
		m.cleanupPaneSandboxes(wrappedIDs, false)
		return nil, false, err
	}
	ws.Status = model.StatusLive

	m.commitRevive(e, ws, ctrl, applied)
	go m.watch(wsID, ctrl)
	m.events.publish(Event{Kind: "workspace-status", WorkspaceID: wsID})
	return ws, true, nil
}

// commitRevive publishes a revived workspace: the controller and the sizes tmux
// accepted go in under the lock, and the registry is brought up to date after.
//
// The pane copies are taken in that SAME locked pass. Reading the panes again
// after unlocking would hand SavePane a live pointer whose fields another
// goroutine writes under this lock — the thing the lock is here to prevent.
func (m *Manager) commitRevive(e *entry, ws *model.Workspace, ctrl *session.Controller, applied map[string]paneDims) {
	m.mu.Lock()
	e.ctrl = ctrl
	saved := make([]model.Pane, 0, len(ws.Panes))
	for _, p := range ws.Panes {
		if d, ok := applied[p.ID]; ok {
			p.Cols, p.Rows = d.cols, d.rows
		}
		saved = append(saved, *p)
	}
	m.mu.Unlock()

	if err := m.store.SaveWorkspace(ws); err != nil {
		log.Printf("revive %s: persist workspace: %v", ws.ID, err)
	}
	for i := range saved {
		// Status, cwd and title — NOT the size. SavePane's DO UPDATE deliberately
		// leaves cols/rows alone (see its doc), and revive needs no size write
		// anyway: `applied` only ever holds what the registry already said, or the
		// default standing in for a row that says "never sized".
		if err := m.savePane(&saved[i]); err != nil {
			log.Printf("revive %s: persist pane %s: %v", ws.ID, saved[i].ID, err)
		}
	}
}

// paneDims is a pane's tmux size. Named rather than a bare pair so the read side
// cannot mix up which number is which.
type paneDims struct{ cols, rows int }

// wantedSizes reads every pane's remembered size in ONE locked pass, because
// ResizePane writes those same two fields under this lock and every read of them
// belongs under it too. (The interleaving is narrow in practice — a resize that
// captured the pre-death controller and is still inside ctrl.Resize — but the
// locking rule does not depend on how narrow it is.)
func (m *Manager) wantedSizes(ws *model.Workspace) map[string]paneDims {
	m.mu.Lock()
	defer m.mu.Unlock()
	want := make(map[string]paneDims, len(ws.Panes))
	for _, p := range ws.Panes {
		cols, rows := paneSize(p)
		want[p.ID] = paneDims{cols, rows}
	}
	return want
}

// sizeFor is the only way to read `want`, so a pane missing from it falls back to
// the default rather than yielding paneDims{}'s 0x0 — a size no tmux call accepts.
func sizeFor(want map[string]paneDims, paneID string) paneDims {
	if d, ok := want[paneID]; ok {
		return d
	}
	return paneDims{defaultCols, defaultRows}
}

// revivePanes rebuilds every pane in the freshly created session: pane0 adopts the
// session's own first window, the rest each get one. Returns the size tmux actually
// accepted per pane, so the caller records only what really happened — a size tmux
// refused must not be written to the registry as fact.
func (m *Manager) revivePanes(ctrl *session.Controller, ws *model.Workspace, want map[string]paneDims, deliver map[string]string) (map[string]paneDims, error) {
	win, tmuxPane, err := ctrl.FirstWindow()
	if err != nil {
		return nil, err
	}
	pane0 := ws.Panes[0]
	if err := ctrl.AdoptWindow(pane0.ID, win, tmuxPane); err != nil {
		return nil, err
	}
	applied := map[string]paneDims{}
	if d := sizeFor(want, pane0.ID); m.sizeAndStart(ctrl, pane0, d, startupFor(pane0, deliver)) {
		applied[pane0.ID] = d
	}
	for _, p := range ws.Panes[1:] {
		if err := ctrl.SpawnWindow(p.ID, p.CWD, m.paneEnv(ws, p.ID, p.Harness)); err != nil {
			return nil, err
		}
		if d := sizeFor(want, p.ID); m.sizeAndStart(ctrl, p, d, startupFor(p, deliver)) {
			applied[p.ID] = d
		}
	}
	return applied, nil
}

// startupFor is what a revived pane gets typed: the override when the caller
// named one for it, else its persisted startup command.
func startupFor(p *model.Pane, deliver map[string]string) string {
	if cmd, ok := deliver[p.ID]; ok {
		return cmd
	}
	return p.StartupCommand
}

// sizeAndStart sizes a revived pane and then replays its startup command, in that
// order: the program is about to draw itself, and whatever width it draws at is
// baked into its output. Reviving at 80x24 and widening once a lens attaches
// leaves everything already printed wrapped at 80 in a pane that is no longer 80
// wide.
//
// Reports whether tmux accepted the size, so the caller records only sizes that
// really took; a pane whose resize failed keeps whatever the registry already had.
func (m *Manager) sizeAndStart(ctrl *session.Controller, p *model.Pane, d paneDims, cmd string) (sized bool) {
	if err := ctrl.Resize(p.ID, d.cols, d.rows); err != nil {
		log.Printf("revive: resize pane %s to %dx%d: %v", p.ID, d.cols, d.rows, err)
	} else {
		sized = true
	}
	m.deliverStartup(ctrl, p.ID, cmd, m.confirmFor(p))
	p.Status = model.StatusLive
	return sized
}

// confirmFor answers whether a revived pane's startup gets the autoconfirm
// watcher: a pane with a recorded harness follows that harness's word; a
// legacy pane keeps the always-armed behavior (its command may alias claude).
func (m *Manager) confirmFor(p *model.Pane) bool {
	if p.Harness == "" || m.Harnesses == nil {
		return true
	}
	h, err := m.Harnesses.Resolve(p.Harness)
	if err != nil {
		return true // a renamed/removed harness degrades to legacy, not to silence
	}
	return h.Autoconfirm
}

// ArchiveWorkspace kills a workspace's tmux session but KEEPS its registry
// recipe — panes with startup commands, layout blob, hostnames, dev command,
// group — so it goes cold and can be revived later with everything intact.
// Same end state as the tmux server dying ("Close Session" in the lenses).
// Idempotent: an already-cold workspace is a no-op.
func (m *Manager) ArchiveWorkspace(wsID string) (*model.Workspace, error) {
	return m.archiveIf(wsID, func(*entry) bool { return true })
}

// errArchiveRaced reports that the condition justifying an archive stopped holding
// before the write lock was taken. Callers fall back to their non-archive path.
var errArchiveRaced = errors.New("archive precondition no longer holds")

// archiveIf is ArchiveWorkspace with the decision made under the same write lock
// that performs it. A caller deciding on state read under the read lock — "this is
// the last pane" — can be overtaken by a concurrent SpawnPane, and archiving on a
// stale count would kill a session that just gained a pane.
func (m *Manager) archiveIf(wsID string, stillTrue func(*entry) bool) (*model.Workspace, error) {
	m.mu.Lock()
	e := m.byID[wsID]
	if e == nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("unknown workspace %s", wsID)
	}
	if !stillTrue(e) {
		m.mu.Unlock()
		return nil, errArchiveRaced
	}
	ctrl := e.ctrl
	session := e.ws.TmuxSession
	e.ctrl = nil // detach before killing so the close-triggered exit notice is a no-op
	e.ws.Status = model.StatusCold
	panes := append([]*model.Pane(nil), e.ws.Panes...)
	m.mu.Unlock()
	if ctrl == nil {
		return e.ws, nil // already cold
	}
	m.forgetAgentStarts(wsID, e.ws.Group, panes) // nothing is "starting" in a dead session
	m.cleanupWorkspaceSandboxes(panes, false)
	m.devServerGone(wsID)
	ctrl.Close()
	_ = m.server.KillSession(session)
	_ = m.store.SetWorkspaceStatus(wsID, model.StatusCold)
	m.events.publish(Event{Kind: "workspace-status", WorkspaceID: wsID})
	return e.ws, nil
}

// KillWorkspace tears down a workspace's tmux session and registry record. The
// entry is removed *before* the controller is closed so the exit that closing
// triggers doesn't race markCold into publishing a spurious cold-status for a
// workspace that's being deleted — a delete emits only workspace-removed.
func (m *Manager) KillWorkspace(wsID string) error {
	m.mu.Lock()
	e := m.byID[wsID]
	if e == nil {
		m.mu.Unlock()
		return fmt.Errorf("unknown workspace %s", wsID)
	}
	ctrl := e.ctrl
	session := e.ws.TmuxSession
	delete(m.byID, wsID)
	panes, group := append([]*model.Pane(nil), e.ws.Panes...), e.ws.Group
	runners := append([]*model.Pane(nil), e.runners...)
	gone := changeOf(e.ws)
	m.mu.Unlock()
	m.endRunnerSessions(runners)
	// Its window, read before the membership row goes below.
	gone.From = m.windowSnapshot().resolve(wsID, "")
	defer m.membershipLeft(gone)

	if ctrl != nil {
		ctrl.Close()
	}
	_ = m.server.KillSession(session)
	m.forgetAgentStarts(wsID, group, panes)
	m.cleanupWorkspaceSandboxes(panes, true)
	m.devServerGone(wsID)
	m.events.publish(Event{Kind: "workspace-removed", WorkspaceID: wsID})
	// The workspace's window membership goes with it — GET /v1/windows serves
	// workspaceIds straight from the table, so a leftover row is a ghost
	// member in every lens's window rows, not harmless stamping residue.
	if err := m.store.RemoveWindowMember(wsID); err != nil {
		log.Printf("windows: removing membership for deleted %s failed (ghost member until removed by hand): %v", wsID, err)
	}
	_ = m.store.DeleteWorkspaceViews(wsID)
	if err := m.store.DeleteScratchpad(wsID); err != nil {
		log.Printf("scratchpad: dropping deleted %s's failed (orphan row, harmless): %v", wsID, err)
	}
	m.ForgetDriver(wsID)
	m.invalidateWindows()
	return m.store.DeleteWorkspace(wsID)
}

// Controller returns the live control connection for a workspace, if any. The
// ctrl field must be read under the lock — markCold nils it from the watch
// goroutine (a race the peers-bus -race suite surfaced).
func (m *Manager) Controller(wsID string) *session.Controller {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if e := m.byID[wsID]; e != nil {
		return e.ctrl
	}
	return nil
}

// List returns a snapshot of all workspaces.
func (m *Manager) List() []*model.Workspace {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*model.Workspace, 0, len(m.byID))
	for _, e := range m.byID {
		out = append(out, e.ws)
	}
	model.SortByName(out) // map iteration order shuffles the sidebar otherwise
	return out
}

// RenameWorkspace sets a workspace's display name (live or cold), persists
// it and tells every lens the list changed. Agent sessions are named after
// their base's icon and name, so a base whose icon changed renames its
// instances through this. A failed persist is an error and the old name
// stays: memory and store never disagree, so nothing reverts on the next
// daemon start behind the caller's back. ErrUnknownWorkspace for an id it
// does not hold, so the API's 404 mapping applies as everywhere else.
func (m *Manager) RenameWorkspace(wsID, name string) error {
	m.mu.Lock()
	e := m.byID[wsID]
	if e == nil || e.ws.Name == name {
		m.mu.Unlock()
		if e == nil {
			return fmt.Errorf("%w: %s", ErrUnknownWorkspace, wsID)
		}
		return nil
	}
	old := e.ws.Name
	e.ws.Name = name
	saved := *e.ws
	m.mu.Unlock()
	if err := m.store.SaveWorkspace(&saved); err != nil {
		m.mu.Lock()
		if cur := m.byID[wsID]; cur != nil && cur.ws.Name == name {
			cur.ws.Name = old
		}
		m.mu.Unlock()
		return fmt.Errorf("rename to %q not saved: %w", name, err)
	}
	m.events.publish(Event{Kind: "workspace-status", WorkspaceID: wsID})
	return nil
}

// Workspace returns one workspace's metadata.
func (m *Manager) Workspace(wsID string) *model.Workspace {
	if e := m.entry(wsID); e != nil {
		return e.ws
	}
	return nil
}

// ResolvePane maps a Claude Code hook to a ccmux pane id: prefer the explicit
// CCMUX_PANE_ID the hook inherited; otherwise fall back to the pane whose CWD is
// the longest prefix of the hook's cwd (port of the app's longest-repo-prefix
// resolution). Returns "" if nothing matches.
//
// A hook that names a runner session's pane never takes the folder fallback:
// a runner works in the same folder as its repo's tmux session, so a hook from
// one that has ended would land on that session's pane. The fallback only ever
// considers tmux panes, for the same reason.
func (m *Manager) ResolvePane(paneID, cwd string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if paneID != "" {
		if _, p := m.findPaneLocked(paneID); p != nil {
			return paneID
		}
		if m.runnerIDs[paneID] {
			return ""
		}
	}
	best, bestLen := "", -1
	for _, e := range m.byID {
		for _, p := range e.ws.Panes {
			if p.CWD != "" && strings.HasPrefix(cwd, p.CWD) && len(p.CWD) > bestLen {
				best, bestLen = p.ID, len(p.CWD)
			}
		}
	}
	return best
}

// ErrLayoutConflict is returned by SetLayout when the caller's baseVersion is
// stale (another lens changed the layout first). The caller re-reads and rebases.
var ErrLayoutConflict = errors.New("layout version conflict")

// LayoutUpdate is the payload of a "layout" session event: the new opaque blob
// and the version it produced, so attached lenses re-render the split arrangement.
type LayoutUpdate struct {
	Blob    string
	Version int
}

// SetLayout replaces a workspace's opaque layout blob under optimistic
// concurrency: baseVersion must equal the current version or SetLayout returns
// ErrLayoutConflict (and the current version). On success the version increments,
// the blob is persisted, and a "layout" event is broadcast to attached lenses.
// Returns the resulting version.
func (m *Manager) SetLayout(wsID, blob string, baseVersion int) (int, error) {
	m.mu.Lock()
	e := m.byID[wsID]
	if e == nil {
		m.mu.Unlock()
		return 0, fmt.Errorf("unknown workspace %s", wsID)
	}
	if e.ws.LayoutVersion != baseVersion {
		cur := e.ws.LayoutVersion
		m.mu.Unlock()
		return cur, ErrLayoutConflict
	}
	e.ws.LayoutJSON = blob
	e.ws.LayoutVersion++
	newV := e.ws.LayoutVersion
	ctrl := e.ctrl
	saved := *e.ws
	m.mu.Unlock()

	_ = m.store.SaveWorkspace(&saved)
	if ctrl != nil {
		ctrl.Broadcast(session.Event{Kind: "layout", Payload: LayoutUpdate{Blob: blob, Version: newV}})
	}
	return newV, nil
}

// ApplySession forwards a hook's session-lifecycle verdict for a pane to the
// peers bus, which is the only consumer that needs it: presence there must mean
// "a session will read this", and no signal the bus owns can establish that.
// A nil sink (peers disabled) makes this a no-op.
func (m *Manager) ApplySession(paneID, sessionID string, sig model.SessionSignal) {
	// Any positive is proof a Claude has run here, whoever launched it. The bit
	// is sticky for the life of the pane and is what dormancy keys off.
	if sig == model.SessionStarted || sig == model.SessionActive {
		m.markHostedClaude(paneID)
	}
	m.restart.clocks.session(paneID, sessionID, sig)
	if m.SessionSink == nil {
		return
	}
	m.SessionSink(paneID, sessionID, sig)
}

// markHostedClaude records that a Claude session has run in a pane, persisting
// and broadcasting only on the transition.
func (m *Manager) markHostedClaude(paneID string) {
	m.mu.Lock()
	e, p := m.findPaneLocked(paneID)
	if p == nil || p.HostedClaude {
		m.mu.Unlock()
		return
	}
	p.HostedClaude = true
	p.Dormant = isDormant(p)
	wsID, saved := e.ws.ID, *p
	m.mu.Unlock()
	_ = m.savePane(&saved)
	m.events.publish(Event{Kind: "workspace-status", WorkspaceID: wsID})
}

// ApplyAttention sets a pane's attention state, persists it, and broadcasts the
// change to every lens attached to its workspace. For an agent pane the
// lifecycle state (agentStateFor) is noted alongside.
//
// This is the hooks' entry, and a runner session's attention is not theirs to
// set: its runner reports busy, idle and every card itself (ApplyAgentSignal),
// knowing which card is up and when the turn really ended. The same session's
// hooks would say it a second time, less exactly, and UserPromptSubmit would
// turn a running session idle the moment its turn began. Its hooks still
// carry what only they know: the session's life (ApplySession) and the idle
// reminder (Remind).
func (m *Manager) ApplyAttention(paneID string, att model.Attention, reason model.AttentionReason) {
	if _, runner := m.RunnerPane(paneID); runner {
		return
	}
	m.applyAttention(paneID, att, reason)
}

// Remind is Claude Code's idle reminder, sent 60s after the turn ended or
// after a /clear. It changes nothing a lens shows: a green row stays green.
// It re-sends the claim a pane still makes, marked Remind, so the alert that
// waits for the turn to really end can go out (notifyState). A pane that
// claims nothing (someone looked, or nothing ever finished) gets nothing, and
// false says so. Nothing a lens shows is stored, and the per-workspace attach
// sockets get no frame: they would only redraw what they already show.
func (m *Manager) Remind(paneID string) bool {
	m.restart.clocks.reminder(paneID, time.Now())
	m.mu.Lock()
	e, p := m.findPaneLocked(paneID)
	if p == nil {
		m.mu.Unlock()
		return false
	}
	wsID, saved := e.ws.ID, *p
	m.mu.Unlock()
	// A task worker's reminder is the runner's proof that its turn really
	// ended (taskq.Settled), kept whether or not the pane still claims.
	m.taskSigs.remind(saved)
	if !saved.Attention.Claims() {
		return false
	}
	m.events.publish(Event{Kind: "attention", WorkspaceID: wsID, PaneID: saved.ID,
		Attention: saved.Attention, Reason: saved.AttentionReason, Since: saved.AttentionSince, Remind: true})
	return true
}

// ApplyAgentSignal is ApplyAttention for a harness that reports its own
// state (the opencode plugin), reporting whether the pane exists. The
// lifecycle reads the same attention a hook would set (agentStateFor), so
// both harnesses keep one rule. False when the pane is unknown.
func (m *Manager) ApplyAgentSignal(paneID string, att model.Attention, reason model.AttentionReason) bool {
	return m.applyAttention(paneID, att, reason)
}

func (m *Manager) applyAttention(paneID string, att model.Attention, reason model.AttentionReason) bool {
	m.mu.Lock()
	e, p := m.findPaneLocked(paneID)
	if p == nil {
		m.mu.Unlock()
		return false
	}
	setClaim(p, att, reason, nowMillis())
	ctrl := e.ctrl
	wsID := e.ws.ID
	saved := *p
	m.mu.Unlock()
	m.restart.clocks.attention(paneID, att, reason, time.Now())
	m.taskSigs.heard(saved, att, reason)
	if saved.Agent != "" {
		// The harness's own signal (Claude's hooks, the opencode plugin) is
		// the lifecycle's state; agentStateFor reads it.
		m.activity.note(paneID, agentStateFor(att, reason), time.Now())
	}
	if saved.Runtime == model.RuntimeRunner {
		// No terminal lens shows this pane, so the workspace's attach sockets
		// get no frame for it, and a lens looking at the workspace's terminal
		// has not seen it: its claim stays until someone deals with it
		// (MarkActed). The firehose carries it, as for any pane.
		m.publishAttention(nil, wsID, saved)
		if err := m.savePane(&saved); err != nil {
			log.Printf("runner pane %s: attention not saved (a daemon restart forgets it): %v", paneID, err)
		}
		m.remindRunnerLater(saved) // the idle reminder Claude Code does not send here (runnerremind.go)
		return true
	}

	m.publishAttention(ctrl, wsID, saved)
	_ = m.savePane(&saved)
	// Then, if someone is already looking, take the flash straight back
	// (attention_seen.go). After the broadcast, so pushes still see the hook.
	m.retireIfWatched(wsID, att)
	return true
}

// setClaim writes a pane's attention together with the claim it makes (why,
// and since when). A value that claims nothing carries no reason, whatever
// the caller passed: a hold rewriting a Stop to idle is not "finished".
func setClaim(p *model.Pane, att model.Attention, reason model.AttentionReason, now int64) {
	if !att.Claims() {
		reason = model.ReasonNone
	}
	p.AttentionSince = model.NextClaimSince(*p, att, reason, now)
	p.Attention, p.AttentionReason = att, reason
}

// publishAttention fans a pane's attention out to the lenses attached to its
// workspace, and globally on the firehose so sidebar lenses and the attention
// board see it without holding a per-workspace attach WebSocket.
func (m *Manager) publishAttention(ctrl *session.Controller, wsID string, p model.Pane) {
	if ctrl != nil {
		ctrl.Broadcast(session.Event{Kind: "attention", PaneID: p.ID, Attention: p.Attention})
	}
	m.events.publish(Event{Kind: "attention", WorkspaceID: wsID, PaneID: p.ID,
		Attention: p.Attention, Reason: p.AttentionReason, Since: p.AttentionSince})
}

// findPaneLocked finds a pane by id among the runner sessions' panes and
// the tmux panes of every workspace. A session's pane first: for the moment
// in which a role agent moves off tmux its session's pane and its old tmux
// pane share one id (agentsessions.go), and from the moment the session is
// made, the id is the session's.
func (m *Manager) findPaneLocked(paneID string) (*entry, *model.Pane) {
	for _, e := range m.byID {
		if p := runnerPaneIn(e, paneID); p != nil {
			return e, p
		}
		for _, p := range e.ws.Panes {
			if p.ID == paneID {
				return e, p
			}
		}
	}
	return nil, nil
}

// --- helpers ---

func (m *Manager) newPane(wsID, cwd, startupCmd, createdBy string) *model.Pane {
	return &model.Pane{
		ID: uuid.NewString(), WorkspaceID: wsID, CWD: cwd, StartupCommand: startupCmd,
		CreatedBy: createdBy, CreatedAt: nowMillis(), Status: model.StatusLive,
		Attention: model.AttentionIdle,
		Title:     initialPaneTitle(startupCmd), // refined live by tmux signals
		// The command-text guess only SEEDS the harness; a caller that knows
		// (SpawnHarnessPane) overrides it. Same relationship hosted_claude has
		// to its seed.
		Harness: guessHarness(startupCmd),
		Cols:    defaultCols, Rows: defaultRows, // matches the initial ctrl.Resize
	}
}

// guessHarness maps a raw startup command to the harness it starts, for panes
// created by command rather than by name ("" = plain shell or unrecognized).
func guessHarness(startupCmd string) string {
	if startsClaude(startupCmd) {
		return harness.Builtin
	}
	return ""
}

// paneSize is a pane's remembered tmux size, falling back to the default for a
// pane no lens has ever sized (0 from a pre-migration registry, or a pane created
// and revived before any lens attached).
func paneSize(p *model.Pane) (cols, rows int) {
	if p.Cols > 0 && p.Rows > 0 {
		return p.Cols, p.Rows
	}
	return defaultCols, defaultRows
}

// PaneSize is the payload of a "pane-size" event: a pane's new tmux dimensions,
// broadcast so lenses know the authoritative size (a phone can then surface a
// "take over" control when another lens drove the shared pane wider than it shows).
type PaneSize struct {
	Cols int
	Rows int
}

// ResizePane sets a pane's tmux size, records it on the pane, and — only when the
// size actually changed — persists it and broadcasts the new size to every attached
// lens. This is the single resize entry point for the API so size changes are always
// announced. The reported `changed` is what tells a caller the pane has just
// reflowed: tmux only winches the inner program on a real size change, so an
// unchanged resize repaints nothing and needs no follow-up.
func (m *Manager) ResizePane(paneID string, cols, rows int) (changed bool, err error) {
	if err := validPaneSize(paneID, cols, rows); err != nil {
		return false, err
	}
	m.mu.Lock()
	e, p := m.findPaneLocked(paneID)
	if p == nil {
		m.mu.Unlock()
		return false, fmt.Errorf("unknown pane %s", paneID)
	}
	ctrl := e.ctrl
	prev := paneDims{p.Cols, p.Rows}
	changed = prev.cols != cols || prev.rows != rows
	m.mu.Unlock()

	if ctrl == nil {
		return false, fmt.Errorf("workspace for pane %s not live", paneID)
	}
	// Nothing is recorded until tmux has accepted the size. Recording first looks
	// harmless because the error still propagates, but it makes the failure
	// permanent: the pane would claim a size it never got, so the client's retry
	// at those same dimensions computes changed == false and then skips the
	// persist, the broadcast and the repaint forever.
	if err := ctrl.Resize(paneID, cols, rows); err != nil {
		return false, err
	}
	m.mu.Lock()
	p.Cols, p.Rows = cols, rows
	m.mu.Unlock()

	if changed {
		m.commitPaneSize(ctrl, paneID, prev, paneDims{cols, rows})
	}
	return changed, nil
}

// validPaneSize rejects what tmux will not honour: `resize-window` errors on
// anything above 10000 and leaves the size alone. Bounding here turns a per-resize
// tmux error into one clear rejection at the API edge, and keeps an absurd value
// away from a field that is now persisted. (See maxCols for how new-session
// differs; the limit is stated in terms of the call this path actually makes.)
func validPaneSize(paneID string, cols, rows int) error {
	if cols <= 0 || rows <= 0 || cols > maxCols || rows > maxRows {
		return fmt.Errorf("pane %s: size %dx%d: %w", paneID, cols, rows, ErrBadPaneSize)
	}
	return nil
}

// ErrBadPaneSize is a size the caller got wrong (400), as against tmux or the
// store failing (5xx).
var ErrBadPaneSize = errors.New("pane size out of range")

// commitPaneSize records an applied size and tells the other lenses about it.
//
// The write is size-only (not SavePane) for two reasons: a full-row upsert would
// carry whatever else the snapshot held, and it would reinsert a row that a
// concurrent close had just deleted, leaving a phantom pane behind.
//
// On a failed write the pane is rolled back to `prev`, so the recorded size means
// "persisted" rather than "attempted". Leaving the new size in memory would make
// a transient failure permanent: `changed` is computed from that field, so the
// client's retry at the same dimensions would read false and skip the persist for
// good — the same trap the ordering above avoids for tmux, one layer down. tmux
// is left at the new size either way, which is correct; it is the registry that
// is behind, and rolling back is what lets the next resize notice and fix it.
func (m *Manager) commitPaneSize(ctrl *session.Controller, paneID string, prev, next paneDims) {
	// Persisted so a restart or revive rebuilds the pane at the size it was last
	// drawn at. Without it the next revive re-creates it at 80x24 and the inner
	// program's output stays wrapped at a width the pane no longer has.
	if err := m.store.UpdatePaneSize(paneID, next.cols, next.rows); err != nil {
		log.Printf("resize pane %s: persist %dx%d: %v (not durable; retrying on the next resize)",
			paneID, next.cols, next.rows, err)
		m.mu.Lock()
		if _, p := m.findPaneLocked(paneID); p != nil {
			p.Cols, p.Rows = prev.cols, prev.rows
		}
		m.mu.Unlock()
	}
	// Broadcast the size tmux is actually at, whether or not it reached the
	// registry — the other lenses are describing the live pane, not the record.
	ctrl.Broadcast(session.Event{Kind: "pane-size", PaneID: paneID, Payload: PaneSize{Cols: next.cols, Rows: next.rows}})
}

// BroadcastClipboard pushes tmux-copied text to every lens attached to the
// workspace owning the TMUX pane (the tmux config's copy-pipe bindings POST
// it here with #{pane_id}, e.g. "%5" — tmux knows nothing of ccmux pane
// uuids). Scoped to the one owning workspace on purpose: a copy must never
// land on lenses watching other workspaces or other users' sessions. tmux
// pane ids are unique per tmux server, so at most one controller matches.
func (m *Manager) BroadcastClipboard(tmuxPane string, text []byte) error {
	m.mu.RLock()
	ctrls := make([]*session.Controller, 0, len(m.byID))
	for _, e := range m.byID {
		if e.ctrl != nil {
			ctrls = append(ctrls, e.ctrl)
		}
	}
	m.mu.RUnlock()
	for _, ctrl := range ctrls {
		if paneID := ctrl.PaneIDForTmux(tmuxPane); paneID != "" {
			ctrl.Broadcast(session.Event{Kind: "clipboard", PaneID: paneID, Data: text})
			return nil
		}
	}
	return fmt.Errorf("unknown tmux pane %s", tmuxPane)
}

// paneEnv builds the env a new pane's shell starts with. ws is the owning
// workspace (nil at first-pane creation, when it cannot have hostnames yet);
// it contributes the dev-port vars so a dev server started by ANYTHING in the
// workspace — the ▶ button, claude, the user by hand — binds the port the
// hostnames actually route to. Env freezes at pane creation (tmux semantics,
// same trade as ANTHROPIC_BASE_URL below): panes opened before a hostname was
// mapped don't carry it until a respawn or revive.
func (m *Manager) paneEnv(ws *model.Workspace, paneID, harnessName string) map[string]string {
	if err := shellint.WriteZdotdir(shellint.ZdotdirPath(paneID)); err != nil {
		// Costs this pane its command capture, so it is worth a line; the error
		// used to be dropped entirely.
		log.Printf("pane %s: shell integration not installed (%v) — command capture is off for it", paneID, err)
	}
	env := shellint.EnvForPane(paneID)
	m.claudeEnv(env, paneID, harnessName) // the daemon, the proxy route, the hooks socket, the bus token (runnerpanes.go)
	if m.LocalURL != "" {
		// opencode reads its provider setup from config, not from
		// ANTHROPIC_BASE_URL alone; this inline layer points its anthropic
		// provider at the same pane proxy (see opencode.go).
		env["OPENCODE_CONFIG_CONTENT"] = opencodeConfigContent(env["ANTHROPIC_BASE_URL"], m.opencodePlugin())
	}
	return env
}

// WorkspaceForPane returns the workspace id owning a pane, or "" if unknown.
func (m *Manager) WorkspaceForPane(paneID string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if e, _ := m.findPaneLocked(paneID); e != nil {
		return e.ws.ID
	}
	return ""
}

// GroupForPane returns the sidebar group of the workspace owning a pane ("" for
// an ungrouped workspace) and whether the pane is known at all. The peers bus
// resolves a pane peer's group through this at operation time, so a window
// rename or move re-groups live sessions immediately.
func (m *Manager) GroupForPane(paneID string) (string, bool) {
	// The bus files a workspace under its SHARED window; the legacy ws.Group
	// only stands until imported. One cached snapshot, taken BEFORE m.mu:
	// this runs under the peers bus mutex, where store I/O is forbidden.
	st := m.windowSnapshot()
	m.mu.RLock()
	defer m.mu.RUnlock()
	if e, _ := m.findPaneLocked(paneID); e != nil {
		return st.resolve(e.ws.ID, e.ws.Group), true
	}
	return "", false
}

// LiveWorkspaceForRepo finds a live workspace in the given sidebar group whose
// repo directory's basename matches name — the peers-bus native spawn target.
// Group matching follows the shared window, same as GroupForPane.
func (m *Manager) LiveWorkspaceForRepo(group, name string) (wsID, repoPath string, ok bool) {
	st := m.windowSnapshot()
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, e := range m.byID {
		if e.ctrl == nil || st.resolve(e.ws.ID, e.ws.Group) != group {
			continue
		}
		if e.ws.RepoPath != "" && repoNamed(e.ws, name) {
			return e.ws.ID, e.ws.RepoPath, true
		}
	}
	return "", "", false
}

// baseName is filepath.Base without treating "" as ".".
func baseName(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Base(p)
}

// deliverStartup sends a pane's startup command as keystrokes (the sanctioned
// startup mechanism — not mid-session injection). Sizing is already set, so no
// wrap dance is needed. confirm arms the hands-free auto-confirm watcher for
// the pane's first ~120s — built for claude's startup prompts, so a harness
// says whether its own prompts are safe to Enter through blind (legacy
// command paths keep it armed: a startup command may launch a dev-channels
// claude via a shell alias, which no text guess can see).
func (m *Manager) deliverStartup(ctrl *session.Controller, paneID, cmd string, confirm bool) {
	if cmd == "" {
		return
	}
	_ = ctrl.SendInput(paneID, []byte(cmd+"\r"))
	if confirm {
		go autoconfirm.Watch(m.ctx, ctrl, paneID)
	}
}

// watch consumes a controller's notices and reflects them into the registry:
// a closed window drops its pane; session exit marks the workspace cold.
func (m *Manager) watch(wsID string, ctrl *session.Controller) {
	for n := range ctrl.Notices() {
		switch n.Kind {
		case "window-close":
			m.dropPane(wsID, n.PaneID)
		case "pane-title", "pane-command":
			m.applyPaneTitleSignal(wsID, n.PaneID, n.Kind, n.Value)
		case "exit":
			m.markCold(wsID)
			return
		}
	}
}

// dropPane removes a pane from the workspace and the store — except when it is the
// last one. A workspace with no panes cannot be revived (ReviveWorkspace reads pane 0
// for the session's cwd), so the final row stays on as the recipe and the workspace
// simply goes cold. KillPane archives explicitly for this case; the floor here catches
// every other route to the same state, including a pane count that changed under a
// racing caller.
func (m *Manager) dropPane(wsID, paneID string) {
	if paneID == "" {
		return
	}
	m.activity.forget(paneID, false) // the row goes with the pane
	m.restart.forget(paneID)
	m.wakeBackoff.forget(paneID)
	m.starting.forget(paneID)
	pushLocks.Delete(paneID)
	m.mu.Lock()
	dropped := false
	if e := m.byID[wsID]; e != nil && len(e.ws.Panes) > 1 {
		kept := e.ws.Panes[:0]
		for _, p := range e.ws.Panes {
			if p.ID != paneID {
				kept = append(kept, p)
			} else if p.Agent != "" {
				m.starting.forget(spawnKey(wsID, p.Agent)) // re-adding right after a stop must not read as in progress
			}
		}
		dropped = len(kept) != len(e.ws.Panes)
		e.ws.Panes = kept
	}
	m.mu.Unlock()
	m.cleanupPaneSandbox(paneID, dropped)
	if dropped {
		_ = m.store.DeletePane(paneID)
	}
}

func (m *Manager) markCold(wsID string) {
	m.mu.Lock()
	e := m.byID[wsID]
	var dropped *session.Controller
	var panes []*model.Pane
	if e != nil {
		dropped = e.ctrl
		e.ws.Status = model.StatusCold
		e.ctrl = nil
		panes = append([]*model.Pane(nil), e.ws.Panes...)
	}
	m.mu.Unlock()
	if e == nil {
		return // already removed (e.g. a concurrent delete) — nothing to cool down
	}
	m.cleanupWorkspaceSandboxes(panes, false)
	// Close what we just dropped. e.ctrl was the only LONG-LIVED reference —
	// callers copy the pointer out under the lock and use it after unlocking,
	// and the watch goroutine holds one — so an in-flight caller gets
	// ErrClosed rather than a hang, which is the right outcome for a
	// workspace that just went cold.
	//
	// This is NOT what reaps the zombie: shutdown() does that, before it even
	// emits the exit notice that got us here. What this buys is releasing the
	// controller, and ending a client that is still alive on a spurious
	// %exit. Closing detaches; it does not kill the session, so Reconcile can
	// still re-attach a cooled workspace whose tmux is alive. Outside m.mu on
	// purpose: Close waits for the reader goroutine to finish.
	if dropped != nil {
		_ = dropped.Close()
	}
	_ = m.store.SetWorkspaceStatus(wsID, model.StatusCold)
	m.events.publish(Event{Kind: "workspace-status", WorkspaceID: wsID})
}

func (m *Manager) entry(wsID string) *entry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.byID[wsID]
}

func nowMillis() int64 { return time.Now().UnixMilli() }
