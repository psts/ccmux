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

## Codex co-workers (Linux)

- **ACP over `codex-acp`** (tasks #393–#394): Codex runs as a fourth session
  SDK (`store.SDKCodex = "codex"`) via the shared `agyserve` sidecar
  (`--runtime codex --codex-acp <bin>`, backed by
  `@agentclientprotocol/codex-acp`). When `codex-acp` is found on `PATH` (or
  configured via `-codex-acp`), `GET /v1/sdks` advertises
  `{id: "codex", name: "Codex", available: true, version, models}` and the web
  UI's `+ Co-worker` modal and header SDK picker offer it alongside Claude,
  Antigravity, and OpenCode.
- **Model catalog and authentication:** The catalog reads
  `~/.codex/models_cache.json` (cached for 5 minutes in `agent/codex_acp.go`,
  omitting hidden models and falling back to `gpt-6-astra` and the built-in
  list when the cache is absent). Sign in on the host with
  `codex login --device-auth` (ChatGPT login) or an API key; under `srt`,
  `CODEX_HOME` points inside the session's `ownDir` (see `docs/sandbox.md`).
- **Live model/effort hotswapping and modes:** Live Codex sessions refresh
  `info.models`, `info.model`, `info.effort`, and `info.permissionMode` from
  ACP `configOptions` and support live model and reasoning-effort switches
  (including `ultra` when advertised by the model). Permission modes map
  `plan` to `read-only`, `default`/`acceptEdits` to `workspace-write`, and
  `auto` to `agent` (or `agent-full-access` when auto-approve or external
  sandbox is active).
- **Scope:** Codex is enabled for interactive repo co-workers (and header SDK
  switching) only; task builders and planners stay on Claude or Antigravity
  for now (`taskq/edit.go`, `api/tasks_pane.go`).

## Default main session SDK and renaming main sessions

- **Host-wide `defaultSessionSdk`** (task #404, `manager/defaultsdk.go`,
  Settings -> Harnesses): chooses which SDK (`claude`, `antigravity`,
  `opencode`, or `codex`, defaulting to `claude`) starts new repo main
  (`lead`) sessions when no SDK is explicitly picked: the pre-start `Main`
  draft tab, `POST /v1/sessions` with `kind: "lead"` and empty `sdk`, and
  automatic starts via `ensureLead` / bus `StartMain`. `GET/PUT /v1/settings`
  exposes `defaultSessionSdk`, refuses unknown (400) or unavailable (409)
  SDKs, and fails closed (503 / disabled picker) when the setting cannot be
  read. The page sends no `sdk` for a new main session while it does not know
  the default (`leadSDK` in `threads.js`), so the daemon decides or refuses.
  A draft's model and account go when its SDK changes (`setDraftSDK`).
- **Vendor-agnostic `Main` tab and renameable leads:** unnamed main sessions
  and pre-start draft main tabs are labeled `Main` beside their harness tag
  (`claude`, `agy`, `opencode`, `codex`) instead of hardcoding `Claude`. The
  draft tab's SDK picker stays synced to `defaultSessionSdk` until manually
  changed. Live main sessions can be renamed via More -> Rename or the
  session context menu (`POST /v1/sessions/{id}/title`), while
  `titleFromFirstPrompt` still skips `lead` sessions so only an explicit
  rename sets a lead's title.

## Per-session custom LLM accounts (Linux)

- **Pinning a Claude, OpenCode, or Codex session to a custom account** (tasks
  #386–#387, #407): configured LLM accounts in Settings > Accounts (such as
  OpenRouter, Z.ai, DeepSeek, or Ollama, typically marked `Manual only`) can be
  selected per co-worker in the `+ Co-worker` modal (`POST /v1/sessions` with
  `llmAccount`) or switched in the session header's Account picker
  (`POST /v1/sessions/{id}/account`, taking effect on the next restart).
  Antigravity does not support custom LLM accounts (400), and switching between
  SDKs clears any pinned `llmAccount`.
  - **Claude:** any Claude-compatible account (`llmproxy.KindAllowed`).
  - **OpenCode:** keyed accounts (`apiKeySet`) of kind `openai`, `anthropic`,
    or `claude`. `runner/spec.go` passes `CCMUX_OPENCODE_PROXY_URL`,
    `CCMUX_OPENCODE_PROXY_KIND`, and `CCMUX_OPENCODE_PROXY_ACCOUNT`, and
    `agyagent.mjs` injects a `"ccmux"` provider into `OPENCODE_CONFIG_CONTENT`
    with placeholder key `ccmux-proxy` (mapping model slugs to `ccmux/<model>`).
  - **Codex:** keyed accounts (`apiKeySet`) of kind `openai`. `runner/spec.go`
    passes `CCMUX_CODEX_PROXY_URL` and `CCMUX_CODEX_PROXY_ACCOUNT`, and
    `agyagent.mjs` sets `MODEL_PROVIDER=ccmux`, `CODEX_API_KEY=ccmux-proxy`,
    and merges `CODEX_CONFIG` (`model` + `model_providers.ccmux` pointing at
    the pane proxy URL).
- **Model selection:** picking a custom account queries
  `GET /v1/llm/accounts/{name}/models` and offers `Provider default` (for
  gateways like Z.ai that map `opus`/`sonnet`/`haiku` server-side), a
  searchable/grouped picker when more than 12 models are returned, and a custom
  model input in `+ Co-worker` when an upstream does not serve `/v1/models`.
  Claude-only features like the header Advisor picker are hidden on custom
  accounts. Model changes on third-party Claude or pinned OpenCode/Codex
  sessions apply on the next restart.
- **Third-party Claude compatibility env:** when a Claude session is pinned to
  an `openai`-kind or non-`claude` `manualOnly` account, `runner/spec.go`
  (`claudeCompatEnv`) automatically sets
  `CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS=1` and, when an explicit model is
  configured, maps `ANTHROPIC_MODEL`, `ANTHROPIC_DEFAULT_OPUS_MODEL`,
  `ANTHROPIC_DEFAULT_SONNET_MODEL`, `ANTHROPIC_DEFAULT_HAIKU_MODEL`, and
  `CLAUDE_CODE_SUBAGENT_MODEL` to that model so background and subagent calls
  do not hit hardcoded `claude-haiku-*` IDs.

## Live model hotswapping (Linux)

- **`POST /v1/sessions/{id}/model`** saves the model to the session row and,
  when the session is running on the same SDK and LLM account, forwards the
  switch live to the runner (`POST /model` in `claudeserve/routes.mjs`,
  `runner/live.go`):
  - **Claude (default / first-party accounts):** calls `query.setModel(model)`
    in `claudeserve/agent.mjs`, updates `o.model`, and broadcasts the new
    `info.model` and `info.settingsEffort`.
  - **Antigravity, OpenCode, and Codex:** calls
    `acp.setConfigOption(sessionId, "model", base)` in `agyserve/agyagent.mjs`
    and refreshes `info.model`, `info.models`, and `info.effort` from the
    returned ACP `configOptions`. An effort agy refuses is logged and the
    model switch stands; a timeout or crash on that call is an error, so the
    API answers `"on the next restart"`.
- **Restart-only fallback:** when the session is asleep, has a pending SDK or
  account switch (checked via `Supervisor.RunningTarget` against the running
  spec on disk), runs on a third-party Claude account (where Claude Code's
  `setModel` rejects non-Claude slugs and `claudeCompatEnv` pins subagent
  models at process start), or the runner refuses/lacks `/model`, the API
  answers `"applies": "on the next restart"` and the web UI keeps the restart
  bar. Account, SDK, and Claude Advisor changes remain restart-only.

## The page's address, and notification taps

- **There is one page, at `/`** (`daemon/web/index.html`). The terminal page
  was deleted in task #403: a tmux session has no page, only `tmux -L ccmux
  attach -t <name>` in a shell on the host (`tmux -L ccmux ls` lists them).
  `/threads.html` and `/old.html` redirect to `/` with their query (`web.go`),
  for saved links, the installed app and old notifications; the manifest keeps
  the id `/threads.html`, so the installed app stays the same app. An app
  installed from the terminal page (id `/`) opens `/` too.
- **Every file in `daemon/web` is one the page loads** (`web_test.go`
  TestNoFileIsDead). A new file needs its tag in `index.html` and its name in
  `web.go`'s embed line.
- **What an address names** (`route.js parseThread`): `?s=<session>`,
  `?ws=<repo>&tab=dashboard`, `?ws=<repo>&new=lead|thread` (a draft), and a
  bare `?ws=<repo>`, which is what an attention alert opens
  (`api/notifier.go`). That one means "go to this repo", never a draft: once
  the lists are read, `threads.js arrive` turns it into what a click on the
  repo's row opens (a helper that waits there comes before the Dashboard),
  an agent's home into its conversation, and an unknown id into the sidebar
  with a line. Until all three lists were read it waits; it never guesses.
- **A tap has one path** (`push.js takeTap` to `threads.js follow`), by the
  service worker's message or by the tap it stashed (a phone that froze the
  page drops the message). It selects in place. The stash is cleared only
  after the page has arrived, since a page coming back into view may reload
  onto a new build in the middle; one older than a minute is dropped.

## Who gets a repo's alerts

`api/audience.go alertAudience`, for a session that needs input, a finished
turn nobody looked at, and a page (`POST /v1/panes/{id}/page`):

1. **The last person who worked there, alone**, until someone else does. A
   prompt or an answered card on the page counts (`personDrove`, task #403),
   and so does typing in an attached terminal. Kept in `workspace_drivers`.
   Only a caller known by their own login counts; a script on this machine
   changes nothing.
2. Else everyone who has the repo's window open. Only the deleted terminal
   page said so (`window_open`, rows run out after 30 days), so in practice
   nobody has.
3. Else everyone subscribed.

A key ask and a login card go by step 2 and 3 only (`keyasks.go
windowLogins`): anyone may answer, so the last person is not enough. With no
window open anywhere that is everyone subscribed.

## Removing a repo

"Remove repo…" in a repo's menu (task #400, `web/threadrepoctl.js`) is
`DELETE /v1/workspaces/{id}` (`api/reporemove.go`).

- **Ends:** its public links, then every session in it, asleep ones too (main
  session, co-workers, planner, helpers), one by one and waited for. One that
  will not stop keeps the repo listed, with the reason, so it can be tried
  again. A helper goes through its thread's stand down, which removes its
  worktree only when nothing in it would be lost; a side helper's scratch
  copy always goes (`docs/side-helpers.md`), and the question says so. A
  session that came up during the removal and will not stop is a `warning` in
  a 200, never an error: the repo is gone by then. So is a saved row that
  could not be deleted.
- **Deletes in ccmux:** its place in the group, hostnames, notes, dev command
  and skill choices. To-dos, its "What it owns" line and its sandbox choice
  are kept by folder, and are there again if the repo is added again.
- **Never touches the folder on disk.**
- **Refused, `?force=1` or not** (409, code `repo-in-use`): an unfinished task
  has a part that is built here, a builder's session is here, or a thread with
  a member here is being merged. What cannot be read is a 503, never "not in
  use".
- **`force` only answers the guard before it** (`archiveGuard`: another person
  has the group open, or owns the host). The page shows that reason, asks,
  and only then sends it.
- `manager.KillWorkspace` has none of these checks. It is for undoing a
  half-made agent home; a person's removal goes through the route.

"What it owns…" in the same menu edits the line other sessions are told about
the repo (`GET`/`PUT /v1/workspaces/{id}/owns`). Its rules are in
`web/threadowns.js`: no save until the line was read.
