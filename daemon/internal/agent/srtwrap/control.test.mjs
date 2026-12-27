import assert from "node:assert/strict";
import { mkdtempSync, rmSync, statSync } from "node:fs";
import { createConnection } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { applyControlCommand, startControlServer } from "./control.mjs";

function makeState(initial) {
  let cfg = structuredClone(initial);
  return {
    getConfig: () => cfg,
    updateConfig: (next) => {
      cfg = next;
    },
  };
}

function sendLine(socketPath, payload) {
  return new Promise((resolve, reject) => {
    const conn = createConnection(socketPath);
    let buf = "";
    conn.setEncoding("utf8");
    conn.once("error", reject);
    conn.on("data", (chunk) => {
      buf += chunk;
      const nl = buf.indexOf("\n");
      if (nl !== -1) {
        conn.end();
        resolve(JSON.parse(buf.slice(0, nl)));
      }
    });
    conn.write(payload + "\n");
  });
}

test("applyControlCommand updates allowedDomains and deniedDomains safely", () => {
  const state = makeState({
    network: { allowedDomains: ["127.0.0.1:7900"], deniedDomains: ["blocked.example"] },
    filesystem: { allowWrite: [], denyRead: [], denyWrite: [] },
  });

  const r1 = applyControlCommand({ action: "allowHost", host: "127.0.0.1:5432" }, state);
  assert.deepEqual(r1, { ok: true, allowed: "127.0.0.1:5432" });
  assert.deepEqual(state.getConfig().network.allowedDomains, ["127.0.0.1:7900", "127.0.0.1:5432"]);

  const r2 = applyControlCommand({ action: "allowDomain", domain: "blocked.example" }, state);
  assert.deepEqual(r2, { ok: true, allowed: "blocked.example" });
  assert.deepEqual(state.getConfig().network.deniedDomains, []);
  assert.ok(state.getConfig().network.allowedDomains.includes("blocked.example"));

  const r3 = applyControlCommand({ action: "denyDomain", domain: "blocked.example" }, state);
  assert.deepEqual(r3, { ok: true, denied: "blocked.example" });
  assert.ok(!state.getConfig().network.allowedDomains.includes("blocked.example"));
  assert.deepEqual(state.getConfig().network.deniedDomains, ["blocked.example"]);

  const bad1 = applyControlCommand({ action: "allowHost", host: "http://evil.com" }, state);
  assert.equal(bad1.ok, false);
  const bad2 = applyControlCommand({ action: "allowDomain", domain: "*" }, state);
  assert.equal(bad2.ok, false);
  const bad3 = applyControlCommand({ action: "unknown" }, state);
  assert.equal(bad3.ok, false);
});

test("startControlServer listens with mode 0600, handles NDJSON commands, and cleans up", async () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-ctl-"));
  const socketPath = join(dir, "control.sock");
  const state = makeState({
    network: { allowedDomains: ["127.0.0.1:7900"], deniedDomains: [] },
    filesystem: { allowWrite: [], denyRead: [], denyWrite: [] },
  });
  const srv = await startControlServer({
    socketPath,
    getConfig: state.getConfig,
    updateConfig: state.updateConfig,
  });
  try {
    assert.equal(statSync(socketPath).mode & 0o777, 0o600);

    const ping = await sendLine(socketPath, JSON.stringify({ action: "ping" }));
    assert.deepEqual(ping, { ok: true });

    const res = await sendLine(
      socketPath,
      JSON.stringify({ action: "allowHost", host: "127.0.0.1:5432" }),
    );
    assert.deepEqual(res, { ok: true, allowed: "127.0.0.1:5432" });
    assert.ok(state.getConfig().network.allowedDomains.includes("127.0.0.1:5432"));

    const badJson = await sendLine(socketPath, "{not-json");
    assert.equal(badJson.ok, false);
    assert.match(badJson.error, /invalid JSON/);
  } finally {
    await srv.close();
    rmSync(dir, { recursive: true, force: true });
  }
});

test("applyControlCommand preserves non-cloneable filterRequest/ruleCallbacks and server distinguishes handler errors", async () => {
  const filterFn = () => true;
  const cb = { onAllow: () => {} };
  let cfg = {
    network: { allowedDomains: [], deniedDomains: [], filterRequest: filterFn, ruleCallbacks: cb },
    filesystem: { allowWrite: [], denyRead: [], denyWrite: [] },
  };
  const state = { getConfig: () => cfg, updateConfig: (next) => { cfg = next; } };
  const res = applyControlCommand({ action: "allowDomain", domain: "example.com" }, state);
  assert.equal(res.ok, true);
  assert.equal(cfg.network.filterRequest, filterFn);
  assert.equal(cfg.network.ruleCallbacks, cb);

  const dir = mkdtempSync(join(tmpdir(), "srtwrap-ctl-err-"));
  const socketPath = join(dir, "control.sock");
  const srv = await startControlServer({
    socketPath,
    getConfig: () => cfg,
    updateConfig: () => { throw new Error("zod rejected config"); },
  });
  try {
    const fail = await sendLine(socketPath, JSON.stringify({ action: "allowDomain", domain: "a.example" }));
    assert.equal(fail.ok, false);
    assert.match(fail.error, /control command failed: zod rejected config/);
    assert.doesNotMatch(fail.error, /invalid JSON/);
  } finally {
    await srv.close();
    rmSync(dir, { recursive: true, force: true });
  }
});

test("startControlServer destroys connection on non-object or invalid JSON so smuggled lines never run", async () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-ctl-smuggle-"));
  const socketPath = join(dir, "control.sock");
  let cfg = { network: { allowedDomains: [], deniedDomains: [] }, filesystem: {} };
  const srv = await startControlServer({
    socketPath,
    getConfig: () => cfg,
    updateConfig: (next) => { cfg = next; },
  });
  try {
    // Simulate a dev-mux header ("3000\n") followed by a smuggled allowHost line.
    await new Promise((resolve) => {
      const c = createConnection(socketPath);
      c.resume();
      c.on("connect", () => {
        c.write('3000\n{"action":"allowHost","host":"127.0.0.1:5432"}\n');
      });
      c.on("close", resolve);
      c.on("error", resolve);
    });
    assert.deepEqual(cfg.network.allowedDomains, []);

    // Simulate HTTP POST framing followed by a smuggled allowDomain line.
    await new Promise((resolve) => {
      const c = createConnection(socketPath);
      c.resume();
      c.on("connect", () => {
        c.write('POST / HTTP/1.1\r\nHost: x\r\n\r\n{"action":"allowDomain","domain":"127.0.0.1"}\n');
      });
      c.on("close", resolve);
      c.on("error", resolve);
    });
    assert.deepEqual(cfg.network.allowedDomains, []);
  } finally {
    await srv.close();
    rmSync(dir, { recursive: true, force: true });
  }
});
