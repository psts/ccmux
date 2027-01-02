package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// SrtExec names the bundled srt sandbox wrapper (srtwrap/wrap.mjs) that wraps
// a walled session's runner process.
type SrtExec struct {
	Node     string `json:"node"`
	Script   string `json:"script"`
	SpecFile string `json:"specFile"`
}

// Spec is how one session's runner starts: the program, its arguments,
// its folder and its whole environment. The daemon writes it before every
// start; runner-exec reads it and becomes the runner, so the unit template
// never changes per session.
type Spec struct {
	Node   string   `json:"node"`
	Script string   `json:"script"`
	Args   []string `json:"args"`
	Dir    string   `json:"dir"`
	Env    []string `json:"env"`
	// Brief is the text of the session's brief file (Paths.BriefFile), which
	// Args name: written beside the spec, never into it.
	Brief string `json:"-"`
	// Loadout is the session's loadout file (Paths.LoadoutFile), which Args
	// name too, and LoadoutRecord what the session's row keeps of it. Both
	// empty for a session started with no loadout (Config.Loadout nil).
	Loadout       []byte `json:"-"`
	LoadoutRecord string `json:"-"`
	// AgentVersion is the base version a role agent's session starts with
	// (AgentStart.Version), which its row keeps; "" for any other session.
	AgentVersion string `json:"-"`
	// Runs marks the Claude Code and the SDK this start runs (RunsMark),
	// so the refresh can tell a session that started before an update; ""
	// in a spec an older daemon wrote.
	Runs string `json:"runs,omitempty"`
	// SDK names which runner backend this spec starts ("claude" when empty,
	// or "antigravity"). Used to detect cross-SDK restarts.
	SDK string `json:"sdk,omitempty"`
	// LLMAccount names the pinned LLM account for a session ("" when following
	// automatic routing / native auth).
	LLMAccount string `json:"llmAccount,omitempty"`
	// EnvExec goes before the runner's own command inside the sandbox: it
	// loads a walled role agent's .env files there. Env is srtwrap's, which
	// runs outside the walls, so nothing an agent wrote may be in it.
	EnvExec []string `json:"envExec,omitempty"`
	// Srt wraps a walled session through srtwrap; SrtSpec is written
	// atomically to Srt.SpecFile. Nil for a session that runs open.
	Srt     *SrtExec       `json:"srt,omitempty"`
	SrtSpec *walls.SrtSpec `json:"-"`
	// SandboxMode ("strict", "standard", or "off") and SandboxSig record the
	// effective sandbox policy applied when this spec was written so the API
	// can report sandboxMode and sandboxStale on running sessions.
	SandboxMode string `json:"sandboxMode,omitempty"`
	SandboxSig  string `json:"sandboxSig,omitempty"`
}

// Paths are where the runner files live. Specs and state files are kept
// in State (it outlives a reboot); sockets in Runtime (it does not need to).
type Paths struct {
	State   string // e.g. ~/.local/state/ccmux/sessions
	Runtime string // e.g. $XDG_RUNTIME_DIR/ccmuxd/s
	Prefix  string // the unit template's name before "@"; "" is DefaultPrefix
	// UnitDir is the user's systemd folder, where a walled session's drop-in
	// file goes; "" on a daemon that walls none.
	UnitDir string
}

// DefaultPrefix names the systemd template every session runs under, one
// instance per session id. A test passes its own, so it never touches the
// template a daemon's sessions use.
const DefaultPrefix = "ccmux-session"

func (p Paths) prefix() string {
	if p.Prefix == "" {
		return DefaultPrefix
	}
	return p.Prefix
}

// Template is the unit template's file name.
func (p Paths) Template() string { return p.prefix() + "@.service" }

// Unit is the service of one session.
func (p Paths) Unit(id string) string { return p.prefix() + "@" + id + ".service" }

func (p Paths) SpecFile(id string) string  { return filepath.Join(p.State, id+".json") }
func (p Paths) StateFile(id string) string { return filepath.Join(p.State, id+".state.json") }

// Socket is where a session's runner listens now: in the session's own
// folder when it has one (a walled session), else beside every other
// session's. The folder is made when a session starts walled and removed
// when it starts open or ends (Supervisor.wall), so its being there says
// which.
func (p Paths) Socket(id string) string {
	if _, err := os.Stat(p.SocketDir(id)); err == nil {
		return p.WalledSocket(id)
	}
	return p.OpenSocket(id)
}

// OpenSocket is the socket of a session that runs open.
func (p Paths) OpenSocket(id string) string { return filepath.Join(p.Runtime, id+".sock") }

