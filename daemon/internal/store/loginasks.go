// Cards for saved logins: a session wants a login that needs a person
// first. One kind asks a person to log in on the site (the login ran out and
// ccmux could not log in again by itself); the other asks whether the
// session may use a login marked "Ask me first". internal/logins owns the
// rules (how long a card waits, how long a yes is good); this file keeps the
// rows, and makes each step that may happen only once one statement.
package store

import (
	"database/sql"
	"errors"
)

// loginAsksSchema: a card is a row, so it outlives a restart of the daemon.
const loginAsksSchema = `
CREATE TABLE IF NOT EXISTS login_asks (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  login_id     TEXT NOT NULL,
  name         TEXT NOT NULL,
  level        TEXT NOT NULL,
  level_id     TEXT NOT NULL,
  address      TEXT NOT NULL, -- the site, as it was when the card was made
  kind         TEXT NOT NULL, -- login: a person logs in; use: a person allows the use
  pane_id      TEXT NOT NULL,
  session_id   TEXT NOT NULL, -- the runner session in the pane, '' for a terminal's
  workspace_id TEXT NOT NULL,
  who          TEXT NOT NULL, -- the session's name
  why          TEXT NOT NULL DEFAULT '', -- the session's reason, and why a person is needed
  state        TEXT NOT NULL, -- open, allowed, denied, used or expired
  created_at   INTEGER NOT NULL,
  answered_at  INTEGER NOT NULL DEFAULT 0,
  answered_by  TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS login_asks_by_state ON login_asks (state, pane_id);
`

// The kinds of a card.
const (
	LoginAskLogin = "login" // a person logs in on the site
	LoginAskUse   = "use"   // a person allows this session's use
)

// LoginAsk is one card. Its states are an ask's (keyasks.go): allowed is a
// yes that waits to be used, which for a card of kind login means a person
// logged in and said so.
type LoginAsk struct {
	ID      int64
	LoginID string
	Name    string
	KeyScope
	Address     string
	Kind        string
	PaneID      string
	SessionID   string
	WorkspaceID string
	Who         string
	Why         string
	State       string
	CreatedAt   int64
	AnsweredAt  int64
	AnsweredBy  string
}

const loginAskCols = "id, login_id, name, level, level_id, address, kind, pane_id, session_id, workspace_id, who, why, state, created_at, answered_at, answered_by"

func scanLoginAsk(row interface{ Scan(...any) error }) (LoginAsk, error) {
	var a LoginAsk
	err := row.Scan(&a.ID, &a.LoginID, &a.Name, &a.Scope, &a.ScopeID, &a.Address, &a.Kind, &a.PaneID, &a.SessionID, &a.WorkspaceID, &a.Who, &a.Why, &a.State, &a.CreatedAt, &a.AnsweredAt, &a.AnsweredBy)
	return a, err
}

