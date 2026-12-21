// API keys that sessions may use, at three levels: one repo, one window (a
// sidebar group), or everywhere. Keys are shared: one belongs to its level,
// never to the person who added it. internal/keys owns the rules; this file
// only keeps the rows, and the record of what was done with each key.
//
// The values are stored as they are. This file's database is 0600 in the
// daemon's config folder, which the sandbox's walls hide
// (cmd/ccmuxd/sandbox.go secrets).
package store

import (
	"database/sql"
	"errors"
	"strings"
)

// keysSchema: keys holds one row per key, key_uses what was done with them.
// A use names its key by name and level, not by row, so the record stands
// when the key is deleted.
const keysSchema = `
CREATE TABLE IF NOT EXISTS keys (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  scope        TEXT NOT NULL, -- repo, window or global
  scope_id     TEXT NOT NULL, -- the repo's main folder, the window's id, '' for global
  name         TEXT NOT NULL,
  note         TEXT NOT NULL DEFAULT '',
  value        TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  last_used_at INTEGER NOT NULL DEFAULT 0,
  ask          INTEGER NOT NULL DEFAULT 0, -- 1: a person allows each use (keyasks.go)
  UNIQUE (scope, scope_id, name)
);
CREATE TABLE IF NOT EXISTS key_uses (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  name         TEXT NOT NULL,
  scope        TEXT NOT NULL,
  scope_id     TEXT NOT NULL,
  at           INTEGER NOT NULL,
  action       TEXT NOT NULL, -- one of the constants below
  who          TEXT NOT NULL DEFAULT '',
  workspace_id TEXT NOT NULL DEFAULT '',
  command      TEXT NOT NULL DEFAULT '',
  device       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS key_uses_by_at ON key_uses (at);
`

// The levels of a key.
const (
	KeyRepo   = "repo"
	KeyWindow = "window"
	KeyGlobal = "global"
)

// What a use row says was done.
const (
	KeyAdded   = "added"
	KeyChanged = "changed"
	KeyDeleted = "deleted"
	KeyUsed    = "used"
	// A key was marked "Ask me first", or no longer is.
	KeyAskOn  = "ask-on"
	KeyAskOff = "ask-off"
	// The steps of an ask (keyasks.go).
	KeyAsked   = "asked"
	KeyAllowed = "allowed"
	KeyDenied  = "denied"
	KeyExpired = "expired"
	KeyCopied  = "copied" // by a person on the page, after a passkey
	KeyShown   = "shown"  // the same
)

// ErrKeyTaken is a second key of one name on one level.
var ErrKeyTaken = errors.New("a key of that name is there already")

// Secret is a key's value. Printed, logged or written as JSON it is
// "[hidden]": only string(s) gives it up, so every place that does can be
// found.
type Secret string

func (Secret) String() string               { return "[hidden]" }
func (Secret) GoString() string             { return "[hidden]" }
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"[hidden]"`), nil }

// KeyScope is one level's one place: a repo by its main folder
// (todos.Keys), a window by its id, or everywhere ("").
type KeyScope struct {
	Scope   string `json:"scope"`
	ScopeID string `json:"scopeId"`
}

// Key is one key, without its value. Times are unix milliseconds;
// LastUsedAt is 0 for one that was never used.
type Key struct {
	ID int64 `json:"id"`
	KeyScope
	Name       string `json:"name"`
	Note       string `json:"note"`
	Ask        bool   `json:"ask"` // a person allows each use
	CreatedAt  int64  `json:"createdAt"`
	UpdatedAt  int64  `json:"updatedAt"`
	LastUsedAt int64  `json:"lastUsedAt"`
}

// KeyValue is a key's value with the name it goes by.
type KeyValue struct {
	Name  string
	Value Secret
}

// KeyUse is one thing done with a key. Who is a person's login or a
// session's name; Device is where a person copied or showed it.
type KeyUse struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	KeyScope
	At          int64  `json:"at"`
	Action      string `json:"action"`
	Who         string `json:"who"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	Command     string `json:"command,omitempty"`
	Device      string `json:"device,omitempty"`
}

const keyCols = "id, scope, scope_id, name, note, ask, created_at, updated_at, last_used_at"

// scopeWhere is the condition that holds for the rows of scopes, and its
// arguments.
func scopeWhere(scopes []KeyScope) (string, []any) {
	parts, args := make([]string, 0, len(scopes)), make([]any, 0, 2*len(scopes))
	for _, s := range scopes {
		parts = append(parts, "(scope=? AND scope_id=?)")
		args = append(args, s.Scope, s.ScopeID)
	}
	if len(parts) == 0 {
		return "0", nil
	}
	return strings.Join(parts, " OR "), args
}

