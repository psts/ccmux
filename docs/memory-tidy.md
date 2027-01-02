# Memory is tidied every night

Every session runs on Claude Code's own prompt (the `claude_code` preset,
`claudeserve/agent.mjs`), with a brief appended when there is one. Before
2026-11-24 a session with no brief (every repo's main session) ran on the
SDK's bare prompt and was never told how to save memory.

- **A worktree shares its repo's memory** (Claude Code files it under the
  repo; tested 2026-11-24), so builders and helpers read and write the
  repo's own `MEMORY.md`. Non-Claude ACP sessions (Antigravity, OpenCode,
  Codex) resolve linked git worktrees back to the main repo root via
  `loadoutbridge.mjs` (`resolveMemoryRepoRoot`) and receive both `MEMORY.md`
  and its folder path in their prompt so they can follow linked notes. The
  builder brief asks for lessons to be saved.
- **The nightly tidy-up** (`internal/memtidy`, `cmd/ccmuxd/memtidy.go`,
  from `-memory-tidy-hour`, 3 by default, on `-memory-tidy-model`, sonnet for
  Claude):
  per repo with new conversations since its bookmark (the session rows
  give the folders, worktrees included, across Claude `.jsonl` and all ACP
  `.transcript.json` caches for Antigravity, OpenCode, and Codex), a headless
  runner edits a copy of the memory in `~/.local/state/ccmux/memory-tidy/work/`.
  The daemon enables nightly tidy-up whenever `-memory-tidy-hour` is in
  `0..23` and at least one of `claude`, `agy`, or `opencode`
  (`tidyRunners`) is installed on the host. Settings -> Harnesses (`memoryTidySdk`,
  `memoryTidyModel` on `GET/PUT /v1/settings`, stored in `settings` as
  `memory_tidy_sdk` / `memory_tidy_model`, `manager/memtidysettings.go`)
  picks the runner: `""` (Auto: follows `defaultSessionSdk` if its binary is
  installed, else falls back to `claude`) or an explicit `claude`,
  `antigravity`, or `opencode`, plus an optional model override
  (empty uses `-memory-tidy-model` for Claude or the harness default for
  non-Claude runners). Settings read errors fail closed and never guess.
  **Codex is refused** (`errCodexTidy` in `cmd/ccmuxd/memtidy.go`; Auto passes
  it over for `claude`, on Claude's default model: a saved model belongs to
  the SDK it was written for): `codex exec` starts a bubblewrap of its own, which
  cannot start inside `srt`, so it could read nothing and still exit 0. Before
  turning it on, run it once for real through `srtwrap`.
  The daemon then refuses a
  copy with no index, an index past Claude Code's load limit (200 lines,
  25,000 bytes, read in its code), half the notes removed, or a new
  secret; skips it if a session wrote the memory meanwhile; and otherwise
  backs the old one up (`backups/`, seven kept) and puts the new one in
  place file by file. Each night is a line in `log.jsonl` there and in
  ccmuxd's log (`memory tidy:`).
- **Its Claude reads and writes only its work folder because no tool is
  on its allow list** (`memtidy/headless.go`). Listed there, a tool is
  taken on any path: a Write landed in home (tested 2026-11-24), and a
  Read could copy a hidden secret into memory walled sessions read.
  Unlisted, `acceptEdits` takes reads and edits inside the folder, and
  anything outside asks, which `-p` refuses (tested: Read, Grep, Glob of
  home and a sibling folder). It has no walls; never list a tool there.
  It cannot delete, so a note it empties is removed.
- **Non-Claude tidy-up runners always run behind host `srt` walls**
  (`memtidy/headless_acp.go`, `HeadlessWalled`): because `agy -p`,
  `codex exec`, and `opencode run` do not share Claude Code's unlisted-tool
  workdir confinement, every non-Claude tidy-up pass runs wrapped inside
  `srtwrap` (bubblewrap) with `allowWrite` restricted strictly to the work
  folder (`dir`) and a per-run temp state subdir (opened via
  `OpenDaemonDirs` and removed after the run), `denyRead` hiding host
  secrets (`~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.config/ccmux`, daemon API
  token, keys DB, `~/.claude`, `~/.claude.json`, `~/.claude/settings.json`,
  other memory-tidy backups/logs, sibling repos, `/ext/projects`, and `/tmp`),
  and `allowPublicInternet: false` with only that harness's HTTPS (`:443`)
  LLM API domains allowed (no loopback ports, no local daemon API, no
  chrome-pool). If host `srt` / bubblewrap is not ready, the run fails
  closed and records the error in `log.jsonl`; it never falls back to
  running unsandboxed.
