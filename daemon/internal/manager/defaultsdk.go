package manager

import (
	"errors"
	"fmt"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// settingDefaultSessionSDK is the Settings -> Harnesses default SDK for new
// repo main ("lead") sessions when no SDK is explicitly picked (draft main
// tab, POST /v1/sessions with kind "lead" and empty sdk, and ensureLead /
// bus StartMain). "" reads as store.SDKClaude.
const settingDefaultSessionSDK = "default_session_sdk"

// ErrBadDefaultSessionSDK marks an unknown default session SDK.
var ErrBadDefaultSessionSDK = errors.New("unknown default session sdk (claude, antigravity, opencode or codex)")

// ValidateDefaultSessionSDK refuses any SDK other than claude, antigravity,
// opencode or codex ("" counts as claude).
func ValidateDefaultSessionSDK(sdk string) error {
	if !store.ValidSDK(strings.TrimSpace(sdk)) {
		return fmt.Errorf("%w: %q", ErrBadDefaultSessionSDK, sdk)
	}
	return nil
}

// DefaultSessionSDK returns the host-wide default SDK for new main sessions:
// "claude" (also when unset), "antigravity", "opencode" or "codex". A store
// read error or corrupted value is returned rather than guessed.
func (m *Manager) DefaultSessionSDK() (string, error) {
	if m.store == nil {
		return store.SDKClaude, nil
	}
	v, err := m.store.GetSetting(settingDefaultSessionSDK)
	if err != nil {
		return "", err
	}
	if !store.ValidSDK(v) {
		return "", fmt.Errorf("stored default session sdk %q: %w", v, ErrBadDefaultSessionSDK)
	}
	return store.NormalizeSDK(v), nil
}

// SetDefaultSessionSDK stores the host-wide default SDK for new main sessions.
func (m *Manager) SetDefaultSessionSDK(sdk string) error {
	sdk = strings.TrimSpace(sdk)
	if err := ValidateDefaultSessionSDK(sdk); err != nil {
		return err
	}
	if m.store == nil {
		return errors.New("no store: settings are not available")
	}
	return m.store.SetSetting(settingDefaultSessionSDK, store.NormalizeSDK(sdk))
}
