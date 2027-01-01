package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

func paneSandboxStateDir() string {
	return filepath.Join(filepath.Dir(runnerStateDir()), "pane-sandbox")
}

func paneSandboxRuntimeDir() string {
	return filepath.Join(runtimeDir(), "p")
}

func (s *sandbox) paneStateDir() string {
	if s.paneState != "" {
		return s.paneState
	}
	return paneSandboxStateDir()
}

func (s *sandbox) paneRunDir() string {
	if s.paneRuntime != "" {
		return s.paneRuntime
	}
	return paneSandboxRuntimeDir()
}

func validPaneFileID(paneID string) bool {
	return paneID != "" && paneID != "." && paneID != ".." && !strings.ContainsAny(paneID, "/\\\x00")
}

type paneSandboxPaths struct {
	stateDir string
	runDir   string
	ownDir   string
	specFile string
	ctlSock  string
	violFile string
}

func (s *sandbox) panePaths(paneID string) paneSandboxPaths {
	stateDir := s.paneStateDir()
	runDir := s.paneRunDir()
	return paneSandboxPaths{
		stateDir: stateDir,
		runDir:   runDir,
		ownDir:   filepath.Join(stateDir, paneID+".own"),
		specFile: filepath.Join(stateDir, paneID+".sandbox.json"),
		ctlSock:  filepath.Join(runDir, paneID+".srt-ctl.sock"),
		violFile: filepath.Join(stateDir, paneID+".violations.jsonl"),
	}
}

func skipPaneSandbox(ws *model.Workspace, pane *model.Pane, cmd string) bool {
	if ws == nil || pane == nil || cmd == "" {
		return true
	}
	return ws.Agent != "" || pane.Agent != ""
}

// paneSrtCommand is manager.Manager.PaneSandbox: wraps a tmux-hosted harness
// launch command (OpenCode, Codex, Claude, etc.) through srtwrap when global
// Sandbox is on and the workspace's repo policy is not "off". Fails closed if
// settings/policy are unreadable or the host lacks srt readiness.
func (s *sandbox) paneSrtCommand(ws *model.Workspace, pane *model.Pane, cmd string) (string, error) {
	if skipPaneSandbox(ws, pane, cmd) {
		return cmd, nil
	}
	if !validPaneFileID(pane.ID) {
		return "", fmt.Errorf("invalid pane id for sandbox: %q", pane.ID)
	}
	spec, env, pp, err := s.paneSrtSpec(ws, pane)
	if err != nil {
		return "", err
	}
	if spec == nil {
		return cmd, nil
	}
	return s.materializePaneCommand(pp.specFile, spec, cmd, env)
}

func (s *sandbox) materializePaneCommand(specFile string, spec *walls.SrtSpec, cmd string, env map[string]string) (string, error) {
	if s.srtWrap == nil {
		return "", errors.New("srt sandbox wrapper is not configured")
	}
	script, node, err := s.srtWrap()
	if err != nil {
		return "", fmt.Errorf("srt sandbox wrapper: %w", err)
	}
	if err := writePaneSandboxFile(specFile, spec); err != nil {
		return "", fmt.Errorf("write pane sandbox spec: %w", err)
	}
	return walls.FormatSrtShellCommand(node, script, specFile, cmd, env), nil
}

// cleanupPaneSandbox is manager.Manager.CleanupPaneSandbox: removes per-pane
// sandbox spec, control socket, and violation log files when a pane closes.
// Permanent deletions (KillWorkspace, dropped pane, failed initial start) also
// remove ownDir; archive and cold-stop keep ownDir for revival.
func (s *sandbox) cleanupPaneSandbox(paneID string, permanent bool) {
	if !validPaneFileID(paneID) {
		return
	}
	pp := s.panePaths(paneID)
	for _, p := range []string{pp.specFile, pp.ctlSock, pp.violFile} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			log.Printf("sandbox: remove %s: %v", p, err)
		}
	}
	if permanent {
		if err := os.RemoveAll(pp.ownDir); err != nil {
			log.Printf("sandbox: remove %s: %v", pp.ownDir, err)
		}
		return
	}
	if err := os.RemoveAll(filepath.Join(pp.ownDir, "tmp")); err != nil {
		log.Printf("sandbox: remove %s: %v", filepath.Join(pp.ownDir, "tmp"), err)
	}
}

func (s *sandbox) ensurePaneDirs(pp paneSandboxPaths) error {
	if err := s.ensureHiddenDirs(); err != nil {
		return err
	}
	for _, dir := range []string{s.caches, pp.stateDir, pp.runDir, pp.ownDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("pane sandbox folder %s: %w", dir, err)
		}
	}
	return nil
}

