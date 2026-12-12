// threadwindow.js: where a long conversation is cut, and how much of an
// earlier one the thread page draws.
//
// The cut is the daemon's too: a session's stream sends only the turns
// that hold its newest parts, cut where tailCut cuts (task #333,
// api/sessioncut.go), and the page reads the turns above as the reader
// scrolls up (threadolder.js). testdata/threadcut.json holds conversations
// and where each must be cut; both sides' tests read it, so keep the two in
// step.
//
// The window is for an earlier conversation read from disk whole
// (threadpast.js): a session with thousands of turns is slow to draw, so
// the page draws only its newest turns, with a "Show earlier" block above
// them that adds more. Nothing is dropped from the conversation itself:
// this is the drawing only.
//
// The window is sized in parts (a text, a tool call, a thought), not turns:
// an Antigravity session puts a whole run of work in one turn (seen: 308
// turns holding 9,404 parts, one of them 741), so 150 of its turns were
// nearly all of it, while 150 of Claude's are a few hundred parts.
//
// The window is kept as the id of the first turn drawn, not as a count, so
// turns streaming in at the end never move it: blocks above a reader who
// scrolled up stay where they are. It starts again from the newest turns
// when the page draws something else (another session, an earlier
// conversation, a change of drawnKey) or when that turn is gone (a rewind).
//
// Plain data in, plain data out (threadwindow_test.js); threads.js draws.
(function (root) {
  "use strict";

  // PARTS is about how many parts are drawn at first, and how many more
  // each "Show earlier" adds. A cut falls between turns only, at a safe one,
  // so what is drawn is PARTS or a little more.
  const PARTS = 100;

  // size is what a turn counts for: its parts, and 1 for a turn with none
  // (a failure), so it still costs something to draw.
  const size = (turn) => Math.max(1, (turn.parts || []).length);

  // backBy is the index where the budget parts just before index end
  // begin: walking back from end until they are reached, or to the start.
  function backBy(turns, end, budget = PARTS) {
    let i = Math.min(end, turns.length), sum = 0;
    while (i > 0 && sum < budget) sum += size(turns[--i]);
    return i;
  }

  // fresh is a window not placed yet: it is placed at the first draw that
  // has turns, so the empty conversation before a snapshot lands does not
  // settle on "all of it".
  const fresh = (key = "") => ({ key, from: null });

  // firstSaid is what a turn makes first in threadwork.js blocks(): "say"
  // when it closes a run of tool calls before anything else (a prompt, a
  // note, Claude's words, a failure), "tool" when it carries on the run
  // before it, "" when it makes nothing.
  function firstSaid(turn) {
    const role = turn.info.role;
    if (role === "user" || role === "note") return "say";
    for (const p of turn.parts || []) {
      if (p.type === "tool") return "tool";
      if (p.type === "text" && p.text) return "say";
    }
    return turn.info.error ? "say" : "";
  }

  // safe says the conversation can be cut just before this turn: the blocks
  // of what is after it are the blocks the whole conversation ends in, ids
  // and all, so no run of tool calls is split from its start.
  const safe = (turn) => firstSaid(turn) === "say";

  // cutAt is the nearest safe cut at or before index i; 0 (draw it all) when
  // there is none above it.
  function cutAt(turns, i) {
    for (let j = Math.min(i, turns.length - 1); j > 0; j--) if (safe(turns[j])) return j;
    return 0;
  }

  // tailCut is where turns are cut to send their newest budget parts: the
  // daemon's rule (api/sessioncut.go). 0 is all of them.
  const tailCut = (turns, budget = PARTS) => cutAt(turns, backBy(turns, turns.length, budget));

  // anchor is the window that starts at index at: "" for all of it.
  const anchor = (key, turns, at) => ({ key, from: at > 0 ? turns[at].info.id : "" });

  // place says where the drawing of turns starts, for what is drawn under
  // key: { win, at }, win being the window to keep. A window for another
  // key, or whose first turn is gone, starts again from the newest PARTS
  // parts. The last turn is always drawn, whole, even when it alone is over
  // PARTS (a 741-part Antigravity turn): the page cuts between turns only,
  // and backBy never walks past it.
  function place(win, key, turns) {
    const w = win && win.key === key ? win : fresh(key);
    if (!turns.length) return { win: w, at: 0 };
    if (w.from === "") return { win: w, at: 0 };
    const at = w.from ? turns.findIndex((t) => t.info.id === w.from) : -1;
    if (at >= 0) return { win: w, at };
    const cut = cutAt(turns, backBy(turns, turns.length));
    return { win: anchor(key, turns, cut), at: cut };
  }

  // grow is the window after "Show earlier": PARTS more parts, to a safe cut.
  function grow(win, turns) {
    const { win: w, at } = place(win, win ? win.key : "", turns);
    return anchor(w.key, turns, cutAt(turns, backBy(turns, at)));
  }

  // more is the block above a cut conversation, or null when all is drawn.
  // It counts turns, not parts: messages are what a person reads.
  function more(at) {
    if (at <= 0) return null;
    return { kind: "more", id: "more", text: `${at} earlier message${at === 1 ? "" : "s"} not shown.` };
  }

  const api = { PARTS, size, fresh, safe, cutAt, tailCut, place, grow, more };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadWindow = api;
})(typeof window !== "undefined" ? window : this);
