package runner

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// A role agent's session (task #177, extended to Antigravity, OpenCode, and
// Codex in task #409). What a role agent starts with is its base's to say,
// so its spec is built from the base as it is at that start (Config.Agent),
// never from the row: a base edited while the agent slept is the one it
// wakes on.
//
// For Claude bases:
//
//   - The SDK's own Claude Code runs it, as it did in the pane, not the
//     host's: the agents page says which version agents run, and an
//     isolated base was checked against that one.
//   - It has no loadout and no brief of the daemon's: its base names its
//     plugins, its MCP servers and its instructions.
//   - Its flags come last on the line, where the runner's own would
//     otherwise win: an isolated base's setting sources replace the user's.
//   - Its .env files' variables are in its environment.
//
// For Antigravity, OpenCode, and Codex bases:
//
//   - agyserve runs the session with its base's AGENTS.md as Brief, its base
//     skills/MCP (and optional isolated catalog capabilities) as Loadout, its
//     window/base folders as --add-dir, and its .env variables merged in.
//   - When Walls is set, srt enforces OS-level write walls to WriteRoots, and
//     the .env files are read inside them (EnvExec): the agent writes those
//     files, and srtwrap itself runs outside the walls.

// AgentStart is what one start of a role agent's session gives the runner,
// built fresh from its base at every start.
type AgentStart struct {
	SDK  string
	Args []string
	Env  map[string]string
	// EnvExec is the command that loads a walled agent's .env files and then
	// becomes the runner. It runs inside the sandbox (Spec.EnvExec).
	EnvExec []string
	Model   string
	Version string
	Route   string
	Brief   string
	Loadout []byte
	// Rules is the base's permissions for the sidecar (agent.SessionRules
	// as JSON); a Claude session gets its own in Args.
	Rules      []byte
	AddDirs    []string
	Walls      bool
	WriteRoots []string
}

// buildAgentSpec builds a Spec for a role agent's session, asking Config.Agent
// first so the base is always the source of truth for which SDK it wakes on.
func (c Config) buildAgentSpec(sess store.RunnerSession, paths Paths) (Spec, error) {
	if c.Agent == nil {
		return Spec{}, errors.New("session runner: this daemon starts no role agents")
	}
	start, err := c.Agent(sess)
	if err != nil {
		return Spec{}, fmt.Errorf("session runner: agent %s: %w", sessionLabel(sess), err)
	}
	sdk := store.NormalizeSDK(start.SDK)
	if sdk == store.SDKClaude {
		return c.claudeAgentSpec(sess, paths, start)
	}
	return c.acpAgentSpec(sess, paths, start, sdk)
}

// claudeAgentSpec finishes a Spec for a Claude role agent's session,
// resolving SessionEnv and third-party compat env against the base's pinned
// Route so it never stamps or strips proxy auth using an empty sess.LLMAccount.
func (c Config) claudeAgentSpec(sess store.RunnerSession, paths Paths, start AgentStart) (Spec, error) {
	script, node, err := c.Sidecar()
	if err != nil {
		return Spec{}, fmt.Errorf("session runner: %w", err)
	}
	effective := sess
	effective.SDK = store.SDKClaude
	effective.LLMAccount = start.Route
	effective.Model = start.Model
	env, err := c.claudeCompatEnv(effective, c.env(effective))
	if err != nil {
		return Spec{}, fmt.Errorf("session runner: agent %s: %w", sessionLabel(sess), err)
	}
	args := ownArgs(sess, paths)
	if start.Model != "" {
		args = append(args, "--model", start.Model)
	}
	if c.Peers != "" && sess.PaneID != "" {
		args = append(args, "--peers-command", c.Peers)
	}
	return Spec{
		Node:         node,
		Script:       script,
		Dir:          sess.Cwd,
		Args:         append(append(args, runArgs(sess)...), start.Args...),
		Env:          withEnv(env, start.Env),
		Runs:         RunsMark(c.Claude, script, c.RunnerCode),
		SDK:          store.SDKClaude,
		LLMAccount:   start.Route,
		AgentVersion: start.Version,
	}, nil
}

