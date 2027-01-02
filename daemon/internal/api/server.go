// Package api serves ccmuxd's REST + WebSocket surface: the wire contract shared
// by every lens (native app, web, phone).
package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/childproc"
	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/llmserve"
	"ccmux.dev/ccmuxd/internal/loadout"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/meridian"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/passkeys"
	"ccmux.dev/ccmuxd/internal/peers"
	"ccmux.dev/ccmuxd/internal/publicshare"
	"ccmux.dev/ccmuxd/internal/repodocs"
	"ccmux.dev/ccmuxd/internal/repoowns"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tailnet"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/todos"
	"ccmux.dev/ccmuxd/internal/version"
	"ccmux.dev/ccmuxd/web"
)

// whoisResolver maps a connection's remote address to a verified tailnet
// identity. *tailnet.Resolver satisfies it; tests inject a fake so they never
// shell out to `tailscale whois`.
type whoisResolver interface {
	Resolve(remoteAddr string) (login, display string, ok bool)
}

// Server adapts a Manager to HTTP.
type Server struct {
	mgr      *manager.Manager
	presence *presenceHub
	identity whoisResolver
	upgrader websocket.Upgrader

	// Push notifications, wired by EnablePush; nil when push is disabled (the
	// /v1/push/* handlers then answer 503 and no notifier runs).
	sender    pushSender
	pushStore pushStore
	// pages is the one-page-per-incident record (page.go); nil when the push
	// store lacks it, and the page route answers 503.
	pages pageStore

	// schedules is the timed-prompt store (agentschedules.go); nil answers
	// 503 on its routes. scheduleNow is the clock, replaced in tests.
	schedules       scheduleStore
	scheduleCatchUp time.Duration
	// tasks is the task queue's store (tasks.go); nil answers 503 on its
	// routes. tasksMu serializes every read-check-write on it.
	tasks   taskStore
	tasksMu sync.Mutex
	// taskRunner is the queue's runner once started (nil before, or when
	// there is no queue): a person's "Send back to worker" goes through it.
	taskRunner *taskq.Runner
	// taskSettler is the same runner as the one that settles the queue's
	// jobs (a merge, a tidy-up), there whenever there is a queue, also on a
	// daemon whose runner is stopped (-task-slots 0): a merge the last
	// daemon started still ends, and its end is still acted on.
	taskSettler *taskq.Runner
	// taskServers is told whose server each task port is, at every pass of
	// the runner (SetTaskServers); nil for a daemon that relays none.
	taskServers func(map[int]string)
	// taskLocksDir is the per-repo flock folder shared with merge and tidy-up
	// jobs so cancelling or deleting a task never removes a worktree while a
	// job is running in that repo. dropTaskWork defaults to taskq.DropTaskWork
	// and taskLockTimeout defaults to 5s. cleaningTasks guards a task while
	// its worktrees are being removed off tasksMu.
	taskLocksDir    string
	taskLockTimeout time.Duration
	dropTaskWork    func(repo, worktree, branch string) error
	cleaningTasks   map[int64]bool
	// todos is every repo's to-do list (todos.go); nil answers 503 on its
	// routes. todoKeys names the list a folder's items go on.
	// dev is the repos' dev servers (devserver.go); nil on a daemon that
	// runs none. devAskMu/devAskAt deduplicate automatic main-session
	// setup prompts when Start is clicked with no dev command.
	dev      devServers
	devAskMu sync.Mutex
	devAskAt map[string]time.Time
	todos    *todos.Book
	todoKeys *todos.Keys

	// docs is where this host keeps a session's documents (sessiondocroots.go).
	docs DocPlaces
	// repoDocs is each repo's shared Markdown docs shelf and git-track switch (repodocs.go).
	repoDocs *repodocs.Switches
	// keys are the API keys sessions may use (keys.go); nil answers 503 on
	// their routes, and sessions are told of none.
	keys *keyring
	// logins are the saved site logins sessions may use (logins.go); nil
	// answers 503 on their routes, and sessions are told of none.
	logins *loginDesk
	// passkeys is what a person unlocks Copy and Show on the Keys page with
	// (passkeys.go); nil answers 503 on its routes.
	passkeys *passkeys.Desk
	// plannerMu serializes Make task and the planners' minute pass
	// (planner.go): an item going into a line, the planner made for it and
	// the message sent are one step. plannerDoors is what ends an idle
	// planner; plannerSaid what the pass last logged of each line (under
	// plannerMu).
	plannerMu    sync.Mutex
	coworkerMu   sync.Mutex
	plannerDoors PlannerDoors
	plannerSaid  map[string]string
	// owns keeps each repo's "owns" line for the bus (owns.go); nil shows
	// none and answers 503 on its routes.
	owns      *repoowns.Service
	ownsStore ownsStore
	// notices carries membership changes to the one worker that tells the
	// windows about them, in order (windownotices.go).
	notices     chan manager.MembershipChange
	noticesOnce sync.Once
	scheduleNow func() time.Time

	// projectsRoot is the one folder whose direct subdirectories are offered as
	// hosted-workspace locations (GET /v1/projects). Empty disables the listing
	// (503) — main always sets it.
	projectsRoot string

	// peersSvc is the built-in peers messaging bus, wired by EnablePeers; nil
	// when disabled (the /v1/peers/* handlers then answer 503).
	peersSvc *peers.Service

	// devStatus reports the dev-hostname wildcard-cert lifecycle for the
	// settings UI, wired by SetDevhostStatus; nil when dev serving is off.
	devStatus func() string

	// sidecars supervises the Meridian processes meridian-kind accounts call
	// for, wired by SetSidecars; nil means no sidecars (settings omit the key).
	sidecars   sidecarSupervisor
	runners    runnerSupervisor // session runners (sessions.go); nil turns their routes off
	runnerRows runnerRows
	threads    threadService // threads with helpers (threads.go); nil turns their routes off
	// loadouts and choices are the skills and plugins choices per group and
	// repo (capchoices.go); nil turns their routes off.
	loadouts *loadout.Service
	choices  choiceStore
	// memTidy is the nightly memory tidy-up's per-repo switch
	// (memorytidy.go); nil answers 503 on its routes.
	memTidy        memoryTidy
	memTidyRunning bool
	doors          RunnerDoors   // the thread page's way to a session's runner (sessionstream.go)
	sdks           SDKCatalog    // available runner SDKs on this host (sessionsdk.go)
	streamPace     time.Duration // how often a session stream looks at a session it is not following; 0 = a second

	// agents is the base-agent folder store, wired by SetAgents; nil means
	// the /v1/agents routes answer 503.
	agents *agent.Store
	// agentsMax caps agent panes running at once across the daemon; 0 = no cap.
	agentsMax int

	// spawnUpgrade launches the detached self-upgrade child (POST /v1/upgrade);
	// the real spawner by default, a fake in tests.
	spawnUpgrade func(tag string) error

	// hubURLFn reports the tag:ccmux-hub node's base URL this member host has
	// discovered (GET /v1/hub), so a lens pointed at the local daemon can
	// retarget itself to the hub. nil (or "") when this node IS the hub, has no
	// tsnet, or no hub has been found yet.
	hubURLFn func() string

	// busResolver answers "which peers bus should this pane join, and with what
	// token" — see SetBusResolver and peersBus.
	busResolver func(paneID string) (string, string, error)

	// hubBus, when set by SetHubBus, mounts the loopback relay that carries a
	// pane's peers-bus traffic to the hub over the daemon's tailnet identity —
	// see hubbus.go. nil on a hub or a node with no hub discovery.
	hubBus *hubBus

	// localGroupsSink forwards this host's local-pane→window map onward to the
	// hub, so a driver-mode session that registered THERE resolves to its window
	// group instead of the dirname fallback. The daemon carries it rather than
	// the Mac app, which only ever talks to its own daemon. nil off a member.
	localGroupsSink func(groups map[string]string)

	// clipToken authorizes POST /v1/clipboard (per-boot random, written 0600
	// into the runtime dir for the tmux copy helper). "" = endpoint disabled.
	clipToken string
	// apiToken is what a caller on this machine must show for every /v1
	// route that is not on the open list, and own tells which callers those
	// are (localgate.go). "" gates nothing.
	apiToken string
	own      ownAddrs
	refused  gateLog
	links    linkKeys

	// hub, when set by EnableHub, makes this the federation hub: it aggregates
	// every member host's workspaces and reverse-proxies host-scoped routes to
	// the owning host. nil in host-only mode.
	hub *hubMode

	// llm, when set by SetLLMProxy, mounts the pane-scoped LLM routing proxy
	// (/llm/pane/…) and its accounts/route settings. nil in tests that don't
	// exercise it — the settings surface then rejects llm fields rather than
	// half-applying them.
	llm *llmproxy.Service
	// llmForward is set when the proxy runs as its own service
	// (internal/llmserve): the pane routes on this daemon then pass requests
	// on to it instead of serving them here. nil serves them in this process.
	llmForward http.Handler
	// llmProxyHealth is the "llmProxy" part of GET /v1/health: where the
	// proxy runs and whether it answers. nil leaves the field out.
	llmProxyHealth func() map[string]any
	// diskHealth is the "disks" part of GET /v1/health: free space on the
	// disks this daemon's work is on (sweep.go). nil leaves the field out.
	diskHealth func() any
	// sandbox is the caps and walls of the session and job services
	// (sandbox.go); nil turns its routes off.
	sandbox      sandboxService
	repoSandbox  repoSandboxStore
	tunnels      tunnelService
	publicShares *publicshare.Desk // nil until SetPublicShares (publicshares.go)

	// focus answers "is anybody at a screen?" for the alert flag and for push.
	// On a single host that is this daemon's own presence; on a hub it is the
	// union across every member, because a person sits at ONE screen and it does
	// not belong to whichever machine happens to own the pane that spoke.
	//
	// Never nil: NewServer seeds it with the local presence hub, so the alert
	// path never has to check.
	focus focusOracle

	// alertMissed latches which logins have already been reported as matching no
	// present lens, so the warning in alertsFor fires once rather than per frame.
	alertMissMu sync.Mutex
	alertMissed map[string]bool

	// ka is the ping/read-deadline pair for the lens WebSockets. A field rather
	// than a package global so a test can compress it without racing connection
	// goroutines that outlive the test. See keepalive.go.
	ka keepalive
	// offlineSessions/offlineTranscript read an asleep agent's history from
	// its harness's store (opencode's CLI, the claude sidecar); tests
	// substitute canned answers.
	offlineSessions   func(ctx context.Context, harnessName, dir string) ([]agent.OpencodeSession, error)
	offlineTranscript func(ctx context.Context, harnessName, dir, sessionID string) ([]agent.Turn, error)
	// ensureSidecar lands the claude sidecar under the agents root and names
	// its script and node (Store.EnsureClaudeServe); tests substitute one
	// that needs neither node nor npm.
	ensureSidecar    func() (script, node string, err error)
	ensureAgySidecar func() (script, node string, err error)
	// claudeConfig is the user's ~/.claude.json, where a claude start marks
	// its instance folder trusted (agent.ApproveClaudeProject); tests point
	// it at a temp file. "" when home is unknown, and then a claude start
	// says so rather than writing into the working directory.
	claudeConfig string
}