func scanLoginAsks(rows *sql.Rows) ([]LoginAsk, error) {
	defer rows.Close()
	out := []LoginAsk{}
	for rows.Next() {
		a, err := scanLoginAsk(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// FindOrAddLoginAsk is the card a session's request belongs to: the open,
// allowed or (since deniedAfter) denied one of the same pane, login and
// kind, else a new open one. fresh says it is new. The insert and its
// condition are one statement, so two requests at the same time share one
// card. A pane with maxOpen open cards gets ErrManyAsks for another.
func (s *SQLite) FindOrAddLoginAsk(a LoginAsk, deniedAfter int64, maxOpen int) (found LoginAsk, fresh bool, err error) {
	const same = `pane_id=? AND login_id=? AND kind=? AND (state IN ('open','allowed') OR (state='denied' AND answered_at>?))`
	match := []any{a.PaneID, a.LoginID, a.Kind, deniedAfter}
	err = s.inTx(func(tx *sql.Tx) error {
		row := []any{a.LoginID, a.Name, a.Scope, a.ScopeID, a.Address, a.Kind, a.PaneID, a.SessionID, a.WorkspaceID, a.Who, a.Why, a.CreatedAt}
		res, err := tx.Exec(`INSERT INTO login_asks (login_id, name, level, level_id, address, kind, pane_id, session_id, workspace_id, who, why, created_at, state)
SELECT ?,?,?,?,?,?,?,?,?,?,?,?,'open' WHERE NOT EXISTS (SELECT 1 FROM login_asks WHERE `+same+`)
AND (SELECT COUNT(*) FROM login_asks WHERE state='open' AND pane_id=?) < ?`, append(append(row, match...), a.PaneID, maxOpen)...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		fresh = n == 1
		found, err = scanLoginAsk(tx.QueryRow(`SELECT `+loginAskCols+` FROM login_asks WHERE `+same+` ORDER BY id DESC LIMIT 1`, match...))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrManyAsks
		}
		if err != nil || !fresh {
			return err
		}
		return logLoginAsk(tx, found, LoginUse{At: a.CreatedAt, Action: LoginAsked, Who: a.Who})
	})
	return found, fresh, err
}

// logLoginAsk records one step of a card.
func logLoginAsk(tx *sql.Tx, a LoginAsk, use LoginUse) error {
	use.Name, use.KeyScope, use.PaneID, use.WorkspaceID, use.Note = a.Name, a.KeyScope, a.PaneID, a.WorkspaceID, a.Why
	return addLoginUse(tx, use)
}

// LoginAsk is one card by its number; sql.ErrNoRows for none.
func (s *SQLite) LoginAsk(id int64) (LoginAsk, error) {
	return scanLoginAsk(s.db.QueryRow(`SELECT `+loginAskCols+` FROM login_asks WHERE id=?`, id))
}

// AnswerLoginAsk answers an open card with state, and records it with use's
// who, device and action. The first answer counts: later ones find it no
// longer open, and answered is false. A card that is not there is
// sql.ErrNoRows.
func (s *SQLite) AnswerLoginAsk(id int64, state string, use LoginUse) (a LoginAsk, answered bool, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE login_asks SET state=?, answered_at=?, answered_by=? WHERE id=? AND state='open'`, state, use.At, use.Who, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if a, err = scanLoginAsk(tx.QueryRow(`SELECT `+loginAskCols+` FROM login_asks WHERE id=?`, id)); err != nil || n == 0 {
			return err
		}
		answered = true
		if state == AskAllowed && a.Kind == LoginAskLogin {
			use.Action = LoginDone // the yes of a card that asked a person to log in
		}
		return logLoginAsk(tx, a, use)
	})
	return a, answered, err
}

// takeLoginAsk uses up a person's yes for a pane and a login, in the
// transaction that makes the hold: every yes of the pane for the login goes,
// so one yes is one hold.
func takeLoginAsk(tx *sql.Tx, paneID, loginID string, allowedAfter int64) error {
	res, err := tx.Exec(`UPDATE login_asks SET state='used' WHERE pane_id=? AND login_id=? AND state='allowed' AND answered_at>?`, paneID, loginID, allowedAfter)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrLoginAsks)
	}
	return nil
}

// OpenLoginAsks is every card that waits for a person, oldest first.
func (s *SQLite) OpenLoginAsks() ([]LoginAsk, error) {
	rows, err := s.db.Query(`SELECT ` + loginAskCols + ` FROM login_asks WHERE state='open' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	return scanLoginAsks(rows)
}

// ExpireLoginAsks ends the cards nobody answered since openBefore and the
// yeses nobody used since allowedBefore. It says how many it ended.
func (s *SQLite) ExpireLoginAsks(openBefore, allowedBefore, at int64) (n int, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		n, err = endLoginAsksWhere(tx, at, `(state='open' AND created_at<=?) OR (state='allowed' AND answered_at<=?)`, openBefore, allowedBefore)
		return err
	})
	return n, err
}

// EndPaneLoginAsks ends the cards of a pane whose session is gone, and
// drops what it held. It says whether anything changed.
func (s *SQLite) EndPaneLoginAsks(paneID string, at int64) (changed bool, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		n, err := endLoginAsksWhere(tx, at, `state IN ('open','allowed') AND pane_id=?`, paneID)
		if err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM login_holds WHERE pane_id=?`, paneID)
		if err != nil {
			return err
		}
		dropped, err := res.RowsAffected()
		changed = n > 0 || dropped > 0
		return err
	})
	return changed, err
}

// EndLoginYes ends a pane's unused yes of one kind for a login.
func (s *SQLite) EndLoginYes(paneID, loginID, kind string, at int64) error {
	return s.inTx(func(tx *sql.Tx) error {
		_, err := endLoginAsksWhere(tx, at, `state='allowed' AND pane_id=? AND login_id=? AND kind=?`, paneID, loginID, kind)
		return err
	})
}

// endLoginAsks ends every card and yes of a login: it was changed or
// deleted, so what a person saw is no longer what is used.
func endLoginAsks(tx *sql.Tx, loginID string, at int64) error {
	_, err := endLoginAsksWhere(tx, at, `state IN ('open','allowed') AND login_id=?`, loginID)
	return err
}

func endLoginAsksWhere(tx *sql.Tx, at int64, where string, args ...any) (int, error) {
	rows, err := tx.Query(`UPDATE login_asks SET state='expired' WHERE `+where+` RETURNING `+loginAskCols, args...)
	if err != nil {
		return 0, err
	}
	ended, err := scanLoginAsks(rows)
	if err != nil {
		return 0, err
	}
	for _, a := range ended {
		if err := logLoginAsk(tx, a, LoginUse{At: at, Action: LoginExpired, Who: a.Who}); err != nil {
			return 0, err
		}
	}
	return len(ended), nil
}
