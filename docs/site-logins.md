# Saved site logins

Since task #358 ccmux keeps site logins sessions may use: one login is one
site, kept signed in by chrome-pool in a browser profile of its own (a
"login door"). Levels as for keys: a repo, a window, everywhere, **the
closest of a name wins**. A session says `login use NAME` (the peers shim's
`login` tool) and gets that browser's tools as `mcp__login-<name>__browser_*`,
in a tab of its own. It never holds the site's password or chrome-pool's
key. Rules: `internal/logins`; rows: `store/logins.go`, `store/loginasks.go`;
routes: `api/logins*.go`, `api/loginasks.go`; the tool: `cmd/ccmux-peers/login.go`;
runner: `claudeserve/logins.mjs`; card: `web/threadloginasks*.js`.

- **The Logins page** (tasks #359, #360) is "Site logins" beside "API keys"
  in the Keys dialog (a repo's and a group's "Keys…") and in Settings > Keys:
  rules `web/threadlogins.js`, drawing `threadloginsctl.js` and
  `threadloginsform.js`, the switch `pages()` in `threadkeysctl.js`. Only
  the page on show is open, so a redraw of one never draws over the other;
  logins are read when their page is picked. Only **Name** and **Site
  address** are required; **User name** and **Password** are optional on the
  form (typing a password auto-saves/updates a `LOGIN_<NAME>_PASSWORD` key
  on that same level in `keys` via `store.Secret`, never in `logins` or any
  response/log/use row, `TestLogins_InlinePasswordIsInNoAnswerLogOrUseRow`;
  the key of a login marked "Ask me first" is marked too, or `with-keys`
  would hand the password out with nobody asked; login and key are written
  in one transaction, `store.LoginKey`, so a refusal changes neither;
  an expandable picker also lets a person choose an existing key of the
  login's level or wider, `logins.KeyLevels`). Manual CSS selectors sit
  under a collapsed **Advanced** section. "Log in" / "Log in again" is
  `POST /v1/logins/{id}/open` (`screen` + `said`) and shows an inline strip
  with **"I've signed in"**: `POST /v1/logins/{id}/detect` (gated) for a login
  with no selector yet, a plain `/check` for one that has it.
  `-chrome-pool-url` points a test daemon at a fake chrome-pool.
- **Automatic selector detection** (task #360, `logins/detect.go`,
  `api/logins_detect.go`): adding or editing a login with a password/key and
  empty form selectors runs best-effort `POST /login/{id}/inspect`
  (`mode: "form"`) and saves a single-step form if found; an edit does so
  only when the address, the key or the password changed (`movesForm`), since
  it can take a minute. For a login with
  no `signedInSelector` yet, `POST /v1/logins/{id}/detect`, `POST
  /v1/logins/{id}/check`, and clicking **Done** on an in-chat `login` card
  inspect the open browser (`mode: "signed_in"`) **before** any `PUT` (so
  chrome-pool does not restart Chrome and drop the open tab), pick the
  landmark and check URL, save them (with `KeepAsks: true` on first-time
  detection so open/approved cards survive), push `PUT`, and verify
  `GET /status`; a pick the site does not confirm is taken back.
  chrome-pool keeps its Chrome running when only the check changes (from its
  release with task #361); before that the save restarted it, and a site with
  only a session cookie could not finish setup.
  **Only a way to sign out ("Log out", "Logga ut") is picked**, by its words
  and never by chrome-pool's score: a header or "Cookie settings" (score 90)
  is on a signed-out page too, and `status` says signed_in wherever the saved
  selector is found, so a wrong pick would read "Signed in" for good. A site
  that shows none needs a selector under Advanced. Clearing the selector
  makes the login's state unknown again. First-time detection on an "Ask me first" login needs no
  passkey; overwriting an existing selector or editing an inline password on
  one requires a passkey touch.

- **chrome-pool is on 127.0.0.1:8930**, called with ccmux's own key from
  `<config>/chrome-pool.key` (0600, in the daemon's config folder, which the
  walls hide; chrome-pool's install writes it). No file: logins are off and
  every answer says why (`off`, `door`). Never read the key from anywhere a
  walled session can read. The client (`logins/pool.go`) sends no Origin and
  logs no body.
- **A session's browser calls go through the daemon**:
  `/v1/panes/{id}/logins/{login}/mcp`, on that pane's own token. Every
  request is judged again (`api/logins_door.go` `doorLogin`): the pane is
  there, the login is still the closest of its name on the pane's levels,
  and the session holds it. So a login that is deleted, replaced by a closer
  one or given back stops at the next call. Only the MCP headers pass, each
  way; the body is streamed.
- **Holding a login is a row** (`login_holds`), made only by `use`: that is
  what makes "Ask me first" hold at the door too. A session that ended gives
  everything back within a minute (`api/logins_pass.go`), and ccmux closes
  its tabs itself (DELETE with the tab's session id): Claude Code says
  nothing when it drops a server.
- **`use`** (`api/logins_use.go`): ask chrome-pool for the state; signed out
  with a password key → log in again, **one at a time per login**, a second
  session waits for the first one's result; still out, no key, or unknown →
  a card asks a person. Unknown is never signed in.
- **The password is a key**, named by the login and read only then, as the
  asking session would read it (`keys.Book.Use`): the key's use log says
  "login NAME, re-login for WHO at ADDRESS", and a key marked "Ask me first"
  asks its person, for that address. The key is looked for on the login's
  own level and wider, never closer (`logins.KeyLevels`): a repo's key is
  not typed into a window's site. No answer, log line or use row holds the
  value (`TestLogins_APasswordIsInNoAnswerLogOrUseRow`); keep that true.
- **Cards** (`login_asks`): kind `login` ("<repo> needs a login for
  <site>": Open shows the site on the server's screen for a person on VNC,
  Done is checked with chrome-pool and only a signed-in site ends the card,
  No) and kind `use` (a login marked "Ask me first": Allow or No, per
  session, before its first use). Who may answer, the hour an open card
  lasts, the 15 minutes a yes lasts, the 10 minutes a no holds, 5 open per
  session and one push per card are the keys' rules (`logins/asks.go`).
  Switching "Ask me first" off, or changing where such a login goes, wants
  a passkey touch.
- **A Claude session gets the tools with no restart**: the daemon hands its
  runner the whole set it holds (`POST /logins` on the runner,
  `Query.setMcpServers`), and a new query asks the daemon (`action: mine`).
  The runner builds the door's address from its own pane, and lets tools of
  a login it added itself run with no permission card. Seen 2026-12-20 on a
  Haiku session: tools are there in the same turn, the bus and plugin
  servers stay, the prompt cache is kept, and each call replaces the set of
  the call before. **An Antigravity session is restarted between turns**
  (ACP takes servers when a session opens), and so is a Claude one whose
  runner could not be told. A terminal's session is refused.
- **Twice a day** the daemon asks chrome-pool about every login used in the
  last 30 days and keeps the answer. It asks nobody to log in: the card
  comes when a session next wants the login.
- **What it does not protect:** a session that holds a login acts as the
  person on that site, in everything the site allows. Any program a session
  runs inherits its pane token and can call the door of a login the session
  holds. With the sandbox off a session can read the key file and the
  database. A person who can reach the server's VNC screen sees the
  browsers. Anyone who may manage keys can point a login without "Ask me
  first" at another address, and its password key is then typed there.
- Not run against a real chrome-pool yet (2026-12-20): its login doors were
  built beside this and installed later. Tests use a fake one.