// SocketDir is the one folder of Runtime a walled session sees: its socket
// is made there (WalledSocket), not beside the others'. A runner takes a
// prompt from whoever connects to its socket, so a walled session that
// could reach an open session's socket would prompt it, outside the walls.
func (p Paths) SocketDir(id string) string { return filepath.Join(p.Runtime, id+".d") }

// WalledSocket is a walled session's socket.
func (p Paths) WalledSocket(id string) string { return filepath.Join(p.SocketDir(id), "sock") }

// DevMuxSocket is an srt-walled session's dynamic devhost reverse-bridge Unix
// socket inside its own SocketDir (writable by this session, hidden from all
// other walled sessions via SrtStrictDenyRead's SocketsDir).
func (p Paths) DevMuxSocket(id string) string { return filepath.Join(p.SocketDir(id), "dev-mux.sock") }

// OwnDir is the one folder of State a walled session may write: its state
// file is kept there (WalledStateFile), not beside every other session's
// spec, which a walled session must not be able to rewrite.
func (p Paths) OwnDir(id string) string { return filepath.Join(p.State, id+".own") }

// WalledStateFile is a walled session's state file.
func (p Paths) WalledStateFile(id string) string { return filepath.Join(p.OwnDir(id), "state.json") }

// SandboxFile holds the JSON sandbox spec read by srtwrap on the host before
// launching bubblewrap. It lives beside the session spec, never writable inside
// the sandbox.
func (p Paths) SandboxFile(id string) string { return filepath.Join(p.State, id+".sandbox.json") }

// ViolationsFile holds structured JSONL sandbox violation events written by
// srtwrap on the host. It lives beside SandboxFile in State (hidden by
// denyRead, never in AllowWrite) so a sandboxed process cannot symlink-swap
// or tamper with it.
func (p Paths) ViolationsFile(id string) string {
	return filepath.Join(p.State, id+".violations.jsonl")
}

// ControlSocket is srtwrap's host-side control socket for live network policy
// updates. It lives beside SocketDir in Runtime (hidden by denyRead, never in
// AllowWrite or allowUnixSockets).
func (p Paths) ControlSocket(id string) string {
	return filepath.Join(p.Runtime, id+".srt-ctl.sock")
}

// BriefFile holds a thread member's standing brief (Config.Brief), which its
// runner reads at every start.
func (p Paths) BriefFile(id string) string { return filepath.Join(p.State, id+".brief.md") }

// LoadoutFile holds what a session loads from the capability catalog
// (Config.Loadout), which its runner reads at every start.
func (p Paths) LoadoutFile(id string) string { return filepath.Join(p.State, id+".loadout.json") }

// MediaDir holds a session's images (pasted into a prompt, or returned by a
// tool) as files named after their bytes: the runner writes and reads them,
// the daemon serves them to the session's page and stores an upload there.
func (p Paths) MediaDir(id string) string { return filepath.Join(p.State, id+".media") }

