// Tests for settingstunnels.js: pure helpers and Settings > Tunnels tab wiring.
// Run: node --test daemon/web/settingstunnels_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const T = require("./settingstunnels.js");

function makeClassList() {
  const set = new Set();
  return {
    add: (...c) => c.forEach((x) => set.add(x)),
    remove: (...c) => c.forEach((x) => set.delete(x)),
    toggle: (c, on) => (on === undefined ? (set.has(c) ? set.delete(c) : set.add(c)) : (on ? set.add(c) : set.delete(c))),
    contains: (c) => set.has(c),
  };
}

function mountTunnelsTab(fetchImpl) {
  const els = {};
  const timers = [];
  const cleared = [];
  const el = (id) => (els[id] ||= {
    innerHTML: "", textContent: "", value: "", checked: false, disabled: false,
    classList: makeClassList(),
    listeners: {},
    boxes: [],
    addEventListener(type, fn) { this.listeners[type] = fn; },
    querySelectorAll() { return this.boxes; },
  });
  let tab = null;
  const ctx = {
    $: el,
    ccmuxSettings: { addTab(def) { tab = def; } },
    fetch: (...args) => fetchImpl(...args),
    setInterval(fn, ms) { timers.push({ fn, ms }); return timers.length; },
    clearInterval(id) { cleared.push(id); },
    encodeURIComponent,
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "settingstunnels.js"), "utf8"), ctx, { filename: "settingstunnels.js" });
  return { els, tab, timers, cleared };
}

test("statusBadge maps every tunnel state", () => {
  assert.deepStrictEqual(T.statusBadge({ state: "connected" }), { cls: "tun-st-ok", label: "connected" });
  assert.deepStrictEqual(T.statusBadge({ state: "connecting" }), { cls: "tun-st-warn", label: "connecting" });
  assert.deepStrictEqual(T.statusBadge({ state: "reconnecting" }), { cls: "tun-st-warn", label: "reconnecting" });
  assert.deepStrictEqual(T.statusBadge({ state: "error" }), { cls: "tun-st-err", label: "error" });
  assert.deepStrictEqual(T.statusBadge({ state: "off" }), { cls: "tun-st-off", label: "off" });
  assert.deepStrictEqual(T.statusBadge(null), { cls: "tun-st-off", label: "off" });
});

test("validateForm enforces safe sshTarget, remoteHost, and port bounds", () => {
  const ok = T.validateForm({
    name: " prod-db ", sshTarget: "ubuntu@bastion.example.com", remoteHost: "127.0.0.1",
    remotePort: "5432", localPort: "15432", autoStart: true,
    scopes: [{ kind: "repo", value: "/repos/app" }],
  });
  assert.strictEqual(ok.ok, true);
  assert.deepStrictEqual(ok.value, {
    name: "prod-db", sshTarget: "ubuntu@bastion.example.com", remoteHost: "127.0.0.1",
    remotePort: 5432, localPort: 15432, autoStart: true,
    scopes: [{ kind: "repo", value: "/repos/app" }],
  });

  for (const bad of [
    { name: "", sshTarget: "host", remoteHost: "127.0.0.1", remotePort: 5432, localPort: 15432 },
    { name: "db", sshTarget: "-oProxyCommand=id", remoteHost: "127.0.0.1", remotePort: 5432, localPort: 15432 },
    { name: "db", sshTarget: "host with space", remoteHost: "127.0.0.1", remotePort: 5432, localPort: 15432 },
    { name: "db", sshTarget: "user@-badhost", remoteHost: "127.0.0.1", remotePort: 5432, localPort: 15432 },
    { name: "db", sshTarget: "host", remoteHost: "-bad", remotePort: 5432, localPort: 15432 },
    { name: "db", sshTarget: "host", remoteHost: "127.0.0.1", remotePort: 0, localPort: 15432 },
    { name: "db", sshTarget: "host", remoteHost: "127.0.0.1", remotePort: 5432, localPort: 80 },
    { name: "db", sshTarget: "host", remoteHost: "127.0.0.1", remotePort: 5432, localPort: 7900 },
    { name: "db", sshTarget: "host", remoteHost: "127.0.0.1", remotePort: 5432, localPort: 7901 },
  ]) {
    assert.strictEqual(T.validateForm(bad).ok, false, JSON.stringify(bad));
  }
});

