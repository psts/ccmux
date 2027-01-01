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

type failingDefaultSDKStore struct{ store.Store }

func (f failingDefaultSDKStore) GetSetting(key string) (string, error) {
	if key == settingDefaultSessionSDK {
		return "", errors.New("database is locked")
	}
	return f.Store.GetSetting(key)
}

func TestDefaultSessionSDK_RoundTripAndValidation(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	mgr := New(context.Background(), &tmux.Server{Socket: "unused"}, st)

	// Unset defaults to claude.
	if got, err := mgr.DefaultSessionSDK(); err != nil || got != store.SDKClaude {
		t.Fatalf("unset DefaultSessionSDK() = %q, %v; want %q, nil", got, err, store.SDKClaude)
	}

	// Round-trip all 4 valid SDKs.
	for _, sdk := range []string{store.SDKClaude, store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex} {
		if err := mgr.SetDefaultSessionSDK(" " + sdk + " "); err != nil {
			t.Fatalf("SetDefaultSessionSDK(%q): %v", sdk, err)
		}
		if got, err := mgr.DefaultSessionSDK(); err != nil || got != sdk {
			t.Fatalf("DefaultSessionSDK() after %q = %q, %v", sdk, got, err)
		}
	}

	// Empty normalizes to claude.
	if err := mgr.SetDefaultSessionSDK("   "); err != nil {
		t.Fatalf("SetDefaultSessionSDK(empty): %v", err)
	}
	if got, err := mgr.DefaultSessionSDK(); err != nil || got != store.SDKClaude {
		t.Fatalf("DefaultSessionSDK() after empty = %q, %v; want claude", got, err)
	}

	// Unknown SDK is rejected.
	if err := mgr.SetDefaultSessionSDK("bogus"); !errors.Is(err, ErrBadDefaultSessionSDK) {
		t.Fatalf("SetDefaultSessionSDK(bogus) = %v, want ErrBadDefaultSessionSDK", err)
	}
	if err := ValidateDefaultSessionSDK("Claude"); !errors.Is(err, ErrBadDefaultSessionSDK) {
		t.Fatalf("ValidateDefaultSessionSDK(Claude) = %v, want ErrBadDefaultSessionSDK", err)
	}
}

func TestDefaultSessionSDK_NeverGuessesOnErrorOrCorruption(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	broken := New(context.Background(), &tmux.Server{Socket: "unused"}, failingDefaultSDKStore{Store: st})
	if got, err := broken.DefaultSessionSDK(); err == nil || got != "" {
		t.Fatalf("broken store DefaultSessionSDK() = %q, %v; want error", got, err)
	}

	if err := st.SetSetting(settingDefaultSessionSDK, "corrupted"); err != nil {
		t.Fatal(err)
	}
	corrupt := New(context.Background(), &tmux.Server{Socket: "unused"}, st)
	if got, err := corrupt.DefaultSessionSDK(); !errors.Is(err, ErrBadDefaultSessionSDK) || !strings.Contains(err.Error(), "corrupted") || got != "" {
		t.Fatalf("corrupted store DefaultSessionSDK() = %q, %v; want ErrBadDefaultSessionSDK naming value", got, err)
	}

	// Nil store returns claude on read and errors on write.
	nilMgr := New(context.Background(), &tmux.Server{Socket: "unused"}, nil)
	if got, err := nilMgr.DefaultSessionSDK(); err != nil || got != store.SDKClaude {
		t.Fatalf("nil store DefaultSessionSDK() = %q, %v; want claude, nil", got, err)
	}
	if err := nilMgr.SetDefaultSessionSDK(store.SDKAntigravity); err == nil {
		t.Fatal("nil store SetDefaultSessionSDK() = nil, want error")
	}
}
