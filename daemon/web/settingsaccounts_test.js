// Settings > Accounts (settingsaccounts.js) and its editor.
// Run: node --test daemon/web/settingsaccounts_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const settle = async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setImmediate(r)); };
const check = (what, cond, detail) => assert.ok(cond, what + (detail ? ": " + detail : ""));
const load = (ctx, files) => { for (const f of files) vm.runInContext(fs.readFileSync(path.join(__dirname, f), "utf8"), ctx, { filename: f }); };

// A permissive element: anything asked of it is another one.
const el = () => new Proxy(function () {}, { get: (_t, k) => (k === Symbol.toPrimitive ? () => 0 : k === "length" ? 0 : el()), set: () => true, apply: () => el() });

test("Manual only: a pill on the row, kept by the editor, and a save is told to the page", async () => {
  const ctx = { console, Symbol, setTimeout, clearTimeout };
  ctx.window = ctx;
  vm.createContext(ctx);
  const r = { ctx };
  const rows = [];
  const elems = {
    "llm-accounts": { innerHTML: "", appendChild: (el) => rows.push(el) },
    "llm-route": { innerHTML: "", value: "", appendChild() {}, addEventListener() {} },
    "llm-route-state": { textContent: "" },
    "llm-state": { textContent: "" },
    "llm-account-add": { addEventListener(t, fn) { if (t === "click") this.click = fn; } },
    "llm-modal-title": { textContent: "" },
    "llm-modal-state": { textContent: "" },
    "llm-modal-close": { onclick: null },
    "llm-modal-save": { onclick: null, disabled: false },
  };
  const inputs = {
    ".lm-name": { value: "", readOnly: false, title: "", focus() {} },
    ".lm-kind": { value: "openai", addEventListener() {} },
    ".lm-url": { value: "", placeholder: "" },
    ".lm-key": { value: "", placeholder: "" },
    ".lm-key-show": { classList: { toggle() {} }, addEventListener() {} },
    ".lm-key-shown": { classList: { add() {}, remove() {} } },
    ".lm-key-value": { textContent: "" },
    ".lm-key-copy": { addEventListener() {} },
    ".lm-aliases": { value: "" },
    ".lm-model-pick": { innerHTML: "", options: [{ textContent: "" }], addEventListener() {}, appendChild() {} },
    ".lm-manual": { checked: false },
    ".lm-status": { textContent: "" },
    ".llm-modal-body": { innerHTML: "" },
  };
  let savedList = null, putShouldFail = false;
  const dispatched = [];
  const modal = {
    dataset: {},
    classList: { add() {}, remove() {} },
    querySelector: (sel) => inputs[sel] || el(),
  };
  const fakeSettings = {
    addTab: (t) => { fakeSettings.tab = t; },
    addEditor: () => modal,
    read: async () => ({
      llmAccounts: [
        { name: "openrouter", kind: "openai", baseURL: "https://openrouter.ai/api", apiKeySet: true, manualOnly: true },
        { name: "claude-main", kind: "claude", apiKeySet: true, manualOnly: false },
      ],
      llmAccountStatus: [],
      llmRoute: "",
    }),
    put: async (body) => {
      if (putShouldFail) throw new Error("refused");
      savedList = body.llmAccounts;
      return { llmAccounts: body.llmAccounts, llmAccountStatus: [], llmRoute: "" };
    },
  };
  r.ctx.ccmuxSettings = fakeSettings;
  r.ctx.document = new Proxy({}, {
    get: (_t, k) => (k === "getElementById" ? (id) => elems[id] || el()
      : k === "dispatchEvent" ? (ev) => { dispatched.push(ev); }
      : k === "createElement" ? () => ({ className: "", innerHTML: "", querySelector: () => ({ onclick: null }) })
      : el()),
  });
  r.ctx.fetch = async (u) => {
    if (String(u) === "/v1/settings") return { ok: true, status: 200, json: async () => fakeSettings.read() };
    return { ok: true, status: 200, json: async () => ({ models: [] }) };
  };
  load(ctx, ["dom.js", "settingsllm.js", "settingsllmedit.js", "settingsaccounts.js"]);
  await fakeSettings.tab.opened();
  check("manualOnly account row renders a manual pill",
    rows.length === 2 && rows[0].innerHTML.includes("llm-manual-pill") && !rows[1].innerHTML.includes("llm-manual-pill"),
    rows.map((x) => x.innerHTML).join(" || "));
  elems["llm-account-add"].click();
  inputs[".lm-name"].value = "z.ai";
  inputs[".lm-kind"].value = "anthropic";
  inputs[".lm-url"].value = "https://api.z.ai/api/anthropic";
  inputs[".lm-key"].value = "sk-test";
  inputs[".lm-manual"].checked = true;
  await elems["llm-modal-save"].onclick();
  check("saveAccounts dispatches ccmux-accounts-changed with saved accounts",
    dispatched.length === 1 && dispatched[0].type === "ccmux-accounts-changed"
    && Array.isArray(dispatched[0].detail.accounts) && dispatched[0].detail.accounts.some((a) => a.name === "z.ai"),
    JSON.stringify(dispatched));
  putShouldFail = true;
  elems["llm-account-add"].click();
  inputs[".lm-name"].value = "bad";
  inputs[".lm-url"].value = "https://bad.invalid";
  inputs[".lm-key"].value = "sk-bad";
  await elems["llm-modal-save"].onclick();
  check("refused saveAccounts does not dispatch ccmux-accounts-changed", dispatched.length === 1, String(dispatched.length));
  putShouldFail = false;
  r.ctx.ccmuxLLMEditor.open(
    { name: "openrouter", kind: "openai", baseURL: "https://openrouter.ai/api", apiKeySet: true, manualOnly: true },
    { health: "", CANCELLED: Symbol("c"), say() {}, queueSave: async (fn) => fakeSettings.put({ llmAccounts: fn((await fakeSettings.read()).llmAccounts) }) },
  );
  check("account editor populates lm-manual checkbox from account", inputs[".lm-manual"].checked === true);
  inputs[".lm-manual"].checked = false;
  await elems["llm-modal-save"].onclick();
  check("saving account editor sends updated manualOnly value",
    Array.isArray(savedList) && savedList[0].name === "openrouter" && savedList[0].manualOnly === false,
    JSON.stringify(savedList));
});
