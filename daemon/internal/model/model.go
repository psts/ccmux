// Package model holds ccmuxd's durable domain types: workspaces and panes. A
// workspace maps to one tmux session; a pane maps to one tmux window (holding a
// single tmux pane — ccmux never splits inside tmux). The SplitTree layout is a
// lens-side concept the daemon stores as an opaque versioned JSON blob.
package model

import (
	"encoding/json"
	"strings"

	"ccmux.dev/ccmuxd/internal/gitstatus"
)

// Status is a workspace/pane lifecycle state.
type Status string

const (
	// StatusLive means the backing tmux session/window currently exists.
	StatusLive Status = "live"
	// StatusCold means only the registry record survives (tmux server died or
	// host rebooted); revivable by replaying startup commands.
	StatusCold Status = "cold"
)

// SessionSignal is what a Claude Code hook says about the SESSION running in a
// pane — a different question from whether the pane, the claude process, or its
// MCP servers exist. The MCP server stays loaded across the session picker, so
// only these signals can tell "a session that will read your message" from
// "the binary is running".
type SessionSignal string

const (
	// SessionStarted: a session began in this pane (SessionStart).
	SessionStarted SessionSignal = "started"
	// SessionEnded: a session finished (SessionEnd).
	SessionEnded SessionSignal = "ended"
	// SessionActive: any other hook — proof a session is running even if its
	// start was never observed, which is what makes a missed start self-heal.
	SessionActive SessionSignal = "active"
	// SessionNone: the pane's foreground is a bare shell, so nothing is running
	// there whatever the hooks did or did not say. Unlike SessionEnded — which
	// retires one session id — this retires the pane's whole set, because it is
	// an observation of the pane rather than a report from a session. It is the
	// backstop for every hook that never arrived: a daemon restarting, a session
	// that predates the hook install, a SIGKILL that fired no SessionEnd.
	SessionNone SessionSignal = "none"
	// SessionUnknown: Claude is in this pane's foreground, so any earlier
	// "nothing is running here" is void — but with no hook to name a session id,
	// the honest state is not-knowing rather than a fabricated live session.
	//
	// It exists because SessionNone had no counterpart. The shell backstop fires
	// on every daemon restart (tmux replays each pane's command on subscribe), so
	// a pane caught at its shell for one moment was recorded as holding no
	// session — and only a SessionStart hook could ever say otherwise. On a host
	// with no hooks installed, that verdict was permanent: a healthy Claude with
	// a connected bus socket stayed hidden from every listing for the life of the
	// pane. An observation must not outlive the observation that replaces it.
	SessionUnknown SessionSignal = "unknown"
)

// Attention is a pane's activity state, driven primarily by Claude Code hooks
// and secondarily by %output flow. It powers session-list coloring in lenses.
type Attention string

const (
	AttentionRunning    Attention = "running"     // producing output
	AttentionIdle       Attention = "idle"        // quiet, nothing needed
	AttentionNeedsInput Attention = "needs_input" // blocked on the user
	AttentionDone       Attention = "done"        // finished a task
)

// Claims reports whether an attention value asks something of a human. running
// and idle are ambient; done and needs_input are what a flash, a push and the
// attention board are about.
func (a Attention) Claims() bool {
	return a == AttentionDone || a == AttentionNeedsInput
}

// AttentionReason says why a pane claims a human, which the attention board
// sorts by: a pane that cannot go on (permission, question) comes before one
// that is only waiting for its next instruction (finished). "" on a pane that
// claims nothing, and on a needs_input from a harness too old to say which.
type AttentionReason string

const (
	ReasonNone       AttentionReason = ""
	ReasonPermission AttentionReason = "permission" // wants to run something
	ReasonQuestion   AttentionReason = "question"   // asked the human a question
	ReasonFinished   AttentionReason = "finished"   // turn over, your move
)

// NextClaimSince is when a pane's claim on a human began, for the board's
// oldest-first order: kept while the same claim carries on (a Stop and then
// Claude's idle reminder a minute later are one wait, not two), restarted at
// now for a new one, and zero once the pane claims nothing.
func NextClaimSince(prev Pane, att Attention, reason AttentionReason, now int64) int64 {
	switch {
	case !att.Claims():
		return 0
	case prev.Attention.Claims() && prev.AttentionReason == reason && prev.AttentionSince != 0:
		return prev.AttentionSince
	default:
		return now
	}
}

