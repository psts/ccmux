package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/api"
	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/jobs"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/todos"
	"ccmux.dev/ccmuxd/internal/tunnels"
	"ccmux.dev/ccmuxd/internal/walls"
	"ccmux.dev/ccmuxd/internal/wtsweep"
)

// The sandbox (internal/walls) as this daemon applies it: which units are
// walled and into what, from the Sandbox tab's settings, read at every
// start of a unit. The caps are in the two unit templates; the walls are a
// drop-in file per unit, and each walled unit proves them itself before it
// does any work.
//
// What is walled is task and thread work: a thread's members and a task's
// builders (the sessions with a role), and the jobs that merge and tidy
// their work. A repo's own session, a person's plain session and a role
// agent run open, under the caps only: they work in the person's own
// folders, by design.

type tunnelLister interface {
	AllowedFor(repoKey, windowID string) ([]tunnels.ActiveTunnel, error)
}

// sandbox is the daemon's side of the walls.
type sandbox struct {
	settings func() (walls.Settings, error)
	host     *walls.Prober
	home     string
	mgr      *manager.Manager
	agents   *agent.Store
	// repoSandbox reads per-repo RepoPolicy by main repo path (store.RepoSandbox).
	repoSandbox func(repoKey string) (walls.RepoPolicy, bool, error)
	repoKeys    *todos.Keys
	// tunnels resolves host-managed SSH tunnels authorized for a repo or window.
	tunnels tunnelLister
	// templates writes the two unit templates with the caps given; set by
	// wireRunners once it knows the templates' names.
	templates func(walls.Caps) error
	// sessions and jobs are the folders every session, and every job,
	// shares: a job sees nothing of the sessions' and a session nothing of
	// the jobs' (each sees its own part of its own kind's, runner.Config.plan
	// and jobs.Manager.wall). Set by wireRunners; "" for none.
	sessions, sockets, jobs string
	// caches holds the caches walled units have in place of the person's
	// own (walls.ApartCaches / walls.SrtCacheEnv).
	caches string
	// srtWrap returns the bundled srtwrap script and node binary paths.
	srtWrap func() (script, node string, err error)
	// paneState and paneRuntime hold per-pane srt specs/violations/own dirs
	// and host-side control sockets for tmux-hosted harnesses. Empty defaults
	// to paneSandboxStateDir() and paneSandboxRuntimeDir().
	paneState, paneRuntime string
	// Addresses bridged into srt-walled runner sessions.
	localURL, llmProxyURL, hooksSock, chromePoolURL string
	// siblingBridge forwards ephemeral host loopback ports to same-window
	// sibling workspaces (whether unsandboxed or behind their own dev-mux.sock).
	siblingBridge *devhost.Forwarder
	// sshAuthSock returns the host's SSH_AUTH_SOCK path (defaults to os.Getenv).
	sshAuthSock func() string
	// wantBrowser installs the browser of the middle level in the background
	// when it is missing (browserinstall.go); nil installs none.
	wantBrowser func()
	// team reads a task builder's own ports and its teammates' test servers
	// from the registry (sandboxteam.go); nil for a daemon with no task queue.
	team func(store.RunnerSession) (teamPorts, error)
}

func newSandbox(mgr *manager.Manager) *sandbox {
	home, _ := os.UserHomeDir()
	sb := &sandbox{
		home:     home,
		mgr:      mgr,
		repoKeys: &todos.Keys{},
		caches:   walledCachesDir(),
		host:     &walls.Prober{Self: selfExecutable(), Home: home},
	}
	if mgr != nil {
		sb.settings = mgr.Sandbox
		sb.localURL = mgr.LocalURL
		sb.llmProxyURL = mgr.LLMProxyURL
		sb.hooksSock = mgr.HooksSocket
	}
	return sb
}

// walledCachesDir is where the walled units' own caches are kept, beside
// the sessions' state: it outlives a reboot, and a cold cache costs a
// whole build.
func walledCachesDir() string {
	return filepath.Join(filepath.Dir(runnerStateDir()), "walled-caches")
}

// secrets is what of the daemon's own a walled unit must not reach,
// because whoever holds it acts outside the walls: the folder with the
// token its API wants from this machine (apitoken.go), its config folder
// (the registry with every account's key, the secret every pane's bus
// token is made from, the node's tailnet key), and the clipboard pipe's
// token. Claude Code's own sockets are with them: each session listens
// there for messages from the others.
func secrets() []string {
	return []string{
		privateDir(), configDir(), filepath.Join(runtimeDir(), "clipboard-token"),
		fmt.Sprintf("/run/user/%d/cc-socks", os.Getuid()),
	}
}

// serve gives the Settings page its Sandbox tab, now that both templates'
// names are known, and asks the host once what it allows, off the start's
// path: the page then has the answer, and so has the first walled start.
func (s *sandbox) serve(api *api.Server, runnerPaths runner.Paths, jobPaths *jobs.Paths) {
	s.templates = writeTemplates(runnerPaths, jobPaths)
	api.SetSandbox(s)
	go s.Host(true)
}

// caps are the caps the unit templates are written with at this daemon's
// start. Settings that cannot be read are the defaults for that: a
// template has to say something, and the defaults only stop a runaway.
func (s *sandbox) caps() walls.Caps {
	set, err := s.settings()
	if err != nil {
		log.Printf("sandbox: settings unreadable, the units' caps are the defaults: %v", err)
		set = walls.Defaults()
	}
	return set.Caps()
}

// Host is what this host allows: asked now when fresh, else the last
// answer.
func (s *sandbox) Host(fresh bool) walls.Host {
	if fresh {
		return s.host.Probe()
	}
	return s.host.Last()
}

// Apply makes the units' caps what the settings say now. systemd applies
// them to the running units too.
func (s *sandbox) Apply(set walls.Settings) error {
	if set.On && s.wantBrowser != nil {
		s.wantBrowser()
	}
	if s.templates == nil {
		return nil
	}
	return s.templates(set.Caps())
}

// on reports whether a unit that does task or thread work is walled now.
// An error is a unit that must not start: the settings could not be read,
// or the sandbox is on and this host walls nothing.
func (s *sandbox) on() (walls.Settings, bool, error) {
	set, err := s.settings()
	if err != nil {
		return set, false, fmt.Errorf("the sandbox settings could not be read, so nothing is started on a guess: %w", err)
	}
	if !set.On {
		return set, false, nil
	}
	return set, true, s.host.Ready()
}

