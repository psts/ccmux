# Caps and walls: the sandbox (Linux)

Since task #178 every session service and every job service runs under caps,
and task and thread work can be walled into its worktree
(`daemon/internal/walls`, wired in `cmd/ccmuxd/sandbox.go`). Settings >
Sandbox holds both (`GET/PUT /v1/sandbox`, `POST /v1/sandbox/check`), and
shows what this host allows with the command that fixes what it lacks.

- **Caps are in the two unit templates** (`MemoryMax`, `CPUQuota`,
  `TasksMax`, `NoNewPrivileges=yes`, and `RuntimeMaxSec` for a job). Defaults:
  75% of memory, every core but one, 8192 processes, 6 hours. A changed cap
  rewrites the templates and reloads systemd, which **applies it to the
  running units at once** (seen live), a deploy included. So keep the
  defaults loose: they stop a runaway, nothing else.
- **Walls for runner sessions use `srtwrap` (tasks #373-#375); jobs still use a
  systemd drop-in file.** For walled runner sessions (task builders and thread
  helpers, both Claude and Antigravity), the supervisor writes a `0600` JSON
  spec (`<state>/<id>.sandbox.json`, `walls.SrtSpec`) and `runner-exec` execs
  the bundled `srtwrap` launcher (`daemon/internal/agent/srtwrap/wrap.mjs`,
  built on `@anthropic-ai/sandbox-runtime`) instead of a legacy systemd
  filesystem drop-in (replacing any legacy drop-in with a minimal
  `PrivateTmp=yes` drop-in while keeping caps in the unit template).
  - **Filesystem & secrets:** `allowWrite`/`denyWrite` restrict writes to the
    session's worktree, per-session state/cache folders, and `/tmp`, while
    `denyRead` hides host secrets (`~/.ssh`, `~/.config/ccmuxd`,
    `<runtime>/private` API token, `~/.claude/.credentials.json`, and sensitive
    host Unix sockets). On Linux, `allowAllUnixSockets` is enabled so
    `serve.mjs` can listen on its runner socket and hooks can reach
    `hooks.sock`, while `denyRead` hides every sensitive host socket.
  - **Network model:** Open public internet (`askCallback` allows public hosts)
    paired with `deniedResolvedAddresses` blocking private, LAN, loopback, and
    Tailscale ranges (`127.0.0.0/8`, `10.0.0.0/8`, `172.16.0.0/12`,
    `192.168.0.0/16`, `100.64.0.0/10`, `169.254.0.0/16`, `::1/128`, `fc00::/7`,
    `fe80::/10`).
  - **Loopback bridge:** Inside the sandbox, `srtwrap` runs `socat` forwarders
    only for explicit host loopback ports (`LocalURL` on `7900` for the peers
    bus, `with-keys`, and mediated site logins, and `LLMProxyURL` on `7901` for
    `ccmux-llm-proxy`; direct unauthenticated `chrome-pool` is not bridged in
    Strict mode). Unbridged host loopback ports stay blocked.
  - **Host-side control socket:** `srtwrap` listens on
    `<runtime>/<id>.srt-ctl.sock` (`runner.Paths.ControlSocket(id)`, mode
    `0600`) on the host side only (in `Runtime`, outside writable `SocketDir`,
    listed in `denyRead`, never in `allowUnixSockets`). It accepts
    newline-delimited JSON commands (`{"action":"allowHost","host":...}` /
    `{"action":"allowDomain","domain":...}`) to apply live network allow rules
    for proxy-routed hosts/domains without restarting the session (new direct
    TCP loopback bridges require a session restart).
  - **Private `/tmp` & host sockets:** Each `srt`-walled systemd unit keeps a
    minimal `PrivateTmp=yes` drop-in, and `SrtStrictDenyRead` masks host
    sockets (`/tmp/tmux-<uid>`, `/tmp/ccmux-hooks.sock`, `/run/user/<uid>/bus`,
    `systemd/private`, `cc-socks`, `openssh_agent`, `ssh-agent.socket`,
    `keyring`, `gnupg`, `docker.sock`, `podman`) via `bwrap` `denyRead`.
    Strict builders/helpers bridge only `ccmuxd` (`7900`) and
    `ccmux-llm-proxy` (`7901`), not direct unauthenticated `chrome-pool`.
  - **Violation telemetry:** Blocked proxy connections (filtered by
    `ignoreViolations`) append JSONL records (`{at, kind, target, reason}`) to
    `<state>/<id>.violations.jsonl` (`runner.Paths.ViolationsFile(id)`, mode
    `0600`, in `State` outside sandbox-writable `OwnDir`, opened with
    `O_NOFOLLOW`).
  - **Session sandbox API (API-token gated):**
    - `GET /v1/sessions/{id}/sandbox-violations` reads the tail of the
      session's `violations.jsonl` (capped to the last 100 entries / 64 KB;
      returns `{"violations":[]}` if no file exists yet, 404 on unknown
      session).
    - `POST /v1/sessions/{id}/sandbox-allow` accepts `{"host":"example.com:8443"}`
      or `{"domain":"example.com"}`, validates it, and forwards it over
      `<id>.srt-ctl.sock` with a 3s timeout (returns 200 `{"ok":true,"allowed":...}`,
      400 on invalid input, 404 on unknown session, 409 if not running behind
      `srt`, 502 on socket error; live allows apply to proxy-routed traffic,
      while new direct loopback TCP bridges apply on next restart).
    - Both routes stay behind `api/localgate.go` (human-only API token; never
      open to a pane token alone).
  - **Startup self-check & readiness:** `srtwrap` runs a startup self-check and
    exits with status 97 (`walls.ExitRefused`) if isolation did not take hold.
    Inner `shellBox` is automatically skipped when `srt` wraps a session.
    `walls.Prober` (`POST /v1/sandbox/check`) verifies `srt` readiness
    alongside `bwrap` and `socat`, and Settings > Sandbox surfaces `host.srt`
    and `host.srtWhy`.
  - Merge and tidy-up jobs still use a per-unit systemd drop-in
    (`~/.config/systemd/user/<unit>.d/50-ccmux-walls.conf`) until Phase 3
    migrates them. A test that names a unit prefix must remove what is left of
    these.