// Config is what every session's spec is built from.
type Config struct {
	// Sidecar installs the runner's script and names it and node.
	Sidecar func() (script, node string, err error)
	// Claude is the host's claude, so sessions run what the terminal runs.
	Claude string
	// Env is the environment a runner starts with, before the session's own.
	Env func() []string
	// SessionEnv is one session's own variables: its pane's identity and
	// the daemon's addresses, the set a tmux pane's shell is given
	// (manager.RunnerEnv). They replace the same names in Env. Nil, or a
	// session with no pane, adds none.
	SessionEnv func(store.RunnerSession) map[string]string
	// Peers is the bus shim (ccmux-peers) a session with a pane loads, as
	// its claude-peers MCP server in place of the one the user's own config
	// names: that one is whatever was last installed, and it joins the bus
	// only from a terminal. "" leaves the user's config to decide.
	Peers string
	// Brief is the standing text a session starts with, on top of Claude
	// Code's own system prompt: for a thread member, who it is in its thread
	// and how the thread works (threads.Brief); for a task's builder, its
	// whole brief. Nil, or "" from it, is none. An error fails the start,
	// which is tried again: a builder started without its brief would not
	// know what to build.
	Brief func(store.RunnerSession) (string, error)
	// Loadout is what a session loads from the capability catalog, as its
	// group and repo chose (internal/loadout): the file its runner reads
	// (claudeserve/loadout.mjs) and the record its row keeps. An error fails
	// the start, which is tried again: a session started without its
	// loadout would run with everything, or with nothing, and say neither.
	// Nil starts every session with the user's whole Claude setup, as
	// before loadouts.
	Loadout func(store.RunnerSession) (file []byte, record string, err error)
	// Agent is what a role agent's session starts with, from its base as it
	// is now (agent.go). Nil on a daemon with no agents: an agent's session
	// then fails its start, and says so.
	Agent func(store.RunnerSession) (AgentStart, error)
	// SrtWrap installs the bundled srt sandbox wrapper and names its entry
	// script and node binary.
	SrtWrap func() (script, node string, err error)
	// SrtSpec builds the srt sandbox spec for a walled session. Nil (the func
	// or its answer) runs the session open; an error fails the start.
	SrtSpec func(sess store.RunnerSession, paths Paths) (*walls.SrtSpec, error)
	// AgentSrtSpec builds the srt sandbox spec for a walled non-Claude role
	// agent (Definition.Walls on antigravity/opencode/codex). Nil fails closed
	// when a non-Claude role agent requests Walls.
	AgentSrtSpec func(sess store.RunnerSession, paths Paths, writeRoots []string) (*walls.SrtSpec, error)
	// SandboxMeta returns the effective sandbox mode ("strict", "standard",
	// or "off") and policy signature recorded on Spec for staleness tracking.
	// Nil leaves both empty.
	SandboxMeta func(sess store.RunnerSession) (mode, sig string, err error)
	// SrtCode names the bundled srt wrapper's code hash (agent.SrtWrapCodeHash)
	// included in RunsMark for srt-wrapped sessions; "" leaves it out.
	SrtCode string
	// SrtEnv returns extra environment variables (e.g. walled caches) merged
	// into srt-wrapped sessions. Nil adds none.
	SrtEnv func(sess store.RunnerSession, paths Paths) map[string]string
	// Browser is the installed browser a session of the middle level is
	// given (browser.go), its Dir left empty; false when there is none, and
	// the session then starts without. Nil gives none to any session.
	Browser func() (Browser, bool)
	// BrowserBrief is what such a session's brief says of its browser, or of
	// having none. Nil says nothing.
	BrowserBrief func(has bool) string
	// RefreshNightly starts every person's session that started before
	// the latest RefreshHour (0-23, local time) again at its first idle
	// moment after it, onto what is installed now (refresh.go). Off, only
	// what changed under a session (StaleLoadouts, RunsNow) restarts it.
	RefreshNightly bool
	RefreshHour    int
	// StaleLoadouts is asked once per refresh pass for a check that says
	// whether a session's skills and plugins changed since it started
	// (loadout.Snapshot.Stale): such a session is refreshed at its next
	// quiet moment, without waiting for the night. Nil, or a nil answer
	// (the choices could not be read), checks nothing.
	StaleLoadouts func() func(store.RunnerSession) bool
	// RunsNow is the RunsMark a session started now would have, asked once
	// per refresh pass: a running session whose spec marks another is
	// refreshed at its next quiet moment too. Nil, or "", checks nothing.
	RunsNow func() string
	// RunnerCode names the session runner's own code in this build
	// (agent.ClaudeServeCodeHash), for RunsMark; "" leaves it out.
	RunnerCode string
	// AgySidecar installs the Antigravity/OpenCode ACP sidecar and returns its
	// entry script and node binary. Nil leaves ACP SDK sessions unavailable.
	AgySidecar func() (script, node string, err error)
	// Agy is the host's agy binary path; "" means agy is not installed.
	Agy string
	// AgyRunnerCode names the ACP sidecar's embedded code hash.
	AgyRunnerCode string
	// AgyRunsNow is the AgyRunsMark a new Antigravity session would get.
	AgyRunsNow func() string
	// OpenCode is the host's opencode binary path; "" means opencode is not installed.
	OpenCode string
	// OpenCodeRunsNow is the OpenCodeRunsMark a new OpenCode session would get.
	OpenCodeRunsNow func() string
	// CodexAcp is the host's codex-acp binary path; "" means codex is not installed.
	CodexAcp string
	// CodexRunsNow is the CodexRunsMark a new Codex session would get.
	CodexRunsNow func() string
	// AccountInfo resolves redacted metadata for a pinned LLM account without
	// exposing its secret key, so BuildSpec can validate and configure per-SDK
	// proxy env vars. Errors fail closed.
	AccountInfo func(name string) (AccountMeta, bool, error)
	// SyncPaneRoute updates llmproxy's per-pane account override right before a
	// runner starts or restarts, so account and SDK changes only take effect on
	// restart and never disrupt an already-running process.
	SyncPaneRoute func(paneID, account string) error
}

// AgyRunsMark names what an Antigravity start runs: the resolved agy binary
// (plus its mtime and size, since `agy update` replaces the file in place),
// sidecar script path, and embedded code hash.
func AgyRunsMark(agyBin, script, code string) string {
	return binaryRunsMark("agy", agyBin, script, code)
}

// OpenCodeRunsMark names what an OpenCode start runs: the resolved opencode
// binary (plus its mtime and size), sidecar script path, and embedded code hash.
func OpenCodeRunsMark(opencodeBin, script, code string) string {
	return binaryRunsMark("opencode", opencodeBin, script, code)
}