// Keys is every key of these levels, by name.
func (s *SQLite) Keys(scopes []KeyScope) ([]Key, error) {
	where, args := scopeWhere(scopes)
	rows, err := s.db.Query(`SELECT `+keyCols+` FROM keys WHERE `+where+` ORDER BY name, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Key{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func scanKey(row interface{ Scan(...any) error }) (Key, error) {
	var k Key
	err := row.Scan(&k.ID, &k.Scope, &k.ScopeID, &k.Name, &k.Note, &k.Ask, &k.CreatedAt, &k.UpdatedAt, &k.LastUsedAt)
	return k, err
}

// Key is one key by its number, nil for one that is not there.
func (s *SQLite) Key(id int64) (*Key, error) {
	k, err := scanKey(s.db.QueryRow(`SELECT `+keyCols+` FROM keys WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &k, nil
}

// AddKey saves a new key and the record that use.Who added it.
func (s *SQLite) AddKey(k Key, value Secret, use KeyUse) (int64, error) {
	var id int64
	err := s.inTx(func(tx *sql.Tx) (err error) {
		id, err = addKey(tx, k, value, use)
		return err
	})
	return id, err
}

func addKey(tx *sql.Tx, k Key, value Secret, use KeyUse) (int64, error) {
	res, err := tx.Exec(`INSERT INTO keys (scope, scope_id, name, note, value, ask, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?)
ON CONFLICT(scope, scope_id, name) DO NOTHING`, k.Scope, k.ScopeID, k.Name, k.Note, string(value), k.Ask, k.CreatedAt, k.UpdatedAt)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, errors.Join(err, ErrKeyTaken)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, addKeyUse(tx, use)
}

// KeyChange is what to change of a key; nil leaves a part as it is.
// Unlocked says a person has just shown their passkey.
type KeyChange struct {
	Note     *string
	Value    *Secret
	Ask      *bool
	Unlocked bool
}

// ChangeKey changes a key, records it, and ends the asks the key is part
// of. A key that asks a person first keeps its mark and its value unless
// the change is Unlocked (ErrKeyAsks): a session that may edit keys could
// otherwise switch the asking off. That is judged on the row as it is in
// this very step. A key that is not there is sql.ErrNoRows.
func (s *SQLite) ChangeKey(id int64, c KeyChange, use KeyUse) error {
	return s.inTx(func(tx *sql.Tx) error { return changeKey(tx, id, c, use) })
}

func changeKey(tx *sql.Tx, id int64, c KeyChange, use KeyUse) error {
	if _, err := tx.Exec(`UPDATE keys SET updated_at=? WHERE id=?`, use.At, id); err != nil {
		return err
	}
	var asks bool
	if err := tx.QueryRow(`SELECT ask FROM keys WHERE id=?`, id).Scan(&asks); err != nil {
		return err
	}
	if asks && !c.Unlocked && (c.Value != nil || (c.Ask != nil && !*c.Ask)) {
		return ErrKeyAsks
	}
	if err := setKey(tx, id, c); err != nil {
		return err
	}
	if err := endKeyAsks(tx, id, use.At); err != nil {
		return err
	}
	return logChange(tx, c, asks, use)
}

func setKey(tx *sql.Tx, id int64, c KeyChange) error {
	var value *string
	if c.Value != nil {
		value = (*string)(c.Value)
	}
	_, err := tx.Exec(`UPDATE keys SET note=COALESCE(?, note), value=COALESCE(?, value), ask=COALESCE(?, ask) WHERE id=?`, c.Note, value, c.Ask, id)
	return err
}

// logChange records a change: the asking switched on or off has a row of
// its own, whatever else was changed with it.
func logChange(tx *sql.Tx, c KeyChange, asked bool, use KeyUse) error {
	if c.Note != nil || c.Value != nil {
		if err := addKeyUse(tx, use); err != nil {
			return err
		}
	}
	if c.Ask == nil || *c.Ask == asked {
		return nil
	}
	use.Action = KeyAskOff
	if *c.Ask {
		use.Action = KeyAskOn
	}
	return addKeyUse(tx, use)
}

// DeleteKey removes a key, ends the asks it is part of, and records it.
// What was done with it stays.
func (s *SQLite) DeleteKey(id int64, use KeyUse) error {
	return s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM keys WHERE id=?`, id); err != nil {
			return err
		}
		if err := endKeyAsks(tx, id, use.At); err != nil {
			return err
		}
		return addKeyUse(tx, use)
	})
}

// Approval is a person's yes to one ask, given after a time.
type Approval struct{ AskID, After int64 }

// UseKeys hands out the values of these keys and records one use of each,
// with use's who, where and command: what could not be recorded is not
// handed out. yes is the approval for exactly these keys, which is used up
// in the same step (ErrAskTaken when it cannot be); without one a key that
// asks a person first refuses them all (ErrKeyAsks). A key that went away
// meanwhile is sql.ErrNoRows.
func (s *SQLite) UseKeys(list []Key, yes *Approval, use KeyUse) ([]KeyValue, error) {
	var out []KeyValue
	err := s.inTx(func(tx *sql.Tx) error {
		if yes != nil {
			if err := takeAsk(tx, yes.AskID, yes.After); err != nil {
				return err
			}
		}
		for _, k := range list {
			v, err := useKey(tx, k, yes != nil, use)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// useKey hands out one value. The write is first: a transaction that reads
// and then writes can be refused when another write lands in between.
func useKey(tx *sql.Tx, k Key, allowed bool, use KeyUse) (KeyValue, error) {
	if _, err := tx.Exec(`UPDATE keys SET last_used_at=? WHERE id=?`, use.At, k.ID); err != nil {
		return KeyValue{}, err
	}
	var value string
	var asks bool
	if err := tx.QueryRow(`SELECT value, ask FROM keys WHERE id=?`, k.ID).Scan(&value, &asks); err != nil {
		return KeyValue{}, err
	}
	if asks && !allowed {
		return KeyValue{}, ErrKeyAsks
	}
	use.Name, use.KeyScope, use.Action = k.Name, k.KeyScope, KeyUsed
	return KeyValue{Name: k.Name, Value: Secret(value)}, addKeyUse(tx, use)
}

// RevealKey hands a person one key's value, with use as the record of it.
// The record is written first and in the same step: what could not be
// recorded is not handed out. It is no use by a session, so when the key was
// last used stays. A key that went away meanwhile is sql.ErrNoRows.
func (s *SQLite) RevealKey(id int64, use KeyUse) (Secret, error) {
	var value string
	err := s.inTx(func(tx *sql.Tx) error {
		if err := addKeyUse(tx, use); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT value FROM keys WHERE id=?`, id).Scan(&value)
	})
	if err != nil {
		return "", err
	}
	return Secret(value), nil
}

