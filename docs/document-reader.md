# Documents open beside the chat

Since task #350 a markdown file a session wrote or linked opens on the thread
page: `GET /v1/sessions/{id}/document?path=` (`api/sessiondoc.go`), read only,
`.md` and `.markdown` only, 5 MB at most, gated by the API token like the rest.

- **The folders come from the session's row, never from the page**
  (`api/sessiondocroots.go`): its cwd and worktree; its repo's main folder and
  that repo's other worktrees; its own `~/.gemini/antigravity-cli/brain/<id>`
  (the ids are in its runner's state files, `acpSessions`); its own
  conversations' `/tmp/claude-<uid>/<project>/<conversation>/scratchpad`;
  `~/.claude/plans`; the window's shared folder. Never all of home, `brain/`
  or `/tmp`: a root that wide is dropped, also for a session that runs in home.
- **Links are followed first, then the folder and the ending are judged**, and
  the file is opened through an `os.Root`: a walled session can plant a link
  in its worktree, and the daemon reads from outside the walls. Outside the
  folders is a 403 that does not say whether the file is there.
- A walled session's scratchpad is in a `/tmp` the daemon cannot see; the 404
  says so.
- **Who gets a card** (`web/threaddoc.js`): one per file and turn, once the
  turn is over, for a file in the session's own document folders, or a new
  file in the repo that the same turn's reply links. Not for a change to a file
  the repo had, Claude's memory, a `SKILL.md`, Antigravity's
  `.system_generated` and `scratch`, or a brain file whose
  `<file>.metadata.json` says `userFacing: false`. Links open all of them.
- **The reader** (`threaddocctl.js`) is beside the chat only where the chat
  keeps 420px and it gets 380px; else it covers the window and has a history
  entry (`{doc: true}`), so Back closes it and the conversation is not loaded
  again.
- `threadmd.js` is shared: replies and the reader pass `open`, the task page
  (`tasklist.js` `reportHtml`) does not, so a file link is plain text there. A
  new markdown form has to be drawn in both.
