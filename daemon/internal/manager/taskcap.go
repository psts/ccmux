package manager

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// settingTaskSlotsTotal is the most queued tasks built at once across every
// window ("" or 0 for no cap), on top of each window's own number.
const settingTaskSlotsTotal = "task_slots_total"

// settingTaskBuilderSDK is the default runner SDK for task builders whose part
// has no explicit SDK ("" reads as store.SDKClaude).
const settingTaskBuilderSDK = "task_builder_sdk"

// MaxTaskSlotsTotal bounds the cap the Settings picker offers.
const MaxTaskSlotsTotal = 6

// ErrBadTaskSlotsTotal marks a cap off the picker.
var ErrBadTaskSlotsTotal = errors.New("task cap across windows out of range")

// ErrBadTaskBuilderSDK marks an unknown task builder SDK.
var ErrBadTaskBuilderSDK = errors.New("unknown task builder sdk")

// TaskSlotsTotal returns the cap across windows, 0 for none. A read error is
// the caller's to act on: the runner then starts nothing new rather than
// run with no cap.
func (m *Manager) TaskSlotsTotal() (int, error) {
	if m.store == nil {
		return 0, nil
	}
	v, err := m.store.GetSetting(settingTaskSlotsTotal)
	if err != nil || v == "" {
		return 0, err
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("stored task cap %q: %w", v, err)
	}
	return n, nil
}

// SetTaskSlotsTotal stores the cap across windows; 0 removes it.
func (m *Manager) SetTaskSlotsTotal(n int) error {
	if err := ValidateTaskSlotsTotal(n); err != nil {
		return err
	}
	if m.store == nil {
		return errors.New("no store: settings are not available")
	}
	return m.store.SetSetting(settingTaskSlotsTotal, strconv.Itoa(n))
}

// ValidateTaskSlotsTotal refuses a cap off the picker (0 to MaxTaskSlotsTotal).
func ValidateTaskSlotsTotal(n int) error {
	if n < 0 || n > MaxTaskSlotsTotal {
		return fmt.Errorf("%w: %d (0 for none, up to %d)", ErrBadTaskSlotsTotal, n, MaxTaskSlotsTotal)
	}
	return nil
}

// TaskBuilderSDK returns the default runner SDK for task builders ("claude"
// when unset). A read error is returned so the runner skips starting new parts
// rather than guessing the wrong SDK.
func (m *Manager) TaskBuilderSDK() (string, error) {
	if m.store == nil {
		return store.SDKClaude, nil
	}
	v, err := m.store.GetSetting(settingTaskBuilderSDK)
	if err != nil || v == "" {
		return store.SDKClaude, err
	}
	if !store.ValidSDK(v) {
		return "", fmt.Errorf("stored task builder sdk %q: %w", v, ErrBadTaskBuilderSDK)
	}
	return store.NormalizeSDK(v), nil
}

// SetTaskBuilderSDK stores the default runner SDK for task builders.
func (m *Manager) SetTaskBuilderSDK(sdk string) error {
	sdk = strings.TrimSpace(sdk)
	if err := ValidateTaskBuilderSDK(sdk); err != nil {
		return err
	}
	if m.store == nil {
		return errors.New("no store: settings are not available")
	}
	return m.store.SetSetting(settingTaskBuilderSDK, store.NormalizeSDK(sdk))
}

// ValidateTaskBuilderSDK refuses any SDK name other than claude or antigravity.
func ValidateTaskBuilderSDK(sdk string) error {
	if !store.ValidSDK(strings.TrimSpace(sdk)) {
		return fmt.Errorf("%w: %q", ErrBadTaskBuilderSDK, sdk)
	}
	return nil
}
