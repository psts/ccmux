# Messages and the waiting board

Two views of the thread page that take the conversation's place, as the task
queue does. At most one such view is open (`Views` in `web/threads.js`), and
picking anything closes it.

## "Messages…" (a group's menu)

What the group's sessions say to each other, history and live. A viewer:
nothing on it sends.

- The reads, the merge of history and live rows, the redial and the hub's
  `bus` and read-only credential are `web/threadpeers.js`; the drawing is
  `threadpeersctl.js`. The old page's panel (`peers.js`) draws the same
  module, and `smoke_test.js` holds its races.
- The routes know a group by its **name**, not its window id.
- Names are the sidebar's (`threadpeers.js` `names`, `threadmodel.js`
  `placeName`), matched on the bus name. Nobody's here: the bus name as it is.
- An answer that is no list is an error, never "No messages yet".

## "Waiting for you" (top of the sidebar)

A row with a count, there only while something waits, and the grid it opens.
All groups, or the one of `?g=`. Rules: `web/threadboard.js`; drawing:
`threadboardctl.js`.

- **One tile per session** with an open question or permission, a key ask, a
  login card, or a task that needs a person in its part. Agents, helpers,
  builders and planners count. A task with no live builder has its own tile.
  A finished turn has none.
- **No socket per tile, and no route of its own.** The count comes from the
  lists. A tile reads `GET /v1/sessions/{id}/messages?tail=12` when it shows
  and when the session's claim changes: the open cards and the last words.
- **The cards are the conversation's** (`View.card`, `KeyAsks.draw`,
  `LoginAsks.draw`) and post to its routes, naming the card. So a key or a
  login is answered only where the conversation would take it (`keys.md`).
- **Nothing moves under the person.** While a mouse moves over the grid (4 s
  after it last did), a finger has just lifted, or the keyboard is in a tile:
  a new tile goes last, one that is over stays, locked, and a card that
  changed is not swapped. Every tile has one height for the same reason.
- **An answer that was not taken stays until OK**, whatever the reason: a
  tile that just left would look like an answer that was heard. What
  became of an answer is kept by the board's controller (`sent`), not by the
  tile, so a No that comes after the board closed brings the row back.
- **Not read is never "nothing waits".** An answer with `state` other than
  `running` came from disk, which holds no cards. "Nothing waits for you"
  shows only when every list was read.
- A task's buttons (retry, merge again) are in the queue: a tile opens it.
- An ask from a pane with no session here is only in Settings > Keys.