func NewServer(mgr *manager.Manager) *Server {
	presence := newPresenceHub(mgr)
	// Attaches go direct to the owning host, so its own hub knows who is
	// looking; no federation needed for the "already watching" rule.
	mgr.Watched = presence.Watched
	s := &Server{
		mgr:          mgr,
		presence:     presence,
		focus:        presence,
		ka:           defaultKeepalive(),
		identity:     tailnet.NewResolver(),
		spawnUpgrade: realSpawnUpgrade,
	}
	s.upgrader = websocket.Upgrader{CheckOrigin: s.checkWSOrigin}
	s.offlineSessions = s.offlineSessionsFor
	s.offlineTranscript = s.offlineTranscriptFor
	s.ensureSidecar = s.ensureSidecarFor
	s.ensureAgySidecar = s.ensureAgySidecarFor
	if path, err := agent.ClaudeConfigPath(); err == nil {
		s.claudeConfig = path
	} else {
		log.Printf("claude config: home unknown, claude agents cannot be marked trusted: %v", err)
	}
	return s
}

func (s *Server) ensureSidecarFor() (string, string, error) {
	if s.agents == nil {
		return "", "", errors.New(agentsUnavailable)
	}
	return s.agents.EnsureClaudeServe()
}

func (s *Server) ensureAgySidecarFor() (string, string, error) {
	if s.agents == nil {
		return "", "", errors.New(agentsUnavailable)
	}
	return s.agents.EnsureAgyServe()
}

// agentsRoot is the agents folder the claude sidecar lives under; "" until
// SetAgents, when the offline reads fail with a clear message instead.
func (s *Server) agentsRoot() string {
	if s.agents == nil {
		return ""
	}
	return s.agents.Root
}

func (s *Server) offlineSessionsFor(ctx context.Context, harnessName, dir string) ([]agent.OpencodeSession, error) {
	return agent.OfflineSessions(ctx, harnessName, s.agentsRoot(), dir)
}

func (s *Server) offlineTranscriptFor(ctx context.Context, harnessName, dir, sessionID string) ([]agent.Turn, error) {
	return agent.OfflineTranscript(ctx, harnessName, s.agentsRoot(), dir, sessionID)
}

// SetIdentityResolver swaps the identity backend. main injects a tsnet
// LocalClient-backed resolver once the daemon's own tailnet node is up; the
// default (NewServer) is the `tailscale whois` CLI resolver for a direct-tailnet
// or dev deployment.
func (s *Server) SetIdentityResolver(r whoisResolver) { s.identity = r }

// SetProjectsRoot sets the folder GET /v1/projects lists (see projectsRoot).
func (s *Server) SetProjectsRoot(root string) { s.projectsRoot = root }

// SetDevhostStatus wires the devhost server's cert-status reporter (see devStatus).
func (s *Server) SetDevhostStatus(f func() string) { s.devStatus = f }

// SetHubURL wires the member host's hub-discovery reporter (see hubURLFn).
func (s *Server) SetHubURL(f func() string) { s.hubURLFn = f }

// SetBusResolver wires POST /v1/peers/bus: given a pane id it returns the bus
// that pane should join and a token for it, ("", "", nil) to mean "this daemon",
// or an error when the answer is unknown. Unset on a hub or a single-host node,
// where the local bus is always the answer.
//
// The error case is not decoration. "No hub exists" and "the hub exists but I
// could not reach it" are different answers. Collapsing them would tell every
// pane on a member host to leave the hub whenever it blipped, then rejoin on the
// next watchdog tick, in lockstep — and a rotated secret would park them locally
// for good.
func (s *Server) SetBusResolver(f func(paneID string) (string, string, error)) { s.busResolver = f }

// SetLLMProxy mounts the LLM routing proxy (see llm) and hands it the
// pane-to-harness lookup its routing depends on. Wired HERE rather than by
// the caller because the two halves are not optional to each other: a proxy
// without this hook silently routes every pane as if it had no harness,
// which is a whole routing tier quietly missing rather than an error.
func (s *Server) SetLLMProxy(svc *llmproxy.Service) {
	s.llm = svc
	svc.SetPaneHarness(s.paneHarnessRules)
}

// SetLLMForward hands this daemon's pane routes (/llm/pane/...) to the proxy
// service. They stay mounted for the panes that still carry this daemon's
// address in their environment; see llmserve.Client.Forward.
func (s *Server) SetLLMForward(h http.Handler) { s.llmForward = h }

// SetLLMProxyHealth supplies the "llmProxy" part of GET /v1/health.
func (s *Server) SetLLMProxyHealth(f func() map[string]any) { s.llmProxyHealth = f }

// paneHarnessRules answers the proxy's "what does this pane run, and what may
// it use", from the manager's memory. The rule itself is llmserve's, shared
// with the proxy service, which asks the database instead.
func (s *Server) paneHarnessRules(paneID string) (kinds, order []string, known bool) {
	if s.mgr.Harnesses == nil {
		return nil, nil, false
	}
	return llmserve.HarnessRules(s.mgr.HarnessForPane, s.mgr.Harnesses)(paneID)
}

// SetLocalGroupsForwarder arms the onward push of this host's local-pane map to
// the hub (see localGroupsSink). Called on member hosts only.
func (s *Server) SetLocalGroupsForwarder(f func(groups map[string]string)) { s.localGroupsSink = f }

// SetClipboardToken arms POST /v1/clipboard (see clipToken).
func (s *Server) SetClipboardToken(t string) { s.clipToken = t }