- **Only task and thread work is walled:** sessions with a role (a thread's
  lead and helpers, a task's builders) and the merge and tidy-up jobs. A
  repo's own session, a person's plain session and a role agent run under
  the caps only.
- **`ProtectSystem=strict` leaves `/home`, `/root` and `/run/user`
  writable** (seen live on systemd 255): `ProtectHome=read-only` is what
  closes home, and both are always written together.
- **What is open** (`walls.WorktreeWalls`, `walls.RepoWalls`, `walls.Caches`,
  `walls.ClaudeHome`): a session gets its worktree, of the repo's `.git` only
  `objects`, `refs`, `logs` and its own `worktrees/<name>` entry, and under
  home `~/.claude/projects` and caches of the walled units' own (next
  point). A merge or tidy-up job gets each repo's own folder (a fast-forward
  rewrites it) with `.git/hooks` and `.git/config` sealed read-only, the
  folder its worktrees are in, and the same under home. A tidy-up has no
  network; a merge keeps it (checks fetch). More folders: "Extra folders" in
  Settings.
- **The caches behind walls are not the person's** (`walls.ApartCaches`,
  task #183): in the place of `~/.cache`, `~/go/pkg/mod` and `~/.npm` a
  walled unit sees folders under `~/.local/state/ccmux/walled-caches`,
  which walled units share with each other and nothing outside the walls
  reads. The person's own hold what their other sessions run: the Python
  environment of an MCP server (`~/.cache/uv`, seen on this host), browsers,
  compiled Go packages. The price is one cold cache: the first walled build
  compiles and downloads everything. What a repo's checks need from a cache
  (Playwright's browsers, say) has to be installed once from behind the
  walls.
- **Never open more of `.git` to a session, and never `~/go`, `~/.config`,
  `~/.claude` or `~/.claude.json`.** Hooks, the config (hooksPath,
  fsmonitor), anything on the PATH and everything Claude Code reads (its
  settings and their hooks, the hook scripts, plugins, skills, commands,
  agents, `CLAUDE.md`, the MCP servers in `~/.claude.json`) would run later,
  outside the walls.
- **Of `~/.claude` a list is opened, the folder never** (`walls/claude.go`,
  task #183). A folder Claude Code reads that is not there yet
  (`~/.claude/agents`) cannot be sealed by name, so the top folder stays
  read-only and only `projects/` (conversations, memory) is opened. What a
  session sources before every shell command (`shell-snapshots/`,
  `session-env/`), and `sessions/` and a few more, are each walled unit's own
  (`Plan.Private`, a bind of a folder in the unit's own state over the shared
  one): shared, a walled unit would write another session's and run there.
  Seen live 2026-11-20 on Claude Code 2.1.329, with a haiku builder on a
  scratch daemon: a turn, a commit, the SessionStart gate snapshot and
  `qa-receipt.sh sign` work this way (all four write the worktree's git
  folder and `/tmp`). The qa commit review ran and wrote its log there too;
  its reviewers answered only in the earlier trial, where the session
  folders were still shared (on a scratch daemon they have no account to
  ask with). Refused and harmless: the plugins' bookkeeping and
  `~/.claude.json`. The login is not renewed from behind
  walls (the refresh lock is in `~/.claude` itself, so Claude Code sends no
  refresh token; read in its code); a walled session reads the login again
  when a session outside has renewed it, and with an account on the proxy it
  does not matter.
- **A unit sees its own part of the folders every unit shares** (`walls.Own`:
  an empty read-only folder with the unit's own files bound back in). For a
  session that is the sessions' state (other sessions' specs carry their bus
  tokens) and the sockets' folder: a walled session's socket is in
  `<runtime>/s/<id>.d/sock` (`runner.Paths.Socket` says which is current),
  because a runner takes a prompt from whoever connects. For a job it is the
  jobs' folder. Each kind's folders are hidden whole from the other kind.
- **Hidden from every walled unit** (`cmd/ccmuxd/sandbox.go` `secrets`): the
  folder with the API token ([api-token.md](api-token.md)), the daemon's config folder (registry,
  `peers-secret`, tailnet key), the clipboard token, the user's bus, and
  Claude Code's own sockets (`/run/user/<uid>/cc-socks`). Hide a folder, not
  a file the daemon writes again: a file replaced by a rename is a new file,
  which a unit that was already running then sees.
- **The self-check is the guarantee** (`walls.Check`). On a host that does
  not allow walls systemd starts the unit fully open and says nothing. So a
  walled unit's spec carries what it must find (`Spec.Walls`: another mount
  namespace than the daemon's, the paths that must refuse a write as a
  read-only file system, the folders that must take one), and `job-exec` and
  `runner-exec` check before any work. A job that fails it ends with a
  result that says so (the task reads merge failed, for a person). The check
  also tries what is hidden (a socket takes no connection, a file does not
  open, a folder does not list), that a shared folder shows only the unit's
  own, and that the nearest process outside the walls cannot be walked into
  through `/proc/<pid>/root` (closed by the user namespace systemd builds a
  user unit's walls in; seen live). A session
  exits with status 97 (`walls.ExitRefused`), which systemd does not restart
  (`RestartPreventExitStatus`); the supervisor puts it to sleep with the
  reason, and a builder's part carries that reason. Before that, the daemon
  refuses to start a walled unit at all when its probe of the host (a real
  trial unit, `ccmuxd walls-probe`) says no. Settings that cannot be read
  start nothing: "off" is never guessed.
- **A walled session keeps its state file in `<state>/<id>.own/`**, not
  beside every other session's spec, which it must not be able to rewrite
  (systemd restarts a crashed session on the spec that is on disk). The file
  follows the session when it becomes walled or open (`moveState`).
- **Claude Code's own sandbox for shell commands is a second switch, off by
  default** (`claudeserve/shellbox.mjs`, `--shell-box-write`). When `srt` wraps
  a session, inner `shellBox` is automatically skipped (avoiding nested
  bubblewrap). Where it runs on its own, a sandboxed command has a network of
  its own, so it reaches no loopback address (not a builder's dev servers, not
  this daemon) and only the hosts the person's Claude settings allow.
- **The user's bus is hidden** (`InaccessiblePaths`, `sandbox.go` `userBus`),
  and the self-check tries a real connection to it: through it
  `systemd-run --user` ran a command outside the walls (seen live).
- **The two holes of the v0.1.131 review are closed (task #183): Claude
  Code's config is sealed, and the daemon's API asks a caller on this
  machine for a token** ([api-token.md](api-token.md)). Seen live on a scratch daemon: a
  walled haiku builder was refused at every one of them, did its turn,
  committed, reported over the bus, and its merge and tidy-up landed walled.
- **What the walls still do not stop.** A walled session can message a
  session outside the walls over the bus (and start one with
  `spawn_if_missing`: since task #199 that is the repo's main session on the
  thread page, not a terminal Claude); it reads as a peer's message, not a
  person's, and the other Claude decides. It writes `~/.claude/projects` (its
  repo's memory is shared with the repo's own session, by Claude Code's design,
  and so are other sessions' conversations there). `srt`-wrapped runner
  sessions block private/LAN/Tailscale IPs and unbridged loopback ports (and
  hide `~/.ssh`), whereas merge jobs still use systemd drop-ins and keep full
  network access until Phase 3 migrates them.
- **Claude Code cannot save `~/.claude.json` from behind walls** (it writes
  through a lock folder and a temp file in home; traced live). The turn
  works; what it would have saved there is dropped.
- A walled path cannot be under `/tmp` (the unit's `/tmp` is its own), and a
  folder its walls name must exist, or systemd fails the unit with status
  226 and no path; `Plan.Validate` refuses both first, by name.
