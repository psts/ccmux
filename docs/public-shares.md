# Public links for dev hostnames

Since task #398 a saved dev hostname can be made public for 24 hours: "Make
public" under the name in a repo's Hostnames dialog. ccmux answers with a link,
`https://p-k7x2m9qd4t.<tailnet>.ts.net/?ccmux_key=...`, that works from
anywhere until the time is up or someone presses Stop. The random name is used
once. Rules: `internal/publicshare`; rows: `store/publicshares.go`; routes:
`api/publicshares.go`; wiring: `cmd/ccmuxd/publicshares.go`; page:
`web/threadpublic.js`, `threadpublicctl.js`, `settingspublic.js`.

## Setting it up, once

1. In the Tailscale policy file, `"tag:ccmux-public": ["autogroup:admin"]` in
   `tagOwners`, and `{"target": ["tag:ccmux-public"], "attr": ["funnel"]}` in
   `nodeAttrs`. The tag gets no grant. Never use `tag:ccmux` for this: the hub
   takes every node with it for a ccmux host. MagicDNS and HTTPS must be on.
2. A Tailscale OAuth client with the scope `auth_keys` (write) and the tag
   `tag:ccmux-public`. Its secret (`tskey-client-...`) goes in ccmux under
   Settings, Public links. A plain auth key is refused: it runs out, and may
   carry another tag.

## How it works

- **Each share is a tailnet node of its own**, with Funnel only: nothing
  listens on its tailnet address. Its handler is a `visitor`, which knows one
  share. **Never put `devhost.Server.Handler` or the API behind a public
  listener.** That handler picks by the Host header, which a visitor chooses,
  and falls through to the ccmux API, which asks a caller from another machine
  for no token.
- **Every visit is judged in this order:** the share has ended (404); the
  link's key is right (cookie, and a redirect to the same address without the
  key); no cookie (404, which names neither ccmux nor the app); the port is
  another repo's (503); the app does not run (502); the app. The time is
  checked at each visit, so a late sweep leaves nothing open.
- **The app gets** its dev hostname as `Host`, the public name in
  `X-Forwarded-Host`, and neither the share's cookie nor any `Tailscale-*`
  header.
- **Who may:** starting a share and reading its link need a person on another
  device (`sharer` in `api/publicshares.go`). A session cannot, even with the
  API token. Ending one needs only the API token.
- **Where:** at the lens's dev name (`ccmux.dev.sanlabs.io`) or the daemon's
  own ts.net page, and nowhere else: a dev app's page under the same domain is
  refused. At any other address the dialog links to the first. Keys are
  stricter (`keys.md`), as a passkey belongs to one name. **Only a person on
  another device changes `lensHostname` or `devDomain`** (`mayMoveLens`): a
  session that could move the lens could put its own app at the address people
  open, and that page would then pass. Add no other way to change them.
- **What ends a share:** Stop, 24 hours, or its hostname being deleted,
  renamed or given another port (the save pokes the sweep). Its open
  requests and websockets are cut.
- **Ending is door first, node after.** `ended_at` is set, visits are refused,
  the node logs out, its folder goes, then the row. Each step can run twice,
  and the sweep (every minute and at start) finishes what failed. A share
  whose row could not be marked stays shut in memory until it is.
- **Rows that cannot be read start nothing.**

## Traps

- **The nodes are ephemeral by their key, not by tsnet's `Ephemeral` field.**
  That field logs a node out at every `Close`, so every daemon restart would
  make a new node that has to win its old name back. Without it a restart
  finds the node on its folder (`devhost/public/<name>`), and Tailscale still
  removes one that was away for long.
- **The secret goes in `AuthKey`.** tsnet reads `AuthKey`, then `TS_AUTHKEY`
  from the environment, and only then `ClientSecret`: a daemon started with
  that variable would join a public node under its own identity.
- **Never start a saved node with a made-up key.** tsnet sends its key with
  every request, a logout too. Tailscale mostly ignores it for a node it
  knows, but refused a logout over it once ("invalid key: unable to validate
  API key"). A node that is in already gets no key.
- **A node checks what it is before it serves:** its name and its one tag. A
  name with "-1" after it would not be the link's.
- **Public DNS is asked at the domain's own servers first** (`dns.go`). A
  resolver asked too early keeps "no such name" for minutes, for every
  visitor who uses it.
- **The DNS record outlives the node** by more than five minutes. It leads
  nowhere: Tailscale closes the connection.

## Testing

`go test ./internal/publicshare` uses a fake tailnet. The real one, visited
over the public route, is `TestLive...` in `live_test.go`; its comment has the
command. It needs the client secret as the key `TS_PUBLIC_SHARE`.

## Known limits

- The first visit may wait for public DNS: about two minutes when it was
  measured, up to ten by Tailscale's docs.
- After a daemon restart a link takes about half a minute to answer again,
  though the page says it is public. Measured; that Tailscale's side holds on
  to the old connection is a guess.
- An app whose page calls a second dev hostname loads, but those calls fail
  for outsiders.
- An app that sets a cookie for its dev domain, or checks `Origin` against its
  own name, may refuse visitors.
- Google-style logins need the public address registered, and it is new each
  time.
- A webhook sender must use the full link and keep a cookie. Most cannot.
- Tailscale limits Funnel's bandwidth and gives no number.
- Public certificate logs show the random name. The key is what protects the
  app.
- Only saved hostnames of repos on this host: no task builder's own server, no
  other ccmux host, no name on your own domain, and no longer than 24 hours.