// acpAgentSpec builds an agyserve Spec for an Antigravity, OpenCode, or Codex
// role agent, reusing task #407's pinned-account proxy env vars and wrapping
// the process in srt when start.Walls is set.
func (c Config) acpAgentSpec(sess store.RunnerSession, paths Paths, start AgentStart, sdk string) (Spec, error) {
	script, node, err := c.acpAgentSidecar(sdk)
	if err != nil {
		return Spec{}, err
	}
	effective := acpEffectiveSession(sess, start, sdk)
	runs, env, args, err := c.acpAgentRuntime(effective, paths, sdk, script)
	if err != nil {
		return Spec{}, fmt.Errorf("session runner: agent %s: %w", sessionLabel(sess), err)
	}
	sp := Spec{
		Node:         node,
		Script:       script,
		Dir:          sess.Cwd,
		Env:          withEnv(env, start.Env),
		Runs:         runs,
		SDK:          sdk,
		LLMAccount:   effective.LLMAccount,
		AgentVersion: start.Version,
		Brief:        start.Brief,
		Loadout:      start.Loadout,
	}
	sp.Args = appendACPAgentArgs(args, start, paths, sess.ID)
	if start.Walls {
		sp.EnvExec = start.EnvExec
		if err := c.applyAgentWalls(&sp, effective, paths, start.WriteRoots); err != nil {
			return Spec{}, err
		}
		return sp, nil
	}
	sp.SandboxMode = string(walls.RepoModeOff)
	return sp, nil
}

func acpEffectiveSession(sess store.RunnerSession, start AgentStart, sdk string) store.RunnerSession {
	effective := sess
	effective.SDK = sdk
	effective.Model = start.Model
	if store.SupportsLLMAccount(sdk) {
		effective.LLMAccount = start.Route
	} else {
		effective.LLMAccount = ""
	}
	// Under srt on Codex, CODEX_ACP_EXTERNAL_SANDBOX=true requires omitting
	// workspace-write so Codex does not attempt nested bubblewrap inside srt.
	if sdk == store.SDKCodex && start.Walls {
		effective.PermissionMode = ""
	}
	return effective
}

func appendACPAgentArgs(args []string, start AgentStart, paths Paths, sessionID string) []string {
	for _, dir := range start.AddDirs {
		if dir != "" {
			args = append(args, "--add-dir", dir)
		}
	}
	if start.Brief != "" {
		args = append(args, "--system-prompt-file", paths.BriefFile(sessionID))
	}
	if start.Loadout != nil {
		args = append(args, "--loadout", paths.LoadoutFile(sessionID))
	}
	if start.Rules != nil {
		args = append(args, "--rules", string(start.Rules))
	}
	return args
}

func (c Config) acpAgentSidecar(sdk string) (script, node string, err error) {
	bins := map[string]struct{ bin, msg string }{
		store.SDKAntigravity: {c.Agy, "session runner: Antigravity (agy) is not installed on this host"},
		store.SDKOpenCode:    {c.OpenCode, "session runner: OpenCode (opencode) is not installed on this host"},
		store.SDKCodex:       {c.CodexAcp, "session runner: Codex (codex-acp) is not installed on this host"},
	}
	entry, ok := bins[sdk]
	if !ok {
		return "", "", fmt.Errorf("session runner: unknown agent sdk %q", sdk)
	}
	if c.AgySidecar == nil || entry.bin == "" {
		return "", "", errors.New(entry.msg)
	}
	script, node, err = c.AgySidecar()
	if err != nil {
		return "", "", fmt.Errorf("%s session runner: %w", sdk, err)
	}
	return script, node, nil
}

func (c Config) acpAgentRuntime(sess store.RunnerSession, paths Paths, sdk, script string) (runs string, env, args []string, err error) {
	switch sdk {
	case store.SDKAntigravity:
		return AgyRunsMark(c.Agy, script, c.AgyRunnerCode), c.agyEnv(sess), c.agyStartArgs(sess, paths), nil
	case store.SDKOpenCode:
		env, err = c.openCodeEnv(sess)
		return OpenCodeRunsMark(c.OpenCode, script, c.AgyRunnerCode), env, c.openCodeStartArgs(sess, paths), err
	case store.SDKCodex:
		env, err = c.codexEnv(sess)
		return CodexRunsMark(c.CodexAcp, script, c.AgyRunnerCode), env, c.codexStartArgs(sess, paths), err
	default:
		return "", nil, nil, fmt.Errorf("session runner: unknown agent sdk %q", sdk)
	}
}

// withEnv is env with own's variables, each replacing the one of its name.
func withEnv(env []string, own map[string]string) []string {
	out := make([]string, 0, len(env)+len(own))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if _, replaced := own[name]; !replaced {
			out = append(out, kv)
		}
	}
	names := make([]string, 0, len(own))
	for name := range own {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		out = append(out, name+"="+own[name])
	}
	return out
}