func (s *sandbox) paneSrtSpec(ws *model.Workspace, pane *model.Pane) (*walls.SrtSpec, map[string]string, paneSandboxPaths, error) {
	sess := paneRunnerSession(ws, pane)
	res, err := s.resolveSessionPolicy(sess)
	if err != nil || !panePolicyWalled(res) {
		return nil, nil, paneSandboxPaths{}, err
	}
	if err := s.host.SrtReady(); err != nil {
		return nil, nil, paneSandboxPaths{}, err
	}
	pp := s.panePaths(pane.ID)
	if err := s.ensurePaneDirs(pp); err != nil {
		return nil, nil, paneSandboxPaths{}, err
	}
	allowWrite, denyWrite, env, checkWriteDir, err := s.paneSrtPaths(pane.Harness, pp.ownDir, res)
	if err != nil {
		return nil, nil, paneSandboxPaths{}, err
	}
	spec, err := s.buildPaneSrtSpec(sess, pp, res, allowWrite, denyWrite, checkWriteDir)
	if err != nil {
		return nil, nil, paneSandboxPaths{}, err
	}
	if err := spec.Validate(); err != nil {
		return nil, nil, paneSandboxPaths{}, fmt.Errorf("invalid pane sandbox spec: %w", err)
	}
	return spec, env, pp, nil
}

func paneRunnerSession(ws *model.Workspace, pane *model.Pane) store.RunnerSession {
	repo := ws.RepoPath
	if repo == "" {
		repo = pane.CWD
	}
	return store.RunnerSession{ID: pane.ID, WorkspaceID: ws.ID, Repo: repo, Cwd: pane.CWD}
}

func panePolicyWalled(res resolvedSessionSandbox) bool {
	return !res.isAgent && res.globalOn && res.mode != walls.RepoModeOff
}

func (s *sandbox) buildPaneSrtSpec(sess store.RunnerSession, pp paneSandboxPaths, res resolvedSessionSandbox, allowWrite, denyWrite []string, checkWriteDir string) (*walls.SrtSpec, error) {
	plan, err := s.loopbackPlan(sess, res)
	if err != nil {
		return nil, err
	}
	allowedPorts, portMaps := s.bridgeLoopback(plan)
	sshOptIn := s.effectiveSSHOptIn(sess, res)
	denyRead, sshAllowRead, sshSock, err := s.paneDenyRead(pp, res, sshOptIn)
	if err != nil {
		return nil, err
	}
	sshAgentSocks := s.sshAgentSocketsForSpec(sshSock)
	unixSocks := append(s.paneUnixSockets(), sshAgentSocks...)
	allowRead := append([]string{pp.ownDir}, sshAllowRead...)
	spec := &walls.SrtSpec{
		AllowWrite:           allowWrite,
		DenyWrite:            denyWrite,
		AllowRead:            allowRead,
		DenyRead:             denyRead,
		AllowPublicInternet:  true,
		GitHubPush:           res.mode == walls.RepoModeStandard,
		AllowSSHAgent:        sshSock != "",
		SSHAgentSockets:      sshAgentSocks,
		AllowedLoopbackPorts: allowedPorts,
		LoopbackPortMaps:     portMaps,
		AllowedHosts:         s.srtSessionAllowedHosts(res, plan),
		AllowUnixSockets:     unixSocks,
		AllowAllUnixSockets:  runtime.GOOS == "linux",
		IgnoreViolations:     walls.SrtIgnoreViolations(s.home),
		ControlSocket:        pp.ctlSock,
		ViolationLog:         pp.violFile,
		CheckWriteDir:        checkWriteDir,
		CheckReadOnlyDir:     s.home,
		CheckHiddenPaths:     s.srtHiddenChecks(pp.ctlSock, sshOptIn),
	}
	return s.finishSrtSpec(spec, pp.ownDir)
}

