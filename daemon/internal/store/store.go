// Package store is ccmuxd's durable registry: the record that lets a workspace
// survive a daemon restart or a tmux-server death and be revived. tmux is the
// live session store; this is the resurrection recipe.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/model"
	_ "modernc.org/sqlite" // pure-Go driver, registered as "sqlite"
)

// Store persists workspaces and their panes.
type Store interface {
	SaveWorkspace(*model.Workspace) error
	SavePane(*model.Pane) error
	// Runner sessions' panes (sessions.go): the rows a daemon start rebuilds
	// them from, every pane id one ever had, and a pane's attention.
	RunnerSessions() ([]RunnerSession, error)
	RunnerPaneIDs() ([]string, error)
	SaveRunnerAttention(paneID, attention, reason string, since int64) error
	UpdatePaneSize(paneID string, cols, rows int) error
	// An agent pane's lifecycle reading (paneactivity.go): written on its
	// own, read once at start so a restart keeps every idle clock.
	UpdatePaneActivity(paneID, state string, since int64) error
	PaneActivities() (map[string]PaneActivity, error)
	// A task worker's last hook signal (tasksignal.go): written on its own,
	// read once at start so a restart keeps what each worker last said.
	UpdateTaskSignal(paneID string, sig TaskSignal) error
	TaskSignals() (map[string]TaskSignal, error)
	// A task's builder is a runner session (builders.go): its signal is
	// kept on its session's row, and the builders in a worktree are read
	// from the rows, with or without a pane.
	UpdateRunnerTaskSignal(paneID string, sig TaskSignal) error
	RunnerTaskSignals() (map[string]TaskSignal, error)
	BuildersIn(worktree string) ([]RunnerSession, error)
	UpdatePanePositions(wsID string, orderedIDs []string) error
	DeleteWorkspace(id string) error
	DeletePane(id string) error
	SetWorkspaceStatus(id string, status model.Status) error
	SetWorkspaceGroup(id, group string) error
	SetWorkspaceHostnames(id, hostnamesJSON string) error
	SetWorkspaceDevCommand(id, cmd string) error
	Load() ([]*model.Workspace, error)

	// Per-user views: which window a given login keeps a workspace in. The
	// daemon a lens talks to (the hub in a federation, a lone daemon otherwise)
	// is the view authority; rows may reference remote workspace ids the local
	// manager has never heard of. RETIRED by the shared-windows model (v2) —
	// kept as the one-shot migration source. See docs/multitenant-plan.md.
	SetView(login, wsID, window string) error
	AllViews() (map[string]map[string]string, error)
	DeleteWorkspaceViews(wsID string) error
	// The one-time legacy-group import per workspace: without the marker,
	// "no membership" is indistinguishable from "deliberately removed", and
	// the import would resurrect a cleared arrangement.
	MarkViewImported(wsID string) error
	ViewImports() (map[string]bool, error)

	// Shared windows (v2): ONE arrangement for everyone — window entities,
	// membership (a workspace lives in at most one window), and per-login
	// open flags. See docs/multitenant-plan.md ("v2: shared windows").
	CreateWindow(id, name string) error
	RenameWindow(id, name string) error
	DeleteWindow(id string) error
	// WindowHasTasks: the task queue still holds a task of that window
	// (tasks.go), so tidying must not delete it.
	WindowHasTasks(windowID string) (bool, error)
	// WindowHasKeys: the window has keys of its own (keys.go).
	WindowHasKeys(windowID string) (bool, error)
	AllWindows() (map[string]string, error) // id → name
	SetWindowMember(wsID, windowID string) error
	RemoveWindowMember(wsID string) error
	WindowMembers() (map[string]string, error) // ws_id → window id
	SetWindowOpen(f WindowOpenFlag, open bool) error
	SetWorkspaceDriver(wsID string, d model.WorkspaceDriver) error
	DeleteWorkspaceDriver(wsID string) error
	WorkspaceDrivers() (map[string]model.WorkspaceDriver, error)
	ClearStaleWindowOpens(login, device string, keep []string) error
	DeviceWindowOpens(login, device string, staleBefore int64) (map[string]bool, error)
	WindowOpens(staleBefore int64) (map[string]map[string]bool, error) // window id → logins
	// The last size a Mac had each shared window at. Reports whether the
	// window exists: a size for an unknown id lands nowhere.
	SetWindowSize(id string, size WindowSize) (bool, error)
	WindowSizes() (map[string]WindowSize, error) // window id → size
	// How many queued tasks a window builds at once, for the windows that
	// have their own number (0 holds the queue). Reports whether the window
	// exists, like SetWindowSize.
	SetWindowSlots(id string, slots int) (bool, error)
	WindowSlots() (map[string]int, error) // window id → slots
	// Which window's queued tasks the runner serves first, for the windows
	// that have a priority (1 first); 0 clears it. Reports whether the
	// window exists, like SetWindowSize.
	SetWindowPriority(id string, priority int) (bool, error)
	WindowPriorities() (map[string]int, error) // window id → priority
	// Each person's own thread-page sidebar (sidebarprefs.go): a group
	// folded or not, and the order of the groups. Both report whether the
	// window exists, like SetWindowSize; the order skips unknown ids.
	SetSidebarCollapsed(login, windowID string, collapsed bool) (bool, error)
	SetSidebarOrder(login string, windowIDs []string) error
	SidebarPrefs(login string) ([]SidebarPref, error)
	// Wake marks: the sessions awake when their window was last closed
	// (windowwake.go).
	SetWakeMarks(members, awake []string) error
	WakeMarks(ids []string) ([]string, error)
	ClearWakeMark(wsID string) error

	// Push notification subscriptions (transport-generic, keyed by login).
	SavePushSubscription(*model.PushSubscription) error
	ListPushSubscriptions() ([]*model.PushSubscription, error)
	DeletePushSubscription(id string) error

	// Small daemon-wide key/value settings (e.g. the default startup command).
	GetSetting(key string) (string, error)
	SetSetting(key, value string) error

	// Peers bus event log + per-peer delivery cursors (see model.PeerEvent).
	AppendPeerEvent(*model.PeerEvent) (int64, error)
	PeerEventsAfter(toID string, afterSeq int64) ([]*model.PeerEvent, error)
	PeerCursor(peerID string) (int64, error)
	AdvancePeerCursor(peerID string, seq int64) error
	RecentPeerSenders(toID string, sinceMillis int64) ([]string, error)
	PeerGroupMessages(group string, sinceMillis int64, limit int) ([]*model.PeerEvent, error)
	PrunePeerEvents(beforeMillis int64) (int64, error)

	// A workspace's shared scratchpad (scratchpad.go).
	Scratchpad(wsID string) (*model.Scratchpad, error)
	SaveScratchpad(wsID string, pad *model.Scratchpad) error
	DeleteScratchpad(wsID string) error

	io.Closer
}