// EnablePush wires Web Push: it stores the sender + subscription store the
// /v1/push/* handlers use, and starts a notifier that pushes on attention (with
// per-dev suppression) for the lifetime of ctx. Idempotent-safe to call once at
// startup; the notifier's firehose subscription is released when ctx is cancelled.
func (s *Server) EnablePush(ctx context.Context, sender pushSender, ps pushStore) {
	s.sender = sender
	s.pushStore = ps
	s.pages, _ = ps.(pageStore)
	// s.focus, not a second oracle of its own: it is already the federated union
	// on a hub and the local presence hub elsewhere. Building another here meant
	// two pollers hitting every member's /v1/presence every 3s, and — worse —
	// two answers to "is anybody at a screen" that disagree between polls, so a
	// pane could alert a lens and push to the same person's phone.
	n := &notifier{sender: sender, subs: ps, focus: s.focus, names: s.mgr, audience: s.alertAudience}
	if s.hub != nil {
		// Hub owns push: notify on attention across ALL member hosts (merged
		// events) with merged presence suppression, so it never over-notifies a
		// user watching a remote-host session directly. Member hosts' own
		// notifiers stay inert (subscriptions live at the hub).
		go n.run(ctx, s.mergedNotifierEvents(ctx))
		return
	}
	id, ch := s.mgr.SubscribeEvents()
	go func() {
		defer s.mgr.UnsubscribeEvents(id)
		n.run(ctx, ch)
	}()
}

// sidecarSupervisor is the slice of *meridian.Supervisor the API drives.
type sidecarSupervisor interface {
	Reconcile([]meridian.Spec)
	Status() map[string]meridian.Status
}

// SetSidecars wires the Meridian supervisor. Settings applies then keep the
// running sidecars matching the meridian-kind accounts, and GET /v1/settings
// reports their state as llmSidecars (account name → status).
func (s *Server) SetSidecars(sv sidecarSupervisor) { s.sidecars = sv }

// sidecarsRunning is GET /v1/health's view of the sidecars.
func sidecarsRunning(st map[string]meridian.Status) map[string]bool {
	out := make(map[string]bool, len(st))
	for name, one := range st {
		out[name] = one.Running
	}
	return out
}

// reconcileSidecars re-derives the sidecar set from the stored accounts. A
// read failure is logged, not returned: the accounts themselves were just
// persisted, and refusing the settings write now would leave the UI showing
// a save that did happen.
func (s *Server) reconcileSidecars() {
	if s.sidecars == nil || s.llm == nil {
		return
	}
	accs, err := s.llm.Accounts()
	if err != nil {
		log.Printf("meridian: accounts unreadable after settings apply, sidecars left as they were: %v", err)
		return
	}
	s.sidecars.Reconcile(meridian.SpecsFrom(accs))
}

