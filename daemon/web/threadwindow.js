// threadwindow.js: how much of a long conversation the thread page draws.
// A session with thousands of turns is slow to open and slow to redraw for
// every streamed word, so the page draws only its newest turns, with a
// "Show earlier" block above them that adds more. Nothing is dropped from
// the conversation itself: this is the drawing only.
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

  // STEP is how many turns are drawn at first, and how many more each
  // "Show earlier" adds.
  const STEP = 150;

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

  // anchor is the window that starts at index at: "" for all of it.
  const anchor = (key, turns, at) => ({ key, from: at > 0 ? turns[at].info.id : "" });

  // place says where the drawing of turns starts, for what is drawn under
  // key: { win, at }, win being the window to keep. A window for another
  // key, or whose first turn is gone, starts again from the newest STEP.
  function place(win, key, turns) {
    const w = win && win.key === key ? win : fresh(key);
    if (!turns.length) return { win: w, at: 0 };
    if (w.from === "") return { win: w, at: 0 };
    const at = w.from ? turns.findIndex((t) => t.info.id === w.from) : -1;
    if (at >= 0) return { win: w, at };
    const cut = cutAt(turns, turns.length - STEP);
    return { win: anchor(key, turns, cut), at: cut };
  }

  // grow is the window after "Show earlier": STEP more turns, to a safe cut.
  function grow(win, turns) {
    const { win: w, at } = place(win, win ? win.key : "", turns);
    return anchor(w.key, turns, cutAt(turns, at - STEP));
  }

  // more is the block above a cut conversation, or null when all is drawn.
  function more(at) {
    if (at <= 0) return null;
    return { kind: "more", id: "more", text: `${at} earlier message${at === 1 ? "" : "s"} not shown.` };
  }

  const api = { STEP, fresh, safe, cutAt, place, grow, more };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadWindow = api;
})(typeof window !== "undefined" ? window : this);
