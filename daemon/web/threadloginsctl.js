// threadloginsctl.js: the Logins page beside Keys, in the Keys dialog of a
// repo or a group and in Settings > Keys. Tabs for the levels, a row per
// saved site login with its state and what can be done with it (check now,
// log in on the server's screen, I've signed in auto-detect, ask me first),
// a form to add or change one, and the use log. What things mean is
// threadlogins.js.
(() => {
  "use strict";
  const L = window.ccmuxThreadLogins;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const enc = encodeURIComponent;
  const ago = (t) => window.ccmuxThreadModel.ago(t, Date.now());
  const SAFE_SCREEN = /^(https?:|vnc:)/i;

  function button(label, cls, onclick, title) {
    const b = el("button", cls, label);
    b.type = "button";
    b.onclick = onclick;
    if (title) b.title = title;
    return b;
  }

  function segment(items, on, pick, cls) {
    const box = el("div", "seg " + (cls || ""));
    for (const [value, label] of items) {
      const b = button(label, "seg-opt" + (value === on ? " on" : ""), () => pick(value));
      b.setAttribute("aria-pressed", String(value === on));
      add(box, b);
    }
    return box;
  }

  // doorText is what a saved change means when chrome-pool was not told.
  const doorText = (door) => (door ? ` chrome-pool was not told yet (${door}); it is told when a session next uses the login.` : "");
  const noteText = (note) => (note ? ` ${note}` : "");

  // panel draws one target's logins into box(). d.call is the page's
  // fetch, d.passkeys the touch a change of an "Ask me first" login wants,
  // and d.addKey(scope) opens the Keys page's form to add a key there.
  function panel(d, box, levelsOf) {
    const st = { gen: 0, target: null, levels: [], logins: null, keys: [], keysError: "", uses: null, off: "", view: "logins", tab: "", form: null, sure: false, busy: false, rowBusy: {}, opened: {}, error: "", said: "" };
    d.passkeys.watch({ changed: redraw, ended: redraw });

    function open(target) {
      st.gen++;
      Object.assign(st, { target, levels: [], logins: null, keys: [], keysError: "", uses: null, off: "", view: "logins", tab: "", form: null, sure: false, busy: false, rowBusy: {}, opened: {}, error: "", said: "" });
      draw();
      return load();
    }
    function close() {
      st.gen++;
      Object.assign(st, { target: null, logins: null, uses: null, form: null, opened: {} });
      box().textContent = "";
    }

    // read is a GET of the target's that is dropped when another target
    // was opened since; a 200 that is not the list is not taken for one.
    async function read(path, good) {
      const gen = st.gen;
      const got = await d.call("GET", path).then((ok) => (good(ok) ? { ok } : { error: "the daemon's answer was not a list" }), (e) => ({ error: e.message }));
      return gen === st.gen ? got : null;
    }

    async function load() {
      const [got, keys] = await Promise.all([read(L.basePath(st.target), (o) => Array.isArray(o && o.logins)), read(levelsOf.keysPath(st.target), (o) => Array.isArray(o && o.keys))]);
      if (!got) return;
      if (got.error) st.error = `The logins could not be read: ${got.error}`;
      else {
        st.levels = L.levels(levelsOf.levels(st.target, got.ok.scopes));
        Object.assign(st, { logins: got.ok.logins, off: got.ok.off || "" });
        if (!st.levels.some((l) => l.scope === st.tab)) st.tab = st.levels.length ? st.levels[0].scope : "";
      }
      // Without the keys the password list is empty: say so, or it reads as
      // "there are none".
      if (keys) Object.assign(st, keys.ok ? { keys: keys.ok.keys, keysError: "" } : { keysError: `The keys could not be read, so this list may be missing some: ${keys.error}` });
      draw();
    }
    async function loadUses() {
      const got = await read(L.basePath(st.target) + "/uses", (o) => Array.isArray(o && o.uses));
      if (!got) return;
      if (got.error) st.error = `The use log could not be read: ${got.error}`;
      else st.uses = got.ok.uses;
      draw();
    }

    function show(view) {
      Object.assign(st, { view, form: null, error: "", said: "", uses: null });
      draw();
      return view === "log" ? loadUses() : load();
    }

    function edit(row) {
      const same = st.form && row && st.form.id === row.id;
      st.form = same ? null : row ? L.fromLogin(row.login) : L.blank(st.tab);
      Object.assign(st, { view: "logins", sure: false, error: "", said: "" });
      draw();
      const first = st.form && box().querySelector(row ? ".login-address" : ".login-name");
      if (first) first.focus();
    }
    function cancel() {
      if (!st.form) return false;
      Object.assign(st, { form: null, sure: false, error: "" });
      draw();
      return true;
    }

    // send does one change and reads the list again; the form stays as it
    // was typed when the daemon refuses it. After a touch (touched) a
    // refusal because the unlock ended is thrown, to ask for another.
    async function send(method, path, body, said, touched) {
      if (st.busy) return;
      const gen = st.gen;
      Object.assign(st, { busy: true, error: "" });
      draw();
      const got = await d.call(method, path, body).then((ok) => ({ ok }), (error) => ({ error }));
      if (gen !== st.gen) return;
      st.busy = false;
      if (touched && got.error && got.error.code === "locked") { draw(); throw got.error; }
      if (got.error) { Object.assign(st, { error: got.error.message, sure: false }); draw(); return; }
      if (st.form && st.form.level) st.tab = st.form.level;
      Object.assign(st, { form: null, sure: false, said: said + doorText(got.ok && got.ok.door) + noteText(got.ok && got.ok.detectNote) });
      await load();
    }

    // touchy sends a change that may want a passkey first.
    function touchy(asked, body, what, go) {
      if (!L.needsTouch(asked, body) || !d.passkeys.can()) return go();
      return d.passkeys.withTouch({ what, fail: (error) => { st.error = error; redraw(); }, go: (ready) => ready.then(() => go(true)) });
    }

    function save() {
      const f = st.form;
      const why = L.check(f);
      if (why) { st.error = why; draw(); return undefined; }
      const body = L.body(f);
      if (!f.id) return send("POST", st.levels.find((l) => l.scope === f.level).path, body, `${body.name} is saved. Sessions can use it right away.`);
      if (!Object.keys(body).length) { cancel(); return undefined; }
      return touchy(f.was.ask, body, `change ${f.name}`, (touched) => send("PATCH", `/v1/logins/${enc(f.id)}`, body, `${f.name} is changed.`, touched));
    }

    function remove() {
      if (!st.sure) { st.sure = true; draw(); return undefined; }
      return send("DELETE", `/v1/logins/${enc(st.form.id)}`, undefined, `${st.form.name} is deleted, and its browser profile with it.`);
    }

    function setAsk(r, on) {
      const body = { ask: on };
      const said = on ? `${r.name} now asks a person before each session's first use.` : `${r.name} no longer asks first.`;
      return touchy(r.ask, body, `stop ${r.name} asking first`, (touched) => send("PATCH", `/v1/logins/${enc(r.id)}`, body, said, touched));
    }

    // act is Check now or Log in on a row: each can take a minute, so the
    // row says it is busy and the rest of the page stays usable.
    async function act(r, what) {
      if (st.rowBusy[r.id]) return;
      const gen = st.gen;
      st.rowBusy[r.id] = what;
      Object.assign(st, { error: "", said: "" });
      draw();
      const got = await d.call("POST", `/v1/logins/${enc(r.id)}/${what}`).then((ok) => ({ ok }), (e) => ({ error: e.message }));
      if (gen !== st.gen) return;
      delete st.rowBusy[r.id];
      if (got.error) st.error = `${r.name}: ${got.error}`;
      else if (what === "open") {
        st.opened[r.id] = got.ok.screen || true;
        st.said = `${r.name}: ${got.ok.said || "the site is open on the server's screen."}`;
      } else {
        const now = L.state(got.ok.login || {});
        if (now.kind === "in") delete st.opened[r.id];
        st.said = `${r.name}: ${now.text}.`;
      }
      await load();
    }

    // detect inspects the currently open browser page in chrome-pool and
    // learns the signed-in selector. Overwriting an existing selector on an
    // "Ask me first" login wants a passkey touch.
    function detect(r) {
      if (st.rowBusy[r.id]) return undefined;
      if (r.hasCheck && r.ask && d.passkeys.can()) {
        return d.passkeys.withTouch({
          what: `re-detect ${r.name}`,
          fail: (error) => { st.error = error; redraw(); },
          go: (ready) => ready.then(() => runDetect(r, true)),
        });
      }
      return runDetect(r, false);
    }

    async function runDetect(r, touched) {
      const gen = st.gen;
      st.rowBusy[r.id] = "detect";
      Object.assign(st, { error: "", said: "" });
      draw();
      const got = await d.call("POST", `/v1/logins/${enc(r.id)}/detect`).then((ok) => ({ ok }), (error) => ({ error }));
      if (gen !== st.gen) return;
      delete st.rowBusy[r.id];
      if (touched && got.error && got.error.code === "locked") { draw(); throw got.error; }
      if (got.error) { st.error = `${r.name}: ${got.error.message}`; draw(); return; }
      delete st.opened[r.id];
      st.said = `${r.name}: ${L.state(got.ok.login || {}).text}.`;
      await load();
    }

    // --- drawing ---

    function redraw() {
      if (!st.target) return;
      const at = document.activeElement;
      const typing = st.form && at && box().contains(at) && at.className;
      const from = typing && at.selectionStart, to = typing && at.selectionEnd;
      draw();
      const input = typing && [...box().querySelectorAll("input")].find((i) => i.className === typing);
      if (!input) return;
      input.focus();
      if (typeof from === "number") input.setSelectionRange(from, to);
    }

    function draw() {
      if (!st.target) return;
      const root = box();
      root.textContent = "";
      const about = "A session that may use a login gets that site's browser, already signed in. It never sees the password: that is a key." + (st.levels.length > 1 ? " If a name is in two places, the closest one is used." : "");
      const addB = button("+ Add login", "primary small", () => edit(null));
      addB.disabled = !st.levels.length;
      add(root, el("p", "keys-about", about),
        add(el("div", "keys-tools"), addB, segment([["logins", "Logins"], ["log", "Use log"]], st.view, show), d.passkeys.chip()),
        st.off ? el("div", "keys-hint login-off", `Saved logins do not work on this server yet: ${st.off}. They can be set up all the same.`) : null,
        st.view === "log" ? null : levelTabs(),
        st.form && !st.form.id ? form() : null,
        st.error && !st.form ? el("div", "cap-error", st.error) : null,
        st.said ? el("div", "cap-note", st.said) : null,
        st.view === "log" ? logList() : loginList());
    }

    function levelTabs() {
      if (st.levels.length < 2) return null;
      const pick = (scope) => { Object.assign(st, { tab: scope, form: null, sure: false, error: "", said: "" }); draw(); };
      const tabs = L.tabs(st.levels, st.logins || []);
      const tab = tabs.find((t) => t.scope === st.tab);
      return add(el("div", "keys-levels"), segment(tabs.map((t) => [t.scope, `${t.name} (${t.count})`]), st.tab, pick, "logins-levels"), el("span", "keys-hint", tab ? tab.hint : ""));
    }

    const waiting = (text) => el("div", "quiet", st.error ? "" : text);

    function loginList() {
      const list = el("div", "cap-list");
      if (!st.logins) return add(list, waiting("Reading the logins…"));
      const rows = L.rows(st.logins, st.tab, st.levels, ago);
      if (!rows.length) return add(list, el("div", "quiet", "No logins here yet."));
      for (const r of rows) add(list, row(r));
      return list;
    }

    // signInStrip is the way back after "Log in". A login that is set up is
    // only checked: detecting again would replace a selector that works, one
    // set by hand too.
    function signInStrip(r) {
      const opened = st.opened[r.id];
      if (!opened) return null;
      const busy = st.rowBusy[r.id];
      const screen = typeof opened === "string" && SAFE_SCREEN.test(opened)
        ? Object.assign(el("a", "login-vnc-link", opened), { href: opened, target: "_blank", rel: "noopener" })
        : null;
      const done = button(busy === "detect" || busy === "check" ? "Checking…" : "I've signed in", "primary small login-signed-in-btn", () => (r.hasCheck ? act(r, "check") : detect(r)),
        `Check that ${r.name} is signed in`);
      done.disabled = !!busy;
      return add(el("div", "login-signin-strip"),
        el("span", "", screen ? "Sign in on the server's screen:" : "Sign in on the server's screen, then click:"),
        screen, done);
    }

    function row(r) {
      const open = !!st.form && st.form.id === r.id;
      const busy = st.rowBusy[r.id];
      const line = [r.state.text, r.checked].filter(Boolean).join(" · ");
      const text = add(el("div", "key-text"),
        add(el("div", "key-title", r.name), r.ask ? el("span", "key-tag", "Asks first") : null),
        el("div", "key-note", r.address),
        add(el("div", "key-state"), el("span", "login-state login-" + r.state.kind, line), r.shortLived ? el("span", "login-warn", " · won't last a restart") : null),
        el("div", "key-state", r.used));
      const b = (label, kind, title) => { const x = button(busy === kind ? (kind === "open" ? "Opening…" : "Checking…") : label, "plain small", () => act(r, kind), title); x.disabled = !!busy; return x; };
      const redetect = r.hasCheck && r.state.kind === "unknown"
        ? Object.assign(button(busy === "detect" ? "Detecting…" : "Re-detect", "plain small login-redetect", () => detect(r), `Re-detect how ccmux tells ${r.name} is signed in`), { disabled: !!busy })
        : null;
      const e = button("Edit", "plain small", () => edit(r), `Edit ${r.name}`);
      e.setAttribute("aria-label", `Edit ${r.name}`);
      e.setAttribute("aria-expanded", String(open));
      const openLabel = r.hasCheck ? "Log in again" : "Log in";
      return add(el("div", "key-row login-row" + (r.off ? " off" : "")), text,
        add(el("div", "key-btns"), b("Check now", "check", `Ask the site now whether ${r.name} is signed in`), redetect, b(openLabel, "open", `Open ${r.site} on the server's screen to log in by hand`), e),
        signInStrip(r),
        askSwitch(r), open ? form() : null);
    }

    function askSwitch(r) {
      const tick = el("input", "login-ask-row");
      Object.assign(tick, { type: "checkbox", checked: r.ask, disabled: st.busy });
      tick.onchange = () => setAsk(r, tick.checked);
      tick.setAttribute("aria-label", `Ask me first for ${r.name}`);
      return add(el("label", "key-tick login-ask"), tick, el("span", "", "Ask me first: a person allows each session's first use."));
    }

    function logList() {
      const list = el("div", "cap-list");
      if (!st.uses) return add(list, waiting("Reading the use log…"));
      if (!st.uses.length) return add(list, el("div", "quiet", "Nothing has been done with a login in the last 90 days."));
      for (const u of L.uses(st.uses, st.levels, ago)) {
        const when = el("span", "key-when", u.when);
        when.title = new Date(u.at).toLocaleString();
        add(list, add(el("div", "key-use"), when, add(el("div", "key-did"), el("b", "key-title", u.name), u.level ? el("span", "keys-hint", ` (${u.level})`) : null, el("span", "", " " + u.text), u.note ? el("div", "key-cmd", u.note) : null)));
      }
      return list;
    }

    const formParts = window.ccmuxThreadLoginsForm.create({ st, add, el, button, L, save, cancel, remove, addKey: (scope) => d.addKey(scope), redraw: () => draw() });
    const form = () => formParts.form();

    return { open, close, cancel, typing: () => !!st.form };
  }

  window.ccmuxThreadLoginsCtl = { panel };
})();
