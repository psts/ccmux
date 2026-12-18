// threaddashctl.js: the 2-column Repo Dashboard (Docs & Plans + Notes on
// the left; repo Tasks + To-dos on the right) and the "+ Co-worker" modal.
// Pure formatting and state helpers live in threaddash.js.
(() => {
  "use strict";
  const Dash = window.ccmuxThreadDash;
  const Model = window.ccmuxThreadModel;
  const Tq = window.ccmuxTaskList;
  const NotesLib = window.ccmuxNotes;
  const enc = encodeURIComponent;

  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  };
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };

  // create wires the Dashboard and + Co-worker modal to threads.js.
  // d: { box(), overlay(), sheet(), call, fetch, user(), storage, later, cancel,
  // listen, sdks(), sessions(), groupOf(ws), repoRow(ws), repoTasks(ws),
  // todo, openAllTasks(ws), openTask(ws, task), openSession(id), openDoc(doc, ws),
  // openDocName(), onCoworkerCreated(sess), changed() }
  function create(d) {
    const cache = new Map(); // wsId -> { dir, tracked, docs, recent, loaded, error }
    const st = { wsId: "", ui: null, cwWs: null, loading: new Set() };

    const entryOf = (wsId) => cache.get(wsId) || { dir: "", tracked: false, docs: [], recent: [], loaded: false, error: "" };
    const docCount = (wsId) => (cache.get(wsId) ? cache.get(wsId).docs.length : 0);
    const trackedOf = (wsId) => (cache.get(wsId) ? cache.get(wsId).tracked : false);

    // Inline shared scratchpad (notes.js) bound to the Dashboard Notes card.
    const url = (id) => `/v1/workspaces/${enc(id)}/scratchpad?user=${enc(d.user())}`;
    async function putNotes(id, text, unloading) {
      const body = JSON.stringify({ content: text });
      const r = await d.fetch(url(id), { method: "PUT", keepalive: NotesLib.keepalive(unloading, body), headers: { "Content-Type": "application/json" }, body });
      const data = await r.json().catch(() => ({}));
      if (!r.ok) throw new Error(data.error || `HTTP ${r.status}`);
      return data;
    }
    const inlineNotes = NotesLib.create({
      area: () => (st.ui ? st.ui.notesArea : { value: "", readOnly: true, selectionStart: 0, selectionEnd: 0, setSelectionRange() {} }),
      status: (text, bad) => {
        if (!st.ui) return;
        st.ui.notesStatus.textContent = text;
        st.ui.notesStatus.classList.toggle("bad", !!bad);
      },
      put: putNotes,
      get: (id) => d.call("GET", url(id)),
      storage: d.storage,
      later: d.later,
      cancel: d.cancel,
      open: () => !!st.wsId && !!st.ui,
      focused: () => !!st.ui && document.activeElement === st.ui.notesArea,
      when: (ms) => NotesLib.shortWhen(ms),
    });
    d.listen("pagehide", () => { if (inlineNotes.dirty()) inlineNotes.save(true); });

    // --- docs API ---

    async function loadDocs(wsId, force) {
      if (!wsId || (!force && st.loading.has(wsId))) return;
      st.loading.add(wsId);
      try {
        const res = await d.call("GET", `/v1/workspaces/${enc(wsId)}/docs`);
        cache.set(wsId, {
          dir: res.dir || "",
          tracked: !!res.tracked,
          docs: Array.isArray(res.docs) ? res.docs : [],
          recent: Array.isArray(res.recent) ? res.recent : [],
          loaded: true,
          error: "",
        });
      } catch (e) {
        const cur = entryOf(wsId);
        cache.set(wsId, { ...cur, loaded: true, error: e.message || "Could not load docs" });
      } finally {
        st.loading.delete(wsId);
      }
      d.changed();
    }

    async function toggleGit(ws, checked) {
      const cur = entryOf(ws.id);
      try {
        const res = await d.call("PUT", `/v1/workspaces/${enc(ws.id)}/docs/settings`, { tracked: checked });
        cache.set(ws.id, Dash.applySettingsUpdate({ ...cur, error: "" }, res));
        await loadDocs(ws.id, true);
      } catch (e) {
        cache.set(ws.id, { ...cur, error: e.message || "Could not update setting" });
        d.changed();
      }
    }

    async function promoteDoc(ws, item, btn) {
      if (btn) btn.disabled = true;
      const cur = entryOf(ws.id);
      try {
        const saved = await d.call("POST", `/v1/workspaces/${enc(ws.id)}/docs/promote`, { sessionId: item.sessionId, path: item.path });
        cache.set(ws.id, Dash.applyPromote({ ...cur, error: "" }, saved, item.path));
        d.changed();
        await loadDocs(ws.id, true);
      } catch (e) {
        cache.set(ws.id, { ...cur, error: e.message || "Could not save document" });
        if (btn) btn.disabled = false;
        d.changed();
      }
    }

    function noteDeleted(wsId, name) {
      const cur = cache.get(wsId);
      if (cur) cache.set(wsId, Dash.applyDelete(cur, name));
      loadDocs(wsId, true);
      d.changed();
    }

    // --- 2-column Dashboard frame ---

    function buildFrame(ws) {
      const box = d.box();
      box.textContent = "";
      const grid = el("div", "dash-grid");
      const left = el("div", "dash-col");
      const right = el("div", "dash-col");

      // Left 1: Docs & Plans
      const docsCard = el("section", "dash-card dash-docs");
      const docsSub = el("span", "dash-sub");
      const gitInput = Object.assign(el("input"), { type: "checkbox", id: "dash-git-toggle" });
      gitInput.onchange = () => toggleGit(ws, gitInput.checked);
      const gitLabel = add(el("label", "dash-git-toggle"), gitInput, document.createTextNode(" Track in git"));
      gitLabel.title = "Store docs in git (docs/) instead of .ccmux/docs/";
      const docsHead = add(el("div", "dash-card-head"), el("h2", "dash-card-title", "Docs & Plans"), docsSub, add(el("div", "dash-card-acts"), gitLabel));
      const docsErr = el("div", "dash-err hidden");
      const docsBody = el("div", "dash-docs-body");
      add(docsCard, docsHead, docsErr, docsBody);

      // Left 2: Notes
      const notesCard = el("section", "dash-card dash-notes");
      const notesStatus = el("span", "dash-notes-status");
      notesStatus.setAttribute("role", "status");
      const notesHead = add(el("div", "dash-card-head"), el("h2", "dash-card-title", "Notes"), el("span", "dash-sub", "Shared scratchpad"), add(el("div", "dash-card-acts"), notesStatus));
      const notesArea = Object.assign(el("textarea", "dash-notes-area"), {
        id: "dash-notes-area", spellcheck: false, placeholder: "Notes for this repo, shared with everyone…",
      });
      notesArea.setAttribute("aria-label", "Repo notes");
      notesArea.addEventListener("input", () => inlineNotes.typed());
      notesArea.addEventListener("blur", () => inlineNotes.flush());
      add(notesCard, notesHead, notesArea);

      // Right 1: Tasks
      const tasksCard = el("section", "dash-card dash-tasks");
      const allBtn = Object.assign(el("button", "dash-btn", "All tasks →"), { type: "button", onclick: () => d.openAllTasks(ws) });
      const tasksHead = add(el("div", "dash-card-head"), el("h2", "dash-card-title", "Tasks"), el("span", "dash-sub", "This repo"), add(el("div", "dash-card-acts"), allBtn));
      const tasksBody = el("div", "dash-tasks-body");
      add(tasksCard, tasksHead, tasksBody);

      // Right 2: To-dos
      const todosCard = el("section", "dash-card dash-todos");
      const todosSub = el("span", "dash-sub");
      const todosHead = add(el("div", "dash-card-head"), el("h2", "dash-card-title", "To-dos"), todosSub);
      const todosBody = el("div", "dash-todos-body");
      add(todosCard, todosHead, todosBody);

      add(left, docsCard, notesCard);
      add(right, tasksCard, todosCard);
      add(grid, left, right);
      add(box, grid);

      return { docsSub, gitInput, docsErr, docsBody, notesStatus, notesArea, tasksBody, todosSub, todosBody, todosCard };
    }

    function drawDocsCard(ws, ui) {
      const data = entryOf(ws.id);
      const repoName = Model.repoName(ws);
      ui.docsSub.textContent = Dash.folderSubtitle(repoName, data.tracked);
      ui.gitInput.checked = data.tracked;
      ui.docsErr.textContent = data.error || "";
      ui.docsErr.classList.toggle("hidden", !data.error);

      ui.docsBody.textContent = "";
      const now = Date.now();
      const openName = d.openDocName();
      if (data.docs.length) {
        const list = el("div", "dash-doc-list");
        for (const doc of data.docs) {
          const meta = Dash.docMeta(doc, now);
          const row = el("button", "dash-doc-row" + (openName === doc.name ? " on" : ""));
          row.type = "button";
          row.dataset.doc = doc.name;
          row.onclick = () => d.openDoc(doc, ws);
          const metaEl = el("div", "dash-doc-meta");
          if (meta.badge) add(metaEl, el("span", "dash-badge" + (meta.badge.cls ? " " + meta.badge.cls : ""), meta.badge.text));
          if (meta.tracked) add(metaEl, el("span", "dash-badge git", "git"));
          add(metaEl, el("span", "", meta.byline));
          add(row, el("span", "dash-doc-ic", "📄"), add(el("span", "dash-doc-info"), el("span", "dash-doc-name", doc.title || doc.name), metaEl));
          add(list, row);
        }
        add(ui.docsBody, list);
      } else {
        add(ui.docsBody, el("div", "dash-empty", data.loaded ? Dash.emptyDocsText(data.tracked) : "Loading docs…"));
      }

      if (data.recent.length) {
        const box = el("div", "dash-promote");
        add(box, el("div", "dash-promote-label", "Recent from sessions (unsaved)"));
        for (const item of data.recent) {
          const row = el("div", "dash-promote-row");
          const nameEl = el("span", "dash-p-name", item.title || item.name);
          nameEl.title = item.path || "";
          const srcEl = el("span", "dash-p-src", Dash.recentMeta(item, now));
          const btn = Object.assign(el("button", "dash-btn", "Save to Docs"), { type: "button" });
          btn.dataset.promote = item.path;
          btn.onclick = () => promoteDoc(ws, item, btn);
          add(box, add(row, nameEl, srcEl, btn));
        }
        add(ui.docsBody, box);
      }
    }

    function drawTasksCard(ws, ui) {
      ui.tasksBody.textContent = "";
      const tasks = d.repoTasks(ws);
      const planner = Dash.plannerOf(d.sessions(), ws.id);
      const repoRow = d.repoRow(ws);
      const sessionIds = new Set(((repoRow && repoRow.threads) || []).map((t) => t.session.id));
      const builders = Tq.builderTasks(tasks, ws.repoPath || "", sessionIds);
      const builderByTask = new Map();
      for (const [sid, t] of builders.entries()) builderByTask.set(t.id, sid);

      if (!planner && !tasks.length) {
        add(ui.tasksBody, el("div", "dash-empty", `No active tasks for ${Model.repoName(ws)}.`));
        return;
      }
      const list = el("div", "dash-task-list");
      if (planner) {
        const pState = Model.stateOf(planner);
        const row = el("div", "dash-task-item" + (pState === "waiting" ? " needs" : ""));
        const openBtn = Object.assign(el("button", "dash-btn", "Open"), { type: "button", onclick: () => d.openSession(planner.id) });
        add(list, add(row, el("span", "dot " + pState), el("span", "dash-task-title", "Planner"), el("span", "dash-sub", Model.stateLabel(pState)), openBtn));
      }
      for (const t of tasks) {
        const needs = Tq.needsPerson(t);
        const builderId = builderByTask.get(t.id);
        const row = el("div", "dash-task-item" + (needs ? " needs" : ""));
        const openBtn = Object.assign(el("button", "dash-btn", "Open"), {
          type: "button",
          onclick: () => (builderId ? d.openSession(builderId) : d.openTask(ws, t)),
        });
        add(list, add(row, el("span", "dot " + (needs ? "waiting" : t.status === "running" || t.status === "merging" ? "running" : "idle")),
          el("span", "dash-task-num", "#" + t.id), el("span", "dash-task-title", t.title),
          el("span", "dash-sub", Tq.statusWord(t.status)), openBtn));
      }
      add(ui.tasksBody, list);
    }

    function draw(ws) {
      if (!ws || ws.agent) { leave(); return; }
      const switched = st.wsId !== ws.id || !st.ui;
      if (switched) {
        if (st.wsId) inlineNotes.flush();
        st.wsId = ws.id;
        st.ui = buildFrame(ws);
        loadDocs(ws.id, true);
        if (!inlineNotes.holds(ws.id)) inlineNotes.load(ws.id, () => st.wsId === ws.id);
      }
      drawDocsCard(ws, st.ui);
      drawTasksCard(ws, st.ui);
      const repoRow = d.repoRow(ws) || { id: ws.id, name: Model.repoName(ws), path: ws.repoPath || "" };
      const sum = d.todo.sidebar.sum(repoRow);
      st.ui.todosSub.textContent = `${sum.open} open`;
      d.todo.mount(st.ui.todosBody, repoRow);
    }

    function leave() {
      if (!st.wsId) return;
      inlineNotes.flush();
      d.todo.unmount();
      st.wsId = "";
      st.ui = null;
      d.box().textContent = "";
    }

    function focusTodos() {
      if (!st.ui) return;
      if (st.ui.todosCard && st.ui.todosCard.scrollIntoView) st.ui.todosCard.scrollIntoView({ behavior: "smooth", block: "nearest" });
      d.todo.focusInput();
    }

    // --- + Co-worker modal ---

    const modalOpen = () => !d.overlay().classList.contains("hidden");

    function closeCoworker() {
      if (!modalOpen()) return;
      st.cwWs = null;
      d.overlay().classList.add("hidden");
    }

    function openCoworker(ws) {
      if (!ws || ws.agent) return;
      st.cwWs = ws;
      const mine = (d.sessions() || []).filter((s) => s.workspaceId === ws.id && s.state !== "done");
      const init = Dash.defaultCoworkerForm(mine, d.sdks());
      const sheet = d.sheet();
      sheet.textContent = "";

      const head = el("div", "sheet-head");
      const title = el("h2", "sheet-title", `Add co-worker to ${Model.repoName(ws)}`);
      const x = Object.assign(el("button", "sheet-close", "✕"), { type: "button", title: "Close", onclick: closeCoworker });
      x.setAttribute("aria-label", "Close");
      add(head, title, x);

      const form = el("form", "sheet-body cw-form");
      const intro = el("p", "cw-intro", "Runs in the same repo folder alongside your other sessions. Real code changes still go to Tasks.");

      const nameIn = Object.assign(el("input", "nr-input"), { id: "cw-name", type: "text", value: init.name, placeholder: "e.g. agy, claude-2, reviewer", maxLength: 60 });
      const nameField = add(el("label", "cw-field"), el("span", "", "Name"), nameIn);

      const sdkSel = el("select", "nr-select");
      sdkSel.id = "cw-sdk";
      for (const o of init.sdks) add(sdkSel, Object.assign(el("option", "", o.label), { value: o.value }));
      sdkSel.value = init.sdk;
      const sdkField = add(el("label", "cw-field"), el("span", "", "Harness"), sdkSel);

      const modelSel = el("select", "nr-select");
      modelSel.id = "cw-model";
      const fillModels = (sdk) => {
        const mv = Model.modelView({ sdk, model: Model.defaultModelForSDK(sdk, d.sdks()) }, null, d.sdks());
        modelSel.textContent = "";
        for (const o of mv.options) add(modelSel, Object.assign(el("option", "", o.label), { value: o.value }));
        modelSel.value = mv.wanted;
      };
      fillModels(init.sdk);
      sdkSel.onchange = () => {
        fillModels(sdkSel.value);
        if (!nameIn.dataset.edited) {
          nameIn.value = sdkSel.value === "antigravity" && init.name === "agy" ? "agy" : "";
        }
      };
      nameIn.oninput = () => { nameIn.dataset.edited = "1"; };
      const modelField = add(el("label", "cw-field"), el("span", "", "Model"), modelSel);

      const err = el("div", "cw-error hidden");
      err.id = "cw-error";

      const cancel = Object.assign(el("button", "plain", "Cancel"), { type: "button", onclick: closeCoworker });
      const submit = Object.assign(el("button", "primary", "Start co-worker"), { type: "submit", id: "cw-submit" });
      const foot = add(el("div", "cw-foot"), cancel, submit);

      form.onsubmit = async (e) => {
        e.preventDefault();
        submit.disabled = true;
        err.classList.add("hidden");
        const name = nameIn.value.trim();
        const body = {
          workspaceId: ws.id,
          cwd: ws.repoPath,
          kind: "coworker",
          name,
          title: name,
          sdk: sdkSel.value,
          model: modelSel.value,
        };
        try {
          const made = await d.call("POST", "/v1/sessions", body);
          closeCoworker();
          d.onCoworkerCreated(made);
        } catch (ex) {
          err.textContent = ex.message || "Could not start co-worker";
          err.classList.remove("hidden");
          submit.disabled = false;
        }
      };

      add(form, intro, nameField, sdkField, modelField, err, foot);
      add(sheet, head, form);
      d.overlay().classList.remove("hidden");
      nameIn.focus();
    }

    let downOnDim = false;
    d.overlay().onpointerdown = (e) => { downOnDim = e.target === d.overlay(); };
    d.overlay().onclick = (e) => { if (e.target === d.overlay() && downOnDim) closeCoworker(); downOnDim = false; };

    const escape = () => { if (!modalOpen()) return false; closeCoworker(); return true; };

    return {
      draw, leave, focusTodos, loadDocs, hasLoaded: (wsId) => cache.has(wsId), noteDeleted, docCount, trackedOf,
      remoteNotes: (id) => inlineNotes.remote(id),
      openCoworker, closeCoworker, escape,
    };
  }

  window.ccmuxThreadDashCtl = { create };
})();
