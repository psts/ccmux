// Asks: a session wants to use a key that is marked "Ask me first", and a
// person allows it once or denies it. internal/keys owns the rules (how long
// an ask waits, how long an approval is good); this file keeps the rows, and
// makes each step that may happen only once one statement: making an ask,
// answering it, and using up an approval.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// keyAsksSchema: no value is ever in here, also not inside a command.
const keyAsksSchema = `
CREATE TABLE IF NOT EXISTS key_asks (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  pane_id      TEXT NOT NULL,
  session_id   TEXT NOT NULL, -- the runner session in the pane, '' for a terminal's
  workspace_id TEXT NOT NULL,
  who          TEXT NOT NULL, -- the session's name
  keys         TEXT NOT NULL, -- JSON: []AskedKey
  key_ids      TEXT NOT NULL, -- the same keys' numbers, as ",3,7,"
  command_hash TEXT NOT NULL, -- over the whole argument list
  command      TEXT NOT NULL, -- as a person reads it, values replaced
  cut          INTEGER NOT NULL DEFAULT 0, -- how many characters of it are left out
  logged       TEXT NOT NULL, -- as the use log has it
  state        TEXT NOT NULL, -- open, allowed, denied, used or expired
  created_at   INTEGER NOT NULL,
  answered_at  INTEGER NOT NULL DEFAULT 0,
  answered_by  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS key_asks_by_state ON key_asks (state, pane_id);
`

// The states of an ask. Allowed is an approval that waits to be used.
const (
	AskOpen    = "open"
	AskAllowed = "allowed"
	AskDenied  = "denied"
	AskUsed    = "used"
	AskExpired = "expired"
)

var (
	// ErrKeyAsks is a key that asks a person first, used or changed without.
	ErrKeyAsks = errors.New("that key asks a person first")
	// ErrAskTaken is an approval that is not there to use: another run was
	// first, or its time is up.
	ErrAskTaken = errors.New("that approval was used already, or is over")
	// ErrManyAsks is a session that has too many asks open.
	ErrManyAsks = errors.New("too many asks are waiting")
)

// AskedKey is one key of an ask, as it was then. Any change of the key ends
// the ask, so it is also how the key is now.
type AskedKey struct {
	ID int64 `json:"id"`
	KeyScope
	Name string `json:"name"`
	Note string `json:"note"`
	Ask  bool   `json:"ask"`
}

// KeyAsk is one ask. An approval covers one pane, these keys and the command
// with this hash, so a run is matched on all three.
type KeyAsk struct {
	ID          int64
	PaneID      string
	SessionID   string
	WorkspaceID string
	Who         string
	Keys        []AskedKey
	CommandHash string
	Command     string
	Cut         int
	Logged      string
	State       string
	CreatedAt   int64
	AnsweredAt  int64
	AnsweredBy  string
}

const askCols = "id, pane_id, session_id, workspace_id, who, keys, command_hash, command, cut, logged, state, created_at, answered_at, answered_by"

