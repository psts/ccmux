package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const tunnelsSchema = `
CREATE TABLE IF NOT EXISTS tunnels (
  id TEXT PRIMARY KEY,
  name TEXT UNIQUE NOT NULL,
  ssh_target TEXT NOT NULL,
  remote_host TEXT NOT NULL,
  remote_port INTEGER NOT NULL,
  local_port INTEGER UNIQUE NOT NULL,
  auto_start INTEGER NOT NULL DEFAULT 0,
  scopes_json TEXT NOT NULL DEFAULT '[]',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
`

const (
	TunnelScopeRepo   = "repo"
	TunnelScopeWindow = "window"
)

var (
	// ErrBadTunnel marks invalid tunnel fields (validation failures).
	ErrBadTunnel = errors.New("invalid tunnel")
	// ErrTunnelNotFound marks a missing tunnel id.
	ErrTunnelNotFound = errors.New("tunnel not found")
	// ErrTunnelConflict marks a duplicate tunnel name or local port.
	ErrTunnelConflict = errors.New("tunnel name or local port already in use")
)

// TunnelScope authorizes a repo (by canonical main repo path) or a ccmux
// window (by window ID) to reach a host-managed SSH tunnel's local port.
type TunnelScope struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// Tunnel is a host-managed SSH local port-forwarding definition owned by
// ccmuxd outside any sandbox.
type Tunnel struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	SSHTarget  string        `json:"sshTarget"`
	RemoteHost string        `json:"remoteHost"`
	RemotePort int           `json:"remotePort"`
	LocalPort  int           `json:"localPort"`
	AutoStart  bool          `json:"autoStart"`
	Scopes     []TunnelScope `json:"scopes"`
	CreatedAt  int64         `json:"createdAt"`
	UpdatedAt  int64         `json:"updatedAt"`
}

// Matches reports whether the tunnel is authorized for repoKey or windowID.
// A tunnel with no scopes matches nothing (fail closed).
func (t Tunnel) Matches(repoKey, windowID string) bool {
	for _, sc := range t.Scopes {
		if sc.Kind == TunnelScopeRepo && repoKey != "" && sc.Value == repoKey {
			return true
		}
		if sc.Kind == TunnelScopeWindow && windowID != "" && sc.Value == windowID {
			return true
		}
	}
	return false
}

// NormalizeAndValidate trims and canonicalizes safe fields and rejects any
// invalid values, including SSH option injection or control characters.
func (t *Tunnel) NormalizeAndValidate() error {
	t.Name = strings.TrimSpace(t.Name)
	if err := validateTunnelName(t.Name); err != nil {
		return err
	}
	if err := validateSSHTarget(t.SSHTarget); err != nil {
		return err
	}
	if err := validateRemoteHost(t.RemoteHost); err != nil {
		return err
	}
	if err := validateTunnelPorts(t.RemotePort, t.LocalPort); err != nil {
		return err
	}
	scopes, err := normalizeTunnelScopes(t.Scopes)
	if err != nil {
		return err
	}
	t.Scopes = scopes
	return nil
}

func validateTunnelName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: name is required", ErrBadTunnel)
	}
	if len(name) > 80 {
		return fmt.Errorf("%w: name must be at most 80 characters", ErrBadTunnel)
	}
	if hasControlChar(name) {
		return fmt.Errorf("%w: name must not contain control characters", ErrBadTunnel)
	}
	return nil
}

func validateSSHTarget(target string) error {
	if target == "" {
		return fmt.Errorf("%w: sshTarget is required", ErrBadTunnel)
	}
	if strings.HasPrefix(target, "-") {
		return fmt.Errorf("%w: sshTarget must not start with '-'", ErrBadTunnel)
	}
	if !isSafeHostChars(target, true) {
		return fmt.Errorf("%w: sshTarget contains invalid or unsafe characters", ErrBadTunnel)
	}
	return validateSSHTargetAt(target)
}

func validateSSHTargetAt(target string) error {
	if !strings.Contains(target, "@") {
		return nil
	}
	user, host, ok := strings.Cut(target, "@")
	if !ok || user == "" || host == "" || strings.Contains(host, "@") {
		return fmt.Errorf("%w: sshTarget must be host or user@host", ErrBadTunnel)
	}
	if strings.HasPrefix(host, "-") {
		return fmt.Errorf("%w: sshTarget host must not start with '-'", ErrBadTunnel)
	}
	return nil
}

func validateRemoteHost(host string) error {
	if host == "" {
		return fmt.Errorf("%w: remoteHost is required", ErrBadTunnel)
	}
	if strings.HasPrefix(host, "-") {
		return fmt.Errorf("%w: remoteHost must not start with '-'", ErrBadTunnel)
	}
	if !isSafeHostChars(host, false) {
		return fmt.Errorf("%w: remoteHost contains invalid or unsafe characters", ErrBadTunnel)
	}
	return nil
}

func validateTunnelPorts(remotePort, localPort int) error {
	if remotePort < 1 || remotePort > 65535 {
		return fmt.Errorf("%w: remotePort must be between 1 and 65535", ErrBadTunnel)
	}
	if localPort < 1024 || localPort > 65535 {
		return fmt.Errorf("%w: localPort must be between 1024 and 65535", ErrBadTunnel)
	}
	if localPort == 7900 || localPort == 7901 {
		return fmt.Errorf("%w: localPort %d is reserved by ccmuxd", ErrBadTunnel, localPort)
	}
	return nil
}

func normalizeTunnelScopes(in []TunnelScope) ([]TunnelScope, error) {
	seen := make(map[TunnelScope]bool, len(in))
	out := make([]TunnelScope, 0, len(in))
	for _, raw := range in {
		sc, err := validateTunnelScope(raw)
		if err != nil {
			return nil, err
		}
		if !seen[sc] {
			seen[sc] = true
			out = append(out, sc)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Value < out[j].Value
	})
	return out, nil
}

