package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"ccmux.dev/ccmuxd/internal/walls"
)

func TestRepoSandboxRoundTripAndErrors(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	// Missing row returns defaults, found=false, nil error.
	got, found, err := st.RepoSandbox("/repos/app")
	if err != nil || found {
		t.Fatalf("missing row: got=%+v found=%v err=%v", got, found, err)
	}
	if got.Mode != walls.RepoModeStandard || got.DenyRepoEnv {
		t.Fatalf("unexpected defaults: %+v", got)
	}

	// Save and read back normalized policy.
	want := walls.RepoPolicy{
		Mode:         walls.RepoModeStandard,
		ExtraWrite:   []string{"/opt/b/", "/opt/a"},
		AllowedPorts: []int{5432, 3000, 5432},
		AllowedHosts: []string{"API.Example.com", "db.internal:5432"},
		DenyRepoEnv:  true,
		SSHOptIn:     " AGENT ",
	}
	if err := st.SetRepoSandbox("/repos/app", want); err != nil {
		t.Fatalf("SetRepoSandbox: %v", err)
	}
	got, found, err = st.RepoSandbox("/repos/app")
	if err != nil || !found {
		t.Fatalf("read back: got=%+v found=%v err=%v", got, found, err)
	}
	if got.Mode != walls.RepoModeStandard || !got.DenyRepoEnv || got.SSHOptIn != walls.SSHOptInAgent ||
		!slices.Equal(got.ExtraWrite, []string{"/opt/a", "/opt/b"}) ||
		!slices.Equal(got.AllowedPorts, []int{3000, 5432}) ||
		!slices.Equal(got.AllowedHosts, []string{"api.example.com", "db.internal:5432"}) {
		t.Fatalf("unexpected round-trip policy: %+v", got)
	}

	// Invalid policy is refused without modifying stored row.
	bad := walls.DefaultRepoPolicy()
	bad.Mode = "bogus"
	if err := st.SetRepoSandbox("/repos/app", bad); !errors.Is(err, walls.ErrBadSettings) {
		t.Fatalf("want ErrBadSettings, got %v", err)
	}
	if err := st.SetRepoSandbox("", walls.DefaultRepoPolicy()); !errors.Is(err, walls.ErrBadSettings) {
		t.Fatalf("empty repoKey: want ErrBadSettings, got %v", err)
	}

	// Garbled JSON in DB must return an error, never defaults.
	if _, err := st.db.Exec(`INSERT INTO repo_sandbox (repo_key, policy_json, updated_at) VALUES ('/repos/corrupt', '{bad', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RepoSandbox("/repos/corrupt"); err == nil {
		t.Fatal("corrupt row must return error, never defaults")
	}

	// Closed DB must return an error, never defaults.
	st.Close()
	if _, _, err := st.RepoSandbox("/repos/app"); err == nil {
		t.Fatal("closed DB must return error, never defaults")
	}
}