func (s *sandbox) paneSrtPaths(harnessName, ownDir string, res resolvedSessionSandbox) (allowWrite, denyWrite []string, env map[string]string, checkWriteDir string, err error) {
	allowWrite, denyWrite, env, err = s.paneHarnessSrt(harnessName, ownDir)
	if err != nil {
		return nil, nil, nil, "", err
	}
	if s.home != "" {
		denyWrite = append(denyWrite, filepath.Join(s.home, ".ssh"))
	}
	// Never bind-mount host /tmp into tmux panes (which lack systemd PrivateTmp):
	// /tmp is masked by a fresh tmpfs via paneDenyRead, and TMPDIR points into
	// a private per-pane temp folder under ownDir.
	paneTmpDir := filepath.Join(ownDir, "tmp")
	allowWrite = append(allowWrite, paneTmpDir)
	env["TMPDIR"] = paneTmpDir
	for _, dir := range allowWrite {
		if strings.HasPrefix(dir, ownDir+string(filepath.Separator)) {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return nil, nil, nil, "", fmt.Errorf("harness state folder %s: %w", dir, err)
			}
		}
	}
	allowWrite = append(allowWrite, s.caches)
	allowWrite = append(allowWrite, res.set.ExtraWrite...)
	checkWriteDir = ownDir
	if res.mode != walls.RepoModeStandard {
		return allowWrite, denyWrite, env, checkWriteDir, nil
	}
	stdW, err := walls.SrtRepoStandardWrite(res.repo, res.sharedRepo)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("its repo cannot be walled: %w", err)
	}
	stdD, err := walls.SrtRepoStandardDenyWrite(res.repo)
	if err != nil {
		return nil, nil, nil, "", fmt.Errorf("its repo cannot be walled: %w", err)
	}
	allowWrite = append(allowWrite, stdW...)
	allowWrite = append(allowWrite, res.policy.ExtraWrite...)
	denyWrite = append(denyWrite, stdD...)
	if res.repo != "" {
		checkWriteDir = res.repo
	}
	return allowWrite, denyWrite, env, checkWriteDir, nil
}

func (s *sandbox) paneHarnessSrt(harnessName, ownDir string) (allowWrite, denyWrite []string, env map[string]string, err error) {
	env = mergeEnvMaps(walls.SrtCacheEnv(s.caches), nil)
	switch harnessName {
	case "opencode":
		return walls.SrtOpenCodeWrite(s.home, ownDir), walls.SrtOpenCodeDenyWrite(s.home), mergeEnvMaps(env, walls.SrtOpenCodeEnv(ownDir)), nil
	case "codex":
		if err := ensureCodexHomeDir(s.home, ownDir, true); err != nil {
			return nil, nil, nil, err
		}
		return walls.SrtCodexWrite(s.home, ownDir), walls.SrtCodexDenyWrite(s.home), mergeEnvMaps(env, walls.SrtCodexEnv(ownDir)), nil
	case harness.Builtin:
		if err := walls.MakeClaudeFolders(s.home); err != nil {
			log.Printf("sandbox: a folder Claude Code needs behind walls could not be made: %v", err)
		}
		return walls.SrtClaudeWrite(s.home, ownDir), walls.SrtClaudeDenyWrite(s.home), env, nil
	default:
		return []string{ownDir}, walls.SrtClaudeDenyWrite(s.home), env, nil
	}
}

func (s *sandbox) paneDenyRead(pp paneSandboxPaths, res resolvedSessionSandbox, sshOptIn string) ([]string, []string, string, error) {
	deny := walls.SrtStrictDenyRead(walls.StrictDenyReadOpts{
		Home:          s.home,
		UID:           os.Getuid(),
		PrivateDir:    privateDir(),
		ConfigDir:     configDir(),
		RuntimeDir:    runtimeDir(),
		SessionsDir:   s.sessions,
		SocketsDir:    s.sockets,
		JobsDir:       s.jobs,
		ControlSocket: pp.ctlSock,
	})
	// Tmux panes run outside systemd PrivateTmp=yes; denyRead on /tmp makes srt
	// mount a fresh isolated tmpfs over /tmp, hiding /tmp/ccmux-zsh-* and host
	// /tmp/ssh-* sockets (while SrtApplySSHOptIn re-allows a specific SSH agent
	// socket via allowRead only when sshOptIn=="agent").
	deny = append(deny, "/tmp", pp.stateDir, pp.runDir)
	if res.policy.DenyRepoEnv && res.repo != "" {
		envDeny, err := walls.SrtRepoEnvDenyRead(res.repo)
		if err != nil {
			return nil, nil, "", err
		}
		deny = append(deny, envDeny...)
	}
	outDeny, allowRead, sock := walls.SrtApplySSHOptIn(deny, s.home, sshOptIn, s.hostSSHAuthSock())
	return outDeny, allowRead, sock, nil
}

func (s *sandbox) paneUnixSockets() []string {
	if s.hooksSock == "" {
		return nil
	}
	return []string{s.hooksSock}
}

func mergeEnvMaps(base, overlay map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(overlay))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out
}

func writePaneSandboxFile(path string, spec *walls.SrtSpec) error {
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
