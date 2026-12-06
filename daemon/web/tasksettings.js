// tasksettings.js: the Settings window's Tasks tab: the most queued tasks
// built at once across every window (GET/PUT /v1/settings taskSlotsTotal,
// 0 for no limit) and the default Builder SDK (taskBuilderSdk: "claude" or
// "antigravity"). Each window's own slot cap sits in its Tasks header
// (tasks.js); this cap holds on top of those. Loads after settingsmodal.js,
// which gives it its tab, and dom.js, whose $ it uses.
(function (root) {
  "use strict";

  const MAX = 6;
  const SDKS = [{ value: "claude", label: "Claude" }, { value: "antigravity", label: "Antigravity" }];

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

  // sdkChoices is the Builder SDK picker for current ("claude" or
  // "antigravity"). When the daemon lists host SDKs, only available ones
  // (plus the current choice) are offered.
  function sdkChoices(current, sdks) {
    if (typeof current !== "string" || !current) return [];
    const avail = Array.isArray(sdks) && sdks.length
      ? new Set(sdks.filter((s) => s.available || s.id === current).map((s) => s.id))
      : null;
    return SDKS.filter((s) => !avail || avail.has(s.value)).map((s) => ({
      value: s.value, label: s.label, selected: s.value === current,
    }));
  }

  const api = { capChoices, sdkChoices, MAX };
  if (typeof module !== "undefined" && module.exports) { module.exports = api; return; }
  root.ccmuxTaskSettings = api;

  root.ccmuxSettings.addTab({
    page: "tasks", label: "Tasks", opened: load,
    html:
      `<label class="setting-label" for="task-cap">Running at once, all windows</label>` +
      `<select id="task-cap" class="setting-input"></select>` +
      `<p id="task-cap-state" class="hint setting-hint"></p>` +
      `<label class="setting-label" for="task-sdk">Default builder SDK</label>` +
      `<select id="task-sdk" class="setting-input"></select>` +
      `<p id="task-sdk-state" class="hint setting-hint"></p>`,
  });
  const sel = $("task-cap"), note = $("task-cap-state");
  const sdkSel = $("task-sdk"), sdkNote = $("task-sdk-state");
  let hostSDKs = null;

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

  function sdkHint(sdk) {
    return sdk === "antigravity"
      ? "Waiting and new tasks with no SDK of their own start on Antigravity (Gemini 4 Neon)."
      : "Waiting and new tasks with no SDK of their own start on Claude (Opus / Fable). Switch to Antigravity when Claude is rate-limited.";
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
        ? "This daemon did not report a default builder SDK."
        : sdkHint(data.taskBuilderSdk) + (sdksOk ? "" : " (Host SDK list could not be read.)");
    } catch (e) {
      drawCap(undefined);
      drawSDK(undefined);
      note.textContent = "Couldn't read the setting: " + e.message;
      sdkNote.textContent = "";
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
})(typeof window !== "undefined" ? window : this);
