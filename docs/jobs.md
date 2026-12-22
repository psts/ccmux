# Long work runs as jobs (Linux)

Since task #174 a thread's merge does not run inside ccmuxd, and since task
#175 neither does a queued task's merge (rebase, checks, fast-forward) or the
tidy-up after it. Each is a job: one run of the systemd user unit
`ccmux-job@<id>`, which is this binary as `ccmuxd job-exec <spec>`
(`daemon/internal/jobs`). The daemon writes the spec, starts the unit, and acts
on the result file when the unit has ended. A deploy, a crash of the daemon or
a reboot during a merge neither loses it nor runs it twice. The daemon keeps
every decision: what a failed merge does (back to its worker, back in line, to
a person), the task's row, the slots.

- **The kinds:** `thread-merge` (`merge-thread-<n>-<hex>`), `task-merge`
  (`merge-task-<n>-<hex>`) and `task-tidy` (`tidy-task-<n>-<hex>`). The first
  two are the same landing (`taskq.RunLand`); the third removes a merged task's
  worktrees, branches and briefs once the daemon has closed its workers.
- **A task's row is the guard.** The end of a task's merge is acted on only
  while the row still says `merging`, and acting on it moves the row off
  `merging` first. So every path in `taskq/mergejob.go` that calls a merge job
  settled must leave another status behind, and one that could not save
  returns an error. A task that says `merging` with no open job is put back in
  line; "the jobs could not be read" never counts as "no job".
- **One task merge at a time**, tidy-up included: the line is taken while a
  `task-merge` or `task-tidy` job is open (the `jobs` table says, not the
  daemon's memory).
- **What a worker is told is a row first** (`task_notices`, the outbox in
  `taskq/notices.go`): saved with the rows that send the part back, delivered
  on every pass until the bus took it, under a fixed id the bus keeps one
  message for. Send a worker anything about a merge through it, never with a
  bare `TellWorker`.
- **The session that filed a task is told when it lands** (task #215,
  `taskq/filer.go`, `Host.TellFiler` → `peers.NotifyNamed`). Each merge
  that lands sends the filer a quiet notice (`task-landed-<n>`). When its
  window then has nothing waiting, running, needing a person, built,
  merging or failed (planning does not count), every filer of what landed
  since the last drain is woken once (`queue-drained-<window>-<top>-<filer>`)
  with what landed, each repo's trunk against its upstream, and the push
  rule (dev: `/push`; main only: tell the person it is ready for `/ship`).
  "Since the last drain" is the setting `task-drain:<window>` (a finish
  time), seeded at a window's first landing; a pass also looks, so a cancel
  that empties the queue counts. The filer is `FiledBy`, a workspace name:
  it reaches the repo's main session by the repo's folder name, so a
  planner's task tells the main session. A builder or an unknown filer is
  skipped and logged; a failed send never touches the row. **The daemon
  never pushes.**
- **Watch one:** `journalctl --user -u 'ccmux-job@<id>'` is its log (the checks'
  own lines are in it); `systemctl --user list-units 'ccmux-job@*'` lists the
  ones running. The thread page shows the step and the time, and
  `GET /v1/threads/{id}` carries it as `merge`. A task's merge has no page of
  its own yet: its id is in ccmuxd's log (`jobs: merge-task-<n>-<hex> started`)
  and in the `jobs` table under subject `task:<n>`. Its files are in
  `~/.local/state/ccmux/jobs/<id>/`: `spec.json`, `journal.jsonl` (the steps the
  job finished), `result.json`, and `applied.jsonl` (what the daemon did with
  the result). The `jobs` table is the daemon's record. Files go two weeks after
  a job ended; rows stay.
- **The daemon is the only writer of the database.** A job writes files. What
  the daemon does with a result (`jobs.Handler`) is called again after a crash,
  so every handler must be safe to repeat: record each step in the applied
  journal, and name a message to a session after the job (`SendAs`), never
  `Send`.
- **A job can be run again at any time**, so every step must be safe to repeat
  too. The journal saves the minutes (checks that passed on a commit are not run
  again on it); it is not what makes a rerun correct.
- **"Is it dead" is systemd's to say, in so many words.** Only `inactive` or
  `failed` counts (`jobs.UnitState.Dead`). No answer, or any other state, means
  keep watching: taking a hiccup for a death would run a merge twice.
- A job that ends with no result is started again, three times at most; then
  it is lost: a thread is open again and its lead is told, a task reads merge
  failed and its note says what had landed. The unit stops a
  job at 6 hours (`RuntimeMaxSec`), a merge stops itself at 3.
- One job at a time works in a repo: it holds `~/.local/state/ccmux/locks/<repo>-<hash>.lock`
  (flock, so a dead job holds nothing). Thread merges, task merges and task
  tidy-ups all take it, so they never work in one repo at once.
- The unit caps a job at 75% of memory and every core but one, and kills its
  whole process group when it stops. A check sees the daemon's own environment
  (it rides in the spec, which is why the spec is 0600).
- Spec, result and what the daemon keeps of a merge carry a format number. A
  daemon that reads another one says so and guesses nothing: the thread is open
  again and the lead is told to look at the trunks. Raise `jobs.Version` (or
  `askFormat` in `threads/mergejob.go` or `taskq/mergejob.go`) when a format
  changes.
- **A scratch daemon runs no jobs unless it is given `-job-unit-prefix <its
  own name>`**, and any daemon that finds a template for another daemon's job
  folder leaves it alone. Without jobs, a thread's merge is refused with the
  reason, and a built task waits and says so in its note. The same holds on
  macOS and any host without systemd: nothing merges in the daemon any more.
  A test that names a prefix must stop its units and delete
  `~/.config/systemd/user/<prefix>@.service` afterwards.
- **"Mark merged" exists only where nothing merges** (task #201,
  `taskq.Rules`, made by `Runner.Rules` from whether it has `Jobs`). Where
  jobs run, done is no person's move from ready to merge or merge failed:
  the lens does not offer it and `PATCH /v1/tasks/{id}` refuses it with why
  (it would close the task with nothing merged). Every route asks the same
  `Rules`; never test a move against `humanMoves` alone.
- **A merge held by a repo's folder asks a person after 10 minutes**
  (`taskq/mergeblock.go`): the runner keeps what holds each built task
  (`FolderBlock`: a git lock, the trunk checked out elsewhere, uncommitted
  changes on it) and since when (a lock's file time, else first seen, in
  memory), the task view carries it as `block`, and `counts` carry
  `merge_stuck` for the sidebar. For a lock with no git process in the repo
  the page offers "Remove the stale lock", `POST /v1/tasks/{id}/clear-lock`
  (gated): `taskq.ClearStaleLock` removes only the lock `git rev-parse
  --git-path index.lock` names in one of the task's repos, a plain file of
  at most 64 KiB, 10 minutes old, while no process named git has its folder
  in the repo (`/proc`; a host without it refuses). It starts no merge: the
  next pass merges. The other blocks have no fix button.
- A new kind of job is a `jobs.Runner` in `jobKinds` and a `jobs.Handler` in
  `wireJobs` (`cmd/ccmuxd/jobs.go`), and a case in `workOf`
  (`cmd/ccmuxd/sandbox.go`): with the sandbox on, a job whose work the walls
  do not know is not started. Keep `internal/jobs` free of the packages
  that own the work.