// KeyValues is every key's value, of every level: what must never be
// written down (a logged command, a memory note).
func (s *SQLite) KeyValues() ([]KeyValue, error) {
	rows, err := s.db.Query(`SELECT name, value FROM keys ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeyValue
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			return nil, err
		}
		out = append(out, KeyValue{Name: name, Value: Secret(value)})
	}
	return out, rows.Err()
}

// KeyUses is what was done with the keys of these levels, newest first.
func (s *SQLite) KeyUses(scopes []KeyScope, limit int) ([]KeyUse, error) {
	where, args := scopeWhere(scopes)
	rows, err := s.db.Query(`SELECT id, name, scope, scope_id, at, action, who, workspace_id, command, device FROM key_uses WHERE `+where+` ORDER BY at DESC, id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []KeyUse{}
	for rows.Next() {
		var u KeyUse
		if err := rows.Scan(&u.ID, &u.Name, &u.Scope, &u.ScopeID, &u.At, &u.Action, &u.Who, &u.WorkspaceID, &u.Command, &u.Device); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// DropKeyUses forgets what was done, and the asks made, before a time.
func (s *SQLite) DropKeyUses(before int64) error {
	_, err := s.db.Exec(`DELETE FROM key_uses WHERE at < ?`, before)
	_, errAsks := s.db.Exec(`DELETE FROM key_asks WHERE created_at < ?`, before)
	return errors.Join(err, errAsks)
}

// WindowHasKeys says whether a window has keys of its own, which is why an
// empty one is kept: its keys could not be reached without it.
func (s *SQLite) WindowHasKeys(windowID string) (bool, error) {
	var has bool
	err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM keys WHERE scope=? AND scope_id=?)`, KeyWindow, windowID).Scan(&has)
	return has, err
}

func addKeyUse(tx *sql.Tx, u KeyUse) error {
	_, err := tx.Exec(`INSERT INTO key_uses (name, scope, scope_id, at, action, who, workspace_id, command, device) VALUES (?,?,?,?,?,?,?,?,?)`,
		u.Name, u.Scope, u.ScopeID, u.At, u.Action, u.Who, u.WorkspaceID, u.Command, u.Device)
	return err
}

// inTx runs work in one transaction, which stands only when work said nil.
func (s *SQLite) inTx(work func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := work(tx); err != nil {
		return err
	}
	return tx.Commit()
}