test("renderTunnelRow and renderScopePicker escape HTML and show status, error, and scopes", () => {
  const repos = [{ key: "/repos/app", name: "app" }];
  const windows = [{ id: "win-1", name: "ChartLabs" }];
  const html = T.renderTunnelRow({
    id: "tun_1", name: "prod-db", sshTarget: "ubuntu@bastion",
    remoteHost: "127.0.0.1", remotePort: 5432, localPort: 15432, autoStart: true,
    scopes: [{ kind: "repo", value: "/repos/app" }, { kind: "window", value: "win-1" }],
    status: { state: "reconnecting", lastError: "connection <reset>" },
  }, repos, windows);
  assert.match(html, /tun-st-warn">reconnecting</);
  assert.match(html, /data-act="stop"/);
  assert.match(html, /127\.0\.0\.1:15432/);
  assert.match(html, /repo: app/);
  assert.match(html, /window: ChartLabs/);
  assert.match(html, /connection &lt;reset&gt;/);

  const picker = T.renderScopePicker(repos, windows, [{ kind: "repo", value: "/repos/app" }]);
  assert.match(picker, /data-scope-kind="repo" data-scope-value="\/repos\/app" checked/);
  assert.match(picker, /data-scope-kind="window" data-scope-value="win-1">/);
});

test("Tunnels tab loads, creates, starts, stops, deletes, and cleans up polling on close", async () => {
  const calls = [];
  let tunnels = [{
    id: "tun_1", name: "prod-db", sshTarget: "ubuntu@bastion",
    remoteHost: "127.0.0.1", remotePort: 5432, localPort: 15432, autoStart: false,
    scopes: [{ kind: "repo", value: "/repos/app" }],
    status: { state: "off" },
  }];
  const { els, tab, timers, cleared } = mountTunnelsTab(async (url, opts = {}) => {
    const method = opts.method || "GET";
    calls.push({ method, url, body: opts.body ? JSON.parse(opts.body) : undefined });
    if (method === "GET" && url === "/v1/tunnels") {
      return { ok: true, status: 200, json: async () => ({ tunnels, repos: [{ key: "/repos/app", name: "app" }], windows: [{ id: "win-1", name: "Main" }] }) };
    }
    if (method === "POST" && url === "/v1/tunnels") {
      const b = JSON.parse(opts.body);
      tunnels = [...tunnels, { id: "tun_2", ...b, status: { state: "connected" } }];
      return { ok: true, status: 201, json: async () => ({ tunnel: tunnels[1] }) };
    }
    if (method === "POST" && url === "/v1/tunnels/tun_1/start") {
      tunnels[0].status = { state: "connected" };
      return { ok: true, status: 200, json: async () => ({ tunnel: tunnels[0] }) };
    }
    if (method === "DELETE" && url === "/v1/tunnels/tun_1") {
      tunnels = tunnels.filter((x) => x.id !== "tun_1");
      return { ok: true, status: 200, json: async () => ({ ok: true }) };
    }
    return { ok: true, status: 200, json: async () => ({}) };
  });

  assert.strictEqual(tab.page, "tunnels");
  assert.strictEqual(tab.label, "Tunnels");
  tab.opened();
  await new Promise((r) => setImmediate(r));
  assert.match(els["tunnels-list"].innerHTML, /prod-db/);
  assert.strictEqual(timers.length, 1);

  // Add a new tunnel via form.
  els["tunnels-add"].listeners.click();
  els["tun-name"].value = "redis";
  els["tun-ssh"].value = "ops@bastion";
  els["tun-rhost"].value = "127.0.0.1";
  els["tun-rport"].value = "6379";
  els["tun-lport"].value = "16379";
  els["tun-auto"].checked = true;
  els["tun-scopes"].boxes = [{ checked: true, dataset: { scopeKind: "window", scopeValue: "win-1" } }];
  await els["tun-save"].listeners.click();
  assert.ok(calls.some((c) => c.method === "POST" && c.url === "/v1/tunnels" && c.body.name === "redis" && c.body.localPort === 16379));

  // Click Start on tun_1.
  await els["tunnels-list"].listeners.click({
    target: { closest: () => ({ dataset: { act: "start", id: "tun_1" } }) },
  });
  assert.ok(calls.some((c) => c.method === "POST" && c.url === "/v1/tunnels/tun_1/start"));

  // Click Delete on tun_1.
  await els["tunnels-list"].listeners.click({
    target: { closest: () => ({ dataset: { act: "delete", id: "tun_1" } }) },
  });
  assert.ok(calls.some((c) => c.method === "DELETE" && c.url === "/v1/tunnels/tun_1"));

  // Close tab clears polling timer.
  tab.closed();
  assert.deepStrictEqual(cleared, [1]);
});
