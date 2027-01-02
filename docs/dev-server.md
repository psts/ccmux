# One dev server per repo (Linux)

Since task #402 a repo's dev server is not a tmux pane and not a background
command of a session. It is one systemd user unit, `ccmux-dev@<repo id>`,
which is this binary as `ccmuxd dev-exec <spec>` (`daemon/internal/devserver`,
wired in `cmd/ccmuxd/devservers.go`). There is one server and one way to run
it: the person's page and the repo's sessions call the same actions.

- **Why a unit:** a server a session starts in the background dies when the
  session restarts (every night), and one the person starts beside it is a
  second server on the same port. The unit outlives a daemon deploy and every
  session. `KillMode=control-group` stops everything the command started.
- **What runs:** the repo's saved command (`ws.devCommand`, set in the repo's
  Hostnames… dialog), else the one found in the repo's files
  (`portdetect.DetectCommand`), in priority order:
  1. `.ccmux/dev-command` (repo-owned one-line command file; read safely
     inside the repo root with no symlink following, capped at 4 KiB, ignoring
     blank lines and `#` comments, rejecting control characters);
  2. root `package.json` `dev` script (or CRA `start` script);
  3. root `Makefile` / `makefile` / `GNUmakefile` `dev:` target (`make dev`),
     or root `justfile` / `Justfile` `dev:` recipe (`just dev`);
  4. single-app subfolder `package.json` (`cd <subf> && <cmd>`), skipped when
     two or more non-hidden, non-`node_modules` subdirectories match;
  5. root `docker-compose*.yml` / `compose.yml` (`docker compose up`);
  6. root `Procfile` `web:` entry.
  Runs in a login shell (`bash -lc`), in the repo's main folder. No request
  can name a command, a folder or an environment.
- **Person-only Start fallback when no command exists:** when a person clicks
  Start (`POST /v1/workspaces/{id}/dev-server` with `{action: "start"}`) and
  no command is saved or detected (`devserver.NoCommand`), the daemon wakes
  or creates the repo's main session (deduplicated per repo with a 60s window)
  and prompts it to inspect the repo, write `.ccmux/dev-command`, and start
  the server via `dev_server`, returning HTTP `202` with
  `{asking: true, sessionId, message, devServer}`. The session door
  (`POST /v1/panes/{id}/dev-server`) never triggers this fallback and still
  returns `409 no-command`.
- **Its environment** is short on purpose (`devserver.keptEnv`): `HOME`,
  `USER`, `SHELL`, the locale, `XDG_RUNTIME_DIR`, a login `PATH`, and
  `CCMUX_PANE_ID=dev-<repo id>`. The unit is started by systemd, so nothing of
  the daemon's environment reaches it, and the API token is in no environment
  at all. What a person's profile exports comes back through the login shell.
- **Files:** `~/.local/state/ccmux/dev-server/<repo id>/spec.json` (0600,
  written by rename at every start) and `log` beside it. The log never grows
  past 2 MiB: when a write would, the older half is dropped at a line's start.
  A log that cannot be written drops output and says so in the journal; it
  never fails the server.
- **States** (`devserver.Status`): `stopped`, `starting`, `running` (with its
  ports), `stopping`, `failed` (exit code, systemd's result, the log's last
  lines), `unknown`, and `external` (a session of the repo serves the port by
  hand).
  - **A unit is dead only when systemd says `inactive` or `failed`.** A
    `systemctl` that fails or gives no state is `unknown`, and every action is
    then refused: "I could not ask" is neither running nor stopped.
  - `starting` lasts until a port is seen, at most 90 seconds; after that a
    running unit reads `running` with no port.
  - **No restart loop.** The unit has no `Restart=`. A server that crashed
    reads `failed` until somebody starts it.
  - A stop that runs into the unit's 15 second stop timeout is killed, which
    systemd calls failed; the stop clears that mark. A stopped server is not a
    failed one, and `dev-exec` ends a stop with status 0 for the same reason.
- **Wanted state** is a record in the daemon's settings
  (`dev_server:<repo id>`: wanted, the boot it was started in, who changed it
  last). After a reboot the daemon starts what was on: wanted, `inactive`, and
  a boot id other than the recorded one. A server that ended by itself in this
  boot is left alone, and so is a failed one. A restore that could not be done
  (systemd not answering yet) is tried again every minute and logged once.
- **Two calls at once start one server:** each repo has its own lock in the
  daemon, and a start of a running unit does nothing. Every action can be
  asked twice.
- **A restart passes every gate before it stops anything.** One that would be
  refused (no command, walls that cannot be read, a port somebody holds)
  leaves the running server running. If the stop worked and the start then
  failed, the answer says the server was stopped.
