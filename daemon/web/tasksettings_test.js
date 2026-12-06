// Rules of tasksettings.js: the cap across windows on the Settings page.
// Run: node --test daemon/web/tasksettings_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const T = require("./tasksettings.js");

function mountTaskSettings(fetchImpl) {
  const els = {}, warnings = [];
  const el = (id) => (els[id] ||= {
    innerHTML: "", textContent: "", value: "", disabled: false,
    listeners: {},
    addEventListener(type, fn) { this.listeners[type] = fn; },
  });
  let tab = null;
  const ctx = {
    $: el,
    ccmuxSettings: { addTab(def) { tab = def; } },
    fetch: (...args) => fetchImpl(...args),
    console: { warn: (...a) => warnings.push(a.join(" ")) },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "tasksettings.js"), "utf8"), ctx, { filename: "tasksettings.js" });
  return { els, warnings, open: () => tab.opened() };
}

test("the cap picker offers no limit and 1 to 6, marking the daemon's number", () => {
  assert.deepStrictEqual(T.capChoices(0).map((c) => [c.value, c.label, c.selected]), [
    [0, "No limit", true], [1, "1 at a time", false], [2, "2 at a time", false], [3, "3 at a time", false],
    [4, "4 at a time", false], [5, "5 at a time", false], [6, "6 at a time", false]]);
  assert.deepStrictEqual(T.capChoices(4).filter((c) => c.selected).map((c) => c.value), [4]);
});

test("a cap the daemon did not send gets no picker", () => {
  assert.deepStrictEqual(T.capChoices(undefined), []);
  assert.deepStrictEqual(T.capChoices(null), []);
});

test("the Builder SDK picker offers Claude and Antigravity and hides unavailable ones", () => {
  assert.deepStrictEqual(T.sdkChoices("claude", null).map((c) => [c.value, c.label, c.selected]), [
    ["claude", "Claude", true], ["antigravity", "Antigravity", false],
  ]);
  assert.deepStrictEqual(T.sdkChoices("antigravity", [{ id: "claude", available: true }, { id: "antigravity", available: true }]).map((c) => [c.value, c.selected]), [
    ["claude", false], ["antigravity", true],
  ]);
  assert.deepStrictEqual(T.sdkChoices("claude", [{ id: "claude", available: true }, { id: "antigravity", available: false }]).map((c) => c.value), ["claude"]);
  assert.deepStrictEqual(T.sdkChoices(undefined, null), []);
});

test("load disables the SDK picker when /v1/settings omits taskBuilderSdk", async () => {
  const { els, open } = mountTaskSettings(async (url) => {
    if (url === "/v1/settings") return { ok: true, status: 200, json: async () => ({ taskSlotsTotal: 2 }) };
    return { ok: true, status: 200, json: async () => ({ sdks: [{ id: "claude", available: true }] }) };
  });
  await open();
  assert.strictEqual(els["task-sdk"].disabled, true);
  assert.strictEqual(els["task-sdk"].innerHTML, "");
  assert.match(els["task-sdk-state"].textContent, /did not report a default builder SDK/);
});

test("load resets stale hostSDKs and warns when /v1/sdks fails via HTTP, network, or bad JSON", async () => {
  let sdksResp = async () => ({ ok: true, status: 200, json: async () => ({ sdks: [{ id: "claude", available: true }, { id: "antigravity", available: false }] }) });
  const { els, warnings, open } = mountTaskSettings(async (url) => {
    if (url === "/v1/settings") return { ok: true, status: 200, json: async () => ({ taskSlotsTotal: 1, taskBuilderSdk: "claude" }) };
    return sdksResp();
  });
  await open();
  assert.strictEqual(els["task-sdk"].disabled, true);
  assert.ok(!els["task-sdk"].innerHTML.includes("antigravity"));

  const failures = [
    async () => ({ ok: false, status: 503, json: async () => ({}) }),
    async () => { throw new Error("network down"); },
    async () => ({ ok: true, status: 200, json: async () => { throw new SyntaxError("bad json"); } }),
  ];
  for (const fail of failures) {
    warnings.length = 0;
    sdksResp = fail;
    await open();
    assert.strictEqual(els["task-sdk"].disabled, false);
    assert.ok(els["task-sdk"].innerHTML.includes("antigravity"), "stale hostSDKs must not hide antigravity after /v1/sdks failure");
    assert.match(els["task-sdk-state"].textContent, /Host SDK list could not be read/);
    assert.strictEqual(warnings.length, 1);
  }
});

test("saving taskBuilderSdk requires daemon confirmation and surfaces failure after reload", async () => {
  let putReply = { ok: true, status: 200, json: async () => ({}) };
  let loads = 0;
  const { els, open } = mountTaskSettings(async (url, opts) => {
    if (opts && opts.method === "PUT") return putReply;
    if (url === "/v1/settings") { loads++; return { ok: true, status: 200, json: async () => ({ taskSlotsTotal: 1, taskBuilderSdk: "claude" }) }; }
    return { ok: true, status: 200, json: async () => ({ sdks: [{ id: "claude", available: true }, { id: "antigravity", available: true }] }) };
  });
  await open();
  els["task-sdk"].value = "antigravity";
  await els["task-sdk"].listeners.change();
  assert.strictEqual(loads, 2);
  assert.match(els["task-sdk-state"].textContent, /Couldn't save: daemon did not confirm taskBuilderSdk/);

  putReply = { ok: true, status: 200, json: async () => ({ taskBuilderSdk: "antigravity" }) };
  els["task-sdk"].value = "antigravity";
  await els["task-sdk"].listeners.change();
  assert.match(els["task-sdk"].innerHTML, /value="antigravity" selected/);
  assert.match(els["task-sdk-state"].textContent, /Antigravity/);
});
