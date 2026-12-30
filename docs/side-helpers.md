# A main session asks other repos through side helpers (Linux)

A repo's main session (kind `lead`, in no thread: the repo's own session on
the thread page) that names another repo of its window by its plain name
(`send_message` or `delegate`) reaches a helper of its own for that repo,
`<repo>-for-<its repo>`, never that repo's old terminal session and never
that repo's own main session (`internal/threads/side.go`).

- **The helpers are a side thread** (`threads.kind = 'side'`, led by the
  main session, which itself keeps `thread_id` 0). Its row is made with its
  first helper; the member index adds every main session's pane
  (`indexSides`), so `Route` works before the row exists (`Lead` set,
  `ThreadID` 0).
- **A helper reads, checks and answers, and never lands a change.** Its
  first non-read command moves it into a scratch worktree (the thread move,
  with its own notice), where it runs anything; the side thread is never
  merged, and its scratch copy and branch are force-removed when it ends
  (`taskq.DropScratch`). Real work in another repo is a task part.
- **It ends when its cache is cold** (`threads.ExpireSide`, every minute,
  over `runner.Supervisor.Cold`): idle past the last turn's cache lifetime
  (1 hour on this host; Antigravity gives no lifetime, so it gets a chosen
  hour, `runner.agyQuiet`, for this and for the restarts below), no card, no message waiting, a finished turn, and
  no delegation it still owes. The next question starts a fresh one. The
  same pass closes a side thread whose main session ended without its
  helpers being stood down (`OpenSideThreads`, which does not filter on the
  lead the way `Threads()` does). A
  message that reaches a session just after it ended is handed back to its
  sender (`peers bounce`).
- **It also ends when its main session moves on** (`Service.MainMovedOn`):
  a new conversation that was really made (a clean start or Start over,
  heard from the runner's `CleanStarted`; a refused one or a resend is not
  heard) and filing a task each stand the helpers down (a planner's are
  not stood down by its filings, [planner.md](planner.md)). `CleanStarted` runs
  on its own goroutine, off the session's lock: a person's stand-down holds
  the side thread's lock while it tells the main session, so calling it
  under the session's lock deadlocked (caught in review, test
  `TestCleanStartedRunsOffTheSessionsLock`).
- A helper naming its main session's repo reaches the main session itself
  (`HelperRoute.Pane`). A main session ending stands its helpers down.
- **Everyone else who names a repo reaches its main session** (task #199,
  `peers/mainsession.go`), a repo's planner excepted ([planner.md](planner.md)): a role
  agent, a task builder, a helper naming its
  own repo, a terminal session, the bus's tools called by name. The main
  session is on the bus as `<repo>-s-<id>` and never takes the plain name,
  so a by-name send, quiet notice or delegation that finds no present peer
  called exactly that goes to the main session of the repo whose folder is
  called that, in the addressed group (asleep counts: the message wakes it
  through its inbox). A peer called exactly the plain name (a terminal
  Claude a person started) still wins, and helper routing above still runs
  first. `list_peers` shows it as `Name: sommelia-s-3aad55a4 (answers to
  sommelia)`. A main session naming its own repo is told so.
- **`spawn_if_missing` never opens a terminal Claude for a repo where
  sessions run.** With no exact peer and no main session it makes the
  repo's main session (`Service.StartMain` → `api.ensureLead`, what the
  thread page does for a repo that has none) and the message is its first
  prompt; what waits is taken by that session's peer alone. It starts in
  the sender's own group, as the tmux spawn did. Agents keep their own
  start. A host with no session runners (macOS, no systemd) keeps the tmux
  spawn as it was, and so does a name that is no repo of the window.
- **Behind the sandbox a helper runs as its repo's mode says**
  ([sandbox.md](sandbox.md), `memberMode`): open in a repo that is `off`,
  Strict in one that is `strict`, and in one that is `standard` the middle
  level a task builder gets (`builder`: its own worktree only, the repo's
  allowed ports and hosts, never chrome-pool). It is in no task, so it has
  no teammates' servers.
- **Not covered:** the tasks tool still wants a part in the filing repo.
- Main sessions read their own rule on the bus (`buscontext.Reader.Main`).