// base is the start of every plan: caches under home that are the walled
// units' own (walls.ApartCaches), the folders a person added, what must
// refuse a write as the proof (home itself, and the folder the units' own
// files live in), what is hidden (the user's bus, the daemon's secrets),
// and Claude Code's own folder as walls has it (walls/claude.go): its
// conversations opened, what its sessions source made the unit's own, its
// config sealed.
//
// A job gets the same of Claude Code's folder as a session: a repo's
// checks may drive Claude Code (this repo's do).
func (s *sandbox) base(set walls.Settings) (*walls.Plan, error) {
	if err := walls.MakeClaudeFolders(s.home); err != nil {
		log.Printf("sandbox: a folder Claude Code needs behind walls could not be made, so a walled turn may not save its conversation: %v", err)
	}
	plan := &walls.Plan{
		Caches:  append([]string(nil), set.ExtraWrite...),
		Outside: walls.Existing([]string{s.home, systemdUserDir()}),
		Hidden:  append(userBus(), secrets()...),
	}
	if err := plan.ApartCaches(s.home, s.caches); err != nil {
		return nil, err
	}
	plan.ClaudeHome(s.home)
	return plan, nil
}

// hide adds the shared folders of the other kind of unit to what a plan
// hides.
func hide(plan *walls.Plan, folders ...string) {
	for _, dir := range folders {
		if dir != "" {
			plan.Hidden = append(plan.Hidden, dir)
		}
	}
}

// userBus is the two sockets through which a process of this user asks
// its systemd to run something: the user's bus, and systemd's own socket.
// A walled unit must reach neither, or `systemd-run --user` is its way out.
func userBus() []string {
	dir := fmt.Sprintf("/run/user/%d", os.Getuid())
	return []string{filepath.Join(dir, "bus"), filepath.Join(dir, "systemd", "private")}
}

// srtOn reports whether a runner session with a role runs behind srtwrap now.
// Settings that cannot be read, or a host that lacks srt readiness while the
// sandbox is on, fail closed.
func (s *sandbox) srtOn() (walls.Settings, bool, error) {
	set, err := s.settings()
	if err != nil {
		return set, false, fmt.Errorf("the sandbox settings could not be read, so nothing is started on a guess: %w", err)
	}
	if !set.On {
		return set, false, nil
	}
	return set, true, s.host.SrtReady()
}

type resolvedSessionSandbox struct {
	mode       walls.RepoMode
	globalOn   bool
	isAgent    bool
	set        walls.Settings
	policy     walls.RepoPolicy
	repo       string
	sharedRepo string
}

func (s *sandbox) isAgentSession(sess store.RunnerSession) bool {
	if sess.Kind == store.SessionAgent {
		return true
	}
	if s.mgr != nil && sess.WorkspaceID != "" {
		if ws := s.mgr.Workspace(sess.WorkspaceID); ws != nil && ws.Agent != "" {
			return true
		}
	}
	return false
}

func (s *sandbox) repoOf(sess store.RunnerSession) string {
	if sess.Repo != "" {
		return sess.Repo
	}
	if s.mgr != nil && sess.WorkspaceID != "" {
		if ws := s.mgr.Workspace(sess.WorkspaceID); ws != nil && ws.RepoPath != "" {
			return ws.RepoPath
		}
	}
	return sess.Cwd
}

func (s *sandbox) sharedRepoDir(sess store.RunnerSession, repo string) string {
	if s.agents == nil || s.mgr == nil || sess.WorkspaceID == "" {
		return ""
	}
	bus := s.sharedRepoName(sess.WorkspaceID, repo)
	if bus == "" {
		return ""
	}
	for _, win := range s.mgr.Windows() {
		if slices.Contains(win.WorkspaceIDs, sess.WorkspaceID) {
			return filepath.Join(s.agents.SharedDir(win.ID, win.Name), bus)
		}
	}
	return ""
}

func (s *sandbox) sharedRepoName(wsID, repo string) string {
	bus := filepath.Base(repo)
	if repo == "" {
		if ws := s.mgr.Workspace(wsID); ws != nil {
			bus = ws.Name
		}
	}
	if bus == "" || bus == "." || bus == string(filepath.Separator) {
		return ""
	}
	return bus
}

func (s *sandbox) readRepoPolicy(repo string) (walls.RepoPolicy, error) {
	if s.repoSandbox == nil {
		return walls.DefaultRepoPolicy(), nil
	}
	if s.repoKeys == nil {
		s.repoKeys = &todos.Keys{}
	}
	key, err := s.repoKeys.Of(repo)
	if err != nil {
		return walls.RepoPolicy{}, fmt.Errorf("per-repo sandbox key could not be resolved: %w", err)
	}
	p, _, err := s.repoSandbox(key)
	if err != nil {
		return walls.RepoPolicy{}, fmt.Errorf("per-repo sandbox policy could not be read: %w", err)
	}
	return p, nil
}

func (s *sandbox) resolveSessionPolicy(sess store.RunnerSession) (resolvedSessionSandbox, error) {
	set, err := s.settings()
	if err != nil {
		return resolvedSessionSandbox{}, fmt.Errorf("the sandbox settings could not be read, so nothing is started on a guess: %w", err)
	}
	if s.isAgentSession(sess) {
		return resolvedSessionSandbox{mode: walls.RepoModeOff, globalOn: set.On, isAgent: true, set: set}, nil
	}
	if !set.On {
		return resolvedSessionSandbox{mode: walls.RepoModeOff, globalOn: false, set: set}, nil
	}
	repo := s.repoOf(sess)
	policy, err := s.readRepoPolicy(repo)
	if err != nil {
		return resolvedSessionSandbox{}, err
	}
	if sess.Role != "" {
		return memberSandbox(set, policy, repo), nil
	}
	return resolvedSessionSandbox{
		mode:       policy.Mode,
		globalOn:   true,
		set:        set,
		policy:     policy,
		repo:       repo,
		sharedRepo: s.sharedRepoDir(sess, repo),
	}, nil
}

// memberMode is how a task builder or a thread helper runs in a repo of this
// mode: open where the person switched the repo's sandbox off, the middle
// level (walls.RepoModeBuilder) where the repo is standard, and Strict
// everywhere else, an unknown mode included.
func memberMode(repo walls.RepoMode) walls.RepoMode {
	switch repo {
	case walls.RepoModeOff:
		return walls.RepoModeOff
	case walls.RepoModeStandard:
		return walls.RepoModeBuilder
	}
	return walls.RepoModeStrict
}