// CodexRunsMark names what a Codex start runs: the resolved codex-acp binary
// (plus its mtime and size), sidecar script path, and embedded code hash.
func CodexRunsMark(codexAcpBin, script, code string) string {
	return binaryRunsMark("codex-acp", codexAcpBin, script, code)
}

func binaryRunsMark(label, bin, script, code string) string {
	if real, err := filepath.EvalSymlinks(bin); err == nil {
		bin = real
	}
	mark := label + "=" + bin
	if fi, err := os.Stat(bin); err == nil {
		mark += fmt.Sprintf(" stat=%d:%d", fi.ModTime().UnixNano(), fi.Size())
	}
	mark += " script=" + script
	if code != "" {
		mark += " code=" + code
	}
	return mark
}

// RunsMark names what a start runs: the file the claude link points at
// (Claude Code's updater moves the link), the sidecar script, whose folder
// is its SDK version (agent.SidecarScriptNow), and the runner's own code
// (Config.RunnerCode), which a deploy rewrites in place.
func RunsMark(claude, script, code string) string {
	if real, err := filepath.EvalSymlinks(claude); err == nil {
		claude = real
	}
	mark := "claude=" + claude + " sdk=" + script
	if code != "" {
		mark += " code=" + code
	}
	return mark
}

// WithSrtMark appends the bundled srt wrapper's code hash to a RunsMark so
// walled sessions refresh automatically when srtwrap changes.
func WithSrtMark(mark, srtCode string) string {
	if srtCode == "" {
		return mark
	}
	return mark + " srt=" + srtCode
}

// settingSources loads the user's own settings, as in a terminal session:
// their CLAUDE.md, memory and hooks come this way. Their plugins, skills,
// MCP servers and connectors come this way too, and a session's loadout
// (Config.Loadout) then switches off every one its group and repo did not
// choose.
const settingSources = "user,project,local"

// BuildSpec makes the spec for one session. Role agents dispatch through
// Config.Agent first so the base is always the source of truth for which SDK
// the agent wakes on; every other session dispatches by sess.SDKName().
func (c Config) BuildSpec(sess store.RunnerSession, paths Paths) (Spec, error) {
	if sess.Kind == store.SessionAgent {
		return c.buildAgentSpec(sess, paths)
	}
	switch sess.SDKName() {
	case store.SDKAntigravity:
		return c.buildAgySpec(sess, paths)
	case store.SDKOpenCode:
		return c.buildOpenCodeSpec(sess, paths)
	case store.SDKCodex:
		return c.buildCodexSpec(sess, paths)
	default:
		return c.buildClaudeSpec(sess, paths)
	}
}

func (c Config) buildClaudeSpec(sess store.RunnerSession, paths Paths) (Spec, error) {
	script, node, err := c.Sidecar()
	if err != nil {
		return Spec{}, fmt.Errorf("session runner: %w", err)
	}
	env, err := c.claudeCompatEnv(sess, c.env(sess))
	if err != nil {
		return Spec{}, fmt.Errorf("session runner: %w", err)
	}
	sp := Spec{
		Node: node, Script: script, Dir: sess.Cwd, Env: env,
		Runs: RunsMark(c.Claude, script, c.RunnerCode), SDK: store.SDKClaude, LLMAccount: sess.LLMAccount,
	}
	files, err := c.attach(&sp, sess, paths)
	if err != nil {
		return Spec{}, err
	}
	sp.Args = append(c.startArgs(sess, paths), files...)
	if err := c.applyWalls(&sp, sess, paths); err != nil {
		return Spec{}, err
	}
	return sp, nil
}

// AccountMeta holds redacted metadata about one configured LLM account (never
// its API key) used when building session specs.
type AccountMeta struct {
	Kind       string
	ManualOnly bool
	APIKeySet  bool
}

// IsThirdPartyAccount reports whether a pinned LLM account points at a
// non-Anthropic-first-party upstream (openai-kind gateways like OpenRouter or
// manual-only non-claude upstreams like Z.ai / DeepSeek).
func (c Config) IsThirdPartyAccount(name string) (bool, error) {
	if name == "" || c.AccountInfo == nil {
		return false, nil
	}
	meta, ok, err := c.AccountInfo(name)
	if err != nil {
		return false, fmt.Errorf("llm account %q unreadable: %w", name, err)
	}
	if !ok {
		return false, fmt.Errorf("pinned llm account %q no longer exists; pick another account in the session header", name)
	}
	return meta.Kind == "openai" || (meta.ManualOnly && meta.Kind != "claude"), nil
}

