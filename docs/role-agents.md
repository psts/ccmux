# Role agents are sessions (Linux)

Since task #177 (and extended to Antigravity, OpenCode, and Codex in task #409)
a role agent on any runner SDK (`claude`, `antigravity`, `opencode`, `codex`)
is a runner session (`ccmux-session@<id>`), not a process typed into a tmux
pane. Its home is still its workspace in the window (the row whose `agent`
names its base), with no tmux session and no panes behind it. The home has one
session that has not ended, of kind `agent`, kept across sleeps: so its pane
id, its peer on the bus and its mailbox stay the same. tmux is no longer what
keeps an agent alive.

- **Where an instance runs is decided by where it is** (`api.onSession`):
  this daemon runs sessions, the base resolves to a runner SDK (`claude`,
  `antigravity`, `opencode`, or `codex`), and the instance is not running in a
  tmux pane right now. An agent that was running in its pane at the deploy
  keeps every pane path (chat port, push, ctrl-d) until that run ends, and
  moves at its next start (`api.makeAgentSession`): its session is made under
  the old pane's id first, and only then is its tmux session closed and its
  pane rows removed (`manager.TmuxAgentPane`, then `RetireAgentTmux`), so a
  session that could not be made costs the agent nothing. What the bus had
  already sent the pane is marked read before that (`peers.SettlePaneMailbox`),
  or it would all run again as prompts. Non-runner legacy harnesses (such as
  `pi` or custom commands) and hosts without systemd keep the pane, unchanged.
- **Its spec is its base's, read at every start** (`runner.Config.Agent` →
  `api.AgentStart`, dispatched before `sess.SDKName()` in `BuildSpec` so the
  base is always the source of truth):
  - On `claude`: the same flags the pane's launch line carries
    (`agent.ClaudeRunnerArgs`; a test holds the two together), its `.env`
    files' values in the spec's environment (the spec is 0600 for that), the
    login shell's PATH, no loadout and no brief. Its flags come after the
    runner's own, where the sidecar keeps the last `--setting-sources`: that is
    how an isolated base wins. It runs the SDK's own Claude Code, as it did in
    its pane (`--claude` is not passed). When `Walls: true`, `claudeserve/walls.mjs`
    holds file writes to its own folders in-process.
  - On `antigravity`, `opencode`, and `codex`: `agyserve` runs the session with
    the base's `AGENTS.md` as its brief (`--system-prompt-file`), a structured
    loadout (`agent.Store.AgentLoadout` via `--loadout`) carrying the base's
    `skills/` folder, base `mcp.json` servers, and (when `Isolated: true`) its
    selected catalog capability plugins and MCP servers, `--add-dir` for the
    window's repos, shared folder, and base `addDirs`, `.env` values,
    and (for `opencode`/`codex`) pinned-account proxy env vars when the base
    pins a keyed LLM account. When `Walls: true`, `cmd/ccmuxd/sandbox.go`
    (`agentSrtSpec`) wraps the session in `srt` walls holding writes strictly
    to the agent's instance home, its own folder in `shared/<name>`, `/tmp`,
    walled caches, and its harness's own state folder, failing closed if `srt`
    or bubblewrap is unavailable.
  - **A walled agent's `.env` files are read inside its walls**
    (`api.acpAgentEnv`, `runner.Spec.EnvExec`): `ccmuxd env-exec` runs there,
    ahead of the runner. The agent writes those files, and `srtwrap` runs
    outside: a variable such as `OPENSSL_CONF` in its environment loads code
    into it, and a linked `.env` would have the daemon read a hidden file for
    the agent. Never put them in `Spec.Env`.
  - **A base that denies something is refused on these three SDKs**
    (`api.acpDenials`: a `deny` permission or any `toolDeny`), since only
    Claude's sessions can enforce it. `ask`, `allow` and `bashAllow` are not
    carried over either: edits and commands ask on a card, web reads do not.
  - Switching a base's harness between runner SDKs while an instance sleeps (or
    restarts) rotates the session onto a fresh conversation on the new SDK and
    keeps the previous SDK's conversation in `left_conversations`.
- **Sleep has one door** (`api.SleepAgentSession` → `runner.Supervisor.Sleep`):
  the idle exit, a person's Sleep, the editor's restart and the thread
  page's `/wanted` all go through it. It stops the unit under the session's
  lock, refuses while a prompt has not been read, and marks the next start
  fresh unless the base says `start: continue`. Put an agent to sleep any
  other way and it wakes in the wrong conversation.
- **Fresh means a new conversation in the same row.** `sessions.conversation`
  is the Claude conversation the row runs (empty: its own id), and
  `fresh_next` makes the next start open a new one. A crash, "Restart now" or
  a reboot never set the mark: they resume. Read a session's conversation
  with `RunnerSession.ConversationID()`, never its id.
- **A message wakes it like any session** (the bus hands it to the inbox),
  so `PushToAgentPane` and `WakePane` are never used for it. The cap on
  running agents still holds: a message for an asleep agent over the cap
  stays in its mailbox and is handed over at the bus's next sweep
  (`api.agentWakeHeld`); a wake from the thread page over the cap is a 409.
- **The lifecycle loop reads its pane** (`manager/agentsessions.go`): the
  runner pane carries `agent` and `agentVersion`, so idle exit, keep-alive,
  drift and the cap work as for a pane. Its idle clock is not in `panes`:
  after a restart it comes back from the attention on its session row.
- **The page** opens an agent's conversation
  (`/?s=<session>`). A click on one with no session starts it
  (`POST /v1/windows/{id}/agents/{name}`, `threads.js openAgent`) and opens
  the session it gets, or says above the sidebar why not. Only a click does:
  an address or a notification never starts an agent. An agent that still
  runs in a tmux pane has no conversation on the page. The old chat routes (`/v1/panes/{id}/agent...`) answer 409 for a
  session's pane; no page calls them.
- **A scratch daemon's agents are sessions too**, under its own
  `-runner-unit-prefix`, and load the `-peers-shim` it names. Without one
  (or with the live name) it runs no sessions at all (`runnerPrefix`):
  starting runners writes the template with the daemon's own binary, and
  on 2026-11-26 a builder's smoke test did that to the live template, so
  every session start failed once its worktree was tidied away. Never start
  the real role agents in a test: make a base on Haiku.
- **The session template carries an owner mark** (task #203,
  `runner.ownerMark`, as the job template's): `# ccmux-session-state=<its
  sessions folder>`. Any daemon that finds another folder there (or, in a
  file from before the mark, another folder in ExecStart's spec path)
  leaves it alone: its runners stay off, and a Sandbox save says why.
- **Adding, removing and schedules on the thread page** (task #400,
  `web/threadagentsctl.js`, meaning in `threadmanage.js`): a group's "Role
  agents…" lists every base with where it is in this group. One broken base
  fails the whole list, and its name is shown, never an empty list. An
  agent's own row has a menu too: sleep, end, "Schedules…".
  - `DELETE /v1/windows/{id}/agents/{name}` only puts an agent to sleep.
    Remove is `DELETE /v1/workspaces/{its home}` (`api/reporemove.go`): its
    session ends and the home leaves the group. Its folder stays, with its
    memory and this group's instructions, and is used again when it is added
    again.
  - **Removing an agent pauses its schedules in that group.** A due schedule
    starts its agent even where it is not added, so a live one would bring it
    back. A bus message to it still does.
  - A person changes a schedule with `POST
    /v1/windows/{id}/agents/{name}/schedules` `{action: pause|resume|remove,
    id}`, which wants the API token. It adds none: a new schedule is asked of
    the agent in its chat, and goes through its pane's route.
