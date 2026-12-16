package manager

import (
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"ccmux.dev/ccmuxd/internal/store"
)

// Shared windows (v2): ONE arrangement for everyone. A window is a shared
// entity (name + member workspaces, a workspace in at most one window); the
// only personal state is which windows each login has OPEN. The rows live in
// this daemon's store, but the daemon that USES them is the one lenses talk
// to — the hub in a federation, a lone daemon otherwise. Membership may
// reference remote workspace ids the local manager has never heard of; the
// API layer validates existence against the surface it serves.
// See docs/multitenant-plan.md ("v2: shared windows").

// Sentinel errors, so the API layer can answer 404/409 for what the caller
// got wrong and 5xx for what the store did — a disk error must never dress up
// as "unknown window" or a name collision.
var (
	ErrUnknownWindow = errors.New("unknown window")
	ErrNameTaken     = errors.New("window name already taken")
	ErrBadWindowSize = errors.New("window size out of range")
	ErrBadTaskSlots  = errors.New("task slots out of range")
	ErrBadPriority   = errors.New("task priority out of range")
)

// MaxTaskSlots is the most queued tasks a window may build at once: the
// lens offers Paused (0) to this. Three heavy builds on one window already
// ran the host out of memory (2026-11-10), so more is not offered.
const MaxTaskSlots = 3

// MaxTaskPriority is the lowest task priority a window can have; 1 is
// served first, and no number at all after every numbered one.
const MaxTaskPriority = 9

// WindowInfo is one shared window as lenses see it (GET /v1/windows).
type WindowInfo struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	WorkspaceIDs []string `json:"workspaceIds"`
	// OpenBy lists the logins that currently have the window open. The API
	// stamps the caller-relative Open flag from it.
	OpenBy []string `json:"openBy"`
}

// windowState is one coherent snapshot of the shared-window tables plus the
// legacy-import markers (nil = unreadable, which BLOCKS imports). Cached so
// group resolution under the peers bus mutex never touches the store — the
// same rule hub/aggregator.go states for its own maps.
type windowState struct {
	names    map[string]string          // window id → name
	members  map[string]string          // ws id → window id
	opens    map[string]map[string]bool // window id → logins with it open
	imported map[string]bool
}

// resolve is the group ladder: shared membership wins; the legacy persisted
// group stands until the import ran; after import, no membership means "" —
// ungrouped, and the peers bus falls to its directory fallback.
func (st *windowState) resolve(wsID, legacy string) string {
	if wid, ok := st.members[wsID]; ok {
		return st.names[wid]
	}
	if st.imported[wsID] {
		return ""
	}
	return legacy
}

// windowSnapshot returns the cached state, rebuilding from the store only
// after a write invalidated it. A snapshot built from a failed read is served
// but NOT cached, so the next call retries instead of freezing the failure.
func (m *Manager) windowSnapshot() *windowState {
	m.viewsMu.Lock()
	defer m.viewsMu.Unlock()
	if m.windowCache != nil {
		return m.windowCache
	}
	st := &windowState{
		names: map[string]string{}, members: map[string]string{},
		opens: map[string]map[string]bool{}, imported: map[string]bool{},
	}
	if m.store == nil {
		m.windowCache = st
		return st
	}
	var errs []error
	read := func(name string, f func() error) {
		if err := f(); err != nil {
			log.Printf("windows: reading %s failed (%v); serving without", name, err)
			errs = append(errs, err)
		}
	}
	read("windows", func() (err error) { st.names, err = m.store.AllWindows(); return })
	read("membership", func() (err error) { st.members, err = m.store.WindowMembers(); return })
	read("open flags", func() (err error) { st.opens, err = m.store.WindowOpens(staleBefore()); return })
	if imported, err := m.store.ViewImports(); err != nil {
		log.Printf("windows: reading import markers failed (%v); skipping legacy import this pass", err)
		st.imported = nil
	} else {
		st.imported = imported
	}
	if len(errs) == 0 && st.imported != nil {
		m.windowCache = st
	}
	return st
}

// invalidateWindows drops the cached snapshot; every window write calls it.
func (m *Manager) invalidateWindows() {
	m.viewsMu.Lock()
	m.windowCache = nil
	m.viewsMu.Unlock()
}

