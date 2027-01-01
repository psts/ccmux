package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// settingTaskSlotsTotal is the most queued tasks built at once across every
// window ("" or 0 for no cap), on top of each window's own number.
const settingTaskSlotsTotal = "task_slots_total"

// settingTaskBuilderSDK is the Settings -> Tasks builder mode: which SDK a
// task part with no SDK of its own builds on. store.BuilderFiler (also what
// "" reads as) follows the session that filed the part; store.SDKClaude,
// store.SDKAntigravity, store.SDKOpenCode and store.SDKCodex are "Always ...".
// A new key: the old one ("task_builder_sdk", an SDK default) is moved into
// the waiting parts and removed by the store's migration.
const settingTaskBuilderSDK = "task_builder_mode"

// settingTaskBuilderModels stores per-SDK default Normal and Hard builder
// model overrides from Settings -> Tasks as JSON (map[sdk]store.BuilderModels).
const settingTaskBuilderModels = "task_builder_models"

// MaxTaskSlotsTotal bounds the cap the Settings picker offers.
const MaxTaskSlotsTotal = 6

// ErrBadTaskSlotsTotal marks a cap off the picker.
var ErrBadTaskSlotsTotal = errors.New("task cap across windows out of range")

// ErrBadTaskBuilderSDK marks an unknown task builder mode.
var ErrBadTaskBuilderSDK = errors.New("unknown task builder mode (filer, claude, antigravity, opencode or codex)")

// ErrBadTaskBuilderModels marks an invalid per-SDK builder models map.
var ErrBadTaskBuilderModels = errors.New("invalid task builder models")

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

// TaskBuilderSDK returns the Settings -> Tasks builder mode: "filer" (the
// default, also when unset), "claude" or "antigravity". A read error is
// returned so the runner skips starting new parts rather than guessing the
// wrong SDK.
func (m *Manager) TaskBuilderSDK() (string, error) {
	if m.store == nil {
		return store.BuilderFiler, nil
	}
	v, err := m.store.GetSetting(settingTaskBuilderSDK)
	if err != nil {
		return "", err
	}
	if !store.ValidBuilderMode(v) {
		return "", fmt.Errorf("stored task builder mode %q: %w", v, ErrBadTaskBuilderSDK)
	}
	return store.NormalizeBuilderMode(v), nil
}

// SetTaskBuilderSDK stores the Settings -> Tasks builder mode.
func (m *Manager) SetTaskBuilderSDK(mode string) error {
	mode = strings.TrimSpace(mode)
	if err := ValidateTaskBuilderSDK(mode); err != nil {
		return err
	}
	if m.store == nil {
		return errors.New("no store: settings are not available")
	}
	return m.store.SetSetting(settingTaskBuilderSDK, store.NormalizeBuilderMode(mode))
}

// ValidateTaskBuilderSDK refuses any builder mode other than filer, claude,
// antigravity, opencode or codex ("" counts as filer).
func ValidateTaskBuilderSDK(mode string) error {
	if !store.ValidBuilderMode(strings.TrimSpace(mode)) {
		return fmt.Errorf("%w: %q", ErrBadTaskBuilderSDK, mode)
	}
	return nil
}

// TaskBuilderModels returns per-SDK default Normal and Hard builder model
// overrides from Settings -> Tasks. Returns an empty non-nil map when unset.
// A read error or corrupt JSON is returned rather than guessing.
func (m *Manager) TaskBuilderModels() (map[string]store.BuilderModels, error) {
	if m.store == nil {
		return map[string]store.BuilderModels{}, nil
	}
	v, err := m.store.GetSetting(settingTaskBuilderModels)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(v) == "" {
		return map[string]store.BuilderModels{}, nil
	}
	var raw map[string]store.BuilderModels
	if err := json.Unmarshal([]byte(v), &raw); err != nil {
		return nil, fmt.Errorf("stored task builder models: %w", err)
	}
	norm, err := normalizeTaskBuilderModels(raw)
	if err != nil {
		return nil, fmt.Errorf("stored task builder models: %w", err)
	}
	return norm, nil
}

// SetTaskBuilderModels validates and stores per-SDK default builder models.
func (m *Manager) SetTaskBuilderModels(models map[string]store.BuilderModels) error {
	norm, err := normalizeTaskBuilderModels(models)
	if err != nil {
		return err
	}
	if m.store == nil {
		return errors.New("no store: settings are not available")
	}
	if len(norm) == 0 {
		return m.store.SetSetting(settingTaskBuilderModels, "")
	}
	b, err := json.Marshal(norm)
	if err != nil {
		return err
	}
	return m.store.SetSetting(settingTaskBuilderModels, string(b))
}

// ValidateTaskBuilderModels refuses unknown or empty SDK keys.
func ValidateTaskBuilderModels(models map[string]store.BuilderModels) error {
	_, err := normalizeTaskBuilderModels(models)
	return err
}

func normalizeTaskBuilderModels(models map[string]store.BuilderModels) (map[string]store.BuilderModels, error) {
	out := map[string]store.BuilderModels{}
	for sdk, dm := range models {
		if sdk == "" || strings.TrimSpace(sdk) != sdk || !store.ValidSDK(sdk) {
			return nil, fmt.Errorf("%w: unknown sdk %q", ErrBadTaskBuilderModels, sdk)
		}
		normal := strings.TrimSpace(dm.Normal)
		hard := strings.TrimSpace(dm.Hard)
		if normal == "" && hard == "" {
			continue
		}
		out[sdk] = store.BuilderModels{Normal: normal, Hard: hard}
	}
	return out, nil
}