// memberSandbox is a builder's or a helper's sandbox in a repo with this
// policy. Only the middle level reads the policy (its allowed ports and
// hosts, and whether the repo's .env files are hidden); a Strict member
// carries none of it, so nothing of the repo's reaches it by accident. No
// member gets the window's shared folder.
func memberSandbox(set walls.Settings, policy walls.RepoPolicy, repo string) resolvedSessionSandbox {
	res := resolvedSessionSandbox{mode: memberMode(policy.Mode), globalOn: true, set: set}
	if res.mode == walls.RepoModeBuilder {
		res.policy, res.repo = policy, repo
	}
	return res
}

type siblingPort struct {
	wsID string
	port int
}

type siblingSig struct {
	WsID     string `json:"wsId"`
	Port     int    `json:"port"`
	HostPort int    `json:"hostPort,omitempty"`
}

func (s *sandbox) hostSSHAuthSock() string {
	if s.sshAuthSock != nil {
		return s.sshAuthSock()
	}
	return os.Getenv("SSH_AUTH_SOCK")
}

// effectiveSSHOptIn returns the active per-repo SSH opt-in ("agent" or
// "readonly") for Standard-mode interactive sessions only. Strict repo mode,
// task builders, and thread helpers always return "" (all of ~/.ssh denied).
func (s *sandbox) effectiveSSHOptIn(sess store.RunnerSession, res resolvedSessionSandbox) string {
	if res.mode != walls.RepoModeStandard || sess.Role != "" {
		return walls.SSHOptInOff
	}
	return res.policy.SSHOptIn
}

// sandboxSigInput is what a session's sandbox is made from, as its
// signature hashes it: a change in any of it marks the running session
// stale. The field names are the hash's, so renaming one marks every
// session stale once.
type sandboxSigInput struct {
	Schema          int              `json:"schema,omitempty"`
	GlobalOn        bool             `json:"globalOn"`
	Mode            walls.RepoMode   `json:"mode"`
	GlobalExtra     []string         `json:"globalExtra,omitempty"`
	Role            string           `json:"role,omitempty"`
	Policy          walls.RepoPolicy `json:"policy,omitempty"`
	SharedRepo      string           `json:"sharedRepo,omitempty"`
	ChromePoolPort  int              `json:"chromePoolPort,omitempty"`
	SiblingPorts    []siblingSig     `json:"siblingPorts,omitempty"`
	TunnelPorts     []int            `json:"tunnelPorts,omitempty"`
	SSHAgentSockets []string         `json:"sshAgentSockets,omitempty"`
	// ClaudeLogin is the login file a Standard Claude session with no role
	// is given (claudelogin.go); "" for every other, a member included.
	ClaudeLogin string `json:"claudeLogin,omitempty"`
	// MatePorts and MemberHosts are a member's in the middle level.
	MatePorts   []int    `json:"matePorts,omitempty"`
	MemberHosts []string `json:"memberHosts,omitempty"`
}

func (s *sandbox) sandboxSignature(sess store.RunnerSession, res resolvedSessionSandbox) (string, error) {
	in := sandboxSigInput{GlobalOn: res.globalOn, Mode: res.mode, Role: sess.Role}
	in.ClaudeLogin = s.srtClaudeLogin(sess, res)
	if res.globalOn && res.mode != walls.RepoModeOff {
		// Schema 3: sealed .git/commondir + pre-created runner/pane hidden dirs.
		in.Schema = 3
		in.GlobalExtra = append([]string(nil), res.set.ExtraWrite...)
		plan, err := s.loopbackPlan(sess, res)
		if err != nil {
			return "", err
		}
		in.TunnelPorts = plan.tunnels
		s.signPolicy(&in, sess, res, plan)
	}
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8]), nil
}

// signPolicy adds what of the repo's policy the session's mode uses, and
// nothing it ignores: a change the session would not feel must not mark it
// stale.
func (s *sandbox) signPolicy(in *sandboxSigInput, sess store.RunnerSession, res resolvedSessionSandbox, plan loopbackPlan) {
	switch {
	case res.mode == walls.RepoModeBuilder:
		// A member in the middle level: the repo's ports and hosts as it gets
		// them, its teammates' servers and the window's, and the .env switch.
		in.Policy = walls.RepoPolicy{Mode: res.policy.Mode, AllowedPorts: plan.repo, DenyRepoEnv: res.policy.DenyRepoEnv}
		in.MemberHosts = s.srtSessionAllowedHosts(res, plan)
		in.MatePorts = plan.mates
		in.SiblingPorts = s.siblingSignature(plan)
	case sess.Role != "":
		// A Strict member reads nothing of the repo's policy.
	case res.mode == walls.RepoModeStandard:
		in.Policy = res.policy
		in.SharedRepo = res.sharedRepo
		if p, ok := walls.LoopbackPort(s.chromePoolURL); ok {
			in.ChromePoolPort = p
		}
		in.SiblingPorts = s.siblingSignature(plan)
		if res.policy.SSHOptIn == walls.SSHOptInAgent {
			in.SSHAgentSockets = walls.SrtSSHAuthSockPaths(s.hostSSHAuthSock())
		}
	default:
		// Strict mode ignores Standard-only allowlists; hash only Mode and DenyRepoEnv.
		in.Policy = walls.RepoPolicy{Mode: res.policy.Mode, DenyRepoEnv: res.policy.DenyRepoEnv}
	}
}

func (s *sandbox) siblingSignature(plan loopbackPlan) []siblingSig {
	if len(plan.siblings) == 0 {
		return nil
	}
	out := make([]siblingSig, 0, len(plan.siblings))
	for _, sp := range plan.siblings {
		sig := siblingSig{WsID: sp.wsID, Port: sp.port}
		if s.siblingBridge != nil {
			sig.HostPort, _ = s.siblingBridge.Lookup(sp.wsID, sp.port)
		}
		out = append(out, sig)
	}
	return out
}

// SessionSandboxMeta implements api.sandboxSessionMeta: returns the effective
// sandbox mode, policy signature, and globalOn state for a session.
func (s *sandbox) SessionSandboxMeta(sess store.RunnerSession) (mode, sig string, globalOn bool, err error) {
	res, err := s.resolveSessionPolicy(sess)
	if err != nil {
		return "", "", false, err
	}
	if res.isAgent {
		return s.agentSandboxMeta(sess, res.globalOn)
	}
	sig, err = s.sandboxSignature(sess, res)
	if err != nil {
		return "", "", false, err
	}
	return string(res.mode), sig, res.globalOn, nil
}

