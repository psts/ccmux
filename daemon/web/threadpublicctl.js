// threadpublicctl.js: Make public under each saved name in a repo's
// Hostnames dialog: the question, then the share's state, its time left, Copy
// link and Stop. It keeps the list of open shares for the menus too. What a
// share says is threadpublic.js. A link is asked for when it is copied and is
// never kept, but while a copy the browser refused is on screen.
(() => {
  "use strict";
  const P = window.ccmuxThreadPublic;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const enc = encodeURIComponent;

  function button(label, cls, onclick) {
    const b = el("button", cls, label);
    b.type = "button";
    b.onclick = onclick;
    return b;
  }

  // create wires it: d.call is the page's fetch, d.changed() draws what
  // shows shares again, d.here is this page's origin, d.now() the clock.
  function create(d) {
    const st = { shares: null, unread: "", origins: [], asking: "", note: null, busy: false }; // shares is null until a read worked
    const key = (wsId, name) => `${wsId}/${name}`;

    // load reads the open shares. A list that cannot be read keeps its last
    // value and says so under each name: "not public" is never a guess.
    async function load() {
      try {
        const got = await d.call("GET", "/v1/public-shares");
        if (!Array.isArray(got.shares)) throw new Error("the daemon sent no list");
        Object.assign(st, { shares: got.shares, origins: got.origins || [], unread: "" });
      } catch (e) { st.unread = `Could not read the public links: ${e.message}`; }
      d.changed();
    }

    // act runs one step and says under its row when it fails.
    async function act(at, step) {
      if (st.busy) return;
      st.busy = true;
      st.note = null;
      try { await step(); } catch (e) { st.note = { at, text: P.failed(e) }; }
      st.busy = false;
      await load();
      d.changed();
    }
    const start = (ws, name) => act(key(ws.id, name), async () => {
      st.asking = "";
      await d.call("POST", `/v1/workspaces/${enc(ws.id)}/hostnames/${enc(name)}/public`);
    });
    const stop = (at, share) => act(at, () => d.call("DELETE", `/v1/public-shares/${share.id}`));

    // copy starts in the press itself: a browser takes it only there.
    async function copy(at, share) {
      try {
        const got = await window.ccmuxThreadClipboard.press(d.call("GET", `/v1/public-shares/${share.id}/link`).then((x) => x.link));
        st.note = got.copied ? { at, text: "Link copied. Anyone who has it gets in." } : { at, text: "The browser did not copy. The link:", link: got.text };
      } catch (e) { st.note = { at, text: P.failed(e) }; }
      d.changed();
    }

    function shared(at, share) {
      const s = P.says(share);
      const line = add(el("div", "hn-public"), el("span", s.bad ? "hn-pub-bad" : "hn-pub-state", s.text), el("span", "hn-pub-left", P.left(share.expiresAt - d.now())));
      return add(line, elsewhere() || button("Copy link", "hn-link", () => copy(at, share)), button("Stop", "hn-link hn-pub-stop", () => stop(at, share)));
    }

    function elsewhere() {
      const to = P.elsewhere(st.origins, d.here);
      if (!to) return null;
      const a = el("a", "hn-link", "Public links are made and copied at the main address");
      a.href = to;
      return a;
    }

    function offer(ws, name, at) {
      const line = el("div", "hn-public");
      if (st.asking !== at) return add(line, elsewhere() || button("Make public", "hn-link", () => { st.asking = at; st.note = null; d.changed(); }));
      return add(line, el("span", "hn-pub-ask", P.CONFIRM), button("Make public", "hn-link hn-pub-yes", () => start(ws, name)), button("Cancel", "hn-link", () => { st.asking = ""; d.changed(); }));
    }

    // row is what stands under one saved name, or null for one not saved yet.
    function row(ws, r) {
      const name = String(r.name).trim();
      if (!P.offered(ws, r)) return null;
      const at = key(ws.id, name);
      const box = el("div", "hn-pub-box");
      if (st.shares) {
        const share = P.of(st.shares, ws.id, name);
        add(box, share ? shared(at, share) : offer(ws, name, at));
      }
      if (st.unread) add(box, el("div", "hn-pub-note hn-pub-bad", st.unread));
      if (st.note && st.note.at === at) add(box, el("div", "hn-pub-note", st.note.text), st.note.link ? el("code", "hn-pub-link", st.note.link) : null);
      return box;
    }

    const isPublic = (wsId, name) => !!P.of(st.shares, wsId, name);
    const forget = () => { st.asking = ""; st.note = null; };
    return { load, row, isPublic, forget };
  }

  window.ccmuxThreadPublicCtl = { create };
})();
