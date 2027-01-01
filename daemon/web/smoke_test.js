// Smoke test of the web page. Run: node daemon/web/smoke_test.js
//
// WHY THIS EXISTS: daemon/web has no build step, bundler or lint, and the
// syntax gate (`node --check`) only parses. A parse cannot see a name that is
// not there: that once shipped a sidebar that was empty on every load, because
// the code that filled it caught its own ReferenceError. This evaluates every
// script index.html loads, in its order, in a stubbed browser, lets the page
// start and its timers run once, and fails on any ReferenceError, also one the
// page caught and only logged.
//
// It is a SMOKE test, not a DOM: threads_test.js drives the page. If the page
// starts touching something new at load, add a stub here.
"use strict";
const fs = require("fs");
const path = require("path");
const vm = require("vm");

const read = (f) => fs.readFileSync(path.join(__dirname, f), "utf8");
const settle = async () => { for (let i = 0; i < 20; i++) await new Promise((r) => setImmediate(r)); };

const failures = [];
const fail = (what, e) => failures.push(`${what}: ${(e && e.stack) || e}`);
// An error made inside the vm is not an instance of this realm's classes.
const isMissingName = (e) => !!e && (e.name === "ReferenceError" || isMissingName(e.cause) || /ReferenceError|is not defined/.test(String(e.message || e)));
const logged = (...args) => { for (const a of args) if (isMissingName(a)) fail("logged by the page", a); };
process.on("unhandledRejection", (e) => fail("unhandled rejection", e));

// A permissive element: anything asked of it is another one, so the page can
// chain DOM calls without this file modelling any of them.
const el = () => new Proxy(function () {}, {
  get: (_t, k) => {
    if (k === Symbol.toPrimitive) return () => 0;
    if (k === Symbol.iterator) return [][Symbol.iterator].bind([]);
    if (k === "then" || k === "parentNode" || k === "nextSibling" || k === "firstChild") return undefined;
    if (k === "children" || k === "childNodes" || k === "options" || k === "querySelectorAll") return k === "querySelectorAll" ? () => [] : [];
    if (k === "value" || k === "textContent" || k === "className" || k === "innerHTML") return "";
    return k === "length" ? 0 : el();
  },
  set: () => true,
  apply: () => el(),
});

const repo = { id: "ws1", name: "app", repoPath: "/p/app", status: "live", git: { isGitRepo: true, branch: "main" } };
const lead = { id: "s1", workspaceId: "ws1", kind: "lead", cwd: "/p/app", model: "", state: "running", attention: "idle", paneId: "p1", createdAt: 1 };
const answers = {
  "/v1/windows": [{ id: "w1", name: "Mixed", workspaceIds: ["ws1"] }], "/v1/workspaces": [repo], "/v1/sessions": { sessions: [lead] },
  "/v1/tasks": { tasks: [], counts: {} }, "/v1/whoami": { vouched: true, login: "pat@example.invalid", display: "Pat" },
};

function browser(asked, timers) {
  const ctx = {
    console: { log() {}, info() {}, warn: logged, error: logged },
    document: new Proxy({}, { get: (_t, k) => (k === "visibilityState" ? "visible" : k === "readyState" ? "complete" : k === "querySelectorAll" ? () => [] : el()), set: () => true }),
    location: { search: "?s=s1", protocol: "http:", host: "d", origin: "http://d", href: "http://d/?s=s1", pathname: "/", reload() {} },
    history: { state: null, pushState() {}, replaceState() {}, go() {}, back() {} },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    navigator: { userAgent: "node", serviceWorker: { register: async () => el(), addEventListener() {} } },
    fetch: async (url) => {
      const at = String(url).split("?")[0];
      asked.push(at);
      return { ok: true, status: 200, json: async () => answers[at] || {}, text: async () => "" };
    },
    WebSocket: function (url) { asked.push(String(url)); return { send() {}, close() {} }; },
    matchMedia: () => ({ matches: false, addEventListener() {} }), addEventListener() {}, getComputedStyle: () => el(),
    requestAnimationFrame: (fn) => timers.push(fn), setTimeout: (fn) => timers.push(fn), setInterval: (fn) => timers.push(fn), clearTimeout() {}, clearInterval() {},
    caches: { open: async () => ({ match: async () => undefined, delete: async () => true, put: async () => {} }) },
    confirm: () => true, prompt: () => "Pat", alert() {}, open: () => null,
    URL, URLSearchParams, AbortController, Blob, TextEncoder, TextDecoder, Event: function (type) { this.type = type; },
  };
  ctx.window = ctx;
  return vm.createContext(ctx);
}

(async () => {
  const scripts = [...read("index.html").matchAll(/<script src="\/([^"]+)"/g)].map((m) => m[1]);
  if (scripts.length < 50) fail("index.html", `only ${scripts.length} scripts found; the pattern no longer matches the page`);
  const asked = [], timers = [];
  const ctx = browser(asked, timers);
  for (const f of scripts) {
    try {
      vm.runInContext(f === "build.js" ? 'window.ccmuxBuild = "test";' : read(f), ctx, { filename: f });
    } catch (e) { fail(`${f} did not load`, e); }
  }
  await settle();
  for (const fn of timers.splice(0)) {
    try { await fn(); } catch (e) { if (isMissingName(e)) fail("a timer", e); }
  }
  await settle();
  // The page really started: it read its lists and opened its two streams.
  for (const want of ["/v1/workspaces", "/v1/sessions", "/v1/windows", "/v1/tasks", "/v1/events", "/v1/sessions/s1/ws", "/v1/health"]) {
    if (!asked.some((u) => u.split("?")[0].endsWith(want))) fail("the page never asked for", want);
  }
  for (const f of failures) console.error("FAIL: " + f);
  console.log(failures.length === 0 ? "web page smoke: ok" : `web page smoke: ${failures.length} failure(s)`);
  process.exit(failures.length === 0 ? 0 : 1);
})();