// Scratchpad is a workspace's free-text notes, one shared copy per workspace.
// UpdatedAt (unix ms) and UpdatedBy (login) name the last save.
type Scratchpad struct {
	Content   string `json:"content"`
	UpdatedAt int64  `json:"updatedAt"`
	UpdatedBy string `json:"updatedBy"`
}

// Workspace is a project working context: one tmux session, N panes.
type Workspace struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	RepoPath      string  `json:"repoPath"`
	CreatedBy     string  `json:"createdBy"`
	CreatedAt     int64   `json:"createdAt"` // unix millis
	TmuxSession   string  `json:"tmuxSession"`
	Status        Status  `json:"status"`
	LayoutJSON    string  `json:"layoutJson,omitempty"`
	LayoutVersion int     `json:"layoutVersion"`
	Panes         []*Pane `json:"panes"`
	// Git is the repo's dashboard status (branch, ahead/behind, changed files),
	// computed daemon-side by the manager's collector — the repo lives on the
	// daemon's host, so lenses can't read it locally. Runtime-only (not stored);
	// nil until the first collection.
	Git *gitstatus.Status `json:"git,omitempty"`
	// Host is the MagicDNS label of the ccmuxd node this workspace lives on,
	// stamped by the hub as it aggregates hosts (runtime-only, never persisted —
	// a workspace's host is implicit in which daemon served it). A host daemon's
	// own responses leave it ""; the hub fills it. See daemon/docs/multihost-plan.md.
	Host string `json:"host,omitempty"`
	// Group is the SHARED window this workspace sits in — one arrangement for
	// everyone, stamped at serve time from the windows tables (the persisted
	// ws_group column underneath is legacy, read only to import pre-windows
	// arrangements). Empty = ungrouped: the lens shows it under Available.
	// See docs/multitenant-plan.md ("v2: shared windows").
	Group string `json:"group,omitempty"`
	// Owner is the login of the human this workspace belongs to — the owner
	// of the host it runs on. Runtime-stamped like Host, never persisted.
	// Labels ungrouped sessions in the lenses ("patric").
	Owner string `json:"owner,omitempty"`
	// Hostnames are the workspace's dev-hostname mappings (see model.Hostname).
	Hostnames []Hostname `json:"hostnames,omitempty"`
	// Listeners is runtime-only: the ports this workspace's panes hold right
	// now, from the daemon's socket scan. Never persisted.
	Listeners []Listener `json:"listeners,omitempty"`
	// DevCommand starts this repo's dev server (internal/devserver). Empty =
	// resolve by detection (portdetect.DetectCommand) at start time; set =
	// the person's explicit override from the Hostnames dialog.
	DevCommand string `json:"devCommand,omitempty"`
	// DevServer is the repo's dev server as the lists carry it (its state,
	// ports and last change; internal/devserver's Status, already encoded).
	// Runtime-only, stamped by the daemon; absent for a repo whose server is
	// off.
	DevServer json.RawMessage `json:"devServer,omitempty"`
	// Agent names the base agent this workspace IS an instance of ("" for an
	// ordinary project session). An agent session belongs to a shared window,
	// not a repo: its RepoPath is the instance folder under
	// ~/.ccmux/windows/<window>/agents/<name>, and its first pane is the
	// agent pane. See docs/agent-spec.md §12.
	Agent string `json:"agent,omitempty"`
}

