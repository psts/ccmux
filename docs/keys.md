# API keys

## Keys

Since task #346 ccmux keeps the API keys sessions use, at three levels: a
repo, a window (the sidebar's group) and everywhere. **The closest level
wins.** A session is told names and notes, never values, and uses one with
`ccmuxd with-keys NAME -- command` (`-list` names them). People manage them
on the thread page: "Keys…" in the menu of a repo or a group, and Settings >
Keys. Apps' own `.env.local` files are not part of this.

- **A key belongs to its level, never to a person.** Anyone the tailnet
  vouches for manages them all; the use log (90 days) is a record of who did
  what. The daemon's owner setting plays no part.
- **Where:** the tables `keys` and `key_uses` (`store/keys.go`), the values in
  plain text: the file is 0600 in the daemon's config folder, which the walls
  hide. The rules are `internal/keys`, the routes `api/keys.go`. A repo's
  keys are on its main folder (`todos.Keys`), so worktrees share them; a role
  agent gets its window's and the ones everywhere only. A window with keys
  is kept when its last repo leaves it.
- **Two routes answer with values:** `POST /v1/panes/{id}/keys`
  (`api/keys_pane.go`), for a session: from this machine, on that pane's own
  token, while the pane is there (a key marked "Ask me first" also wants a
  person's yes, below); and `POST /v1/keys/{id}/reveal`
  (`api/passkeys.go`), for a person after a passkey (next section). The API
  token is enough for neither. Every other answer, error, log
  line and use-log row is without them (`store.Secret` prints as `[hidden]`;
  `TestKeys_AValueIsInNoAnswerLogOrUseRow` in `api/keys_test.go` looks for a marker value
  everywhere). Keep both true for a new route.
- **`with-keys` uses only the pane's environment** (`CCMUX_DAEMON_URL`,
  `CCMUX_PANE_ID`, `CCMUX_PANE_TOKEN`), so it can work behind the walls. It
  replaces a value of 8 characters or more in the command's output by
  `[NAME]`. `$NAME` must be expanded inside the command: `with-keys A -- sh -c
  'curl -H "Authorization: Bearer $A" URL'`.
- **What sessions read is `buscontext`** (`keys.go`): names outlast notes when
  room runs out. It is made at a session's start; a new key works at once.
- **The nightly memory tidy-up** refuses a stored value like the API token. A
  night that cannot read the keys fails before its Claude runs.
- **What it does not protect:**
  - Any session can print a key of its own scope. The masking stops an
    accident, not a command that encodes the value or writes it to a file.
  - Any program a session runs inherits its pane token, and could fetch those
    keys itself.
  - With the sandbox off a session can read the database file.
  - With Claude Code's own shell sandbox on (`shellBox`) a command reaches no
    address on this machine, so `with-keys` cannot reach the daemon.
  - `GET /v1/panes/{id}/bus-context` takes no token, so any local process that
    names a pane reads its keys' names and notes.

## Keys that ask a person first

Since task #348 a key can be marked "Ask me first". A `with-keys` run that
names one waits until a person allows it, on a card in the session's
conversation. Rules: `internal/keys/asks.go`; rows: `store/keyasks.go`
(`key_asks`); routes: `api/keyasks.go`; the command's side:
`cmd/ccmuxd/withkeys_wait.go`; page: `threadkeyasks.js`,
`threadkeyasksctl.js`.

- **No value of any named key leaves before the yes**, also when only one of
  them asks. The store refuses too (`UseKeys`, `ErrKeyAsks`), whatever the
  rules above it made of the key.
- **One yes is for that pane, those keys and that exact argument list, once,
  within 15 minutes.** Using it up and handing out the values is one
  transaction. An ask nobody answers ends after an hour; a no holds for 10
  minutes for the same command; any change of a key, its note too, or its
  removal ends its asks and approvals. At most 5 open asks per session.
- **`with-keys` waits 100 seconds**, because Claude Code's shell stops a
  command at 2 minutes, then exits 125 and says to run the same command
  again. That run finds the same ask, with no second push. The ask is a row,
  so it outlives a daemon restart, and the command keeps trying through one.
- **Who may answer: any person, whoever added the key**, as for Copy and Show
  (next section: vouched for by the tailnet, on another machine, at the
  daemon's own https page) but with no passkey. So not the API token,
  loopback, this host's own addresses or a session, and the bus's permission
  relay has no part in it. Never open another way in. `GET /v1/key-asks`
  says with `cannot` and `origin` why a page has no buttons.
- **Switching the mark off, or a new value for such a key, wants a passkey
  touch** (`ChangeKey`, `Unlocked`), or a session holding the API token
  could do it first. Switching it on, the note and deleting do not.
- **The card is not one of the runner's** (`settleCards` would end it): it is
  drawn from the open asks, on `key-asks-changed`. The sidebar's "Needs you"
  comes from them too (`session.keyAsk`, `stateOf`), since the agent's own
  signals overwrite an attention mark. Settings > Keys has every open ask,
  for a session with no conversation here.
- **One push per ask**, to everyone who has the session's window open (to
  everyone subscribed when nobody has), whatever page has focus. It names the
  project, session and keys, never the command, and has no Allow button.
- **What a yes does not cover:** the command line is approved, not what it
  leads to. A script it names can be changed between the ask and the run, and
  so can the folder, the environment and stdin. The card shows the first
  2,000 characters and says when there is more; the hash is over all of it.
  The list is also the caller's word: a program that calls the route with the
  pane's token itself can name one command and do another with the value.
- **It stops mistakes, not a determined program.** With the sandbox off a
  session can read the database file itself, and a program that was given a
  key once can keep it.

## Copy and Show want a passkey

Since task #347 a person can copy or see a stored key on the Keys page after
a touch (Touch ID, Face ID) on a passkey of their own. One touch is good for
5 minutes, in that browser only. Rules: `internal/passkeys`; routes:
`api/passkeys.go`; page: `threadpasskeysctl.js` (the dialog, the devices),
`threadkeysvalue.js` (the value on a row), `threadclipboard.js`.

- **Who: anyone the tailnet vouches for, on another machine than this one.**
  Both are asked (`Server.away`): the tailnet vouches for this host's own
  address too, and sessions here hold the API token. So the token, loopback
  and this host's own addresses are refused, and the page in a browser on the
  server has no Copy or Show. The owner setting plays no part. A daemon that
  cannot read its own addresses refuses everyone.
- **Only at the daemon's own https tailnet name** (`siteOf` in
  `cmd/ccmuxd/main.go`, from the tsnet certificate's name). A passkey
  belongs to a name. The lens under a dev hostname
  (`ccmux.dev.sanlabs.io`) shows the Keys page without Copy and Show, with a
  link to the right address: anything that can serve that domain could ask
  for the touch there. Every route that changes or reveals wants exactly
  that `Origin`. No https name: off, and the page says so.
- **A first passkey needs only the login; each later one, and a removal,
  needs an unlock by the same login.** So until a person has their first,
  whatever calls from another machine as them could add one. Every passkey
  added or removed is a push to everyone subscribed and a log line
  (`passkeys:`), and that is the notice. A push that fails blocks nothing.
- **`ccmuxd passkeys reset LOGIN`** on the server removes all of a login's
  passkeys, for a lost device (same push). It wants the API token, so a
  session that is not walled could run it too, and after it the login's next
  passkey is a first one again.
- **The unlock is in the daemon's memory** under a hash of a random cookie
  (`__Host-ccmux_unlock`: HttpOnly, Secure, SameSite=Strict). Use does not
  extend it. "Lock now" ends this browser's; a daemon restart ends all.
  Challenges are random, used once, good for 2 minutes, and tied to the login
  and to adding or unlocking.
- **The use-log row is written before the value is sent**, in one
  transaction; if it cannot be written there is no value. It names the
  login, the kind of browser and the passkey ("iPhone, passkey Mac": Apple
  shares one passkey between a person's devices, so the two can differ).
- **The page holds a value only while it is on screen** (30 seconds), or
  while a copy the browser refused waits for "Copy now". Closing, another
  tab, a hidden page and the end of the unlock drop it. A copy is started
  inside the press with a promise of the text, since Safari refuses one that
  comes later. Never write "copied" of a copy the browser did not confirm.
- **What it does not do:** it guards the page, not the disk: the values are
  plain text in the database. It does not stop a session either: that can
  use, and so print, every key of its own scope with no touch. And what was
  copied is on that device's clipboard.
- go-webauthn is pinned at v0.17.4: v0.18 moves shared libraries the LLM
  proxy also builds with, which changes its code hash and restarts it.