- **A server somebody started by hand.** Before a start the daemon looks at
  who holds the repo's mapped ports (its Hostnames' ports):
  - one of the repo's sessions: refused with "already running in <session>
    (port N)", the page shows that state, and Restart says it must be stopped
    there first;
  - another repo: refused, and the repo is named;
  - something ccmux did not start and cannot name (a container started by
    hand): not refused. The start then fails or works by itself.
  An open session's ports come from the listener scan. A walled session
  listens in its sandbox's own network, which the scan never sees, so each is
  asked through its `dev-mux.sock` (`cmd/ccmuxd/devports.go`). A port that
  session's sandbox carries out to the host is skipped: what answers there is
  not the session's own server. Sessions that cannot be read refuse the start,
  and so does a session's sandbox spec that is there and cannot be read. The
  sessions are asked before a start and for a full read of a server that is
  off, never by the watch's passes. When they cannot be asked, a stopped
  server's state says so, and a stop answers that it could not tell instead
  of "was not running".
- **Its ports are the repo's.** The unit carries `CCMUX_PANE_ID=dev-<repo id>`
  and the listener scan files what it holds under the repo
  (`manager.fileListenersLocked`), so hostnames route to it, a port it moved
  to is followed, and another repo that maps the same port reads it held.

## The two doors

| Who | Route | Wants |
|---|---|---|
| A person | `POST /v1/workspaces/{id}/dev-server` `{action: start\|stop\|restart}` | the API token |
| A person | `GET /v1/workspaces/{id}/dev-server`, `GET .../dev-server/log?lines=N` | the API token |
| A session | `POST /v1/panes/{id}/dev-server` `{action: start\|stop\|restart\|status\|log, by, lines}` | that pane's own token |

- **The session's door starts a process on a pane token alone.** CLAUDE.md
  forbids that for every other route; the person asked for this one (task
  #402). It is kept this narrow:
  - it acts only on the calling pane's own repo: the repo is read from the
    pane, and no field of the body names one;
  - it runs only the saved or detected command: a body that carries anything
    but `action`, `by` and `lines` is refused whole with 400, on both doors
    (`decodeOnly`);
  - a task builder (it has ports of its own), a role agent and a planner are
    refused with a sentence, and so is a caller whose session row cannot be
    read;
  - who did it is the name the daemon knows the session by, not the `by`
    the caller sends (that only fills in for a session with no name);
  - in a repo with walls the server runs behind the same walls (below).
- The tool is `dev_server` in the bus shim (`cmd/ccmux-peers/devserver.go`).
  The shim sends the action, the line count and its bus name, nothing else.
  Its calls may take 60 seconds, not the shim's usual 10: a stop waits for
  the unit, which gets 15 seconds before it is killed.
- **Sessions are told** in the bus context (`buscontext/devserver.go`,
  `Reader.DevServer`): ccmux runs this repo's dev server, use the tool, never
  start your own in the background. It is in every form `Fit` sends, the
  shortest included, and only for a session the door would take.
- **When a person starts, stops or restarts it,** the repo's own sessions
  (main session, co-workers) get a quiet notice: it wakes nobody and costs no
  turn. When a session does, the record says who and when, and the page shows
  it.

## Behind the repo's walls

The detected command runs files a session can edit (`package.json`'s
scripts). So where the repo's own sessions run behind walls, the server runs
behind the same ones (`cmd/ccmuxd/devsandbox.go`):

- Its sandbox is built by the functions that build a session's
  (`resolveSessionPolicy`, `buildPaneSrtSpec`), for a session of the repo that
  is nobody's: no role, no kind, the repo's own mode (Standard or Strict). The
  command runs through `srtwrap`, as a walled pane's does.
- **Never wider than a session's, and narrower where a server has no use for
  what a session has:** no GitHub push, no ssh whatever the repo's `sshOptIn`
  says, no Claude login, and no bridge to chrome-pool's port (whoever reaches
  that can run code on the host, outside every wall).
- **Open only where its repo's sessions are open:** global Sandbox off, or the
  repo's mode Off. Settings or a repo policy that cannot be read refuse the
  start, and so does a host that cannot wall. "Open" is never guessed.
- **It follows the repo's policy as it is now, not the caller's own walls.**
  A session that still runs walled in a repo a person has since switched to
  Off starts the server open. That is the person's switch taking effect; the
  session's own next start is open too.
- **"Could not tell" never reads as "runs open".** A state systemd did not
  answer for leaves the relay and the routes as they are (`devHost.Changed`),
  and a running unit whose spec cannot be read (garbled, or of another
  format after a deploy) is listed as it runs with its walls marked
  `unknown`: its ports are looked for both ways, its routes are still tried
  through its sandbox first, the page
  says "sandbox unknown", and the daemon's log says why once.