func (s *sandbox) agentSandboxMeta(sess store.RunnerSession, globalOn bool) (mode, sig string, gOn bool, err error) {
	if s.agents == nil || sess.Name == "" {
		return string(walls.RepoModeOff), "", globalOn, nil
	}
	d, err := s.agents.Get(sess.Name)
	if errors.Is(err, agent.ErrNotFound) {
		return string(walls.RepoModeOff), "", globalOn, nil
	}
	if err != nil {
		return "", "", false, err
	}
	sdk, ok := agent.RunnerSDK(d.Harness)
	if d.Walls && ok && sdk != store.SDKClaude {
		return string(walls.RepoModeStrict), "", globalOn, nil
	}
	return string(walls.RepoModeOff), "", globalOn, nil
}

func (s *sandbox) sessionSandboxMeta(sess store.RunnerSession) (mode, sig string, err error) {
	mode, sig, _, err = s.SessionSandboxMeta(sess)
	return mode, sig, err
}

// sessionSrtSpec is runner.Config.SrtSpec:
//   - Role agents still run open (nil, nil).
//   - Task builders & thread helpers (sess.Role != "") run open in a repo
//     whose mode is Off, in the middle level (walls.RepoModeBuilder) in one
//     that is Standard, and Strict in every other.
//   - Regular repo sessions & co-workers (sess.Role == "", non-agent) follow
//     the repo's RepoPolicy (Standard / Strict / Off) when global Sandbox is on.
func (s *sandbox) sessionSrtSpec(sess store.RunnerSession, paths runner.Paths) (*walls.SrtSpec, error) {
	res, err := s.resolveSessionPolicy(sess)
	if err != nil || res.isAgent || !res.globalOn || res.mode == walls.RepoModeOff {
		return nil, err
	}
	if err := s.prepareSrtStart(); err != nil {
		return nil, err
	}
	allowWrite, denyWrite, checkWriteDir, err := s.srtSessionPaths(sess, paths, res)
	if err != nil {
		return nil, err
	}
	ctlSock := paths.ControlSocket(sess.ID)
	sshOptIn := s.effectiveSSHOptIn(sess, res)
	denyRead, allowRead, sshSock, err := s.srtSessionDenyRead(sess, paths, ctlSock, res, sshOptIn)
	if err != nil {
		return nil, err
	}
	sshAgentSocks := s.sshAgentSocketsForSpec(sshSock)
	unixSocks := append(s.srtUnixSockets(sess, paths), sshAgentSocks...)
	plan, err := s.loopbackPlan(sess, res)
	if err != nil {
		return nil, err
	}
	allowedPorts, portMaps := s.bridgeLoopback(plan)
	spec := &walls.SrtSpec{
		AllowWrite:           allowWrite,
		DenyWrite:            denyWrite,
		AllowRead:            allowRead,
		DenyRead:             denyRead,
		AllowPublicInternet:  true,
		GitHubPush:           res.mode == walls.RepoModeStandard && sess.Role == "",
		AllowSSHAgent:        sshSock != "",
		SSHAgentSockets:      sshAgentSocks,
		AllowedLoopbackPorts: allowedPorts,
		LoopbackPortMaps:     portMaps,
		AllowedHosts:         s.srtSessionAllowedHosts(res, plan),
		AllowUnixSockets:     unixSocks,
		// On Linux, srt's apply-seccomp blocks all socket(AF_UNIX, ...) calls
		// unconditionally, which breaks serve.mjs listening on WalledSocket and
		// hooks connecting to hooksSock. Keep Unix socket creation allowed and
		// isolate host sockets (user bus, systemd, cc-socks, docker, other
		// sessions, controlSocket) via bwrap denyRead mounts instead.
		AllowAllUnixSockets: runtime.GOOS == "linux",
		IgnoreViolations:    walls.SrtIgnoreViolations(s.home),
		ControlSocket:       ctlSock,
		DevMuxSocket:        paths.DevMuxSocket(sess.ID),
		ViolationLog:        paths.ViolationsFile(sess.ID),
		CheckWriteDir:       checkWriteDir,
		CheckReadOnlyDir:    s.home,
		CheckHiddenPaths:    s.srtHiddenChecks(ctlSock, sshOptIn),
		ClaudeLoginFile:     s.srtClaudeLogin(sess, res),
	}
	return s.finishSrtSpec(spec)
}

// agentSrtSpec builds the srt sandbox spec for a walled non-Claude role agent
// (Definition.Walls on antigravity, opencode, or codex). Writes are strictly
// restricted to the agent's own writeRoots (instance home + its folder in the
// window's shared folder), /tmp, walled caches, and its harness's own state
// folder; all repo folders and other agents' folders stay read-only. Fails
// closed if srt/bubblewrap is unavailable on the host or writeRoots is empty.
func (s *sandbox) agentSrtSpec(sess store.RunnerSession, paths runner.Paths, writeRoots []string) (*walls.SrtSpec, error) {
	if sess.Kind != store.SessionAgent {
		return nil, errors.New("agent sandbox spec called for a non-agent session")
	}
	switch sess.SDKName() {
	case store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex:
	default:
		return nil, fmt.Errorf("srt role-agent walls apply to antigravity, opencode, and codex only (got %q)", sess.SDKName())
	}
	if len(writeRoots) == 0 {
		return nil, errors.New("walled role agent has no write roots")
	}
	if err := s.prepareSrtStart(); err != nil {
		return nil, err
	}
	allowWrite, denyWrite, err := s.srtHarnessPaths(sess, paths.OwnDir(sess.ID))
	if err != nil {
		return nil, err
	}
	if s.home != "" {
		denyWrite = append(denyWrite, filepath.Join(s.home, ".ssh"))
	}
	allowWrite = append(allowWrite, "/tmp", s.caches)
	allowWrite = append(allowWrite, writeRoots...)
	ctlSock := paths.ControlSocket(sess.ID)
	denyRead := append(s.srtDenyRead(paths, ctlSock), walls.SrtSSHAuthSockPaths(s.hostSSHAuthSock())...)
	spec := &walls.SrtSpec{
		AllowWrite:           allowWrite,
		DenyWrite:            denyWrite,
		DenyRead:             denyRead,
		AllowPublicInternet:  true,
		AllowedLoopbackPorts: s.agentLoopbackPorts(sess),
		AllowUnixSockets:     s.srtUnixSockets(sess, paths),
		AllowAllUnixSockets:  runtime.GOOS == "linux",
		IgnoreViolations:     walls.SrtIgnoreViolations(s.home),
		ControlSocket:        ctlSock,
		DevMuxSocket:         paths.DevMuxSocket(sess.ID),
		ViolationLog:         paths.ViolationsFile(sess.ID),
		CheckWriteDir:        writeRoots[0],
		CheckReadOnlyDir:     s.home,
		CheckHiddenPaths:     s.srtHiddenChecks(ctlSock, walls.SSHOptInOff),
	}
	return s.finishSrtSpec(spec)
}

