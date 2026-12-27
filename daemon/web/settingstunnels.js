// settingstunnels.js: the Settings window's Tunnels tab (GET/POST/PUT/DELETE
// /v1/tunnels, POST /v1/tunnels/{id}/start|stop). Host-managed SSH port
// forwards owned by ccmuxd outside any sandbox: authorized repos and windows
// reach 127.0.0.1:<localPort> without ever seeing ~/.ssh. Loads after
// settingsmodal.js and dom.js.
(function (root) {
  "use strict";

  const esc = (s) => String(s == null ? "" : s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));

  function isRunningState(state) {
    return state === "connected" || state === "connecting" || state === "reconnecting";
  }

  function statusBadge(status) {
    const st = (status && status.state) || "off";
    switch (st) {
      case "connected": return { cls: "tun-st-ok", label: "connected" };
      case "connecting": return { cls: "tun-st-warn", label: "connecting" };
      case "reconnecting": return { cls: "tun-st-warn", label: "reconnecting" };
      case "error": return { cls: "tun-st-err", label: "error" };
      default: return { cls: "tun-st-off", label: "off" };
    }
  }

  function baseName(p) {
    const clean = String(p || "").replace(/\/+$/, "");
    const idx = clean.lastIndexOf("/");
    return idx >= 0 ? clean.slice(idx + 1) : clean;
  }

  function formatScopes(scopes, repos, windows) {
    const repoMap = new Map((repos || []).map((r) => [r.key, r.name || baseName(r.key)]));
    const winMap = new Map((windows || []).map((w) => [w.id, w.name || w.id]));
    return (scopes || []).map((sc) => {
      if (sc.kind === "window") return { kind: "window", value: sc.value, label: "window: " + (winMap.get(sc.value) || sc.value) };
      return { kind: "repo", value: sc.value, label: "repo: " + (repoMap.get(sc.value) || baseName(sc.value)) };
    });
  }

  function parsePort(v) {
    const s = String(v == null ? "" : v).trim();
    if (!/^\d+$/.test(s)) return NaN;
    return Number.parseInt(s, 10);
  }

  function validSafeHost(s, allowAt) {
    if (!s || s.startsWith("-")) return false;
    const re = allowAt ? /^[A-Za-z0-9._@:-]+$/ : /^[A-Za-z0-9._:-]+$/;
    if (!re.test(s)) return false;
    if (allowAt && s.includes("@")) {
      const parts = s.split("@");
      if (parts.length !== 2 || !parts[0] || !parts[1] || parts[1].startsWith("-")) return false;
    }
    return true;
  }

  function validateForm(raw) {
    const f = raw || {};
    const name = String(f.name || "").trim();
    const sshTarget = String(f.sshTarget || "").trim();
    const remoteHost = String(f.remoteHost || "").trim();
    const remotePort = parsePort(f.remotePort);
    const localPort = parsePort(f.localPort);
    if (!name) return { ok: false, error: "Name is required." };
    if (name.length > 80 || /[\x00-\x1f\x7f]/.test(name)) return { ok: false, error: "Name must be at most 80 plain characters." };
    if (!validSafeHost(sshTarget, true)) return { ok: false, error: "SSH target must be a valid host or user@host (no leading '-' or spaces)." };
    if (!validSafeHost(remoteHost, false)) return { ok: false, error: "Remote host must be a valid hostname or IP (no leading '-' or spaces)." };
    if (!Number.isInteger(remotePort) || remotePort < 1 || remotePort > 65535) return { ok: false, error: "Remote port must be between 1 and 65535." };
    if (!Number.isInteger(localPort) || localPort < 1024 || localPort > 65535) return { ok: false, error: "Local port must be between 1024 and 65535." };
    if (localPort === 7900 || localPort === 7901) return { ok: false, error: `Local port ${localPort} is reserved by ccmuxd.` };
    const scopes = Array.isArray(f.scopes)
      ? f.scopes.filter((s) => s && (s.kind === "repo" || s.kind === "window") && String(s.value || "").trim())
        .map((s) => ({ kind: s.kind, value: String(s.value).trim() }))
      : [];
    return { ok: true, value: { name, sshTarget, remoteHost, remotePort, localPort, autoStart: !!f.autoStart, scopes } };
  }

  function renderTunnelRow(t, repos, windows) {
    const badge = statusBadge(t.status);
    const running = isRunningState(t.status && t.status.state);
    const toggleAct = running ? "stop" : "start";
    const toggleLbl = running ? "Stop" : "Start";
    const scopes = formatScopes(t.scopes, repos, windows);
    const scopesHTML = scopes.length
      ? scopes.map((s) => `<span class="harness-src">${esc(s.label)}</span>`).join(" ")
      : `<span class="tun-muted">No repos or windows allowed yet</span>`;
    const errText = t.status && t.status.lastError ? `<div class="tun-err">${esc(t.status.lastError)}</div>` : "";
    const autoChip = t.autoStart ? `<span class="harness-src">auto-start</span>` : "";
    return (
      `<div class="entry-card tun-card" data-id="${esc(t.id)}">` +
      `<div class="entry-line">` +
      `<span class="tun-name grow">${esc(t.name)}</span>` +
      `<span class="tun-badge ${badge.cls}">${esc(badge.label)}</span>` +
      autoChip +
      `<button class="tun-btn" type="button" data-act="${toggleAct}" data-id="${esc(t.id)}">${toggleLbl}</button>` +
      `<button class="tun-btn" type="button" data-act="edit" data-id="${esc(t.id)}">Edit</button>` +
      `<button class="rule-del" type="button" data-act="delete" data-id="${esc(t.id)}" title="Delete tunnel">&times;</button>` +
      `</div>` +
      `<div class="tun-route">127.0.0.1:${esc(t.localPort)} &rarr; ${esc(t.remoteHost)}:${esc(t.remotePort)} <span class="tun-muted">via ${esc(t.sshTarget)}</span></div>` +
      `<div class="tun-scopes">${scopesHTML}</div>` +
      errText +
      `</div>`
    );
  }

  function renderScopePicker(repos, windows, selected) {
    const has = new Set((selected || []).map((s) => `${s.kind}\0${s.value}`));
    const winBoxes = (windows || []).map((w) =>
      `<label class="tun-scope-opt"><input type="checkbox" data-scope-kind="window" data-scope-value="${esc(w.id)}"${has.has(`window\0${w.id}`) ? " checked" : ""}> ${esc(w.name || w.id)}</label>`
    ).join("");
    const repoBoxes = (repos || []).map((r) =>
      `<label class="tun-scope-opt"><input type="checkbox" data-scope-kind="repo" data-scope-value="${esc(r.key)}"${has.has(`repo\0${r.key}`) ? " checked" : ""}> ${esc(r.name || baseName(r.key))}</label>`
    ).join("");
    return (
      `<div class="tun-scope-group"><span class="entry-label">Windows</span>` +
      `<div class="cap-checks">${winBoxes || '<span class="tun-muted">No windows</span>'}</div></div>` +
      `<div class="tun-scope-group"><span class="entry-label">Repos</span>` +
      `<div class="cap-checks">${repoBoxes || '<span class="tun-muted">No repos</span>'}</div></div>`
    );
  }

  const api = { statusBadge, isRunningState, formatScopes, validateForm, renderTunnelRow, renderScopePicker };
  if (typeof module !== "undefined" && module.exports) { module.exports = api; return; }
  root.ccmuxTunnelsSettings = api;

  root.ccmuxSettings.addTab({
    page: "tunnels", label: "Tunnels", opened: onOpen, closed: onClose,
    html:
      `<p class="hint setting-hint">Host-managed SSH port forwards run outside every sandbox. Authorized repos and windows reach <code>127.0.0.1:&lt;local port&gt;</code> directly without ever touching <code>~/.ssh</code>.</p>` +
      `<div class="sandbox-actions"><button id="tunnels-add" class="rule-add" type="button">+ Add tunnel</button><button id="tunnels-refresh" class="rule-add" type="button">Refresh</button></div>` +
      `<p id="tunnels-state" class="hint setting-hint"></p>` +
      `<div id="tunnels-form" class="entry-card tun-form hidden">` +
      `<div class="entry-line"><strong id="tunnels-form-title" class="grow">Add tunnel</strong></div>` +
      `<div class="entry-line"><label class="entry-label" for="tun-name">Name</label><input id="tun-name" class="setting-input grow" type="text" spellcheck="false" placeholder="prod-db"></div>` +
      `<div class="entry-line"><label class="entry-label" for="tun-ssh">SSH target</label><input id="tun-ssh" class="setting-input grow" type="text" spellcheck="false" placeholder="ubuntu@bastion.example.com"></div>` +
      `<div class="entry-line">` +
      `<label class="entry-label" for="tun-rhost">Remote</label><input id="tun-rhost" class="setting-input grow2" type="text" spellcheck="false" placeholder="127.0.0.1">` +
      `<input id="tun-rport" class="setting-input" type="number" inputmode="numeric" placeholder="5432" style="width:6.5em">` +
      `<label class="entry-label" for="tun-lport">Local port</label><input id="tun-lport" class="setting-input" type="number" inputmode="numeric" placeholder="15432" style="width:7em">` +
      `</div>` +
      `<label class="sandbox-switch" for="tun-auto"><input id="tun-auto" type="checkbox">Auto-start when ccmuxd boots</label>` +
      `<div id="tun-scopes" class="tun-scopes-pick"></div>` +
      `<p id="tun-form-err" class="tun-err hidden"></p>` +
      `<div class="sandbox-actions"><button id="tun-save" class="rule-add" type="button">Save</button><button id="tun-cancel" class="rule-add" type="button">Cancel</button></div>` +
      `</div>` +
      `<div id="tunnels-list" class="rules-list"></div>`,
  });

  const el = {
    add: $("tunnels-add"), refresh: $("tunnels-refresh"), state: $("tunnels-state"),
    list: $("tunnels-list"), form: $("tunnels-form"), formTitle: $("tunnels-form-title"),
    name: $("tun-name"), ssh: $("tun-ssh"), rhost: $("tun-rhost"), rport: $("tun-rport"),
    lport: $("tun-lport"), auto: $("tun-auto"), scopes: $("tun-scopes"),
    formErr: $("tun-form-err"), save: $("tun-save"), cancel: $("tun-cancel"),
  };

  let data = { tunnels: [], repos: [], windows: [] };
  let editingID = "";
  let pollTimer = null;

  async function ask(method, url, body) {
    const opts = body === undefined
      ? { method }
      : { method, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) };
    const r = await fetch(url, opts);
    const got = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(got.error || `HTTP ${r.status}`);
    return got;
  }

  function drawList() {
    if (!data.tunnels.length) {
      el.list.innerHTML = `<p class="hint setting-hint">No SSH tunnels configured yet.</p>`;
      return;
    }
    el.list.innerHTML = data.tunnels.map((t) => renderTunnelRow(t, data.repos, data.windows)).join("");
  }

  function showFormError(msg) {
    el.formErr.textContent = msg || "";
    el.formErr.classList.toggle("hidden", !msg);
  }

  function openForm(tunnel) {
    editingID = tunnel ? tunnel.id : "";
    el.formTitle.textContent = tunnel ? "Edit tunnel" : "Add tunnel";
    el.name.value = tunnel ? tunnel.name : "";
    el.ssh.value = tunnel ? tunnel.sshTarget : "";
    el.rhost.value = tunnel ? tunnel.remoteHost : "127.0.0.1";
    el.rport.value = tunnel ? String(tunnel.remotePort) : "";
    el.lport.value = tunnel ? String(tunnel.localPort) : "";
    el.auto.checked = !!(tunnel && tunnel.autoStart);
    el.scopes.innerHTML = renderScopePicker(data.repos, data.windows, tunnel ? tunnel.scopes : []);
    showFormError("");
    el.form.classList.remove("hidden");
  }

  function closeForm() {
    editingID = "";
    el.form.classList.add("hidden");
    showFormError("");
  }

  function selectedScopes() {
    const boxes = el.scopes.querySelectorAll ? Array.from(el.scopes.querySelectorAll("input[type=checkbox]")) : [];
    return boxes.filter((b) => b.checked).map((b) => ({
      kind: b.dataset.scopeKind,
      value: b.dataset.scopeValue,
    }));
  }

  async function load(silent, afterAction) {
    try {
      const got = await ask("GET", "/v1/tunnels");
      data = {
        tunnels: Array.isArray(got.tunnels) ? got.tunnels : [],
        repos: Array.isArray(got.repos) ? got.repos : [],
        windows: Array.isArray(got.windows) ? got.windows : [],
      };
      drawList();
      if (!silent) el.state.textContent = "";
    } catch (e) {
      console.warn("tunnels: refresh failed:", e.message);
      if (afterAction) el.state.textContent = `${afterAction}, but couldn't refresh tunnel list: ${e.message}`;
      else if (!silent) el.state.textContent = "Couldn't read tunnels: " + e.message;
    }
  }

  function onOpen() {
    closeForm();
    load(false);
    if (pollTimer) clearInterval(pollTimer);
    pollTimer = setInterval(() => load(true), 3000);
  }

  function onClose() {
    if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
  }

  el.add.addEventListener("click", () => openForm(null));
  el.refresh.addEventListener("click", () => load(false));
  el.cancel.addEventListener("click", closeForm);

  el.save.addEventListener("click", async () => {
    const check = validateForm({
      name: el.name.value, sshTarget: el.ssh.value, remoteHost: el.rhost.value,
      remotePort: el.rport.value, localPort: el.lport.value, autoStart: el.auto.checked,
      scopes: selectedScopes(),
    });
    if (!check.ok) { showFormError(check.error); return; }
    showFormError("");
    try {
      const label = editingID ? "Saved" : "Created";
      if (editingID) {
        await ask("PUT", `/v1/tunnels/${encodeURIComponent(editingID)}`, check.value);
        el.state.textContent = "Saved.";
      } else {
        await ask("POST", "/v1/tunnels", check.value);
        el.state.textContent = "Created.";
      }
      closeForm();
      await load(true, label);
    } catch (e) {
      showFormError(e.message);
    }
  });

  el.list.addEventListener("click", async (ev) => {
    const btn = ev.target && ev.target.closest ? ev.target.closest("[data-act]") : null;
    if (!btn) return;
    const act = btn.dataset.act;
    const id = btn.dataset.id;
    const tun = data.tunnels.find((t) => t.id === id);
    if (act === "edit") { if (tun) openForm(tun); return; }
    try {
      let label = "Done";
      if (act === "start") {
        await ask("POST", `/v1/tunnels/${encodeURIComponent(id)}/start`);
        el.state.textContent = "Starting…";
        label = "Started";
      } else if (act === "stop") {
        await ask("POST", `/v1/tunnels/${encodeURIComponent(id)}/stop`);
        el.state.textContent = "Stopped.";
        label = "Stopped";
      } else if (act === "delete") {
        await ask("DELETE", `/v1/tunnels/${encodeURIComponent(id)}`);
        if (editingID === id) closeForm();
        el.state.textContent = "Deleted.";
        label = "Deleted";
      }
      await load(true, label);
    } catch (e) {
      el.state.textContent = "Action failed: " + e.message;
    }
  });
})(typeof window !== "undefined" ? window : this);
