// threadkeyasks.js: what the page makes of the open asks for a key that is
// marked "Ask me first", with no page in it (threadkeyasksctl.js draws it).
// An ask is {id, sessionId, project, who, keys: [{name, note, ask}], command,
// cut, createdAt, endsAt}. No value is ever in one.
(() => {
  "use strict";

  // mark puts on each session whether it waits for a person to allow a key:
  // its row then says "Needs you" (threadmodel.js stateOf). It is set anew
  // from the asks each time, never from a feed event, because the session's
  // own busy and idle would overwrite that. It says whether any changed.
  function mark(sessions, asks) {
    const open = new Set(asks.map((a) => a.sessionId));
    let changed = false;
    for (const s of sessions) {
      const on = open.has(s.id);
      if (!!s.keyAsk !== on) changed = true;
      s.keyAsk = on;
    }
    return changed;
  }

  // off is why this page cannot answer, null when it can: the daemon's word
  // for this device (got.cannot), or a page at another address than the one
  // answers are taken from. link is where this very place can be answered.
  const OFF = {
    "this-machine": "To allow or deny this, open ccmux on another device. It does not work in a browser on the server itself.",
    "not-vouched": "Only people the tailnet knows can answer, and it does not know this device. Open ccmux on another one.",
    "no-address": "Answering needs an https address on the tailnet, and this ccmux has none. Nobody can allow this until it has.",
  };
  function off({ cannot, origin }, here, path) {
    if (cannot) return { text: OFF[cannot] || "This device cannot answer. Open ccmux on another one." };
    return origin === here ? null : { text: "You can answer only at ", link: origin + path };
  }

  const pathOf = (ask) => (ask.sessionId ? `/threads.html?s=${encodeURIComponent(ask.sessionId)}` : "/threads.html?settings=keys");

  // card is an ask as it reads: who wants what, each key with what it is
  // for, the command, and what of the command is not shown.
  function card(ask, clock) {
    const who = ask.who && ask.who !== ask.project ? `${ask.who} (${ask.project})` : ask.project;
    const names = ask.keys.map((k) => k.name);
    const list = names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
    return {
      title: `${who} wants to use ${list}`,
      when: `asked ${clock(ask.createdAt)}, waits until ${clock(ask.endsAt)}`,
      keys: ask.keys.map((k) => ({ name: k.name, note: k.note || "No note says what it is for." })),
      command: ask.command,
      cut: ask.cut ? `The command is longer than this: ${ask.cut} more character${ask.cut === 1 ? " is" : "s are"} not shown. Deny it if you are not sure.` : "",
    };
  }

  const api = { mark, off, pathOf, card };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadKeyAsks = api;
})();