// Handler builds the routed HTTP handler (Go 1.22+ method+wildcard patterns).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", s.health)
	mux.HandleFunc("GET /v1/whoami", s.whoAmI)
	mux.HandleFunc("GET /v1/hub", s.hubInfo)
	mux.HandleFunc("GET /v1/projects", s.listProjects)
	mux.HandleFunc("POST /v1/projects", s.createProject)
	mux.HandleFunc("GET /v1/settings", s.getSettings)
	mux.HandleFunc("GET /v1/sandbox", s.getSandbox)
	mux.HandleFunc("PUT /v1/sandbox", s.putSandbox)
	mux.HandleFunc("POST /v1/sandbox/check", s.checkSandbox)
	mux.HandleFunc("POST /v1/lens-key", s.lensKey)
	s.sessionRoutes(mux)
	s.threadRoutes(mux)
	s.choiceRoutes(mux)
	s.memoryTidyRoutes(mux)
	s.repoSandboxRoutes(mux)
	s.tunnelRoutes(mux)
	s.publicShareRoutes(mux)
	// Base agents: folder-backed role definitions (internal/agent). Per-name
	// upsert and explicit delete, not a list replace — see putAgent.
	mux.HandleFunc("GET /v1/agents", s.listAgents)
	mux.HandleFunc("PUT /v1/agents/{name}", s.putAgent)
	mux.HandleFunc("DELETE /v1/agents/{name}", s.deleteAgent)
	mux.HandleFunc("GET /v1/agents/{name}/skills", s.listAgentSkills)
	mux.HandleFunc("POST /v1/agents/{name}/skills", s.addAgentSkill)
	mux.HandleFunc("GET /v1/agents/{name}/skills/{skill}", s.agentSkillText)
	mux.HandleFunc("POST /v1/agents/{name}/skills/{skill}/update", s.updateAgentSkill)
	mux.HandleFunc("DELETE /v1/agents/{name}/skills/{skill}", s.deleteAgentSkill)
	mux.HandleFunc("GET /v1/agents/{name}/mcp", s.listAgentMCP)
	mux.HandleFunc("POST /v1/agents/{name}/mcp", s.addAgentMCP)
	mux.HandleFunc("DELETE /v1/agents/{name}/mcp/{server}", s.deleteAgentMCP)
	mux.HandleFunc("GET /v1/capabilities", s.listCapabilities)
	mux.HandleFunc("POST /v1/capabilities/import", s.importCapabilities)
	mux.HandleFunc("PUT /v1/capabilities/{id}", s.putCapability)
	mux.HandleFunc("DELETE /v1/capabilities/{id}", s.deleteCapability)
	mux.HandleFunc("POST /v1/capabilities/{id}/pin", s.pinCapability)
	mux.HandleFunc("GET /v1/capabilities/sources", s.listCapSources)
	mux.HandleFunc("POST /v1/capabilities/sources", s.addCapSource)
	mux.HandleFunc("DELETE /v1/capabilities/sources/{id}", s.deleteCapSource)
	mux.HandleFunc("POST /v1/capabilities/sources/{id}/update", s.updateCapSource)
	mux.HandleFunc("GET /v1/agents/{name}/instances", s.listAgentInstances)
	mux.HandleFunc("POST /v1/agents/{name}/instances/restart", s.restartAgentInstances)
	// Instances: a base agent added to one shared window as its own session,
	// started with a prompt. Windows live on the daemon lenses talk to (the
	// hub), and so do agent sessions — no owner routing.
	mux.HandleFunc("GET /v1/windows/{id}/agents", s.listWindowAgents)
	mux.HandleFunc("POST /v1/windows/{id}/agents/{name}", s.startWindowAgentRoute)
	mux.HandleFunc("DELETE /v1/windows/{id}/agents/{name}", s.sleepWindowAgent)
	mux.HandleFunc("GET /v1/windows/{id}/agents/{name}/schedules", s.listWindowSchedules)
	mux.HandleFunc("POST /v1/windows/{id}/agents/{name}/schedules", s.changeWindowSchedule)
	mux.HandleFunc("POST /v1/panes/{id}/schedules", s.paneSchedules)
	// The task queue lives on the daemon lenses talk to (the hub), like the
	// windows: never proxied (tasks.go).
	mux.HandleFunc("GET /v1/tasks", s.listTasks)
	mux.HandleFunc("PATCH /v1/tasks/{id}", s.patchTask)
	mux.HandleFunc("POST /v1/tasks/{id}/move", s.moveTask)
	mux.HandleFunc("POST /v1/tasks/{id}/clear-lock", s.clearTaskLock)
	mux.HandleFunc("PATCH /v1/tasks/{id}/parts/{part}", s.patchPart)
	mux.HandleFunc("POST /v1/tasks/{id}/parts/{part}/send-back", s.sendBackPart)
	mux.HandleFunc("DELETE /v1/tasks/{id}", s.deleteTask)
	mux.HandleFunc("POST /v1/panes/{id}/tasks", s.paneTasks)
	s.todoRoutes(mux)
	s.repoDocRoutes(mux)
	s.keyRoutes(mux)
	s.passkeyRoutes(mux)
	s.loginRoutes(mux)
	mux.HandleFunc("POST /v1/panes/{id}/agent-signal", s.agentSignal)
	mux.HandleFunc("POST /v1/panes/{id}/agent-ask", s.agentAsk)
	mux.HandleFunc("POST /v1/panes/{id}/notices", s.paneNotices)
	mux.HandleFunc("POST /v1/panes/{id}/page", s.panePage)
	mux.HandleFunc("GET /v1/panes/{id}/bus-context", s.paneBusContext)
	mux.HandleFunc("PUT /v1/settings", s.putSettings)
	// GET /v1/workspaces is the aggregated list in hub mode, local otherwise.
	// The hub also exposes the registry and explicit per-host create/projects.
	if s.hub != nil {
		mux.HandleFunc("GET /v1/hosts", s.hub.listHosts)
		mux.HandleFunc("GET /v1/workspaces", s.hubListWorkspaces)
		mux.HandleFunc("GET /v1/hosts/{host}/projects", s.hub.hostScoped(s.listProjects, "/v1/projects"))
		mux.HandleFunc("POST /v1/hosts/{host}/projects", s.hub.hostScoped(s.createProject, "/v1/projects"))
		mux.HandleFunc("POST /v1/hosts/{host}/workspaces", s.hostCreateRoute())
		// Per-host settings: the lens configures any member host's startup command,
		// dev domain, tokens, etc. through the hub (self runs local).
		mux.HandleFunc("GET /v1/hosts/{host}/settings", s.hub.hostScoped(s.getSettings, "/v1/settings"))
		mux.HandleFunc("PUT /v1/hosts/{host}/settings", s.hub.hostScoped(s.putSettings, "/v1/settings"))
		mux.HandleFunc("POST /v1/hosts/{host}/upgrade", s.hub.hostScopedUpgrade(s.selfUpgrade, "/v1/upgrade"))
	} else {
		mux.HandleFunc("GET /v1/workspaces", s.listWorkspaces)
	}
	mux.HandleFunc("POST /v1/workspaces", s.createWorkspace) // bare = create on this node
	// Workspace/pane-scoped routes: s.scoped proxies them to the owning host in
	// hub mode (self runs local), and is a no-op in host-only mode.
	// Delete gets the same guard as archive: it is archive plus permanence.
	mux.HandleFunc("DELETE /v1/workspaces/{id}", s.archiveGuard(s.scoped(s.deleteWorkspace)))
	mux.HandleFunc("POST /v1/workspaces/{id}/panes", s.scoped(s.spawnPane))
	mux.HandleFunc("DELETE /v1/workspaces/{id}/panes/{paneId}", s.scoped(s.killPane))
	mux.HandleFunc("POST /v1/workspaces/{id}/archive", s.archiveGuard(s.scoped(s.archiveWorkspace)))
	mux.HandleFunc("POST /v1/workspaces/{id}/revive", s.reviveClearsWake(s.scoped(s.reviveWorkspace)))
	mux.HandleFunc("PUT /v1/workspaces/{id}/layout", s.scoped(s.putLayout))
	mux.HandleFunc("PUT /v1/workspaces/{id}/pane-order", s.scoped(s.putPaneOrder))
	// group is the SHARED window assignment: handled HERE (hub or lone
	// daemon), never proxied — the daemon the lens talks to is the window
	// authority. Same for the windows surface below.
	mux.HandleFunc("PUT /v1/workspaces/{id}/group", s.putGroup)
	// The scratchpad is kept here too, for the same reason (scratchpad.go).
	mux.HandleFunc("GET /v1/workspaces/{id}/scratchpad", s.getScratchpad)
	mux.HandleFunc("PUT /v1/workspaces/{id}/scratchpad", s.putScratchpad)
	mux.HandleFunc("GET /v1/windows", s.listWindows)
	mux.HandleFunc("POST /v1/windows/open-set", s.syncWindowOpen)
	mux.HandleFunc("POST /v1/windows/{id}/open", s.setWindowOpen(true))
	mux.HandleFunc("POST /v1/windows/{id}/close", s.setWindowOpen(false))
	mux.HandleFunc("PUT /v1/windows/{id}", s.renameWindow)
	mux.HandleFunc("PUT /v1/windows/{id}/size", s.setWindowSize)
	mux.HandleFunc("PUT /v1/windows/{id}/slots", s.setWindowSlots)
	mux.HandleFunc("PUT /v1/windows/{id}/priority", s.setWindowPriority)
	mux.HandleFunc("PUT /v1/workspaces/{id}/hostnames", s.hostnamesRoute(s.putHostnames))
	mux.HandleFunc("GET /v1/workspaces/{id}/port-suggestions", s.scoped(s.portSuggestions))
	mux.HandleFunc("GET /v1/workspaces/{id}/listeners", s.scoped(s.listeners))
	s.devServerRoutes(mux)
	mux.HandleFunc("GET /v1/workspaces/{id}/files", s.scoped(s.getFile))
	mux.HandleFunc("PUT /v1/workspaces/{id}/files", s.scoped(s.putFile))
	mux.HandleFunc("GET /v1/workspaces/{id}/dir", s.scoped(s.listDir))
	mux.HandleFunc("POST /v1/workspaces/{id}/paste", s.scoped(s.pasteImage))
	mux.HandleFunc("POST /v1/panes/{id}/harness", s.scoped(s.startPaneHarness))
	mux.HandleFunc("GET /v1/panes/{id}/snapshot", s.scoped(s.paneSnapshot))
	mux.HandleFunc("POST /v1/panes/{id}/resize", s.scoped(s.paneResize))
	mux.HandleFunc("GET /v1/panes/{id}/driver", s.scoped(s.paneDriver))
	mux.HandleFunc("GET /v1/workspaces/{id}/owns", s.scoped(s.workspaceOwns))
	mux.HandleFunc("PUT /v1/workspaces/{id}/owns", s.scoped(s.workspaceOwns))
	mux.HandleFunc("GET /v1/panes/{id}/agent", s.scoped(s.paneAgentHistory))
	mux.HandleFunc("POST /v1/panes/{id}/agent/reply", s.scoped(s.paneAgentReply))
	mux.HandleFunc("GET /v1/panes/{id}/agent/ws", s.paneAgentChat)
	mux.HandleFunc("GET /v1/me/sidebar", s.sidebarPrefs) // the thread page's groups, folded and ordered per person
	mux.HandleFunc("PUT /v1/me/sidebar/order", s.setSidebarOrder)
	mux.HandleFunc("PUT /v1/me/sidebar/{id}", s.setSidebarCollapsed)
	mux.HandleFunc("GET /v1/push/vapid", s.pushVAPID)
	mux.HandleFunc("GET /v1/push/subscriptions", s.listSubscriptions)
	mux.HandleFunc("POST /v1/push/subscriptions", s.createSubscription)
	mux.HandleFunc("DELETE /v1/push/subscriptions", s.deleteSubscription)
	mux.HandleFunc("POST /v1/upgrade", s.selfUpgrade)
	mux.HandleFunc("GET /v1/attach", s.attach)
	mux.HandleFunc("POST /v1/clipboard", s.clipboard)
	mux.HandleFunc("GET /v1/events", s.events)
	mux.HandleFunc("GET /v1/presence", s.presenceOwners) // hub polls members to union push suppression
	mux.HandleFunc("GET /v1/presence/drivers", s.presenceDrivers)
	mux.HandleFunc("POST /v1/peers/register", s.peersRegister)
	mux.HandleFunc("POST /v1/peers/pane-token", s.peersMintPaneToken)
	mux.HandleFunc("POST /v1/peers/host-token", s.peersHostToken)
	mux.HandleFunc("POST /v1/peers/bus", s.peersBus)
	mux.HandleFunc("POST /v1/peers/send", s.peersSend)
	mux.HandleFunc("POST /v1/peers/list", s.peersList)
	mux.HandleFunc("POST /v1/peers/agents", s.peersAgents)
	mux.HandleFunc("POST /v1/peers/sessions", s.peersSessions)
	mux.HandleFunc("POST /v1/peers/summary", s.peersSummary)
	mux.HandleFunc("POST /v1/peers/unregister", s.peersUnregister)
	mux.HandleFunc("POST /v1/peers/poll", s.peersPoll)
	mux.HandleFunc("POST /v1/peers/permission-request", s.peersPermissionRequest)
	mux.HandleFunc("POST /v1/peers/tasks/delegate", s.peersDelegate)
	mux.HandleFunc("POST /v1/peers/tasks/update", s.peersTaskUpdate)
	mux.HandleFunc("POST /v1/peers/tasks/list", s.peersTasksList)
	mux.HandleFunc("PUT /v1/peers/local-groups", s.peersLocalGroups)
	mux.HandleFunc("GET /v1/peers/ws", s.peersWS)
	mux.HandleFunc("GET /v1/peers/messages", s.peersGroupMessages)
	mux.HandleFunc("GET /v1/peers", s.peersGroupPeers)
	mux.HandleFunc("GET /v1/peers/viewer", s.peersViewerCredential)
	if s.llm != nil {
		// Pane LLM traffic (ANTHROPIC_BASE_URL points every pane here). Loopback
		// only: keyed accounts inject stored credentials, and panes are local —
		// a tailnet caller has no business borrowing this host's LLM accounts.
		// Within loopback there is deliberately no further gate: any local
		// process can use the routed account, pane id unverified. On this
		// single-user host every local process is the owner's own, and the
		// pane id is a routing/logging scope, not an identity. The day another
		// ACCOUNT shares the host, this needs a per-pane token like the peers
		// bus bearer (pane env already carries per-pane secrets — see
		// shellint.EnvForPane), not a bigger loopback check.
		// Per-METHOD patterns for the same reason as the relay below; GET also
		// covers HEAD (claude probes HEAD /api/hello on startup).
		llmH := s.llm.Handler()
		if s.llmForward != nil {
			// The proxy is its own service: pass on what still arrives here.
			llmH = s.llmForward
		}
		guarded := func(w http.ResponseWriter, r *http.Request) {
			if !requireLoopback(w, r) {
				return
			}
			llmH.ServeHTTP(w, r)
		}
		for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
			mux.HandleFunc(m+" /llm/pane/{pane}/{rest...}", guarded)
		}
		// Per-pane route override — scoped, so a hub-fronted lens lands on the
		// host whose proxy actually resolves that pane.
		mux.HandleFunc("GET /v1/panes/{id}/llm-route", s.scoped(s.getPaneLLMRoute))
		mux.HandleFunc("PUT /v1/panes/{id}/llm-route", s.scoped(s.putPaneLLMRoute))
		// What an account's upstream serves — the settings model picker asks
		// this instead of making the user type model names blind.
		mux.HandleFunc("GET /v1/llm/accounts/{name}/models", s.llmAccountModels)
		// Ask one claude account's quota upstream now, for a limit that lifted
		// early (a manual reset). Spends a one-token request (llmproxy/probe.go).
		mux.HandleFunc("POST /v1/llm/accounts/{name}/check", s.llmAccountCheck)
		// The stored key itself, on demand and only to a WhoIs-verified login
		// or the loopback owner — the settings read stays redacted (llmkey.go).
		mux.HandleFunc("GET /v1/llm/accounts/{name}/key", s.llmAccountKey)
	}
	if s.hubBus != nil {
		// Registered only on a member host with hub discovery armed, so a hub or
		// a single-host node has no relay surface at all. Per-METHOD patterns,
		// not a bare subtree: a method-less pattern is ambiguous against the
		// GET / catch-all below and panics the mux at startup. GET and POST are
		// the whole bus vocabulary (GET also carries the WS upgrade).
		relay := http.StripPrefix(HubBusPrefix, http.HandlerFunc(s.hubBusRelay))
		mux.Handle("GET "+HubBusPrefix+"/", relay)
		mux.Handle("POST "+HubBusPrefix+"/", relay)
	}
	// The web lens (served from the embedded bundle) catches everything not
	// matched by a more specific /v1 pattern.
	mux.Handle("GET /", web.Handler())
	return s.gate(crossOrigin(mux))
}

