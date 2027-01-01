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
  // todo, openAllTodos(ws), openAllTasks(ws), openTask(ws, task), openSession(id),
  // openDoc(doc, ws), openDocName(), onCoworkerCreated(sess), changed(),
  // dev: the repo's dev server line (threaddevserverctl.js) }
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
      // The repo's dev server, one compact line above the cards
      // (threaddevserverctl.js).
      const devBox = el("section", "dash-card dash-dev");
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

      const setCardClickable = (card, label, onOpen) => {
        card.classList.toggle("clickable", !!onOpen);
        if (!onOpen) {
          if (card.removeAttribute) {
            card.removeAttribute("role");
            card.removeAttribute("tabindex");
            card.removeAttribute("aria-label");
          }
          card.onclick = null;
          card.onkeydown = null;
          return;
        }
        card.setAttribute("role", "button");
        card.setAttribute("tabindex", "0");
        card.setAttribute("aria-label", label);
        card.onclick = () => onOpen();
        card.onkeydown = (e) => {
          if (e.target === card && (e.key === "Enter" || e.key === " ")) {
            e.preventDefault();
            onOpen();
          }
        };
      };

      // Right 1: Tasks (compact 1-2 line summary card)
      const tasksCard = el("section", "dash-card dash-tasks");
      const tasksSub = el("span", "dash-sub");
      const openTasksBtn = Object.assign(el("button", "dash-btn", "Open →"), {
        type: "button",
        onclick: (e) => { if (e && e.stopPropagation) e.stopPropagation(); d.openAllTasks(ws); },
      });
      const tasksHead = add(el("div", "dash-card-head"), el("h2", "dash-card-title", "Tasks"), tasksSub, add(el("div", "dash-card-acts"), openTasksBtn));
      const tasksBody = el("div", "dash-tasks-body");
      add(tasksCard, tasksHead, tasksBody);

      // Right 2: To-dos (compact 1-2 line summary card)
      const todosCard = el("section", "dash-card dash-todos clickable");
      const todosSub = el("span", "dash-sub");
      const openTodosBtn = Object.assign(el("button", "dash-btn", "Open →"), {
        type: "button",
        onclick: (e) => { if (e && e.stopPropagation) e.stopPropagation(); d.openAllTodos(ws); },
      });
      const todosHead = add(el("div", "dash-card-head"), el("h2", "dash-card-title", "To-dos"), todosSub, add(el("div", "dash-card-acts"), openTodosBtn));
      const todosBody = el("div", "dash-todos-body");
      add(todosCard, todosHead, todosBody);
      setCardClickable(todosCard, "Open To-dos", () => d.openAllTodos(ws));

      add(left, docsCard, notesCard);
      add(right, tasksCard, todosCard);
      add(grid, left, right);
      add(box, devBox, grid);

      return { devBox, docsSub, gitInput, docsErr, docsBody, notesStatus, notesArea, tasksSub, openTasksBtn, tasksBody, tasksCard, setCardClickable, todosSub, todosBody, todosCard };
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
      const hasGroup = !!d.groupOf(ws);
      ui.openTasksBtn.classList.toggle("hidden", !hasGroup);
      ui.setCardClickable(ui.tasksCard, "Open Tasks", hasGroup ? () => d.openAllTasks(ws) : null);
      const tasks = d.repoTasks(ws);
      const planner = Dash.plannerOf(d.sessions(), ws.id);
      const repoRow = d.repoRow(ws);
      const sessionIds = new Set(((repoRow && repoRow.threads) || []).map((t) => t.session.id));
      const builders = Tq.builderTasks(tasks, ws.repoPath || "", sessionIds);
      const builderByTask = new Map();
      for (const [sid, t] of builders.entries()) builderByTask.set(t.id, sid);

      const prev = Dash.taskPreview(tasks, planner, 2);
      ui.tasksSub.textContent = hasGroup || prev.rows.length ? prev.sub : "Not in a group";
      if (!prev.rows.length) {
        const empty = hasGroup ? `No active tasks for ${Model.repoName(ws)}.` : "Move this repo to a group to use Tasks.";
        add(ui.tasksBody, el("div", "dash-empty", empty));
        return;
      }
      const list = el("div", "dash-preview-list");
      for (const r of prev.rows) {
        const row = el("button", "dash-preview-row dash-task-row" + (r.needs ? " needs" : ""));
        row.type = "button";
        row.onclick = (e) => {
          if (e && e.stopPropagation) e.stopPropagation();
          if (r.kind === "planner") { d.openSession(r.id); return; }
          const bid = builderByTask.get(r.id);
          if (bid) d.openSession(bid); else d.openTask(ws, r.task);
        };
        add(list, add(row,
          el("span", "dot " + r.state),
          r.kind === "task" ? el("span", "dash-preview-num", "#" + r.id) : null,
          el("span", "dash-preview-text", r.title),
          el("span", "dash-preview-meta", r.statusText),
        ));
      }
      add(ui.tasksBody, list);
      if (prev.more > 0) add(ui.tasksBody, el("div", "dash-more", `+ ${prev.more} more`));
    }

    function drawTodosCard(ws, ui) {
      ui.todosBody.textContent = "";
      const repoRow = d.repoRow(ws) || { id: ws.id, name: Model.repoName(ws), path: ws.repoPath || "" };
      const err = d.todo.error ? d.todo.error() : "";
      const sum = d.todo.sidebar.sum(repoRow);
      const items = d.todo.items ? d.todo.items(repoRow) : [];
      const prev = Dash.todoPreview(items, sum, 2);
      ui.todosSub.textContent = err && !prev.rows.length ? "Unavailable" : prev.sub;
      if (err) add(ui.todosBody, el("div", "dash-err", "Couldn't read to-dos: " + err));
      if (!prev.rows.length) {
        if (!err) add(ui.todosBody, el("div", "dash-empty", "Nothing waiting on this repo."));
        return;
      }
      const list = el("div", "dash-preview-list");
      for (const r of prev.rows) {
        const row = el("div", "dash-preview-row dash-todo-row");
        add(list, add(row,
          el("span", "dash-udot u-" + r.urgency),
          el("span", "dash-preview-text", r.text),
          r.status !== "open" ? el("span", "dash-preview-meta", r.status) : null,
        ));
      }
      add(ui.todosBody, list);
      if (prev.more > 0) add(ui.todosBody, el("div", "dash-more", `+ ${prev.more} more`));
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
      if (d.dev) d.dev.draw(ws, st.ui.devBox);
      drawDocsCard(ws, st.ui);
      drawTasksCard(ws, st.ui);
      drawTodosCard(ws, st.ui);
    }

    function leave() {
      if (!st.wsId) return;
      inlineNotes.flush();
      st.wsId = "";
      st.ui = null;
      d.box().textContent = "";
    }

    // --- + Co-worker modal ---

    const modalOpen = () => !d.overlay().classList.contains("hidden");

    function closeCoworker() {
      if (!modalOpen()) return;
      st.cwWs = null;
      d.overlay().classList.add("hidden");
    }

    // renderGroupedModels populates select with filtered/grouped model options
    // and keeps preferredValue selected when it still matches.
    function renderGroupedModels(select, allOptions, query, preferredValue) {
      const groups = Model.filterModelGroups(allOptions, query);
      select.textContent = "";
      let firstVal = "";
      let hasMatch = false;
      let hasPreferred = false;
      for (const g of groups) {
        const target = g.provider ? add(select, Object.assign(el("optgroup"), { label: g.provider })) : select;
        for (const o of g.options) {
          if (!hasMatch) { firstVal = o.value; hasMatch = true; }
          if (o.value === preferredValue) hasPreferred = true;
          add(target, Object.assign(el("option", "", o.label), { value: o.value }));
        }
      }
      if (!hasMatch) {
        add(select, Object.assign(el("option", "", "No matching models"), { value: "", disabled: true }));
        select.value = "";
        return;
      }
      select.value = hasPreferred ? preferredValue : firstVal;
    }

    function buildCoworkerAccountField(allAccounts, initSDK) {
      const acctSel = el("select", "nr-select");
      acctSel.id = "cw-account";
      const acctLbl = el("label", "", "Account");
      acctLbl.setAttribute("for", "cw-account");
      const field = add(el("div", "cw-field"), acctLbl, acctSel);
      field.id = "cw-account-field";
      let visible = [];
      const syncVisibility = (sdk) => {
        const norm = Model.normalizeSDK(sdk);
        visible = Model.accountsForSDK(norm, allAccounts);
        const show = norm === "claude" ? Model.hasCustomAccounts(visible) : visible.length > 0;
        acctSel.textContent = "";
        const defLabel = norm === "claude" ? "Default (Claude pool)" : "Default (native auth)";
        add(acctSel, Object.assign(el("option", "", defLabel), { value: "" }));
        for (const a of visible) add(acctSel, Object.assign(el("option", "", Model.accountLabel(a)), { value: a.name }));
        acctSel.value = "";
        field.classList.toggle("hidden", !show);
      };
      syncVisibility(initSDK);
      const selected = () => visible.find((a) => a.name === acctSel.value) || null;
      return { field, acctSel, syncVisibility, selected };
    }

    function buildCoworkerModelField(initSDK) {
      const modelFilter = Object.assign(el("input", "nr-input cw-model-filter hidden"), {
        id: "cw-model-filter",
        type: "search",
        placeholder: "Filter models (e.g. deepseek, free, openai)…",
      });
      modelFilter.setAttribute("aria-label", "Filter models");
      const modelSel = el("select", "nr-select");
      modelSel.id = "cw-model";
      const modelCustom = Object.assign(el("input", "nr-input cw-model-custom hidden"), {
        id: "cw-model-custom",
        type: "text",
        placeholder: "Or type a model ID (optional)",
      });
      modelCustom.setAttribute("aria-label", "Custom model ID");
      let allModels = [];
      let wantedModel = "";
      let fetchGen = 0;

      const drawModels = (preferred) => {
        if (allModels.length > Model.MODEL_FILTER_THRESHOLD) {
          renderGroupedModels(modelSel, allModels, modelFilter.value, preferred);
          return;
        }
        modelSel.textContent = "";
        for (const o of allModels) add(modelSel, Object.assign(el("option", "", o.label), { value: o.value }));
        modelSel.value = preferred;
      };

      const applyOptions = (options, wanted) => {
        allModels = options;
        wantedModel = wanted;
        modelFilter.value = "";
        modelFilter.classList.toggle("hidden", allModels.length <= Model.MODEL_FILTER_THRESHOLD);
        drawModels(wantedModel);
      };

      const fillAccountModels = (acct, gen) => {
        modelCustom.value = "";
        modelCustom.classList.remove("hidden");
        applyOptions(Model.accountModelOptions([], ""), "");
        d.call("GET", `/v1/llm/accounts/${enc(acct.name)}/models`).then((res) => {
          if (gen !== fetchGen || !modalOpen()) return;
          applyOptions(Model.accountModelOptions(res && res.models, ""), "");
        }, () => {});
      };

      const fillModels = (sdk, acct) => {
        const gen = ++fetchGen;
        if (Model.accountUsesProviderModels(sdk, acct)) {
          fillAccountModels(acct, gen);
          return;
        }
        modelCustom.value = "";
        modelCustom.classList.add("hidden");
        const mv = Model.modelView({ sdk, model: Model.defaultModelForSDK(sdk, d.sdks()) }, null, d.sdks());
        applyOptions(mv.options, mv.wanted);
      };
      fillModels(initSDK, null);
      modelFilter.oninput = () => drawModels(modelSel.value || wantedModel);
      const modelLbl = el("label", "", "Model");
      modelLbl.setAttribute("for", "cw-model");
      return { field: add(el("div", "cw-field"), modelLbl, modelFilter, modelSel, modelCustom), modelSel, modelCustom, fillModels };
    }

    async function submitCoworker(ws, fields, err, submit) {
      submit.disabled = true;
      err.classList.add("hidden");
      const name = fields.nameIn.value.trim();
      const custom = fields.modelCustom && !fields.modelCustom.classList.contains("hidden") ? fields.modelCustom.value.trim() : "";
      const body = {
        workspaceId: ws.id, cwd: ws.repoPath, kind: "coworker",
        name, title: name, sdk: fields.sdkSel.value, model: custom || fields.modelSel.value,
      };
      if (Model.supportsLLMAccount(fields.sdkSel.value) && fields.acctSel && fields.acctSel.value) {
        body.llmAccount = fields.acctSel.value;
      }
      try {
        const made = await d.call("POST", "/v1/sessions", body);
        closeCoworker();
        d.onCoworkerCreated(made);
      } catch (ex) {
        err.textContent = ex.message || "Could not start co-worker";
        err.classList.remove("hidden");
        submit.disabled = false;
      }
    }

    function coworkerFields(init, accounts, mine) {
      const nameIn = Object.assign(el("input", "nr-input"), { id: "cw-name", type: "text", value: init.name, placeholder: "e.g. agy, codex, opencode, reviewer", maxLength: 60 });
      const nameField = add(el("label", "cw-field"), el("span", "", "Name"), nameIn);
      const sdkSel = el("select", "nr-select");
      sdkSel.id = "cw-sdk";
      for (const o of init.sdks) add(sdkSel, Object.assign(el("option", "", o.label), { value: o.value }));
      sdkSel.value = init.sdk;
      const sdkField = add(el("label", "cw-field"), el("span", "", "Harness"), sdkSel);
      const acct = buildCoworkerAccountField(accounts, init.sdk);
      const mod = buildCoworkerModelField(init.sdk);
      const syncPickers = () => {
        const picked = acct.selected();
        mod.fillModels(sdkSel.value, picked);
        if (!nameIn.dataset.edited) {
          const suggestAcct = picked && Model.accountUsesProviderModels(sdkSel.value, picked) ? picked.name : "";
          nameIn.value = Dash.suggestedCoworkerName(sdkSel.value, mine, suggestAcct);
        }
      };
      sdkSel.onchange = () => { acct.syncVisibility(sdkSel.value); syncPickers(); };
      acct.acctSel.onchange = syncPickers;
      nameIn.oninput = () => { nameIn.dataset.edited = "1"; };
      return {
        nodes: [nameField, sdkField, acct.field, mod.field],
        controls: { nameIn, sdkSel, acctSel: acct.acctSel, modelSel: mod.modelSel, modelCustom: mod.modelCustom },
      };
    }

    function openCoworker(ws) {
      if (!ws || ws.agent) return;
      st.cwWs = ws;
      const mine = (d.sessions() || []).filter((s) => s.workspaceId === ws.id && s.state !== "done");
      const init = Dash.defaultCoworkerForm(mine, d.sdks());
      const accounts = d.accounts ? d.accounts() : [];
      const sheet = d.sheet();
      sheet.textContent = "";

      const head = el("div", "sheet-head");
      const x = Object.assign(el("button", "sheet-close", "✕"), { type: "button", title: "Close", onclick: closeCoworker });
      x.setAttribute("aria-label", "Close");
      add(head, el("h2", "sheet-title", `Add co-worker to ${Model.repoName(ws)}`), x);

      const form = el("form", "sheet-body cw-form");
      const intro = el("p", "cw-intro", "Runs in the same repo folder alongside your other sessions. Real code changes still go to Tasks.");
      const fields = coworkerFields(init, accounts, mine);
      const err = Object.assign(el("div", "cw-error hidden"), { id: "cw-error" });
      const cancel = Object.assign(el("button", "plain", "Cancel"), { type: "button", onclick: closeCoworker });
      const submit = Object.assign(el("button", "primary", "Start co-worker"), { type: "submit", id: "cw-submit" });
      form.onsubmit = (e) => {
        e.preventDefault();
        submitCoworker(ws, fields.controls, err, submit);
      };

      add(form, intro, ...fields.nodes, err, add(el("div", "cw-foot"), cancel, submit));
      add(sheet, head, form);
      d.overlay().classList.remove("hidden");
      fields.controls.nameIn.focus();
    }

    let downOnDim = false;
    d.overlay().onpointerdown = (e) => { downOnDim = e.target === d.overlay(); };
    d.overlay().onclick = (e) => { if (e.target === d.overlay() && downOnDim) closeCoworker(); downOnDim = false; };

    const escape = () => { if (!modalOpen()) return false; closeCoworker(); return true; };

    return {
      draw, leave, loadDocs, hasLoaded: (wsId) => cache.has(wsId), noteDeleted, docCount, trackedOf,
      remoteNotes: (id) => inlineNotes.remote(id),
      openCoworker, closeCoworker, escape,
    };
  }

  window.ccmuxThreadDashCtl = { create };
})();