// migrateKeyAsk adds the mark to keys from before it: none of them asks.
// Strict, because every read of a key wants the column.
func migrateKeyAsk(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE keys ADD COLUMN ask INTEGER NOT NULL DEFAULT 0`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("migrate keys.ask: %w", err)
	}
	return nil
}

func scanAsk(row interface{ Scan(...any) error }) (KeyAsk, error) {
	var a KeyAsk
	var list string
	err := row.Scan(&a.ID, &a.PaneID, &a.SessionID, &a.WorkspaceID, &a.Who, &list, &a.CommandHash, &a.Command, &a.Cut, &a.Logged, &a.State, &a.CreatedAt, &a.AnsweredAt, &a.AnsweredBy)
	if err != nil {
		return a, err
	}
	return a, json.Unmarshal([]byte(list), &a.Keys)
}

func scanAsks(rows *sql.Rows) ([]KeyAsk, error) {
	defer rows.Close()
	out := []KeyAsk{}
	for rows.Next() {
		a, err := scanAsk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// askIDs is the numbers of an ask's keys, in one order whatever order they
// were named in.
func askIDs(list []AskedKey) string {
	ids := make([]int64, 0, len(list))
	for _, k := range list {
		ids = append(ids, k.ID)
	}
	slices.Sort(ids)
	var b strings.Builder
	b.WriteString(",")
	for _, id := range ids {
		b.WriteString(strconv.FormatInt(id, 10) + ",")
	}
	return b.String()
}

// FindOrAddKeyAsk is the ask a run belongs to: the open, allowed or (since
// deniedAfter) denied one for the same pane, keys and command, else a new
// open one. fresh says it is new. The insert and its condition are one
// statement, so two runs at the same time share one ask. A pane with
// maxOpen open asks gets ErrManyAsks for another.
func (s *SQLite) FindOrAddKeyAsk(a KeyAsk, deniedAfter int64, maxOpen int) (found KeyAsk, fresh bool, err error) {
	list, err := json.Marshal(a.Keys)
	if err != nil {
		return found, false, err
	}
	const same = `pane_id=? AND key_ids=? AND command_hash=? AND (state IN ('open','allowed') OR (state='denied' AND answered_at>?))`
	match := []any{a.PaneID, askIDs(a.Keys), a.CommandHash, deniedAfter}
	err = s.inTx(func(tx *sql.Tx) error {
		row := []any{a.PaneID, a.SessionID, a.WorkspaceID, a.Who, string(list), askIDs(a.Keys), a.CommandHash, a.Command, a.Cut, a.Logged, a.CreatedAt}
		res, err := tx.Exec(`INSERT INTO key_asks (pane_id, session_id, workspace_id, who, keys, key_ids, command_hash, command, cut, logged, created_at, state)
SELECT ?,?,?,?,?,?,?,?,?,?,?,'open' WHERE NOT EXISTS (SELECT 1 FROM key_asks WHERE `+same+`)
AND (SELECT COUNT(*) FROM key_asks WHERE state='open' AND pane_id=?) < ?`, append(append(row, match...), a.PaneID, maxOpen)...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		fresh = n == 1
		found, err = scanAsk(tx.QueryRow(`SELECT `+askCols+` FROM key_asks WHERE `+same+` ORDER BY id DESC LIMIT 1`, match...))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrManyAsks
		}
		if err != nil || !fresh {
			return err
		}
		return logAsk(tx, found, KeyUse{At: a.CreatedAt, Action: KeyAsked, Who: a.Who})
	})
	return found, fresh, err
}

// logAsk records one step of an ask, once for each of its keys.
func logAsk(tx *sql.Tx, a KeyAsk, use KeyUse) error {
	use.WorkspaceID, use.Command = a.WorkspaceID, a.Logged
	for _, k := range a.Keys {
		use.Name, use.KeyScope = k.Name, k.KeyScope
		if err := addKeyUse(tx, use); err != nil {
			return err
		}
	}
	return nil
}

// AnswerKeyAsk allows or denies an open ask, and records it with use's who,
// device and action. The first answer counts: later ones find it no longer
// open, and answered is false. An ask that is not there is sql.ErrNoRows.
func (s *SQLite) AnswerKeyAsk(id int64, state string, use KeyUse) (a KeyAsk, answered bool, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE key_asks SET state=?, answered_at=?, answered_by=? WHERE id=? AND state='open'`, state, use.At, use.Who, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if a, err = scanAsk(tx.QueryRow(`SELECT `+askCols+` FROM key_asks WHERE id=?`, id)); err != nil || n == 0 {
			return err
		}
		answered = true
		return logAsk(tx, a, use)
	})
	return a, answered, err
}

// takeAsk uses an approval up, in the transaction that hands out its keys.
func takeAsk(tx *sql.Tx, id, allowedAfter int64) error {
	res, err := tx.Exec(`UPDATE key_asks SET state='used' WHERE id=? AND state='allowed' AND answered_at>?`, id, allowedAfter)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrAskTaken)
	}
	return nil
}

// OpenKeyAsks is every ask that waits for a person, oldest first.
func (s *SQLite) OpenKeyAsks() ([]KeyAsk, error) {
	rows, err := s.db.Query(`SELECT ` + askCols + ` FROM key_asks WHERE state='open' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return scanAsks(rows)
}

// ExpireKeyAsks ends the asks nobody answered since openBefore and the
// approvals nobody used since allowedBefore. It says how many it ended.
func (s *SQLite) ExpireKeyAsks(openBefore, allowedBefore, at int64) (n int, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		n, err = endAsks(tx, at, `(state='open' AND created_at<=?) OR (state='allowed' AND answered_at<=?)`, openBefore, allowedBefore)
		return err
	})
	return n, err
}

// endKeyAsks ends every ask and approval that a key is part of: the key was
// changed or deleted, so what a person saw is no longer what is used.
func endKeyAsks(tx *sql.Tx, keyID, at int64) error {
	_, err := endAsks(tx, at, `state IN ('open','allowed') AND instr(key_ids, ?) > 0`, fmt.Sprintf(",%d,", keyID))
	return err
}

func endAsks(tx *sql.Tx, at int64, where string, args ...any) (int, error) {
	rows, err := tx.Query(`UPDATE key_asks SET state='expired' WHERE `+where+` RETURNING `+askCols, args...)
	if err != nil {
		return 0, err
	}
	ended, err := scanAsks(rows)
	if err != nil {
		return 0, err
	}
	for _, a := range ended {
		if err := logAsk(tx, a, KeyUse{At: at, Action: KeyExpired, Who: a.Who}); err != nil {
			return 0, err
		}
	}
	return len(ended), nil
}
