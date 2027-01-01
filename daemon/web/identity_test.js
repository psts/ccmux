// Who the page says you are (identity.js), and the Copy button's words
// (dom.js). Run: node --test daemon/web/identity_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const settle = async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setImmediate(r)); };
const load = (ctx, files) => { for (const f of files) vm.runInContext(fs.readFileSync(path.join(__dirname, f), "utf8"), ctx, { filename: f }); };

// page loads both files over a whoami answer: an object is a 200, a number
// that status, "hang" never answers until its request is aborted.
function page(answer, stored) {
  const store = stored ? { "ccmux-user": stored } : {};
  const r = { asked: [], prompts: 0, timers: [] };
  const ctx = {
    console: { warn() {} }, document: { getElementById: () => null }, location: { host: "d" }, navigator: {}, AbortController,
    localStorage: { getItem: (k) => store[k] || null, setItem: (k, v) => { store[k] = v; } },
    prompt: () => { r.prompts++; return "Patric"; },
    setTimeout: (fn) => r.timers.push(fn), clearTimeout() {},
    fetch: (url, init) => {
      r.asked.push(url);
      if (answer === "hang") return new Promise((_ok, no) => { init.signal.onabort = () => no(new Error("aborted")); });
      const status = typeof answer === "number" ? answer : 200;
      return Promise.resolve({ ok: status === 200, status, json: async () => answer });
    },
  };
  vm.createContext(ctx);
  load(ctx, ["dom.js", "identity.js"]);
  return Object.assign(r, { ctx, name: () => ctx.getUser(), line: () => ctx.whoAmILine(), ask: () => ctx.askIdentityOnce() });
}
const carol = { login: "carol@example.com", display: "Carol", verified: true, vouched: true, source: "tailscale" };

test("who the daemon vouches for is the name, and nobody is asked for one", async () => {
  const p = page(carol);
  await p.ask();
  assert.equal(p.name(), "Carol");
  assert.equal(p.prompts, 0);
  assert.match(p.line(), /via Tailscale/);
  const q = page(carol, "Patric Sandelin");
  await Promise.all([q.ask(), q.ask()]);
  assert.deepEqual(q.asked, ["/v1/whoami?user=Patric%20Sandelin"], "asked once, with the stored name for the alias tier");
  assert.equal(q.name(), "Carol");
});

test("the line names the tier that vouched: an alias is not the machine's owner", async () => {
  const p = page({ ...carol, source: "alias" });
  await p.ask();
  assert.match(p.line(), /alias/);
  assert.doesNotMatch(p.line(), /owner/);
});

test("a name only echoed back is no identity: the page still asks for one, once", async () => {
  const p = page({ login: "typed", display: "typed", vouched: false });
  await p.ask();
  assert.match(p.line(), /^Not identified by Tailscale/);
  assert.equal(p.name() + p.name(), "PatricPatric");
  assert.equal(p.prompts, 1);
});

test("no answer, a refusal and a daemon too old are each said as what they are", async () => {
  const hung = page("hang");
  const asked = hung.ask();
  await settle();
  hung.timers.forEach((fn) => fn());
  await asked;
  assert.match(hung.line(), /^Couldn't reach ccmuxd/);
  const broken = page(500);
  await broken.ask();
  assert.match(broken.line(), /^Couldn't reach ccmuxd.*HTTP 500/);
  const old = page(404);
  await old.ask();
  assert.match(old.line(), /update ccmuxd/);
  assert.equal(old.name(), "Patric");
});

test("Copy says how it went, and nothing when there is nothing to copy", async () => {
  const p = page(carol), state = { textContent: "" };
  const copy = async (text, clipboard) => { p.ctx.navigator.clipboard = clipboard; await p.ctx.copyToClipboard(text, state); return state.textContent; };
  assert.equal(await copy("", undefined), "");
  assert.match(await copy("sk-x", undefined), /^Copy needs https/);
  assert.match(await copy("sk-x", { writeText: async () => { throw new Error("denied"); } }), /^Couldn't copy \(denied\)/);
  let wrote = "";
  assert.equal(await copy("sk-x", { writeText: async (t) => { wrote = t; } }), "Copied.");
  assert.equal(wrote, "sk-x");
});
