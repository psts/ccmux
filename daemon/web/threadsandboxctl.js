// threadsandboxctl.js: a repo's "Sandbox…" dialog, stale-session restart flow,
// in-chat "Blocked by sandbox" cards, and "Recent blocks" actions on the
// thread page. Pure rules live in threadsandbox.js.
(() => {
  "use strict";
  const SB = window.ccmuxThreadSandbox;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const enc = encodeURIComponent;
  const POLL_MS = 4000;

  function button(label, cls, onclick, title) {
    const b = el("button", cls, label);
    b.type = "button";
    b.onclick = onclick;
    if (title) b.title = title;
    return b;
  }

  function kindLabel(blockType) {
    if (blockType === "port") return "Local port";
    if (blockType === "write") return "File write";
    return "Network";
  }

  function create(d) {
    const st = {
      repo: null, data: null, draft: null, loading: false, busy: false,
      error: "", note: "", gen: 0, staleSig: "",
      folderInput: "", portInput: "", hostInput: "",
      netBySession: new Map(),
      violErrBySession: new Map(),
      ignoredBySession: new Map(),
      busyKeys: new Set(),
      feedback: new Map(),
      pollSid: "",
      pollTimer: null,
      drawnSig: "",
    };

    const isOpen = () => !d.overlay().classList.contains("hidden");
    const staleNow = () => (st.repo ? SB.staleSessions(d.lists().sessions, st.repo.id) : []);
    const redrawStream = () => { if (d.redraw) d.redraw(); };
    const sessionById = (id) => (d.lists().sessions || []).find((s) => s.id === id) || null;

    function ignoredOf(sid) {
      let set = st.ignoredBySession.get(sid);
      if (!set) { set = new Set(); st.ignoredBySession.set(sid, set); }
      return set;
    }

    async function loadViolations(sid) {
      if (!sid) return;
      try {
        const res = await d.call("GET", `/v1/sessions/${enc(sid)}/sandbox-violations`);
        const list = Array.isArray(res && res.violations) ? res.violations : [];
        const prev = JSON.stringify(st.netBySession.get(sid) || []);
        const next = JSON.stringify(list);
        const hadErr = st.violErrBySession.has(sid);
        st.violErrBySession.delete(sid);
        st.netBySession.set(sid, list);
        if (prev !== next || hadErr) {
          redrawStream();
          if (isOpen()) draw();
        }
      } catch (e) {
        const msg = (e && e.message) || String(e);
        console.warn(`sandbox: violations for ${sid} could not be read: ${msg}`);
        const prevErr = st.violErrBySession.get(sid);
        st.violErrBySession.set(sid, msg);
        if (prevErr !== msg && isOpen()) draw();
      }
    }

    function stopPoll() {
      if (st.pollTimer) { clearInterval(st.pollTimer); st.pollTimer = null; }
      st.pollSid = "";
    }

    function syncPoll(sess) {
      if (!SB.shouldPollViolations(sess)) {
        stopPoll();
        return;
      }
      if (st.pollSid === sess.id) return;
      stopPoll();
      st.pollSid = sess.id;
      loadViolations(sess.id);
      st.pollTimer = setInterval(() => {
        if (st.pollSid === sess.id) loadViolations(sess.id);
      }, POLL_MS);
    }

    function refreshViolations(sess) {
      if (SB.shouldPollViolations(sess)) loadViolations(sess.id);
    }

    async function loadRepoViolations(repoId) {
      const list = (d.lists().sessions || []).filter((s) => s.workspaceId === repoId && SB.shouldPollViolations(s));
      await Promise.all(list.map((s) => loadViolations(s.id)));
    }

    function repoRecentBlocks(repoId) {
      const sessions = (d.lists().sessions || []).filter((s) => s.workspaceId === repoId && SB.shouldPollViolations(s));
      const active = d.activeStream ? d.activeStream() : null;
      const out = [];
      for (const s of sessions) {
        const net = st.netBySession.get(s.id) || [];
        const writes = active && active.sessionId === s.id ? SB.detectWriteBlocks(active.turns, { roots: active.roots }) : [];
        const merged = SB.mergeViolations(net, writes, ignoredOf(s.id));
        for (const item of merged) out.push({ ...item, sessionId: s.id, sessionLabel: s.title || s.name || s.id });
      }
      return out;
    }

    async function reloadDialogPolicy() {
      if (!isOpen() || !st.repo) return true;
      const gen = st.gen;
      const repoId = st.repo.id;
      try {
        const res = await d.call("GET", `/v1/workspaces/${enc(repoId)}/sandbox`);
        if (gen !== st.gen || !isOpen()) return true;
        st.data = res;
        st.draft = SB.draftFrom(res);
        if (d.onGlobal && typeof res.globalOn === "boolean") d.onGlobal(res.globalOn);
        draw();
        return true;
      } catch (e) {
        const msg = (e && e.message) || String(e);
        console.warn(`sandbox: policy reload for ${repoId} failed: ${msg}`);
        if (gen !== st.gen || !isOpen()) return false;
        st.draft = null;
        st.error = "Saved, but couldn't refresh settings (reopen before saving): " + msg;
        draw();
        return false;
      }
    }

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
        const [res] = await Promise.all([
          d.call("GET", `/v1/workspaces/${enc(repo.id)}/sandbox`),
          loadRepoViolations(repo.id),
        ]);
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

    function ignoreBlock(sid, item) {
      ignoredOf(sid).add(SB.violationKey(item));
      st.feedback.delete(sid);
      redrawStream();
      if (isOpen()) draw();
    }

    async function allowBlock(sess, item, opts) {
      if (!sess || !item) return;
      const key = SB.violationKey(item);
      const bKey = `${sess.id}|${key}`;
      if (st.busyKeys.has(bKey)) return;
      const payload = SB.allowPayload(item, opts);
      if (!payload) return;
      st.busyKeys.add(bKey);
      st.feedback.delete(sess.id);
      redrawStream();
      if (isOpen()) draw();
      try {
        const res = await d.call("POST", `/v1/sessions/${enc(sess.id)}/sandbox-allow`, payload);
        ignoredOf(sess.id).add(key);
        let note = res && res.persisted ? "Allowed and saved for this repo." : "Allowed once for this session.";
        let refreshed = true;
        if (res && res.persisted) {
          d.changed();
          if (isOpen()) refreshed = await reloadDialogPolicy();
        }
        if (opts && opts.restart && res && res.restartRequired) {
          if (d.confirm("Saved to this repo's sandbox settings. Restart this session now to apply?")) {
            await d.call("POST", `/v1/sessions/${enc(sess.id)}/restart`);
            d.changed();
            note = "Saved and restarting session.";
          } else {
            note = "Saved. Restart this session to apply.";
          }
        }
        st.feedback.set(sess.id, { note, error: "" });
        if (isOpen() && refreshed) { st.note = note; st.error = ""; }
      } catch (e) {
        const err = "Couldn't allow: " + e.message;
        st.feedback.set(sess.id, { note: "", error: err });
        if (isOpen()) st.error = err;
      } finally {
        st.busyKeys.delete(bKey);
        redrawStream();
        if (isOpen()) draw();
      }
    }

    async function turnOffRepoSandbox(sess) {
      if (!sess || !sess.workspaceId) return;
      if (!d.confirm("Turn sandbox off for this repo? Interactive sessions and co-workers in this repo will run unsandboxed after restart.")) return;
      const bKey = `${sess.id}|off`;
      if (st.busyKeys.has(bKey)) return;
      st.busyKeys.add(bKey);
      st.feedback.delete(sess.id);
      redrawStream();
      if (isOpen()) draw();
      try {
        const cur = await d.call("GET", `/v1/workspaces/${enc(sess.workspaceId)}/sandbox`);
        const next = SB.buildPayload({ ...SB.draftFrom(cur), mode: "off" });
        await d.call("PUT", `/v1/workspaces/${enc(sess.workspaceId)}/sandbox`, next);
        d.changed();
        const refreshed = isOpen() ? await reloadDialogPolicy() : true;
        let note = "Sandbox turned off for this repo.";
        if (d.confirm("Sandbox is now off for this repo. Restart this session now to apply?")) {
          await d.call("POST", `/v1/sessions/${enc(sess.id)}/restart`);
          d.changed();
          note = "Sandbox turned off; restarting session.";
        }
        st.feedback.set(sess.id, { note, error: "" });
        if (isOpen() && refreshed) { st.note = note; st.error = ""; }
      } catch (e) {
        const err = "Couldn't turn sandbox off: " + e.message;
        st.feedback.set(sess.id, { note: "", error: err });
        if (isOpen()) st.error = err;
      } finally {
        st.busyKeys.delete(bKey);
        redrawStream();
        if (isOpen()) draw();
      }
    }

    function blockActionButtons(sess, item) {
      const actions = el("div", "sb-block-actions");
      const bKey = `${sess.id}|${SB.violationKey(item)}`;
      const busy = st.busyKeys.has(bKey) || st.busyKeys.has(`${sess.id}|off`);
      const canPersist = SB.canPersistForSession(sess);
      const mk = (label, cls, fn) => {
        const b = button(label, "sb-block-btn" + (cls ? " " + cls : ""), fn);
        b.disabled = busy;
        return b;
      };
      if (item.blockType === "host") {
        add(actions, mk("Allow once", "strong", () => allowBlock(sess, item, { persist: false })));
        if (canPersist) add(actions, mk("Allow for this repo", "", () => allowBlock(sess, item, { persist: true })));
      } else if (item.blockType === "port") {
        if (canPersist) add(actions, mk("Allow for this repo & restart", "strong", () => allowBlock(sess, item, { persist: true, restart: true })));
      } else if (item.blockType === "write") {
        if (canPersist) {
          add(actions,
            mk("Allow folder for this repo & restart", "strong", () => allowBlock(sess, item, { persist: true, restart: true })),
            mk("Turn sandbox off for this repo", "", () => turnOffRepoSandbox(sess)));
        }
      }
      add(actions, mk("Ignore", "subtle", () => ignoreBlock(sess.id, item)));
      return actions;
    }

    function blockRow(sess, item, showSession) {
      const row = el("div", "sb-block-row");
      const main = add(el("div", "sb-block-main"),
        el("span", "sb-block-kind", kindLabel(item.blockType)),
        el("span", "sb-block-target mono", item.target),
        item.reason ? el("span", "sb-block-reason", item.reason) : null,
        showSession && item.sessionLabel ? el("span", "sb-block-sess", `· ${item.sessionLabel}`) : null);
      add(row, main);
      if (item.blockType === "write" && item.path && item.path !== item.target) {
        add(row, el("div", "sb-block-path mono", `Blocked path: ${item.path}`));
      }
      add(row, blockActionButtons(sess, item));
      return row;
    }

    // drawBlocks renders the in-chat "Blocked by sandbox" card for the active
    // sandboxed session, merging violations.jsonl with detected write blocks.
    function drawBlocks(box, sess, turns, roots) {
      syncPoll(sess);
      if (!box) return 0;
      if (!sess || !SB.shouldPollViolations(sess)) {
        if (st.drawnSig !== "") { st.drawnSig = ""; box.textContent = ""; }
        return 0;
      }
      const net = st.netBySession.get(sess.id) || [];
      const writes = SB.detectWriteBlocks(turns, { roots });
      const list = SB.mergeViolations(net, writes, ignoredOf(sess.id));
      const fb = st.feedback.get(sess.id) || null;
      const sig = JSON.stringify([sess.id, list, [...st.busyKeys], fb]);
      if (sig === st.drawnSig) return list.length;
      st.drawnSig = sig;
      box.textContent = "";
      if (!list.length && !(fb && fb.error)) return 0;
      const card = el("section", "sb-card");
      card.setAttribute("aria-label", "Blocked by sandbox");
      const head = add(el("div", "sb-card-head"),
        el("span", "sb-card-title", "Blocked by sandbox"),
        list.length > 1 ? el("span", "sb-card-count", `${list.length} items`) : null);
      add(card, head);
      if (list.length) {
        const rows = el("div", "sb-blocks-list");
        for (const item of list) add(rows, blockRow(sess, item, false));
        add(card, rows);
      }
      if (fb && fb.note) add(card, el("div", "sb-block-note", fb.note));
      if (fb && fb.error) {
        const err = el("div", "sb-block-err", fb.error);
        err.setAttribute("role", "alert");
        add(card, err);
      }
      add(box, card);
      return list.length;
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

    function recentBlocksSection() {
      const sec = el("div", "sb-sec");
      add(sec, el("div", "sb-label", "Recent blocks"));
      const items = st.repo ? repoRecentBlocks(st.repo.id) : [];
      const errs = st.repo ? repoViolationErrors(st.repo.id) : [];
      if (errs.length) {
        add(sec, el("div", "sb-block-err", "Couldn't read recent sandbox blocks: " + errs[0]));
      }
      if (!items.length) {
        if (!errs.length) add(sec, el("div", "sb-empty", "No recent sandbox blocks."));
        return sec;
      }
      const multiSess = new Set(items.map((x) => x.sessionId)).size > 1;
      const list = el("div", "sb-blocks-list");
      for (const item of items) {
        const sess = sessionById(item.sessionId);
        if (sess) add(list, blockRow(sess, item, multiSess));
      }
      return add(sec, list);
    }

    function repoViolationErrors(repoId) {
      const sessions = (d.lists().sessions || []).filter((s) => s.workspaceId === repoId && SB.shouldPollViolations(s));
      const out = [];
      for (const s of sessions) {
        const err = st.violErrBySession.get(s.id);
        if (err) out.push(err);
      }
      return out;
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

    function sshPicker() {
      const sec = el("div", "sb-sec");
      const badge = SB.sshBadgeText(st.draft.sshOptIn);
      const head = add(el("div", "sb-label-row"),
        el("div", "sb-label", "Remote SSH"),
        badge ? el("span", "sb-ssh-pill", badge) : null);
      add(sec, head);
      const box = el("div", "sb-modes");
      for (const m of SB.SSH_MODES) {
        const active = (st.draft.sshOptIn || "") === m.id;
        const row = el("label", "sb-mode" + (active ? " on" : ""));
        const radio = el("input", "sb-radio");
        Object.assign(radio, { type: "radio", name: "sb-ssh", value: m.id, checked: active });
        radio.onchange = () => { st.draft.sshOptIn = m.id; st.note = ""; draw(); };
        const copy = add(el("span", "sb-mode-copy"),
          el("span", "sb-mode-name", m.label),
          el("span", "sb-mode-desc", m.summary),
          m.warning && active ? el("span", "sb-ssh-warn", m.warning) : null);
        add(row, radio, copy);
        add(box, row);
      }
      add(sec, box);
      if (st.draft.sshOptIn && st.draft.mode !== "standard") {
        add(sec, el("div", "sb-empty", "Applies to Standard sessions only. Strict mode, task builders, and helpers always hide ~/.ssh."));
      }
      return sec;
    }

    function drawFooter() {
      const foot = el("div", "sb-foot");
      const status = el("div", "sb-foot-status");
      if (st.error) add(status, el("p", "hn-error", st.error));
      else if (st.note) add(status, el("p", "sb-saved", st.note));
      const saveBtn = button(st.busy ? "Saving…" : "Save", "primary", save);
      saveBtn.disabled = st.busy;
      return add(foot, status, add(el("div", "hn-actions"), saveBtn));
    }

    function draw() {
      const sheet = d.sheet();
      const prevBody = sheet.querySelector(".sb-body");
      const scrollTop = prevBody ? prevBody.scrollTop : 0;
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
        sshPicker(),
        listSection("Extra writable folders", "/home/you/.cargo", "extraWrite", "folderInput", SB.validateFolder, false),
        listSection("Allowed local ports", "5432", "allowedPorts", "portInput", SB.validatePort, true),
        listSection("Allowed hosts", "db.internal:5432 or *.example.com", "allowedHosts", "hostInput", SB.validateHost, false),
        recentBlocksSection(),
      );
      const stale = staleNow();
      st.staleSig = stale.map((s) => s.id).join(",");
      if (stale.length) {
        add(body, add(el("div", "sb-stale"),
          el("span", "grow", SB.staleBarText(stale.length)),
          button("Restart", "primary", () => restartStale(st.repo.id))));
      }
      add(sheet, head, body, drawFooter());
      if (scrollTop) body.scrollTop = scrollTop;
    }

    d.overlay().onclick = (e) => { if (e.target === d.overlay()) close(); };
    return { open, close, isOpen, escape, listsChanged, menuItem, restartStale, drawBlocks, refreshViolations };
  }

  window.ccmuxThreadSandboxCtl = { create };
})();