// SharedGroupResolver returns the group ladder over one cached snapshot —
// safe to call under the peers bus mutex.
func (m *Manager) SharedGroupResolver() func(wsID, legacy string) string {
	return m.windowSnapshot().resolve
}

// WindowOpenLogins returns who has the workspace's window open, and whether
// the workspace HAS a window at all (grouped). From the cached snapshot —
// this sits on the per-attention notification path. The returned map is the
// snapshot's own: read-only for callers.
func (m *Manager) WindowOpenLogins(wsID string) (map[string]bool, bool) {
	if m == nil { // bare Servers (tests, health) must not panic the alert path
		return nil, false
	}
	st := m.windowSnapshot()
	wid, ok := st.members[wsID]
	if !ok {
		return nil, false
	}
	return st.opens[wid], true
}

// HasMembership reports whether a workspace already sits in some window, from
// the cached snapshot — the legacy import's second guard: an existing
// arrangement is never imported over, marker or no marker.
func (m *Manager) HasMembership(wsID string) bool {
	_, ok := m.windowSnapshot().members[wsID]
	return ok
}

// Windows lists every shared window from the cached snapshot, sorted by name.
// Fine for display defaults and tests; anything a lens ACTS on should read
// WindowsListStrict instead.
func (m *Manager) Windows() []WindowInfo {
	st := m.windowSnapshot()
	return buildWindowList(st.names, st.members, st.opens)
}

