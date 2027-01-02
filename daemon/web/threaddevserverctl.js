// threaddevserverctl.js: a repo's dev server on the thread page: the
// compact line on its Dashboard (state, command, where it answers, who
// changed it last, Start / Stop / Restart, Log), the two entries in the
// repo's right-click menu, and the log's tail. What a state means is
// threaddevserver.js.
//
// The line is read once when it is first shown and again only when the
// lists say something changed (the events feed reads them): nothing here
// polls a unit. The log is read again every two seconds, while it is open.
(() => {
  "use strict";
  const D = window.ccmuxThreadDevServer;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const enc = encodeURIComponent;
  const LOG_MS = 2000, LOG_LINES = 300, RETRY_MS = 5000;

  function button(label, cls, onclick, title) {
    const b = el("button", cls, label);
    b.type = "button";
    b.onclick = onclick;
    if (title) b.title = title;
    return b;
  }

  // create wires it to the page: d.call is its fetch, d.user() the person's
  // name, d.changed() draws the page again, d.openHostnames(ws) opens the
  // repo's Hostnames dialog (where the command is set), d.fail(text) shows
  // an action's refusal, d.overlay() and d.sheet() are the log's elements,
  // d.later(fn, ms) its timer, d.now() the time.
  function create(d) {
    const seen = new Map(); // workspace id -> { st, stamp, busy, said }
    const log = { ws: null, lines: null, error: "", gen: 0 };

    const entry = (ws) => {
      if (!seen.has(ws.id)) seen.set(ws.id, { st: null, stamp: "", busy: false, said: "", askMsg: "", askSessionId: "", retry: null });
      return seen.get(ws.id);
    };
    const path = (ws) => `/v1/workspaces/${enc(ws.id)}/dev-server`;

    function clearAskIfReady(e) {
      const st = e.st;
      if (!st || st.error) return;
      if (st.command || ["starting", "running", "external"].includes(st.state)) {
        e.askMsg = "";
        e.askSessionId = "";
      }
    }

    // read asks the daemon for the repo's state. A failed read is kept as
    // one: it is never drawn as "stopped".
    async function read(ws) {
      const e = entry(ws);
      try { e.st = await d.call("GET", path(ws)); clearAskIfReady(e); } catch (err) { e.st = { error: err.message }; }
      d.changed();
    }

    async function act(ws, action) {
      const e = entry(ws);
      if (e.busy) return;
      Object.assign(e, { busy: true, said: "" });
      d.changed();
      try {
        const res = await d.call("POST", `${path(ws)}?user=${enc(d.user())}`, { action });
        if (res && res.asking) {
          Object.assign(e, { st: res.devServer || e.st, said: "", askMsg: res.message || "", askSessionId: res.sessionId || "" });
          if (!d.shown(ws) && res.message) d.fail(res.message);
        } else {
          Object.assign(e, { st: res.devServer, said: "", askMsg: "", askSessionId: "" });
        }
        clearAskIfReady(e);
      } catch (err) {
        e.said = err.message;
        if (!d.shown(ws)) d.fail(err.message);
      } finally {
        e.busy = false;
        d.changed();
      }
    }

    // draw fills box with the repo's line. It reads the state when it has
    // none, and again when the lists' stamp for the repo moved.
    function draw(ws, box) {
      const e = entry(ws);
      const stamp = D.stamp(ws);
      if (e.stamp !== stamp) { e.stamp = stamp; read(ws); }
      // A read that failed is tried again while the line is on screen: the
      // lists' stamp does not move for a server whose state is steady, so
      // without this one dropped answer would stay "could not be read".
      if (e.st && e.st.error && !e.retry) e.retry = d.later(() => { e.retry = null; read(ws); }, RETRY_MS);
      const v = D.view(e.st, ws, d.now());
      box.textContent = "";
      const head = add(el("div", "dev-head"),
        el("span", `dot dev-dot ${v.dot}`), el("span", "dev-title", "Dev server"), el("span", "dev-state", v.label),
        v.command ? Object.assign(el("code", "dev-cmd", v.command), { title: v.command }) : null,
        ...v.places.map((p) => (p.url ? Object.assign(el("a", "dev-place", p.text), { href: p.url, target: "_blank", rel: "noopener" }) : el("span", "dev-place", p.text))),
        v.walls ? Object.assign(el("span", "dev-walls", v.walls === "unknown" ? "sandbox unknown" : "sandboxed"), { title: v.walls === "unknown" ? "Whether it runs behind the repo's sandbox could not be read" : `Runs behind this repo's sandbox (${v.walls})` }) : null,
        add(el("div", "dev-acts"),
          ...v.buttons.map((a) => Object.assign(button(D.buttonLabel(a, e.st), "dash-btn", () => act(ws, a)), { disabled: e.busy })),
          v.noCommand ? button("Set a command…", "dash-btn", () => d.openHostnames(ws), "The dev command is set in the repo's Hostnames dialog") : null,
          v.log ? button("Log", "dash-btn", () => openLog(ws), "The end of the dev server's output") : null));
      add(box, head);
      const isNoCmdNote = e.st && !e.st.error && !e.st.held && !e.st.command && e.st.state === "stopped"
        && (!e.st.why || e.st.why.startsWith("No dev command"));
      const sub = [v.who, e.askMsg && isNoCmdNote ? "" : v.note].filter(Boolean).join(" · ");
      if (sub) add(box, el("div", "dev-sub", sub));
      if (e.askMsg) {
        add(box, add(el("div", "dev-sub dev-ask"),
          el("span", "", e.askMsg + " "),
          e.askSessionId && d.openSession ? button("Open main session", "dash-btn", () => d.openSession(e.askSessionId)) : null));
      }
      if (e.said) add(box, el("div", "dash-err", e.said));
      if (v.tail.length) add(box, el("pre", "dev-tail", v.tail.join("\n")));
    }

    // menuItems are the repo's right-click entries.
    const menuItems = (r, ws) => D.menuActions(ws).map((m) => [m.label, () => act(ws || { id: r.id }, m.action)]);

    // --- the log ---

    async function readLog(gen) {
      try {
        const res = await d.call("GET", `${path(log.ws)}/log?lines=${LOG_LINES}`);
        if (gen !== log.gen) return;
        Object.assign(log, { lines: res.lines || [], error: "" });
      } catch (err) {
        if (gen !== log.gen) return;
        log.error = err.message;
      }
      drawLog();
      d.later(() => { if (gen === log.gen) readLog(gen); }, LOG_MS);
    }

    function openLog(ws) {
      Object.assign(log, { ws, lines: null, error: "", gen: log.gen + 1 });
      d.overlay().classList.remove("hidden");
      const sheet = d.sheet();
      sheet.textContent = "";
      add(sheet,
        add(el("div", "sheet-head"), el("h2", "sheet-title", `${ws.name} · dev server log`), button("✕", "sheet-close", closeLog, "Close")),
        add(el("div", "sheet-body"), el("p", "hn-error hidden"), el("pre", "dev-log", "Reading…")));
      readLog(log.gen);
    }

    // drawLog replaces the text, and stays at the end when the reader was
    // there.
    function drawLog() {
      const pre = d.sheet().querySelector(".dev-log");
      const err = d.sheet().querySelector(".hn-error");
      if (!pre || !err) return;
      err.textContent = log.error ? "The log could not be read: " + log.error : "";
      err.classList.toggle("hidden", !log.error);
      if (!log.lines) return;
      const atEnd = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 8;
      pre.textContent = log.lines.length ? log.lines.join("\n") : "Nothing yet.";
      if (atEnd) pre.scrollTop = pre.scrollHeight;
    }

    function closeLog() { log.gen++; log.ws = null; d.overlay().classList.add("hidden"); }
    const isOpen = () => !d.overlay().classList.contains("hidden");
    const escape = () => { if (!isOpen()) return false; closeLog(); return true; };
    const forget = (id) => seen.delete(id);

    d.overlay().onclick = (e) => { if (e.target === d.overlay()) closeLog(); };
    return { draw, act, menuItems, openLog, closeLog, isOpen, escape, forget };
  }

  window.ccmuxThreadDevServerCtl = { create };
})();
