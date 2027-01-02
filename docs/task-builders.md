# A queued task's builders are sessions (Linux)

Since task #176 the Claude that builds one part of a queued task is a runner
session (`ccmux-session@<id>`, Agent SDK), not a Claude typed into a tmux
pane. A task is a thread the queue leads: a row in `threads` with the task's
number (`task_id`) and no lead session, whose members are builders (role
`builder`), one per part, each in its part's worktree from its first moment.
The queue still owns everything it did: parts, starts-after, slots, the
watchdog, reports, the merge and tidy-up jobs, send-back.

- **The seam is `taskq.Host.StartBuilder`** (`threads/builders.go` makes the
  thread and the session). Its answer is the session's pane id, which is what
  a part's `pane_id` holds and how the tasks tool, the bus and the watchdog
  know the builder. A daemon with no session runners starts none, and waiting
  tasks say so in their note.
- **The pane's stamp is what makes it a worker.** A builder's runner pane
  carries `createdBy: "task-runner"` like the tmux workers before it
  (`manager/builders.go`); its signals, its dev servers' ports and the
  clearing of its worktree all key on that. Builders in a worktree are read
  from the session rows (`store.BuildersIn`), never from the pane list.
- **A runner's signals are translated for the watchdog** (`builderSignal`):
  busy is "at work" but never replaces a prompt's mark, and stopped is a turn
  that ended, not a person typing. "A person typed" comes from the prompt
  route (`api.personTyped`), because a runner's own prompt hook is not heard.
  A new way to prompt a builder as a person must call `NoteTaskPrompt` too.
- **A builder that only waits is not "Needs you"** (`taskq/quiet.go`). A
  turn that ended 10 minutes ago with no report gets one reminder, whatever
  runs. After it, a builder with background work running (a command that
  ends at a teammate's commit) is left alone for up to 2 hours; a dev server
  looks the same from here, so it is a limit and the reminder comes first.
  The question reads the whole snapshot under the queue's lock: once a
  minute at most, never in `TaskPane`. Any new sign that is not a question
  clears the watchdog's own "stopped without reporting"; a builder's own
  "stuck" report still wants a person.
- **Gone means asleep.** A builder's Claude counts as exited when its row
  says asleep, never when its unit is down between two restarts.
- **Names are the task's**: `<repo>-task-<n>` on the bus. A repo's plain name
  is still the repo's own session (its main session on the thread page,
  since task #199); a task's thread reroutes nothing and
  stands up no helper (`store.Threads` leaves it out on purpose, so the
  routing, the thread merge and its recovery never meet one).
- **The brief is the file beside the worktree** (`taskq.BriefFile`) and is
  the session's standing prompt at every start; a missing one fails the
  start. The tidy-up removes it after the session has ended.
- **A builder runs with** its part's SDK (`claude`, `antigravity`, `opencode`,
  or `codex`), model and effort, `--permission-mode auto`, the login shell's
  PATH, no loadout (it loads the person's whole Claude setup, as it did in a
  pane, so the repo's gates and commit review come along), and
  `--keep-out-files <repo>`: its file tools cannot write in the repo's own
  folder, its shell is not judged (its brief tells it to `cp` env files out
  of that folder). A part with no explicit SDK follows the Settings -> Tasks
  builder mode (`filer` follows the filing session's SDK; `claude`,
  `antigravity`, `opencode`, or `codex` forces that SDK). Settings -> Tasks
  also stores per-SDK default Normal and Hard builder models
  (`task_builder_models` / `taskBuilderModels`), falling back to built-in
  defaults for Claude (`opus` / `fable`) and Antigravity (`gemini-4-neon`),
  and to an empty model (harness default) for OpenCode and Codex. A part is
  hard by its effort alone (`taskq.IsHard`): a normal part may be set to run
  on the hard one's model.
- **A builder's commit reviews outlive its worktree** (task #204; the change
  is in the qa plugin, not in this repo). The plugin's commit-time hook keeps
  its marks and reports in the repo's shared `.git/qa/`, under the sha and
  under the change's patch-id, so a commit the merge rebased is still found
  and `/qa:review` at `/ship` skips it. A walled builder cannot write there
  (of `.git` it gets `objects`, `refs`, `logs` and its own
  `worktrees/<name>`): its reviews stay in the worktree, go with the
  tidy-up, and are done again at ship. A builder runs the plugin from
  `~/.claude/plugins`; a main session with qa on for its repo or window
  runs the catalog's copy (`~/.ccmux/capabilities/personal`), and "Update"
  on that source resets it to GitHub (`agent/capgit.go`, `syncCheckout`):
  a change made only in that folder is lost then.
- **A builder's dev servers die with its unit** (`KillMode=control-group`)
  when it is restarted or ended. Ports still come from the part's block.
- **A walled builder's servers answer on the host, and its teammates' answer
  inside it** (task #395, [sandbox.md](sandbox.md), "Builder"). The daemon
  listens on `127.0.0.1:<port>` for each route port of a walled builder and
  relays into its sandbox (`devhost.Relay`, fed by `publishRoutes` through
  `Host.SetTaskServers`), so the task's hostnames and the teammates reach
  it. In a repo that is `standard` a builder's sandbox bridges its
  teammates' route ports, never its own. The brief gives each teammate's
  server as `http://127.0.0.1:<port>` for calls between servers and the
  `https` name for a person's browser: the name leads to the daemon's
  tailnet listener, which is not opened to a sandbox (it also serves the
  lens and the API). A part added later (`add_part`) is not bridged into a
  builder that already runs; it is at that builder's next restart.
- **Tmux workers from before still finish the old way.** `TaskPane`,
  `ClearTaskFolder` and `TellWorker` serve both; `Manager.StartTaskPane` is
  kept only for them and their tests, and goes when they are gone.
- **On this host task worktrees are on /ext** (`/ext/sanlabs-home/.ccmux/worktrees`,
  to-do #101, 2026-11-25), set by the drop-in
  `~/.config/systemd/user/ccmuxd.service.d/worktrees-on-ext.conf`, which also
  sets `UV_CACHE_DIR=/ext/sanlabs-home/.cache/uv` for the daemon and so for
  every session and job. Home is on `/`, the repos and bun's and pnpm's caches
  on `/ext`: a hard link cannot cross disks, so on `/` every builder's install
  copied every package (tested: bun `links=1` on `/`, `links=3` on `/ext`).
  The drop-in overrides ExecStart whole: when `ccmuxd install` changes the main
  unit's flags, carry them into it. Never move the folder while a task is
  open: the queue works out a task's paths from it (`taskq.layoutOf`).
- **The brief's dev-server rules tell a builder that runs a scratch ccmuxd**
  to give it its own `-runner-unit-prefix`, `-job-unit-prefix` and
  `-llm-proxy-unit` (or none), and to remove its unit files after
  (`taskq.serverRules`).
- "Open session" on a part opens the builder's conversation
  (`/?s=<session>`); the part's view carries `sessionId`.
