// Passkeys: the devices each person has registered to copy or show a stored
// key with. internal/passkeys owns the rules; this file only keeps the rows.
// A row holds no secret: a passkey's private half never leaves its device.
package store

import (
	"database/sql"
	"errors"
)

const passkeysSchema = `
CREATE TABLE IF NOT EXISTS passkeys (
  id           TEXT PRIMARY KEY,       -- the credential's id, base64url
  login        TEXT NOT NULL,
  label        TEXT NOT NULL,          -- what its person calls the device
  credential   TEXT NOT NULL,          -- JSON: the public key, the sign count and what else the library checks
  created_at   INTEGER NOT NULL,
  last_used_at INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS passkeys_by_login ON passkeys (login);
`

// ErrPasskeyTaken is a credential that is registered already.
var ErrPasskeyTaken = errors.New("that passkey is registered already")

// Passkey is one registered device of one person. Times are unix
// milliseconds; LastUsedAt is 0 for one that was never used.
type Passkey struct {
	ID         string `json:"id"`
	Login      string `json:"-"`
	Label      string `json:"label"`
	Credential []byte `json:"-"`
	CreatedAt  int64  `json:"createdAt"`
	LastUsedAt int64  `json:"lastUsedAt"`
}

// Passkeys is one person's passkeys, oldest first.
func (s *SQLite) Passkeys(login string) ([]Passkey, error) {
	rows, err := s.db.Query(`SELECT id, login, label, credential, created_at, last_used_at FROM passkeys WHERE login=? ORDER BY created_at, id`, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Passkey{}
	for rows.Next() {
		var p Passkey
		if err := rows.Scan(&p.ID, &p.Login, &p.Label, &p.Credential, &p.CreatedAt, &p.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AddPasskey saves a new passkey. One that is there already, whoever's it
// is, is ErrPasskeyTaken and stays as it was.
func (s *SQLite) AddPasskey(p Passkey) error {
	res, err := s.db.Exec(`INSERT INTO passkeys (id, login, label, credential, created_at) VALUES (?,?,?,?,?) ON CONFLICT(id) DO NOTHING`,
		p.ID, p.Login, p.Label, string(p.Credential), p.CreatedAt)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, ErrPasskeyTaken)
	}
	return nil
}

// PasskeyUsed saves what a touch changed: the sign count in the credential,
// and when it was. One that went away meanwhile is sql.ErrNoRows.
func (s *SQLite) PasskeyUsed(p Passkey) error {
	res, err := s.db.Exec(`UPDATE passkeys SET credential=?, last_used_at=? WHERE id=? AND login=?`, string(p.Credential), p.LastUsedAt, p.ID, p.Login)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, sql.ErrNoRows)
	}
	return nil
}

// DeletePasskeys removes one of a person's passkeys, or with no id all of
// them, and says how many went.
func (s *SQLite) DeletePasskeys(login, id string) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM passkeys WHERE login=? AND (?='' OR id=?)`, login, id, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