// clipboard receives tmux copy-mode text — piped here by the daemon-written
// ccmux-copy helper — and fans it out to the lenses attached to the pane's
// workspace, which write their OS clipboard. Auth = loopback AND the per-boot
// token from the user's 0700 runtime dir: writing someone's clipboard is a
// paste-a-command primitive, so another ACCOUNT on this host must not reach
// it (same-user callers can fake a copy via the tmux socket regardless — no
// pretense of a same-user boundary). 1MB cap: a copy is human-sized; a
// runaway pipe must not balloon every lens. Over the cap is REJECTED, not
// truncated — a clipboard that silently holds the first megabyte of what you
// copied is worse than one that visibly did nothing. Failures are logged — the
// caller discards the response, so this is the only place they can surface.
func (s *Server) clipboard(w http.ResponseWriter, r *http.Request) {
	if !requireLoopback(w, r) {
		return
	}
	if s.clipToken == "" {
		writeError(w, http.StatusServiceUnavailable, "clipboard pipe disabled")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Ccmux-Clip")), []byte(s.clipToken)) != 1 {
		log.Printf("clipboard: rejected post with bad token")
		writeError(w, http.StatusUnauthorized, "invalid clipboard token")
		return
	}
	paneID := r.Header.Get("X-Ccmux-Pane")
	if paneID == "" {
		writeError(w, http.StatusBadRequest, "X-Ccmux-Pane header required")
		return
	}
	const maxClip = 1 << 20
	text, err := io.ReadAll(io.LimitReader(r.Body, maxClip+1))
	if err != nil {
		// Split from "empty" and logged: a copy cut off mid-upload (the pane
		// exited, the client was killed) is a real failure, and every OTHER
		// branch here records itself. This was the one that vanished.
		log.Printf("clipboard: body read failed for pane %s after %d bytes: %v", paneID, len(text), err)
		writeError(w, http.StatusBadRequest, "clipboard body could not be read")
		return
	}
	if len(text) == 0 {
		writeError(w, http.StatusBadRequest, "empty clipboard body")
		return
	}
	if len(text) > maxClip {
		log.Printf("clipboard: rejected copy over %d bytes from pane %s", maxClip, paneID)
		writeError(w, http.StatusRequestEntityTooLarge, "copy exceeds 1MB")
		return
	}
	if err := s.mgr.BroadcastClipboard(paneID, text); err != nil {
		log.Printf("clipboard: %v", err)
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bytes": len(text)})
}

// hubInfo reports the discovered hub's base URL so a lens that connected to the
// local daemon can retarget itself to the federation hub automatically. url is
// "" when there is nothing to retarget to: this node is the hub itself, runs
// without tsnet, or no tag:ccmux-hub peer has been discovered (yet).
func (s *Server) hubInfo(w http.ResponseWriter, _ *http.Request) {
	url := ""
	if s.hubURLFn != nil {
		url = s.hubURLFn()
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": url})
}

// health reports liveness plus the federation handshake fields: the informational
// build string and the wire-contract integer the hub gates host compatibility on
// (see internal/version, daemon/docs/multihost-plan.md).
func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	resp := map[string]any{
		"ok":       true,
		"version":  version.Build,
		"contract": version.Contract,
		// The host's owner login, so the hub can attribute this host's
		// sessions to their human on every probe. Additive: an old hub
		// ignores it, an old host just reports nothing.
		"owner": s.mgr.Owner(),
		// This daemon's own child processes. A sustained defunct > 0 means
		// something started a process and never collected it, which is
		// invisible everywhere else until someone runs ps by hand (see the
		// package doc of internal/childproc). A brief non-zero reading right
		// after a child exits is normal — the async reap paths have that
		// window — which is why the lenses poll rather than alarm on one
		// sample. Additive: an old lens ignores the field.
		"children": childproc.Count(),
		// The web lens build this daemon serves (web.Build). An open page
		// that booted with another one moves onto it (web/update.js).
		// Additive: an old lens ignores the field.
		"web": web.Build,
		// Whether a caller on this machine is asked for the API token
		// (localgate.go). A daemon that says false leaves its API open to
		// every local process, a walled session among them.
		"localGate": s.apiToken != "",
	}
	// Where the LLM proxy runs and whether it answers: it is its own service
	// on Linux, and a daemon that is up says nothing about it by itself.
	// Additive: an old lens or hub ignores the field.
	if s.llmProxyHealth != nil {
		resp["llmProxy"] = s.llmProxyHealth()
	}
	// Whether each Meridian sidecar runs, by account name, wherever they run
	// (in the LLM proxy's service on Linux). Only that: this route asks no
	// token, and the rest (pids, errors) is in GET /v1/settings. Additive,
	// like llmProxy.
	if s.sidecars != nil {
		resp["llmSidecarsRunning"] = sidecarsRunning(s.sidecars.Status())
	}
	// Free space on the disks the worktrees, home and the repos are on, as
	// the last hourly look found it. Additive, like llmProxy.
	if s.diskHealth != nil {
		resp["disks"] = s.diskHealth()
	}
	writeJSON(w, http.StatusOK, resp)
}

// listWorkspaces serves the local list, window-stamped. ?raw=1 skips the
// stamping — the hub fetches members with it, because the member's window
// tables are not the authority for a hub-fronted lens (the hub's are), and
// the hub's import needs the legacy group intact.
func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("raw") == "1" {
		writeJSON(w, http.StatusOK, s.mgr.List())
		return
	}
	writeJSON(w, http.StatusOK, s.stampShared(s.mgr.List()))
}

// getSettings/putSettings expose the daemon-wide lens settings. What a pane
// runs is entirely the harness registry's business: the resolved harness list,
// the per-folder preselect rules, and — with an optional ?repoPath= — the
// resolvedHarness a picker should preselect for a workspace created there.
func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{
		// The host owner's login. Not write-only like the alias logins: the whole
		// point of the owner is to be shown — it labels this host's sessions in
		// every lens (see docs/multitenant-plan.md).
		"owner": s.mgr.Owner(),
		// Dev hostnames: secrets are write-only — GET reports presence, never values.
		"devDomain":           s.mgr.DevDomain(),
		"lensHostname":        s.mgr.LensHostname(),
		"cloudflareTokenSet":  s.mgr.CloudflareToken() != "",
		"tailscaleAuthKeySet": s.mgr.TailscaleAuthKey() != "",
		"devCertStatus":       s.devCertStatus(),
		// Which self-declared names are aliased, never what they map to. The
		// values are verified logins — emails — and this handler is unauthenticated,
		// so it follows the same write-only rule as the secrets above. The names
		// alone answer the question you'd read this for: is my lens aliased or not.
		"identityAliasNames": aliasNames(s.mgr.IdentityAliases()),
	}
	if !s.addTaskSettings(w, resp) || !s.addMemoryTidySettings(w, resp) {
		return
	}
	shareSecret, err := s.mgr.PublicShareSecret()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	resp["publicShareClientSecretSet"] = shareSecret != ""
	defaultSDK, err := s.mgr.DefaultSessionSDK()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	resp["defaultSessionSdk"] = defaultSDK
	if !s.addLLMSettings(w, resp) || !s.addHarnessSettings(w, r, resp) {
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) addTaskSettings(w http.ResponseWriter, resp map[string]any) bool {
	taskCap, err := s.mgr.TaskSlotsTotal()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["taskSlotsTotal"] = taskCap
	taskSDK, err := s.mgr.TaskBuilderSDK()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["taskBuilderSdk"] = taskSDK
	taskModels, err := s.mgr.TaskBuilderModels()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["taskBuilderModels"] = taskModels
	return true
}

