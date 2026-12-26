package walls

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSrtSpecJSONMatchesConfigMjs(t *testing.T) {
	spec := SrtSpec{
		AllowWrite:           []string{"/wt", "/own"},
		DenyRead:             []string{"/home/u/.ssh"},
		DenyWrite:            []string{"/home/u/.claude.json"},
		AllowRead:            []string{"/state/s1.brief.md"},
		AllowPublicInternet:  true,
		AllowedLoopbackPorts: []int{7901, 7900, 7900},
		LoopbackPortMaps:     []LoopbackPortMap{{LocalPort: 8008, HostPort: 41234}, {LocalPort: 8008, HostPort: 41234}},
		AllowedDomains:       []string{"example.com"},
		AllowUnixSockets:     []string{"/run/s1.d/sock"},
		IgnoreViolations:     map[string][]string{"*": {"/home/u/.claude.json"}},
		ControlSocket:        "/run/s1.d/srt-ctl.sock",
		DevMuxSocket:         "/run/s1.d/dev-mux.sock",
		ViolationLog:         "/state/s1.own/violations.jsonl",
		CheckWriteDir:        "/wt",
		CheckReadOnlyDir:     "/home/u",
		CheckHiddenPaths:     []string{"/home/u/.ssh"},
	}
	spec.Normalize()
	if err := spec.Validate(); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
	if !slices.Equal(spec.AllowedLoopbackPorts, []int{7900, 7901}) {
		t.Fatalf("ports not deduplicated/sorted: %v", spec.AllowedLoopbackPorts)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"allowWrite", "denyRead", "denyWrite", "allowRead",
		"allowPublicInternet", "allowedLoopbackPorts", "loopbackPortMaps", "allowedDomains",
		"allowUnixSockets", "ignoreViolations", "controlSocket", "devMuxSocket",
		"violationLog", "checkWriteDir", "checkReadOnlyDir", "checkHiddenPaths",
	} {
		if _, ok := m[key]; !ok {
			t.Errorf("JSON missing %q: %s", key, raw)
		}
	}
}

func TestSrtSpecValidateRejectsControlSocketInAllowUnixSockets(t *testing.T) {
	spec := SrtSpec{
		AllowUnixSockets: []string{"/run/s1.d/srt-ctl.sock"},
		ControlSocket:    "/run/s1.d/srt-ctl.sock",
	}
	if err := spec.Validate(); err == nil || !strings.Contains(err.Error(), "controlSocket") {
		t.Fatalf("controlSocket inside allowUnixSockets must fail: %v", err)
	}
	if err := (SrtSpec{AllowWrite: []string{"relative/path"}}).Validate(); err == nil {
		t.Fatal("relative allowWrite path must fail")
	}
	for _, badPort := range []int{-1, 0, 65536, 70000} {
		s := SrtSpec{AllowedLoopbackPorts: []int{7900, badPort}}
		s.Normalize()
		if err := s.Validate(); err == nil {
			t.Fatalf("Normalize()+Validate() must reject out-of-range port %d", badPort)
		}
	}
	if err := (SrtSpec{ControlSocket: "/run/a.sock", DevMuxSocket: "/run/a.sock"}).Validate(); err == nil {
		t.Fatal("devMuxSocket equal to controlSocket must fail")
	}
	if err := (SrtSpec{DevMuxSocket: "relative/dev-mux.sock"}).Validate(); err == nil {
		t.Fatal("relative devMuxSocket must fail")
	}
	if err := (SrtSpec{AllowedLoopbackPorts: []int{8008}, LoopbackPortMaps: []LoopbackPortMap{{LocalPort: 8008, HostPort: 41234}}}).Validate(); err == nil {
		t.Fatal("colliding loopbackPortMaps localPort must fail")
	}
	if err := (SrtSpec{LoopbackPortMaps: []LoopbackPortMap{{LocalPort: 8008, HostPort: 0}}}).Validate(); err == nil {
		t.Fatal("out-of-range loopbackPortMaps hostPort must fail")
	}
}

func TestSrtHarnessWriteAndDenyHelpers(t *testing.T) {
	home := "/home/alice"
	own := "/state/sessions/s1.own"

	claudeW := SrtClaudeWrite(home, own)
	if !slices.Contains(claudeW, "/home/alice/.claude/projects") || !slices.Contains(claudeW, own) {
		t.Fatalf("claude allowWrite: %v", claudeW)
	}
	for _, forbidden := range []string{
		"/home/alice", "/home/alice/.claude", "/home/alice/.claude.json",
		"/home/alice/.claude/.credentials.json", "/home/alice/.claude/hooks",
		"/home/alice/.claude/shell-snapshots", "/home/alice/.config", "/home/alice/go",
	} {
		if slices.Contains(claudeW, forbidden) {
			t.Errorf("claude allowWrite must never contain %s", forbidden)
		}
	}
	claudeDeny := SrtClaudeDenyWrite(home)
	for _, mustDeny := range []string{"/home/alice/.claude.json", "/home/alice/.claude/settings.json", "/home/alice/.claude/.credentials.json"} {
		if !slices.Contains(claudeDeny, mustDeny) {
			t.Errorf("claude denyWrite missing %s: %v", mustDeny, claudeDeny)
		}
	}

	agyW := SrtAntigravityWrite(home, own)
	if !slices.Contains(agyW, "/home/alice/.gemini/antigravity-cli/brain") || !slices.Contains(agyW, own) {
		t.Fatalf("antigravity allowWrite: %v", agyW)
	}
	for _, forbidden := range []string{"/home/alice/.gemini", "/home/alice/.gemini/config", "/home/alice/.gemini/antigravity-cli", "/home/alice/.gemini/antigravity-cli/antigravity-oauth-token"} {
		if slices.Contains(agyW, forbidden) {
			t.Errorf("antigravity allowWrite must never contain %s", forbidden)
		}
	}

	ocEnv := SrtOpenCodeEnv(own)
	if ocEnv[EnvXDGDataHome] != filepath.Join(own, "xdg-data") ||
		ocEnv[EnvXDGStateHome] != filepath.Join(own, "xdg-state") ||
		ocEnv[EnvXDGCacheHome] != filepath.Join(own, "xdg-cache") {
		t.Fatalf("opencode env: %v", ocEnv)
	}
	if codexEnv := SrtCodexEnv(own); codexEnv[EnvCodexHome] != filepath.Join(own, "codex") {
		t.Fatalf("codex env: %v", codexEnv)
	}
	cacheEnv := SrtCacheEnv("/state/walled-caches")
	if cacheEnv[EnvGoCache] != "/state/walled-caches/go-build" || cacheEnv[EnvGoModCache] != "/state/walled-caches/go-mod" {
		t.Fatalf("cache env: %v", cacheEnv)
	}
}

