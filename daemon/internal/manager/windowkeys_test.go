package manager

import (
	"path/filepath"
	"testing"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
)

// Moving the last repo out of a window tidies the window away, unless it
// has keys: they would go out of reach with it. Back in by name, the repo
// finds them again.
func TestAWindowWithKeysIsKeptWhenItsLastRepoLeaves(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.SaveWorkspace(&model.Workspace{ID: "ws1", Name: "app", RepoPath: t.TempDir(), TmuxSession: "ccmux-windowkeys"}); err != nil {
		t.Fatal(err)
	}
	m := New(t.Context(), &tmux.Server{Socket: "ccmux-windowkeys-none"}, st)
	move := func(to string) string {
		t.Helper()
		if err := m.AssignWorkspace("ws1", to); err != nil {
			t.Fatal(err)
		}
		id, err := m.WindowOfWorkspace("ws1")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	plain, shop := move("Plain"), move("Shop")
	key := store.KeyScope{Scope: store.KeyWindow, ScopeID: shop}
	if _, err := st.AddKey(store.Key{KeyScope: key, Name: "API"}, "a-value-12", store.KeyUse{KeyScope: key}); err != nil {
		t.Fatal(err)
	}
	move("Else")
	windows, err := st.AllWindows()
	if err != nil || windows[plain] != "" || windows[shop] != "Shop" {
		t.Fatalf("windows = %v, %v: want Plain gone and Shop kept", windows, err)
	}
	if back := move("Shop"); back != shop {
		t.Fatalf("back in Shop is window %s, want %s", back, shop)
	}
}
