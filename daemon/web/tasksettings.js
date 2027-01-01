// tasksettings.js: the Settings window's Tasks tab: the most queued tasks
// built at once across every window (GET/PUT /v1/settings taskSlotsTotal,
// 0 for no limit), the builder mode (taskBuilderSdk: "filer", Same as the
// filer; "claude", "antigravity", "opencode" or "codex"), and per-SDK
// default Normal/Hard builder models (taskBuilderModels). Each window's own
// slot cap sits in its Tasks header (tasks.js); this cap holds on top of
// those. Loads after settingsmodal.js, which gives it its tab, and dom.js,
// whose $ it uses.
(function (root) {
  "use strict";

  const MAX = 6;
  const SDKS = [
    { value: "filer", label: "Same as the filer" },
    { value: "claude", label: "Always Claude" },
    { value: "antigravity", label: "Always Antigravity" },
    { value: "opencode", label: "Always OpenCode" },
    { value: "codex", label: "Always Codex" },
  ];
  const MODEL_ORDER = ["claude", "antigravity", "opencode", "codex"];
  const MODEL_DEFAULTS = {
    claude: { label: "Claude", normal: "opus", hard: "fable" },
    antigravity: { label: "Antigravity", normal: "gemini-4-neon", hard: "gemini-4-neon" },
    opencode: { label: "OpenCode", normal: "harness default", hard: "harness default" },
    codex: { label: "Codex", normal: "harness default", hard: "harness default" },
  };
  const escHtml = (s) => String(s == null ? "" : s)
    .replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");

  // capChoices is the picker for a cap of n: No limit (0) to MAX. No number
  // from the daemon (a failed read) means no picker, never a guessed one a
  // save would then write back.
  function capChoices(n) {
    if (typeof n !== "number") return [];
    const out = [];
    for (let v = 0; v <= MAX; v++) {
      out.push({ value: v, label: v === 0 ? "No limit" : `${v} at a time`, selected: v === n });
    }
    return out;
  }

  // sdkChoices is the builder mode picker for current ("filer", "claude",
  // "antigravity", "opencode" or "codex"). Same as the filer is always
  // offered; when the daemon lists host SDKs, an Always choice is offered
  // only for an available SDK (or the current choice).
  function sdkChoices(current, sdks) {
    if (typeof current !== "string" || !current) return [];
    const avail = Array.isArray(sdks) && sdks.length
      ? new Set(sdks.filter((s) => s.available || s.id === current).map((s) => s.id).concat("filer"))
      : null;
    return SDKS.filter((s) => !avail || avail.has(s.value)).map((s) => ({
      value: s.value, label: s.label, selected: s.value === current,
    }));
  }

  // modelRows builds the per-SDK Normal/Hard default model rows. Fail-closed:
  // when saved is missing (not an object), returns [] so nothing renders or
  // overwrites settings with blank values.
  function modelRows(saved, sdks) {
    if (!saved || typeof saved !== "object" || Array.isArray(saved)) return [];
    const byId = new Map((Array.isArray(sdks) ? sdks : []).map((s) => [s.id, s]));
    const hasList = byId.size > 0;
    const out = [];
    for (const id of MODEL_ORDER) {
      const cur = saved[id] || {};
      const normal = typeof cur.normal === "string" ? cur.normal : "";
      const hard = typeof cur.hard === "string" ? cur.hard : "";
      const info = byId.get(id);
      if (hasList && !(info && info.available) && !normal && !hard) continue;
      const meta = MODEL_DEFAULTS[id];
      const suggestions = (info && Array.isArray(info.models) ? info.models : [])
        .map((m) => ({ value: m.value || m.model || "", name: m.name || "" }))
        .filter((m) => m.value);
      out.push({
        id,
        label: (info && info.name) || meta.label,
        normal,
        hard,
        normalPlaceholder: meta.normal,
        hardPlaceholder: meta.hard,
        suggestions,
      });
    }
    return out;
  }

  const api = { capChoices, sdkChoices, modelRows, MAX };
  if (typeof module !== "undefined" && module.exports) { module.exports = api; return; }
  root.ccmuxTaskSettings = api;

  root.ccmuxSettings.addTab({
    page: "tasks", label: "Tasks", opened: load,
    html:
      `<label class="setting-label" for="task-cap">Running at once, all windows</label>` +
      `<select id="task-cap" class="setting-input"></select>` +
      `<p id="task-cap-state" class="hint setting-hint"></p>` +
      `<label class="setting-label" for="task-sdk">Builder SDK</label>` +
      `<select id="task-sdk" class="setting-input"></select>` +
      `<p id="task-sdk-state" class="hint setting-hint"></p>` +
      `<label class="setting-label">Default builder models</label>` +
      `<div id="task-models" class="rules-list"></div>` +
      `<p id="task-models-state" class="hint setting-hint"></p>`,
  });
  const sel = $("task-cap"), note = $("task-cap-state");
  const sdkSel = $("task-sdk"), sdkNote = $("task-sdk-state");
  const modelsBox = $("task-models"), modelsNote = $("task-models-state");
  let hostSDKs = null;
  let savedModels = null;

  function drawCap(n) {
    const choices = capChoices(n);
    sel.innerHTML = choices.map((c) => `<option value="${c.value}"${c.selected ? " selected" : ""}>${c.label}</option>`).join("");
    sel.disabled = !choices.length;
  }

  function drawSDK(sdk) {
    const choices = sdkChoices(sdk, hostSDKs);
    sdkSel.innerHTML = choices.map((c) => `<option value="${c.value}"${c.selected ? " selected" : ""}>${c.label}</option>`).join("");
    sdkSel.disabled = choices.length < 2;
  }

  function drawModels(models) {
    savedModels = models && typeof models === "object" && !Array.isArray(models) ? models : null;
    const rows = modelRows(savedModels, hostSDKs);
    modelsBox.innerHTML = rows.map((r) => {
      const listId = `task-models-list-${r.id}`;
      const listAttr = r.suggestions.length ? ` list="${escHtml(listId)}"` : "";
      const datalist = r.suggestions.length
        ? `<datalist id="${escHtml(listId)}">${r.suggestions.map((m) =>
          `<option value="${escHtml(m.value)}">${m.name && m.name !== m.value ? escHtml(m.name) : ""}</option>`).join("")}</datalist>`
        : "";
      return `<div class="entry-card" data-sdk="${escHtml(r.id)}">` +
        `<div class="entry-line"><span class="entry-label">${escHtml(r.label)}</span></div>` +
        `<div class="entry-line">` +
        `<span class="entry-label">Normal</span>` +
        `<input type="text" class="setting-input grow" data-sdk="${escHtml(r.id)}" data-tier="normal"${listAttr} value="${escHtml(r.normal)}" placeholder="${escHtml(r.normalPlaceholder)}" autocomplete="off">` +
        `<span class="entry-label">Hard</span>` +
        `<input type="text" class="setting-input grow" data-sdk="${escHtml(r.id)}" data-tier="hard"${listAttr} value="${escHtml(r.hard)}" placeholder="${escHtml(r.hardPlaceholder)}" autocomplete="off">` +
        `</div>${datalist}</div>`;
    }).join("");
  }

  const HINTS = {
    filer: "A part with no SDK of its own builds on the SDK of the session that filed it.",
    claude: "Every part with no SDK of its own builds on Claude, whoever filed it.",
    antigravity: "Every part with no SDK of its own builds on Antigravity, whoever filed it. Use it when Claude is rate-limited.",
    opencode: "Every part with no SDK of its own builds on OpenCode, whoever filed it.",
    codex: "Every part with no SDK of its own builds on Codex, whoever filed it.",
  };
  function sdkHint(mode) {
    return HINTS[mode] || `Unknown builder mode: ${mode}.`;
  }

  async function readHostSDKs(kr) {
    hostSDKs = null;
    if (!kr) { console.warn("settings: /v1/sdks request failed"); return false; }
    if (!kr.ok) { console.warn(`settings: /v1/sdks returned HTTP ${kr.status}`); return false; }
    try {
      hostSDKs = (await kr.json()).sdks || null;
      return true;
    } catch (e) {
      console.warn("settings: /v1/sdks returned invalid JSON:", e);
      return false;
    }
  }

  async function load() {
    try {
      const [sr, kr] = await Promise.all([fetch("/v1/settings"), fetch("/v1/sdks").catch(() => null)]);
      if (!sr.ok) throw new Error((await sr.json().catch(() => ({}))).error || `HTTP ${sr.status}`);
      const sdksOk = await readHostSDKs(kr);
      const data = await sr.json();
      drawCap(data.taskSlotsTotal);
      note.textContent = "On top of each window's own number (its Tasks header). A task starts only where both have room.";
      drawSDK(data.taskBuilderSdk);
      sdkNote.textContent = !data.taskBuilderSdk
        ? "This daemon did not report a builder SDK mode."
        : sdkHint(data.taskBuilderSdk) + (sdksOk ? "" : " (Host SDK list could not be read.)");
      drawModels(data.taskBuilderModels);
      modelsNote.textContent = savedModels
        ? "Leave blank to use each SDK's built-in or harness default. Saves on blur."
        : "This daemon did not report default builder models.";
    } catch (e) {
      drawCap(undefined);
      drawSDK(undefined);
      drawModels(undefined);
      note.textContent = "Couldn't read the setting: " + e.message;
      sdkNote.textContent = "";
      modelsNote.textContent = "";
    }
  }

  sel.addEventListener("change", async () => {
    const n = Number(sel.value);
    try {
      const r = await fetch("/v1/settings", {
        method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ taskSlotsTotal: n }),
      });
      if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || `HTTP ${r.status}`);
      drawCap((await r.json()).taskSlotsTotal);
      note.textContent = n === 0 ? "No limit across windows." : `Up to ${n} at a time across every window.`;
    } catch (e) {
      await load();
      note.textContent = "Couldn't save: " + e.message;
    }
  });

  sdkSel.addEventListener("change", async () => {
    const sdk = sdkSel.value;
    try {
      const r = await fetch("/v1/settings", {
        method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ taskBuilderSdk: sdk }),
      });
      if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || `HTTP ${r.status}`);
      const saved = (await r.json()).taskBuilderSdk;
      if (!saved) throw new Error("daemon did not confirm taskBuilderSdk");
      drawSDK(saved);
      sdkNote.textContent = sdkHint(saved);
    } catch (e) {
      await load();
      sdkNote.textContent = "Couldn't save: " + e.message;
    }
  });

  modelsBox.addEventListener("change", async (e) => {
    const el = e && e.target;
    if (!savedModels || !el || !el.dataset || !el.dataset.sdk || !el.dataset.tier) return;
    const next = {};
    for (const [k, v] of Object.entries(savedModels)) {
      if (v && (v.normal || v.hard)) next[k] = { normal: v.normal || "", hard: v.hard || "" };
    }
    const sdk = el.dataset.sdk;
    const cur = next[sdk] || { normal: "", hard: "" };
    cur[el.dataset.tier] = String(el.value || "").trim();
    if (cur.normal || cur.hard) next[sdk] = cur;
    else delete next[sdk];
    try {
      const r = await fetch("/v1/settings", {
        method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ taskBuilderModels: next }),
      });
      if (!r.ok) throw new Error((await r.json().catch(() => ({}))).error || `HTTP ${r.status}`);
      const confirmed = (await r.json()).taskBuilderModels;
      if (!confirmed || typeof confirmed !== "object" || Array.isArray(confirmed)) {
        throw new Error("daemon did not confirm taskBuilderModels");
      }
      drawModels(confirmed);
      modelsNote.textContent = "Saved.";
    } catch (err) {
      await load();
      modelsNote.textContent = "Couldn't save: " + err.message;
    }
  });
})(typeof window !== "undefined" ? window : this);
