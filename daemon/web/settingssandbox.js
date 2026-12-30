// settingssandbox.js: the Settings window's Sandbox tab (GET/PUT
// /v1/sandbox, POST /v1/sandbox/check). Two things live here: the caps every
// session and job service runs under (memory, CPU, processes, a job's
// hours), and whether task and thread work is walled into its worktree.
// Under them, what this host allows, with the command that fixes what it
// lacks. The bounds are the daemon's (walls.Settings.Validate): a value it
// refuses comes back as its own sentence. Loads after settingsmodal.js,
// which gives it its tab, and dom.js, whose $ it uses.
(function (root) {
  "use strict";

  // hostLines is what the host allows, one line each, worst news in plain
  // words: {ok, text}. No host (a failed read) is no lines.
  function hostLines(host) {
    if (!host || typeof host !== "object") return [];
    const why = (text) => (text ? ": " + text : "");
    return [
      { ok: !!host.caps, text: host.caps ? "Caps work: memory, CPU and process limits hold." : "Caps do not hold" + why(host.capsWhy) },
      { ok: !!host.walls, text: host.walls ? "Walls work: a trial unit ran behind them." : "Walls do not work here" + why(host.wallsWhy) },
      { ok: !!host.srt, text: host.srt ? "srt sandbox wrapper is ready." : "srt sandbox wrapper is not ready" + why(host.srtWhy) },
      { ok: !!host.bwrap, text: host.bwrap ? "bubblewrap works (the srt sandbox needs it)." : "bubblewrap does not work" + why(host.bwrapWhy) },
      { ok: !!host.socat, text: host.socat ? "socat is installed (the srt sandbox needs it)." : "socat is not installed." },
    ];
  }

  // extraPaths reads the folders box: one per line, blanks dropped.
  function extraPaths(text) {
    return String(text || "").split("\n").map((l) => l.trim()).filter(Boolean);
  }

  // formSettings is the form as the daemon takes it. A number box that
  // holds no number is sent as 0, which the daemon refuses with the bounds.
  function formSettings(f) {
    const n = (v) => (Number.isFinite(Number(v)) && String(v).trim() !== "" ? Math.trunc(Number(v)) : 0);
    return {
      on: !!f.on, shellBox: !!f.shellBox,
      memoryPercent: n(f.memoryPercent), cpuCores: n(f.cpuCores), tasksMax: n(f.tasksMax), jobHours: n(f.jobHours),
      extraWrite: extraPaths(f.extraWrite),
    };
  }

  // verdict is the one line under the switch: what happens to sessions,
  // co-workers, and task builders as things stand.
  function verdict(settings, host) {
    if (!settings || !host) return "";
    if (!settings.on) return "Off: sessions and task builders run under the caps only, with full access to your files and local network.";
    const srtReady = !!(host.bwrap && host.socat && host.srt);
    if (!host.walls) return "On, and this host cannot isolate units: sandboxed sessions and builders will not start until the host is fixed (below) or this is switched off.";
    if (!srtReady) return "On, and this host cannot run the srt sandbox (needs bubblewrap, socat and the srt wrapper): sandboxed sessions will not start until the host is fixed (below) or this is switched off.";
    return "On: repo sessions and co-workers run in Standard mode. Task builders and helpers keep to their own worktree; in a Standard repo they also reach its allowed ports and hosts and each other's test servers, never chrome-pool, and in a Strict repo only ccmux itself (override any repo via right-click -> Sandbox…; Off there covers its builders and helpers too). Applies from each session's next start.";
  }

  const api = { hostLines, extraPaths, formSettings, verdict };
  if (typeof module !== "undefined" && module.exports) { module.exports = api; return; }
  root.ccmuxSandboxSettings = api;

  const num = (id, label) =>
    `<div class="entry-line"><label class="entry-label grow" for="${id}">${label}</label>` +
    `<input id="${id}" class="setting-input" type="number" inputmode="numeric" style="width:9em"></div>`;
  root.ccmuxSettings.addTab({
    page: "sandbox", label: "Sandbox", opened: load,
    html:
      `<label class="setting-label">Sandbox (srt)</label>` +
      `<label class="sandbox-switch" for="sandbox-on"><input id="sandbox-on" type="checkbox">Run sessions and task builders in the srt sandbox</label>` +
      `<p id="sandbox-verdict" class="hint setting-hint"></p>` +
      `<label class="setting-label">Caps, for every session and job</label>` +
      num("sandbox-mem", "Memory, percent of the machine") +
      num("sandbox-cpu", "CPU, cores") +
      num("sandbox-tasks", "Processes and threads") +
      num("sandbox-hours", "A job's longest run, hours") +
      `<p class="hint setting-hint">The caps take hold at once, on what is running too.</p>` +
      `<label class="setting-label" for="sandbox-extra">Extra folders sandboxed sessions may write, one per line</label>` +
      `<textarea id="sandbox-extra" class="setting-input" rows="3" spellcheck="false" placeholder="/home/you/.cargo"></textarea>` +
      `<p class="hint setting-hint">Always open: the repo or worktree, shared walled caches (Go, npm, uv, pip), and each harness's own state folder.</p>` +
      `<label class="setting-label">This host</label>` +
      `<div id="sandbox-host" class="rules-list"></div>` +
      `<div class="sandbox-actions sandbox-sticky"><button id="sandbox-check" class="rule-add" type="button">Check this host again</button><span id="sandbox-state" class="sandbox-state"></span><button id="sandbox-save" class="primary" type="button">Save</button></div>`,
  });
  const el = {
    on: $("sandbox-on"), mem: $("sandbox-mem"), cpu: $("sandbox-cpu"),
    tasks: $("sandbox-tasks"), hours: $("sandbox-hours"), extra: $("sandbox-extra"),
    save: $("sandbox-save"), check: $("sandbox-check"), state: $("sandbox-state"),
    verdict: $("sandbox-verdict"), host: $("sandbox-host"),
  };
  const esc = (s) => String(s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));

  // drawHost lists what the host allows, and the commands for what it
  // lacks.
  function drawHost(host) {
    const fix = (host && host.fix) || [];
    el.host.innerHTML =
      hostLines(host).map((l) => `<div>${l.ok ? "✓" : "✗"} ${esc(l.text)}</div>`).join("") +
      (fix.length ? `<div>Run this, then check again:</div>` + fix.map((c) => `<pre class="setting-input sandbox-fix">${esc(c)}</pre>`).join("") : "");
  }

  // draw shows what the daemon answered. Without settings (a failed read)
  // the form is locked: a save would write its blanks back.
  function draw(view) {
    const s = view && view.settings;
    for (const box of [el.on, el.mem, el.cpu, el.tasks, el.hours, el.extra, el.save]) box.disabled = !s;
    if (!s) return;
    el.on.checked = !!s.on;
    el.mem.value = s.memoryPercent;
    el.cpu.value = s.cpuCores;
    el.tasks.value = s.tasksMax;
    el.hours.value = s.jobHours;
    el.extra.value = (s.extraWrite || []).join("\n");
    el.verdict.textContent = verdict(s, view.host);
    drawHost(view.host);
  }

  async function ask(method, url, body) {
    const r = await fetch(url, body === undefined ? { method } : { method, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
    if (!r.ok) {
      const errBody = await r.json().catch(() => ({}));
      throw new Error((errBody && errBody.error) || `HTTP ${r.status}`);
    }
    let got;
    try {
      got = await r.json();
    } catch (e) {
      throw new Error(`invalid JSON response (HTTP ${r.status}): ${e.message}`);
    }
    if (!got || typeof got !== "object") {
      throw new Error(`unexpected response payload (HTTP ${r.status})`);
    }
    return got;
  }

  function readForm() {
    return formSettings({
      on: el.on.checked, shellBox: false, memoryPercent: el.mem.value, cpuCores: el.cpu.value,
      tasksMax: el.tasks.value, jobHours: el.hours.value, extraWrite: el.extra.value,
    });
  }

  let loadGen = 0;
  let editGen = 0;
  let saving = false;
  let savingGen = 0;
  let saveAgain = false;
  let lastSavedJson = null;
  let lastSaveErr = "";
  let lastCheckErr = "";

  const savingCurrent = () => saving && savingGen === loadGen;

  function renderState(note) {
    if (savingCurrent()) {
      el.state.textContent = "Saving…";
      return;
    }
    const parts = [];
    if (lastSaveErr) parts.push("Couldn't save: " + lastSaveErr);
    else if (note) parts.push(note);
    if (lastCheckErr) parts.push("Couldn't check: " + lastCheckErr);
    el.state.textContent = parts.join(" ");
  }

  function applySaved(view, wantJson, startGen) {
    lastSaveErr = "";
    if (editGen === startGen && !saveAgain) {
      draw(view);
      lastSavedJson = JSON.stringify(readForm());
      renderState("Saved.");
      return;
    }
    lastSavedJson = wantJson;
    if (view.host) {
      el.verdict.textContent = verdict(readForm(), view.host);
      drawHost(view.host);
    }
    if (!saveAgain) renderState("");
  }

  function shouldRetryError(e, wantJson) {
    lastSaveErr = e.message;
    renderState("");
    if (saveAgain && JSON.stringify(readForm()) !== wantJson) return true;
    saveAgain = false;
    return false;
  }

  async function saveOnce(gen, startGen, want, wantJson) {
    savingGen = gen;
    el.state.textContent = "Saving…";
    try {
      const view = await ask("PUT", "/v1/sandbox", want);
      if (savingGen === gen) savingGen = 0;
      if (!view.settings) throw new Error("unexpected response payload");
      if (gen === loadGen) applySaved(view, wantJson, startGen);
      return true;
    } catch (e) {
      if (savingGen === gen) savingGen = 0;
      return gen !== loadGen || shouldRetryError(e, wantJson);
    }
  }

  async function flushSave() {
    saving = true;
    try {
      while (!el.save.disabled) {
        saveAgain = false;
        const want = readForm();
        const wantJson = JSON.stringify(want);
        if (wantJson === lastSavedJson && !lastSaveErr) {
          renderState("Saved.");
          break;
        }
        const ok = await saveOnce(loadGen, editGen, want, wantJson);
        if (!ok || !saveAgain) break;
      }
    } finally {
      saving = false;
      savingGen = 0;
    }
  }

  function requestSave() {
    if (el.save.disabled) return Promise.resolve();
    if (saving) {
      saveAgain = true;
      return Promise.resolve();
    }
    return flushSave();
  }

  async function load() {
    const gen = ++loadGen;
    saveAgain = false;
    lastSaveErr = "";
    lastCheckErr = "";
    lastSavedJson = null;
    try {
      const view = await ask("GET", "/v1/sandbox");
      if (gen !== loadGen) return;
      draw(view);
      lastSavedJson = view && view.settings ? JSON.stringify(readForm()) : null;
      el.state.textContent = view && view.settings ? "" : "Couldn't read the sandbox settings.";
    } catch (e) {
      if (gen !== loadGen) return;
      draw(null);
      el.state.textContent = "Couldn't read the sandbox settings: " + e.message;
    }
  }

  el.on.addEventListener("change", () => { editGen++; return requestSave(); });
  for (const field of [el.mem, el.cpu, el.tasks, el.hours, el.extra]) {
    field.addEventListener("input", () => { editGen++; });
    field.addEventListener("change", () => requestSave());
  }
  el.save.addEventListener("click", () => requestSave());

  el.check.addEventListener("click", async () => {
    if (el.check.disabled) return;
    const gen = loadGen;
    el.check.disabled = true;
    lastCheckErr = "";
    renderState("Checking…");
    try {
      const view = await ask("POST", "/v1/sandbox/check");
      if (gen !== loadGen) return;
      // Only the host: what is typed and not saved stays as it is.
      el.verdict.textContent = el.save.disabled ? "" : verdict(readForm(), view.host);
      drawHost(view.host);
      renderState("Checked.");
    } catch (e) {
      console.error("sandbox: host check failed", e);
      if (gen !== loadGen) return;
      lastCheckErr = e.message;
      renderState("");
    } finally {
      el.check.disabled = false;
    }
  });
})(typeof window !== "undefined" ? window : this);