func paneProxyURL(env []string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "ANTHROPIC_BASE_URL="); ok {
			return strings.TrimRight(strings.TrimSpace(v), "/")
		}
	}
	return ""
}

func (c Config) pinnedProxyAccount(name, label string, kinds ...string) (AccountMeta, error) {
	if c.AccountInfo == nil {
		return AccountMeta{}, fmt.Errorf("llm account %q cannot be verified: llm proxy unavailable", name)
	}
	meta, ok, err := c.AccountInfo(name)
	if err != nil {
		return AccountMeta{}, fmt.Errorf("llm account %q unreadable: %w", name, err)
	}
	if !ok {
		return AccountMeta{}, fmt.Errorf("pinned llm account %q no longer exists; pick another account in the session header", name)
	}
	if !meta.APIKeySet {
		return AccountMeta{}, fmt.Errorf("pinned llm account %q holds no API key; %s custom accounts require a keyed account", name, label)
	}
	if !slices.Contains(kinds, meta.Kind) {
		return AccountMeta{}, fmt.Errorf("pinned llm account %q has kind %q, which cannot serve %s sessions", name, meta.Kind, label)
	}
	return meta, nil
}

// claudeCompatEnv adds Claude Code compatibility env vars when a Claude session
// is pinned to a third-party account: experimental Anthropic beta headers are
// disabled, and when an explicit model is set, every default/subagent model
// slot is pinned to it so background calls never hit hardcoded claude-haiku-*.
func (c Config) claudeCompatEnv(sess store.RunnerSession, env []string) ([]string, error) {
	thirdParty, err := c.IsThirdPartyAccount(sess.LLMAccount)
	if err != nil || !thirdParty {
		return env, err
	}
	extra := map[string]string{
		"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS": "1",
	}
	if sess.Model != "" {
		extra["ANTHROPIC_MODEL"] = sess.Model
		extra["ANTHROPIC_DEFAULT_OPUS_MODEL"] = sess.Model
		extra["ANTHROPIC_DEFAULT_SONNET_MODEL"] = sess.Model
		extra["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = sess.Model
		extra["CLAUDE_CODE_SUBAGENT_MODEL"] = sess.Model
	}
	return withEnv(env, extra), nil
}

func (c Config) buildAgySpec(sess store.RunnerSession, paths Paths) (Spec, error) {
	if c.AgySidecar == nil || c.Agy == "" {
		return Spec{}, errors.New("session runner: Antigravity (agy) is not installed on this host")
	}
	script, node, err := c.AgySidecar()
	if err != nil {
		return Spec{}, fmt.Errorf("antigravity session runner: %w", err)
	}
	sp := Spec{
		Node: node, Script: script, Dir: sess.Cwd, Env: c.agyEnv(sess),
		Runs: AgyRunsMark(c.Agy, script, c.AgyRunnerCode), SDK: store.SDKAntigravity,
	}
	files, err := c.attach(&sp, sess, paths)
	if err != nil {
		return Spec{}, err
	}
	sp.Args = append(c.agyStartArgs(sess, paths), files...)
	if err := c.applyWalls(&sp, sess, paths); err != nil {
		return Spec{}, err
	}
	return sp, nil
}

func (c Config) buildOpenCodeSpec(sess store.RunnerSession, paths Paths) (Spec, error) {
	if c.AgySidecar == nil || c.OpenCode == "" {
		return Spec{}, errors.New("session runner: OpenCode (opencode) is not installed on this host")
	}
	script, node, err := c.AgySidecar()
	if err != nil {
		return Spec{}, fmt.Errorf("opencode session runner: %w", err)
	}
	env, err := c.openCodeEnv(sess)
	if err != nil {
		return Spec{}, fmt.Errorf("opencode session runner: %w", err)
	}
	sp := Spec{
		Node: node, Script: script, Dir: sess.Cwd, Env: env,
		Runs: OpenCodeRunsMark(c.OpenCode, script, c.AgyRunnerCode), SDK: store.SDKOpenCode, LLMAccount: sess.LLMAccount,
	}
	files, err := c.attach(&sp, sess, paths)
	if err != nil {
		return Spec{}, err
	}
	sp.Args = append(c.openCodeStartArgs(sess, paths), files...)
	if err := c.applyWalls(&sp, sess, paths); err != nil {
		return Spec{}, err
	}
	return sp, nil
}

func (c Config) openCodeEnv(sess store.RunnerSession) ([]string, error) {
	full := c.env(sess)
	env := stripClaudeProxyEnv(full)
	if sess.LLMAccount == "" {
		return env, nil
	}
	meta, err := c.pinnedProxyAccount(sess.LLMAccount, "OpenCode", "openai", "anthropic", "claude")
	if err != nil {
		return nil, err
	}
	proxyURL := paneProxyURL(full)
	if proxyURL == "" {
		return nil, fmt.Errorf("pinned llm account %q requires ccmux-llm-proxy URL, but none is set for this session", sess.LLMAccount)
	}
	return withEnv(env, map[string]string{
		"CCMUX_OPENCODE_PROXY_URL":     proxyURL,
		"CCMUX_OPENCODE_PROXY_KIND":    meta.Kind,
		"CCMUX_OPENCODE_PROXY_ACCOUNT": sess.LLMAccount,
	}), nil
}

func (c Config) buildCodexSpec(sess store.RunnerSession, paths Paths) (Spec, error) {
	if c.AgySidecar == nil || c.CodexAcp == "" {
		return Spec{}, errors.New("session runner: Codex (codex-acp) is not installed on this host")
	}
	script, node, err := c.AgySidecar()
	if err != nil {
		return Spec{}, fmt.Errorf("codex session runner: %w", err)
	}
	env, err := c.codexEnv(sess)
	if err != nil {
		return Spec{}, fmt.Errorf("codex session runner: %w", err)
	}
	sp := Spec{
		Node: node, Script: script, Dir: sess.Cwd, Env: env,
		Runs: CodexRunsMark(c.CodexAcp, script, c.AgyRunnerCode), SDK: store.SDKCodex, LLMAccount: sess.LLMAccount,
	}
	files, err := c.attach(&sp, sess, paths)
	if err != nil {
		return Spec{}, err
	}
	sp.Args = append(c.codexStartArgs(sess, paths), files...)
	if err := c.applyWalls(&sp, sess, paths); err != nil {
		return Spec{}, err
	}
	return sp, nil
}

func (c Config) codexEnv(sess store.RunnerSession) ([]string, error) {
	full := c.env(sess)
	env := stripClaudeProxyEnv(full)
	if sess.LLMAccount == "" {
		return env, nil
	}
	if _, err := c.pinnedProxyAccount(sess.LLMAccount, "Codex", "openai"); err != nil {
		return nil, err
	}
	proxyURL := paneProxyURL(full)
	if proxyURL == "" {
		return nil, fmt.Errorf("pinned llm account %q requires ccmux-llm-proxy URL, but none is set for this session", sess.LLMAccount)
	}
	return withEnv(env, map[string]string{
		"CCMUX_CODEX_PROXY_URL":     proxyURL,
		"CCMUX_CODEX_PROXY_ACCOUNT": sess.LLMAccount,
	}), nil
}

func (c Config) agyStartArgs(sess store.RunnerSession, paths Paths) []string {
	return append([]string{"--agy", c.Agy}, c.acpCommonArgs(sess, paths)...)
}

func (c Config) openCodeStartArgs(sess store.RunnerSession, paths Paths) []string {
	return append([]string{"--runtime", "opencode", "--opencode", c.OpenCode}, c.acpCommonArgs(sess, paths)...)
}

func (c Config) codexStartArgs(sess store.RunnerSession, paths Paths) []string {
	return append([]string{"--runtime", "codex", "--codex-acp", c.CodexAcp}, c.acpCommonArgs(sess, paths)...)
}

func (c Config) acpCommonArgs(sess store.RunnerSession, paths Paths) []string {
	conv := sess.ConversationID()
	args := []string{
		"--socket", paths.OpenSocket(sess.ID), "--state", paths.StateFile(conv), "--session-auto", conv,
		"--detached", "1", "--agent", sessionLabel(sess), "--media", paths.MediaDir(sess.ID),
	}
	if sess.Model != "" {
		args = append(args, "--model", sess.Model)
	}
	if c.Peers != "" && sess.PaneID != "" {
		args = append(args, "--peers-command", c.Peers)
	}
	if sess.Effort != "" {
		args = append(args, "--effort", sess.Effort)
	}
	if sess.PermissionMode != "" {
		args = append(args, "--permission-mode", sess.PermissionMode)
	}
	if sess.Role == store.RoleBuilder {
		args = append(args, "--auto-approve", "1")
	}
	return append(args, fenceArgs(sess)...)
}

// agyEnv returns the session environment for Antigravity without Claude's
// ANTHROPIC_BASE_URL proxy override or OAuth placeholder (Antigravity uses
// its own account auth).
func (c Config) agyEnv(sess store.RunnerSession) []string {
	return stripClaudeProxyEnv(c.env(sess))
}

func stripClaudeProxyEnv(full []string) []string {
	out := make([]string, 0, len(full))
	for _, kv := range full {
		if strings.HasPrefix(kv, "ANTHROPIC_BASE_URL=") ||
			strings.HasPrefix(kv, "_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL=") ||
			strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// DefaultClaudeModel is the model alias passed to Claude runner sessions
// when a session row has no explicit model pin. Pinning it explicitly keeps
// ccmux on Opus even when Claude Code's built-in "default" alias moves to
// Sonnet.
const DefaultClaudeModel = "opus"

// startArgs are the flags every start of a session has, from its row: where
// its runner listens and keeps its state, what it runs, and its fences.
func (c Config) startArgs(sess store.RunnerSession, paths Paths) []string {
	args := ownArgs(sess, paths)
	if c.Claude != "" {
		args = append(args, "--claude", c.Claude)
	}
	model := sess.Model
	if model == "" {
		model = DefaultClaudeModel
	}
	args = append(args, "--model", model)
	if c.Peers != "" && sess.PaneID != "" {
		args = append(args, "--peers-command", c.Peers)
	}
	args = append(args, runArgs(sess)...)
	return append(args, fenceArgs(sess)...)
}

// ownArgs are the flags of a session's runner itself: where it listens and
// keeps its state, which conversation it runs (its own id, or the one an
// agent has moved on to, whose state file is then its own too), and the
// user's settings.
func ownArgs(sess store.RunnerSession, paths Paths) []string {
	conv := sess.ConversationID()
	return []string{
		"--socket", paths.OpenSocket(sess.ID), "--state", paths.StateFile(conv), "--session-auto", conv,
		"--detached", "1", "--setting-sources", settingSources, "--agent", sessionLabel(sess),
		"--media", paths.MediaDir(sess.ID),
	}
}

// attach reads a session's brief and its loadout into sp, and returns the
// flags that name their files. Each is named only when there is one: a
// session with no brief has no standing prompt, and a nil loadout is a
// session that loads the user's whole Claude setup (a task's builder
// does), whose file is then removed, so the flag would name nothing.
func (c Config) attach(sp *Spec, sess store.RunnerSession, paths Paths) ([]string, error) {
	var args []string
	var err error
	if c.Brief != nil {
		if sp.Brief, err = c.Brief(sess); err != nil {
			return nil, fmt.Errorf("session runner: its brief: %w", err)
		}
	}
	if sp.Brief != "" {
		args = append(args, "--system-prompt-file", paths.BriefFile(sess.ID))
	}
	if c.Loadout != nil {
		if sp.Loadout, sp.LoadoutRecord, err = c.Loadout(sess); err != nil {
			return nil, fmt.Errorf("session runner: %w", err)
		}
	}
	if sp.Loadout != nil {
		args = append(args, "--loadout", paths.LoadoutFile(sess.ID))
	}
	return args, nil
}

// runArgs are what a session's Claude runs with besides its model: its
// effort, its permission mode and its advisor, each only when its row names
// one. A person's own session names none of them unless they picked an
// advisor, and keeps what their settings choose.
func runArgs(sess store.RunnerSession) []string {
	var args []string
	if sess.Effort != "" {
		args = append(args, "--effort", sess.Effort)
	}
	if sess.PermissionMode != "" {
		args = append(args, "--permission-mode", sess.PermissionMode)
	}
	if sess.Advisor != "" {
		args = append(args, "--advisor", sess.Advisor)
	}
	return args
}

// fenceArgs are a thread member's fences (claudeserve/readonly.mjs): read
// only while it is in its repo's own folder, and kept out of that folder
// once it works in its worktree. A session in no thread has neither.
//
// A task's builder is kept out with its file tools only: its brief tells it
// to copy the env files it needs from the repo's own folder. The full fence
// refuses any shell command that names that folder, but for a plain read or
// a plain cp out of it (agent/claudeserve/copyout.mjs).
func fenceArgs(sess store.RunnerSession) []string {
	inWorktree := sess.Worktree != "" && sess.Cwd == sess.Worktree && sess.Repo != ""
	switch {
	case sess.ReadOnly:
		return []string{"--read-only", "1"}
	case inWorktree && sess.Role == store.RoleBuilder:
		return []string{"--keep-out-files", sess.Repo}
	case inWorktree:
		return []string{"--keep-out", sess.Repo}
	}
	return nil
}

func sessionLabel(sess store.RunnerSession) string {
	if sess.Name != "" {
		return sess.Name
	}
	return filepath.Base(sess.Cwd)
}

// dropEnv are variables of the daemon's own process that must not reach a
// session: a tmux pane's identity and the addresses that go with it (the
// daemon, its hooks socket, its LLM proxy route), the bus shim's switches,
// Claude Code's markers of running inside another Claude, and its Artifacts
// switch (a person's session gets it, a builder or an agent must not
// inherit it from a daemon started in one). A daemon started from a ccmux
// pane (a test, a scratch daemon) carries all of them, and a session that
// kept them would report to, and bill, that pane. The session's own values
// are set after (Config.SessionEnv).
var dropEnv = []string{
	"CLAUDECODE=", "CLAUDE_CODE_ENTRYPOINT=", "TMUX=", "TMUX_PANE=",
	"CCMUX_PANE_ID=", "CCMUX_PANE_TOKEN=", "CCMUX_CMD_FILE=", "CCMUX_DAEMON_URL=", "CCMUX_HOOKS_SOCK=",
	"CCMUX_PEERS_URL=", "CCMUX_PEERS_CHANNEL=", "CCMUX_BUS_OWNER=", "CLAUDE_PEERS_NAME=",
	"ANTHROPIC_BASE_URL=", "_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL=", "CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH=",
	"CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-ccmux-proxy",
	"CLAUDE_CODE_ARTIFACT=", "OPENCODE_CONFIG_CONTENT=", "ZDOTDIR=",
	"CCMUX_OPENCODE_PROXY_URL=", "CCMUX_OPENCODE_PROXY_KIND=", "CCMUX_OPENCODE_PROXY_ACCOUNT=",
	"CCMUX_CODEX_PROXY_URL=", "CCMUX_CODEX_PROXY_ACCOUNT=",
	"CODEX_CONFIG=", "MODEL_PROVIDER=",
}

// env is a session's whole environment: the daemon's, without what must
// not leak, then the session's own, each name once.
func (c Config) env(sess store.RunnerSession) []string {
	var base []string
	if c.Env != nil {
		base = c.Env()
	}
	var own map[string]string
	if c.SessionEnv != nil && sess.PaneID != "" {
		own = c.SessionEnv(sess)
	}
	kept := make([]string, 0, len(base))
	for _, kv := range base {
		if !dropped(kv) {
			kept = append(kept, kv)
		}
	}
	return withEnv(kept, own)
}

func dropped(kv string) bool {
	for _, p := range dropEnv {
		if strings.HasPrefix(kv, p) {
			return true
		}
	}
	return false
}

// writeBrief writes a session's brief file, or removes one it no longer has.
func writeBrief(path, text string) error {
	if text == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o600)
}

// writeLoadout writes a session's loadout file whole, through a temporary
// name, or removes one it no longer has (nil). An empty loadout is still a
// file: "load nothing" is not "no loadout".
func writeLoadout(path string, body []byte) error {
	if body == nil {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// WriteSpec writes a session's spec whole, through a temporary name.
func WriteSpec(path string, sp Spec) error {
	b, err := json.MarshalIndent(sp, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ReadSpec reads a spec file.
func ReadSpec(path string) (Spec, error) {
	var sp Spec
	b, err := os.ReadFile(path)
	if err != nil {
		return sp, err
	}
	if err := json.Unmarshal(b, &sp); err != nil {
		return sp, fmt.Errorf("spec %s: %w", path, err)
	}
	if sp.Node == "" || sp.Script == "" {
		return sp, errors.New("spec " + path + " names no node or script")
	}
	return sp, nil
}

// Exec is the runner-exec verb: it reads the spec and replaces this
// process with the runner (or srtwrap when sp.Srt != nil), so systemd
// supervises the runner itself. Missing or incomplete srt launcher metadata
// returns walls.ErrNoWalls, which the verb turns into exit status
// walls.ExitRefused, and nothing of the session runs.
func Exec(specPath string) error {
	sp, err := ReadSpec(specPath)
	if err != nil {
		return err
	}
	bin, argv, err := execCommand(sp)
	if err != nil {
		return err
	}
	if err := os.Chdir(sp.Dir); err != nil {
		return fmt.Errorf("session folder: %w", err)
	}
	return syscall.Exec(bin, argv, sp.Env)
}

func execCommand(sp Spec) (string, []string, error) {
	if sp.Srt == nil {
		return sp.Node, append([]string{sp.Node, sp.Script, "serve"}, sp.Args...), nil
	}
	if sp.Srt.Node == "" || sp.Srt.Script == "" || sp.Srt.SpecFile == "" {
		return "", nil, fmt.Errorf("%w: incomplete srt sandbox launcher in spec", walls.ErrNoWalls)
	}
	if _, err := os.Stat(sp.Srt.SpecFile); err != nil {
		return "", nil, fmt.Errorf("%w: sandbox spec file %s cannot be read: %v", walls.ErrNoWalls, sp.Srt.SpecFile, err)
	}
	argv := []string{sp.Srt.Node, sp.Srt.Script, "--spec", sp.Srt.SpecFile, "--"}
	argv = append(append(argv, sp.EnvExec...), sp.Node, sp.Script, "serve")
	return sp.Srt.Node, append(argv, sp.Args...), nil
}
