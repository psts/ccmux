// Saved site logins: a session asks for a login by name and gets a browser
// (a chrome-pool login door) that is already signed in. A login belongs to
// its level, as a key does: one repo, one window, or everywhere.
// internal/logins owns the rules; this file keeps the rows, the record of
// what was done with each login, and which sessions hold one now.
//
// No password is ever in these tables. A login names the key that holds it
// (password_key, a row of keys; a typed one is written there in the same
// step as the login, LoginKey), and the value is read only when the login
// is made again (internal/api).
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// loginsSchema: logins holds one row per login, login_uses what was done
// with them (by name and level, so the record stands when the login is
// deleted), and login_holds the sessions that use one now, by their pane.
const loginsSchema = `
CREATE TABLE IF NOT EXISTS logins (
  id             TEXT PRIMARY KEY, -- made by ccmux, [a-z0-9-]: the door's name in chrome-pool
  level          TEXT NOT NULL,    -- repo, window or global
  level_id       TEXT NOT NULL,    -- the repo's main folder, the window's id, '' for global
  name           TEXT NOT NULL,
  address        TEXT NOT NULL,
  check_json     TEXT NOT NULL DEFAULT '{}', -- LoginCheck
  form_json      TEXT NOT NULL DEFAULT '{}', -- LoginForm
  username       TEXT NOT NULL DEFAULT '',
  password_key   TEXT NOT NULL DEFAULT '',   -- the name of the key that holds the password, '' for none
  ask_first      INTEGER NOT NULL DEFAULT 0, -- 1: a person allows each session's use (loginasks.go)
  state          TEXT NOT NULL DEFAULT 'unknown', -- signed_in, signed_out or unknown, as last checked
  lasting_cookie INTEGER NOT NULL DEFAULT 0,
  synced         INTEGER NOT NULL DEFAULT 0, -- 1: chrome-pool has the login as it is here
  last_checked   INTEGER NOT NULL DEFAULT 0,
  last_used      INTEGER NOT NULL DEFAULT 0,
  last_used_by   TEXT NOT NULL DEFAULT '',
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL,
  UNIQUE (level, level_id, name)
);
CREATE TABLE IF NOT EXISTS login_uses (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  name         TEXT NOT NULL,
  level        TEXT NOT NULL,
  level_id     TEXT NOT NULL,
  at           INTEGER NOT NULL,
  action       TEXT NOT NULL, -- one of the constants below
  who          TEXT NOT NULL DEFAULT '',
  pane_id      TEXT NOT NULL DEFAULT '',
  workspace_id TEXT NOT NULL DEFAULT '',
  note         TEXT NOT NULL DEFAULT '',
  device       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS login_uses_by_at ON login_uses (at);
CREATE TABLE IF NOT EXISTS login_holds (
  pane_id  TEXT NOT NULL,
  login_id TEXT NOT NULL,
  name     TEXT NOT NULL,
  since    INTEGER NOT NULL,
  PRIMARY KEY (pane_id, login_id)
);
`

// The states of a login, in chrome-pool's words. Unknown is never taken for
// signed in.
const (
	LoginSignedIn  = "signed_in"
	LoginSignedOut = "signed_out"
	LoginUnknown   = "unknown"
)

// What a login's use row says was done.
const (
	LoginAdded    = "added"
	LoginChanged  = "changed"
	LoginDeleted  = "deleted"
	LoginUsed     = "used"     // a session got the browser
	LoginReleased = "released" // and gave it back
	LoginRelogin  = "re-login" // ccmux sent the password from a key
	LoginOpened   = "opened"   // a person opened the site's page on the server's screen
	LoginAskOn    = "ask-on"
	LoginAskOff   = "ask-off"
	// The steps of a card (loginasks.go).
	LoginAsked   = "asked"
	LoginAllowed = "allowed"
	LoginDone    = "logged-in"
	LoginDenied  = "denied"
	LoginExpired = "expired"
)

var (
	// ErrLoginTaken is a second login of one name on one level.
	ErrLoginTaken = errors.New("a login of that name is there already")
	// ErrLoginAsks is a login that asks a person first, used or changed
	// without.
	ErrLoginAsks = errors.New("that login asks a person first")
)

