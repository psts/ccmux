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
    return "On: task builders and helpers run in Strict mode; repo sessions and co-workers run in Standard mode (override any repo via right-click -> Sandbox…). Applies from each session's next start.";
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
      `<div class="sandbox-actions sandbox-sticky"><button id="sandbox-check" class="rule-add" type="button">Check this host again</button><span id="sandbox-state" class="hint setting-hint sandbox-state"></span><button id="sandbox-save" class="primary" type="button">Save</button></div>`,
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

  let saveSeq = 0;
  async function save() {
    if (el.save.disabled) return;
    const seq = ++saveSeq;
    const want = formSettings({
      on: el.on.checked, shellBox: false, memoryPercent: el.mem.value, cpuCores: el.cpu.value,
      tasksMax: el.tasks.value, jobHours: el.hours.value, extraWrite: el.extra.value,
    });
    el.state.textContent = "Saving…";
    try {
      const view = await ask("PUT", "/v1/sandbox", want);
      if (seq !== saveSeq) return;
      draw(view);
      el.state.textContent = "Saved.";
    } catch (e) {
      if (seq !== saveSeq) return;
      el.state.textContent = "Couldn't save: " + e.message;
    }
  }

  async function load() {
    try {
      draw(await ask("GET", "/v1/sandbox"));
      el.state.textContent = "";
    } catch (e) {
      draw(null);
      el.state.textContent = "Couldn't read the sandbox settings: " + e.message;
    }
  }

  el.on.addEventListener("change", save);
  for (const field of [el.mem, el.cpu, el.tasks, el.hours, el.extra]) {
    field.addEventListener("change", save);
  }
  el.save.addEventListener("click", save);

  el.check.addEventListener("click", async () => {
    el.state.textContent = "Checking…";
    try {
      const view = await ask("POST", "/v1/sandbox/check");
      // Only the host: what is typed and not saved stays as it is.
      const typed = el.save.disabled ? null : view.settings;
      el.verdict.textContent = typed ? verdict(typed, view.host) : "";
      drawHost(view.host);
      el.state.textContent = "Checked.";
    } catch (e) {
      el.state.textContent = "Couldn't check: " + e.message;
    }
  });
})(typeof window !== "undefined" ? window : this);
