# Sessions: starting over and staying current

## Start over, not Claude Code's /clear (Linux)

A Threads session's "Start over" (`POST /v1/sessions/{id}/start-over`,
`runner.Supervisor.StartOver`) is a clean start with no message: a new
conversation in the same row, the old one kept above a divider. The thread
page turns a typed `/clear` into it, and never sends `/clear` to Claude
Code in a runner session: it switches conversation inside the runner, the
daemon never hears, and the next restart resumes the old one (seen live
2026-11-21: the cleared word came back after a restart). An agent has no
Start over (its base says when it starts fresh: Sleep marks the next start
fresh); its typed `/clear` is refused with that.

## Sessions stay current by themselves (Linux)

- **A person's session restarts itself every night** (task #315,
  `-session-refresh-hour`, 0 by default, local time; -1 never;
  `runner/refresh.go`, `runner/nightly.go`): from that hour, every session
  whose unit started before it is due, and restarts on the same
  conversation the first time nothing would be lost: no turn, no card, no
  message waiting, no background task, and its prompt cache already cold.
  Busy at the hour, it waits for that moment however long it takes (into
  the next day too), then restarts once; one started after the hour is
  fresh until the next night. The old `-session-refresh-after` is accepted
  and ignored, so an old unit line still starts. That is
  how a lead picks up Claude Code (specs name the `~/.local/bin/claude`
  link, which Claude Code's updater moves), plugins, skills and the SDK.
  It goes sooner, on the same quiet, when its skills or plugins changed
  (the page's "Skills changed" bar, `Config.StaleLoadouts`) or it started
  on another Claude Code, SDK or runner code than a start now would run
  (its spec's `runs` mark against `Config.RunsNow`; the runner's code is
  `agent.ClaudeServeCodeHash`, since a deploy rewrites its files in
  place), once per change, whether or not the nightly restart is on. A
  spec from before the mark existed, or a session still out of date after
  its restart, waits for the night.
  One session at a time; one that does not come back stops the rest and
  says so in its note. Role agents and task builders are left out.
- **The SDK moves daily without a release** (`internal/sdkupdate`,
  `agent/sdkchannel.go`): the newest on npm goes into
  `<agents>/.ccmux/claude-sdk/<version>/`, a real Haiku session runs on it
  (host claude and the SDK's own), and only then does `current.json` send
  new starts there. A failure is kept in `status.json` and shown in
  Settings > Agents. The pinned install in `.ccmux/claude-serve` stays and
  serves when nothing newer passed; a newer pin wins over `current`.
- A scratch daemon tries no update unless given `-sdk-update-every`.

## OpenCode co-workers (Linux)

- **ACP over `opencode acp`** (tasks #384–#385): OpenCode runs as a third
  session SDK (`store.SDKOpenCode = "opencode"`) via the shared `agyserve`
  sidecar (`--runtime opencode --opencode <bin>`). When `opencode` is found on
  `PATH` (or configured via `-opencode`), `GET /v1/sdks` advertises
  `{id: "opencode", name: "OpenCode", available: true, version, models}` and
  the web UI's `+ Co-worker` modal and header SDK picker offer it alongside
  Claude and Antigravity.
- **Dynamic models and searchable picker:** The catalog queries
  `opencode models` (cached for 5 minutes in `agent/opencode_acp.go`) and live
  sessions update `info.models`, `info.model`, `info.effort`, and
  `info.permissionMode` from ACP `configOptions`. Default model prefers
  `opencode/deepseek-v4.1-flash-free`, then the first `opencode/*` model. When
  a harness offers more than 12 models, both the `+ Co-worker` modal and the
  session header show a search filter that groups models by provider prefix.
- **Instructions and permissions:** `agyserve` passes per-session instructions
  and permission policy via `OPENCODE_CONFIG_CONTENT` (writing the session's
  instructions to a temp file and cleaning it up on exit).
- **Scope:** OpenCode is enabled for interactive repo co-workers (and header
  SDK switching) only; task builders and planners stay on Claude or
  Antigravity for now (`taskq/edit.go`, `api/tasks_pane.go`).