// LoginCheck is how chrome-pool tells that someone is signed in: a page to
// open and what on it shows that.
type LoginCheck struct {
	URL              string `json:"url"`
	SignedInSelector string `json:"signedInSelector"`
}

// LoginForm is the site's login form, for logging in again from a key.
type LoginForm struct {
	UsernameSelector string `json:"usernameSelector"`
	PasswordSelector string `json:"passwordSelector"`
	SubmitSelector   string `json:"submitSelector"`
}

// Login is one saved login. Times are unix milliseconds, 0 for never.
type Login struct {
	ID string `json:"id"`
	KeyScope
	Name          string     `json:"name"`
	Address       string     `json:"address"`
	Check         LoginCheck `json:"check"`
	Form          LoginForm  `json:"form"`
	Username      string     `json:"username"`
	PasswordKey   string     `json:"passwordKey"`
	Ask           bool       `json:"ask"`
	State         string     `json:"state"`
	LastingCookie bool       `json:"lastingCookie"`
	Synced        bool       `json:"synced"`
	LastChecked   int64      `json:"lastChecked"`
	LastUsed      int64      `json:"lastUsed"`
	LastUsedBy    string     `json:"lastUsedBy"`
	CreatedAt     int64      `json:"createdAt"`
	UpdatedAt     int64      `json:"updatedAt"`
}

// LoginUse is one thing done with a login. Who is a person's login or a
// session's name.
type LoginUse struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	KeyScope
	At          int64  `json:"at"`
	Action      string `json:"action"`
	Who         string `json:"who"`
	PaneID      string `json:"paneId,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Note        string `json:"note,omitempty"`
	Device      string `json:"device,omitempty"`
}

// LoginHold is a session that uses a login now.
type LoginHold struct {
	PaneID  string `json:"paneId"`
	LoginID string `json:"loginId"`
	Name    string `json:"name"`
	Since   int64  `json:"since"`
}

const loginCols = "id, level, level_id, name, address, check_json, form_json, username, password_key, ask_first, state, lasting_cookie, synced, last_checked, last_used, last_used_by, created_at, updated_at"

// levelWhere is scopeWhere for the tables that call a level a level.
func levelWhere(scopes []KeyScope) (string, []any) {
	where, args := scopeWhere(scopes)
	return strings.NewReplacer("scope_id=", "level_id=", "scope=", "level=").Replace(where), args
}

func scanLogin(row interface{ Scan(...any) error }) (Login, error) {
	var l Login
	var check, form string
	err := row.Scan(&l.ID, &l.Scope, &l.ScopeID, &l.Name, &l.Address, &check, &form, &l.Username, &l.PasswordKey, &l.Ask,
		&l.State, &l.LastingCookie, &l.Synced, &l.LastChecked, &l.LastUsed, &l.LastUsedBy, &l.CreatedAt, &l.UpdatedAt)
	if err != nil {
		return l, err
	}
	return l, errors.Join(json.Unmarshal([]byte(check), &l.Check), json.Unmarshal([]byte(form), &l.Form))
}

func (s *SQLite) queryLogins(q string, args ...any) ([]Login, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Login{}
	for rows.Next() {
		l, err := scanLogin(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Logins is every login of these levels, by name.
func (s *SQLite) Logins(scopes []KeyScope) ([]Login, error) {
	where, args := levelWhere(scopes)
	return s.queryLogins(`SELECT `+loginCols+` FROM logins WHERE `+where+` ORDER BY name, id`, args...)
}

// LoginsUsedSince is every login a session used since a time, of any level.
func (s *SQLite) LoginsUsedSince(since int64) ([]Login, error) {
	return s.queryLogins(`SELECT `+loginCols+` FROM logins WHERE last_used >= ? ORDER BY id`, since)
}

// Login is one login by its id, nil for one that is not there.
func (s *SQLite) Login(id string) (*Login, error) {
	l, err := scanLogin(s.db.QueryRow(`SELECT `+loginCols+` FROM logins WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// LoginKey is the key of a login's password, written in the same step as
