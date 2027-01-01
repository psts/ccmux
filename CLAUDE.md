# ccmux

ccmux runs Claude Code (and Antigravity) sessions on a server and shows them on
a web page: a Go daemon (`daemon/`), its web lens (`daemon/web/`), a task
queue, role agents and the peers bus between sessions.

**How each feature works, and why, is in `docs/`. Read the feature's file
before you change it.** This file has only the rules that hold even when you did
not. When you change a feature, update its file there; add a line here only for
a rule whose breaking does harm.

| Working on | Read |
|---|---|
| LLM proxy, meridian sidecars (`llmserve`, `llmproxy`, `harness`, `meridian`) | `docs/llm-proxy.md` |
| Merges, tidy-up, anything long (`jobs`, `taskq/mergejob.go`, `threads/mergejob.go`) | `docs/jobs.md` |
| Caps, walls, what a walled session can reach (`walls`, `cmd/ccmuxd/sandbox.go`) | `docs/sandbox.md` |
| Any new or changed `/v1` route (`api/localgate.go`) | `docs/api-token.md` |
| API keys, "Ask me first", passkeys (`keys`, `passkeys`) | `docs/keys.md` |
| Site logins, chrome-pool (`logins`) | `docs/site-logins.md` |
| Public links for dev hostnames (`publicshare`) | `docs/public-shares.md` |
| Task builders, the watchdog, worktrees (`taskq`, `threads/builders.go`) | `docs/task-builders.md` |
| Helpers in other repos, bus routing by name (`threads/side.go`, `peers`) | `docs/side-helpers.md` |
| Make task, a repo's planner (`api/planner.go`) | `docs/planner.md` |
| Start over, nightly restart, SDK updates (`runner`, `sdkupdate`); the page's address; who gets a repo's alerts (`api/audience.go`) | `docs/sessions.md` |
| Role agents (`api.onSession`, `manager/agentsessions.go`) | `docs/role-agents.md` |
| Markdown files beside the chat, `threadmd.js` | `docs/document-reader.md` |
| A group's messages, the "Waiting for you" board (`threadpeers.js`, `threadboard.js`) | `docs/threads-board.md` |
| Nightly memory tidy-up (`memtidy`) | `docs/memory-tidy.md` |
| Weekly worktree sweep, disk check (`wtsweep`, `diskcheck`) | `docs/worktree-sweep.md` |
| A repo's dev server (`devserver`, `cmd/ccmuxd/devservers.go`, `api/devserver.go`) | `docs/dev-server.md` |

Older plans and runbooks are in `daemon/docs/`.

## Rules that always hold

Secrets and access:

- Never print the API token: what a session prints is saved in a transcript
  every session can read. Use it in place: `curl -H "Authorization: Bearer
  $(ccmuxd api-token)" ...`. Every `/v1` route except a short open list wants it.
- A key's or a site login's value goes in no answer, error, log line or use-log
  row. Two routes return key values (`/v1/panes/{id}/keys`,
  `/v1/keys/{id}/reveal`); add no third.
- A new route is gated by the API token unless it is on the open list in
  `api/localgate.go`. Never open one that starts, prompts or configures anything
  on a pane token alone. The one exception is `POST /v1/panes/{id}/dev-server`
  (user's call, task #402): keep it to the caller's own repo and the repo's own
  command, with no command, folder or environment in the request, and walled
  where the repo is. Do not widen it, and add no second one.
- Only a person on another machine answers an "Ask me first" card, unlocks
  Copy and Show, or makes a hostname public. Add no other way in.
- A public share's handler serves one hostname. Never put
  `devhost.Server.Handler` or the API behind a public listener.
- Never open more of `.git` to a walled session, and never `~/go`, `~/.config`,
  `~/.claude` or `~/.claude.json`: what is written there runs later, outside the
  walls.
- Give the memory tidy-up's Claude no allowed tools (`memtidy/headless.go`): a
  listed tool works on any path.

State and messages:

- The daemon is the only writer of its database. Jobs write files.
- A job, and every handler of its result, can run twice: make each step safe to
  repeat. A unit is dead only when systemd says `inactive` or `failed`.
- Settings or state that cannot be read are never guessed ("off", "no job",
  "signed in").
- Tell a builder about a merge through `task_notices`, never a bare `TellWorker`.
- Put a role agent to sleep only through `api.SleepAgentSession`, and read a
  conversation with `RunnerSession.ConversationID()`, never the session's id.
- The daemon never pushes to git.
- Keep `internal/llmserve`'s imports small, or every deploy restarts the proxy
  and cuts streaming replies.
- Raise the format number when a job's format changes (`jobs.Version`,
  `askFormat`).

