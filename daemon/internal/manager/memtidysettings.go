package manager

import (
	"errors"
	"fmt"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

const (
	// settingMemoryTidySDK is the Settings -> Harnesses runner SDK for nightly
	// memory tidy-up: "" (auto: follows defaultSessionSdk if installed, else
	// claude), "claude", "antigravity", "opencode", or "codex".
	settingMemoryTidySDK = "memory_tidy_sdk"

	// settingMemoryTidyModel is the optional model override for nightly memory
	// tidy-up: "" uses -memory-tidy-model for Claude or the harness default for
	// non-Claude runners.
	settingMemoryTidyModel = "memory_tidy_model"

	maxMemoryTidyModelLen = 200
)

// ErrBadMemoryTidySDK marks an unknown nightly memory tidy-up SDK.
var ErrBadMemoryTidySDK = errors.New("unknown memory tidy sdk (\"\" for auto, claude, antigravity, opencode or codex)")

// ErrBadMemoryTidyModel marks an invalid nightly memory tidy-up model string.
var ErrBadMemoryTidyModel = errors.New("invalid memory tidy model")

// ValidateMemoryTidySDK accepts "" (auto) or one of claude, antigravity,
// opencode, or codex.
func ValidateMemoryTidySDK(sdk string) error {
	sdk = strings.TrimSpace(sdk)
	if sdk == "" {
		return nil
	}
	if !store.ValidSDK(sdk) {
		return fmt.Errorf("%w: %q", ErrBadMemoryTidySDK, sdk)
	}
	return nil
}

// ValidateMemoryTidyModel accepts "" (default) or a single-line printable model
// name up to maxMemoryTidyModelLen bytes.
func ValidateMemoryTidyModel(model string) error {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	if len(model) > maxMemoryTidyModelLen {
		return fmt.Errorf("%w: too long (max %d bytes)", ErrBadMemoryTidyModel, maxMemoryTidyModelLen)
	}
	for i := 0; i < len(model); i++ {
		if model[i] < 0x20 || model[i] == 0x7f {
			return fmt.Errorf("%w: contains control character", ErrBadMemoryTidyModel)
		}
	}
	return nil
}

// MemoryTidySDK returns the configured nightly memory tidy-up SDK: "" (auto,
// also when unset), "claude", "antigravity", "opencode", or "codex". A store
// read error or corrupted value is returned rather than guessed.
func (m *Manager) MemoryTidySDK() (string, error) {
	if m.store == nil {
		return "", nil
	}
	v, err := m.store.GetSetting(settingMemoryTidySDK)
	if err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(v)
	if trimmed != v || ValidateMemoryTidySDK(v) != nil {
		return "", fmt.Errorf("stored memory tidy sdk %q: %w", v, ErrBadMemoryTidySDK)
	}
	return trimmed, nil
}

// SetMemoryTidySDK stores the nightly memory tidy-up SDK ("" for auto).
func (m *Manager) SetMemoryTidySDK(sdk string) error {
	sdk = strings.TrimSpace(sdk)
	if err := ValidateMemoryTidySDK(sdk); err != nil {
		return err
	}
	if m.store == nil {
		return errors.New("no store: settings are not available")
	}
	return m.store.SetSetting(settingMemoryTidySDK, sdk)
}

// MemoryTidyModel returns the configured nightly memory tidy-up model override
// ("" for default). A store read error or corrupted value is returned rather
// than guessed.
func (m *Manager) MemoryTidyModel() (string, error) {
	if m.store == nil {
		return "", nil
	}
	v, err := m.store.GetSetting(settingMemoryTidyModel)
	if err != nil {
		return "", err
	}
	if err := ValidateMemoryTidyModel(v); err != nil {
		return "", fmt.Errorf("stored memory tidy model %q: %w", v, err)
	}
	return strings.TrimSpace(v), nil
}

// SetMemoryTidyModel stores the nightly memory tidy-up model override ("" for
// default).
func (m *Manager) SetMemoryTidyModel(model string) error {
	model = strings.TrimSpace(model)
	if err := ValidateMemoryTidyModel(model); err != nil {
		return err
	}
	if m.store == nil {
		return errors.New("no store: settings are not available")
	}
	return m.store.SetSetting(settingMemoryTidyModel, model)
}
