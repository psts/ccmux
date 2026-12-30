// Public shares: a dev hostname that answers on the open internet for a day
// (internal/publicshare owns the rules; this file only keeps the rows).
//
// A row outlives its share: ended_at is set the moment nobody may visit any
// more, and the row goes only when its tailnet node is confirmed removed, so
// a daemon that stops halfway finishes the removal at its next start.
//
// The secret is stored as it is, like the keys' values (keys.go): the
// database is 0600 in a folder the sandbox's walls hide.
package store

import "errors"

const publicSharesSchema = `
CREATE TABLE IF NOT EXISTS public_shares (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace_id TEXT NOT NULL,
  name         TEXT NOT NULL,           -- the saved hostname it shares
  port         INTEGER NOT NULL,        -- that hostname's port when it was shared
  node         TEXT NOT NULL UNIQUE,    -- the random public label, used once
  secret       TEXT NOT NULL,
  created_by   TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL,
  ended_at     INTEGER NOT NULL DEFAULT 0 -- 0 = open
);
CREATE UNIQUE INDEX IF NOT EXISTS public_shares_one_open ON public_shares (workspace_id, name) WHERE ended_at = 0;
`

// ErrShareOpen is a second open share of one hostname.
var ErrShareOpen = errors.New("this name is public already")

// PublicShare is one share. Times are unix milliseconds.
type PublicShare struct {
	ID          int64
	WorkspaceID string
	Name        string
	Port        int
	Node        string
	Secret      Secret
	CreatedBy   string
	CreatedAt   int64
	ExpiresAt   int64
	EndedAt     int64
}

// AddPublicShare saves a new open share and returns it with its id.
func (s *SQLite) AddPublicShare(p PublicShare) (PublicShare, error) {
	res, err := s.db.Exec(`INSERT INTO public_shares (workspace_id, name, port, node, secret, created_by, created_at, expires_at) VALUES (?,?,?,?,?,?,?,?)`,
		p.WorkspaceID, p.Name, p.Port, p.Node, string(p.Secret), p.CreatedBy, p.CreatedAt, p.ExpiresAt)
	if isSQLiteUniqueErr(err) {
		return PublicShare{}, ErrShareOpen
	}
	if err != nil {
		return PublicShare{}, err
	}
	p.ID, err = res.LastInsertId()
	return p, err
}

// PublicShares is every share whose node is not confirmed removed, oldest
// first: the open ones and the ended ones that are still being cleared up.
func (s *SQLite) PublicShares() ([]PublicShare, error) {
	rows, err := s.db.Query(`SELECT id, workspace_id, name, port, node, secret, created_by, created_at, expires_at, ended_at FROM public_shares ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PublicShare{}
	for rows.Next() {
		var p PublicShare
		if err := rows.Scan(&p.ID, &p.WorkspaceID, &p.Name, &p.Port, &p.Node, (*string)(&p.Secret), &p.CreatedBy, &p.CreatedAt, &p.ExpiresAt, &p.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// EndPublicShare closes a share. One that is closed already keeps its time.
func (s *SQLite) EndPublicShare(id, at int64) error {
	_, err := s.db.Exec(`UPDATE public_shares SET ended_at=? WHERE id=? AND ended_at=0`, at, id)
	return err
}

// DeletePublicShare drops the row of a share that has ended. An open one stays.
func (s *SQLite) DeletePublicShare(id int64) error {
	_, err := s.db.Exec(`DELETE FROM public_shares WHERE id=? AND ended_at<>0`, id)
	return err
}