// agentLoopbackPorts returns only the loopback ports a walled role agent
// needs: ccmuxd's local bus/hooks/mediated-site-logins port, plus the LLM
// proxy port when pinned to a custom account. Direct unauthenticated
// chrome-pool is never bridged into a walled role agent (mediated site logins
// go through localURL instead).
func (s *sandbox) agentLoopbackPorts(sess store.RunnerSession) []int {
	var ports []int
	if p, ok := walls.LoopbackPort(s.localURL); ok {
		ports = append(ports, p)
	}
	if sess.LLMAccount != "" {
		if p, ok := walls.LoopbackPort(s.llmProxyURL); ok {
			ports = append(ports, p)
		}
	}
	return ports
}

// finishSrtSpec opens the shared caches, and the daemon-made folders named,
// in a spec that is otherwise complete, and puts it in order.
func (s *sandbox) finishSrtSpec(spec *walls.SrtSpec, own ...string) (*walls.SrtSpec, error) {
	if err := spec.OpenDaemonDirs(append(own, s.caches)...); err != nil {
		return nil, err
	}
	spec.Normalize()
	return spec, nil
}

func (s *sandbox) ensureHiddenDirs() error {
	for _, dir := range []string{s.paneStateDir(), s.paneRunDir(), s.sessions, s.sockets} {
		if dir == "" {
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("sandbox hidden folder %s: %w", dir, err)
		}
	}
	return nil
}

func (s *sandbox) prepareSrtStart() error {
	if err := s.host.SrtReady(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.caches, 0o700); err != nil {
		return fmt.Errorf("walled caches folder: %w", err)
	}
	return s.ensureHiddenDirs()
}

func (s *sandbox) sshAgentSocketsForSpec(sshSock string) []string {
	if sshSock == "" {
		return nil
	}
	return walls.SrtSSHAuthSockPaths(sshSock)
}

func (s *sandbox) srtSessionPaths(sess store.RunnerSession, paths runner.Paths, res resolvedSessionSandbox) (allowWrite, denyWrite []string, checkWriteDir string, err error) {
	ownDir := paths.OwnDir(sess.ID)
	allowWrite, denyWrite, err = s.srtHarnessPaths(sess, ownDir)
	if err != nil {
		return nil, nil, "", err
	}
	if s.home != "" {
		denyWrite = append(denyWrite, filepath.Join(s.home, ".ssh"))
	}
	allowWrite = append(allowWrite, "/tmp", s.caches)
	allowWrite = append(allowWrite, res.set.ExtraWrite...)
	checkWriteDir = ownDir
	if res.mode == walls.RepoModeStandard {
		stdW, err := walls.SrtRepoStandardWrite(res.repo, res.sharedRepo)
		if err != nil {
			return nil, nil, "", fmt.Errorf("its repo cannot be walled: %w", err)
		}
		stdD, err := walls.SrtRepoStandardDenyWrite(res.repo)
		if err != nil {
			return nil, nil, "", fmt.Errorf("its repo cannot be walled: %w", err)
		}
		allowWrite = append(allowWrite, stdW...)
		allowWrite = append(allowWrite, res.policy.ExtraWrite...)
		denyWrite = append(denyWrite, stdD...)
		if res.repo != "" {
			checkWriteDir = res.repo
		}
		return allowWrite, denyWrite, checkWriteDir, nil
	}
	if sess.Worktree != "" && sess.Cwd == sess.Worktree {
		wtWrite, wtDeny, err := walls.SrtWorktree(sess.Worktree)
		if err != nil {
			return nil, nil, "", fmt.Errorf("its worktree cannot be walled: %w", err)
		}
		allowWrite = append(allowWrite, wtWrite...)
		denyWrite = append(denyWrite, wtDeny...)
		checkWriteDir = sess.Worktree
	}
	return allowWrite, denyWrite, checkWriteDir, nil
}