- **The walls are a state, not a check at the start.** The boot's restore and
  a restart go through the same gate. A server that runs open in a repo whose
  sandbox is then switched on is stopped by the watch (walls that cannot be
  read stop nothing). A changed sandbox otherwise reads `stale` on the running
  server: Restart applies it.
- **Reaching it.** A walled server listens in its sandbox's own network.
  - Its `dev-mux.sock` (`<runtime>/p/dev-<hash>.d/dev-mux.sock`) comes first
    in the repo's dev-mux list (`manager.WorkspaceDevMux`), so its hostnames
    and the sibling repos' bridges lead to it.
  - For every mapped port that answers inside, the daemon listens on
    `127.0.0.1:<port>` and carries connections in (`devhost.Relay`), so the
    port answers on this host as an open server's does. A port that does not
    answer inside gets no listener: one would take every connection and read
    as a server that is up.
  - **A relayed port has one owner** (`devHost.relayed`). The listener scan
    sees neither a walled server nor the relay, so a second repo that maps
    the same port is refused by name from the relay's own record
    (`heldPort`), and the port stays with the server that holds it for as
    long as that one answers.
  - The repo's own ports are never in the server's own
    `AllowedLoopbackPorts`: the bridge would take the port inside and the
    server could not bind it.
  - **A walled session of the same repo reaches it on `127.0.0.1:<port>` only
    when the port is in the repo's Allowed ports** (the repo's Sandbox…
    dialog; the session needs a restart). Nothing adds it by itself: a session
    whose sandbox bridges a port can no longer bind it, which would break a
    server a session still runs by hand on another name. The tool's answer
    says this to a session. The hostname works either way.
  - A hostname is never routed through a sandbox that carries its port out to
    the host (`manager.socketsFor`, `DevMuxBridges`): behind that socket the
    port answers whoever serves it.
- Its sandbox files live with the pane sandboxes'
  (`<state>/pane-sandbox/dev-<hash>.*`), which every walled unit is kept out
  of.

## The page

- The repo's Dashboard has one compact line (`threaddevserverctl.js`, rules in
  `threaddevserver.js`): state dot, command, the port or the hostname that
  leads to it, who changed it last, Start / Stop / Restart, and Log (the end
  of the output, read again every two seconds while it is open).
- The repo's right-click menu has "Start dev server", or "Stop dev server"
  while one is on.
- No command: the line says so, offers Start (which asks the repo's main
  session to detect the command, write `.ccmux/dev-command`, and start the
  server, showing a non-error status line with a link to the main session),
  and "Set a command…" opens the Hostnames… dialog, where the command is
  edited. A save sends the command only when it was changed there: left out
  means unchanged.
- **Live updates come over the events feed.** The daemon's watch
  (`devserver.Watch`, every 3 seconds) asks systemd only about the repos that
  have something to show (on, starting, failed, unknown) and every repo once a
  minute. A change is stamped on the workspace (`ws.devServer`, a short form)
  and sent as `workspace-status`; the page then reads the lists and, when the
  stamp moved, the repo's state. Nothing on the page polls a unit. A server a
  session runs by hand reads `stopped` in the short form: only the full read
  looks into the sessions.
- A state that could not be read is drawn as that, never as Stopped, and is
  asked for again every five seconds while the line is on screen.

## Removing a repo

`DELETE /v1/workspaces/{id}` stops the unit first and a server that will not
stop keeps its repo, and its files: a unit that may still run can then still
be read and stopped. Then its spec, log, record and sandbox files go
(`devserver.Forget`). Archiving a workspace's tmux session does the same.

## A scratch daemon

A daemon under `CCMUXD_ROOT` runs **no dev servers unless it is given
`-dev-unit-prefix <its own name>`**, like `-job-unit-prefix`: the default
prefix is the live daemon's, and a second daemon using it would stop and start
the person's servers. The template's first line names the folder its servers
live in, and a daemon that finds another folder there leaves it alone.
Afterwards: `systemctl --user stop '<prefix>@*.service'`, delete
`~/.config/systemd/user/<prefix>@.service`, and `systemctl --user
daemon-reload`.

## Watch one

`systemctl --user status 'ccmux-dev@<repo id>'`, `systemctl --user list-units
'ccmux-dev@*'`, and the log file above. `journalctl --user -u
'ccmux-dev@<repo id>'` holds only what `dev-exec` itself said (a spec it could
not read, a log it could not write).

## What replaced what

The pane version is gone: `manager.StartDevServer`, `StopDevServer`,
`restartDevServer` and the pane's `DevServer` flag. The `panes.is_dev` column
stays in the table, so an old database opens as it is; nothing reads or writes
it. "Start Dev Server" and "Stop Dev Server" of the old terminal page went with it.
