// threadkeyasksctl.js: the cards of sessions that wait for a person to
// allow a key. A card stands in the conversation of the session that asks,
// after the runner's own cards, and every open one is on the Keys tab in
// Settings too: a session in a terminal has no conversation here. What they
// say is threadkeyasks.js. The daemon judges who may answer; this page only
// shows buttons where it would take them.
(() => {
  "use strict";
  const A = window.ccmuxThreadKeyAsks;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };

  // create: d.call is the page's fetch, d.sessions() its sessions,
  // d.changed() draws the page again, d.clock(ms) a time of day.
  function create(d) {
    const st = { asks: [], cannot: "", origin: "", busy: new Set(), reads: 0, unread: "" };
    const failed = new Map(); // an ask's id -> {ask, why}: this person's answer that was not taken
    const everywhere = el("div", "key-asks-all"); // the Settings block: one element, filled anew
    const drawn = new WeakMap(); // box -> what it shows

    const mark = () => A.mark(d.sessions(), st.asks);

    // load reads the open asks. A read that fails keeps what was there and
    // says so (unread) until one works: nothing on screen must not pass for
    // nothing waiting.
    async function load() {
      const mine = ++st.reads;
      const got = await d.call("GET", "/v1/key-asks").catch((error) => ({ error }));
      if (mine !== st.reads) return;
      st.unread = got.error ? `Whether a session waits for a key could not be read: ${got.error.message}` : "";
      if (!got.error) Object.assign(st, { asks: got.asks || [], cannot: got.cannot || "", origin: got.origin || "" });
      mark();
      redraw();
    }

    // shown is what has a card: the open asks, and the ended ones whose
    // answer from here was not taken. Those stay until they are dismissed:
    // a card that just went away would look like a No that was heard.
    const isOpen = (ask) => st.asks.some((a) => a.id === ask.id);
    const shown = () => [...st.asks, ...[...failed.values()].map((f) => f.ask).filter((a) => !isOpen(a))].sort((a, b) => a.id - b.id);
    function dismiss(ask) { failed.delete(ask.id); redraw(); }

    async function answer(ask, allow) {
      if (st.busy.has(ask.id)) return;
      st.busy.add(ask.id);
      failed.delete(ask.id);
      redraw();
      const why = await d.call("POST", `/v1/key-asks/${ask.id}`, { allow }).then(() => "", (e) => e.message);
      st.busy.delete(ask.id);
      if (why) failed.set(ask.id, { ask, why: "Not sent: " + why });
      else st.asks = st.asks.filter((a) => a.id !== ask.id);
      mark();
      redraw();
      load(); // somebody else may have been first
    }
    function redraw() { fill(everywhere, shown(), true); d.changed(); }
    const whyOf = (ask) => (failed.get(ask.id) || { why: "" }).why;

    // --- drawing ---

    // all are the open asks; ids are what draw shows for one session: its
    // open ones, and the ended ones it keeps until they are dismissed.
    const all = () => st.asks;
    const ofSession = (sessionId) => (sessionId ? shown().filter((a) => a.sessionId === sessionId) : []);
    const ids = (sessionId) => ofSession(sessionId).map((a) => a.id);

    // draw puts the asks of one session in box ("" for none) and says how
    // many there are.
    function draw(box, sessionId) {
      const list = ofSession(sessionId);
      fill(box, list, false);
      return list.length;
    }

    // fill rebuilds a box only when what it shows changed, so a press is not
    // lost to a word streaming in above it.
    function fill(box, list, all) {
      const sig = JSON.stringify([list, list.map((a) => [st.busy.has(a.id), isOpen(a), whyOf(a)]), st.cannot, st.origin, all && st.unread]);
      if (drawn.get(box) === sig) return;
      drawn.set(box, sig);
      box.textContent = "";
      if (all && st.unread) add(box, el("div", "cap-error", st.unread));
      if (all && list.length) add(box, el("div", "cap-label", "Waiting for you"));
      for (const a of list) add(box, card(a, all));
    }

    function card(ask, all) {
      const c = A.card(ask, d.clock);
      const open = isOpen(ask);
      const box = el("section", "ask key-ask");
      box.setAttribute("aria-label", c.title);
      const keys = el("ul", "key-ask-keys");
      for (const k of c.keys) add(keys, add(el("li", ""), el("b", "key-title", k.name), el("span", "key-note", k.note)));
      const error = el("div", "ask-error", whyOf(ask));
      error.setAttribute("role", "alert");
      return add(box,
        add(el("div", "ask-head"), el("span", "ask-label", open ? "Needs you" : "Over"), open ? el("span", "ask-when", c.when) : null),
        el("div", "key-ask-title", c.title), keys,
        el("div", "keys-hint", open ? "It will run this command once:" : "The command it was about:"), el("pre", "key-ask-cmd", c.command),
        c.cut ? el("div", "key-ask-cut", c.cut) : null,
        foot(ask, all), error.textContent ? error : null);
    }

    // foot is the two buttons, or the one line that says where to answer. An
    // ask that has ended only goes away.
    function foot(ask, all) {
      if (!isOpen(ask)) return add(el("div", "ac-perm-actions"), button("OK", "", ask, () => dismiss(ask)));
      const path = A.pathOf(ask);
      const off = A.off(st, location.origin, path);
      const open = all && ask.sessionId ? Object.assign(el("a", "key-ask-open", "Open the session"), { href: path }) : null;
      if (off) {
        const line = el("div", "keys-hint key-ask-off", off.text);
        if (off.link) add(line, Object.assign(el("a", "", off.link), { href: off.link }));
        return add(el("div", "ac-perm-actions"), line, open);
      }
      return add(el("div", "ac-perm-actions"), button("Allow once", "once", ask, () => answer(ask, true)), button("Deny", "reject", ask, () => answer(ask, false)), open);
    }

    function button(label, cls, ask, onclick) {
      const b = el("button", "ac-perm-btn " + cls, label);
      Object.assign(b, { type: "button", disabled: st.busy.has(ask.id), onclick });
      return b;
    }

    return { load, mark, draw, all, ids, unread: () => st.unread, block: () => everywhere };
  }

  window.ccmuxThreadKeyAsksCtl = { create };
})();