// SQLite is a modernc.org/sqlite-backed Store (no cgo; cross-compiles to the
// future Linux host).
type SQLite struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS workspaces (
  id TEXT PRIMARY KEY, name TEXT, repo_path TEXT, created_by TEXT,
  created_at INTEGER, tmux_session TEXT, status TEXT,
  layout_json TEXT, layout_version INTEGER, ws_group TEXT DEFAULT '',
  hostnames_json TEXT DEFAULT '', dev_command TEXT DEFAULT '', agent TEXT DEFAULT ''
);
CREATE TABLE IF NOT EXISTS panes (
  id TEXT PRIMARY KEY, workspace_id TEXT, title TEXT, cwd TEXT,
  startup_command TEXT, created_by TEXT, created_at INTEGER,
  status TEXT, attention TEXT, is_dev INTEGER DEFAULT 0,
  dormant INTEGER DEFAULT 0, hosted_claude INTEGER DEFAULT 0,
  cols INTEGER DEFAULT 0, rows INTEGER DEFAULT 0, harness TEXT DEFAULT '',
  agent TEXT DEFAULT '', agent_version TEXT DEFAULT '', position INTEGER DEFAULT 0,
  attention_reason TEXT DEFAULT '', attention_since INTEGER DEFAULT 0,
  agent_state TEXT DEFAULT '', agent_state_since INTEGER DEFAULT 0
);
CREATE INDEX IF NOT EXISTS panes_by_ws ON panes(workspace_id);
CREATE TABLE IF NOT EXISTS push_subscriptions (
  id TEXT PRIMARY KEY, login TEXT, transport TEXT,
  address TEXT, prefs TEXT, created_at INTEGER
);
CREATE INDEX IF NOT EXISTS push_by_login ON push_subscriptions(login);
CREATE TABLE IF NOT EXISTS workspace_drivers (
  ws_id TEXT PRIMARY KEY, login TEXT, at INTEGER
);
CREATE TABLE IF NOT EXISTS peer_events (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  kind TEXT, from_id TEXT, from_name TEXT, from_summary TEXT, from_cwd TEXT,
  to_id TEXT, to_name TEXT, grp TEXT, text TEXT,
  request_id TEXT DEFAULT '', behavior TEXT DEFAULT '', sent_at INTEGER
);
CREATE INDEX IF NOT EXISTS peer_events_by_to ON peer_events(to_id, seq);
CREATE INDEX IF NOT EXISTS peer_events_by_grp ON peer_events(grp, seq);
CREATE TABLE IF NOT EXISTS peer_cursors (
  peer_id TEXT PRIMARY KEY, acked_seq INTEGER,
  pane_id TEXT DEFAULT '', updated_at INTEGER DEFAULT 0
);
CREATE TABLE IF NOT EXISTS pane_sessions (
  pane_id TEXT PRIMARY KEY, live_ids TEXT, last_activity INTEGER
);
-- Outstanding tool-approval relays. Held here rather than only in memory because
-- a dialog can sit open for hours: a daemon restart used to orphan every one of
-- them, and the delegator's "yes <id>" then stopped matching and arrived as
-- ordinary chat while the worker sat waiting.
CREATE TABLE IF NOT EXISTS peer_perm_requests (
  request_id TEXT PRIMARY KEY, worker_id TEXT, resolved INTEGER DEFAULT 0,
  created_at INTEGER
);
-- Cross-group reply licences. Same reason: a restart used to revoke the return
-- path mid-conversation, so a teammate reached into from another project got
-- "cannot send messages across projects" when it tried to answer.
CREATE TABLE IF NOT EXISTS peer_reply_grants (
  replier TEXT, sender TEXT, expires_at INTEGER,
  PRIMARY KEY (replier, sender)
);
-- Delegation tasks. Durable for the same reason as the relay tables: a
-- delegation routinely outlives the sessions on both ends, and the transcripts
-- show what in-memory-only tracking costs — silent stalls, chase-up pings, and
-- full-context re-sends. status runs sent → acked → working → completed|failed;
-- to_id may be '' while a spawned worker is still coming up, backfilled on its
-- first update_task.
CREATE TABLE IF NOT EXISTS peer_tasks (
  task_id TEXT PRIMARY KEY, from_id TEXT, to_id TEXT, grp TEXT,
  text TEXT, status TEXT, status_message TEXT DEFAULT '', result TEXT DEFAULT '',
  created_at INTEGER, updated_at INTEGER
);
CREATE INDEX IF NOT EXISTS peer_tasks_by_from ON peer_tasks(from_id, updated_at);
CREATE INDEX IF NOT EXISTS peer_tasks_by_to ON peer_tasks(to_id, updated_at);
CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY, value TEXT
);
CREATE TABLE IF NOT EXISTS views (
  login TEXT, ws_id TEXT, window TEXT NOT NULL,
  updated_at INTEGER, PRIMARY KEY (login, ws_id)
);
CREATE TABLE IF NOT EXISTS view_imports (
  ws_id TEXT PRIMARY KEY
);
CREATE TABLE IF NOT EXISTS windows (
  id TEXT PRIMARY KEY, name TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS windows_by_name ON windows(lower(name));
CREATE TABLE IF NOT EXISTS window_sizes (
  window_id TEXT PRIMARY KEY, width INTEGER NOT NULL, height INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS window_slots (
  window_id TEXT PRIMARY KEY, slots INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS window_priority (
  window_id TEXT PRIMARY KEY, priority INTEGER NOT NULL
);
-- Each person's own thread-page sidebar (sidebarprefs.go): whether a
-- group is folded into its header, and where it sits. position is NULL for
-- a group the person never placed: it then keeps the default order.
CREATE TABLE IF NOT EXISTS sidebar_prefs (
  login TEXT NOT NULL, window_id TEXT NOT NULL, collapsed INTEGER NOT NULL DEFAULT 0,
  position INTEGER, PRIMARY KEY (login, window_id)
);
CREATE TABLE IF NOT EXISTS session_wake (
  ws_id TEXT PRIMARY KEY
);
CREATE TABLE IF NOT EXISTS window_members (
  ws_id TEXT PRIMARY KEY, window_id TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS window_open (
  login TEXT, window_id TEXT, device TEXT DEFAULT '', device_label TEXT DEFAULT '',
  last_seen INTEGER DEFAULT 0,
  PRIMARY KEY (login, window_id, device)
);
CREATE TABLE IF NOT EXISTS agent_schedules (
  id INTEGER PRIMARY KEY AUTOINCREMENT, window_id TEXT NOT NULL, agent TEXT NOT NULL,
  cron TEXT NOT NULL, prompt TEXT NOT NULL, paused INTEGER DEFAULT 0,
  created_by TEXT DEFAULT '', created_at INTEGER, last_run_at INTEGER DEFAULT 0, next_run_at INTEGER
);
CREATE INDEX IF NOT EXISTS agent_schedules_by_instance ON agent_schedules(window_id, agent);
CREATE TABLE IF NOT EXISTS repo_owns (
  repo_path TEXT PRIMARY KEY, auto TEXT DEFAULT '', auto_hash TEXT DEFAULT '',
  manual TEXT DEFAULT '', updated_at INTEGER DEFAULT 0
);
-- Pages: an agent's urgent push to its human, at most one per incident key
-- in a window (scope). The row is the "already paged" answer.
CREATE TABLE IF NOT EXISTS agent_pages (
  scope TEXT, incident TEXT, paged_at INTEGER, by_name TEXT DEFAULT '',
  PRIMARY KEY (scope, incident)
);
-- The task queue (internal/taskq): a task is one feature, built by one part
-- per repo, each part a Claude in its own worktree of that repo. position
-- orders the queue. "Starts after" is after_ids (added by
-- migrateTaskAfterIDs): the tasks that must be merged first, as "58,71".
-- after_id held the one task that could be named before that, and is no
-- longer read. window_id (added by migrateTaskWindow) is the ccmux window
-- whose queue it is.
CREATE TABLE IF NOT EXISTS tasks (
  id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL, status TEXT NOT NULL,
  after_id INTEGER DEFAULT 0, position INTEGER DEFAULT 0,
  note TEXT DEFAULT '', filed_by TEXT DEFAULT '',
  created_at INTEGER, updated_at INTEGER,
  started_at INTEGER DEFAULT 0, finished_at INTEGER DEFAULT 0
);
-- One part of a task: the repo it is built in, its own plan, and the
-- runner's record of where it runs (branch, worktree, pane).
CREATE TABLE IF NOT EXISTS task_parts (
  id INTEGER PRIMARY KEY AUTOINCREMENT, task_id INTEGER NOT NULL,
  repo_path TEXT NOT NULL, plan TEXT NOT NULL, status TEXT NOT NULL,
  note TEXT DEFAULT '', filed_by TEXT DEFAULT '',
  branch TEXT DEFAULT '', worktree TEXT DEFAULT '', pane_id TEXT DEFAULT '',
  created_at INTEGER, updated_at INTEGER,
  started_at INTEGER DEFAULT 0, finished_at INTEGER DEFAULT 0,
  UNIQUE (task_id, repo_path)
);
-- A workspace's scratchpad: free text shared by everyone who opens it. Kept
-- on the daemon lenses talk to (the hub), whichever host runs the workspace.
CREATE TABLE IF NOT EXISTS scratchpads (
  ws_id TEXT PRIMARY KEY, content TEXT NOT NULL DEFAULT '',
  updated_at INTEGER DEFAULT 0, updated_by TEXT DEFAULT ''
);`

// Open opens (creating if needed) the registry at path.
func Open(path string) (*SQLite, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema + sessionsSchema + threadsSchema + capChoicesSchema + todosSchema + jobsSchema + taskNoticesSchema + keysSchema + keyAsksSchema + passkeysSchema + loginsSchema + loginAsksSchema + repoSandboxSchema + tunnelsSchema + publicSharesSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	// Migration for pre-group registries: ADD COLUMN fails with "duplicate
	// column" once applied, so the error is deliberately ignored. DEFAULT ''
	// keeps existing rows scannable into a plain string.
	_, _ = db.Exec(`ALTER TABLE workspaces ADD COLUMN ws_group TEXT DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE workspaces ADD COLUMN hostnames_json TEXT DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE workspaces ADD COLUMN dev_command TEXT DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE panes ADD COLUMN is_dev INTEGER DEFAULT 0`)
	_, _ = db.Exec(`ALTER TABLE panes ADD COLUMN dormant INTEGER DEFAULT 0`)
	// hosted_claude is owned by the session hooks from here on, but existing
	// panes have never seen one. Seed them ONCE from the old startup-command
	// guess — inside the ADD COLUMN success branch so it runs on migration only —
	// so no pane silently loses its history the day this ships.
	if _, err := db.Exec(`ALTER TABLE panes ADD COLUMN hosted_claude INTEGER DEFAULT 0`); err == nil {
		_, _ = db.Exec(`UPDATE panes SET hosted_claude=1 WHERE startup_command LIKE 'claude%'`)
	}
	// A pane's size used to be runtime-only, so a daemon restart forgot it and a
	// revive re-created every pane at 80x24 — the inner program then drew its
	// output at a width the pane no longer had. 0 means "never sized", which the
	// manager reads as "fall back to the default".
	//
	// Unlike the migrations above, only the expected error is swallowed. Every
	// other one (locked database, read-only file, disk full) leaves the column
	// missing, and the widened SELECT below then fails Load with "no such column:
	// cols" — sending whoever debugs it after a missing column rather than the
	// locked database that caused it.
	// position (tab order) joins the same strict loop for the same reason: the
	// widened SELECT needs it. Existing rows get 0 and keep sorting by
	// created_at, so nothing moves the day it lands.
	for _, col := range []string{"cols", "rows", "position"} {
		if _, err := db.Exec(`ALTER TABLE panes ADD COLUMN ` + col + ` INTEGER DEFAULT 0`); err != nil &&
			!strings.Contains(err.Error(), "duplicate column name") {
			db.Close()
			return nil, fmt.Errorf("migrate panes.%s: %w", col, err)
		}
	}
	// harness records what a pane was started to run — the durable version of
	// the old startup-command text guess. Strict like cols/rows (the widened
	// SELECT needs it), and seeded ONCE inside the success branch: panes that
	// have hosted a Claude session were claude panes.
	if _, err := db.Exec(`ALTER TABLE panes ADD COLUMN harness TEXT DEFAULT ''`); err == nil {
		_, _ = db.Exec(`UPDATE panes SET harness='claude' WHERE hosted_claude=1`)
	} else if !strings.Contains(err.Error(), "duplicate column name") {
		db.Close()
		return nil, fmt.Errorf("migrate panes.harness: %w", err)
	}
	if err := erroringMigrations(db); err != nil {
		db.Close()
		return nil, err
	}
	// Pre-mailbox registries have cursors with no record of what they hang off,
	// so nothing could ever garbage-collect them. The columns default empty;
	// every registration backfills its own row (see TouchPeerMailbox).
	_, _ = db.Exec(`ALTER TABLE peer_cursors ADD COLUMN pane_id TEXT DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE peer_cursors ADD COLUMN updated_at INTEGER DEFAULT 0`)
	// A relayed ask is a permission dialog or a question card, answered in
	// different verbs; rows from before question cards existed were all
	// permission dialogs.
	_, _ = db.Exec(`ALTER TABLE peer_perm_requests ADD COLUMN kind TEXT DEFAULT 'permission'`)
	// A quiet notice (send_message quiet=true) waits in the log without being
	// pushed: 1 while it waits, 2 once it rode along with a later delivery.
	// Older rows were all ordinary messages.
	_, _ = db.Exec(`ALTER TABLE peer_events ADD COLUMN quiet INTEGER DEFAULT 0`)
	// Which device a key was copied or shown on (keys.go).
	_, _ = db.Exec(`ALTER TABLE key_uses ADD COLUMN device TEXT NOT NULL DEFAULT ''`)
	// The registry holds peer message history and workspace state; SQLite creates
	// it with the process umask (typically 0644), but the config dir is 0700 and
	// the peers secret/info files are 0600 (see internal/peers/token.go) — keep the
	// DB owner-only too. WAL sidecars inherit the loose mode, so tighten them
	// best-effort (they exist only after the first write in WAL mode).
	_ = os.Chmod(path, 0o600)
	_ = os.Chmod(path+"-wal", 0o600)
	_ = os.Chmod(path+"-shm", 0o600)
	return &SQLite{db: db}, nil
}

// erroringMigrations groups the migrations that RETURN an error, as against the
// best-effort `_, _ = db.Exec` ADD COLUMNs above. Several ALTERs above are
// strict too and abort Open on their own; the difference here is only that
// these report through a return value, so Open gets one error path for both
// rather than one apiece.
func erroringMigrations(db *sql.DB) error {
	for _, migrate := range []func(*sql.DB) error{
		migrateAgentColumns, migrateAttentionClaim, migratePaneActivity, migrateTaskSignal,
		migrateTaskWindow, migrateTaskAutoFixes, migrateTaskFixPart, migrateTaskAfterIDs,
		migrateTaskLook, migratePartRun, migrateForYou, migrateWindowOpenDevices, migrateSessionPanes,
		migrateInboxAttachments, migrateSessionThreads, migrateSessionMembers, migrateSessionLoadout,
		migratePeerMsgID, migrateBuilders, migrateAgentSessions, migrateAdvisor, migrateLeftConversations, migrateThreadKind, migrateStuck,
		migrateTodoPlanning, migratePlanners, migrateSessionSDK, migrateSessionLLMAccount, migratePartSDK, migrateTaskFilerPane, migratePartFilerSDK, migrateKeyAsk,
	} {
		if err := migrate(db); err != nil {
			return err
		}
	}
	return nil
}

// migrateAttentionClaim adds why and since when to a pane's attention, the
// attention board's order. Strict like cols/rows: the widened SELECT needs
// both. An existing needs_input row reads as a claim with no reason and no
// start, which the board shows as blocked; the next hook restamps it.
func migrateAttentionClaim(db *sql.DB) error {
	for _, col := range []string{"attention_reason TEXT DEFAULT ''", "attention_since INTEGER DEFAULT 0"} {
		_, err := db.Exec(`ALTER TABLE panes ADD COLUMN ` + col)
		if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			return fmt.Errorf("migrate panes.%s: %w", strings.Fields(col)[0], err)
		}
	}
	return nil
}

// migrateWindowOpenDevices moves window_open from one row per (login, window)
// to one per (login, window, device).
//
// A rebuild, not an ALTER: the device belongs in the PRIMARY KEY and SQLite
// cannot add a column to one. Guarded on the column being absent so it runs
// once, and it is the only destructive-shaped migration in this file — hence
// the transaction, and hence copying every existing row rather than dropping
// them. Existing rows keep an empty device (nobody knows which lens set them)
// and are stamped to expire within a day — see the inline comment on the
// INSERT for why a full TTL was wrong.
func migrateWindowOpenDevices(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("migrate window_open: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// The guard runs INSIDE the transaction. Read outside it, two daemons
	// opening the same file both see no device column, and the second rebuilds
	// the table the first just migrated — collapsing every real device id back
	// to ''. The port bind that acts as the single-instance lock happens ~150
	// lines later in main, so nothing else serialises this.
	//
	// This narrows that window rather than closing it: db.Begin() with no
	// _txlock in the DSN is a DEFERRED transaction, which takes no write lock
	// until its first write, so the COUNT and the CREATE are not literally one
	// step. What saves it is that the loser cannot upgrade a stale WAL read
	// snapshot — it fails SQLITE_BUSY_SNAPSHOT, which busy_timeout does not
	// retry, so it errors out instead of clobbering. TestWindowOpen_Concurrent
	// OpensDoNotClobber measures that rather than assuming it.
	//
	// COUNT rather than scanning PRAGMA rows: a row-iteration error read as
	// "column absent" would fall straight into the destructive rebuild, and
	// Scan-based loops report that only via rows.Err(), which is easy to omit.
	var have int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM pragma_table_info('window_open') WHERE name='device'`).Scan(&have); err != nil {
		return fmt.Errorf("inspect window_open: %w", err)
	}
	if have > 0 {
		return nil
	}

	// Pre-upgrade rows are copied, not dropped, so nobody's windows change on
	// upgrade. They carry device='' because nothing knows which lens set them,
	// and they are stamped to expire within a day rather than a full TTL: no
	// lens can name them, so until they age out (or a device-less close from
	// an old lens clears them) they keep `last` from ever coming back true,
	// which is archive-on-last-close silently switched off.
	expiring := time.Now().Add(-OpenFlagTTL + 24*time.Hour).UnixMilli()
	stmts := []string{
		`CREATE TABLE window_open_v2 (
  login TEXT, window_id TEXT, device TEXT DEFAULT '', device_label TEXT DEFAULT '',
  last_seen INTEGER DEFAULT 0,
  PRIMARY KEY (login, window_id, device)
)`,
		`INSERT INTO window_open_v2 (login, window_id, device, device_label, last_seen)
  SELECT login, window_id, '', 'before upgrade', ` + strconv.FormatInt(expiring, 10) + ` FROM window_open`,
		`DROP TABLE window_open`,
		`ALTER TABLE window_open_v2 RENAME TO window_open`,
	}
	for _, q := range stmts {
		if _, err := tx.Exec(q); err != nil {
			return fmt.Errorf("migrate window_open: %w", err)
		}
	}
	return tx.Commit()
}

// migrateAgentColumns adds panes.agent / panes.agent_version (a pane that is
// an instance of a base agent, and the base version it last started with)
// and workspaces.agent (a session that IS an agent instance, internal/agent).
// Strict like harness — the widened SELECTs need them — and idempotent on a
// registry that already has them.
func migrateAgentColumns(db *sql.DB) error {
	for _, tc := range []struct{ table, col string }{{"panes", "agent"}, {"panes", "agent_version"}, {"workspaces", "agent"}} {
		_, err := db.Exec(`ALTER TABLE ` + tc.table + ` ADD COLUMN ` + tc.col + ` TEXT DEFAULT ''`)
		if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			return fmt.Errorf("migrate %s.%s: %w", tc.table, tc.col, err)
		}
	}
	// An agent pane inside an ordinary project session is the pre-0.1.48
	// model (the agent lived in one repo). It has no agent session to be
	// woken through now, so it becomes a plain pane: the lifecycle stops
	// trying to wake it and the bus treats it as any other. Its folder in
	// the repo stays on disk. Idempotent: agent sessions keep their pane.
	res, err := db.Exec(`UPDATE panes SET agent='', agent_version='' WHERE agent != ''
		AND workspace_id IN (SELECT id FROM workspaces WHERE agent = '')`)
	if err != nil {
		return fmt.Errorf("migrate legacy agent panes: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("store: %d agent pane(s) from the per-repo model became plain panes; add the agent to its window to get it back", n)
	}
	return nil
}

func (s *SQLite) SaveWorkspace(w *model.Workspace) error {
	_, err := s.db.Exec(`
INSERT INTO workspaces (id,name,repo_path,created_by,created_at,tmux_session,status,layout_json,layout_version,ws_group,hostnames_json,dev_command,agent)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET name=excluded.name, repo_path=excluded.repo_path,
  tmux_session=excluded.tmux_session, status=excluded.status,
  layout_json=excluded.layout_json, layout_version=excluded.layout_version,
  ws_group=excluded.ws_group, hostnames_json=excluded.hostnames_json,
  dev_command=excluded.dev_command, agent=excluded.agent`,
		w.ID, w.Name, w.RepoPath, w.CreatedBy, w.CreatedAt, w.TmuxSession, w.Status, w.LayoutJSON, w.LayoutVersion, w.Group, model.MarshalHostnames(w.Hostnames), w.DevCommand, w.Agent)
	return err
}

// SavePane upserts a pane. cols/rows are written on INSERT (a new pane's starting
// size) but deliberately NOT in the DO UPDATE set: callers build their `*p` copy
// under the lock and then write it after unrelated work, so a title or attention
// update carrying a stale size would put the old size back — and because memory
// stays correct, ResizePane's `changed` check is false from then on and nothing
// ever re-persists it. Size updates go through UpdatePaneSize instead, and
// position (tab order) through UpdatePanePositions, for the same reason.
func (s *SQLite) SavePane(p *model.Pane) error {
	_, err := s.db.Exec(`
INSERT INTO panes (id,workspace_id,title,cwd,startup_command,created_by,created_at,status,attention,dormant,hosted_claude,cols,rows,harness,agent,agent_version,position,attention_reason,attention_since)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET title=excluded.title, cwd=excluded.cwd,
  startup_command=excluded.startup_command, status=excluded.status, attention=excluded.attention,
  dormant=excluded.dormant, hosted_claude=excluded.hosted_claude,
  harness=excluded.harness, agent=excluded.agent, agent_version=excluded.agent_version,
  attention_reason=excluded.attention_reason, attention_since=excluded.attention_since`,
		p.ID, p.WorkspaceID, p.Title, p.CWD, p.StartupCommand, p.CreatedBy, p.CreatedAt, p.Status, p.Attention, p.Dormant, p.HostedClaude, p.Cols, p.Rows, p.Harness, p.Agent, p.AgentVersion, p.Position, p.AttentionReason, p.AttentionSince)
	return err
}

// UpdatePanePositions renumbers a workspace's panes to the given order in one
// transaction. It is position's only writer past the INSERT, for the same
// reason cols/rows have UpdatePaneSize: SavePane callers write a snapshot
// taken under the lock, and a reorder landing in between would be undone. Like UpdatePaneSize it is an UPDATE, never an upsert: a reorder
// racing a close must not resurrect the closed pane's row. Ids that have no
// row (closed mid-drag) are skipped, not errors — the order of what remains
// is still right.
func (s *SQLite) UpdatePanePositions(wsID string, orderedIDs []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for i, id := range orderedIDs {
		if _, err := tx.Exec(`UPDATE panes SET position=? WHERE id=? AND workspace_id=?`, i, id, wsID); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// UpdatePaneSize writes only the size, and only for a pane that still has a row.
// An UPDATE rather than an upsert on purpose: a resize can be in flight while the
// pane is closed, and an upsert would reinsert the row DeletePane just removed,
// leaving a phantom pane to be loaded on the next restart.
//
// Matching no row is reported as an error rather than passed off as success. Two
// different things land here — a pane closed mid-resize (expected) and a pane
// whose INSERT never happened (a bug) — and swallowing both means the second one
// persists nothing, ever, with no trace. The caller decides which it is.
func (s *SQLite) UpdatePaneSize(paneID string, cols, rows int) error {
	res, err := s.db.Exec(`UPDATE panes SET cols=?, rows=? WHERE id=?`, cols, rows, paneID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("pane %s has no registry row (closed, or its insert failed)", paneID)
	}
	return nil
}

func (s *SQLite) DeleteWorkspace(id string) error {
	if _, err := s.db.Exec(`DELETE FROM panes WHERE workspace_id=?`, id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM workspaces WHERE id=?`, id); err != nil {
		return err
	}
	return s.deleteChoicesOf(ChoiceWorkspace, id)
}

func (s *SQLite) DeletePane(id string) error {
	_, err := s.db.Exec(`DELETE FROM panes WHERE id=?`, id)
	return err
}

func (s *SQLite) SavePushSubscription(sub *model.PushSubscription) error {
	_, err := s.db.Exec(`
INSERT INTO push_subscriptions (id,login,transport,address,prefs,created_at)
VALUES (?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET login=excluded.login, transport=excluded.transport,
  address=excluded.address, prefs=excluded.prefs`,
		sub.ID, sub.Login, sub.Transport, sub.Address, sub.Prefs, sub.CreatedAt)
	return err
}

func (s *SQLite) ListPushSubscriptions() ([]*model.PushSubscription, error) {
	rows, err := s.db.Query(`SELECT id,login,transport,address,prefs,created_at FROM push_subscriptions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.PushSubscription
	for rows.Next() {
		sub := &model.PushSubscription{}
		if err := rows.Scan(&sub.ID, &sub.Login, &sub.Transport, &sub.Address, &sub.Prefs, &sub.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// SetWorkspaceDriver remembers who last typed in a workspace. One row per
// workspace: the previous driver is overwritten, not kept.
func (s *SQLite) SetWorkspaceDriver(wsID string, d model.WorkspaceDriver) error {
	_, err := s.db.Exec(`
INSERT INTO workspace_drivers (ws_id, login, at) VALUES (?,?,?)
ON CONFLICT(ws_id) DO UPDATE SET login=excluded.login, at=excluded.at`, wsID, d.Login, d.At)
	return err
}

// DeleteWorkspaceDriver forgets a workspace's driver: the workspace was
// removed, or an unidentified typist displaced them.
func (s *SQLite) DeleteWorkspaceDriver(wsID string) error {
	_, err := s.db.Exec(`DELETE FROM workspace_drivers WHERE ws_id=?`, wsID)
	return err
}

// WorkspaceDrivers returns every remembered driver, keyed by workspace id.
func (s *SQLite) WorkspaceDrivers() (map[string]model.WorkspaceDriver, error) {
	rows, err := s.db.Query(`SELECT ws_id, login, at FROM workspace_drivers`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]model.WorkspaceDriver{}
	for rows.Next() {
		var wsID string
		var d model.WorkspaceDriver
		if err := rows.Scan(&wsID, &d.Login, &d.At); err != nil {
			return nil, err
		}
		out[wsID] = d
	}
	return out, rows.Err()
}

func (s *SQLite) DeletePushSubscription(id string) error {
	_, err := s.db.Exec(`DELETE FROM push_subscriptions WHERE id=?`, id)
	return err
}

// GetSetting returns a stored setting ("" when unset).
func (s *SQLite) GetSetting(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetSetting stores (or replaces) a setting value.
func (s *SQLite) SetSetting(key, value string) error {
	_, err := s.db.Exec(`
INSERT INTO settings (key, value) VALUES (?,?)
ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// DeleteSetting removes a setting; one that is not there is not an error.
func (s *SQLite) DeleteSetting(key string) error {
	_, err := s.db.Exec(`DELETE FROM settings WHERE key=?`, key)
	return err
}

func (s *SQLite) SetWorkspaceStatus(id string, status model.Status) error {
	_, err := s.db.Exec(`UPDATE workspaces SET status=? WHERE id=?`, status, id)
	return err
}

func (s *SQLite) SetWorkspaceGroup(id, group string) error {
	_, err := s.db.Exec(`UPDATE workspaces SET ws_group=? WHERE id=?`, group, id)
	return err
}

// SetView upserts one login's window for a workspace; an empty window deletes
// the row (the login put the workspace away).
func (s *SQLite) SetView(login, wsID, window string) error {
	if window == "" {
		_, err := s.db.Exec(`DELETE FROM views WHERE login=? AND ws_id=?`, login, wsID)
		return err
	}
	_, err := s.db.Exec(`
INSERT INTO views (login, ws_id, window, updated_at) VALUES (?,?,?,?)
ON CONFLICT(login, ws_id) DO UPDATE SET window=excluded.window, updated_at=excluded.updated_at`,
		login, wsID, window, time.Now().UnixMilli())
	return err
}

// AllViews returns every view row, keyed workspace → login → window. One query:
// callers stamp whole workspace lists per request, so per-row lookups would be
// N queries on the list path.
func (s *SQLite) AllViews() (map[string]map[string]string, error) {
	rows, err := s.db.Query(`SELECT ws_id, login, window FROM views`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]string{}
	for rows.Next() {
		var ws, login, window string
		if err := rows.Scan(&ws, &login, &window); err != nil {
			return nil, err
		}
		if out[ws] == nil {
			out[ws] = map[string]string{}
		}
		out[ws][login] = window
	}
	return out, rows.Err()
}

// DeleteWorkspaceViews drops every login's row for a workspace (it was deleted),
// and its import marker with it — a future workspace can reuse nothing here.
func (s *SQLite) DeleteWorkspaceViews(wsID string) error {
	if _, err := s.db.Exec(`DELETE FROM view_imports WHERE ws_id=?`, wsID); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM views WHERE ws_id=?`, wsID)
	return err
}

// CreateWindow inserts a shared window entity.
func (s *SQLite) CreateWindow(id, name string) error {
	_, err := s.db.Exec(`INSERT INTO windows (id, name) VALUES (?,?)`, id, name)
	return err
}

// RenameWindow changes a window's display name; the id (what membership and
// open flags reference) survives.
func (s *SQLite) RenameWindow(id, name string) error {
	_, err := s.db.Exec(`UPDATE windows SET name=? WHERE id=?`, name, id)
	return err
}

// DeleteWindow removes a window entity plus its membership, open flags, size,
// task slots and priority, every person's sidebar place for it, and its
// skills and plugins choices.
func (s *SQLite) DeleteWindow(id string) error {
	if _, err := s.db.Exec(`DELETE FROM window_members WHERE window_id=?`, id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM window_open WHERE window_id=?`, id); err != nil {
		return err
	}
	// The window before its size and slots: a SetWindowSize or
	// SetWindowSlots landing in between then either finds no window, or
	// writes a row the later delete takes.
	if _, err := s.db.Exec(`DELETE FROM windows WHERE id=?`, id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM window_sizes WHERE window_id=?`, id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM window_slots WHERE window_id=?`, id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM window_priority WHERE window_id=?`, id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM sidebar_prefs WHERE window_id=?`, id); err != nil {
		return err
	}
	return s.deleteChoicesOf(ChoiceWindow, id)
}

// AllWindows returns every shared window, id → name.
func (s *SQLite) AllWindows() (map[string]string, error) {
	return s.twoColumnMap(`SELECT id, name FROM windows`)
}

// WindowSize is a shared window's size in points, as a Mac last had it. Only
// the size is shared: where a window sits depends on the screen it is on.
type WindowSize struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// SetWindowSize upserts a window's size, only while the window exists. The
// check and the write are one statement, and DeleteWindow removes the window
// before its size, so a size racing a delete cannot leave a row behind.
func (s *SQLite) SetWindowSize(id string, size WindowSize) (bool, error) {
	res, err := s.db.Exec(`
INSERT INTO window_sizes (window_id, width, height)
SELECT ?, ?, ? WHERE EXISTS (SELECT 1 FROM windows WHERE id=?)
ON CONFLICT(window_id) DO UPDATE SET width=excluded.width, height=excluded.height`,
		id, size.Width, size.Height, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WindowSizes returns every stored window size, id → size.
func (s *SQLite) WindowSizes() (map[string]WindowSize, error) {
	rows, err := s.db.Query(`SELECT window_id, width, height FROM window_sizes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]WindowSize{}
	for rows.Next() {
		var id string
		var size WindowSize
		if err := rows.Scan(&id, &size.Width, &size.Height); err != nil {
			return nil, err
		}
		out[id] = size
	}
	return out, rows.Err()
}

// SetWindowSlots upserts a window's task slots, only while the window
// exists, in one statement for the same reason as SetWindowSize.
func (s *SQLite) SetWindowSlots(id string, slots int) (bool, error) {
	res, err := s.db.Exec(`
INSERT INTO window_slots (window_id, slots)
SELECT ?, ? WHERE EXISTS (SELECT 1 FROM windows WHERE id=?)
ON CONFLICT(window_id) DO UPDATE SET slots=excluded.slots`,
		id, slots, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// WindowSlots returns every window's own task slots, id → slots.
func (s *SQLite) WindowSlots() (map[string]int, error) {
	return s.intByWindow(`SELECT window_id, slots FROM window_slots`)
}

// SetWindowPriority upserts a window's task priority, only while the
// window exists, in one statement for the same reason as SetWindowSize.
// Priority 0 clears it: the window then has none.
func (s *SQLite) SetWindowPriority(id string, priority int) (bool, error) {
	if priority == 0 {
		return s.clearWindowPriority(id)
	}
	res, err := s.db.Exec(`
INSERT INTO window_priority (window_id, priority)
SELECT ?, ? WHERE EXISTS (SELECT 1 FROM windows WHERE id=?)
ON CONFLICT(window_id) DO UPDATE SET priority=excluded.priority`,
		id, priority, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// clearWindowPriority drops a window's priority and reports whether the
// window exists: clearing one that has none is not an unknown window.
func (s *SQLite) clearWindowPriority(id string) (bool, error) {
	if _, err := s.db.Exec(`DELETE FROM window_priority WHERE window_id=?`, id); err != nil {
		return false, err
	}
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM windows WHERE id=?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// WindowPriorities returns every window's task priority, id → priority.
func (s *SQLite) WindowPriorities() (map[string]int, error) {
	return s.intByWindow(`SELECT window_id, priority FROM window_priority`)
}

// intByWindow reads a query of (window id, number) rows into a map.
func (s *SQLite) intByWindow(query string) (map[string]int, error) {
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// SetWindowMember places a workspace in a window (at most one: upsert).
func (s *SQLite) SetWindowMember(wsID, windowID string) error {
	_, err := s.db.Exec(`
INSERT INTO window_members (ws_id, window_id) VALUES (?,?)
ON CONFLICT(ws_id) DO UPDATE SET window_id=excluded.window_id`, wsID, windowID)
	return err
}

// RemoveWindowMember takes a workspace out of whatever window holds it.
func (s *SQLite) RemoveWindowMember(wsID string) error {
	_, err := s.db.Exec(`DELETE FROM window_members WHERE ws_id=?`, wsID)
	return err
}

// WindowMembers returns the whole membership, ws_id → window id.
func (s *SQLite) WindowMembers() (map[string]string, error) {
	return s.twoColumnMap(`SELECT ws_id, window_id FROM window_members`)
}

// OpenFlagTTL is how long one lens's window open flag stands without being
// re-asserted. It lives here rather than in the manager because the migration
// below has to stamp rows relative to it, and store cannot import manager.
const OpenFlagTTL = 30 * 24 * time.Hour

// WindowOpenFlag is one lens saying it has a window open. Device is the KEY:
// two lenses under one login (a Mac and a browser) each hold their own row, so
// one closing cannot clear the other's — that shared row was the whole bug.
// Label is for humans reading a stale row and is never matched on.
type WindowOpenFlag struct {
	Login    string
	WindowID string
	Device   string
	Label    string
	Seen     int64 // unix millis
}

// PhoneDevicePrefix marks a support lens's device id (the web lens on a phone,
// "phone:<id>"). A phone mirrors what its person has open on their computers:
// it can open a window for them, but it has no close of its own, so a close
// from any of that person's other lenses clears the phone's row for the window
// too. Without that, a window opened from the phone stayed open, and its
// sessions awake, for OpenFlagTTL after the computer closed it.
const PhoneDevicePrefix = "phone:"

// SetWindowOpen records (or clears) one lens's open flag on a window.
//
// An empty Device clears EVERY row for that login and window, which is what a
// lens too old to send one means by "close": it has no way to name a device, so
// it can only mean all of them. With a device it clears exactly its own, and
// the person's phone rows for that window (PhoneDevicePrefix).
func (s *SQLite) SetWindowOpen(f WindowOpenFlag, open bool) error {
	if !open {
		if f.Device == "" {
			_, err := s.db.Exec(`DELETE FROM window_open WHERE login=? AND window_id=?`, f.Login, f.WindowID)
			return err
		}
		// Strictly this device. An earlier version also swept the login's
		// device='' rows to drain migration remnants, which was wrong: a lens
		// too old to send a device writes exactly that shape, and api's open/
		// close still support it. Sweeping deleted a LIVE row belonging to
		// another lens, so the close answered last=true and force-archived
		// workspaces that lens still had on screen — and daemon/app version
		// skew is the normal case during a release. The remnants drain on their
		// own: migrateWindowOpenDevices stamps them to expire within a day.
		_, err := s.db.Exec(`DELETE FROM window_open WHERE login=? AND window_id=? AND (device=? OR device LIKE ?)`,
			f.Login, f.WindowID, f.Device, PhoneDevicePrefix+"%")
		return err
	}
	if f.Seen == 0 {
		f.Seen = time.Now().UnixMilli()
	}
	// Upsert rather than INSERT OR IGNORE: re-asserting an existing flag is how
	// a lens says "still open", and that has to move last_seen or the row ages
	// out under a lens that never stopped showing it.
	_, err := s.db.Exec(`
INSERT INTO window_open (login, window_id, device, device_label, last_seen) VALUES (?,?,?,?,?)
ON CONFLICT(login, window_id, device) DO UPDATE SET device_label=excluded.device_label, last_seen=excluded.last_seen`,
		f.Login, f.WindowID, f.Device, f.Label, f.Seen)
	return err
}

// ClearStaleWindowOpens drops one device's rows for windows it did NOT report,
// which is how a lens repairs its own state at launch: it knows exactly which
// windows it has, and any other row under its device id is a leftover from a
// close that never landed. Scoped to the caller's own device, so it can never
// close a window another lens is showing.
func (s *SQLite) ClearStaleWindowOpens(login, device string, keep []string) error {
	if device == "" {
		return nil // a lens that cannot name itself must not delete by guess
	}
	q := `DELETE FROM window_open WHERE login=? AND device=?`
	args := []any{login, device}
	if len(keep) > 0 {
		q += ` AND window_id NOT IN (?` + strings.Repeat(",?", len(keep)-1) + `)`
		for _, id := range keep {
			args = append(args, id)
		}
	}
	_, err := s.db.Exec(q, args...)
	return err
}

// DeviceWindowOpens returns the windows one device has open.
func (s *SQLite) DeviceWindowOpens(login, device string, staleBefore int64) (map[string]bool, error) {
	rows, err := s.db.Query(
		`SELECT window_id FROM window_open WHERE login=? AND device=? AND last_seen >= ?`,
		login, device, staleBefore)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// WindowOpens returns who has each window open, window id → set of logins.
// Rows older than staleBefore are ignored: a machine that never came back must
// not hold a window open forever, blocking both the archive-on-last-close rule
// and the window's own pruning. Passing 0 disables the cutoff.
func (s *SQLite) WindowOpens(staleBefore int64) (map[string]map[string]bool, error) {
	rows, err := s.db.Query(`SELECT window_id, login FROM window_open WHERE last_seen >= ?`, staleBefore)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]bool{}
	for rows.Next() {
		var id, login string
		if err := rows.Scan(&id, &login); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = map[string]bool{}
		}
		out[id][login] = true
	}
	return out, rows.Err()
}

// twoColumnMap runs a two-string-column query into a map.
func (s *SQLite) twoColumnMap(query string) (map[string]string, error) {
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// MarkViewImported records that a workspace's legacy group has been imported.
func (s *SQLite) MarkViewImported(wsID string) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO view_imports (ws_id) VALUES (?)`, wsID)
	return err
}

// ViewImports returns the set of workspaces whose legacy group was imported.
func (s *SQLite) ViewImports() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT ws_id FROM view_imports`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var ws string
		if err := rows.Scan(&ws); err != nil {
			return nil, err
		}
		out[ws] = true
	}
	return out, rows.Err()
}

func (s *SQLite) SetWorkspaceHostnames(id, hostnamesJSON string) error {
	_, err := s.db.Exec(`UPDATE workspaces SET hostnames_json=? WHERE id=?`, hostnamesJSON, id)
	return err
}

func (s *SQLite) SetWorkspaceDevCommand(id, cmd string) error {
	_, err := s.db.Exec(`UPDATE workspaces SET dev_command=? WHERE id=?`, cmd, id)
	return err
}

// Load returns all workspaces with their panes attached.
func (s *SQLite) Load() ([]*model.Workspace, error) {
	rows, err := s.db.Query(`SELECT id,name,repo_path,created_by,created_at,tmux_session,status,layout_json,layout_version,ws_group,hostnames_json,dev_command,agent FROM workspaces`)
	if err != nil {
		return nil, err
	}
	byID := map[string]*model.Workspace{}
	var out []*model.Workspace
	for rows.Next() {
		w := &model.Workspace{}
		var hostnamesJSON string
		if err := rows.Scan(&w.ID, &w.Name, &w.RepoPath, &w.CreatedBy, &w.CreatedAt, &w.TmuxSession, &w.Status, &w.LayoutJSON, &w.LayoutVersion, &w.Group, &hostnamesJSON, &w.DevCommand, &w.Agent); err != nil {
			rows.Close()
			return nil, err
		}
		w.Hostnames = model.UnmarshalHostnames(hostnamesJSON)
		for _, h := range w.Hostnames {
			// A row the migration could not recover: an old "auto" row saved
			// with no target port. Say so here, the one place that knows the
			// workspace name; the row itself just looks unanswered.
			if model.IsLegacyAllocatedPort(h.Port) {
				log.Printf("workspace %s: hostname %q still points at ccmux-allocated port %d, which nothing binds any more — open Hostnames… and map the port the app uses", w.Name, h.Name, h.Port)
			}
		}
		byID[w.ID] = w
		out = append(out, w)
	}
	rows.Close()
	if err := s.attachPanes(byID); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *SQLite) attachPanes(byID map[string]*model.Workspace) error {
	rows, err := s.db.Query(`SELECT id,workspace_id,title,cwd,startup_command,created_by,created_at,status,attention,dormant,hosted_claude,cols,rows,harness,agent,agent_version,position,attention_reason,attention_since FROM panes ORDER BY position, created_at`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		p := &model.Pane{}
		if err := rows.Scan(&p.ID, &p.WorkspaceID, &p.Title, &p.CWD, &p.StartupCommand, &p.CreatedBy, &p.CreatedAt, &p.Status, &p.Attention, &p.Dormant, &p.HostedClaude, &p.Cols, &p.Rows, &p.Harness, &p.Agent, &p.AgentVersion, &p.Position, &p.AttentionReason, &p.AttentionSince); err != nil {
			return err
		}
		if w := byID[p.WorkspaceID]; w != nil {
			w.Panes = append(w.Panes, p)
		}
	}
	return rows.Err()
}

func (s *SQLite) Close() error { return s.db.Close() }