func (s *Server) addMemoryTidySettings(w http.ResponseWriter, resp map[string]any) bool {
	sdk, err := s.mgr.MemoryTidySDK()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["memoryTidySdk"] = sdk
	model, err := s.mgr.MemoryTidyModel()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["memoryTidyModel"] = model
	return true
}

func (s *Server) addHarnessSettings(w http.ResponseWriter, r *http.Request, resp map[string]any) bool {
	if s.mgr.Harnesses == nil {
		return true
	}
	// Resolved list, built-in claude included — what a picker renders.
	hs, err := s.mgr.Harnesses.List()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["harnesses"] = hs
	// Per-folder preselect rules. Same read-failure rule as the list: a
	// blank rules editor that then saves would wipe the rules.
	rules, err := s.mgr.Harnesses.Rules()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["harnessRules"] = rules
	if repo := r.URL.Query().Get("repoPath"); repo != "" {
		// What a picker preselects for a workspace created there. The rule
		// SUGGESTS; nothing auto-starts — the empty-with-preselect
		// contract createWorkspaceReq.StartupCommand documents.
		resp["resolvedHarness"] = s.mgr.Harnesses.PreselectFor(repo)
	}
	return true
}

// devCertStatus reports the wildcard-cert lifecycle for the settings UI. The
// devhost server injects the live reporter; without one (tests, -tsnet off)
// only the unset/unknown distinction is available.
func (s *Server) devCertStatus() string {
	if s.devStatus != nil {
		return s.devStatus()
	}
	if s.mgr.DevDomain() == "" {
		return "unset"
	}
	return "unknown"
}

// settingsRequest is the PUT body. Every field is a pointer so an absent key
// means "leave this alone" rather than "set it to the zero value".
type settingsRequest struct {
	DevDomain        *string `json:"devDomain"`
	LensHostname     *string `json:"lensHostname"`
	CloudflareToken  *string `json:"cloudflareToken"`
	TailscaleAuthKey *string `json:"tailscaleAuthKey"`
	// The Tailscale OAuth client secret public shares join with; empty clears it.
	PublicShareClientSecret *string `json:"publicShareClientSecret"`
	// Replaces the whole alias map rather than merging: an alias you couldn't
	// remove by sending the map without it would be a trap.
	IdentityAliases *map[string]string `json:"identityAliases"`
	// The host owner's tailnet login (email); empty clears it.
	Owner *string `json:"owner"`
	// LLM routing: the accounts list replaces wholly (same trap-avoidance as
	// aliases), but an account resubmitted with an empty apiKey keeps its
	// stored key, so the redacted GET view round-trips safely.
	LLMAccounts *[]llmproxy.Account `json:"llmAccounts"`
	LLMRoute    *string             `json:"llmRoute"`
	// The user harness list replaces wholly (same trap-avoidance as aliases).
	// GET reports the resolved list with the built-in claude included; an
	// entry named "claude" here overrides that built-in.
	Harnesses *[]harness.Harness `json:"harnesses"`
	// Per-folder preselect rules; the list replaces wholly. The retired
	// startupCommand/startupRules keys decode into nothing here and are
	// silently ignored — the compat contract an old lens's saves rely on.
	HarnessRules *[]harness.Rule `json:"harnessRules"`
	// The most queued tasks built at once across every window; 0 for none.
	TaskSlotsTotal *int `json:"taskSlotsTotal"`
	// The task builder mode: "filer" (Same as the filer), "claude",
	// "antigravity", "opencode" or "codex".
	TaskBuilderSDK *string `json:"taskBuilderSdk"`
	// Per-SDK default Normal and Hard builder models for Settings -> Tasks.
	TaskBuilderModels *map[string]store.BuilderModels `json:"taskBuilderModels"`
	// The default SDK for new repo main ("lead") sessions: "claude",
	// "antigravity", "opencode" or "codex".
	DefaultSessionSDK *string `json:"defaultSessionSdk"`
	// Nightly memory tidy-up runner SDK ("" for auto, or "claude",
	// "antigravity", "opencode", "codex") and optional model override.
	MemoryTidySDK   *string `json:"memoryTidySdk"`
	MemoryTidyModel *string `json:"memoryTidyModel"`
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var req settingsRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !s.mayMoveLens(w, r, req) {
		return
	}
	if msg, ok := s.rejectSettings(req); !ok {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if msg := rejectShareSecret(req); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if !s.validateExtraSettings(w, req) {
		return
	}
	if err := s.applySettings(req); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.applyExtraSettings(req); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.getSettings(w, r)
}

func (s *Server) validateExtraSettings(w http.ResponseWriter, req settingsRequest) bool {
	if err := taskCapOf(req, manager.ValidateTaskSlotsTotal); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	if err := taskModelsOf(req, manager.ValidateTaskBuilderModels); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return s.validateTaskBuilderSDK(w, req) && s.validateDefaultSessionSDK(w, req) && s.validateMemoryTidySettings(w, req)
}

func (s *Server) applyExtraSettings(req settingsRequest) error {
	if err := taskCapOf(req, s.mgr.SetTaskSlotsTotal); err != nil {
		return err
	}
	if err := taskSDKOf(req, s.mgr.SetTaskBuilderSDK); err != nil {
		return err
	}
	if err := taskModelsOf(req, s.mgr.SetTaskBuilderModels); err != nil {
		return err
	}
	if err := defaultSessionSDKOf(req, s.mgr.SetDefaultSessionSDK); err != nil {
		return err
	}
	return s.applyMemoryTidySettings(req)
}

// taskCapOf hands the request's cap across windows to do (validate, then
// store), or does nothing when the request leaves the cap alone. It sits
// outside rejectSettings and applySettings, which are frozen over the
// complexity cap.
func taskCapOf(req settingsRequest, do func(int) error) error {
	if req.TaskSlotsTotal == nil {
		return nil
	}
	return do(*req.TaskSlotsTotal)
}

func taskSDKOf(req settingsRequest, do func(string) error) error {
	if req.TaskBuilderSDK == nil {
		return nil
	}
	return do(*req.TaskBuilderSDK)
}

func taskModelsOf(req settingsRequest, do func(map[string]store.BuilderModels) error) error {
	if req.TaskBuilderModels == nil {
		return nil
	}
	return do(*req.TaskBuilderModels)
}

func defaultSessionSDKOf(req settingsRequest, do func(string) error) error {
	if req.DefaultSessionSDK == nil {
		return nil
	}
	return do(*req.DefaultSessionSDK)
}

func (s *Server) validateTaskBuilderSDK(w http.ResponseWriter, req settingsRequest) bool {
	if req.TaskBuilderSDK == nil {
		return true
	}
	mode := store.NormalizeBuilderMode(strings.TrimSpace(*req.TaskBuilderSDK))
	if err := manager.ValidateTaskBuilderSDK(mode); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	// Same as the filer needs no SDK of the host's own: a part filed by an
	// Antigravity session could only have come from a host that has it.
	return mode == store.BuilderFiler || s.sdkTaken(w, mode)
}

func (s *Server) validateDefaultSessionSDK(w http.ResponseWriter, req settingsRequest) bool {
	if req.DefaultSessionSDK == nil {
		return true
	}
	if err := manager.ValidateDefaultSessionSDK(*req.DefaultSessionSDK); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return s.sdkTaken(w, store.NormalizeSDK(strings.TrimSpace(*req.DefaultSessionSDK)))
}

func (s *Server) validateMemoryTidySettings(w http.ResponseWriter, req settingsRequest) bool {
	if req.MemoryTidyModel != nil {
		if err := manager.ValidateMemoryTidyModel(*req.MemoryTidyModel); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return false
		}
	}
	if req.MemoryTidySDK == nil {
		return true
	}
	sdk := strings.TrimSpace(*req.MemoryTidySDK)
	if err := manager.ValidateMemoryTidySDK(sdk); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	return sdk == "" || s.sdkTaken(w, sdk)
}