func (s *sandbox) srtSessionDenyRead(sess store.RunnerSession, paths runner.Paths, ctlSock string, res resolvedSessionSandbox, sshOptIn string) ([]string, []string, string, error) {
	deny := s.srtDenyRead(paths, ctlSock)
	// A Strict member carries no policy (memberSandbox), so this is a repo's
	// own session or a member in the middle level.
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

// loopbackPlan is what of this host's loopback a session's sandbox reaches.
// The spec and the signature are both made from it, so they cannot drift.
type loopbackPlan struct {
	// ports are bridged port for port: ccmuxd, the LLM proxy, then what the
	// session's mode adds of repo, tunnels and mates below, and chrome-pool
	// for a repo's own Standard session.
	ports []int
	// repo is the repo's allowed ports as this session gets them.
	repo []int
	// tunnels is the host-managed SSH tunnels it is authorized for.
	tunnels []int
	// mates is the test servers of a builder's teammates.
	mates []int
	// siblings is the dev servers of the other repos in its window, each
	// through the daemon's forwarder (LoopbackPortMaps).
	siblings []siblingPort
	// never is what a member's sandbox must not reach here (sandboxteam.go);
	// empty for a repo's own session.
	never map[int]bool
}

// widened reports whether the session's mode opens the repo's allowed ports
// and hosts and its window's dev servers: a repo's own Standard session, and
// a member in the middle level.
func widened(res resolvedSessionSandbox) bool {
	return res.mode == walls.RepoModeStandard || res.mode == walls.RepoModeBuilder
}

// loopbackPlan builds a session's plan. Order matters: the window's dev
// servers come last and leave out every port already bridged, since srtwrap
// refuses a spec that bridges one port twice. For a member the never list is
// taken out at each step, whoever named the port: the repo, a tunnel, a
// teammate or a sibling.
func (s *sandbox) loopbackPlan(sess store.RunnerSession, res resolvedSessionSandbox) (loopbackPlan, error) {
	plan := loopbackPlan{ports: s.srtLoopbackPorts()}
	tunnelPorts, err := s.sessionTunnelPorts(sess)
	if err != nil {
		return plan, err
	}
	if res.mode == walls.RepoModeBuilder {
		team, err := s.teamOf(sess)
		if err != nil {
			return plan, err
		}
		plan.never = s.memberNever(team)
		plan.mates = withoutPorts(team.mates, plan.never)
	}
	plan.tunnels = withoutPorts(tunnelPorts, plan.never)
	if widened(res) {
		plan.repo = withoutPorts(res.policy.AllowedPorts, plan.never)
	}
	if p, ok := walls.LoopbackPort(s.chromePoolURL); ok && res.mode == walls.RepoModeStandard {
		plan.ports = append(plan.ports, p)
	}
	plan.ports = append(plan.ports, plan.repo...)
	plan.ports = append(plan.ports, plan.tunnels...)
	plan.ports = append(plan.ports, plan.mates...)
	if widened(res) {
		plan.siblings = withoutSiblings(s.siblingHostnamePorts(sess, plan.ports), plan.never)
	}
	return plan, nil
}

// teamOf is a builder's own ports and its teammates' servers; none on a
// daemon with no task queue.
func (s *sandbox) teamOf(sess store.RunnerSession) (teamPorts, error) {
	if s.team == nil {
		return teamPorts{}, nil
	}
	team, err := s.team(sess)
	if err != nil {
		return teamPorts{}, fmt.Errorf("its task's parts could not be read, so its teammates' servers are not guessed: %w", err)
	}
	return team, nil
}

// bridgeLoopback turns a plan into the spec's two lists: the ports bridged
// port for port, and the window's dev servers, each through a listener of
// the daemon's forwarder. With no forwarder they are bridged port for port.
func (s *sandbox) bridgeLoopback(plan loopbackPlan) ([]int, []walls.LoopbackPortMap) {
	ports := plan.ports
	if s.siblingBridge == nil {
		for _, sp := range plan.siblings {
			ports = append(ports, sp.port)
		}
		return ports, nil
	}
	var portMaps []walls.LoopbackPortMap
	for _, sp := range plan.siblings {
		hostPort, err := s.siblingBridge.Ensure(sp.wsID, sp.port)
		if err != nil {
			log.Printf("sandbox: sibling bridge for %s:%d failed: %v", sp.wsID, sp.port, err)
			continue
		}
		portMaps = append(portMaps, walls.LoopbackPortMap{LocalPort: sp.port, HostPort: hostPort})
	}
	return ports, portMaps
}

func (s *sandbox) sessionTunnelPorts(sess store.RunnerSession) ([]int, error) {
	if s.tunnels == nil {
		return nil, nil
	}
	repoKey := s.sessionRepoKey(sess)
	windowID := s.sessionWindowID(sess)
	allowed, err := s.tunnels.AllowedFor(repoKey, windowID)
	if err != nil {
		return nil, fmt.Errorf("tunnels could not be read: %w", err)
	}
	if len(allowed) == 0 {
		return nil, nil
	}
	seen := make(map[int]bool, len(allowed))
	ports := make([]int, 0, len(allowed))
	for _, item := range allowed {
		p := item.Tunnel.LocalPort
		if p < 1024 || p > 65535 || seen[p] {
			continue
		}
		seen[p] = true
		ports = append(ports, p)
	}
	sort.Ints(ports)
	return ports, nil
}

func (s *sandbox) sessionRepoKey(sess store.RunnerSession) string {
	repo := s.repoOf(sess)
	if repo == "" {
		return ""
	}
	if s.repoKeys == nil {
		s.repoKeys = &todos.Keys{}
	}
	key, err := s.repoKeys.Of(repo)
	if err != nil {
		log.Printf("sandbox: repo key for %s not resolved: %v", repo, err)
		return ""
	}
	return key
}

func (s *sandbox) sessionWindowID(sess store.RunnerSession) string {
	if s.mgr == nil || sess.WorkspaceID == "" {
		return ""
	}
	winID, err := s.mgr.WindowOfWorkspace(sess.WorkspaceID)
	if err != nil {
		log.Printf("sandbox: window for workspace %s not resolved: %v", sess.WorkspaceID, err)
		return ""
	}
	return winID
}

func (s *sandbox) siblingHostnamePorts(sess store.RunnerSession, alreadyBridged []int) []siblingPort {
	if s.mgr == nil || sess.WorkspaceID == "" {
		return nil
	}
	skip := s.ownReservedPorts(sess.WorkspaceID, alreadyBridged)
	otherIDs := s.sameWindowSiblingIDs(sess.WorkspaceID)
	var out []siblingPort
	for _, id := range otherIDs {
		ws := s.mgr.Workspace(id)
		if ws == nil || ws.Agent != "" {
			continue
		}
		for _, p := range sortedHostnamePorts(ws.Hostnames) {
			if skip[p] {
				continue
			}
			skip[p] = true
			out = append(out, siblingPort{wsID: id, port: p})
		}
	}
	return out
}

func (s *sandbox) ownReservedPorts(wsID string, alreadyBridged []int) map[int]bool {
	skip := make(map[int]bool, len(alreadyBridged))
	for _, p := range alreadyBridged {
		skip[p] = true
	}
	if ws := s.mgr.Workspace(wsID); ws != nil {
		for _, h := range ws.Hostnames {
			skip[h.Port] = true
		}
	}
	return skip
}

func (s *sandbox) sameWindowSiblingIDs(wsID string) []string {
	seen := map[string]bool{}
	var out []string
	for _, win := range s.mgr.Windows() {
		if !slices.Contains(win.WorkspaceIDs, wsID) {
			continue
		}
		for _, id := range win.WorkspaceIDs {
			if id == wsID || seen[id] {
				continue
			}
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func sortedHostnamePorts(hostnames []model.Hostname) []int {
	if len(hostnames) == 0 {
		return nil
	}
	ports := make([]int, 0, len(hostnames))
	for _, h := range hostnames {
		if h.Port >= 1 && h.Port <= 65535 {
			ports = append(ports, h.Port)
		}
	}
	sort.Ints(ports)
	return ports
}

func (s *sandbox) pruneSiblingBridges() {
	if s.siblingBridge == nil || s.mgr == nil {
		return
	}
	keep := map[devhost.ForwardKey]bool{}
	for _, ws := range s.mgr.List() {
		if ws.Agent != "" {
			continue
		}
		for _, h := range ws.Hostnames {
			keep[devhost.ForwardKey{WorkspaceID: ws.ID, Port: h.Port}] = true
		}
	}
	s.siblingBridge.Prune(keep)
}

// srtSessionAllowedHosts is the repo's allowed hosts as the session gets
// them: all of them for its own Standard session, and for a member in the
// middle level all but the rules that would reach what it must never reach
// on this host (memberHosts).
func (s *sandbox) srtSessionAllowedHosts(res resolvedSessionSandbox, plan loopbackPlan) []string {
	if !widened(res) || len(res.policy.AllowedHosts) == 0 {
		return nil
	}
	if res.mode == walls.RepoModeBuilder {
		return memberHosts(res.policy.AllowedHosts, plan.never)
	}
	return append([]string(nil), res.policy.AllowedHosts...)
}

func (s *sandbox) srtDenyRead(paths runner.Paths, ctlSock string) []string {
	deny := walls.SrtStrictDenyRead(walls.StrictDenyReadOpts{
		Home:          s.home,
		UID:           os.Getuid(),
		PrivateDir:    privateDir(),
		ConfigDir:     configDir(),
		RuntimeDir:    runtimeDir(),
		SessionsDir:   paths.State,
		SocketsDir:    paths.Runtime,
		JobsDir:       s.jobs,
		ControlSocket: ctlSock,
	})
	for _, p := range []string{s.paneStateDir(), s.paneRunDir()} {
		if p != "" {
			deny = append(deny, p)
		}
	}
	return deny
}

func (s *sandbox) sessionSrtEnv(sess store.RunnerSession, paths runner.Paths) map[string]string {
	env := walls.SrtCacheEnv(s.caches)
	switch sess.SDKName() {
	case store.SDKOpenCode:
		return mergeEnvMaps(env, walls.SrtOpenCodeEnv(paths.OwnDir(sess.ID)))
	case store.SDKCodex:
		codexEnv := walls.SrtCodexEnv(paths.OwnDir(sess.ID))
		if codexEnv == nil {
			codexEnv = map[string]string{}
		}
		codexEnv["CODEX_ACP_EXTERNAL_SANDBOX"] = "true"
		return mergeEnvMaps(env, codexEnv)
	}
	return env
}

func ensureOpenCodeXDGDirs(ownDir string) {
	if ownDir == "" {
		return
	}
	for _, sub := range []string{"xdg-data", "xdg-state", "xdg-cache"} {
		if err := os.MkdirAll(filepath.Join(ownDir, sub), 0o700); err != nil {
			log.Printf("sandbox: a folder OpenCode needs behind walls could not be made: %v", err)
		}
	}
}

func ensureRealSubdir(root *os.Root, name string) error {
	fi, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return root.Mkdir(name, 0o700)
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsDir() {
		return fmt.Errorf("sandbox: %s is not a real directory", name)
	}
	return nil
}

func ensureCodexHomeDir(home, ownDir string, seedAuth bool) error {
	if ownDir == "" {
		return nil
	}
	if err := os.MkdirAll(ownDir, 0o700); err != nil {
		return fmt.Errorf("sandbox: creating Codex ownDir: %w", err)
	}
	ownRoot, err := os.OpenRoot(ownDir)
	if err != nil {
		return fmt.Errorf("sandbox: opening Codex ownDir: %w", err)
	}
	defer ownRoot.Close()
	if err := ensureRealSubdir(ownRoot, "codex"); err != nil {
		return fmt.Errorf("sandbox: preparing Codex home dir: %w", err)
	}
	codexRoot, err := ownRoot.OpenRoot("codex")
	if err != nil {
		return fmt.Errorf("sandbox: opening Codex home dir: %w", err)
	}
	defer codexRoot.Close()
	if !seedAuth {
		if err := removeIfExists(codexRoot, "auth.json"); err != nil {
			return fmt.Errorf("sandbox: removing stale Codex auth.json: %w", err)
		}
	}
	if home == "" {
		return nil
	}
	return seedCodexFiles(codexRoot, filepath.Join(home, ".codex"), seedAuth)
}

func removeIfExists(root *os.Root, name string) error {
	err := root.Remove(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func seedCodexFiles(codexRoot *os.Root, srcDir string, seedAuth bool) error {
	files := []string{"config.toml", "models_cache.json"}
	if seedAuth {
		files = append([]string{"auth.json"}, files...)
	}
	for _, name := range files {
		if err := seedCodexFile(codexRoot, filepath.Join(srcDir, name), name); err != nil {
			return err
		}
	}
	return nil
}

func writeRootTempAndRename(root *os.Root, name string, data []byte) error {
	var rb [8]byte
	if _, err := rand.Read(rb[:]); err != nil {
		return fmt.Errorf("sandbox: random temp name for %s: %w", name, err)
	}
	tmp := fmt.Sprintf(".%s.%s.tmp", name, hex.EncodeToString(rb[:]))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("sandbox: creating temp %s for Codex: %w", name, err)
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = root.Remove(tmp)
		if werr != nil {
			return fmt.Errorf("sandbox: writing %s for Codex: %w", name, werr)
		}
		return fmt.Errorf("sandbox: closing %s for Codex: %w", name, cerr)
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return fmt.Errorf("sandbox: installing %s for Codex: %w", name, err)
	}
	return nil
}

func seedCodexFile(codexRoot *os.Root, src, name string) error {
	sfi, err := os.Stat(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sandbox: stat %s for Codex seed: %w", name, err)
	}
	if sfi.IsDir() {
		return nil
	}
	dfi, err := codexRoot.Lstat(name)
	if err == nil {
		if !dfi.Mode().IsRegular() {
			return fmt.Errorf("sandbox: Codex seed target %s is not a regular file", name)
		}
		if !dfi.ModTime().Before(sfi.ModTime()) {
			return nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("sandbox: checking Codex seed target %s: %w", name, err)
	}
	data, err := os.ReadFile(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sandbox: reading %s for Codex seed: %w", name, err)
	}
	return writeRootTempAndRename(codexRoot, name, data)
}

func (s *sandbox) srtHarnessPaths(sess store.RunnerSession, ownDir string) (allowWrite, denyWrite []string, err error) {
	switch sess.SDKName() {
	case store.SDKAntigravity:
		if err := walls.MakeAntigravityFolders(s.home); err != nil {
			log.Printf("sandbox: a folder Antigravity needs behind walls could not be made: %v", err)
		}
		return walls.SrtAntigravityWrite(s.home, ownDir), walls.SrtAntigravityDenyWrite(s.home), nil
	case store.SDKOpenCode:
		ensureOpenCodeXDGDirs(ownDir)
		return walls.SrtOpenCodeWrite(s.home, ownDir), walls.SrtOpenCodeDenyWrite(s.home), nil
	case store.SDKCodex:
		if err := ensureCodexHomeDir(s.home, ownDir, sess.LLMAccount == ""); err != nil {
			return nil, nil, err
		}
		return walls.SrtCodexWrite(s.home, ownDir), walls.SrtCodexDenyWrite(s.home), nil
	default:
		if err := walls.MakeClaudeFolders(s.home); err != nil {
			log.Printf("sandbox: a folder Claude Code needs behind walls could not be made: %v", err)
		}
		return walls.SrtClaudeWrite(s.home, ownDir), walls.SrtClaudeDenyWrite(s.home), nil
	}
}

func (s *sandbox) srtLoopbackPorts() []int {
	// Every walled session reaches ccmuxd (peers bus, with-keys, mediated site
	// logins) and ccmux-llm-proxy, and a Strict one nothing else. Direct
	// unauthenticated chrome-pool access is a repo's own Standard session's
	// only: a walled builder must not run code outside its network namespace
	// via browser_run_code (loopbackPlan).
	var ports []int
	for _, u := range []string{s.localURL, s.llmProxyURL} {
		if p, ok := walls.LoopbackPort(u); ok {
			ports = append(ports, p)
		}
	}
	return ports
}

func (s *sandbox) srtUnixSockets(sess store.RunnerSession, paths runner.Paths) []string {
	out := []string{paths.WalledSocket(sess.ID), paths.DevMuxSocket(sess.ID)}
	if s.hooksSock != "" {
		out = append(out, s.hooksSock)
	}
	return out
}

func (s *sandbox) srtHiddenChecks(ctlSock, sshOptIn string) []string {
	uid := os.Getuid()
	checks := []string{
		privateDir(),
		configDir(),
		filepath.Join(s.home, ".claude", ".credentials.json"),
		filepath.Join(s.home, ".config", "opencode"),
		filepath.Join(s.home, ".local", "share", "opencode"),
		filepath.Join(s.home, ".codex"),
		ctlSock,
		filepath.Join("/tmp", fmt.Sprintf("tmux-%d", uid)),
		fmt.Sprintf("/run/user/%d/bus", uid),
	}
	switch sshOptIn {
	case walls.SSHOptInReadOnly:
		// ~/.ssh is intentionally exposed read-only for this repo's Standard sessions.
	case walls.SSHOptInAgent:
		// Verify private key files inside ~/.ssh remain hidden while
		// config/known_hosts (and any forwarded SSH_AUTH_SOCK under ~/.ssh,
		// including inside a subdir like ~/.ssh/agent/s.sock) stay readable.
		agentSocks := walls.SrtSSHAuthSockPaths(s.hostSSHAuthSock())
		for _, p := range walls.SrtSSHAgentDenyRead(s.home) {
			if !pathMatchesOrContains(p, agentSocks) {
				checks = append(checks, p)
			}
		}
	default:
		checks = append(checks, filepath.Join(s.home, ".ssh"))
	}
	if sshOptIn != walls.SSHOptInAgent {
		checks = append(checks, walls.SrtSSHAuthSockPaths(s.hostSSHAuthSock())...)
	}
	return checks
}

func pathMatchesOrContains(dir string, targets []string) bool {
	cleanDir := filepath.Clean(dir)
	prefix := cleanDir + string(filepath.Separator)
	for _, t := range targets {
		ct := filepath.Clean(t)
		if ct == cleanDir || strings.HasPrefix(ct, prefix) {
			return true
		}
	}
	return false
}

// jobWalls is jobs.Manager.Walls: a merge or a tidy-up is walled into the
// repos it lands in and the folders its worktrees are in. With the sandbox
// on, a job whose work the walls do not know is not started at all: it
// would run open while the page says walled. A new kind of job gets its
// case in workOf.
func (s *sandbox) jobWalls(n jobs.New) (*walls.Plan, error) {
	set, on, err := s.on()
	if err != nil || !on {
		return nil, err
	}
	work, known := workOf(n)
	if !known {
		return nil, fmt.Errorf("the sandbox is on, and a job of kind %s is not one its walls know (sandbox.go, workOf): it is not started open", n.Kind)
	}
	plan, err := s.base(set)
	if err != nil {
		return nil, err
	}
	if err := s.ensureHiddenDirs(); err != nil {
		return nil, err
	}
	hide(plan, s.sessions, s.sockets, s.paneStateDir(), s.paneRunDir())
	// A tidy-up and the weekly sweep remove folders and branches and fetch
	// nothing. A merge runs the repo's checks, which may well fetch (a
	// module, a package).
	plan.NoNetwork = n.Kind == taskq.TidyKind || n.Kind == wtsweep.Kind
	for _, w := range work {
		if err := plan.RepoWalls(w.RepoPath); err != nil {
			return nil, fmt.Errorf("%s cannot be walled: %w", filepath.Base(w.RepoPath), err)
		}
		// The folder the worktree is in, not the worktree: the files beside
		// it are the job's too (a rebase's mark, a failed check's output,
		// the brief a tidy-up removes), and a tidy-up removes the worktree
		// itself. The sweep names no worktree: its worktrees are in the
		// repo's own folder (.claude/worktrees).
		if w.Worktree != "" {
			plan.Write = append(plan.Write, walls.Existing([]string{filepath.Dir(w.Worktree)})...)
		}
	}
	return plan, nil
}

// workOf is the repos and worktrees a job works in, read off what it is
// started from; false for a job this does not know.
func workOf(n jobs.New) ([]taskq.Work, bool) {
	switch in := n.Input.(type) {
	case taskq.LandInput:
		return in.Work, true
	case taskq.TidyInput:
		return in.Work, true
	case wtsweep.Input:
		work := make([]taskq.Work, len(in.Repos))
		for i, r := range in.Repos {
			work[i] = taskq.Work{RepoPath: r.Path}
		}
		return work, true
	}
	return nil, false
}

// writeTemplates is sandbox.templates for a daemon whose sessions run under
// runnerPaths and whose jobs under jobPaths (nil for a daemon that runs no
// jobs).
func writeTemplates(runnerPaths runner.Paths, jobPaths *jobs.Paths) func(walls.Caps) error {
	return func(caps walls.Caps) error {
		if err := runner.EnsureTemplate(systemdUserDir(), selfExecutable(), runnerPaths, caps, runner.Systemctl{}); err != nil {
			return fmt.Errorf("the sessions' unit template: %w", err)
		}
		if jobPaths == nil {
			return nil
		}
		if err := jobs.EnsureTemplate(systemdUserDir(), selfExecutable(), *jobPaths, caps, jobs.Systemctl{}); err != nil {
			return fmt.Errorf("the jobs' unit template: %w", err)
		}
		return nil
	}
}

// cmdWallsProbe is the trial unit's ExecStart (walls.Prober): check that
// this process is behind walls, and exit with what it found.
func cmdWallsProbe(args []string) error {
	os.Exit(walls.RunProbe(args))
	return nil
}