// the login: neither is saved without the other. With a Value the key is
// made, or gets it (ErrKeyAsks for one that asks a person first, unless
// Unlocked). Ask marks the key "Ask me first"; false leaves its mark. Note
// is a new key's.
type LoginKey struct {
	KeyScope
	Name, Note    string
	Value         *Secret
	Ask, Unlocked bool
}

// putLoginKey writes a login's key; by is who saves the login, and when.
func putLoginKey(tx *sql.Tx, k *LoginKey, by LoginUse) error {
	if k == nil {
		return nil
	}
	use := KeyUse{Name: k.Name, KeyScope: k.KeyScope, At: by.At, Who: by.Who, Action: KeyAdded}
	var id int64
	var asks bool
	err := tx.QueryRow(`SELECT id, ask FROM keys WHERE scope=? AND scope_id=? AND name=?`, k.Scope, k.ScopeID, k.Name).Scan(&id, &asks)
	if errors.Is(err, sql.ErrNoRows) {
		if k.Value == nil {
			return nil // nothing to mark
		}
		_, err = addKey(tx, Key{KeyScope: k.KeyScope, Name: k.Name, Note: k.Note, Ask: k.Ask, CreatedAt: by.At, UpdatedAt: by.At}, *k.Value, use)
	}
	if err != nil || id == 0 {
		return err
	}
	c := KeyChange{Value: k.Value, Unlocked: k.Unlocked}
	if k.Ask && !asks {
		c.Ask = &k.Ask
	}
	if c.Value == nil && c.Ask == nil {
		return nil // as it should be: its approvals stand
	}
	use.Action = KeyChanged
	return changeKey(tx, id, c, use)
}

// AddLogin saves a new login, its key (nil for none typed) and the record
// that use.Who added it, all or nothing.
func (s *SQLite) AddLogin(l Login, key *LoginKey, use LoginUse) error {
	check, form, err := loginJSON(l.Check, l.Form)
	if err != nil {
		return err
	}
	return s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO logins (id, level, level_id, name, address, check_json, form_json, username, password_key, ask_first, state, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(level, level_id, name) DO NOTHING`,
			l.ID, l.Scope, l.ScopeID, l.Name, l.Address, check, form, l.Username, l.PasswordKey, l.Ask, LoginUnknown, l.CreatedAt, l.UpdatedAt)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, ErrLoginTaken)
		}
		if err := putLoginKey(tx, key, use); err != nil {
			return err
		}
		return addLoginUse(tx, use)
	})
}

func loginJSON(c LoginCheck, f LoginForm) (check, form string, err error) {
	cb, err := json.Marshal(c)
	if err != nil {
		return "", "", err
	}
	fb, err := json.Marshal(f)
	return string(cb), string(fb), err
}

// LoginChange is what to change of a login; nil leaves a part as it is.
// Unlocked says a person has just shown their passkey. KeepAsks leaves
// open and approved cards in place: for what ccmux filled in by itself, and
// for a new password, which changes nothing a card showed. Key is what to
// write of the login's key in the same step.
type LoginChange struct {
	Address     *string
	Check       *LoginCheck
	Form        *LoginForm
	Username    *string
	PasswordKey *string
	Ask         *bool
	Unlocked    bool
	KeepAsks    bool
	Key         *LoginKey
}

// site says whether a change is to where the login goes or what is typed
// there, and not only to whether it asks.
func (c LoginChange) site() bool {
	return c.Address != nil || c.Check != nil || c.Form != nil || c.Username != nil || c.PasswordKey != nil || (c.Key != nil && c.Key.Value != nil)
}

// Unsets says whether a change takes away what shows that someone is signed
// in. What was last said of the login was said by that, so it goes too.
func (c LoginChange) Unsets() bool { return c.Check != nil && c.Check.SignedInSelector == "" }

func (c LoginChange) blocked(asks bool) bool {
	return asks && !c.Unlocked && (c.site() || (c.Ask != nil && !*c.Ask))
}

// ChangeLogin changes a login, records it, and ends the cards the login is
// part of: what a person saw is no longer what is used. chrome-pool has the
// old one until it is sent again (synced goes off). A login that asks a
// person first keeps its mark, and where it goes, unless the change is
// Unlocked (ErrLoginAsks): a session that may edit logins could otherwise
// switch the asking off, or point the login's password at a page of its
// own. A login that is not there is sql.ErrNoRows.
func (s *SQLite) ChangeLogin(id string, c LoginChange, use LoginUse) error {
	return s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE logins SET updated_at=?, synced=0 WHERE id=?`, use.At, id); err != nil {
			return err
		}
		var asks bool
		if err := tx.QueryRow(`SELECT ask_first FROM logins WHERE id=?`, id).Scan(&asks); err != nil {
			return err
		}
		if c.blocked(asks) {
			return ErrLoginAsks
		}
		if err := setLogin(tx, id, c); err != nil {
			return err
		}
		if err := putLoginKey(tx, c.Key, use); err != nil {
			return err
		}
		if !c.KeepAsks {
			if err := endLoginAsks(tx, id, use.At); err != nil {
				return err
			}
		}
		return logLoginChange(tx, c, asks, use)
	})
}