- **The walled run's folder names are short on purpose** (`.s<number>/t`,
  `walledTmp`): `srt` makes its sockets there, and a socket's path holds 107
  bytes. With `.srt-own-<number>/tmp` it was 108 on this host and every night
  would have failed.
- **To try a walled runner for real** on a throwaway folder (one turn of its
  account, under a minute): `TestMemoryTidyLive` in
  `cmd/ccmuxd/memtidywalls_test.go`. Antigravity (agy 1.6.7) and OpenCode
  (2.2.5) passed on 2027-01-02.
- **A night with no answer is a failed night**, whatever the exit status
  (`parseWalledAnswer`): taken as done, its conversations would be skipped for
  good.
- **It runs in the daemon, not as a job**: a deploy cuts it, nothing is
  applied, and the next quarter hour runs it again. On a host that never
  ran one, the first pass waits for the next night.
- **Its `claude -p` routes through the LLM proxy** (`/llm/pane/memory-tidy`,
  using the default account pool in `cmd/ccmuxd/memtidy.go`): the env is
  built on each run, and when the proxy holds auth for that pool it sets
  `CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-ccmux-proxy` so an expired host
  login in `~/.claude/.credentials.json` never breaks the nightly pass.
- **It never writes through a link** (`memtidy/liveroot.go`): a walled
  session can write `~/.claude/projects`, so it could plant one. The live
  memory is written through an `os.Root` (a link out of it is refused),
  the memory folder and its project folder must be real folders, and
  temp files are new ones of their own. A night with a note under a
  linked folder fails before anything is written. A write that fails
  partway is logged as `partial` with what landed and the backup folder
  to put back from.
- A busy night reads the oldest conversations up to its budget and
  leaves the rest for the next (`deferred` in the log).
- **Each repo has a switch, on by default** (task #195,
  `memtidy/switch.go`): the repo's right-click menu on the thread page
  ("Nightly memory: on · last night $0.42"), `GET/PUT
  /v1/workspaces/{id}/memory-tidy` (gated by the API token). It is the
  setting `memory-tidy:<repo's main folder>` (`todos.Keys`, so a
  worktree has none of its own): `off`, or `on <unix ms>` when switched
  on again, and a night then reads no further back than 48 hours before
  that. The time is in the setting, not in `state.json`, because that is
  the night's own file and a PUT would race it. An off repo is not read
  at all; a switch that cannot be read skips the repo that night.
- **Each night's cost is in the log** (`costUSD`): Claude runs with
  `--output-format json` and the daemon reads `result` and
  `total_cost_usd`. That is Claude Code's list price, not what the
  account is billed. An answer in another format is taken as the
  answer, cost unknown, so a Claude Code update does not fail every night.
  Logged text fields (`why`, `answer`, `unreadable`) are scanned in full
  for secrets before clipping (`sanitizeOutcome` in `memtidy/repo.go`) so
  a key straddling the log cap cannot leak a partial prefix.
- **Problems that keep coming back become to-dos** (`memtidy/proposals.go`):
  besides `./memory` its Claude may write `./proposals.json` (at most
  three, each one line with a proposed fix). A night that ran to the end
  (applied, unchanged or refused) files them on the repo's to-do list
  through `api.Server.AddTodo`, by "memory tidy-up", after the to-do
  rules and the same secret check as memory; `todos` in the log says how
  many. It never changes CLAUDE.md, skills or settings itself.
- **Claude Code's own auto-dream** does the same and stays off while
  Anthropic's switch for it is off on this account (`tengu_onyx_plover`
  in `~/.claude.json`); when it comes on, ours stands down
  (`memtidy.DreamLive`), so the two never tidy one memory.
- A scratch daemon tidies nothing unless given `-memory-tidy-hour`.
  `MEMTIDY_LIVE=<repo> go test -run TestLiveTidyOnACopy ./internal/memtidy`
  runs a real one on a copy (about 2 minutes on sonnet).
- Role agents are left out: their memory is in their own home, in two
  folders that have drifted apart (on the to-do list).
