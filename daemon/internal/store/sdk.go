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
	SDKCodex       = "codex"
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
	case SDKClaude, SDKAntigravity, SDKOpenCode, SDKCodex:
		return true
	default:
		return false
	}
}

// SupportsLLMAccount reports whether sdk can pin a custom LLM account routed
// through ccmux-llm-proxy (Claude, OpenCode, and Codex; Antigravity is not).
func SupportsLLMAccount(sdk string) bool {
	switch NormalizeSDK(sdk) {
	case SDKClaude, SDKOpenCode, SDKCodex:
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

// migrateSessionLLMAccount adds the llm_account column to sessions. Strict, as
// migrateSessionSDK is: sessionCols names it. Existing rows keep "".
func migrateSessionLLMAccount(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE sessions ADD COLUMN llm_account TEXT DEFAULT ''`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("migrate sessions.llm_account: %w", err)
	}
	return nil
}

// SetRunnerSessionAccount records the pinned LLM account and model a session
// starts on next. Takes effect at the next start or restart.
func (s *SQLite) SetRunnerSessionAccount(id, account, model string, now int64) error {
	return s.updateSession(`UPDATE sessions SET llm_account=?, model=?, updated_at=? WHERE id=?`,
		account, model, now, id)
}

// SetRunnerSessionSDK records the SDK and model a session starts on next.
// Like SetRunnerSessionModel it takes effect at the next start or restart.
// Switching to a different SDK (or an SDK that does not support account pins)
// clears any pinned llm_account so an incompatible pin is never carried over.
func (s *SQLite) SetRunnerSessionSDK(id, sdk, model string, now int64) error {
	norm := NormalizeSDK(sdk)
	if !SupportsLLMAccount(norm) {
		return s.updateSession(`UPDATE sessions SET sdk=?, model=?, llm_account='', updated_at=? WHERE id=?`,
			norm, model, now, id)
	}
	return s.updateSession(
		`UPDATE sessions SET sdk=?, model=?, llm_account=CASE WHEN COALESCE(NULLIF(sdk,''),'claude')=? THEN llm_account ELSE '' END, updated_at=? WHERE id=?`,
		norm, model, norm, now, id)
}

// SwitchConversationSDK moves session id onto a new conversation with sdk
// (keeping its current model unless model is non-empty) and records the
// conversation it left in left_conversations in the same write. Switching to
// a different SDK clears any pinned llm_account.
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
	norm := NormalizeSDK(sdk)
	llmAccount := sess.LLMAccount
	if norm != sess.SDKName() || !SupportsLLMAccount(norm) {
		llmAccount = ""
	}
	if err := s.updateSession(
		`UPDATE sessions SET conversation=?, fresh_next=0, left_conversations=?, sdk=?, model=?, llm_account=?, updated_at=? WHERE id=?`,
		conversation, leftColumn(list), norm, model, llmAccount, now, id,
	); err != nil {
		return fmt.Errorf("switch session sdk conversation: %w", err)
	}
	return nil
}

// BuilderFiler is the Settings -> Tasks mode where a part with no SDK of its
// own builds on the SDK of the session that filed it. The other modes are
// SDKClaude, SDKAntigravity, SDKOpenCode and SDKCodex ("Always ...").
const BuilderFiler = "filer"

// BuilderModels holds per-SDK default Normal and Hard model overrides from
// Settings -> Tasks. Empty values fall back to the SDK's built-in default
// (or the harness's own configured default for OpenCode / Codex).
type BuilderModels struct {
	Normal string `json:"normal,omitempty"`
	Hard   string `json:"hard,omitempty"`
}

// NormalizeBuilderMode turns "" into BuilderFiler and returns every other
// value as-is.
func NormalizeBuilderMode(mode string) string {
	if mode == "" {
		return BuilderFiler
	}
	return mode
}

// ValidBuilderMode reports whether mode is a known Settings -> Tasks builder
// mode: filer, claude, antigravity, opencode or codex ("" counts as filer).
func ValidBuilderMode(mode string) bool {
	switch NormalizeBuilderMode(mode) {
	case BuilderFiler, SDKClaude, SDKAntigravity, SDKOpenCode, SDKCodex:
		return true
	default:
		return false
	}
}