func setLogin(tx *sql.Tx, id string, c LoginChange) error {
	var check, form *string
	if c.Check != nil {
		b, err := json.Marshal(c.Check)
		if err != nil {
			return err
		}
		check = new(string)
		*check = string(b)
	}
	if c.Form != nil {
		b, err := json.Marshal(c.Form)
		if err != nil {
			return err
		}
		form = new(string)
		*form = string(b)
	}
	_, err := tx.Exec(`UPDATE logins SET address=COALESCE(?, address), check_json=COALESCE(?, check_json), form_json=COALESCE(?, form_json),
username=COALESCE(?, username), password_key=COALESCE(?, password_key), ask_first=COALESCE(?, ask_first) WHERE id=?`,
		c.Address, check, form, c.Username, c.PasswordKey, c.Ask, id)
	if err != nil || !c.Unsets() {
		return err
	}
	_, err = tx.Exec(`UPDATE logins SET state=?, lasting_cookie=0, last_checked=0 WHERE id=?`, LoginUnknown, id)
	return err
}

// logLoginChange records a change: the asking switched on or off has a row
// of its own, whatever else was changed with it.
func logLoginChange(tx *sql.Tx, c LoginChange, asked bool, use LoginUse) error {
	if c.site() {
		if err := addLoginUse(tx, use); err != nil {
			return err
		}
	}
	if c.Ask == nil || *c.Ask == asked {
		return nil
	}
	use.Action = LoginAskOff
	if *c.Ask {
		use.Action = LoginAskOn
	}
	return addLoginUse(tx, use)
}

// DeleteLogin removes a login, ends its cards, takes it from every session
// that holds it, and records it. What was done with it stays.
func (s *SQLite) DeleteLogin(id string, use LoginUse) error {
	return s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM logins WHERE id=?`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM login_holds WHERE login_id=?`, id); err != nil {
			return err
		}
		if err := endLoginAsks(tx, id, use.At); err != nil {
			return err
		}
		return addLoginUse(tx, use)
	})
}

// SetLoginState keeps what chrome-pool said of a login at a time.
func (s *SQLite) SetLoginState(id, state string, lasting bool, at int64) error {
	_, err := s.db.Exec(`UPDATE logins SET state=?, lasting_cookie=?, last_checked=? WHERE id=?`, state, lasting, at, id)
	return err
}

// SetLoginSynced marks whether chrome-pool has a login as it is here, when
// the row is still as it was at updatedAt: a change made meanwhile is not
// taken for sent.
func (s *SQLite) SetLoginSynced(id string, updatedAt int64) error {
	_, err := s.db.Exec(`UPDATE logins SET synced=1 WHERE id=? AND updated_at=?`, id, updatedAt)
	return err
}

