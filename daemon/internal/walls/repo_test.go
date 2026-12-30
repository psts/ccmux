package walls

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDefaultRepoPolicy(t *testing.T) {
	p := DefaultRepoPolicy()
	if p.Mode != RepoModeStandard || p.DenyRepoEnv || p.SSHOptIn != SSHOptInOff {
		t.Fatalf("unexpected defaults: %+v", p)
	}
	if p.ExtraWrite == nil || p.AllowedPorts == nil || p.AllowedHosts == nil {
		t.Fatalf("default slices must be non-nil: %+v", p)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("default policy must validate: %v", err)
	}
}

func TestRepoPolicyNormalizeAndValidate(t *testing.T) {
	home := "/home/alice"
	p := RepoPolicy{
		Mode:         "  STRICT ",
		ExtraWrite:   []string{" /opt/b/", "/opt/a", "/opt/b", "  "},
		AllowedPorts: []int{5432, 3000, 5432},
		AllowedHosts: []string{" API.Example.com ", "*.internal.test", "api.example.com", " "},
		DenyRepoEnv:  true,
		SSHOptIn:     " AGENT ",
	}
	p.Normalize()
	if p.Mode != RepoModeStrict {
		t.Fatalf("Mode = %q, want strict", p.Mode)
	}
	if p.SSHOptIn != SSHOptInAgent {
		t.Fatalf("SSHOptIn = %q, want agent", p.SSHOptIn)
	}
	if !slices.Equal(p.ExtraWrite, []string{"/opt/a", "/opt/b"}) {
		t.Fatalf("ExtraWrite = %v", p.ExtraWrite)
	}
	if !slices.Equal(p.AllowedPorts, []int{3000, 5432}) {
		t.Fatalf("AllowedPorts = %v", p.AllowedPorts)
	}
	if !slices.Equal(p.AllowedHosts, []string{"*.internal.test", "api.example.com"}) {
		t.Fatalf("AllowedHosts = %v", p.AllowedHosts)
	}
	if err := p.ValidateForHome(home); err != nil {
		t.Fatalf("valid normalized policy rejected: %v", err)
	}
}

func TestRepoPolicyValidateRejectsBadInputs(t *testing.T) {
	home := "/home/alice"
	// "builder" is only ever an effective mode (a member's in a standard
	// repo): no repo is saved with it.
	for _, badMode := range []RepoMode{"", "open", "custom", RepoModeBuilder} {
		p := DefaultRepoPolicy()
		p.Mode = badMode
		if err := p.ValidateForHome(home); !errors.Is(err, ErrBadSettings) {
			t.Errorf("mode %q: want ErrBadSettings, got %v", badMode, err)
		}
	}

	for _, badPath := range []string{
		"relative/path",
		"~/.ssh",
		"/",
		"/home",
		home,
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".ssh", "keys"),
		filepath.Join(home, ".config"),
		filepath.Join(home, ".config", "ccmuxd"),
		filepath.Join(home, ".config", "ccmux"),
		filepath.Join(home, "go"),
		filepath.Join(home, "go", "bin"),
		filepath.Join(home, ".claude"),
		filepath.Join(home, ".claude", "hooks"),
		filepath.Join(home, ".claude.json"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".cargo", "..", ".ssh"),
		"/tmp/scratch",
		"/opt/a\nb",
		"/opt/a\x00b",
	} {
		p := DefaultRepoPolicy()
		p.ExtraWrite = []string{badPath}
		if err := p.ValidateForHome(home); !errors.Is(err, ErrBadSettings) {
			t.Errorf("ExtraWrite %q: want ErrBadSettings, got %v", badPath, err)
		}
	}

	// Safe paths under home and elsewhere must be allowed.
	safe := DefaultRepoPolicy()
	safe.ExtraWrite = []string{filepath.Join(home, ".cargo"), "/opt/data"}
	if err := safe.ValidateForHome(home); err != nil {
		t.Fatalf("safe ExtraWrite rejected: %v", err)
	}

	for _, badPort := range []int{-1, 0, 65536, 99999} {
		p := DefaultRepoPolicy()
		p.AllowedPorts = []int{badPort}
		if err := p.ValidateForHome(home); !errors.Is(err, ErrBadSettings) {
			t.Errorf("port %d: want ErrBadSettings, got %v", badPort, err)
		}
	}

	for _, badHost := range []string{
		"",
		"http://example.com",
		"example.com/path",
		"bad host",
		"singlelabel",
		"*",
		"*.com",
		"foo.*.bar.com",
		"127.0.0.1:0",
		"127.0.0.1:65536",
		"::1",
	} {
		p := DefaultRepoPolicy()
		p.AllowedHosts = []string{badHost}
		if err := p.ValidateForHome(home); !errors.Is(err, ErrBadSettings) {
			t.Errorf("host %q: want ErrBadSettings, got %v", badHost, err)
		}
	}

	okHosts := DefaultRepoPolicy()
	okHosts.AllowedHosts = []string{"example.com", "*.example.com", "example.com:8443", "127.0.0.1:5432", "localhost:3000", "[::1]:8080"}
	if err := okHosts.ValidateForHome(home); err != nil {
		t.Fatalf("valid hosts rejected: %v", err)
	}

	for _, badSSH := range []string{"off", "rw", "full", "keys", "yes"} {
		p := DefaultRepoPolicy()
		p.SSHOptIn = badSSH
		if err := p.ValidateForHome(home); !errors.Is(err, ErrBadSettings) {
			t.Errorf("SSHOptIn %q: want ErrBadSettings, got %v", badSSH, err)
		}
	}
	for _, okSSH := range []string{SSHOptInOff, SSHOptInAgent, SSHOptInReadOnly} {
		p := DefaultRepoPolicy()
		p.SSHOptIn = okSSH
		if err := p.ValidateForHome(home); err != nil {
			t.Errorf("SSHOptIn %q rejected: %v", okSSH, err)
		}
	}
}

