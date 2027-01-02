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
- **Walls for runner sessions use `srtwrap` (tasks #373-#375, #378, #383);
  jobs still use a systemd drop-in file.** For walled runner sessions (task
  builders, thread helpers, and Standard/Strict repo sessions and co-workers,
  Claude, Antigravity, OpenCode, and Codex), the supervisor writes a `0600` JSON spec
  (`<state>/<id>.sandbox.json`, `walls.SrtSpec`) and `runner-exec` execs the
  bundled `srtwrap` launcher (`daemon/internal/agent/srtwrap/wrap.mjs`, built
  on `@anthropic-ai/sandbox-runtime`). The legacy session-side systemd
  filesystem drop-in wiring (`runner.Config.Walls`, `runner.Spec.Walls`,
  `sandbox.sessionWalls`) has been retired (task #383); walled runner units
  keep only a minimal `PrivateTmp=yes` drop-in plus caps in the unit template,
  while `walls.Plan` and `sandbox.jobWalls` remain intact for jobs.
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
    bus, `with-keys`, and mediated site logins, `LLMProxyURL` on `7901` for
    `ccmux-llm-proxy`, and authorized host-managed SSH tunnel ports; direct
    unauthenticated `chrome-pool` is bridged only into a repo's own Standard
    sessions, never into a builder or a helper). Unbridged host loopback
    ports stay blocked. All of a session's loopback comes from one
    `loopbackPlan` (`cmd/ccmuxd/sandbox.go`), which both its spec and its
    signature are made from.
  - **Host-managed SSH tunnels (task #382):** Named SSH local port forwards
    stored in SQLite (`tunnels` table, `store/tunnels.go`) and supervised on
    the host outside any sandbox by `internal/tunnels` (`ssh -N -L
    127.0.0.1:<local>:<remote_host>:<remote_port> -o BatchMode=yes -o
    ExitOnForwardFailure=yes -o ServerAliveInterval=15 -o ServerAliveCountMax=3
    -o ConnectTimeout=10 -- <ssh_target>`). `ssh_target` and `remote_host` are
    validated against leading `-`, whitespace, shell, and control characters to
    prevent SSH option injection; `local_port` must be in `1024..65535` and
    never `7900` or `7901`. Each tunnel probes `127.0.0.1:<local_port>` to
    report `connected`, reconnects with bounded exponential backoff on
    unexpected exit, auto-starts on daemon boot when `auto_start=true`, and
    stops cleanly on shutdown (`StopAll`). All `/v1/tunnels` CRUD and
    `start`/`stop` routes (`api/tunnels.go`) stay behind `api/localgate.go`
    (API token required; never open to pane tokens). For any sandboxed session
    (Standard or Strict, runner or tmux harness) whose canonical repo key or
    window matches a tunnel's `scopes`, `cmd/ccmuxd/sandbox.go` adds that
    tunnel's `local_port` to `AllowedLoopbackPorts` (and tracks it in
    `sandboxSignature`) while keeping `~/.ssh` strictly in `denyRead`. Active
    authorized tunnels are advertised in an `SSH TUNNELS` section of
    `buscontext` (`Paragraph`, `Fit` under the 16384-char cap, and `Section`)
    so agents connect to `127.0.0.1:<local_port>` directly without trying to
    run `ssh -L`. Managed in Settings > Tunnels (`daemon/web/settingstunnels.js`).
  - **Dynamic `devhost` reverse bridge (`dev-mux.sock`, task #380):** Each
    `srt`-walled runner session starts an in-sandbox TCP relay
    (`srtwrap/devmux.mjs`) listening on `<runtime>/s/<id>.d/dev-mux.sock`
    (`runner.Paths.DevMuxSocket(id)`, mode `0600`, inside the session's own
    writable `SocketDir` and hidden from all other sandboxed sessions via
    `SrtStrictDenyRead`'s `SocketsDir`). Because `devmux.mjs` runs inside the
    sandbox's network namespace while the Unix socket inode lives in the
    bind-mounted `SocketDir`, the host dials `dev-mux.sock`, writes
    `"<port>\n"` (validated `1..65535`, max 16-byte header, zero error leak on
    failure), and streams raw TCP/HTTP/WebSocket (Vite HMR) traffic directly to
    `127.0.0.1:<port>` inside the sandbox. `devhost.Table` routes to
    `devhost.Target{Port, UnixSocket, TargetPort}`: when a workspace has an
    active interactive `srt` session (and no host pane of that workspace holds
    the port), `manager.AllHostnameTargets` routes its hostnames through the
    session's `dev-mux.sock` (falling back to host `127.0.0.1:<port>` when
    unsandboxed or when a non-held host listener such as Docker answers) and
    `StampHostnameTargetRuntime` probes listening status through `dev-mux.sock`
    so newly added hostnames work mid-session with zero session restart.
  - **Same-window sibling Hostname port bridging (task #380):** For
    Standard-mode repo sessions and co-workers (`sess.Role == ""`,
    `mode == "standard"`), and for builders and helpers in a Standard repo
    (`mode == "builder"`, below), `cmd/ccmuxd/sandbox.go` collects Hostname ports from
    other repo workspaces in the same ccmux window (excluding own hostname
    ports, already-bridged ports, and other windows) and maps each into the
    consumer sandbox via `SrtSpec.LoopbackPortMaps` (`localPort -> hostPort`)
    backed by a daemon-managed `devhost.Forwarder` (a host port the kernel
    chose, `127.0.0.1:0`, the first time). On
    each connection, the forwarder resolves the sibling's current
    `devhost.Target` dynamically — forwarding either to host
    `127.0.0.1:<port>` (when unsandboxed) or to the sibling's `dev-mux.sock`
    (when sandboxed) — so multi-repo stacks work across sibling restarts and
    sandbox mode changes without restarting consumers. Builders and helpers
    in a Strict repo stay isolated from sibling Hostname ports (bridging only
    `7900` and `7901`).
  - **The forwarder's host ports outlive the daemon (task #395):** a running
    sandbox's bridge names the host port it was started with, and a daemon
    that chose again at every start left each such bridge pointing at nothing
    after a deploy. A person can press Restart on a co-worker; nobody does on
    a builder. The choices (`(workspace, port) -> host port`) are kept in the
    daemon's settings (`sandbox_sibling_forwards`,
    `cmd/ccmuxd/siblingforwards.go`) and opened again on the same ports at
    daemon start, before any spec is built (`Forwarder.Restore`), so `Lookup`
    gives the old port and no session reads stale. Only `Prune` forgets a
    choice (its hostname is gone), never a shutdown or a broken listener. A
    saved port another program took meanwhile is logged and left closed:
    the sessions that used it read stale, and the next start chooses a new
    one.
  - **A walled builder's own test servers answer on this host (task #395,
    `devhost.Relay`, `cmd/ccmuxd/taskrelay.go`):** each part of a task has
    ports of its own (`taskq.PartRoutes`, block 22000 + part*10), and its
    hostnames (`<name>-t<id>.<domain>`) route to `127.0.0.1:<port>`. A walled
    builder's server listens in its sandbox's own network, so nothing on the
    host was behind that address. For every open part whose builder runs
    walled (its sandbox spec file exists, `runner.Supervisor.DevMux`), the
    daemon listens on `127.0.0.1:<port>` and carries each connection through
    that session's `dev-mux.sock` to the same port inside. The task's
    hostnames then work with no change to devhost, and a teammate needs only
    the port in its own `AllowedLoopbackPorts`.
    - Reconciled from the pass that publishes the routes
      (`taskq.Runner.publishRoutes` -> `Host.SetTaskServers`, every 15 s), so
      the listeners come back after a daemon restart and go when the part
      closes. A pass that cannot read its inputs (a repo's hostnames, or
      whether a session is walled) changes nothing.
    - A builder that runs open gets no listener: its own server needs the
      port. Loopback only, never every interface.
    - A port another program holds is logged once and tried again at every
      pass.
    - A builder's own ports (its part's whole block, `taskq.PartPorts`) are
      never in its own `AllowedLoopbackPorts`: `srtwrap`'s `socat` would take
      the port inside so its server could not bind, and what the `socat`
      reaches on the host is the relay back into the same sandbox.
  - **A repo's dev server runs behind its repo's walls (task #402,
    `cmd/ccmuxd/devsandbox.go`, [dev-server.md](dev-server.md)):** it is its
    own unit, walled as a session of the repo that is nobody's (the repo's
    mode, no GitHub push, no ssh, no Claude login, no chrome-pool), through a pane-style spec
    (`<state>/pane-sandbox/dev-<hash>.sandbox.json`). Its `dev-mux.sock`
    comes first in the repo's dev-mux list, and a `devhost.Relay` of its own
    makes each mapped port that answers inside answer on `127.0.0.1:<port>`
    here. The repo's own ports are never in its own `AllowedLoopbackPorts`.
    A walled session of the same repo reaches it on loopback only when the
    port is in the repo's Allowed ports; nothing adds it by itself. A
    hostname is never routed through a sandbox that carries its port out to
    the host (`manager.socketsFor`).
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
    Builders and helpers never bridge direct unauthenticated `chrome-pool`,
    in any mode.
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
    - `POST /v1/sessions/{id}/sandbox-allow` accepts one target:
      - `{"host":"example.com:8443"}` or `{"domain":"example.com"}` with
        optional `"persist":true`: validates the target, forwards it live over
        `<id>.srt-ctl.sock` (3s timeout), and when `persist` is true also
        appends it to the session's repo `RepoPolicy.AllowedHosts` (rejecting
        `persist` with 400 on role agents, task builders/helpers in any mode, or
        sessions without a workspace). A builder or helper is still given
        another machine live, and never a target on this machine
        (`refuseMemberAllow`, `walls.IsThisHost`): a host rule opens through
        `srt`'s proxy what its bridged ports leave out on purpose.
      - `{"port":5432,"persist":true}`: validates port `1..65535`, appends it
        to the repo's `RepoPolicy.AllowedPorts`, and returns
        `{"ok":true,"allowed":"127.0.0.1:5432","port":5432,"persisted":true,"restartRequired":true}`.
      - `{"folder":"/opt/cache"}`: validates the absolute path against
        `RepoPolicy.Validate()` (rejecting `/`, `~/.ssh`, `~/.config/ccmuxd`,
        `~/.config/ccmux`, `~/go`, `~/.claude`, `~/.claude.json`, `~/.aws`, and
        `/tmp`), appends it to the repo's `RepoPolicy.ExtraWrite`, and returns
        `{"ok":true,"allowed":"/opt/cache","persisted":true,"restartRequired":true}`.
      Returns 400 on invalid input, 404 on unknown session, 409 if not running
      behind `srt` (for live host/domain calls), 502 on socket error.
    - Both routes stay behind `api/localgate.go` (human-only API token; never
      open to a pane token alone).
  - **In-chat violation cards and Recent blocks (`threadsandbox.js`, `threadsandboxctl.js`, task #379):**
    - When viewing an active sandboxed session (`sandboxMode` is `standard`,
      `strict` or `builder`), the thread page polls `GET /v1/sessions/{id}/sandbox-violations`
      and merges proxy/network blocks with file-write blocks detected from
      recent tool-result errors (`Read-only file system` / `EROFS` / `EACCES`
      on paths outside the repo/worktree, ignoring noise like `~/.claude.json`),
      deduped per `(blockType, target)` and excluding locally ignored items.
    - Renders a compact `Blocked by sandbox` card in the chat stream with
      1-click actions: `[Allow once]` / `[Allow for this repo]` for network
      hosts, `[Allow for this repo & restart]` for loopback ports, and
      `[Allow folder for this repo & restart]` / `[Turn sandbox off for this
      repo]` for file write blocks, plus `[Ignore]`. Builders and helpers
      only show `[Allow once]` and `[Ignore]`, in every mode, so repo Standard
      settings are never widened by accident.
    - The repo `Sandbox…` dialog includes a `Recent blocks` section showing
      recent violations across the repo's active sandboxed sessions with the
      same unblock actions.
  - **Folders behind a link (`SrtSpec.OpenDaemonDirs`):** `srt` silently drops
    an `allowWrite` path that goes through a link, since whoever can write the
    link could point it anywhere. On verkstan `~/.local` is a link, so until
    2026-12-29 every walled session lost its own state folder and the shared
    caches. The daemon's own folders (`.own`, `.media`, the socket folder,
    `walled-caches`) are now opened by their real path, and the self-check
    refuses the start (`checkWriteDirs`) when one is not writable. Do not
    resolve links for a folder in a repo or one a person named: a session
    could swap a link there and widen its next start. Such a folder must be
    given by its real path.
  - **The person's Claude login on the Artifact addresses
    (`srtwrap/claude.mjs`, `SrtSpec.ClaudeLoginFile`):** a Standard session's
    Claude holds only the LLM proxy's placeholder login and cannot read
    `~/.claude/.credentials.json`. `srtwrap`, on the host side, swaps the
    placeholder for the login on `https://api.anthropic.com`'s
    `/api/claude_code/policy_limits`, `/api/claude_code/settings` and
    `/api/frame/*`, and nowhere else. It reads the file at each request, since
    open sessions renew the login every few hours; with an expired one the
    request goes out as it was and Artifacts say why they are off. Every
    program in the sandbox can use those addresses as the person, so it can
    read and change their artifacts: do not add an address without weighing
    that. Strict sessions, builders and helpers get none of it.
  - **Placeholders in the worktree:** where a protected name (`.bashrc`,
    `.mcp.json`, `.vscode` and others) does not exist at the top of the
    worktree, `srt` leaves an empty read-only file there until the session
    ends. The merge's check for uncommitted work leaves those out
    (`taskq/mergegit.go` `sandboxPlaceholder`), and only those: untracked,
    empty, not writable, and one of srt's names.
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
- **Per-repo sandbox policy and Standard vs Strict modes (task #378):**
  When global Sandbox is on (`Settings > Sandbox`), each repo's interactive
  sessions and co-workers (`sess.Role == ""`, non-agent) follow its saved
  `walls.RepoPolicy` in SQLite (`repo_sandbox` table, keyed by main repo path
  via `todos.Keys`):
  - **Schema (`walls.RepoPolicy`):** `{mode: "standard"|"strict"|"off",
    extraWrite: [...], allowedPorts: [...], allowedHosts: [...], denyRepoEnv:
    bool, sshOptIn: ""|"agent"|"readonly"}`. Defaults to `mode: "standard"`
    with empty lists, `denyRepoEnv: false`, and `sshOptIn: ""` (all of `~/.ssh`
    denied). Validation (`walls.ErrBadSettings`) rejects invalid modes,
    invalid `sshOptIn` values, out-of-range ports (`1..65535`), invalid host
    tokens, non-absolute paths, and protected paths (`/`, `$HOME`, `~/.ssh`,
    `~/.config`, `~/.config/ccmux`, `~/.config/ccmuxd`, `~/go`, `~/.claude`,
    `~/.claude.json`, `~/.aws`, `/tmp`). Unreadable policy rows fail closed
    while global Sandbox is on; defaults are never guessed on DB error.
  - **Per-repo remote-SSH opt-in (task #383):** For repos that run commands on
    remote boxes, `RepoPolicy.SSHOptIn` (configured in the repo `Sandbox…`
    dialog) applies to **Standard-mode** repo sessions and co-workers only
    (`sess.Role == ""`, `mode == "standard"`). Task builders and thread
    helpers (in any mode) and Strict-mode repo sessions always ignore `sshOptIn` and deny
    all of `~/.ssh`; `~/.ssh` is also sealed in `denyWrite` and is never
    writable.
    - `""` (default): all of `~/.ssh` and host SSH agent sockets stay in
      `denyRead` and `checkHiddenPaths`.
    - `"agent"` (recommended): forwards a valid host `SSH_AUTH_SOCK` Unix
      socket via `allowUnixSockets` (unmasking it from `denyRead`), exposes
      read-only `~/.ssh/config` and `~/.ssh/known_hosts`, and denies every
      other entry in `~/.ssh` plus standard private key names
      (`walls.SrtSSHAgentDenyRead`), verifying private keys stay hidden in
      `checkHiddenPaths`.
    - `"readonly"` (explicit fallback): removes `~/.ssh` from `denyRead` and
      `checkHiddenPaths` (remaining read-only under `bwrap`, never writable)
      with a clear warning in the `Sandbox…` dialog.
  - **Standard (default for repo sessions & co-workers):** Repo folder, `.git`
    (with `.git/hooks` and `.git/config` sealed read-only in `denyWrite`),
    `<repo>/.ccmux/docs`, the window's `shared/<repo>` folder, repo
    `extraWrite`, global `extraWrite`, `/tmp`, walled caches, and harness state
    dirs are writable. Host secrets (`SrtStrictDenyRead`: `~/.ssh`, `private/`,
    `config/`, `~/.claude/.credentials.json`, `~/.config/gh`, host sockets)
    stay denied.
    Loopback bridges include `ccmuxd` (`7900`), `ccmux-llm-proxy` (`7901`),
    `chrome-pool`'s local port (when configured), and repo `allowedPorts`. Repo
    `allowedHosts` are seeded into `srtwrap`'s startup allowlist
    (`srtwrap/config.mjs`). Repo `.env` / `.env.*` stay readable by default,
    and are added to `denyRead` when `denyRepoEnv` is true.
  - **Masked GitHub push & `gh` for Standard sessions (task #381):**
    Standard-mode repo sessions and co-workers (`sess.Role == ""`, `mode ==
    "standard"`) set `SrtSpec.GitHubPush = true` while keeping `~/.config/gh`
    strictly in `denyRead` and never writing raw tokens to the spec file, logs,
    or child environment. On the host before entering `bwrap`, `srtwrap/wrap.mjs`
    reads the GitHub token into memory (`GITHUB_TOKEN` / `GH_TOKEN` / `gh auth
    token`), configures `srt` `network.tlsTerminate` (excluding `127.0.0.1` and
    `localhost` so loopback `socat` bridges pass through untouched) and
    `credentials.envVars` (`GITHUB_TOKEN` masked with `injectHosts:
    ["github.com", "api.github.com", "gist.github.com", "uploads.github.com"]`;
    `GH_TOKEN` denied), strips the raw token from `process.env` and `bwrap`'s
    env immediately after `wrapWithSandboxArgv`, exports `GIT_ASKPASS` pointing
    at the bundled `git-askpass.sh` (`GIT_TERMINAL_PROMPT=0`), and attaches
    `github.mjs`'s `filterRequest` callback to rewrite `Authorization: Basic`
    containing the masked sentinel on verified HTTPS connections to
    `github.com` / `gist.github.com` (since `git` base64-encodes Basic auth,
    whereas `srt`'s built-in header substitution handles `gh`'s verbatim
    `Authorization: token`/`Bearer` headers directly). `srt`'s ephemeral CA
    bundle automatically populates `GIT_SSL_CAINFO`, `SSL_CERT_FILE`, and
    `NODE_EXTRA_CA_CERTS`. If no host token is available, `wrap.mjs` degrades
    gracefully without `tlsTerminate`. Task builders and thread helpers (in
    any mode) and Strict-mode repo sessions NEVER set `GitHubPush`, keep `~/.config/gh`
    in `denyRead`, and explicitly deny `GITHUB_TOKEN` / `GH_TOKEN`.
  - **Tmux-hosted harnesses (`OpenCode`, `Codex`, etc., task #381):**
    `walls.SrtOpenCodeWrite` / `SrtOpenCodeEnv` (`XDG_DATA_HOME`,
    `XDG_STATE_HOME`, `XDG_CACHE_HOME` under `ownDir`) and
    `walls.SrtCodexWrite` / `SrtCodexEnv` (`CODEX_HOME` under `ownDir`) keep
    per-pane harness state isolated while sealing `~/.config/opencode` and
    `~/.codex`. When global Sandbox is on and a repo's policy is not `off`,
    `manager.Manager` (`PaneSandbox` wired to `cmd/ccmuxd/panesandbox.go`)
    writes a `0600` per-pane spec under `<state>/pane-sandbox/<paneID>.sandbox.json`
    (with control socket under `<runtime>/p/<paneID>.srt-ctl.sock` and
    violations under `<state>/pane-sandbox/<paneID>.violations.jsonl`), wraps
    the delivered harness command through `srtwrap` (`SpawnHarnessPane`,
    `StartHarnessInPane`, `ReviveWorkspace`, `CreateWorkspace`) while keeping
    `StartupCommand` unwrapped in SQLite, fails closed if the host is not
    `srt`-ready or settings/policy are unreadable, and removes the spec,
    control socket, and violations files (`CleanupPaneSandbox`) when the pane
    closes or goes cold (also removing `ownDir` on permanent workspace/pane
    deletions and failed initial starts). Walled runner sessions (`srtDenyRead`),
    panes (`paneDenyRead`), and jobs (`jobWalls`) pre-create (`0700`) and hide
    `<state>/pane-sandbox`, `<runtime>/p`, `<state>/sessions`, and `<runtime>/s`
    before starting so `denyRead` and `InaccessiblePaths` always have mount
    targets across reboots. Role agents and plain shell panes stay unwrapped.
  - **Git metadata folders under Standard mode (`walls.GitOf`,
    `walls.SrtRepoStandardDenyWrite`, `taskq/git.go`):** `GitOf` rejects
    symlinked `.git`, validates `gitdir:`/`commondir` targets are real git
    directories (`HEAD`/`objects`), and rejects redirecting `.git/commondir` on
    main repos. Standard mode and `Plan.RepoWalls` pre-create `.git/hooks`,
    `.git/modules`, and (on main repos) `.git/worktrees` via `os.OpenRoot` +
    `Mkdir` plus `.git/commondir` (`"."`), and seal `<repo>/.git` whenever it is
    a `gitdir:` file (including submodules and `--separate-git-dir` repos).
    `ExecGit.AddWorktree` also unlinks any 0-byte regular placeholder file at
    `<repo>/.git/worktrees` when `<repo>/.git` is a real directory.
  - **OpenCode ACP co-workers under `srt` (tasks #384–#385, #407):** OpenCode
    runner sessions (`sdk == "opencode"`) use the same `walls.SrtOpenCodeWrite`
    and `SrtOpenCodeEnv` redirection (`XDG_DATA_HOME`, `XDG_STATE_HOME`, and
    `XDG_CACHE_HOME` under the session's `ownDir`) while keeping host
    `~/.config/opencode` and host `auth.json` sealed. Built-in `opencode/*`
    free models (such as `opencode/deepseek-v4.1-flash-free`) work inside `srt`
    without host `auth.json`. Keyed custom accounts configured in Settings ->
    Accounts (`openai`, `anthropic`, or `claude` kind) can be pinned per
    session via `llmAccount`: `runner/spec.go` passes only the loopback
    `ccmux-llm-proxy` URL (`CCMUX_OPENCODE_PROXY_URL`, bridged port-for-port
    into `srt` via `srtLoopbackPorts`), and `agyagent.mjs` configures a
    `"ccmux"` provider in `OPENCODE_CONFIG_CONTENT` with placeholder key
    `ccmux-proxy` so upstream API keys never enter the sandbox.
  - **Codex ACP co-workers under `srt` (tasks #393, #407):** Codex runner sessions
    (`sdk == "codex"`) use `walls.SrtCodexWrite` and `walls.SrtCodexEnv`
    (`CODEX_HOME=<ownDir>/codex`) plus `CODEX_ACP_EXTERNAL_SANDBOX=true`,
    seeding `auth.json`, `config.toml`, and `models_cache.json` (`0600`) from
    host `~/.codex` into `<ownDir>/codex` when missing or stale while keeping
    host `~/.codex` sealed in `denyWrite`. When pinned to a keyed `openai`
    account via `llmAccount`, host `auth.json` is not seeded (and any stale
    copy in `<ownDir>/codex` is removed); `agyagent.mjs` points
    `MODEL_PROVIDER=ccmux` and `CODEX_CONFIG` at the bridged `ccmux-llm-proxy`
    URL with `CODEX_API_KEY=ccmux-proxy` so upstream keys stay on the host.
  - **Builder (task #395): what a task builder or a thread helper
    (`sess.Role != ""`) runs as in a repo that is `standard`**
    (`walls.RepoModeBuilder`, `memberMode`). It is only ever an effective
    mode: a session's `sandboxMode` reads `builder`, and
    `RepoPolicy.Validate` refuses it as a repo's saved mode. Before it these
    sessions ran Strict and reached no local database, no dev server of
    another repo and no server of another builder.
    - **Files and secrets exactly as Strict:** its own worktree only (the
      Strict branch of `srtSessionPaths`); never the repo folder, the
      window's shared folder or the repo's `extraWrite`. No `GitHubPush`, no
      `sshOptIn`, `~/.ssh` and `~/.config/gh` hidden. `denyRepoEnv` is
      honoured here (a Strict member reads nothing of the repo's policy).
    - **Network as the repo's Standard sessions:** `7900`, `7901`, authorized
      tunnels, the repo's `allowedPorts` and `allowedHosts`, same-window
      sibling Hostname ports, and the test servers of the other parts of its
      task (the relay above). The team is read from the registry at every
      spec build (`taskTeam`, `cmd/ccmuxd/sandboxteam.go`: session -> thread
      -> task -> parts, its own part found by repo, since the queue writes a
      part's pane and worktree only after the session's first start). A
      registry that cannot be read fails the start. A helper is in no task
      and has no team.
    - **Never `chrome-pool`'s port, whoever listed it.** Any caller of
      `chrome-pool`'s `/blank/mcp` can run Node code on the host, outside
      every wall (confirmed by the chrome-pool session, 2026-12-30). A repo's
      own sessions are trusted with that; a builder nobody watches is not.
      The port is taken out wherever it could come in: the repo's
      `allowedPorts`, a tunnel, a sibling repo's Hostname (chrome-pool is a
      repo of this window), and every `allowedHosts` rule that names this
      machine with that port or with no port (`memberHosts`): `localhost`
      alone opens every port here through `srt`'s proxy (seen live in
      `TestSrtEndToEndSandbox`). Not covered: a name that resolves to this
      machine through DNS, and a port of chrome-pool's other than the one
      `-chrome-pool-url` names. Their own browser is below, "A browser inside
      the sandbox".
    - **A part added later (`add_part`) is not bridged into a builder that
      already runs:** its ports are in the spec of the sessions started after
      it. The running builders read stale (their signature holds the
      teammates' ports) and get it at their next restart.
    - **After the deploy that brought it,** builders and helpers that were
      running in Standard repos read stale (`strict` -> `builder`) until their
      next restart.
  - **Strict:** Task builders and thread helpers (`sess.Role != ""`) in a
    repo that is `strict` run Strict when global Sandbox is on. Only a repo
    that is `off` opens them (`memberMode`, user's call 2026-12-29): they
    then reach the host's secrets as its other sessions do.
    A regular repo session whose repo mode is
    `strict` keeps the repo read-only (worktrees only), bridges only `7900` and
    `7901` (no `chrome-pool` or repo extra ports/hosts/folders), and disables
    `GitHubPush`.
  - **Off:** Repo sessions, co-workers, builders and helpers run open under systemd
    caps only (`sessionSrtSpec` returns `nil, nil`). Unwalled role agents and
    Claude role agents (which use in-process `claudeserve/walls.mjs`) also skip
    `srt`.
  - **Walled non-Claude role agents (task #409, `cmd/ccmuxd/sandbox.go`
    `agentSrtSpec`):** A role agent on `antigravity`, `opencode`, or `codex`
    whose base has `Walls: true` runs behind `srt` regardless of the global
    Sandbox switch, failing closed if `srt` or bubblewrap is unavailable on the
    host. `allowWrite` is strictly the agent's own `WriteRoots` (its instance
    home and its own folder in the window's `shared/<name>`), `/tmp`, walled
    caches, and its harness's own state/cache dir; all repo folders, other
    agents' shared folders, and global `extraWrite` stay read-only. Loopback
    bridges only `LocalURL` (peers bus, hooks, `with-keys`, and mediated site
    logins) plus `LLMProxyURL` when pinned to a custom account; direct
    unauthenticated `chrome-pool` is never bridged. Its `sandboxMode` reports
    `strict` so in-chat violation cards offer `[Allow once]` and `[Ignore]`
    without per-repo persistence.
  - **Walled non-Claude nightly memory tidy-up (task #410,
    `memtidy/headless_acp.go` `HeadlessWalled`, `cmd/ccmuxd/memtidy.go`):**
    When nightly memory tidy-up runs on `antigravity` (`agy -p`), `codex`
    (`codex exec`), or `opencode` (`opencode run`), it always runs behind
    `srtwrap` regardless of the global Sandbox switch and fails closed if host
    `srt` / bubblewrap is unavailable (never falling back to unsandboxed).
    `allowWrite` is limited to the run's temp work directory (`dir`) and a
    per-run private state subdir (removed afterwards); `denyRead` masks host
    secrets (`~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.config/ccmux`, daemon API
    token, keys DB, `~/.claude`, `~/.claude.json`, `~/.claude/settings.json`,
    other memory-tidy backups/logs, sibling repos, `/ext/projects`, and `/tmp`);
    `allowPublicInternet` is `false` with only that harness's `:443` LLM API
    domains allowed and zero loopback bridges (no daemon API, no LLM proxy, no
    chrome-pool). Claude's own `memtidy.Headless` stays unchanged.
  - **API-token-only workspace routes (`api/reposandbox.go`):**
    - `GET /v1/workspaces/{id}/sandbox` -> `{policy, defaults, globalOn, hostReady}`
    - `PUT /v1/workspaces/{id}/sandbox` -> validates and saves `RepoPolicy`,
      notifies lenses, returns the updated view.
    - Both stay behind `api/localgate.go` (human-only API token; never open to
      pane tokens) and reject role agent workspaces with 400.
  - **Applied state & UI (`runner.Spec`, `GET /v1/sessions`, `threadsandbox.js`):**
    Each session spec records `SandboxMode` (`standard`, `strict`, `builder`
    or `off`) and `SandboxSig` (hash of effective global + repo inputs: only
    what the session's mode uses, so a folder a builder never gets does not
    mark it stale), exposed on `GET /v1/sessions` as `sandboxMode`,
    `sandboxStale`, and top-level `sandboxGlobalOn`. The repo right-click menu
    shows `Sandbox: <mode>` (or `unknown` if unreadable) next to Nightly memory
    and opens the repo `Sandbox…` dialog; the header shows an `Open
    (unsandboxed)` badge when global Sandbox is on and a repo session runs
    `off`, and a `Sandbox changed · Restart` bar when any running session in
    the repo is stale.
- **Jobs and unwalled role agents:** Merge and tidy-up jobs still use systemd
  drop-ins; unwalled role agents and Claude role agents (which use in-process
  file walls) run under caps only. Walled Antigravity, OpenCode, and Codex role
  agents run behind `srt` via `agentSrtSpec` (above).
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
  and its sibling `.transcript.json` cache follow the session when it becomes
  walled or open (`moveState`), and Antigravity sessions prune opposite-side
  `.agy-loadout` directories on every start (`pruneOppositeAgyLoadout`).
- **Claude Code's legacy inner shell sandbox (`shellBox`)**
  (`claudeserve/shellbox.mjs`, `--shell-box-write`) has been removed from
  **Settings > Sandbox** (the UI always sends `shellBox: false` for API
  compatibility) because `srt` wraps the entire session and inner nested
  bubblewrap is no longer needed.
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

## A browser inside the sandbox (task #396)

A builder or a helper at the middle level (`builder`) checks its work in a
browser that runs inside its own sandbox: `@playwright/mcp` on stdio with
Playwright's headless shell, as the session's MCP server `ccmux-browser`.
Strict sessions get none. A repo's own Standard sessions keep `chrome-pool`.

- **Why not `chrome-pool`:** whoever reaches its `/blank/mcp` can run Node code
  on the host, outside every wall. In here the same tool
  (`browser_run_code_unsafe`) runs behind the session's own walls.
- **Chrome's own sandbox is off** (`--no-sandbox`): it cannot start inside
  bubblewrap ("No usable sandbox"). A page that breaks out of Chrome is where
  the builder already is, and no further.
- **One decision per start** (`runner/browser.go` `addBrowser`), made from the
  spec's applied mode and what is installed at that moment. It gives the
  `--browser` flag, the paragraph in the brief (`taskq.BrowserBrief`) and
  ` browser=<version>` in the runs mark, so the three cannot disagree. A
  builder's brief file is written once, so the paragraph is added at each start
  and is not in that file.
- **Not installed, or the install failed:** the session starts without it and
  its brief says so. When the browser is there the runs mark differs, and the
  session is restarted at its next quiet moment like after any update.
  While a new build's version is still being fetched, a session keeps the one
  it runs from: a restart then would only take it away.
- **Install** (`agent/browser.go`, `cmd/ccmuxd/browserinstall.go`): in the
  background, about 300 MB on disk, in
  `<agents>/.ccmux/browser/<version>-<hash of the pin>/`, package and browser
  both. `npm ci --ignore-scripts` from the lock, then the package's own
  `install-browser chromium-headless-shell`. Playwright fetches the browser over
  https from its own CDN; the lock does not cover that file. At daemon start
  when the sandbox is on, when it is switched on, and when a session asks; a
  failed one is tried again after 30 minutes. A scratch daemon fetches nothing
  until a session asks. Other versions are deleted at daemon start and after an
  install, but for those a session's spec still names; with a spec that cannot
  be read, none are.
  `~/.cache/ms-playwright` is not used: other tools prune it.
- **The proxy:** Chrome ignores the login in `HTTP_PROXY`, so the launcher
  (`srtwrap/browser.mjs`) reads the variable and gives Playwright the address
  and login as options **inside its own process**. The password is on no command
  line of the launcher or of Chrome and in no log. (srt itself puts it on
  `bwrap`'s and `socat`'s command lines.) `localhost`, `127.0.0.1`, `[::1]` and
  `*.localhost` go direct: that is the sandbox's own loopback, where only its
  own servers and the bridged ports are.
- **Codex** starts MCP servers with a bare environment, so its runner leaves the
  address in `<own folder>/browser/proxy` (0600, removed when the runner ends)
  and the launcher reads it there. Claude, Antigravity and OpenCode pass the
  environment on (seen 2026-12-30).
- **What a refusal looks like:** a LAN or tailnet address over plain http gives a
  page with status 403, "Connection blocked by network allowlist": srt's proxy
  answered. A loopback port that is not bridged gives "connection refused".
- **`file://`:** `browser_navigate` refuses it. `page.goto` in
  `browser_run_code_unsafe` opens it, for the files the session can read anyway;
  what `denyRead` hides stays hidden.
- **Its files** (profile, HOME, screenshots, snapshots) are in
  `<state>/<id>.own/browser`. A screenshot given a file name lands in the
  worktree instead, and a stray file stops the merge: the brief says so.
- **Raising the version:** change it in `agent/browser/package.json`, run
  `npm install --package-lock-only --ignore-scripts` there, and run the live
  test below. The launcher uses two files inside `playwright-core`
  (`lib/coreBundle`, `lib/utilsBundle`), as the package's own `cli.js` does: a
  version that moves them fails that test.
- **Live test:** `TestSrtEndToEndSandbox` covers it when
  `CCMUX_BROWSER_INSTALL` names an installed folder (one of
  `~/.ccmux/agents/.ccmux/browser/`), beside `CCMUX_SRT_NODE_MODULES`. `TMPDIR`
  and `GOTMPDIR` must be outside `/tmp`. Without the variable the test says the
  browser was not tested.