// buildWindowList assembles the lens-facing window list from the three tables.
func buildWindowList(names, members map[string]string, opens map[string]map[string]bool) []WindowInfo {
	byID := map[string]*WindowInfo{}
	for id, name := range names {
		byID[id] = &WindowInfo{ID: id, Name: name, WorkspaceIDs: []string{}, OpenBy: []string{}}
	}
	for ws, wid := range members {
		if w := byID[wid]; w != nil {
			w.WorkspaceIDs = append(w.WorkspaceIDs, ws)
		}
	}
	for wid, logins := range opens {
		if w := byID[wid]; w != nil {
			for login := range logins {
				w.OpenBy = append(w.OpenBy, login)
			}
		}
	}
	out := make([]WindowInfo, 0, len(byID))
	for _, w := range byID {
		sort.Strings(w.WorkspaceIDs)
		sort.Strings(w.OpenBy)
		out = append(out, *w)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// WindowByName finds a shared window case-insensitively (names are unique
// under that rule; EnsureWindow enforces it).
func (m *Manager) WindowByName(name string) (string, bool) {
	for id, n := range m.windowSnapshot().names {
		if strings.EqualFold(n, name) {
			return id, true
		}
	}
	return "", false
}

// EnsureWindow finds or creates the window of that name. Uniqueness is
// enforced by the store's case-insensitive index, not just the lookup: on a
// create conflict (two concurrent assignments minting the same name) the
// loser joins the winner's window instead of failing the assignment.
func (m *Manager) EnsureWindow(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("a window needs a name")
	}
	if id, ok := m.WindowByName(name); ok {
		return id, nil
	}
	if m.store == nil {
		return "", errors.New("no store: windows are not available")
	}
	id := uuid.NewString()
	if err := m.store.CreateWindow(id, name); err != nil {
		m.invalidateWindows()
		if existing, ok := m.WindowByName(name); ok {
			return existing, nil
		}
		return "", err
	}
	m.invalidateWindows()
	return id, nil
}

// AssignWorkspace puts a workspace in the window of that name (creating the
// window if new); an empty name removes it from any window. This is a SHARED
// edit — every lens sees it — broadcast as workspace-status. A window left
// with no members and no open flags is pruned, so moved-out-of windows do not
// pile up as empty rows in every lens.
func (m *Manager) AssignWorkspace(wsID, windowName string) error {
	if m.store == nil {
		return errors.New("no store: windows are not available")
	}
	before := m.windowSnapshot()
	previous := before.members[wsID]
	windowName = strings.TrimSpace(windowName)
	if windowName == "" {
		if err := m.store.RemoveWindowMember(wsID); err != nil {
			return err
		}
	} else {
		wid, err := m.EnsureWindow(windowName)
		if err != nil {
			return err
		}
		if err := m.store.SetWindowMember(wsID, wid); err != nil {
			return err
		}
	}
	m.invalidateWindows()
	m.membershipChanged(wsID, before.names[previous])
	m.pruneWindowIfAbandoned(previous)
	m.events.publish(Event{Kind: "workspace-status", WorkspaceID: wsID})
	return nil
}

// pruneWindowIfAbandoned deletes a window that ended up with no members, no
// open flags, no tasks in its queue and no keys — best-effort tidying, so
// errors are logged, never returned. A window with tasks stays, empty: its
// Tasks row is the only way to see, cancel or clear them. So does one with
// keys of its own: moving its last repo out must not lose them.
func (m *Manager) pruneWindowIfAbandoned(windowID string) {
	if windowID == "" {
		return
	}
	members, opens, _, err := m.WindowsStrict()
	if err != nil || len(opens[windowID]) > 0 {
		return
	}
	if m.windowHolds(windowID, "task queue", m.store.WindowHasTasks) || m.windowHolds(windowID, "keys", m.store.WindowHasKeys) {
		return
	}
	for _, wid := range members {
		if wid == windowID {
			return
		}
	}
	if err := m.store.DeleteWindow(windowID); err != nil {
		log.Printf("windows: pruning empty window %s failed: %v", windowID, err)
		return
	}
	m.invalidateWindows()
}

// windowHolds reports whether has finds something kept on the window;
// unreadable counts as yes.
func (m *Manager) windowHolds(windowID, what string, has func(string) (bool, error)) bool {
	yes, err := has(windowID)
	if err != nil {
		log.Printf("windows: not pruning empty window %s, its %s could not be read: %v", windowID, what, err)
	}
	return yes || err != nil
}

// SeedWindowMembership is AssignWorkspace plus the import marker — the create
// and revive paths seed through it so the compat-persisted legacy group can
// never resurrect a deliberately removed membership.
func (m *Manager) SeedWindowMembership(wsID, windowName string) error {
	if m.store == nil {
		return errors.New("no store: windows are not available")
	}
	if err := m.store.MarkViewImported(wsID); err != nil {
		return err
	}
	return m.AssignWorkspace(wsID, windowName)
}

// The TTL lives in the store (store.OpenFlagTTL): the migration stamps rows
// relative to it. It is how long one lens's open flag stands without being
// re-asserted. For the Mac it is a backstop, not the main repair: that lens
// clears its OWN leftover rows at launch (ClearStaleWindowOpens), so past that
// the TTL only decides how long a machine that never returns keeps a window
// open — blocking the archive-on-last-close rule and the window's own pruning.
// A browser sends only keep-alives and never declares, so for a stranded tab
// this IS the repair. A month is deliberately generous: expiry is not
// destructive on its own, it only changes whether the NEXT close counts as
// the last one.
func staleBefore() int64 { return time.Now().Add(-store.OpenFlagTTL).UnixMilli() }

// DeviceOpenWindows returns the window ids this DEVICE has open, so a lens can
// reason about its own rows. openBy reports logins, which cannot answer it: two
// lenses under one login are indistinguishable there, and that is exactly the
// pair this whole device keying exists to separate.
func (m *Manager) DeviceOpenWindows(login, device string) (map[string]bool, error) {
	if m.store == nil || device == "" {
		return nil, nil
	}
	return m.store.DeviceWindowOpens(login, device, staleBefore())
}

// ClearOwnStaleOpens lets one lens repair its own flags: everything under its
// device id that is not in keep is dropped. Scoped to that device, so it can
// never close a window another lens is showing.
func (m *Manager) ClearOwnStaleOpens(login, device string, keep []string) error {
	if m.store == nil {
		return errors.New("no store: windows are not available")
	}
	if err := m.store.ClearStaleWindowOpens(login, device, keep); err != nil {
		return err
	}
	m.invalidateWindows()
	return nil
}

// SetWindowOpen records one login's open/close of a window. On a close it
// reports whether that was the LAST opener — the lens then archives the
// members with force (the agreed model: nobody has it open, the window goes
// to sleep) — along with the member workspace ids.
//
// last is computed from a STRICT read, never the lossy snapshot: a swallowed
// store error would make "unreadable" look like "nobody has it open", and the
// lens would force-archive sessions out from under whoever still does. The
// existence check runs BEFORE the write, so an open against a bad id cannot
// leave a dangling flag behind the error.
func (m *Manager) SetWindowOpen(f store.WindowOpenFlag, open bool) (last bool, members []string, err error) {
	windowID := f.WindowID
	if m.store == nil {
		return false, nil, errors.New("no store: windows are not available")
	}
	names, err := m.store.AllWindows()
	if err != nil {
		return false, nil, fmt.Errorf("window state unreadable: %w", err)
	}
	if _, known := names[windowID]; !known {
		return false, nil, fmt.Errorf("%w: %s", ErrUnknownWindow, windowID)
	}
	if err := m.store.SetWindowOpen(f, open); err != nil {
		return false, nil, err
	}
	m.invalidateWindows()
	if !open {
		memberOf, opens, _, serr := m.WindowsStrict()
		if serr != nil {
			// The close itself landed; only the sleep decision is refused.
			// Failing to sleep is recoverable — force-archiving someone's
			// live window is not.
			return false, nil, fmt.Errorf("window state unreadable after close; not reporting last: %w", serr)
		}
		if len(opens[windowID]) == 0 {
			last = true
			for ws, wid := range memberOf {
				if wid == windowID {
					members = append(members, ws)
				}
			}
			sort.Strings(members)
		}
	}
	m.events.publish(Event{Kind: "workspace-status"})
	return last, members, nil
}

// RenameSharedWindow renames, refusing a case-insensitive collision with
// another window (names are the human handle; two windows answering to one
// name would merge in every lens).
func (m *Manager) RenameSharedWindow(id, name string) error {
	if m.store == nil {
		return errors.New("no store: windows are not available")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("a window needs a name")
	}
	if other, ok := m.WindowByName(name); ok && other != id {
		return fmt.Errorf("%w: %q", ErrNameTaken, name)
	}
	if err := m.store.RenameWindow(id, name); err != nil {
		return err
	}
	m.invalidateWindows()
	m.events.publish(Event{Kind: "workspace-status"})
	return nil
}

// maxWindowSide bounds a stored size well past any real screen. Every Mac
// fits a window to its own screen anyway; this keeps nonsense out of the row.
const maxWindowSide = 20000

func validWindowSide(n int) bool { return n > 0 && n <= maxWindowSide }

// SetWindowSize records the size a Mac last had a shared window at, which is
// where the next Mac to open it without a size of its own starts. Nothing is
// published: the size matters only when a window next opens, and a
// workspace-status event makes every lens refetch everything.
func (m *Manager) SetWindowSize(id string, size store.WindowSize) error {
	if m.store == nil {
		return errors.New("no store: windows are not available")
	}
	if !validWindowSide(size.Width) || !validWindowSide(size.Height) {
		return fmt.Errorf("%w: %dx%d", ErrBadWindowSize, size.Width, size.Height)
	}
	ok, err := m.store.SetWindowSize(id, size)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownWindow, id)
	}
	return nil
}