func TestSrtRepoStandardHelpersAndEnvDenyRead(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "app")
	if err := os.MkdirAll(filepath.Join(repo, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sharedRepo := filepath.Join(dir, "shared", "app")

	allow, err := SrtRepoStandardWrite(repo, sharedRepo)
	if err != nil {
		t.Fatalf("SrtRepoStandardWrite: %v", err)
	}
	for _, want := range []string{
		repo,
		filepath.Join(repo, ".git"),
		filepath.Join(repo, ".ccmux", "docs"),
		sharedRepo,
	} {
		if !slices.Contains(allow, want) {
			t.Errorf("allowWrite missing %s: %v", want, allow)
		}
	}

	deny, err := SrtRepoStandardDenyWrite(repo)
	if err != nil {
		t.Fatalf("SrtRepoStandardDenyWrite: %v", err)
	}
	for _, want := range []string{
		filepath.Join(repo, ".git", "hooks"),
		filepath.Join(repo, ".git", "config"),
	} {
		if !slices.Contains(deny, want) {
			t.Errorf("denyWrite missing %s: %v", want, deny)
		}
	}

	// Non-git folder still gets repo, docs, and defensive .git denyWrite.
	plain := filepath.Join(dir, "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if allowPlain, err := SrtRepoStandardWrite(plain, ""); err != nil || !slices.Contains(allowPlain, plain) {
		t.Fatalf("plain allow: %v %v", allowPlain, err)
	}
	if denyPlain, err := SrtRepoStandardDenyWrite(plain); err != nil || !slices.Contains(denyPlain, filepath.Join(plain, ".git", "hooks")) {
		t.Fatalf("plain deny: %v %v", denyPlain, err)
	}

	// SrtRepoEnvDenyRead matches existing .env and .env.* only.
	for _, name := range []string{".env", ".env.local", ".env.production", ".envrc", "sample.env", "README.md"} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte("X=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gotEnv, err := SrtRepoEnvDenyRead(repo)
	if err != nil {
		t.Fatalf("SrtRepoEnvDenyRead err = %v", err)
	}
	wantEnv := []string{
		filepath.Join(repo, ".env"),
		filepath.Join(repo, ".env.local"),
		filepath.Join(repo, ".env.production"),
	}
	if !slices.Equal(gotEnv, wantEnv) {
		t.Fatalf("SrtRepoEnvDenyRead = %v, want %v", gotEnv, wantEnv)
	}
	// Non-directory path must fail closed (non-ENOENT error).
	notDir := filepath.Join(repo, "README.md")
	if _, err := SrtRepoEnvDenyRead(notDir); err == nil {
		t.Fatal("SrtRepoEnvDenyRead on regular file succeeded, want error")
	}
	// Empty home must fail closed when ExtraWrite is non-empty.
	if err := (RepoPolicy{Mode: RepoModeStandard, ExtraWrite: []string{"/opt/work"}}).ValidateForHome(""); err == nil {
		t.Fatal("ValidateForHome(\"\") with ExtraWrite succeeded, want error")
	}
}
