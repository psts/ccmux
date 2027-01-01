// sw.js's notification tap routing: which open page a tap moves, what it
// stashes, and what a launch from a tap opens; and that it caches no lens file.
// Run: node --test daemon/web/sw_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

function client(url, focused) {
  const c = { url: "http://x" + url, focused, got: [], focusedNow: false };
  c.postMessage = (m) => c.got.push(m);
  c.focus = async () => { c.focusedNow = true; return c; };
  return c;
}

// tap boots sw.js against fake clients and a fake cache, fires a
// notificationclick for url, and reports what happened.
async function tap(url, { clients = [] } = {}) {
  const store = new Map();
  const handlers = {};
  const opened = [];
  function Response(body) { this.body = String(body); }
  Response.prototype.text = async function () { return this.body; };
  Response.prototype.json = async function () { return JSON.parse(this.body); };
  const self = {
    location: { origin: "http://x" },
    addEventListener: (type, fn) => { handlers[type] = fn; },
    skipWaiting() {},
    clients: { matchAll: async () => clients, openWindow: async (u) => { opened.push(u); }, claim() {} },
    registration: { showNotification: async () => {} },
  };
  const ctx = {
    self, URL, Response, Date, JSON, Promise, console,
    caches: { open: async () => ({
      match: async (k) => (store.has(k) ? new Response(store.get(k)) : undefined),
      put: async (k, v) => { store.set(k, v.body); },
      delete: async (k) => store.delete(k),
    }), keys: async () => [], delete: async () => true },
    fetch: async () => { throw new Error("offline"); },
  };
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "sw.js"), "utf8"), ctx, { filename: "sw.js" });
  let done;
  handlers.notificationclick({ notification: { close() {}, data: { url } }, waitUntil: (p) => { done = p; } });
  await done;
  return { opened, stash: store.get("/__ccmux_pending_nav") || "" };
}

test("a tap moves one page, the one in focus, and waits in the stash for it", async () => {
  const a = client("/?s=s1", false), b = client("/?ws=ws-9", true);
  const r = await tap("/?ws=ws-2", { clients: [a, b] });
  assert.strictEqual(a.got.length, 0, "the other page is left alone");
  // JSON: objects made inside the vm have its prototypes, not this realm's.
  assert.strictEqual(JSON.stringify(b.got), JSON.stringify([{ type: "ccmux-navigate", url: "/?ws=ws-2" }]));
  assert.ok(b.focusedNow);
  assert.match(r.stash, /^\/\?ws=ws-2&t=\d+$/);
  assert.deepStrictEqual(r.opened, []);
});

test("with no page in focus the first one takes the tap, and is raised", async () => {
  const a = client("/", false), b = client("/", false);
  await tap("/?s=s1", { clients: [a, b] });
  assert.ok(a.got.length === 1 && a.focusedNow && b.got.length === 0);
});

test("with no page open a tap opens one at its address, old ones included", async () => {
  for (const url of ["/?ws=ws-2", "/threads.html?s=s1", "/?w=win-a&ws=ws-1"]) {
    assert.strictEqual(JSON.stringify((await tap(url)).opened), JSON.stringify([url]));
  }
});

// The worker caches no lens file, and clears the shell caches earlier workers
// left behind. The notification state it keeps lives in ccmux-nav, which stays.
test("activating drops what earlier workers kept, and keeps a tap that waits", async () => {
  const names = new Set(["ccmux-shell-v32", "ccmux-shell-76017fff745c", "ccmux-nav", "other-app"]);
  const handlers = {}, dropped = [];
  const ctx = {
    self: { addEventListener: (type, fn) => { handlers[type] = fn; }, skipWaiting() {}, clients: { claim: async () => {} } },
    URL, Promise, console,
    caches: { keys: async () => [...names], delete: async (k) => names.delete(k), open: async () => ({ delete: async (k) => dropped.push(k) }) },
  };
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "sw.js"), "utf8"), ctx, { filename: "sw.js" });
  assert.strictEqual(handlers.fetch, undefined, "no fetch handler: every load goes to the daemon");
  let done;
  handlers.activate({ waitUntil: (p) => { done = p; } });
  await done;
  assert.deepStrictEqual([...names].sort(), ["ccmux-nav", "other-app"]);
  assert.deepStrictEqual(dropped, ["/__ccmux_ws_windows"], "the window map goes; the stash stays");
});
