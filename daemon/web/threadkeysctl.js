// threadkeysctl.js: the Keys screens on the thread page: the dialog of a
// repo or a group, from its right-click menu, and the Keys tab of the
// Settings window for the ones everywhere, each with the saved site logins
// beside the keys (threadloginsctl.js). Both are the same panel: tabs
// for the levels, a row per key, a form to add or change one, and the use
// log. What things mean is threadkeys.js. A value goes from the form to the
// daemon; Copy and Show (threadkeysvalue.js) get one back after a passkey.
(() => {
  "use strict";
  const K = window.ccmuxThreadKeys;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const enc = encodeURIComponent;
  const ago = (t) => window.ccmuxThreadModel.ago(t, Date.now());

  function button(label, cls, onclick, title) {
    const b = el("button", cls, label);
    b.type = "button";
    b.onclick = onclick;
    if (title) b.title = title;
    return b;
  }

  // segment is a row of choices with one of them picked.
  function segment(items, on, pick, cls) {
    const box = el("div", "seg " + (cls || ""));
    for (const [value, label] of items) {
      const b = button(label, "seg-opt" + (value === on ? " on" : ""), () => pick(value));
      b.setAttribute("aria-pressed", String(value === on));
      add(box, b);
    }
    return box;
  }

  // panel draws one target's keys into box(); d.call is the page's fetch and
  // d.windowName(id) a group's name.
  function panel(d, box) {
    const passkeys = d.passkeys;
    const st = { gen: 0, target: null, levels: [], keys: null, uses: null, view: "keys", tab: "", form: null, sure: false, busy: false, error: "", said: "" };

    const values = window.ccmuxThreadKeysValue.create({
      passkeys, redraw,
      done: (said) => { Object.assign(st, { said, error: "" }); redraw(); },
      fail: (error) => { Object.assign(st, { said: "", error }); redraw(); },
    });
    passkeys.watch({ changed: redraw, ended: () => { values.forget(); redraw(); } });

    function open(target) {
      st.gen++;
      values.forget();
      passkeys.load(true);
      Object.assign(st, { target, levels: [], keys: null, uses: null, view: "keys", tab: "", form: null, sure: false, busy: false, error: "", said: "" });
      draw();
      return load();
    }

    // close forgets what was typed with the rest.
    function close() {
      st.gen++;
      values.forget();
      Object.assign(st, { target: null, keys: null, uses: null, form: null });
      box().textContent = "";
    }

    // ask reads one list of the target; an answer that comes after another
    // target was opened is dropped.
    async function ask(path, take) {
      const gen = st.gen;
      const got = await d.call("GET", K.basePath(st.target) + path).then((ok) => ({ ok }), (e) => ({ error: e.message }));
      if (gen !== st.gen) return;
      if (got.error) st.error = `The ${path ? "use log" : "keys"} could not be read: ${got.error}`;
      else take(got.ok);
      draw();
    }

    const load = () => ask("", (got) => {
      st.levels = K.levels(st.target, got.scopes, d.windowName);
      st.keys = got.keys || [];
      if (!st.levels.some((l) => l.scope === st.tab)) st.tab = st.levels.length ? st.levels[0].scope : "";
    });
    const loadUses = () => ask("/uses", (got) => { st.uses = got.uses || []; });

    function show(view) {
      values.forget();
      Object.assign(st, { view, form: null, error: "", said: "", uses: null });
      draw();
      return view === "log" ? loadUses() : load();
    }

    function edit(key) {
      const same = st.form && key && st.form.id === key.id;
      st.form = same ? null : key ? { id: key.id, name: key.name, note: key.note, was: key.note, value: "", ask: key.ask, asked: key.ask } : { name: "", note: "", value: "", ask: false, level: st.tab };
      Object.assign(st, { view: "keys", sure: false, error: "", said: "" });
      draw();
      const first = st.form && box().querySelector(key ? ".key-value" : ".key-name");
      if (first) first.focus();
    }

    function cancel() {
      if (!st.form) return false;
      Object.assign(st, { form: null, sure: false, error: "" });
      draw();
      return true;
    }

    // send does one change and reads the list again. The form stays as it
    // was typed when the daemon refuses it. After a touch (touched) a
    // refusal because the unlock has ended is thrown, and asks for another.
    async function send(method, path, body, said, touched) {
      if (st.busy) return;
      const gen = st.gen;
      values.forget(); // it may be the key this changes
      Object.assign(st, { busy: true, error: "" });
      draw();
      const error = await d.call(method, path, body).then(() => null, (e) => e);
      if (gen !== st.gen) return;
      st.busy = false;
      if (touched && error && error.code === "locked") { draw(); throw error; }
      if (error) { st.error = error.message; st.sure = false; draw(); return; }
      if (st.form && st.form.level) st.tab = st.form.level;
      Object.assign(st, { form: null, sure: false, said });
      await load();
    }

    function save() {
      const f = st.form;
      const why = K.check(f);
      if (why) { st.error = why; draw(); return undefined; }
      const body = K.body(f);
      if (!f.id) return send("POST", st.levels.find((l) => l.scope === f.level).path, body, `${body.name} is saved. Sessions can use it right away.`);
      if (!Object.keys(body).length) { cancel(); return undefined; }
      const change = (touched) => send("PATCH", `/v1/keys/${enc(f.id)}`, body, `${f.name} is changed.`, touched);
      // Where this page can ask for no touch, the daemon says what is wrong.
      if (!K.needsTouch(f) || !passkeys.can()) return change();
      return passkeys.withTouch({
        what: `change ${f.name}`,
        fail: (error) => { st.error = error; redraw(); },
        go: (ready) => ready.then(() => change(true)),
      });
    }

    // remove asks for a second press first.
    function remove() {
      if (!st.sure) { st.sure = true; draw(); return undefined; }
      return send("DELETE", `/v1/keys/${enc(st.form.id)}`, undefined, `${st.form.name} is deleted.`);
    }

    // --- drawing ---

    // addButton waits for the levels: until they are read a new key has
    // nowhere to go. After a failed read, "Keys" reads them again.
    function addButton() {
      const b = button("+ Add key", "primary small", () => edit(null));
      b.disabled = !st.levels.length;
      return b;
    }

    // redraw is a draw nobody on this screen asked for (an unlock's time is
    // up, a value hides): a half-typed form keeps its place.
    function redraw() {
      if (!st.target) return;
      const at = document.activeElement;
      const typing = st.form && at && box().contains(at) && at.className;
      const from = typing && at.selectionStart, to = typing && at.selectionEnd;
      draw();
      const input = typing && [...box().querySelectorAll("input")].find((i) => i.className === typing);
      if (!input) return;
      input.focus();
      if (typeof from === "number") input.setSelectionRange(from, to); // a tick box has no place in its text
    }

    function draw() {
      if (!st.target) return;
      const root = box();
      root.textContent = "";
      const about = "Sessions are told the names and notes, not the values." + (st.levels.length > 1 ? " If a name is in two places, the closest one is used." : "");
      add(root, el("p", "keys-about", about),
        add(el("div", "keys-tools"), addButton(), segment([["keys", "Keys"], ["log", "Use log"]], st.view, show), passkeys.chip()),
        passkeys.line(),
        st.target.kind === "all" ? d.asks.block() : null,
        st.view === "log" ? null : levelTabs(),
        st.form && !st.form.id ? form() : null,
        st.error && !st.form ? el("div", "cap-error", st.error) : null,
        st.said ? el("div", "cap-note", st.said) : null,
        st.view === "log" ? logList() : keyList(),
        st.view === "keys" && st.target.kind === "all" ? passkeys.block() : null);
    }

    function levelTabs() {
      if (st.levels.length < 2) return null;
      const pick = (scope) => { values.forget(); Object.assign(st, { tab: scope, form: null, sure: false, error: "", said: "" }); draw(); };
      const tabs = K.tabs(st.levels, st.keys);
      const tab = tabs.find((t) => t.scope === st.tab);
      return add(el("div", "keys-levels"), segment(tabs.map((t) => [t.scope, `${t.name} (${t.count})`]), st.tab, pick, "keys-tabs"), el("span", "keys-hint", tab ? tab.hint : ""));
    }

    const waiting = (text) => el("div", "quiet", st.error ? "" : text);

    function keyList() {
      const list = el("div", "cap-list");
      if (!st.keys) return add(list, waiting("Reading the keys…"));
      const rows = K.rows(st.keys, st.tab, st.levels, ago);
      if (!rows.length) return add(list, el("div", "quiet", "No keys here yet."));
      for (const r of rows) add(list, row(r));
      return list;
    }

    function row(r) {
      const open = !!st.form && st.form.id === r.id;
      const item = el("div", "key-row" + (r.off ? " off" : ""));
      const text = add(el("div", "key-text"), add(el("div", "key-title", r.name), r.ask ? el("span", "key-tag", "Asks first") : null), r.note ? el("div", "key-note", r.note) : null, el("div", "key-state", r.state));
      const b = button("Edit", "plain small", () => edit(r), `Edit ${r.name}`);
      b.setAttribute("aria-label", `Edit ${r.name}`);
      b.setAttribute("aria-expanded", String(open));
      return add(item, text, add(el("div", "key-btns"), ...values.buttons(r), b), values.box(r), open ? form() : null);
    }

    function logList() {
      const list = el("div", "cap-list");
      if (!st.uses) return add(list, waiting("Reading the use log…"));
      if (!st.uses.length) return add(list, el("div", "quiet", "Nothing has been used or changed in the last 90 days."));
      for (const u of K.uses(st.uses, st.levels, ago)) {
        const when = el("span", "key-when", u.when);
        when.title = new Date(u.at).toLocaleString();
        add(list, add(el("div", "key-use"), when, add(el("div", "key-did"), el("b", "key-title", u.name), u.level ? el("span", "keys-hint", ` (${u.level})`) : null, el("span", "", " " + u.text), u.command ? el("div", "key-cmd", u.command) : null)));
      }
      return list;
    }

    // field is a label with its box; what is typed is kept in the form, so
    // a redraw (a refusal, the list read again) loses none of it.
    function field(label, cls, name, set) {
      const input = el("input", "nr-input " + cls);
      Object.assign(input, { value: st.form[name], spellcheck: false, autocomplete: "off", ...set });
      input.oninput = () => { st.form[name] = input.value; };
      return { input, box: add(el("label", "key-field"), el("span", "", label), input) };
    }

    function form() {
      const f = st.form;
      const box = el("form", "key-form");
      box.onsubmit = (e) => { e.preventDefault(); return save(); };
      const value = field(f.id ? "New value" : "Value", "key-value", "value", { type: "password", autocomplete: "new-password", placeholder: f.id ? "Leave empty to keep the one there is" : "" });
      const error = el("div", "cap-error", st.error);
      error.setAttribute("role", "alert");
      value.input.onpaste = (e) => {
        const why = K.pasteProblem(e.clipboardData && e.clipboardData.getData("text"));
        if (why) e.preventDefault();
        st.error = error.textContent = why;
      };
      const submit = el("button", "primary small", st.busy ? "Saving…" : "Save");
      Object.assign(submit, { type: "submit", disabled: st.busy });
      const gone = f.id ? button(st.sure ? "Really delete?" : "Delete", "plain small key-delete", remove) : null;
      if (gone) gone.disabled = st.busy;
      return add(box,
        f.id ? null : field("Name", "key-name", "name", { placeholder: "OPENAI_API_KEY", autocapitalize: "off" }).box,
        f.id || st.levels.length < 2 ? null : levelPick(),
        value.box,
        field("What it is for (sessions read this)", "key-about", "note", { maxLength: K.MAX_NOTE }).box,
        askBox(),
        error,
        add(el("div", "key-acts"), submit, button("Cancel", "plain small", cancel), gone));
    }

    function askBox() {
      const tick = el("input", "key-ask-first");
      Object.assign(tick, { type: "checkbox", checked: st.form.ask });
      tick.onchange = () => { st.form.ask = tick.checked; };
      return add(el("label", "key-tick"), tick, add(el("span", ""), el("b", "", "Ask me first."), el("span", "", " A person must allow each use. Good for production keys.")));
    }

    function levelPick() {
      const pick = el("select", "nr-select key-level");
      for (const l of st.levels) add(pick, Object.assign(el("option", "", l.pick), { value: l.scope }));
      pick.value = st.form.level;
      pick.onchange = () => { st.form.level = pick.value; };
      return add(el("label", "key-field"), el("span", "", "Who can use it"), pick);
    }

    // addAt opens the form for a new key on a level, from the Logins page's
    // "Add a key…" (open has read the levels by then).
    function addAt(scope) {
      if (st.levels.some((l) => l.scope === scope)) st.tab = scope;
      edit(null);
    }

    return { open, close, cancel, addAt, typing: () => !!st.form, forget: () => { if (values.forget()) redraw(); } };
  }

  // pages is one place (the dialog, the Settings tab) with its two pages:
  // the keys, and the saved site logins beside them (threadloginsctl.js),
  // with a switch above. Only the page on show is open, so a redraw of the
  // other one never draws over it. named(page) is told the page shown.
  function pages(d, outer, named) {
    const at = { inner: null, bar: null, page: "keys", target: null };
    const keys = panel(d, () => at.inner);
    const logins = window.ccmuxThreadLoginsCtl.panel({ call: d.call, passkeys: d.passkeys, addKey: (scope) => pick("keys", scope) }, () => at.inner,
      { levels: (target, scopes) => K.levels(target, scopes, d.windowName), keysPath: K.basePath });
    const now = () => (at.page === "keys" ? keys : logins);

    function drawBar() {
      at.bar.textContent = "";
      add(at.bar, segment([["keys", "API keys"], ["logins", "Site logins"]], at.page, (page) => pick(page), "keys-pages-seg"));
    }

    // pick shows a page; scope, from "Add a key…", opens the keys' form on
    // that level.
    function pick(page, scope) {
      if (page === at.page && !scope) return undefined;
      now().close();
      at.page = page;
      drawBar();
      named(page);
      const done = now().open(at.target);
      return scope ? done.then(() => keys.addAt(scope)) : done;
    }

    function open(target) {
      const root = outer();
      root.textContent = "";
      Object.assign(at, { target, page: "keys", bar: el("div", "keys-pages"), inner: el("div", "keys-page") });
      add(root, at.bar, at.inner);
      drawBar();
      named("keys");
      return keys.open(target);
    }
    function close() {
      if (!at.inner) return;
      keys.close();
      logins.close();
      at.target = null;
    }
    return { open, close, cancel: () => now().cancel(), typing: () => now().typing(), forget: () => keys.forget() };
  }

  // create wires both screens to the page: d.call is its fetch,
  // d.windowName(id) a group's name, d.passkeys what Copy and Show need
  // (threadpasskeysctl.js), d.asks the cards of sessions that wait for a
  // key (threadkeyasksctl.js), d.overlay() and d.sheet() the dialog's
  // elements, and d.settings the Settings window, which gets the Keys tab.
  function create(d) {
    let body = null, title = null;
    const dialog = pages(d, () => body, (page) => { if (title) title.textContent = `${title.dataset.name} · ${page === "keys" ? "keys" : "logins"}`; });

    function open(target) {
      const sheet = d.sheet();
      sheet.textContent = "";
      body = el("div", "sheet-body keys-body");
      title = el("h2", "sheet-title", `${target.name} · keys`);
      title.dataset.name = target.name;
      add(sheet, add(el("div", "sheet-head"), title, button("✕", "sheet-close", close, "Close")), body);
      d.overlay().classList.remove("hidden");
      return dialog.open(target);
    }
    function close() { dialog.close(); d.overlay().classList.add("hidden"); }
    const isOpen = () => !d.overlay().classList.contains("hidden");
    // Escape closes the form first, then the dialog.
    const escape = () => { if (!isOpen()) return false; if (!dialog.cancel()) close(); return true; };
    // A click beside the dialog closes it, but not on a half-typed key.
    d.overlay().onclick = (e) => { if (e.target === d.overlay() && !dialog.typing()) close(); };

    const tab = d.settings.addTab({ page: "keys", label: "Keys", opened: () => everywhere.open({ kind: "all" }), closed: () => everywhere.close() });
    tab.classList.add("keys-tab");
    const everywhere = pages(d, () => tab, () => {});

    // Role agents have no keys of their own: they use their group's and the
    // ones everywhere. The group with no id is the repos in none.
    const repoItems = (r) => (r.agent ? [] : [["Keys…", () => open({ kind: "repo", id: r.id, name: r.name })]]);
    const groupItems = (g) => (g && g.id ? [["Keys…", () => open({ kind: "window", id: g.id, name: g.name })]] : []);
    // hidden is the page going out of sight: no value stays on it.
    const hidden = () => { dialog.forget(); everywhere.forget(); };
    return { open, close, escape, hidden, repoItems, groupItems };
  }

  window.ccmuxThreadKeysCtl = { create };
})();
