# The API asks callers on this machine for a token

Since task #183 every `/v1` route wants the daemon's API token from a
caller on this machine (`api/localgate.go`). A walled session shares the
host's network, so without it `PUT /v1/sandbox` switched the walls off and
`POST /v1/sessions` started a session outside them.

- **The token is new at every daemon start**, in
  `<runtime>/private/api-token` (0600, in a 0700 folder the walls hide;
  `cmd/ccmuxd/apitoken.go`). It is never in an environment, a spec or the
  log.
- **Never print the token in a session.** Read it where it is used:
  `curl -H "Authorization: Bearer $(ccmuxd api-token)" ...`. What a session
  prints is saved in its transcript under `~/.claude/projects`, and a walled
  session reads all of home. A token that was printed is good until the
  daemon restarts.
- **"This machine" is loopback and every address of the host's own
  interfaces**, whatever listener the call came in on. This host is on the
  tailnet as the person, so a walled session calling the daemon's tailnet
  name would otherwise be vouched for by WhoIs. A caller from another
  machine is not asked: nothing changes for the lenses over the tailnet.
- **Refusing is the rule, the open routes are the list** (`localOpen`,
  `paneOpen`, `paneOwn`). Open: `/v1/health`, `/v1/whoami`, the clipboard
  pipe (its own token), the bus routes the shim calls (each checks the
  caller's pane token; the bus socket only in its peer mode, since
  `mode=listen` streams a group to whoever asks), and under
  `/v1/panes/{id}/` the tools a session calls for itself, for which the
  gate checks **that pane's own token** (they took any local caller that
  named a pane before). Three pane routes take no token at all, because
  what calls them sends none: `agent-signal` and `bus-context` (the
  opencode plugin) and `driver` (the co-author git hook). A new route is
  gated until it is put on a list. Never put a route there that starts,
  prompts or configures anything on a pane token alone, and read a handler
  for a mode that checks nothing before opening its path.
- **One route starts something on a pane token alone:**
  `POST /v1/panes/{id}/dev-server`, the repo's dev server
  ([dev-server.md](dev-server.md)). The person asked for it (task #402), and
  it is the only one. What keeps it narrow:
  - the repo is the calling pane's own, read from the pane; the body cannot
    name another;
  - the command is the one saved for the repo or found in its files; a body
    that carries anything but `action`, `by` and `lines` is refused with 400;
  - a task builder, a role agent and a planner are refused, and so is a
    caller whose session cannot be read;
  - where the repo's sessions run behind walls, the server runs behind the
    same walls, and a repo whose sandbox settings cannot be read starts
    nothing.
  Do not widen it and do not add a second such route.
- **Only a plain path is ever open**: the mux matches escaped pieces, so
  `/v1/windows/w/agents/..%2F..%2F..%2Fhealth` is the agent route though it
  cleans to `/v1/health`.
- **A browser on this machine** opens the link `ccmuxd lens-url` prints
  (`http://ccmux.localhost:<port>/?key=...`). The key is not the token: the
  command asks the daemon for it (`POST /v1/lens-key`), and it works once,
  within two minutes, so a link a session printed is worth nothing in its
  transcript. The gate turns it into an HttpOnly cookie that holds the
  token and redirects; the lenses' requests and websockets need no
  change. The name `ccmux.localhost` is on purpose: a cookie belongs to a
  host name whatever the port, so one set for `127.0.0.1` would be sent to
  every dev server on this machine. That narrows it and does not close it: a
  page that sends the browser to `ccmux.localhost:<its own port>` still gets
  the cookie. A page opened here without the key gets a page that says so.
  After a daemon restart a new link is needed.
- `GET /v1/health` carries `localGate`: false means the API is open to every
  local process. A daemon that cannot make the token does not start.
- **Cross-origin requests and WebSocket upgrades are gated** (`api/localgate.go`,
  `crossOrigin` and `checkWSOrigin`):
  - Every unsafe HTTP request (`POST`, `PUT`, `PATCH`, `DELETE`) passes through
    Go's `http.NewCrossOriginProtection()`, rejecting cross-origin browser
    requests (`Sec-Fetch-Site` other than `same-origin`/`none`, or a
    cross-origin `Origin` header) with `403` (`code: "cross-origin"`). Safe
    methods (`GET`, `HEAD`, `OPTIONS`), same-origin browser requests (the web
    lens on the daemon's tailnet name, `ccmux.localhost:<port>`, or dev lens
    alias), and non-browser clients sending neither header (`curl`,
    `ccmux-peers`, federated daemons) pass.
  - WebSocket upgrades (`upgrader.CheckOrigin`) allow requests with no `Origin`
    header (non-browser clients) and browser requests whose `Origin` matches
    the request's scheme, host, and effective port (or, on a member host, the
    discovered federation hub's origin for direct attach sockets). Any other
    `Origin` is rejected with `403`.
- The LLM proxy (`/llm/pane/...`, its own port) is not gated: sessions need
  it, and it starts and configures nothing.
