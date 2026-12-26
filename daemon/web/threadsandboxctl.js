// threadsandboxctl.js: a repo's "Sandbox…" dialog and stale-session restart
// flow on the thread page. Pure rules live in threadsandbox.js.
(() => {
  "use strict";
  const SB = window.ccmuxThreadSandbox;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const enc = encodeURIComponent;

  function button(label, cls, onclick, title) {
    const b = el("button", cls, label);
    b.type = "button";
    b.onclick = onclick;
    if (title) b.title = title;
    return b;
  }

  function create(d) {
    const st = {
      repo: null, data: null, draft: null, loading: false, busy: false,
      error: "", note: "", gen: 0, staleSig: "",
      folderInput: "", portInput: "", hostInput: "",
    };

    const isOpen = () => !d.overlay().classList.contains("hidden");
    const staleNow = () => (st.repo ? SB.staleSessions(d.lists().sessions, st.repo.id) : []);

    async function open(repo) {
      const gen = ++st.gen;
      Object.assign(st, {
        repo: { id: repo.id, name: repo.name }, data: null, draft: null,
        loading: true, busy: false, error: "", note: "",
        folderInput: "", portInput: "", hostInput: "",
      });
      d.overlay().classList.remove("hidden");
      draw();
      try {
        const res = await d.call("GET", `/v1/workspaces/${enc(repo.id)}/sandbox`);
        if (gen !== st.gen) return;
        st.data = res;
        st.draft = SB.draftFrom(res);
        if (d.onGlobal && typeof res.globalOn === "boolean") d.onGlobal(res.globalOn);
      } catch (e) {
        if (gen !== st.gen) return;
        st.error = "Couldn't read sandbox settings: " + e.message;
      } finally {
        if (gen === st.gen) { st.loading = false; draw(); }
      }
    }

    function close() {
      st.gen++;
      d.overlay().classList.add("hidden");
    }

    function escape() {
      if (!isOpen()) return false;
      close();
      return true;
    }

    function listsChanged() {
      if (!isOpen()) return;
      const sig = staleNow().map((s) => s.id).join(",");
      if (sig !== st.staleSig) draw();
    }

    function menuItem(repo, data) {
      return [SB.menuLabel(data), () => open(repo)];
    }

    async function save() {
      if (!st.draft || st.busy) return;
      st.busy = true;
      st.error = "";
      st.note = "";
      draw();
      try {
        const res = await d.call("PUT", `/v1/workspaces/${enc(st.repo.id)}/sandbox`, SB.buildPayload(st.draft));
        st.data = res;
        st.draft = SB.draftFrom(res);
        st.note = "Saved.";
        if (d.onGlobal && typeof res.globalOn === "boolean") d.onGlobal(res.globalOn);
        d.changed();
      } catch (e) {
        st.error = "Saving failed: " + e.message;
      } finally {
        st.busy = false;
        draw();
      }
    }

    async function restartStale(workspaceId) {
      const list = SB.staleSessions(d.lists().sessions, workspaceId);
      if (!list.length || !d.confirm(SB.restartConfirm(list.length))) return;
      const failed = [];
      for (const s of list) {
        await d.call("POST", `/v1/sessions/${enc(s.id)}/restart`).catch((e) => failed.push(`${s.id}: ${e.message}`));
      }
      d.changed();
      if (failed.length) {
        const msg = "Not restarted: " + failed.join("; ");
        if (isOpen()) { st.error = msg; draw(); }
        else if (d.fail) d.fail(msg);
      } else if (isOpen()) {
        st.note = `Restarting ${list.length} session${list.length === 1 ? "" : "s"}.`;
        draw();
      }
    }

    function addItem(field, inputKey, validate) {
      const res = validate(st[inputKey]);
      if (res.error) { st.error = res.error; draw(); return; }
      st.error = "";
      if (!st.draft[field].includes(res.value)) st.draft[field] = [...st.draft[field], res.value];
      st[inputKey] = "";
      draw();
    }

    function removeItem(field, value) {
      st.draft[field] = st.draft[field].filter((x) => x !== value);
      st.error = "";
      draw();
    }

    function listSection(title, placeholder, field, inputKey, validate, numeric) {
      const sec = el("div", "sb-sec");
      add(sec, el("div", "sb-label", title));
      const ul = el("ul", "sb-list");
      const items = st.draft[field];
      if (!items.length) add(ul, el("li", "sb-empty", "None"));
      for (const item of items) {
        const del = button("✕", "hn-del", () => removeItem(field, item), `Remove ${item}`);
        add(ul, add(el("li", "sb-chip"), el("span", "sb-val mono", String(item)), del));
      }
      const inp = el("input", "nr-input sb-input");
      Object.assign(inp, { placeholder, spellcheck: false, value: st[inputKey] });
      if (numeric) inp.inputMode = "numeric";
      inp.oninput = () => { st[inputKey] = inp.value; };
      inp.onkeydown = (e) => { if (e.key === "Enter") { e.preventDefault(); addItem(field, inputKey, validate); } };
      const addBtn = button("Add", "plain sb-add-btn", () => addItem(field, inputKey, validate));
      add(sec, ul, add(el("div", "sb-add"), inp, addBtn));
      return sec;
    }

    function modePicker() {
      const box = el("div", "sb-modes");
      for (const m of SB.MODES) {
        const active = st.draft.mode === m.id;
        const row = el("label", "sb-mode" + (active ? " on" : ""));
        const radio = el("input", "sb-radio");
        Object.assign(radio, { type: "radio", name: "sb-mode", value: m.id, checked: active });
        radio.onchange = () => { st.draft.mode = m.id; st.note = ""; draw(); };
        const copy = add(el("span", "sb-mode-copy"), el("span", "sb-mode-name", m.label), el("span", "sb-mode-desc", m.summary));
        add(row, radio, copy);
        add(box, row);
      }
      return box;
    }

    function envToggle() {
      const row = el("label", "sb-toggle");
      const cb = el("input", "sb-cb");
      Object.assign(cb, { type: "checkbox", checked: !!st.draft.denyRepoEnv });
      cb.onchange = () => { st.draft.denyRepoEnv = !!cb.checked; st.note = ""; draw(); };
      const copy = add(el("span", "sb-mode-copy"),
        el("span", "sb-mode-name", "Hide repo .env files"),
        el("span", "sb-mode-desc", "Deny reading .env and .env.* in this repo. Leave unchecked so tests and dev servers can read local env files."));
      return add(row, cb, copy);
    }

    function draw() {
      const sheet = d.sheet();
      sheet.textContent = "";
      if (!st.repo) return;
      const head = add(el("div", "sheet-head"), el("h2", "sheet-title", `${st.repo.name} · sandbox`), button("✕", "sheet-close", close, "Close"));
      const body = el("div", "sheet-body sb-body");
      if (st.loading) {
        add(body, el("p", "sb-note-text", "Loading…"));
        add(sheet, head, body);
        return;
      }
      if (!st.draft) {
        add(body, el("p", "hn-error", st.error || "Could not load sandbox settings."));
        add(sheet, head, body);
        return;
      }
      const gNote = SB.globalNote(st.data);
      if (gNote) {
        const openBtn = button("Open Settings › Sandbox", "plain sb-settings-btn", () => { close(); if (d.openSettings) d.openSettings(); });
        add(body, add(el("div", "sb-global-note"), el("span", "sb-note-text", gNote), openBtn));
      }
      add(body,
        modePicker(),
        envToggle(),
        listSection("Extra writable folders", "/home/you/.cargo", "extraWrite", "folderInput", SB.validateFolder, false),
        listSection("Allowed local ports", "5432", "allowedPorts", "portInput", SB.validatePort, true),
        listSection("Allowed hosts", "db.internal:5432 or *.example.com", "allowedHosts", "hostInput", SB.validateHost, false),
      );
      const stale = staleNow();
      st.staleSig = stale.map((s) => s.id).join(",");
      if (stale.length) {
        add(body, add(el("div", "sb-stale"),
          el("span", "grow", SB.staleBarText(stale.length)),
          button("Restart", "primary", () => restartStale(st.repo.id))));
      }
      if (st.error) add(body, el("p", "hn-error", st.error));
      if (st.note) add(body, el("p", "sb-saved", st.note));
      const saveBtn = button(st.busy ? "Saving…" : "Save", "primary", save);
      saveBtn.disabled = st.busy;
      add(body, add(el("div", "hn-actions"), saveBtn));
      add(sheet, head, body);
    }

    d.overlay().onclick = (e) => { if (e.target === d.overlay()) close(); };
    return { open, close, isOpen, escape, listsChanged, menuItem, restartStale };
  }

  window.ccmuxThreadSandboxCtl = { create };
})();