// SetWindowSlots records how many queued tasks a window builds at once
// (0 holds its queue). Nothing is published: the runner reads the numbers
// on its next pass, and lenses on their next windows read.
func (m *Manager) SetWindowSlots(id string, slots int) error {
	if m.store == nil {
		return errors.New("no store: windows are not available")
	}
	if slots < 0 || slots > MaxTaskSlots {
		return fmt.Errorf("%w: %d (0 to %d)", ErrBadTaskSlots, slots, MaxTaskSlots)
	}
	ok, err := m.store.SetWindowSlots(id, slots)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownWindow, id)
	}
	return nil
}

// WindowSlots returns the windows that have their own task slots. The
// error is the caller's to act on: the runner starts nothing, the windows
// list serves no number, since a default in place of a stored 0 un-pauses.
func (m *Manager) WindowSlots() (map[string]int, error) {
	if m.store == nil {
		return map[string]int{}, nil
	}
	return m.store.WindowSlots()
}

// SetWindowPriority records which window's queued tasks the runner serves
// first when windows compete for a slot (1 first, up to MaxTaskPriority);
// 0 clears it. Nothing is published, as with SetWindowSlots.
func (m *Manager) SetWindowPriority(id string, priority int) error {
	if m.store == nil {
		return errors.New("no store: windows are not available")
	}
	if priority < 0 || priority > MaxTaskPriority {
		return fmt.Errorf("%w: %d (1 to %d, 0 for none)", ErrBadPriority, priority, MaxTaskPriority)
	}
	ok, err := m.store.SetWindowPriority(id, priority)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownWindow, id)
	}
	return nil
}

