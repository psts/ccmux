# ccmux

One workspace for your coding agents (Claude Code and Antigravity, plus optional terminal
harnesses), served from your server to any browser or phone on your Tailscale network.

ccmux runs your sessions as persistent background services on Linux and presents them in a
single web app: a Repo Dashboard, side-by-side co-worker chats, a queued task runner, role
agents, and a messaging bus between repos. Sessions survive browser closes, network drops,
and daemon deploys.

## How it works

ccmux is built around a Go daemon (`ccmuxd`), a separate LLM proxy service, per-session
systemd runners, and an embedded web app (the lens).

- **`ccmuxd`** (the daemon, Go) coordinates sessions, background jobs, the task queue,
  role agents, the peers bus, secrets, site logins, and dev hostnames, and serves the
  REST + WebSocket API. With `-tsnet` it joins [Tailscale](https://tailscale.com) as its
  own node and identifies browser callers via `tailscale whois`, with no passwords to
  manage. Local `/v1` calls are gated by a host API token (`docs/api-token.md`).
- **Session runners (`ccmux-session@<id>`)** run each Claude Code (Agent SDK,
  `claudeserve`) and Antigravity (ACP, `agyserve`) session in its own `systemd --user`
  unit on Linux. Conversations stay live across daemon restarts and refresh automatically
  nightly or after SDK/plugin updates (`docs/sessions.md`).
- **The LLM proxy (`ccmux-llm-proxy`)** runs as its own systemd service
  (`internal/llmserve`, `internal/llmproxy`) with multi-account routing, failover, and
  Meridian sidecars, so restarting `ccmuxd` does not interrupt streaming replies
  (`docs/llm-proxy.md`).
- **Background jobs (`ccmux-job@<id>`)** handle long-running work such as rebasing,
  running repo checks, merging tasks, cleaning up worktrees, and weekly sweeps in isolated
  systemd units (`docs/jobs.md`, `docs/worktree-sweep.md`).
- **The web lens (`daemon/web/`)** is a plain-JS PWA embedded directly into `ccmuxd`
  (no build step). Open it in any browser or install it as an app on desktop or phone.
- **Optional `tmux` panes** remain supported for non-SDK terminal harnesses (such as
  OpenCode or Codex) and hosts without systemd (macOS). The web page does not show them;
  attach from a shell on the host (`tmux -L ccmux attach`). Primary Claude/Antigravity
  sessions, task builders, and Claude role agents do not use `tmux` on Linux.

## Key features

Detailed design notes live in [`docs/`](docs/).

- **Co-workers and Repo Dashboard:** Group repos into shared windows. Each repo has a
  Dashboard (git status, to-dos, queued tasks, `.ccmux/docs`) and supports multiple
  co-worker sessions (Claude and Antigravity) working side by side, plus a built-in
  markdown document reader ([`docs/document-reader.md`](docs/document-reader.md)).
- **Peers bus (`ccmux-peers`):** Per-session MCP client letting sessions message each
  other across repos, delegate tracked work, summon read-only helpers in sibling repos,
  file to-dos, and queue tasks ([`docs/side-helpers.md`](docs/side-helpers.md)).
- **Task queue and builders:** Plan multi-repo features in a repo session, queue them,
  and let isolated worktree builders implement, verify, and land changes through gated
  merge jobs ([`docs/task-builders.md`](docs/task-builders.md),
  [`docs/planner.md`](docs/planner.md)).
- **Role agents and schedules:** Run persistent specialist agents with their own base
  definitions, plugins/MCP servers, shared window folders, and cron schedules
  ([`docs/role-agents.md`](docs/role-agents.md)).
- **API keys and saved site logins:** Store scoped secrets (repo, window, or global) and
  inject them on demand via `ccmuxd with-keys` with passkey reveal and "Ask me first"
  approval cards ([`docs/keys.md`](docs/keys.md)), plus managed signed-in browser sessions
  via `chrome-pool` ([`docs/site-logins.md`](docs/site-logins.md)).
- **Dev hostnames:** Expose a repo's local dev servers on stable HTTPS tailnet URLs
  (`internal/devhost`).
- **Sandbox (caps and walls):** Systemd memory, CPU, and process caps on all runner
  sessions and jobs (plus runtime caps on jobs), with optional per-worktree filesystem
  walls and shell sandboxing on Linux ([`docs/sandbox.md`](docs/sandbox.md)).
- **Nightly maintenance:** Automated nightly repo memory tidy-up
  ([`docs/memory-tidy.md`](docs/memory-tidy.md)), daily Claude SDK updates
  ([`docs/sessions.md`](docs/sessions.md)), and weekly worktree cleanup
  ([`docs/worktree-sweep.md`](docs/worktree-sweep.md)).

## Install a host

**GitHub releases stopped at v0.1.88 (2026-11-02).** Current installs build from a local
checkout. On a brand-new host, build both binaries into `~/.local/bin` and run the
installer once:

```sh
cd daemon
go build -o ~/.local/bin/ccmuxd ./cmd/ccmuxd
go build -o ~/.local/bin/ccmux-peers ./cmd/ccmux-peers
~/.local/bin/ccmuxd install
```

`ccmuxd install` writes the user service, joins the tailnet, and registers the peers MCP.
Once the service is installed, use `./build-daemon.sh` for all subsequent builds and
updates (it rebuilds both binaries, restarts `ccmuxd`, and verifies `ccmuxd` and
`ccmux-llm-proxy` health).

For older release installs (v0.1.88), `install.sh` still downloads the published tarball:

```sh
curl -fsSL https://raw.githubusercontent.com/psts/ccmux/main/install.sh | sh -s -- \
  --hostname <host-label> --authkey "$TS_AUTHKEY"
```

Tag the Tailscale node `tag:ccmux` (and `tag:ccmux-hub` for a multi-host hub) in the
Tailscale admin console. Multi-host federation notes are in
[`daemon/docs/multihost-runbook.md`](daemon/docs/multihost-runbook.md).

Host requirements:

- Linux with `systemd --user` (for session runners, background jobs, and the standalone
  LLM proxy; on macOS, `launchd` runs `ccmuxd` with the LLM proxy in-process and `tmux`
  panes).
- `tmux` >= 3.3 (required by `ccmuxd install` and daemon startup even when primary
  sessions run in systemd units).
- `git`, `node` (for the `claudeserve` / `agyserve` sidecars), and Go (when building from
  source).
- Tailscale with HTTPS certificates enabled (Admin -> DNS -> HTTPS Certificates).

## Update a host

Pull the latest `main` and run `./build-daemon.sh`. Do not run `ccmuxd upgrade` on a
source build newer than v0.1.88, as it fetches the older GitHub release.

Running sessions pick up updated runner code, Claude Code, skills, and `ccmux-peers` on
their next restart (automatically at their first idle window or manually via Restart).

Verify the running daemon:

```sh
ccmuxd version
curl -s http://127.0.0.1:7900/v1/health
```

## Open the lens

From another device on your tailnet, open `https://<host-label>.<tailnet>.ts.net`. From
the daemon's own host, run `ccmuxd lens-url` and open the one-time
`http://ccmux.localhost:7900/?key=...` link it prints (plain `http://127.0.0.1:7900` is
rejected by the local API token gate; see [`docs/api-token.md`](docs/api-token.md)).
Install it as a PWA from the browser (Chrome: Install app; Safari: Add to Dock; phone:
Add to Home Screen).

The native macOS app was retired on 2026-11-04 and is kept frozen on the
[`mac-app`](https://github.com/psts/ccmux/tree/mac-app) branch.

## Repository layout

```
docs/               current feature architecture and operational docs
daemon/             the ccmuxd daemon (Go)
  cmd/ccmuxd/         daemon entrypoint, `install`/`uninstall`, `llm-proxy`, `runner-exec`, `job-exec`, `with-keys`
  cmd/ccmux-peers/    per-session peers MCP thin-client
  internal/           session runners, Agent SDK / ACP sidecars, LLM proxy, task queue,
                      jobs, peers bus, keys, logins, devhost, walls, memtidy, REST/WS API
  web/                the web/PWA lens embedded into ccmuxd (plain JS, no build step)
  docs/               older design plans and multi-host runbooks
hooks/              Claude Code hook scripts (attention fan-out, co-author)
build-daemon.sh     build, install into ~/.local/bin, restart, and verify health
install.sh          curl|sh installer for published release tarballs (up to v0.1.88)
.goreleaser.yaml    manual release build config (ccmuxd + ccmux-peers)
```

## Development

The daemon is pure Go (no cgo):

```sh
cd daemon
go build ./cmd/ccmuxd            # build the daemon
go build ./cmd/ccmux-peers       # build the peers MCP client
go test ./...                    # run the Go test suite
go vet ./...
```

Full repo quality gates (Go formatting, complexity ratchet, Go vet/tests, sidecar unit
tests, and web lens checks) are listed in [`.claude/qa-gates`](.claude/qa-gates).

Run a scratch daemon in the foreground without touching a live install (isolated
`CCMUXD_ROOT`, tmux `-socket`, and in-process proxy; runners and jobs stay off unless you
build a persistent binary, pass isolated `-runner-unit-prefix` / `-job-unit-prefix`, and
remove those unit files and drop-ins from `~/.config/systemd/user/` afterward; see
[`CLAUDE.md`](CLAUDE.md)):

```sh
CCMUXD_ROOT=/tmp/ccmux-scratch go run ./cmd/ccmuxd \
  -addr 127.0.0.1:7990 \
  -socket ccmux-scratch \
  -llm-proxy-unit none
```

The web lens in `daemon/web/` is embedded into `ccmuxd` at build time, so rebuild the
daemon to see changes.

Cutting a GitHub release is manual only since 2026-11-02 (`gh workflow run release --ref
vX.Y.Z`). Validate `.goreleaser.yaml` locally with `goreleaser check` or
`goreleaser release --snapshot --clean`.
