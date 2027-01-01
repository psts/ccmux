# Claude role agents are sessions (Linux)

Since task #177 a role agent on the claude harness (radar, x-post and the
rest) is a runner session (`ccmux-session@<id>`), not the sidecar typed into
a tmux pane on a loopback port. Its home is still its workspace in the
window (the row whose `agent` names its base), with no tmux session and no
panes behind it. The home has one session that has not ended, of kind
`agent`, kept across sleeps: so its pane id, its peer on the bus and its
mailbox stay the same. tmux is no longer what keeps an agent alive.

- **Where an instance runs is decided by where it is** (`api.onSession`):
  this daemon runs sessions, the base is on the claude harness, and the
  instance is not running in a tmux pane right now. A claude agent that was
  running in its pane at the deploy keeps every pane path (chat port, push,
  ctrl-d) until that run ends, and moves at its next start
  (`api.makeAgentSession`): its session is made under the old pane's id
  first, and only then is its tmux session closed and its pane rows removed
  (`manager.TmuxAgentPane`, then `RetireAgentTmux`), so a session that could
  not be made costs the agent nothing. What the bus had already sent the
  pane is marked read before that (`peers.SettlePaneMailbox`), or it would
  all run again as prompts. Other harnesses
  (opencode, pi, codex) and hosts without systemd keep the pane, unchanged.
- **Its spec is its base's, read at every start** (`runner.Config.Agent` →
  `api.AgentStart`): the same flags the pane's launch line carries
  (`agent.ClaudeRunnerArgs`; a test holds the two together), its `.env`
  files' values in the spec's environment (the spec is 0600 for that), the
  login shell's PATH, no loadout and no brief. Its flags come after the
  runner's own, where the sidecar keeps the last `--setting-sources`: that is
  how an isolated base wins. It runs the SDK's own Claude Code, as it did in
  its pane (`--claude` is not passed).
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
- **Lenses:** the thread page opens an agent's conversation
  (`/?s=<session>`). A click on one with no session starts it
  (`POST /v1/windows/{id}/agents/{name}`, `threads.js openAgent`) and opens
  the session it gets, or says above the sidebar why not. Only a click does:
  an address or a notification never starts an agent. The old lens sends a
  home with no panes to the thread page. The old chat routes (`/v1/panes/{id}/agent...`) answer 409 for a
  session's pane, and the attention board has no tile for one.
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
