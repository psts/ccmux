// threadloginasksctl.js: the cards of sessions that wait for a person at a
// saved site login: to log in on the site, or to allow the use. A card
// stands in the conversation of the session that asks, after the runner's
// own cards and the keys'. What they say is threadloginasks.js. The daemon
// judges who may answer (as for a key's ask); this page only shows buttons
// where it would take them.
(() => {
  "use strict";
  const A = window.ccmuxThreadLoginAsks;
  const off = (...a) => window.ccmuxThreadKeyAsks.off(...a); // the same people, the same words
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };

  // create: d.call is the page's fetch, d.sessions() its sessions,
  // d.changed() draws the page again, d.clock(ms) a time of day.
  function create(d) {
    const st = { asks: [], cannot: "", origin: "", busy: new Set(), reads: 0, unread: "" };
    const said = new Map(); // a card's id -> {ask, text, bad}: what the daemon answered this person
    const drawn = new WeakMap(); // box -> what it shows

    const mark = () => A.mark(d.sessions(), st.asks);

    // load reads the open cards. A read that fails keeps what was there and
    // says so (unread) until one works.
    async function load() {
      const mine = ++st.reads;
      const got = await d.call("GET", "/v1/login-asks").catch((error) => ({ error }));
      if (mine !== st.reads) return;
      st.unread = got.error ? `Whether a session waits for a login could not be read: ${got.error.message}` : "";
      if (!got.error) Object.assign(st, { asks: got.asks || [], cannot: got.cannot || "", origin: got.origin || "" });
      mark();
      d.changed();
    }

    // shown is what has a card: the open ones, and the ended ones whose
    // answer from here was not taken, until they are dismissed.
    const isOpen = (ask) => st.asks.some((a) => a.id === ask.id);
    const shown = () => [...st.asks, ...[...said.values()].filter((s) => s.bad && !isOpen(s.ask)).map((s) => s.ask)].sort((a, b) => a.id - b.id);

    async function answer(ask, word) {
      if (st.busy.has(ask.id)) return;
      st.busy.add(ask.id);
      said.delete(ask.id);
      d.changed();
      const got = await d.call("POST", `/v1/login-asks/${ask.id}`, { do: word }).then((r) => ({ text: (r && r.message) || "" }), (e) => ({ text: e.message, bad: true }));
      st.busy.delete(ask.id);
      if (got.bad || !A.closes(word)) said.set(ask.id, { ask, ...got });
      else st.asks = st.asks.filter((a) => a.id !== ask.id);
      mark();
      d.changed();
      load(); // somebody else may have been first
    }

    // all are the open cards; ids are what draw shows for one session: its
    // open ones, and the ended ones it keeps until they are dismissed.
    const all = () => st.asks;
    const ofSession = (sessionId) => (sessionId ? shown().filter((a) => a.sessionId === sessionId) : []);
    const ids = (sessionId) => ofSession(sessionId).map((a) => a.id);

    // draw puts the cards of one session in box ("" for none) and says how
    // many there are. It rebuilds the box only when what it shows changed,
    // so a press is not lost to a word streaming in above it.
    function draw(box, sessionId) {
      const list = ofSession(sessionId);
      const sig = JSON.stringify([list, list.map((a) => [st.busy.has(a.id), isOpen(a), said.get(a.id)]), st.cannot, st.origin]);
      if (drawn.get(box) !== sig) {
        drawn.set(box, sig);
        box.textContent = "";
        for (const a of list) add(box, card(a));
      }
      return list.length;
    }

    function card(ask) {
      const c = A.card(ask, d.clock);
      const open = isOpen(ask);
      const box = el("section", "ask key-ask login-ask");
      box.setAttribute("aria-label", c.title);
      const heard = said.get(ask.id);
      const note = heard ? el("div", heard.bad ? "ask-error" : "keys-hint login-ask-said", heard.text) : null;
      if (note) note.setAttribute("role", heard.bad ? "alert" : "status");
      return add(box,
        add(el("div", "ask-head"), el("span", "ask-label", open ? "Needs you" : "Over"), open ? el("span", "ask-when", c.when) : null),
        el("div", "key-ask-title", c.title), el("div", "key-note", c.site),
        c.why ? el("pre", "key-ask-cmd", c.why) : null, el("div", "keys-hint", c.how),
        foot(ask), note);
    }

    // foot is the card's buttons, or the one line that says where to
    // answer. A card that has ended only goes away.
    function foot(ask) {
      const row = el("div", "ac-perm-actions");
      if (!isOpen(ask)) return add(row, button({ label: "OK", cls: "" }, ask, () => { said.delete(ask.id); d.changed(); }));
      const no = off(st, location.origin, A.pathOf(ask));
      if (no) {
        const line = el("div", "keys-hint key-ask-off", no.text);
        if (no.link) add(line, Object.assign(el("a", "", no.link), { href: no.link }));
        return add(row, line);
      }
      return add(row, ...A.buttons(ask).map((b) => button(b, ask, () => answer(ask, b.do))));
    }

    function button(b, ask, onclick) {
      const btn = el("button", "ac-perm-btn " + b.cls, b.label);
      Object.assign(btn, { type: "button", disabled: st.busy.has(ask.id), onclick });
      return btn;
    }

    return { load, mark, draw, all, ids, unread: () => st.unread };
  }

  window.ccmuxThreadLoginAsksCtl = { create };
})();