// HoldLogin gives the session in a pane a login: the hold, when and by whom
// it was last used, and the record, in one step. A login that asks a person
// first wants a yes for this pane, answered after approvedAfter, which is
// used up here (ErrLoginAsks without one); a pane that holds the login
// already needs none. A login that went away meanwhile is sql.ErrNoRows.
func (s *SQLite) HoldLogin(paneID, loginID string, approvedAfter int64, use LoginUse) error {
	return s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE logins SET last_used=?, last_used_by=? WHERE id=?`, use.At, use.Who, loginID); err != nil {
			return err
		}
		var asks bool
		var name string
		if err := tx.QueryRow(`SELECT ask_first, name FROM logins WHERE id=?`, loginID).Scan(&asks, &name); err != nil {
			return err
		}
		var held bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM login_holds WHERE pane_id=? AND login_id=?)`, paneID, loginID).Scan(&held); err != nil {
			return err
		}
		if held {
			return nil
		}
		if err := takeLoginAsk(tx, paneID, loginID, approvedAfter); err != nil && (asks || !errors.Is(err, ErrLoginAsks)) {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO login_holds (pane_id, login_id, name, since) VALUES (?,?,?,?)`, paneID, loginID, name, use.At); err != nil {
			return err
		}
		return addLoginUse(tx, use)
	})
}

// ReleaseLogin ends a pane's hold of a login and records it. released is
// false when it held none.
func (s *SQLite) ReleaseLogin(paneID, loginID string, use LoginUse) (released bool, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`DELETE FROM login_holds WHERE pane_id=? AND login_id=?`, paneID, loginID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		released = true
		return addLoginUse(tx, use)
	})
	return released, err
}

// LoginHeld says whether a pane's session holds a login now.
func (s *SQLite) LoginHeld(paneID, loginID string) (bool, error) {
	var held bool
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM login_holds WHERE pane_id=? AND login_id=?)`, paneID, loginID).Scan(&held)
	return held, err
}

// LoginHolds is what a pane's session holds, by name; every pane's for "".
func (s *SQLite) LoginHolds(paneID string) ([]LoginHold, error) {
	rows, err := s.db.Query(`SELECT pane_id, login_id, name, since FROM login_holds WHERE ?='' OR pane_id=? ORDER BY name, pane_id`, paneID, paneID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LoginHold{}
	for rows.Next() {
		var h LoginHold
		if err := rows.Scan(&h.PaneID, &h.LoginID, &h.Name, &h.Since); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// AddLoginUse records one thing done with a login.
func (s *SQLite) AddLoginUse(u LoginUse) error {
	return s.inTx(func(tx *sql.Tx) error { return addLoginUse(tx, u) })
}

// LoginUses is what was done with the logins of these levels, newest first.
func (s *SQLite) LoginUses(scopes []KeyScope, limit int) ([]LoginUse, error) {
	where, args := levelWhere(scopes)
	rows, err := s.db.Query(`SELECT id, name, level, level_id, at, action, who, pane_id, workspace_id, note, device FROM login_uses WHERE `+where+` ORDER BY at DESC, id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LoginUse{}
	for rows.Next() {
		var u LoginUse
		if err := rows.Scan(&u.ID, &u.Name, &u.Scope, &u.ScopeID, &u.At, &u.Action, &u.Who, &u.PaneID, &u.WorkspaceID, &u.Note, &u.Device); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// DropLoginUses forgets what was done, and the cards made, before a time.
func (s *SQLite) DropLoginUses(before int64) error {
	_, err := s.db.Exec(`DELETE FROM login_uses WHERE at < ?`, before)
	_, errAsks := s.db.Exec(`DELETE FROM login_asks WHERE created_at < ? AND state NOT IN ('open','allowed')`, before)
	return errors.Join(err, errAsks)
}

func addLoginUse(tx *sql.Tx, u LoginUse) error {
	_, err := tx.Exec(`INSERT INTO login_uses (name, level, level_id, at, action, who, pane_id, workspace_id, note, device) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		u.Name, u.Scope, u.ScopeID, u.At, u.Action, u.Who, u.PaneID, u.WorkspaceID, u.Note, u.Device)
	return err
}
