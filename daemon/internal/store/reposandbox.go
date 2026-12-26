package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"ccmux.dev/ccmuxd/internal/walls"
)

const repoSandboxSchema = `
CREATE TABLE IF NOT EXISTS repo_sandbox (
  repo_key TEXT PRIMARY KEY,
  policy_json TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);
`

// RepoSandbox returns the saved per-repo sandbox policy for repoKey. When no
// row exists it returns walls.DefaultRepoPolicy(), false, nil. Read or parse
// errors are returned verbatim and never fall back to defaults.
func (s *SQLite) RepoSandbox(repoKey string) (walls.RepoPolicy, bool, error) {
	if repoKey == "" {
		return walls.DefaultRepoPolicy(), false, nil
	}
	var raw string
	err := s.db.QueryRow(`SELECT policy_json FROM repo_sandbox WHERE repo_key=?`, repoKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return walls.DefaultRepoPolicy(), false, nil
	}
	if err != nil {
		return walls.RepoPolicy{}, false, fmt.Errorf("read repo_sandbox %q: %w", repoKey, err)
	}
	var p walls.RepoPolicy
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return walls.RepoPolicy{}, false, fmt.Errorf("decode repo_sandbox %q: %w", repoKey, err)
	}
	p.Normalize()
	if err := p.Validate(); err != nil {
		return walls.RepoPolicy{}, false, fmt.Errorf("invalid stored repo_sandbox %q: %w", repoKey, err)
	}
	return p, true, nil
}

// SetRepoSandbox validates and stores the per-repo sandbox policy for repoKey.
func (s *SQLite) SetRepoSandbox(repoKey string, p walls.RepoPolicy) error {
	if repoKey == "" {
		return fmt.Errorf("%w: repo key is required", walls.ErrBadSettings)
	}
	p.Normalize()
	if err := p.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO repo_sandbox (repo_key, policy_json, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(repo_key) DO UPDATE SET policy_json=excluded.policy_json, updated_at=excluded.updated_at`,
		repoKey, string(raw), time.Now().UnixMilli(),
	)
	return err
}