func TestSrtStrictDenyReadIncludesAllSecretsAndSockets(t *testing.T) {
	got := SrtStrictDenyRead(StrictDenyReadOpts{
		Home:          "/home/alice",
		UID:           1000,
		PrivateDir:    "/run/user/1000/ccmuxd/private",
		ConfigDir:     "/home/alice/.config/ccmuxd",
		RuntimeDir:    "/run/user/1000/ccmuxd",
		SessionsDir:   "/home/alice/.local/state/ccmux/sessions",
		SocketsDir:    "/run/user/1000/ccmuxd/s",
		JobsDir:       "/home/alice/.local/state/ccmux/jobs",
		ControlSocket: "/run/user/1000/ccmuxd/s/s1.d/srt-ctl.sock",
	})
	for _, want := range []string{
		"/home/alice/.ssh",
		"/home/alice/.config/ccmux",
		"/home/alice/.config/ccmuxd",
		"/home/alice/.config/gh",
		"/home/alice/.aws",
		"/home/alice/.claude/.credentials.json",
		"/tmp/tmux-1000",
		"/tmp/ccmux-hooks.sock",
		"/run/user/1000/ccmuxd/private",
		"/run/user/1000/ccmuxd/clipboard-token",
		"/run/user/1000/bus",
		"/run/user/1000/systemd/private",
		"/run/user/1000/cc-socks",
		"/run/user/1000/openssh_agent",
		"/run/user/1000/ssh-agent.socket",
		"/run/user/1000/keyring",
		"/run/user/1000/gnupg",
		"/run/user/1000/docker.sock",
		"/run/user/1000/podman",
		"/var/run/docker.sock",
		"/run/docker.sock",
		"/home/alice/.local/state/ccmux/sessions",
		"/run/user/1000/ccmuxd/s",
		"/home/alice/.local/state/ccmux/jobs",
		"/run/user/1000/ccmuxd/s/s1.d/srt-ctl.sock",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("strict denyRead missing %s: %v", want, got)
		}
	}
}

func TestSrtWorktreeOpensOnlySafeGitSubdirs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	wt := filepath.Join(dir, "wt", "task-1")
	os.MkdirAll(repo, 0o755)
	git := func(in string, args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = in
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git(repo, "init", "-q", "-b", "main")
	git(repo, "commit", "-q", "--allow-empty", "-m", "init")
	git(repo, "worktree", "add", "-q", "-b", "task/1", wt)

	if _, _, err := SrtWorktree(repo); err == nil {
		t.Fatal("main repo folder must be refused for worktree walls")
	}
	aw, dw, err := SrtWorktree(wt)
	if err != nil {
		t.Fatal(err)
	}
	dotGit := filepath.Join(repo, ".git")
	for _, want := range []string{wt, filepath.Join(dotGit, "objects"), filepath.Join(dotGit, "refs"), filepath.Join(dotGit, "logs"), filepath.Join(dotGit, "worktrees", "task-1")} {
		if !slices.Contains(aw, want) {
			t.Errorf("allowWrite missing %s: %v", want, aw)
		}
	}
	for _, never := range []string{repo, dotGit, filepath.Join(dotGit, "hooks"), filepath.Join(dotGit, "config")} {
		if slices.Contains(aw, never) {
			t.Errorf("allowWrite must never open %s: %v", never, aw)
		}
	}
	for _, sealed := range []string{filepath.Join(wt, ".git"), filepath.Join(dotGit, "hooks"), filepath.Join(dotGit, "config")} {
		if !slices.Contains(dw, sealed) {
			t.Errorf("denyWrite missing %s: %v", sealed, dw)
		}
	}
}

func TestLoopbackPort(t *testing.T) {
	cases := []struct {
		in   string
		port int
		ok   bool
	}{
		{"http://127.0.0.1:7900", 7900, true},
		{"http://localhost:7901/llm/pane/p1", 7901, true},
		{"http://[::1]:8930", 8930, true},
		{"https://example.com:443", 0, false},
		{"http://100.64.0.1:7900", 0, false},
		{"http://127.0.0.1", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		p, ok := LoopbackPort(c.in)
		if p != c.port || ok != c.ok {
			t.Errorf("LoopbackPort(%q) = (%d, %v), want (%d, %v)", c.in, p, ok, c.port, c.ok)
		}
	}
}
