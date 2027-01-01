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

test("the builder mode picker offers all five modes and hides an unavailable Always", () => {
  assert.deepStrictEqual(T.sdkChoices("filer", null).map((c) => [c.value, c.label, c.selected]), [
    ["filer", "Same as the filer", true],
    ["claude", "Always Claude", false],
    ["antigravity", "Always Antigravity", false],
    ["opencode", "Always OpenCode", false],
    ["codex", "Always Codex", false],
  ]);
  assert.deepStrictEqual(T.sdkChoices("opencode", [
    { id: "claude", available: true },
    { id: "antigravity", available: true },
    { id: "opencode", available: true },
    { id: "codex", available: false },
  ]).map((c) => [c.value, c.selected]), [
    ["filer", false], ["claude", false], ["antigravity", false], ["opencode", true],
  ]);
  assert.deepStrictEqual(T.sdkChoices("claude", [{ id: "claude", available: true }, { id: "antigravity", available: false }]).map((c) => c.value), ["filer", "claude"]);
  assert.deepStrictEqual(T.sdkChoices("codex", [{ id: "claude", available: true }, { id: "codex", available: false }]).map((c) => c.value), ["filer", "claude", "codex"]);
  assert.deepStrictEqual(T.sdkChoices(undefined, null), []);
});

test("modelRows is fail-closed when saved is missing and filters to available or saved SDKs", () => {
  assert.deepStrictEqual(T.modelRows(undefined, null), []);
  assert.deepStrictEqual(T.modelRows(null, []), []);
  const sdks = [
    { id: "claude", name: "Claude", available: true },
    { id: "antigravity", name: "Antigravity", available: false },
    { id: "opencode", name: "OpenCode", available: true, models: [{ value: "openai/gpt-5", name: "GPT-5" }] },
    { id: "codex", name: "Codex", available: false },
  ];
  const rows = T.modelRows({ codex: { hard: "o3" } }, sdks);
  assert.deepStrictEqual(rows.map((r) => r.id), ["claude", "opencode", "codex"]);
  assert.strictEqual(rows[0].normalPlaceholder, "opus");
  assert.strictEqual(rows[0].hardPlaceholder, "fable");
  assert.strictEqual(rows[1].normalPlaceholder, "harness default");
  assert.deepStrictEqual(rows[1].suggestions, [{ value: "openai/gpt-5", name: "GPT-5" }]);
  assert.strictEqual(rows[2].hard, "o3");
});

test("load disables the SDK picker when /v1/settings omits taskBuilderSdk", async () => {
  const { els, open } = mountTaskSettings(async (url) => {
    if (url === "/v1/settings") return { ok: true, status: 200, json: async () => ({ taskSlotsTotal: 2 }) };
    return { ok: true, status: 200, json: async () => ({ sdks: [{ id: "claude", available: true }] }) };
  });
  await open();
  assert.strictEqual(els["task-sdk"].disabled, true);
  assert.strictEqual(els["task-sdk"].innerHTML, "");
  assert.match(els["task-sdk-state"].textContent, /did not report a builder SDK mode/);
});

test("load resets stale hostSDKs and warns when /v1/sdks fails via HTTP, network, or bad JSON", async () => {
  let sdksResp = async () => ({ ok: true, status: 200, json: async () => ({ sdks: [{ id: "claude", available: true }, { id: "antigravity", available: false }] }) });
  const { els, warnings, open } = mountTaskSettings(async (url) => {
    if (url === "/v1/settings") return { ok: true, status: 200, json: async () => ({ taskSlotsTotal: 1, taskBuilderSdk: "claude" }) };
    return sdksResp();
  });
  await open();
  assert.strictEqual(els["task-sdk"].disabled, false);
  assert.ok(els["task-sdk"].innerHTML.includes('value="filer"'));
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

  putReply = { ok: true, status: 200, json: async () => ({ taskBuilderSdk: "filer" }) };
  els["task-sdk"].value = "filer";
  await els["task-sdk"].listeners.change();
  assert.match(els["task-sdk"].innerHTML, /value="filer" selected>Same as the filer/);
  assert.match(els["task-sdk-state"].textContent, /session that filed it/);
});

test("default builder models render with datalist, fail closed when omitted, and auto-save on change", async () => {
  let savedModels = { opencode: { normal: "openai/gpt-5" } };
  let putBodies = [];
  let putReply = () => ({ ok: true, status: 200, json: async () => ({ taskBuilderModels: savedModels }) });
  const { els, open } = mountTaskSettings(async (url, opts) => {
    if (opts && opts.method === "PUT") {
      const body = JSON.parse(opts.body);
      putBodies.push(body);
      if (body.taskBuilderModels) savedModels = body.taskBuilderModels;
      return putReply();
    }
    if (url === "/v1/settings") {
      return { ok: true, status: 200, json: async () => ({ taskSlotsTotal: 1, taskBuilderSdk: "filer", taskBuilderModels: savedModels }) };
    }
    return {
      ok: true, status: 200, json: async () => ({
        sdks: [
          { id: "claude", name: "Claude", available: true },
          { id: "opencode", name: "OpenCode", available: true, models: [{ value: "openai/gpt-5", name: "GPT-5" }] },
        ],
      }),
    };
  });
  await open();
  assert.ok(els["task-models"].innerHTML.includes('datalist id="task-models-list-opencode"'));
  assert.ok(els["task-models"].innerHTML.includes('value="openai/gpt-5"'));

  await els["task-models"].listeners.change({ target: { dataset: { sdk: "opencode", tier: "hard" }, value: " openai/o3 " } });
  assert.deepStrictEqual(putBodies[0], { taskBuilderModels: { opencode: { normal: "openai/gpt-5", hard: "openai/o3" } } });
  assert.strictEqual(els["task-models-state"].textContent, "Saved.");

  // Omitted taskBuilderModels fails closed (renders nothing).
  const failClosed = mountTaskSettings(async (url) => {
    if (url === "/v1/settings") return { ok: true, status: 200, json: async () => ({ taskSlotsTotal: 1, taskBuilderSdk: "filer" }) };
    return { ok: true, status: 200, json: async () => ({ sdks: [{ id: "claude", available: true }] }) };
  });
  await failClosed.open();
  assert.strictEqual(failClosed.els["task-models"].innerHTML, "");
  assert.match(failClosed.els["task-models-state"].textContent, /did not report default builder models/);
});
