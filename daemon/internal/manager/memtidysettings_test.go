package manager

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
)

type failingMemTidyStore struct {
	store.Store
	failKey string
}

func (f failingMemTidyStore) GetSetting(key string) (string, error) {
	if key == f.failKey {
		return "", errors.New("database is locked")
	}
	return f.Store.GetSetting(key)
}

func TestMemoryTidySettings_RoundTripAndValidation(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	mgr := New(context.Background(), &tmux.Server{Socket: "unused"}, st)

	// Unset defaults to "" (auto / default).
	if got, err := mgr.MemoryTidySDK(); err != nil || got != "" {
		t.Fatalf("unset MemoryTidySDK() = %q, %v; want empty, nil", got, err)
	}
	if got, err := mgr.MemoryTidyModel(); err != nil || got != "" {
		t.Fatalf("unset MemoryTidyModel() = %q, %v; want empty, nil", got, err)
	}

	// Round-trip all valid SDK values plus "" (auto).
	for _, sdk := range []string{store.SDKClaude, store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex, ""} {
		if err := mgr.SetMemoryTidySDK(" " + sdk + " "); err != nil {
			t.Fatalf("SetMemoryTidySDK(%q): %v", sdk, err)
		}
		if got, err := mgr.MemoryTidySDK(); err != nil || got != sdk {
			t.Fatalf("MemoryTidySDK() after %q = %q, %v", sdk, got, err)
		}
	}

	// Unknown SDK is rejected.
	for _, bad := range []string{"bogus", "Claude", "filer"} {
		if err := mgr.SetMemoryTidySDK(bad); !errors.Is(err, ErrBadMemoryTidySDK) {
			t.Fatalf("SetMemoryTidySDK(%q) = %v, want ErrBadMemoryTidySDK", bad, err)
		}
	}

	// Model round-trip and clearing.
	if err := mgr.SetMemoryTidyModel("  gemini-4-neon  "); err != nil {
		t.Fatalf("SetMemoryTidyModel: %v", err)
	}
	if got, err := mgr.MemoryTidyModel(); err != nil || got != "gemini-4-neon" {
		t.Fatalf("MemoryTidyModel() = %q, %v; want gemini-4-neon", got, err)
	}
	if err := mgr.SetMemoryTidyModel("   "); err != nil {
		t.Fatalf("SetMemoryTidyModel(empty): %v", err)
	}
	if got, err := mgr.MemoryTidyModel(); err != nil || got != "" {
		t.Fatalf("MemoryTidyModel() after clear = %q, %v; want empty", got, err)
	}

	// Control chars and overly long models are rejected.
	if err := mgr.SetMemoryTidyModel("bad\nmodel"); !errors.Is(err, ErrBadMemoryTidyModel) {
		t.Fatalf("newline model = %v, want ErrBadMemoryTidyModel", err)
	}
	if err := mgr.SetMemoryTidyModel(strings.Repeat("m", maxMemoryTidyModelLen+1)); !errors.Is(err, ErrBadMemoryTidyModel) {
		t.Fatalf("long model = %v, want ErrBadMemoryTidyModel", err)
	}
}

func TestMemoryTidySettings_FailClosedOnErrorOrCorruption(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	brokenSDK := New(context.Background(), &tmux.Server{Socket: "unused"}, failingMemTidyStore{Store: st, failKey: settingMemoryTidySDK})
	if got, err := brokenSDK.MemoryTidySDK(); err == nil || got != "" {
		t.Fatalf("broken store MemoryTidySDK() = %q, %v; want error", got, err)
	}
	brokenModel := New(context.Background(), &tmux.Server{Socket: "unused"}, failingMemTidyStore{Store: st, failKey: settingMemoryTidyModel})
	if got, err := brokenModel.MemoryTidyModel(); err == nil || got != "" {
		t.Fatalf("broken store MemoryTidyModel() = %q, %v; want error", got, err)
	}

	if err := st.SetSetting(settingMemoryTidySDK, "corrupted"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(settingMemoryTidyModel, "bad\x00model"); err != nil {
		t.Fatal(err)
	}
	corrupt := New(context.Background(), &tmux.Server{Socket: "unused"}, st)
	if got, err := corrupt.MemoryTidySDK(); !errors.Is(err, ErrBadMemoryTidySDK) || !strings.Contains(err.Error(), "corrupted") || got != "" {
		t.Fatalf("corrupt MemoryTidySDK() = %q, %v", got, err)
	}
	if got, err := corrupt.MemoryTidyModel(); !errors.Is(err, ErrBadMemoryTidyModel) || got != "" {
		t.Fatalf("corrupt MemoryTidyModel() = %q, %v", got, err)
	}

	// Nil store returns defaults on read and errors on write.
	nilMgr := New(context.Background(), &tmux.Server{Socket: "unused"}, nil)
	if got, err := nilMgr.MemoryTidySDK(); err != nil || got != "" {
		t.Fatalf("nil store MemoryTidySDK() = %q, %v", got, err)
	}
	if got, err := nilMgr.MemoryTidyModel(); err != nil || got != "" {
		t.Fatalf("nil store MemoryTidyModel() = %q, %v", got, err)
	}
	if err := nilMgr.SetMemoryTidySDK(store.SDKAntigravity); err == nil {
		t.Fatal("nil store SetMemoryTidySDK() = nil, want error")
	}
	if err := nilMgr.SetMemoryTidyModel("m1"); err == nil {
		t.Fatal("nil store SetMemoryTidyModel() = nil, want error")
	}
}