func validateTunnelScope(raw TunnelScope) (TunnelScope, error) {
	sc := TunnelScope{Kind: strings.TrimSpace(raw.Kind), Value: strings.TrimSpace(raw.Value)}
	if sc.Kind != TunnelScopeRepo && sc.Kind != TunnelScopeWindow {
		return TunnelScope{}, fmt.Errorf("%w: scope kind must be %q or %q", ErrBadTunnel, TunnelScopeRepo, TunnelScopeWindow)
	}
	if sc.Value == "" || hasControlChar(sc.Value) {
		return TunnelScope{}, fmt.Errorf("%w: scope value is invalid", ErrBadTunnel)
	}
	return sc, nil
}

func hasControlChar(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isSafeHostChars(s string, allowAt bool) bool {
	for i := 0; i < len(s); i++ {
		if !isSafeHostByte(s[i], allowAt) {
			return false
		}
	}
	return true
}

func isSafeHostByte(b byte, allowAt bool) bool {
	if isASCIIAlphaNum(b) {
		return true
	}
	if strings.IndexByte("._-:", b) >= 0 {
		return true
	}
	return allowAt && b == '@'
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func newTunnelID() (string, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return "tun_" + hex.EncodeToString(raw), nil
}

func isSQLiteUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func scanTunnel(scan func(...any) error) (Tunnel, error) {
	var t Tunnel
	var autoInt int
	var scopesRaw string
	err := scan(&t.ID, &t.Name, &t.SSHTarget, &t.RemoteHost, &t.RemotePort, &t.LocalPort, &autoInt, &scopesRaw, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return Tunnel{}, err
	}
	t.AutoStart = autoInt != 0
	if err := json.Unmarshal([]byte(scopesRaw), &t.Scopes); err != nil {
		return Tunnel{}, fmt.Errorf("decode tunnel %q scopes: %w", t.ID, err)
	}
	if t.Scopes == nil {
		t.Scopes = []TunnelScope{}
	}
	return t, nil
}

const tunnelCols = `id, name, ssh_target, remote_host, remote_port, local_port, auto_start, scopes_json, created_at, updated_at`

// ListTunnels returns every configured SSH tunnel, ordered by name.
func (s *SQLite) ListTunnels() ([]Tunnel, error) {
	rows, err := s.db.Query(`SELECT ` + tunnelCols + ` FROM tunnels ORDER BY lower(name), id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Tunnel{}
	for rows.Next() {
		t, err := scanTunnel(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetTunnel returns one tunnel by ID, or ErrTunnelNotFound if absent.
func (s *SQLite) GetTunnel(id string) (*Tunnel, error) {
	row := s.db.QueryRow(`SELECT `+tunnelCols+` FROM tunnels WHERE id=?`, id)
	t, err := scanTunnel(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTunnelNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// CreateTunnel validates and inserts a new tunnel definition.
func (s *SQLite) CreateTunnel(t Tunnel) (Tunnel, error) {
	if err := t.NormalizeAndValidate(); err != nil {
		return Tunnel{}, err
	}
	if t.ID == "" {
		id, err := newTunnelID()
		if err != nil {
			return Tunnel{}, err
		}
		t.ID = id
	}
	now := time.Now().UnixMilli()
	t.CreatedAt, t.UpdatedAt = now, now
	scopesJSON, err := json.Marshal(t.Scopes)
	if err != nil {
		return Tunnel{}, err
	}
	_, err = s.db.Exec(
		`INSERT INTO tunnels (`+tunnelCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Name, t.SSHTarget, t.RemoteHost, t.RemotePort, t.LocalPort, boolInt(t.AutoStart), string(scopesJSON), t.CreatedAt, t.UpdatedAt,
	)
	if isSQLiteUniqueErr(err) {
		return Tunnel{}, fmt.Errorf("%w: %v", ErrTunnelConflict, err)
	}
	return t, err
}

// UpdateTunnel validates and updates an existing tunnel by ID.
func (s *SQLite) UpdateTunnel(t Tunnel) (Tunnel, error) {
	if t.ID == "" {
		return Tunnel{}, fmt.Errorf("%w: id is required", ErrBadTunnel)
	}
	if err := t.NormalizeAndValidate(); err != nil {
		return Tunnel{}, err
	}
	existing, err := s.GetTunnel(t.ID)
	if err != nil {
		return Tunnel{}, err
	}
	t.CreatedAt = existing.CreatedAt
	t.UpdatedAt = time.Now().UnixMilli()
	scopesJSON, err := json.Marshal(t.Scopes)
	if err != nil {
		return Tunnel{}, err
	}
	res, err := s.db.Exec(
		`UPDATE tunnels SET name=?, ssh_target=?, remote_host=?, remote_port=?, local_port=?, auto_start=?, scopes_json=?, updated_at=? WHERE id=?`,
		t.Name, t.SSHTarget, t.RemoteHost, t.RemotePort, t.LocalPort, boolInt(t.AutoStart), string(scopesJSON), t.UpdatedAt, t.ID,
	)
	if isSQLiteUniqueErr(err) {
		return Tunnel{}, fmt.Errorf("%w: %v", ErrTunnelConflict, err)
	}
	if err != nil {
		return Tunnel{}, err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return Tunnel{}, ErrTunnelNotFound
	}
	return t, nil
}

// DeleteTunnel removes a tunnel definition by ID.
func (s *SQLite) DeleteTunnel(id string) error {
	res, err := s.db.Exec(`DELETE FROM tunnels WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrTunnelNotFound
	}
	return nil
}
