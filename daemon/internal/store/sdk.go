package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// The SDK a session runner uses. Empty on a row from before SDK selection
// (or a caller that left it out) reads as SDKClaude.
const (
	SDKClaude      = "claude"
	SDKAntigravity = "antigravity"
	SDKOpenCode    = "opencode"
)

// NormalizeSDK turns "" into SDKClaude and returns every other value as-is.
func NormalizeSDK(sdk string) string {
	if sdk == "" {
		return SDKClaude
	}
	return sdk
}

// ValidSDK reports whether sdk is a known runner SDK ("" counts as claude).
func ValidSDK(sdk string) bool {
	switch NormalizeSDK(sdk) {
	case SDKClaude, SDKAntigravity, SDKOpenCode:
		return true
	default:
		return false
	}
}

// SDKName is the session's effective SDK: SDKClaude when its column is empty.
func (r RunnerSession) SDKName() string {
	return NormalizeSDK(r.SDK)
}

// migrateSessionSDK adds the sdk column to sessions. Strict, as
// migrateAdvisor is: sessionCols names it. Existing rows keep "" (claude).
func migrateSessionSDK(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE sessions ADD COLUMN sdk TEXT DEFAULT ''`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("migrate sessions.sdk: %w", err)
	}
	return nil
}

// SetRunnerSessionSDK records the SDK and model a session starts on next.
// Like SetRunnerSessionModel it takes effect at the next start or restart.
func (s *SQLite) SetRunnerSessionSDK(id, sdk, model string, now int64) error {
	return s.updateSession(`UPDATE sessions SET sdk=?, model=?, updated_at=? WHERE id=?`,
		NormalizeSDK(sdk), model, now, id)
}

// SwitchConversationSDK moves session id onto a new conversation with sdk
// (keeping its current model unless model is non-empty) and records the
// conversation it left in left_conversations in the same write.
func (s *SQLite) SwitchConversationSDK(id string, left LeftConversation, conversation, sdk, model string, now int64) error {
	sess, err := s.RunnerSession(id)
	if err != nil {
		return err
	}
	if sess == nil {
		return ErrNoSession
	}
	list := append(append([]LeftConversation(nil), sess.Left...), left)
	if len(list) > leftCap {
		list = list[len(list)-leftCap:]
	}
	if model == "" {
		model = sess.Model
	}
	if err := s.updateSession(
		`UPDATE sessions SET conversation=?, fresh_next=0, left_conversations=?, sdk=?, model=?, updated_at=? WHERE id=?`,
		conversation, leftColumn(list), NormalizeSDK(sdk), model, now, id,
	); err != nil {
		return fmt.Errorf("switch session sdk conversation: %w", err)
	}
	return nil
}

// BuilderFiler is the Settings -> Tasks mode where a part with no SDK of its
// own builds on the SDK of the session that filed it. The other two modes
// are SDKClaude and SDKAntigravity ("Always Claude", "Always Antigravity").
const BuilderFiler = "filer"

// NormalizeBuilderMode turns "" into BuilderFiler and returns every other
// value as-is.
func NormalizeBuilderMode(mode string) string {
	if mode == "" {
		return BuilderFiler
	}
	return mode
}

// ValidBuilderMode reports whether mode is a known Settings -> Tasks builder
// mode: filer, claude or antigravity ("" counts as filer).
func ValidBuilderMode(mode string) bool {
	switch NormalizeBuilderMode(mode) {
	case BuilderFiler, SDKClaude, SDKAntigravity:
		return true
	default:
		return false
	}
}
