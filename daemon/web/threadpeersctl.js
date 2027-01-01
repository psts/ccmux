// threadpeersctl.js: a group's "Messages…" on the thread page: what its
// sessions say to each other, in the main area in place of the conversation,
// as the task queue is. Read only: a message is written in a session, never
// here. Where the messages come from is threadpeers.js.
(() => {
  "use strict";
  const P = window.ccmuxThreadPeers, MD = window.ccmuxThreadMD;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const NEAR_END = 30; // px from the end that still counts as reading the newest

  // create takes the page: d.box() is the view's element, d.show() takes
  // what else is on screen off, d.changed() draws the page, d.names(group)
  // maps a bus name to the sidebar's (threadpeers.js names).
  function create(d) {
    const st = { group: null };
    const rows = new Map(); // message -> {el, sig}
    let list = null, lines = null;
    const bus = P.create({
      fetch: (url, init) => fetch(url, init), location, socket: (url) => new WebSocket(url),
      later: (fn, ms) => setTimeout(fn, ms), cancel: (t) => clearTimeout(t), retry: window.ccmuxRetry.backoff(),
      changed: draw, warn: (...a) => console.warn(...a), again: "Open it again from the group's menu to try again.",
    });

    function open(g) {
      d.show();
      st.group = { id: g.id, name: g.name };
      build();
      // The bus knows a group by its name, not by its id.
      bus.open(g.name);
      d.changed();
    }

    function close() {
      if (!st.group) return;
      st.group = null;
      bus.close();
      rows.clear();
      d.box().textContent = "";
      d.changed();
    }

    function build() {
      const box = d.box();
      box.textContent = "";
      rows.clear();
      lines = { status: el("p", "pm-line"), note: el("p", "pm-line pm-gap") };
      lines.status.setAttribute("role", "status");
      list = el("div", "pm-list");
      add(box, lines.note, list, lines.status);
    }

    function line(node, text) {
      node.textContent = text;
      node.classList.toggle("hidden", !text);
    }

    // draw puts new rows in place and leaves the ones that stand alone, so a
    // message that arrives does not take away what someone is selecting. A
    // reader at the end stays there.
    function draw() {
      if (!st.group) return;
      const box = d.box(), state = bus.state;
      const follow = box.scrollTop + box.clientHeight >= box.scrollHeight - NEAR_END;
      line(lines.status, state.status);
      line(lines.note, state.note);
      const nameOf = d.names(st.group);
      for (const [m, r] of rows) if (!state.rows.includes(m)) { r.el.remove(); rows.delete(m); }
      const want = state.rows.map((m) => rowOf(m, nameOf).el); // all made before any is placed: making one can take its old row out
      let at = list.firstChild;
      for (const e of want) {
        if (e !== at) list.insertBefore(e, at);
        at = e.nextSibling;
      }
      if (follow) box.scrollTop = box.scrollHeight;
    }

    // rowOf is a message's row, made anew when the sidebar calls one of its
    // two sessions something else by now.
    function rowOf(m, nameOf) {
      const from = nameOf(m.from_name || m.from_id), to = nameOf(m.to_name || m.to_id);
      const sig = from + "\n" + to;
      const had = rows.get(m);
      if (had && had.sig === sig) return had;
      const made = { el: row(m, from, to), sig };
      if (had) had.el.remove();
      rows.set(m, made);
      return made;
    }

    function row(m, from, to) {
      const head = add(el("div", "pm-head"), el("span", "pm-from", from), el("span", "pm-to", "to " + to), when(m.sent_at));
      const box = add(el("article", "pm"), head, MD.render(document, el("div", "md"), String(m.text || "")));
      box.dataset.seq = String(P.seqOf(m));
      return box;
    }

    function when(iso) {
      const t = new Date(iso);
      if (isNaN(t)) return null;
      const today = t.toDateString() === new Date().toDateString();
      const clock = t.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
      const x = el("time", "pm-time", today ? clock : t.toLocaleDateString([], { day: "numeric", month: "short" }) + " " + clock);
      x.title = t.toLocaleString([], { dateStyle: "full", timeStyle: "medium" });
      return x;
    }

    const groupItems = (g) => (g && g.id ? [["Messages…", () => open(g)]] : []);
    const title = () => ({ title: "Messages", meta: `${st.group.name} · what its sessions say to each other, read only` });
    return { open, close, draw, isOpen: () => !!st.group, title, groupItems };
  }

  window.ccmuxThreadPeersCtl = { create };
})();
