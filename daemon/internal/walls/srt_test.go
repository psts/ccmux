package walls

import (
	"encoding/json"
	"net"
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
		GitHubPush:           true,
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
		"allowPublicInternet", "githubPush", "allowedLoopbackPorts", "loopbackPortMaps", "allowedDomains",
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

	ocW := SrtOpenCodeWrite(home, own)
	for _, want := range []string{own, filepath.Join(own, "xdg-data"), filepath.Join(own, "xdg-state"), filepath.Join(own, "xdg-cache")} {
		if !slices.Contains(ocW, want) {
			t.Errorf("opencode allowWrite missing %s: %v", want, ocW)
		}
	}
	for _, forbidden := range []string{home, filepath.Join(home, ".config"), filepath.Join(home, ".config", "opencode"), filepath.Join(home, ".local"), filepath.Join(home, ".cache")} {
		if slices.Contains(ocW, forbidden) {
			t.Errorf("opencode allowWrite must never contain %s", forbidden)
		}
	}
	for _, want := range []string{filepath.Join(home, ".config", "opencode"), filepath.Join(home, ".local", "share", "opencode")} {
		if !slices.Contains(SrtOpenCodeDenyWrite(home), want) {
			t.Errorf("opencode denyWrite missing %s", want)
		}
	}
	if SrtOpenCodeWrite(home, "") != nil || SrtOpenCodeEnv("") != nil {
		t.Errorf("empty ownDir must return nil for opencode helpers")
	}

	ocEnv := SrtOpenCodeEnv(own)
	if ocEnv[EnvXDGDataHome] != filepath.Join(own, "xdg-data") ||
		ocEnv[EnvXDGStateHome] != filepath.Join(own, "xdg-state") ||
		ocEnv[EnvXDGCacheHome] != filepath.Join(own, "xdg-cache") {
		t.Fatalf("opencode env: %v", ocEnv)
	}

	codexW := SrtCodexWrite(home, own)
	for _, want := range []string{own, filepath.Join(own, "codex")} {
		if !slices.Contains(codexW, want) {
			t.Errorf("codex allowWrite missing %s: %v", want, codexW)
		}
	}
	for _, forbidden := range []string{home, filepath.Join(home, ".codex"), filepath.Join(home, ".config")} {
		if slices.Contains(codexW, forbidden) {
			t.Errorf("codex allowWrite must never contain %s", forbidden)
		}
	}
	if !slices.Contains(SrtCodexDenyWrite(home), filepath.Join(home, ".codex")) {
		t.Errorf("codex denyWrite missing ~/.codex")
	}
	if SrtCodexWrite(home, "") != nil || SrtCodexEnv("") != nil {
		t.Errorf("empty ownDir must return nil for codex helpers")
	}
	if codexEnv := SrtCodexEnv(own); codexEnv[EnvCodexHome] != filepath.Join(own, "codex") {
		t.Fatalf("codex env: %v", codexEnv)
	}
	cacheEnv := SrtCacheEnv("/state/walled-caches")
	if cacheEnv[EnvGoCache] != "/state/walled-caches/go-build" || cacheEnv[EnvGoModCache] != "/state/walled-caches/go-mod" {
		t.Fatalf("cache env: %v", cacheEnv)
	}

	wrapped := FormatSrtShellCommand("/usr/bin/node", "/a/wrap.mjs", "/s/p1.sandbox.json", `codex -c "base=$URL" 'hi'`, map[string]string{
		"CODEX_HOME": "/own/codex",
		"GOCACHE":    "/caches/go-build",
	})
	wantWrapped := `env 'CODEX_HOME=/own/codex' 'GOCACHE=/caches/go-build' '/usr/bin/node' '/a/wrap.mjs' --spec '/s/p1.sandbox.json' -- sh -c 'codex -c "base=$URL" '\''hi'\'''`
	if wrapped != wantWrapped {
		t.Fatalf("FormatSrtShellCommand:\n got: %s\nwant: %s", wrapped, wantWrapped)
	}
	bareWrapped := FormatSrtShellCommand("/usr/bin/node", "/a/wrap.mjs", "/s/p1.sandbox.json", "opencode", nil)
	if strings.HasPrefix(bareWrapped, "env ") {
		t.Fatalf("empty env must omit env prefix: %s", bareWrapped)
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
		"/home/alice/.config/opencode",
		"/home/alice/.local/share/opencode",
		"/home/alice/.codex",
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

func TestSrtApplySSHOptIn(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config", "known_hosts", "id_ed25519", "custom_prod_key"} {
		if err := os.WriteFile(filepath.Join(sshDir, name), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sockPath := filepath.Join(t.TempDir(), "openssh_agent")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	baseDeny := []string{sshDir, sockPath, filepath.Join(home, ".aws")}

	// 1. Default (""): keeps ~/.ssh and agent socket denied (even custom paths), forwards nothing.
	customSock := filepath.Join(t.TempDir(), "custom-agent.sock")
	customLn, err := net.Listen("unix", customSock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { customLn.Close() })
	gotOff, gotOffAllow, gotSock := SrtApplySSHOptIn(baseDeny, home, SSHOptInOff, customSock)
	if gotSock != "" || len(gotOffAllow) != 0 || !slices.Contains(gotOff, sshDir) || !slices.Contains(gotOff, customSock) {
		t.Fatalf("off: deny=%v allow=%v sock=%q", gotOff, gotOffAllow, gotSock)
	}

	// 2. "agent": replaces ~/.ssh with per-entry denials (keeping config and
	// known_hosts readable), unmasks and returns SSH_AUTH_SOCK.
	gotAgent, gotAgentAllow, gotSock := SrtApplySSHOptIn(baseDeny, home, SSHOptInAgent, sockPath)
	if gotSock != sockPath || len(gotAgentAllow) != 0 {
		t.Fatalf("agent sock = %q allow = %v, want %q []", gotSock, gotAgentAllow, sockPath)
	}
	if slices.Contains(gotAgent, sshDir) || slices.Contains(gotAgent, sockPath) {
		t.Fatalf("agent must remove whole ~/.ssh and forwarded socket from denyRead: %v", gotAgent)
	}
	for _, mustHide := range []string{
		filepath.Join(sshDir, "id_ed25519"),
		filepath.Join(sshDir, "custom_prod_key"),
		filepath.Join(sshDir, "id_rsa"),
		filepath.Join(home, ".aws"),
	} {
		if !slices.Contains(gotAgent, mustHide) {
			t.Errorf("agent denyRead missing %s: %v", mustHide, gotAgent)
		}
	}
	for _, mustRead := range []string{filepath.Join(sshDir, "config"), filepath.Join(sshDir, "known_hosts")} {
		if slices.Contains(gotAgent, mustRead) {
			t.Errorf("agent denyRead must leave %s readable: %v", mustRead, gotAgent)
		}
	}

	// 2b. "agent" with socket nested under a denied parent dir (e.g. keyring/ssh)
	// returns the socket in allowRead so bwrap re-exposes just that socket.
	keyringDir := t.TempDir()
	nestedSock := filepath.Join(keyringDir, "ssh")
	nestedLn, err := net.Listen("unix", nestedSock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nestedLn.Close() })
	_, nestedAllow, gotNestedSock := SrtApplySSHOptIn([]string{sshDir, keyringDir}, home, SSHOptInAgent, nestedSock)
	if gotNestedSock != nestedSock || !slices.Equal(nestedAllow, []string{nestedSock}) {
		t.Fatalf("nested agent: sock=%q allow=%v, want %q [%s]", gotNestedSock, nestedAllow, nestedSock, nestedSock)
	}

	// Non-socket or missing SSH_AUTH_SOCK is ignored.
	regFile := filepath.Join(t.TempDir(), "not-a-sock")
	_ = os.WriteFile(regFile, nil, 0o600)
	if _, _, s := SrtApplySSHOptIn(baseDeny, home, SSHOptInAgent, regFile); s != "" {
		t.Fatalf("regular file must not be forwarded as SSH_AUTH_SOCK: %q", s)
	}
	if _, _, s := SrtApplySSHOptIn(baseDeny, home, SSHOptInAgent, "/no/such/sock"); s != "" {
		t.Fatalf("missing SSH_AUTH_SOCK must not be forwarded: %q", s)
	}

	// 3. "readonly": removes ~/.ssh from denyRead, keeps agent socket denied.
	gotRO, gotROAllow, gotSock := SrtApplySSHOptIn(baseDeny, home, SSHOptInReadOnly, customSock)
	if gotSock != "" || len(gotROAllow) != 0 || slices.Contains(gotRO, sshDir) || !slices.Contains(gotRO, customSock) {
		t.Fatalf("readonly: deny=%v allow=%v sock=%q", gotRO, gotROAllow, gotSock)
	}

	// 4. Symlinked SSH_AUTH_SOCK: both symlink path and resolved real target
	// must be denied when opt-in is off, and both unmasked under "agent".
	symLinkSock := filepath.Join(t.TempDir(), "agent-link.sock")
	if err := os.Symlink(customSock, symLinkSock); err != nil {
		t.Fatal(err)
	}
	gotSymOff, _, gotSymOffSock := SrtApplySSHOptIn(baseDeny, home, SSHOptInOff, symLinkSock)
	if gotSymOffSock != "" || !slices.Contains(gotSymOff, symLinkSock) || !slices.Contains(gotSymOff, customSock) {
		t.Fatalf("symlink off must deny both link and target: deny=%v sock=%q", gotSymOff, gotSymOffSock)
	}
	realParent := filepath.Dir(customSock)
	gotSymAgent, gotSymAllow, gotSymAgentSock := SrtApplySSHOptIn([]string{sshDir, realParent}, home, SSHOptInAgent, symLinkSock)
	if gotSymAgentSock != symLinkSock || !slices.Contains(gotSymAllow, customSock) {
		t.Fatalf("symlink agent: sock=%q allow=%v deny=%v", gotSymAgentSock, gotSymAllow, gotSymAgent)
	}

	// 5. Socket living inside ~/.ssh/ must not remain in denyRead under "agent".
	inSSHSock := filepath.Join(sshDir, "ssh_auth_sock")
	if err := os.Symlink(customSock, inSSHSock); err != nil {
		t.Fatal(err)
	}
	gotInSSH, _, gotInSSHSock := SrtApplySSHOptIn(baseDeny, home, SSHOptInAgent, inSSHSock)
	if gotInSSHSock != inSSHSock || slices.Contains(gotInSSH, inSSHSock) || slices.Contains(gotInSSH, customSock) {
		t.Fatalf("in-ssh agent sock must be unmasked: sock=%q deny=%v", gotInSSHSock, gotInSSH)
	}
}

func TestSrtRepoStandardDenyWriteLinkedWorktreeKeepsOwnGitDirWritable(t *testing.T) {
	base := t.TempDir()
	mainRepo := filepath.Join(base, "main")
	dotGit := filepath.Join(mainRepo, ".git")
	ownWTDir := filepath.Join(dotGit, "worktrees", "wt-own")
	sibWTDir := filepath.Join(dotGit, "worktrees", "wt-sibling")
	wtPath := filepath.Join(base, "wt-own")
	for _, d := range []string{dotGit, filepath.Join(dotGit, "objects"), ownWTDir, sibWTDir, wtPath} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, head := range []string{filepath.Join(dotGit, "HEAD"), filepath.Join(ownWTDir, "HEAD")} {
		if err := os.WriteFile(head, []byte("ref: refs/heads/main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ownWTDir, "commondir"), []byte("../..\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ownWTDir, "gitdir"), []byte(filepath.Join(wtPath, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtPath, ".git"), []byte("gitdir: "+ownWTDir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Main repo seals all of .git/worktrees.
	mainDeny, err := SrtRepoStandardDenyWrite(mainRepo)
	if err != nil {
		t.Fatalf("main SrtRepoStandardDenyWrite: %v", err)
	}
	if !slices.Contains(mainDeny, filepath.Join(dotGit, "worktrees")) || !slices.Contains(mainDeny, filepath.Join(dotGit, "commondir")) {
		t.Fatalf("main repo denyWrite missing .git/worktrees or .git/commondir: %v", mainDeny)
	}

	// Linked worktree narrows allowWrite to git.Dir + objects/refs/logs (never
	// opening dotGit or dotGit/worktrees writable for existing or future siblings),
	// while keeping its own git.Dir writable and sealing pointer/config files.
	wtAllow, err := SrtRepoStandardWrite(wtPath, "")
	if err != nil {
		t.Fatalf("linked worktree SrtRepoStandardWrite: %v", err)
	}
	if slices.Contains(wtAllow, dotGit) || slices.Contains(wtAllow, filepath.Join(dotGit, "worktrees")) {
		t.Fatalf("linked worktree allowWrite must not open whole .git or .git/worktrees: %v", wtAllow)
	}
	for _, want := range []string{
		wtPath,
		ownWTDir,
		filepath.Join(dotGit, "objects"),
		filepath.Join(dotGit, "refs"),
		filepath.Join(dotGit, "logs"),
	} {
		if !slices.Contains(wtAllow, want) {
			t.Errorf("linked worktree allowWrite missing %s: %v", want, wtAllow)
		}
	}

	wtDeny, err := SrtRepoStandardDenyWrite(wtPath)
	if err != nil {
		t.Fatalf("linked worktree SrtRepoStandardDenyWrite: %v", err)
	}
	if slices.Contains(wtDeny, filepath.Join(dotGit, "worktrees")) || slices.Contains(wtDeny, ownWTDir) {
		t.Fatalf("linked worktree denyWrite must not overlay own git.Dir: %v", wtDeny)
	}
	for _, want := range []string{
		filepath.Join(wtPath, ".git"),
		filepath.Join(ownWTDir, "commondir"),
		filepath.Join(ownWTDir, "gitdir"),
		filepath.Join(ownWTDir, "config.worktree"),
		filepath.Join(dotGit, "hooks"),
		filepath.Join(dotGit, "config"),
	} {
		if !slices.Contains(wtDeny, want) {
			t.Errorf("linked worktree denyWrite missing %s: %v", want, wtDeny)
		}
	}
}

// A link above a daemon folder is resolved, or srt drops the folder; the
// folder's own name never is, or a link there would open its target.
func TestOpenDaemonDirsResolvesOnlyWhatIsAboveTheFolder(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real, elsewhere := filepath.Join(root, "real-state"), filepath.Join(root, "elsewhere")
	for _, dir := range []string{real, elsewhere} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "link")
	for from, to := range map[string]string{link: real, filepath.Join(real, "own"): elsewhere} {
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	repoDir := filepath.Join(link, "a-persons-folder")
	spec := SrtSpec{AllowWrite: []string{repoDir}}
	// caches does not exist yet: opening makes nothing.
	if err := spec.OpenDaemonDirs(filepath.Join(link, "caches"), filepath.Join(link, "own")); err != nil {
		t.Fatal(err)
	}
	opened := []string{filepath.Join(real, "caches"), filepath.Join(real, "own")}
	if want := append([]string{repoDir}, opened...); !slices.Equal(spec.AllowWrite, want) {
		t.Errorf("AllowWrite = %v, want %v", spec.AllowWrite, want)
	}
	if !slices.Equal(spec.CheckWriteDirs, opened) {
		t.Errorf("CheckWriteDirs = %v, want %v", spec.CheckWriteDirs, opened)
	}
	if _, err := os.Lstat(opened[0]); !os.IsNotExist(err) {
		t.Errorf("opening a folder made it: %v", err)
	}
	if err := spec.OpenDaemonDirs(filepath.Join(root, "gone", "caches")); err == nil {
		t.Error("a folder whose parent is missing was opened")
	}
}

func TestSrtRepoStandardDenyWriteEnsuresGitDirsAndReplacesPlaceholders(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q", "-b", "main")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	dotGit := filepath.Join(repo, ".git")

	// 1. Fresh repo (missing .git/worktrees and .git/modules): creates all three as real directories.
	if err := os.RemoveAll(filepath.Join(dotGit, "hooks")); err != nil {
		t.Fatal(err)
	}
	deny, err := SrtRepoStandardDenyWrite(repo)
	if err != nil {
		t.Fatalf("fresh SrtRepoStandardDenyWrite: %v", err)
	}
	for _, sub := range []string{"hooks", "modules", "worktrees"} {
		p := filepath.Join(dotGit, sub)
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() {
			t.Fatalf("fresh %s must be a real directory, got fi=%v err=%v", p, fi, err)
		}
		if !slices.Contains(deny, p) {
			t.Errorf("fresh denyWrite missing %s: %v", p, deny)
		}
	}

	// 2. Pre-existing 0-byte placeholder files at .git/hooks, .git/modules, and .git/worktrees
	// (left by earlier bwrap runs) are replaced with real directories.
	for _, sub := range []string{"hooks", "modules", "worktrees"} {
		p := filepath.Join(dotGit, sub)
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o444); err != nil {
			t.Fatal(err)
		}
	}
	deny, err = SrtRepoStandardDenyWrite(repo)
	if err != nil {
		t.Fatalf("SrtRepoStandardDenyWrite with placeholders: %v", err)
	}
	for _, sub := range []string{"hooks", "modules", "worktrees"} {
		p := filepath.Join(dotGit, sub)
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() {
			t.Fatalf("%s must be a real directory, got fi=%v err=%v", p, fi, err)
		}
		if !slices.Contains(deny, p) {
			t.Errorf("denyWrite missing %s: %v", p, deny)
		}
	}

	// 3. Non-empty file or symlink at hooks, modules, or worktrees fails closed without altering it.
	for _, sub := range []string{"hooks", "modules", "worktrees"} {
		p := filepath.Join(dotGit, sub)
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := SrtRepoStandardDenyWrite(repo); err == nil {
			t.Fatalf("non-empty .git/%s file must fail closed", sub)
		}
		if got, _ := os.ReadFile(p); string(got) != "keep" {
			t.Fatalf("non-empty .git/%s altered: %q", sub, got)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), p); err != nil {
			t.Fatal(err)
		}
		if _, err := SrtRepoStandardDenyWrite(repo); err == nil {
			t.Fatalf("symlinked .git/%s must fail closed", sub)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}