func (s *Server) applyMemoryTidySettings(req settingsRequest) error {
	if req.MemoryTidySDK != nil {
		if err := s.mgr.SetMemoryTidySDK(*req.MemoryTidySDK); err != nil {
			return err
		}
	}
	if req.MemoryTidyModel != nil {
		if err := s.mgr.SetMemoryTidyModel(*req.MemoryTidyModel); err != nil {
			return err
		}
	}
	return nil
}

// rejectSettings validates the request against the state it would produce,
// before anything is persisted. It returns the message to send and ok=false when
// the request must be refused.
func (s *Server) rejectSettings(req settingsRequest) (string, bool) {
	// Custom-domain mode is unusable without a token to issue certs with.
	domain, token := s.mgr.DevDomain(), s.mgr.CloudflareToken()
	if req.DevDomain != nil {
		domain = strings.TrimSpace(*req.DevDomain)
	}
	if req.CloudflareToken != nil {
		token = strings.TrimSpace(*req.CloudflareToken)
	}
	if domain != "" && token == "" {
		return "devDomain requires a cloudflareToken for DNS-01 certs", false
	}
	// Manager-level validation surfaced here so a bad label is the caller's 400.
	if req.LensHostname != nil {
		if msg := s.mgr.ValidateLensHostname(*req.LensHostname); msg != "" {
			return msg, false
		}
		// Hub mode: the label must be free across the whole fleet, not just
		// this host — a member's workspace may already serve it.
		label := strings.ToLower(strings.TrimSpace(*req.LensHostname))
		if s.hub != nil && label != "" {
			if host, _, ok := s.hub.agg.HostnameOwner(label); ok {
				return fmt.Sprintf("hostname %q is already mapped by a workspace on host %s", label, host), false
			}
		}
	}
	// LLM fields are validated as the state they'd produce (a request can't
	// route to an account it also removes); without the proxy mounted they'd
	// be silently dropped, which a 200 must not pretend was applied.
	if req.LLMAccounts != nil || req.LLMRoute != nil {
		if s.llm == nil {
			return "llm proxy is not available on this daemon", false
		}
		if msg := s.llm.Reject(req.LLMAccounts, req.LLMRoute); msg != "" {
			return msg, false
		}
	}
	if (req.Harnesses != nil || req.HarnessRules != nil) && s.mgr.Harnesses == nil {
		return "harnesses are not available on this daemon", false
	}
	if req.Harnesses != nil {
		if msg := s.mgr.Harnesses.Reject(*req.Harnesses); msg != "" {
			return msg, false
		}
	}
	// An alias row missing either side is the caller's mistake, not something to
	// silently drop and then answer 200 to.
	if req.IdentityAliases != nil {
		for name, login := range *req.IdentityAliases {
			if strings.TrimSpace(name) == "" || strings.TrimSpace(login) == "" {
				return manager.ErrIncompleteAlias.Error(), false
			}
		}
	}
	return "", true
}

// applySettings persists every field the request carried. Each setter takes the
// dereferenced value; a nil field is skipped.
func (s *Server) applySettings(req settingsRequest) error {
	strs := []struct {
		val *string
		set func(string) error
	}{
		{req.DevDomain, s.mgr.SetDevDomain},
		{req.LensHostname, s.mgr.SetLensHostname},
		{req.CloudflareToken, s.mgr.SetCloudflareToken},
		{req.TailscaleAuthKey, s.mgr.SetTailscaleAuthKey},
		{req.PublicShareClientSecret, s.mgr.SetPublicShareSecret},
		{req.Owner, s.mgr.SetOwner},
	}
	for _, f := range strs {
		if f.val == nil {
			continue
		}
		if err := f.set(*f.val); err != nil {
			return err
		}
	}
	if req.IdentityAliases != nil {
		if err := s.mgr.SetIdentityAliases(*req.IdentityAliases); err != nil {
			return err
		}
	}
	if req.LLMAccounts != nil || req.LLMRoute != nil {
		if err := s.llm.Apply(req.LLMAccounts, req.LLMRoute); err != nil {
			return err
		}
		s.reconcileSidecars()
	}
	if req.Harnesses != nil {
		if err := s.mgr.Harnesses.Apply(*req.Harnesses); err != nil {
			return err
		}
	}
	if req.HarnessRules != nil {
		return s.mgr.Harnesses.SetRules(*req.HarnessRules)
	}
	return nil
}