// Hostname is one dev-hostname mapping: https://<Name>.<suffix> over the
// tailnet reverse-proxies to a port on the daemon host. Name is the bare DNS
// label ("chartlabs-app"); the daemon's serving mode picks the suffix (the
// configured dev domain, else per-hostname tsnet nodes on ts.net).
//
// Port is the port the app binds on its own — the `-p 3003` in its dev
// script, the uvicorn flag the user types, a compose published port. ccmux
// never tells the app where to listen; it watches what the workspace's panes
// listen on (see internal/listeners) and routes the name there. Name and
// Port are persisted; the rest is runtime-only, stamped by the daemon:
//
//   - URL: the resolved https URL under the active serving mode.
//   - Listening: a pane of this workspace holds the port, or something on
//     the host answers on it (Docker's published ports are root-owned and
//     cannot be tied to a pane, so a plain answer counts).
//   - LivePort: where the name actually routes when it differs from Port —
//     the workspace's single unmapped listener, only when it sits just above
//     Port (vite's "5173 busy, using 5174"; see manager.resolveRoutes).
//     0 = routes to Port.
//   - HeldBy: the name of ANOTHER workspace whose pane holds Port while this
//     one does not — the same repo open twice, both pinned to one port. A
//     held name routes nowhere (503) and is never Listening: serving the
//     other workspace's app under this name would be worse than an error.
type Hostname struct {
	Name      string `json:"name"`
	Port      int    `json:"port"`
	URL       string `json:"url,omitempty"`
	Listening bool   `json:"listening,omitempty"`
	LivePort  int    `json:"livePort,omitempty"`
	HeldBy    string `json:"heldBy,omitempty"`
}

// Listener is one port a workspace's pane process is listening on right now
// (runtime-only, from the daemon's socket scan). The Hostnames sheet lists
// these so a mapping can be made from what is actually running.
type Listener struct {
	Port    int    `json:"port"`
	Process string `json:"process"`
	PaneID  string `json:"paneId"`
}

// devPanePrefix starts the pane id a repo's dev server unit carries in
// CCMUX_PANE_ID. It is no pane: the listener scan finds the unit's ports
// by it and files them under the repo.
const devPanePrefix = "dev-"

// DevServerPane is the pane id of a repo's dev server unit.
func DevServerPane(wsID string) string { return devPanePrefix + wsID }

// DevServerWorkspace is the repo a dev server's pane id names; false for
// any other pane id.
func DevServerWorkspace(paneID string) (string, bool) {
	id, ok := strings.CutPrefix(paneID, devPanePrefix)
	return id, ok && id != ""
}

// RoutePort is where the name resolves: 0 (nowhere) when another workspace
// holds the port, LivePort when the server moved, else Port.
func (h Hostname) RoutePort() int {
	if h.HeldBy != "" {
		return 0
	}
	if h.LivePort != 0 {
		return h.LivePort
	}
	return h.Port
}

// legacyAllocBase..legacyAllocMax is the range the daemon allocated hostname
// ports from before listener discovery. A persisted row inside it with a
// targetPort is one of those allocations and loads as its target — the port
// the app binds itself.
const legacyAllocBase, legacyAllocMax = 21000, 21999

// IsLegacyAllocatedPort reports whether port is one the daemon allocated
// itself under the old model. Nothing binds such a port any more, so a row
// still pointing at one is dead until the user maps the app's real port.
func IsLegacyAllocatedPort(port int) bool { return port >= legacyAllocBase && port <= legacyAllocMax }