// WindowPriorities returns the windows that have a task priority. The
// runner falls back to queue order on an error, the windows list serves
// no priority.
func (m *Manager) WindowPriorities() (map[string]int, error) {
	if m.store == nil {
		return map[string]int{}, nil
	}
	return m.store.WindowPriorities()
}

// WindowSizes returns every shared window's stored size. Best effort, unlike
// the strict list it rides along with: a size only picks where a window
// opens, so an unreadable table serves no sizes rather than failing the list.
func (m *Manager) WindowSizes() map[string]store.WindowSize {
	if m.store == nil {
		return map[string]store.WindowSize{}
	}
	sizes, err := m.store.WindowSizes()
	if err != nil {
		log.Printf("windows: reading sizes failed (%v); serving without", err)
		return map[string]store.WindowSize{}
	}
	return sizes
}

// WindowsListStrict is Windows over strict reads: the list the lenses act on
// (close decisions hang off it) must answer an error, not a 200-empty that a
// lens cannot tell from "no windows exist". The lossy snapshot stays only for
// the peers-bus resolver, the one caller with the no-I/O constraint.
func (m *Manager) WindowsListStrict() ([]WindowInfo, error) {
	members, opens, names, err := m.WindowsStrict()
	if err != nil {
		return nil, err
	}
	return buildWindowList(names, members, opens), nil
}

// WindowsStrict reads membership, open flags, and names straight from the
// store for callers that must not mistake an unreadable table for an empty
// one — the archive guard fails CLOSED on the error.
func (m *Manager) WindowsStrict() (members map[string]string, opens map[string]map[string]bool, names map[string]string, err error) {
	if m.store == nil {
		return map[string]string{}, map[string]map[string]bool{}, map[string]string{}, nil
	}
	if members, err = m.store.WindowMembers(); err != nil {
		return nil, nil, nil, err
	}
	if opens, err = m.store.WindowOpens(staleBefore()); err != nil {
		return nil, nil, nil, err
	}
	if names, err = m.store.AllWindows(); err != nil {
		return nil, nil, nil, err
	}
	return members, opens, names, nil
}

// ViewImports returns which workspaces already ran their legacy-group import;
// nil means the markers are unreadable and imports must not run.
func (m *Manager) ViewImports() map[string]bool {
	return m.windowSnapshot().imported
}

const settingWindowsMigrated = "windows_migrated"

// MigrateViewsToWindows converts the retired per-login view rows into shared
// windows, once: distinct names (case-insensitively merged) become windows,
// each workspace joins the window its lexicographically-first row names (the
// per-login model has no better tiebreak), and every row becomes an open flag
// for its login. A wiped views table migrates to nothing — the clean start.
func (m *Manager) MigrateViewsToWindows() error {
	if m.store == nil {
		return nil
	}
	if m.getSetting(settingWindowsMigrated) == "1" {
		return nil
	}
	views, err := m.store.AllViews()
	if err != nil {
		return err
	}
	for ws, rows := range views {
		logins := make([]string, 0, len(rows))
		for login := range rows {
			logins = append(logins, login)
		}
		sort.Strings(logins)
		for i, login := range logins {
			wid, err := m.EnsureWindow(rows[login])
			if err != nil {
				return err
			}
			if i == 0 {
				if err := m.store.SetWindowMember(ws, wid); err != nil {
					return err
				}
			}
			if err := m.store.SetWindowOpen(store.WindowOpenFlag{
				// Same short expiry as the migration's own rows: these carry no
				// device either, so no lens can name one to clear it, and a full
				// TTL would keep `last` from ever coming back true.
				Login: login, WindowID: wid, Label: "before upgrade",
				Seen: time.Now().Add(-store.OpenFlagTTL + 24*time.Hour).UnixMilli(),
			}, true); err != nil {
				return err
			}
		}
		// Marked, or the legacy-group import would re-seed the CREATE-time
		// group over what was just migrated — undoing every move the user
		// made under v1 on the first list after the upgrade.
		if err := m.store.MarkViewImported(ws); err != nil {
			return err
		}
	}
	m.invalidateWindows()
	return m.store.SetSetting(settingWindowsMigrated, "1")
}