// aliasNames lists the aliased names, dropping the logins they map to. Sorted so
// the settings response is stable between reads.
func aliasNames(aliases map[string]string) []string {
	names := make([]string, 0, len(aliases))
	for name := range aliases {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// putHostnames replaces a workspace's dev-hostname mappings ({name, port}
// rows from the app's Hostnames sheet) and, when present, its dev-server
// command override. Validation and the tailnet-wide uniqueness check live in
// the manager; success returns the updated workspace.
func (s *Server) putHostnames(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Hostnames  []model.Hostname `json:"hostnames"`
		DevCommand *string          `json:"devCommand"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	ws, err := s.mgr.SetHostnames(r.PathValue("id"), req.Hostnames)
	if err == nil && req.DevCommand != nil {
		err = s.mgr.SetDevCommand(r.PathValue("id"), *req.DevCommand)
	}
	if err != nil {
		writeWorkspaceError(w, err)
		return
	}
	s.hostnamesSaved()
	writeJSON(w, http.StatusOK, ws)
}

// portSuggestions proposes {name, port, source} rows plus the resolved dev
// command for the Hostnames sheet, detected from the workspace repo's config
// files (never executed), and what the workspace's panes are listening on
// right now — the rows a mapping can be made from with one click.
func (s *Server) portSuggestions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	suggestions, err := s.mgr.PortSuggestions(id)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	command, source, resolveErr := s.mgr.ResolveDevCommand(id)
	// detectedCommand is detection alone, override ignored — the sheet flags a
	// stored command whose repo-detected counterpart has since changed.
	detected, detectErr := s.mgr.DetectedDevCommand(id)
	listening, _ := s.mgr.Listeners(id)
	resp := map[string]any{
		"suggestions":      suggestions,
		"devCommand":       command,
		"devCommandSource": source,
		"detectedCommand":  detected,
		"listening":        listening,
	}
	cmdErr := detectErr
	if cmdErr == nil {
		cmdErr = resolveErr
	}
	if cmdErr != nil {
		log.Printf("port-suggestions: %s: dev command detection failed: %v", id, cmdErr)
		resp["devCommandError"] = cmdErr.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

// listeners is the cheap live half of portSuggestions: what the workspace's
// panes hold right now, and nothing else. The Hostnames sheet polls this
// while open — polling port-suggestions would re-parse the repo's config
// files every tick for data that only changes on a scan.
func (s *Server) listeners(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ls, ok := s.mgr.Listeners(id)
	if !ok {
		writeError(w, http.StatusNotFound, "unknown workspace "+id)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"listening": ls})
}

type createWorkspaceReq struct {
	Name     string `json:"name"`
	RepoPath string `json:"repoPath"`
	CWD      string `json:"cwd"`
	// StartupCommand is what the first pane runs; omitted or "" means a bare
	// shell — the lens preselects a harness via resolvedHarness instead of
	// the daemon typing anything (empty-with-preselect).
	StartupCommand string `json:"startupCommand"`
	CreatedBy      string `json:"createdBy"`
	// Group is the shared sidebar group ("window") the workspace starts in;
	// "" lets the first Mac window adopt it.
	Group string `json:"group"`
}

func (s *Server) createWorkspace(w http.ResponseWriter, r *http.Request) {
	var req createWorkspaceReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.RepoPath == "" {
		writeError(w, http.StatusBadRequest, "repoPath required")
		return
	}
	ws, err := s.mgr.CreateWorkspace(req.Name, req.RepoPath, req.CWD, req.StartupCommand, req.CreatedBy, req.Group)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// The new workspace starts in the shared window it was created into.
	// SeedWindowMembership also writes the import marker, because the legacy
	// ws_group column is persisted at create for compat and must NEVER act as
	// a source for a workspace born with membership — without the marker,
	// removing it from the window would resurrect it on the next list. Local
	// creates only — a hub proxying to a remote host seeds in hostCreateRoute.
	if req.Group != "" {
		if verr := s.mgr.SeedWindowMembership(ws.ID, req.Group); verr != nil {
			log.Printf("windows: seeding membership for %s failed: %v", ws.ID, verr)
		}
	}
	writeJSON(w, http.StatusCreated, ws)
}

type spawnPaneReq struct {
	CWD            string `json:"cwd"`
	StartupCommand string `json:"startupCommand"`
	CreatedBy      string `json:"createdBy"`
	// Harness spawns the pane by harness NAME instead of raw command — the
	// pane records what it is, and the harness's own command and autoconfirm
	// rules apply. Mutually exclusive with startupCommand.
	Harness string `json:"harness"`
}

func (s *Server) spawnPane(w http.ResponseWriter, r *http.Request) {
	var req spawnPaneReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Harness != "" {
		s.spawnHarnessPane(w, r.PathValue("id"), req)
		return
	}
	p, err := s.mgr.SpawnPane(r.PathValue("id"), req.CWD, req.StartupCommand, req.CreatedBy)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) spawnHarnessPane(w http.ResponseWriter, wsID string, req spawnPaneReq) {
	if req.StartupCommand != "" {
		writeError(w, http.StatusBadRequest, "harness and startupCommand are mutually exclusive")
		return
	}
	if s.mgr.Harnesses == nil {
		writeError(w, http.StatusBadRequest, "harnesses are not available on this daemon")
		return
	}
	h, err := s.mgr.Harnesses.Resolve(req.Harness)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.checkHarnessAccounts(h); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	p, err := s.mgr.SpawnHarnessPane(wsID, req.CWD, req.CreatedBy, h, "")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

// addLLMSettings fills the llm half of the settings answer. Split out of
// getSettings to keep that handler under the complexity cap, and because it
// is one subject: accounts, where panes route, and what the proxy has learned
// about each account. Reports false when it has already written the error.
func (s *Server) addLLMSettings(w http.ResponseWriter, resp map[string]any) bool {
	if s.llm == nil {
		return true
	}
	// LLM routing: accounts follow the write-only rule above (key presence,
	// never key values); absent keys mean the proxy isn't mounted. A read
	// failure is a 503, never an empty list — a blank page the user then
	// saves would wipe the stored accounts.
	accs, route, err := s.llm.Snapshot()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["llmAccounts"] = accs
	resp["llmRoute"] = route
	// Live health per account — limits, usage percentages, last seen —
	// for the Accounts tab. Same read-failure rule as the list itself.
	sts, err := s.llm.Statuses()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["llmAccountStatus"] = sts
	// Per-pane overrides (pane id → account name) so a client can render
	// every pane's route picker from one fetch instead of N calls.
	routes, err := s.llm.PaneRoutes()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	resp["llmPaneRoutes"] = routes
	// The RESOLVED order behind each pane, head first: who answers now and
	// who follows when that account hits its limit. Overrides alone cannot
	// be turned into this by a client — the harness's kinds and order and
	// the live health all feed it — so it ships resolved, from one read of
	// the settings rather than three per pane.
	//
	// Best-effort: a failure here drops the chain display, it does not
	// take the whole settings page down with it.
	if orders, failures, err := s.llm.PaneOrders(livePaneIDs(s.mgr)); err == nil {
		resp["llmPaneOrders"] = orders
		// Shipped alongside so a lens can SAY a pane's routing is broken.
		// Absent from the order map alone reads identically to a one-account
		// chain, so such a pane looked healthy until its next request 502'd.
		resp["llmPaneOrderErrors"] = failures
	} else {
		log.Printf("settings: pane llm orders unavailable: %v", err)
	}
	if s.sidecars != nil {
		resp["llmSidecars"] = s.sidecars.Status()
	}
	return true
}

// livePaneIDs is every pane the daemon currently holds, across workspaces —
// the set a lens can be showing a route menu for.
func livePaneIDs(mgr *manager.Manager) []string {
	var ids []string
	for _, ws := range mgr.List() {
		for _, p := range ws.Panes {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

// killPane force-closes one pane — a hosted tab's ✕ in some lens. 204 whether
// or not the pane still existed (close is idempotent).
func (s *Server) killPane(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.KillPane(r.PathValue("id"), r.PathValue("paneId")); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// archiveWorkspace is the lenses' "Close Session": the tmux session dies but
// the recipe stays cold and revivable — the non-destructive sibling of DELETE.
func (s *Server) archiveWorkspace(w http.ResponseWriter, r *http.Request) {
	ws, err := s.mgr.ArchiveWorkspace(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) reviveWorkspace(w http.ResponseWriter, r *http.Request) {
	ws, err := s.mgr.ReviveWorkspace(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

type layoutReq struct {
	Blob        string `json:"blob"`
	BaseVersion int    `json:"baseVersion"`
}

// putLayout stores a workspace's opaque layout blob under optimistic concurrency.
// A stale baseVersion returns 409 with the current {version, blob} so the client
// can rebase; success returns {version} and broadcasts the change to other lenses.
func (s *Server) putLayout(w http.ResponseWriter, r *http.Request) {
	var req layoutReq
	if !decodeJSON(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	newV, err := s.mgr.SetLayout(id, req.Blob, req.BaseVersion)
	switch {
	case errors.Is(err, manager.ErrLayoutConflict):
		cur := s.mgr.Workspace(id)
		blob := ""
		if cur != nil {
			blob = cur.LayoutJSON
		}
		writeJSON(w, http.StatusConflict, map[string]any{"version": newV, "blob": blob})
	case err != nil:
		writeError(w, http.StatusNotFound, err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"version": newV})
	}
}

// paneSnapshot returns a pane's current screen as escape-preserving bytes
// (base64 in "data"), the same seed an attach delivers — for a lens that wants a
// preview without opening an attach WebSocket. An optional ?history=N prepends N
// lines of scrollback. ?plain=1 returns the visible screen as plain text instead,
// which is what the attention board's shrunk tiles draw: no emulator, and no
// resize of the shared pane. "cols"/"rows" are the pane's size, so a lens can
// scale the text to its tile. 404 if the pane is unknown; 409 if its workspace
// is cold (no live tmux to capture).
func (s *Server) paneSnapshot(w http.ResponseWriter, r *http.Request) {
	paneID := r.PathValue("id")
	wsID := s.mgr.WorkspaceForPane(paneID)
	if wsID == "" {
		writeError(w, http.StatusNotFound, "unknown pane")
		return
	}
	ctrl := s.mgr.Controller(wsID)
	if ctrl == nil {
		writeError(w, http.StatusConflict, "workspace not live")
		return
	}
	history := 0
	if h := r.URL.Query().Get("history"); h != "" {
		if n, err := strconv.Atoi(h); err == nil && n > 0 {
			history = n
		}
	}
	capture := func() ([]byte, error) { return ctrl.Capture(paneID, history) }
	if r.URL.Query().Get("plain") == "1" {
		capture = func() ([]byte, error) { return ctrl.CaptureText(paneID) }
	}
	b, err := capture()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := map[string]any{"pane": paneID, "data": b64(b)}
	if p := s.mgr.PaneByID(paneID); p != nil {
		out["cols"], out["rows"] = p.Cols, p.Rows
	}
	writeJSON(w, http.StatusOK, out)
}

// paneResize sets a pane's size with no attach socket: the attention board
// sizes each passive tile's pane to the tile, the way a lens sizes a pane to
// its screen. The same entry as an attach resize (Manager.ResizePane), so the
// size is bounded, persisted and broadcast as pane-size to every attached lens.
// 404 if the pane is unknown, 409 if its workspace is cold, 400 for a size tmux
// will not take.
func (s *Server) paneResize(w http.ResponseWriter, r *http.Request) {
	paneID := r.PathValue("id")
	wsID := s.mgr.WorkspaceForPane(paneID)
	if wsID == "" {
		writeError(w, http.StatusNotFound, "unknown pane")
		return
	}
	if s.mgr.Controller(wsID) == nil {
		writeError(w, http.StatusConflict, "workspace not live")
		return
	}
	var req struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	changed, err := s.mgr.ResizePane(paneID, req.Cols, req.Rows)
	switch {
	case errors.Is(err, manager.ErrBadPaneSize):
		writeError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		log.Printf("resize pane %s to %dx%d over REST: %v", paneID, req.Cols, req.Rows, err)
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pane": paneID, "cols": req.Cols, "rows": req.Rows, "changed": changed})
}

// paneDriver reports the human currently driving a pane's workspace, for the git
// co-author trailer. 404 if the pane is unknown; 204 when nobody is driving (a
// solo/unattended session), so the hook simply adds no trailer.
func (s *Server) paneDriver(w http.ResponseWriter, r *http.Request) {
	wsID := s.mgr.WorkspaceForPane(r.PathValue("id"))
	if wsID == "" {
		writeError(w, http.StatusNotFound, "unknown pane")
		return
	}
	driver, ok := s.presence.Driver(wsID)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, driver)
}

// --- JSON helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}