// MarshalHostnames serializes mappings for the registry, keeping only the
// persisted fields ("" for none — the column default). UnmarshalHostnames is
// its inverse; malformed blobs load as no mappings rather than failing the
// whole registry.
func MarshalHostnames(hs []Hostname) string {
	if len(hs) == 0 {
		return ""
	}
	type persisted struct {
		Name string `json:"name"`
		Port int    `json:"port"`
	}
	out := make([]persisted, len(hs))
	for i, h := range hs {
		out[i] = persisted{Name: h.Name, Port: h.Port}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(b)
}

// UnmarshalHostnames parses a registry blob written by MarshalHostnames,
// migrating rows from the allocation era (see legacyAllocBase).
func UnmarshalHostnames(raw string) []Hostname {
	if raw == "" {
		return nil
	}
	var rows []struct {
		Name       string `json:"name"`
		Port       int    `json:"port"`
		TargetPort int    `json:"targetPort"`
	}
	if json.Unmarshal([]byte(raw), &rows) != nil {
		return nil
	}
	hs := make([]Hostname, len(rows))
	for i, r := range rows {
		port := r.Port
		if IsLegacyAllocatedPort(port) && r.TargetPort > 0 {
			port = r.TargetPort
		}
		hs[i] = Hostname{Name: r.Name, Port: port}
	}
	return hs
}

// WorkspaceDriver is the last person who typed in a workspace and when. It is
// what notification routing keys on, so it outlives the lens they typed from:
// closing a laptop must not hand a repo's alerts to whoever else has its window
// open. Persisted so a daemon restart does not forget either.
type WorkspaceDriver struct {
	Login string
	At    int64 // unix millis: their latest keystroke while live; after a restart, the one that started their tenure
}

// PushSubscription is a stored notification target, keyed by tailnet login and
// kept transport-generic ({transport, address, prefs}) so web push today and
// APNs/Telegram later share one table. For transport "webpush", Address is the
// browser's PushSubscription.toJSON() ({endpoint, keys:{p256dh, auth}}).
type PushSubscription struct {
	ID        string `json:"id"`        // stable: sha256(endpoint), so re-subscribe replaces
	Login     string `json:"login"`     // tailnet login (email) or self-declared user
	Transport string `json:"transport"` // "webpush" | "apns" | "telegram"
	Address   string `json:"address"`   // transport-specific JSON (see above)
	Prefs     string `json:"prefs,omitempty"`
	CreatedAt int64  `json:"createdAt"`
}

// PeerEvent is one entry in the peers bus event log: a chat message between
// Claude Code peers, or a permission verdict routed to a worker whose tool
// dialog a delegator answered remotely. Events are addressed to exactly one
// peer and delivered in seq order; a per-peer cursor (highest cumulatively
// acked seq) makes replay-on-subscribe lossless and duplicate-free.
type PeerEvent struct {
	Seq         int64  `json:"seq"`
	Kind        string `json:"kind"` // "message" | "permission_verdict" | "question_answer"
	FromID      string `json:"from_id"`
	FromName    string `json:"from_name"`
	FromSummary string `json:"from_summary"`
	FromCWD     string `json:"from_cwd"`
	ToID        string `json:"to_id"`
	ToName      string `json:"to_name"`
	// Group is the SENDER's group snapshotted at send time, so group history
	// (the read-only viewer) survives peers that have since left.
	Group string `json:"group"`
	// Text is the raw message text. For verdicts and answers it holds the
	// raw reply ("yes abcde", "answer abcde take the second"): the wire and
	// the pane reply re-parse the answer from it, so an answer needs no
	// column of its own. The structured fields below are what the worker's
	// client consumes.
	Text      string `json:"text"`
	RequestID string `json:"request_id,omitempty"` // verdicts and answers
	Behavior  string `json:"behavior,omitempty"`   // verdicts only: "allow" | "deny"
	SentAt    int64  `json:"sent_at"`              // unix millis
	// Quiet marks a notice sent with send_message quiet=true: stored and shown
	// to the lenses, never pushed, and handed to the addressee only inside
	// its next delivery, start or check_messages.
	Quiet bool `json:"quiet,omitempty"`
	// MsgID is a fixed id the sender made for this one message (a task's
	// send-back, named after its merge job and part), "" for none. A second
	// event with the same id is never stored, so a sender that is cut off
	// and says it again says it once. It stays in the daemon: a client
	// tells events apart by Seq.
	MsgID string `json:"-"`
}

// PeerEventMessage, PeerEventVerdict and PeerEventAnswer are the PeerEvent
// kinds: chat, a delegator's yes/no on a relayed permission card, and a
// delegator's text for a relayed question card.
const (
	PeerEventMessage = "message"
	PeerEventVerdict = "permission_verdict"
	PeerEventAnswer  = "question_answer"
)

// RuntimeRunner is the Runtime of a pane with no tmux window behind it: a
// session runner (internal/runner), a Claude session on the Agent SDK in its
// own systemd service. "" is a tmux pane, which is every other pane.
const RuntimeRunner = "runner"

// Pane is one terminal (a tmux window with a single pane), or, with Runtime
// "runner", a runner session's place in its repo's workspace.
type Pane struct {
	ID          string `json:"id"` // stable uuid → tmux @ccmux_pane_id
	WorkspaceID string `json:"workspaceId"`
	// Runtime says what runs behind the pane: "" a tmux window, RuntimeRunner
	// a session runner, whose session row SessionID names. A runner pane keeps
	// everything keyed on a pane id working for the session (its bus peer and
	// token, its window group, its attention and alerts, its LLM route) and
	// is held beside the workspace's Panes, never in them: that list is what
	// tmux bookkeeping and the terminal lens walk (manager/runnerpanes.go).
	Runtime        string `json:"runtime,omitempty"`
	SessionID      string `json:"sessionId,omitempty"`
	TmuxWindow     string `json:"tmuxWindow,omitempty"` // @N, runtime-only
	TmuxPane       string `json:"tmuxPane,omitempty"`   // %N, runtime-only
	Title          string `json:"title"`
	CWD            string `json:"cwd"`
	StartupCommand string `json:"startupCommand,omitempty"`
	// Harness names the way of working this pane was started with ("claude",
	// "pi", …; "" = plain shell). Recorded at spawn — the durable answer to the
	// question startupProgram() used to guess from command text — and what a
	// revive or restart uses to bring the right thing back.
	Harness string `json:"harness,omitempty"`
	// Agent names the base agent this pane is an instance of ("" = not an
	// agent pane), and AgentVersion the base version it last started with,
	// so a lens can show drift against the current base (internal/agent).
	Agent        string `json:"agent,omitempty"`
	AgentVersion string `json:"agentVersion,omitempty"`
	CreatedBy    string `json:"createdBy"`
	CreatedAt    int64  `json:"createdAt"`
	// Position is the pane's place in the workspace's tab order, shared by
	// every lens: a lens drags a tab, the daemon renumbers, the others follow.
	// Panes are served sorted by it (creation time breaks ties, which is also
	// what every pane made before the column existed sorts by).
	Position  int       `json:"position"`
	Status    Status    `json:"status"`
	Attention Attention `json:"attention"`
	// AttentionReason and AttentionSince describe the claim Attention makes
	// (see NextClaimSince): why, and since when in unix milliseconds. Both
	// empty when the pane claims nothing.
	AttentionReason AttentionReason `json:"attentionReason,omitempty"`
	AttentionSince  int64           `json:"attentionSince,omitempty"`
	// Dormant marks a pane that has hosted a Claude session and is now sitting at
	// a bare shell. The pane is perfectly alive — that is exactly why this is
	// needed: nothing else distinguishes it from a working session, so a dead
	// teammate looks like a live one until you click into it.
	Dormant bool `json:"dormant,omitempty"`
	// HostedClaude records that a Claude session has run in this pane at some
	// point. Set by the session hooks and never cleared while the pane lives, so
	// it holds for a Claude the user launched by hand — the hook environment
	// comes from the PANE, not from the command line, which is what the old
	// startup-command guess could never see.
	HostedClaude bool `json:"hostedClaude,omitempty"`
	// AtShell reports that the pane's foreground is a bare shell right now —
	// the observation the harness pickers key on: only a pane at a shell can
	// have a harness started IN it. Derived from RawCommand alongside Dormant;
	// runtime-observed, serialized for the lenses, never persisted.
	AtShell bool `json:"atShell,omitempty"`
	// ClaudeUpdate says the pane's Claude runs an older version than the one
	// installed: "pending" while ccmux will restart it after an hour idle,
	// "manual" when ccmux cannot (a restart that failed, or a session whose
	// transcript it cannot find to resume) and the human must. Recomputed
	// every minute (manager/autorestart.go), serialized for the lenses, never
	// persisted.
	ClaudeUpdate string `json:"claudeUpdate,omitempty"`
	// RawTitle/RawCommand are the tmux runtime signals (#{pane_title},
	// #{pane_current_command}) that Title is derived from. Runtime-only.
	RawTitle   string `json:"-"`
	RawCommand string `json:"-"`
	// Cols/Rows are the pane's current tmux size; the daemon owns it via
	// resize-window. Lenses use it to detect when another lens drove the shared
	// pane to a different width — e.g. a phone showing a "take over" control.
	// Persisted, so a restart or revive restores the size the pane was last
	// drawn at instead of re-creating it at the 80x24 default. 0 = never sized.
	Cols int `json:"cols,omitempty"`
	Rows int `json:"rows,omitempty"`
	// Host mirrors Workspace.Host for panes that surface in flat, cross-workspace
	// lists (peers, events, attach routing). Stamped by the hub; "" on a host
	// daemon. Runtime-only. See daemon/docs/multihost-plan.md.
	Host string `json:"host,omitempty"`
}