Testing with a scratch daemon:

- Set `CCMUXD_ROOT` and give it its own `-runner-unit-prefix`,
  `-job-unit-prefix`, `-dev-unit-prefix` and `-llm-proxy-unit` (or `none`), or
  it can break this host's live sessions. Afterwards stop its units and delete its unit files and
  drop-ins from `~/.config/systemd/user/`.
- Never start the real role agents in a test: make a base on Haiku.
- Never move the task worktrees folder while a task is open.

## One lens, one page

The web lens (`daemon/web/`) is the only lens, and it has one page: Threads,
at `/`. The terminal page was deleted in task #403 (user's call, 2027-01-01):
do not bring back a page for tmux panes, and do not add a second page. A file
in `daemon/web` that the page does not load fails `web_test.go`.

The daemon's tmux and pane code stays: other harnesses, hosts without systemd
and panes still alive use it. They have no page, only `tmux -L ccmux attach`.

The native Mac app was removed from `main` on 2026-11-04 (user's call). Its
code (`Sources/`, `Tests/`, `SwiftTerm/`, `build-app.sh`, the release
workflow's Mac job) is kept, frozen, on the `mac-app` branch: there is no
parity rule and no Swift side to update. Comments in the daemon and web code
that mention the Mac app, SwiftTerm or the old lens describe history; they
are not a to-do.

The daemon can still run on macOS (darwin builds in `.goreleaser.yaml`,
launchd in `ccmuxd install`). Only the app is gone.

## What a signed receipt covers

`.claude/qa-gates` is the list; read it there rather than trusting a copy here.
Gates that need a tool this host lacks FAIL rather
than skip, so a fresh clone needs `go install
github.com/fzipp/gocyclo/cmd/gocyclo@latest` before it can sign anything.

`daemon/web` has no build step, bundler or lint. `node --check` is a parse, not
a lint: it catches a typo, never a logic error.

The complexity cap is 10, and the gate is a ratchet over the debt that existed
when it landed (`.claude/gates/gocyclo-frozen.txt`, the non-test functions listed there).
Anything new over the cap fails, and so does a frozen function that gets worse.
**The frozen list is delete-only.** Split the function, or land it under the
cap; adding a line to keep a gate quiet is how the list stops meaning anything.

Pruning is not left to memory: the gate walks the list itself and prints
`PRUNE` for an entry that is gone or under the cap and `IMPROVED n -> m` for one
that got better while holding its old number. Those REPORT, they do not fail —
a refactor that improved something should not turn the gate red — so the list
still only shrinks when a human acts on that output.

## Shipping

`/ship` runs direct-trunk here: `main` is both the working branch and the
release trunk, there is no `dev`. Pushing `main` fires the Coolify webhook and
deploys, so there is no safe intermediate state — the advisory review runs
BEFORE the push, and against the previous `v*` tag, because `origin/main...HEAD`
is empty on this branch model and would review nothing.

**Deploying is local (2026-11-02, user's call).** Nothing builds on GitHub: the
release workflow runs by hand only, and the last published release is v0.1.88.
After `/ship` pushes the tag it runs `./build-daemon.sh` from the clean tagged
checkout on verkstan (listed in `.claude/ship-after-release`). It builds ccmuxd and ccmux-peers, installs them in
`~/.local/bin` (by rename, never by writing into a running binary), restarts
the service and fails unless the running daemon reports the version it just
built, and unless the LLM proxy service answers with this build's proxy code;
that is the deploy, and its health line is the live check. The web lens is embedded in ccmuxd, so it ships with it. Never run
`ccmuxd upgrade` without a tag here: it fetches the latest GitHub release and
would put verkstan back on v0.1.88.

Since 2026-11-04 verkstan is the only daemon: the two Mac daemons
(`patric-ccmux`, `dasha-ccmux`) were uninstalled and their tailnet nodes
deleted. Check `GET /v1/hosts` before relying on that (from this machine
with the API token, as every `/v1` call but `/v1/health`: `curl -H
"Authorization: Bearer $(ccmuxd api-token)" ...`). A host added later
that is not verkstan is not updated by `/ship`; it needs a GitHub release run
by hand and `POST /v1/hosts/{id}/upgrade`, or `./build-daemon.sh` on it.
