// Tests for agentmodal.js: runner SDK dropdown options with /v1/sdks
// availability, walls checkbox copy, and vendor-agnostic capabilities label.
// Run: node --test daemon/web/agentmodal_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

function mountAgentModal(fetchImpl) {
  const nodes = new Map();
  const makeNode = () => {
    const n = {
      innerHTML: "",
      textContent: "",
      value: "",
      checked: false,
      readOnly: false,
      disabled: false,
      dataset: {},
      options: [],
      classList: { add() {}, remove() {}, toggle() {} },
      focus() {},
      add(opt) { this.options.push(opt); },
      appendChild() {},
      querySelector(sel) {
        if (!nodes.has(sel)) nodes.set(sel, makeNode());
        return nodes.get(sel);
      },
    };
    return n;
  };
  const root = makeNode();
  // Keep options array synced when innerHTML sets <option> tags.
  const harnessNode = makeNode();
  Object.defineProperty(harnessNode, "innerHTML", {
    get() { return this._html || ""; },
    set(v) {
      this._html = String(v);
      this.options = [...this._html.matchAll(/<option value="([^"]*)">([^<]*)<\/option>/g)]
        .map((m) => ({ value: m[1], text: m[2] }));
    },
  });
  nodes.set(".am-harness", harnessNode);

  let capsFilled = null;
  const ctx = {
    $: (id) => (id === "agent-modal" ? root : makeNode()),
    esc: (s) => String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;"),
    Option: function (text, value) { return { text, value }; },
    document: { createElement: () => makeNode() },
    ccmuxSettings: { addEditor() {} },
    ccmuxAgentCaps: { mount() {}, fill: async (a) => { capsFilled = a; }, value: () => ({}) },
    fetch: (...args) => fetchImpl(...args),
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "agentmodal.js"), "utf8"), ctx, { filename: "agentmodal.js" });
  return {
    modal: ctx.window.ccmuxAgentModal,
    root,
    nodes,
    harnessNode,
    getCapsFilled: () => capsFilled,
  };
}

test("agent modal populates all four runner SDKs with /v1/sdks availability plus custom harnesses", async () => {
  const asked = [];
  const { modal, root, harnessNode } = mountAgentModal(async (url) => {
    asked.push(url);
    if (url === "/v1/sdks") {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          sdks: [
            { id: "claude", available: true },
            { id: "antigravity", available: true },
            { id: "opencode", available: false },
            { id: "codex", available: true },
          ],
        }),
      };
    }
    return { ok: true, status: 200, json: async () => ({}) };
  });

  await modal.open(null, {
    harnesses: [
      { name: "claude" },
      { name: "opencode" },
      { name: "pi" },
    ],
    llmAccounts: [],
  });

  assert.ok(asked.includes("/v1/sdks"), "modal open must fetch /v1/sdks");
  assert.deepStrictEqual(
    harnessNode.options.map((o) => [o.value, o.text]),
    [
      ["", "default harness"],
      ["claude", "claude"],
      ["antigravity", "antigravity"],
      ["opencode", "opencode (unavailable)"],
      ["codex", "codex"],
      ["pi", "pi"],
    ],
  );
  const bodyHtml = root.querySelector(".agent-modal-body").innerHTML;
  assert.match(bodyHtml, /antigravity, opencode, codex: srt sandbox walls/);
  assert.ok(!bodyHtml.includes("Capabilities (claude)"), "Capabilities section should not be labeled (claude) only");
  assert.ok(bodyHtml.includes("<summary>Capabilities</summary>"));
});

test("agent modal preserves existing harness selection when /v1/sdks refreshes options", async () => {
  const { modal, harnessNode } = mountAgentModal(async (url) => {
    if (url === "/v1/sdks") {
      return {
        ok: true,
        status: 200,
        json: async () => ({
          sdks: [
            { id: "claude", available: true },
            { id: "antigravity", available: false },
            { id: "opencode", available: true },
            { id: "codex", available: true },
          ],
        }),
      };
    }
    return { ok: true, status: 200, json: async () => ({ skills: [], servers: [], instances: [] }) };
  });

  await modal.open(
    { name: "radar", description: "Reads feeds", harness: "antigravity", walls: true },
    { harnesses: [{ name: "claude" }], llmAccounts: [] },
  );

  assert.strictEqual(harnessNode.value, "antigravity");
  assert.ok(harnessNode.options.some((o) => o.value === "antigravity" && o.text === "antigravity (unavailable)"));
});
