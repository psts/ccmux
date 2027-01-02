// node --test threads_test.js
//
// The thread page, booted in a small fake browser: every script index.html
// loads, in its order, against a DOM that keeps a real tree (so a click
// finds the handler the page put there) and a daemon that records what it
// was asked. `node --check` only parses; this evaluates the page and drives
// what a human does on it: pick a repo, send the first message, answer a
// card, switch model, lose the connection.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

// --- the fake DOM ---

function simple(sel) {
  const m = /^([a-zA-Z]+)?(#[\w-]+)?((?:\.[\w-]+)*)(\[([\w-]+)="([^"]*)"\])?$/.exec(sel);
  if (!m) throw new Error("selector not supported by the fake DOM: " + sel);
  return { tag: m[1], id: m[2] && m[2].slice(1), classes: m[3] ? m[3].split(".").filter(Boolean) : [], attr: m[5], value: m[6] };
}

class Node {
  constructor(tag) {
    this.tagName = tag.toUpperCase();
    this.children = [];
    this.parentNode = null;
    this.className = "";
    this.dataset = {};
    this.style = {};
    this.attrs = {};
    this.value = "";
    this.text = "";
  }
  get classList() {
    const set = () => new Set(this.className.split(/\s+/).filter(Boolean));
    const put = (s) => { this.className = [...s].join(" "); };
    return {
      contains: (c) => set().has(c),
      add: (c) => put(set().add(c)),
      remove: (c) => { const s = set(); s.delete(c); put(s); },
      toggle: (c, on) => { const s = set(); const want = on === undefined ? !s.has(c) : !!on; if (want) s.add(c); else s.delete(c); put(s); return want; },
    };
  }
  get textContent() { return this.tagName === "#TEXT" ? this.text : this.children.map((c) => c.textContent).join(""); }
  set textContent(v) { this.children.forEach((c) => { c.parentNode = null; }); this.children = v === "" || v == null ? [] : [Object.assign(new Node("#text"), { text: String(v), parentNode: this })]; }
  // Markup set on a node keeps what page code looks up afterwards: every
  // element in it that has an id, hung flat under the node (see page()).
  set innerHTML(html) { this.textContent = ""; this.insertAdjacentHTML("beforeend", html); }
  insertAdjacentHTML(_where, html) { for (const el of this.ownerDocument.withIds(String(html))) this.appendChild(el); }
  get firstChild() { return this.children[0] || null; }
  get nextSibling() { const sibs = this.parentNode ? this.parentNode.children : []; return sibs[sibs.indexOf(this) + 1] || null; }
  get childElementCount() { return this.children.filter((c) => c.tagName !== "#TEXT").length; }
  get isConnected() { return true; }
  contains(n) { for (let p = n; p; p = p.parentNode) if (p === this) return true; return false; }
  remove() { if (this.parentNode) this.parentNode.children = this.parentNode.children.filter((c) => c !== this); this.parentNode = null; }
  insertBefore(node, before) {
    node.remove();
    node.parentNode = this;
    const i = before ? this.children.indexOf(before) : -1;
    if (i < 0) this.children.push(node); else this.children.splice(i, 0, node);
    return node;
  }
  appendChild(node) { return this.insertBefore(node, null); }
  append(...nodes) { nodes.forEach((n) => this.appendChild(n)); }
  prepend(node) { this.insertBefore(node, this.children[0] || null); }
  replaceWith(node) { const p = this.parentNode; p.insertBefore(node, this); this.remove(); }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  addEventListener(type, fn) { this["on" + type] = fn; }
  focus() { this.ownerDocument.activeElement = this; }
  setSelectionRange(a, b) { this.selectionStart = a; this.selectionEnd = b; }
  click() { if (!this.disabled && this.onclick) return this.onclick({ target: this, preventDefault() {} }); }
  matches(sel) {
    const s = simple(sel);
    if (s.tag && s.tag.toUpperCase() !== this.tagName) return false;
    if (s.id && this.id !== s.id) return false;
    if (s.attr && this.dataset[s.attr.replace(/^data-/, "")] !== s.value) return false;
    return s.classes.every((c) => this.classList.contains(c));
  }
  all() { return this.children.flatMap((c) => (c.tagName === "#TEXT" ? [] : [c, ...c.all()])); }
  querySelectorAll(sel) {
    const parts = sel.trim().split(/\s+/);
    const last = parts.pop();
    const under = (node, rest) => {
      if (!rest.length) return true;
      for (let p = node.parentNode; p; p = p.parentNode) if (p.matches && p.tagName !== "#TEXT" && p.matches(rest[rest.length - 1])) return under(p, rest.slice(0, -1));
      return false;
    };
    return this.all().filter((n) => n.matches(last) && under(n, parts));
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

// page builds the document index.html describes: every element that has an
// id, hung flat under the body with its tag and classes.
// Markup a script adds later (the Settings window makes its own) goes through
// the same reading: its elements with an id, findable by that id.
function page() {
  const html = fs.readFileSync(path.join(__dirname, "index.html"), "utf8");
  const body = new Node("body");
  const byId = new Map();
  const doc = {
    body, activeElement: null, visibilityState: "visible", title: "", handlers: {},
    createElement: (tag) => Object.assign(new Node(tag), { ownerDocument: doc }),
    createTextNode: (text) => Object.assign(new Node("#text"), { text: String(text) }),
    getElementById: (id) => byId.get(id) || null,
    querySelector: (sel) => body.querySelector(sel),
    querySelectorAll: (sel) => body.querySelectorAll(sel),
    addEventListener: (type, fn) => { doc.handlers[type] = fn; },
    dispatchEvent: (ev) => { if (doc.handlers[ev.type]) doc.handlers[ev.type](ev); },
    withIds: (markup) => [...markup.matchAll(/<(\w+)([^>]*\bid="([^"]+)"[^>]*)>/g)].map((m) => {
      const el = doc.createElement(m[1]);
      el.id = m[3];
      el.className = (/\bclass="([^"]*)"/.exec(m[2]) || [, ""])[1];
      byId.set(el.id, el);
      return el;
    }),
  };
  body.ownerDocument = doc;
  body.insertAdjacentHTML("beforeend", html);
  byId.get("composer").appendChild(doc.createElement("label"));
  return doc;
}

// --- the fake daemon and browser ---

const scripts = [...fs.readFileSync(path.join(__dirname, "index.html"), "utf8").matchAll(/<script src="\/([^"]+)"/g)].map((m) => m[1]).filter((f) => f !== "build.js" && f !== "update.js");

const repo = { id: "ws1", name: "app", repoPath: "/p/app", git: { isGitRepo: true, branch: "dev" } };
const lead = { id: "lead1", workspaceId: "ws1", kind: "lead", cwd: "/p/app", model: "", state: "running", attention: "idle", paneId: "pane1", createdAt: 1 };

async function boot(opts = {}) {
  const doc = page();
  const book = { calls: [], sockets: [], timers: [], intervals: [], frames: [], pushed: [], opened: [], stash: opts.stash };
  const workspaces = opts.workspaces || [repo];
  const lists = { windows: opts.windows || [{ id: "w1", name: "ChartLabs", workspaceIds: workspaces.map((w) => w.id) }], workspaces, sessions: opts.sessions || [] };
  const routes = [
    ...(opts.routes || []), // a case's own answers win over the usual ones
    [/^GET \/v1\/windows/, () => lists.windows], [/^GET \/v1\/workspaces$/, () => lists.workspaces], [/^GET \/v1\/sessions$/, () => ({ sessions: lists.sessions })],
    [/^GET \/v1\/workspaces\/[^/]+\/docs$/, () => ({ dir: "/p/app/.ccmux/docs", tracked: false, docs: [], recent: [] })],
    [/^GET \/v1\/workspaces\/[^/]+\/scratchpad/, () => ({ content: "", updatedAt: 0, updatedBy: "" })],
    [/^GET \/v1\/workspaces\/[^/]+\/dev-server$/, () => ({ state: "stopped", wanted: false, why: "No dev command: none is saved and none was found in the repo's files." })],
    [/^GET \/v1\/whoami/, () => ({ vouched: true, login: "pat@example.invalid", display: "Pat" })],
    [/^POST \/v1\/sessions$/, (body) => { const made = { ...lead, id: body.kind === "lead" ? "lead1" : body.kind === "coworker" ? "cw1" : "t1", kind: body.kind || "", title: body.title || "", name: body.name || "", sdk: body.sdk || "", model: body.model || "" }; lists.sessions = [...lists.sessions, made]; return made; }],
    [/^POST \/v1\/sessions\/[^/]+\/images$/, () => ({ name: "0123456789abcdef0123456789abcdef.png" })],
  ];
  const fetch = async (url, init = {}) => {
    const method = init.method || "GET";
    if (opts.listsWait && /^\/v1\/(windows|workspaces|sessions)$/.test(url) && method === "GET") await opts.listsWait;
    const body = typeof init.body === "string" ? JSON.parse(init.body) : init.body;
    book.calls.push({ method, url: String(url), body });
    const hit = routes.find(([re]) => re.test(method + " " + url));
    const out = hit ? await hit[1](body, String(url)) : {};
    if (out && out.fail) return { ok: false, status: out.fail, json: async () => ({ error: out.error, code: out.code }), text: async () => out.error };
    return { ok: true, status: 200, json: async () => out };
  };
  const ctx = {
    console, document: doc, fetch, URLSearchParams, URL: Object.assign(function (...a) { return new URL(...a); }, { createObjectURL: () => "blob:x", revokeObjectURL() {} }), Blob,
    location: { search: opts.search || "", protocol: "http:", host: "d", href: opts.phone ? "/" + (opts.search || "") : "" },
    history: {
      state: opts.state || null,
      pushState(state, _t, url) { this.state = state; book.pushed.push(url); },
      replaceState(state, _t, url) { this.state = state; (book.replaced ||= []).push(url); },
      go(n) { book.wentBack = n; },
      // Back to what was there before the last push, as the document reader uses it.
      back() { this.state = null; if (book.winpopstate) book.winpopstate(); },
    },
    localStorage: opts.storage || { getItem: (k) => (k === "ccmux-user" ? "stored-name" : null) }, navigator: opts.push ? pushBrowser(book).navigator : {},
    WebSocket: function (url) { const s = { url: String(url), readyState: 1, sent: [], send: (x) => s.sent.push(JSON.parse(x)), close() { s.closed = true; } }; book.sockets.push(s); return s; },
    requestAnimationFrame: (fn) => book.frames.push(fn), setTimeout: (fn, ms) => { book.timers.push({ fn, ms }); return book.timers.length; }, clearTimeout() {}, setInterval: (fn, ms) => { book.intervals.push({ fn, ms }); },
    open: (url, target) => book.opened.push([url, target]),
    addEventListener: (type, fn) => { book["win" + type] = fn; }, confirm: opts.confirm || (() => true), prompt: opts.prompt || (() => "Renamed"), createImageBitmap: async () => ({ width: 10, height: 10 }),
    // The Settings window's tabs: identity.js bounds its whoami read, and the
    // Agents tab says on document when it read the bases.
    AbortController, Event: function (type) { this.type = type; },
    // A phone: the list and the view are two screens (threads.css, threadphone.js).
    ...(opts.phone ? { matchMedia: (q) => ({ matches: q === "(max-width: 900px)", addEventListener() {} }) } : {}),
    ...(opts.push ? pushBrowser(book).globals : {}),
    ...(opts.globals || {}), // a case's own browser parts (an IntersectionObserver)
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  for (const f of scripts) vm.runInContext(fs.readFileSync(path.join(__dirname, f), "utf8"), ctx, { filename: f });
  const settle = async () => { for (let i = 0; i < 12; i++) await new Promise((r) => setImmediate(r)); book.frames.splice(0).forEach((fn) => fn()); };
  await settle();
  const $ = (id) => doc.getElementById(id);
  const stream = () => book.sockets.filter((s) => s.url.includes("/ws?")).pop();
  const frame = async (f) => { stream().onmessage({ data: JSON.stringify(f) }); await settle(); };
  return { doc, book, $, settle, stream, frame, lists, posts: () => book.calls.filter((c) => c.method === "POST"), where: () => ctx.location.href };
}

// pushBrowser is a browser that can do web push, for the Notifications tab:
// a service worker that registers, a push manager that holds one
// subscription, and a cache whose every open is counted (the stash a
// notification tap waits in). Made once per boot and kept on the book.
function pushBrowser(book) {
  if (book.push) return book.push;
  Object.assign(book, { swMessage: [], cacheOpens: 0, stash: book.stash || "", subscription: null });
  const made = { endpoint: "https://push.example.invalid/abc", toJSON: () => ({ endpoint: made.endpoint, keys: { p256dh: "k", auth: "a" } }), unsubscribe: async () => { book.subscription = null; } };
  const reg = { pushManager: { getSubscription: async () => book.subscription, subscribe: async () => { book.subscription = made; return made; } } };
  book.push = {
    navigator: { userAgent: "node", serviceWorker: { register: async () => reg, ready: Promise.resolve(reg), addEventListener: (type, fn) => { if (type === "message") book.swMessage.push(fn); } } },
    globals: {
      PushManager: function () {}, Notification: { permission: "default", requestPermission: async () => "granted" },
      atob: (x) => Buffer.from(x, "base64").toString("binary"), Uint8Array,
      caches: { open: async () => { book.cacheOpens++; return { match: async () => (book.stash ? { text: async () => book.stash } : undefined), delete: async () => { book.stash = ""; return true; } }; } },
    },
  };
  return book.push;
}

const snapshot = (over = {}) => ({ t: "snapshot", boot: "b1", seq: 5, data: { messages: [{ info: { id: "u1", role: "user" }, parts: [{ id: "u1.0", messageID: "u1", type: "text", text: "hello there" }] }], permissions: [], questions: [], info: {}, todos: [], ...over } });
const question = { id: "qqqqq", questions: [{ question: "Red or blue?", header: "Colour", options: [{ label: "Red", description: "warm" }, { label: "Blue", description: "cool" }], multiple: false, custom: true }] };

test("the page boots: the sidebar from the daemon's lists, the firehose under the vouched name", async () => {
  const p = await boot({ sessions: [lead] });
  assert.deepEqual(p.$("tree").querySelectorAll(".group-name").map((n) => n.textContent), ["ChartLabs"]);
  assert.deepEqual(p.$("tree").querySelectorAll(".row-name").map((n) => n.textContent), ["app"]);
  assert.equal(p.$("tree").querySelector(".branch"), null, "the branch is in the Git tab, not the sidebar");
  assert.equal(p.book.sockets[0].url, "ws://d/v1/events?user=Pat&device=web");
  p.book.sockets[0].onopen();
  assert.deepEqual(p.book.sockets[0].sent, [{ t: "focus", present: true }], "a person at this page counts as at a screen");
  assert.equal(p.$("composer").classList.contains("hidden"), true, "nothing picked, nothing to write to");
});

test("a repo with no lead opens its Dashboard, and the Claude tab opens a draft whose first message makes the lead", async () => {
  const p = await boot({ routes: [[/^GET \/v1\/settings$/, () => ({ defaultSessionSdk: "claude", llmAccounts: [] })]] });
  p.$("tree").querySelector(".row").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?ws=ws1&tab=dashboard");
  assert.equal(p.$("page").classList.contains("dash-mode"), true);
  assert.equal(p.$("title").textContent, "app");
  assert.equal(p.$("repo-tabs").classList.contains("hidden"), false, "top tab strip shows on a repo");
  assert.ok(p.$("repo-tabs").querySelector("#add-coworker"), "tab strip offers + Co-worker");
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "lead-draft").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?ws=ws1&new=lead");
  assert.equal(p.posts().length, 0, "looking at a repo starts nothing");
  assert.equal(p.$("title").textContent, "app");
  p.$("input").value = "What landed since yesterday?";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [
    ["/v1/sessions", { cwd: "/p/app", workspaceId: "ws1", sdk: "claude", model: "", advisor: "", kind: "lead" }],
    ["/v1/sessions/lead1/prompt", { text: "What landed since yesterday?", sender: "Pat", images: [] }],
  ]);
  assert.equal(p.book.pushed.pop(), "/?s=lead1");
  assert.match(p.stream().url, /\/v1\/sessions\/lead1\/ws\?boot=&after=0&tail=50$/);
  assert.equal(p.$("input").value, "", "sent, so the composer is empty");
});

test("a draft offers the commands its repo's last session said, before its own session starts", async () => {
  const kept = { "ccmux-user": "stored-name" };
  const storage = { getItem: (k) => kept[k] || null, setItem: (k, v) => { kept[k] = v; } };
  const seen = await boot({ sessions: [lead], search: "?s=lead1", storage });
  await seen.frame(snapshot({ info: { commands: [{ name: "review", description: "Review the diff", hint: "" }, { name: "doctor", description: "", hint: "" }], terminalCommands: ["doctor"] } }));
  const p = await boot({ sessions: [lead], search: "?ws=ws1&new=thread", storage });
  p.$("input").value = "/";
  p.$("input").oninput();
  assert.deepEqual(p.$("commands").querySelectorAll(".cmd-name").map((n) => n.textContent), ["/review"], "terminal-only commands stay hidden");
  assert.equal(p.posts().length, 0, "showing the list starts nothing");
  const cold = await boot({ search: "?ws=ws1&new=thread" });
  cold.$("input").value = "/";
  cold.$("input").oninput();
  assert.equal(cold.$("commands").classList.contains("hidden"), true, "no list: no menu over the line being typed");
  p.$("input").value = "/nosuch";
  p.$("input").oninput();
  assert.equal(p.$("commands").classList.contains("hidden"), true, "nothing matches: no menu either");
});

test("a session's commands are remembered even when its snapshot lands before the lists", async () => {
  const kept = {};
  const storage = { getItem: (k) => kept[k] || null, setItem: (k, v) => { kept[k] = v; } };
  let lists;
  const p = await boot({ sessions: [lead], search: "?s=lead1", storage, listsWait: new Promise((r) => { lists = r; }) });
  await p.frame(snapshot({ info: { commands: [{ name: "review", description: "", hint: "" }] } }));
  assert.equal(kept["ccmux-thread-commands"], undefined, "whose session it is is not known yet");
  lists();
  await p.settle();
  assert.deepEqual(Object.keys(JSON.parse(kept["ccmux-thread-commands"])), ["ws1:lead"]);
});

test("a message that cannot be sent stays where it was sent, says why, and is sent again by Retry", async () => {
  let fail = true;
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [[/^POST \/v1\/sessions\/lead1\/prompt/, () => (fail ? { fail: 409, error: "this session has ended; start a new one" } : { id: "p1" })]] });
  p.$("input").value = "still there?";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.equal(p.$("input").value, "", "the text stays in the conversation, not the composer");
  const line = p.$("blocks").querySelector(".sending");
  assert.equal(line.className, "sending failed");
  assert.match(line.textContent, /^Not sent: this session has ended; start a new one/);
  fail = false;
  line.querySelectorAll("button").find((b) => b.textContent === "Retry").click();
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.body.text), ["still there?", "still there?"]);
  assert.equal(p.$("blocks").querySelector(".sending").textContent, "Sent, waiting for Claude");
});

test("a failed message holds the ones after it until it is removed, and stays in its own conversation", async () => {
  const other = { ...lead, id: "t2", kind: "coworker", title: "Other", createdAt: 2 };
  let n = 0;
  const p = await boot({ sessions: [lead, other], search: "?s=lead1", routes: [[/^POST \/v1\/sessions\/lead1\/prompt/, () => (++n === 1 ? { fail: 500, error: "boom" } : { id: "p" + n })]] });
  const tab = (id) => p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === id);
  p.$("input").value = "first";
  p.$("composer").onsubmit({ preventDefault() {} });
  p.$("input").value = "second";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.body.text), ["first"], "second does not go ahead of first");
  assert.deepEqual(p.$("blocks").querySelectorAll(".sending").map((x) => x.textContent.split(" Retry")[0]), ["Not sent: boom", "Waits for the message above"]);
  tab("t2").click();
  await p.settle();
  assert.equal(p.$("input").value, "", "nothing of lead1's lands in another conversation's composer");
  assert.equal(p.$("blocks").querySelectorAll(".b-user").length, 0);
  tab("lead1").click();
  await p.settle();
  p.$("blocks").querySelector(".sending").querySelectorAll("button").find((b) => b.textContent === "Remove").click();
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.body.text), ["first", "second"], "removing first lets second go");
  assert.deepEqual(p.$("blocks").querySelectorAll(".bubble").map((x) => x.textContent), ["second"]);
});

test("a message shows the moment it is sent, and gives way to its turn once the stream has it", async () => {
  let answer;
  const held = new Promise((r) => { answer = r; });
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [[/^POST \/v1\/sessions\/lead1\/prompt/, () => held]] });
  await p.frame(snapshot());
  p.$("input").value = "quick one";
  p.$("composer").onsubmit({ preventDefault() {} });
  assert.equal(p.$("input").value, "", "the composer is free at once");
  const bubbles = () => p.$("blocks").querySelectorAll(".bubble").map((b) => b.textContent);
  assert.deepEqual(bubbles(), ["hello there", "quick one"], "drawn before the daemon answered");
  assert.equal(p.$("blocks").querySelector(".sending").textContent, "Sending…");
  answer({ id: "p1" });
  await p.settle();
  assert.equal(p.$("blocks").querySelector(".sending").textContent, "Sent, waiting for Claude");
  await p.frame({ t: "event", seq: 6, data: { type: "message.updated", properties: { info: { id: "p1", role: "user" } } } });
  await p.frame({ t: "event", seq: 7, data: { type: "message.part.updated", properties: { part: { id: "p1.0", messageID: "p1", type: "text", text: "quick one" } } } });
  assert.deepEqual(bubbles(), ["hello there", "quick one"], "once, as the stream's own turn");
  assert.equal(p.$("blocks").querySelector(".sending"), null);
});

test("two messages sent quickly go out in order, after the first one's session is made", async () => {
  const p = await boot({ search: "?ws=ws1&new=lead" });
  p.$("input").value = "first";
  p.$("composer").onsubmit({ preventDefault() {} });
  p.$("input").value = "second";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body && c.body.text]), [
    ["/v1/sessions", undefined], ["/v1/sessions/lead1/prompt", "first"], ["/v1/sessions/lead1/prompt", "second"],
  ]);
  assert.deepEqual(p.$("blocks").querySelectorAll(".bubble").map((b) => b.textContent), ["first", "second"], "both still on screen in the session the draft became");
});

test("the conversation draws from a snapshot and its events, and a hole in the numbers redials for a new snapshot", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  await p.frame(snapshot());
  await p.frame({ t: "event", seq: 6, data: { type: "message.updated", properties: { info: { id: "m1", role: "assistant" } } } });
  await p.frame({ t: "event", seq: 7, data: { type: "message.part.updated", properties: { part: { id: "m1.0", messageID: "m1", type: "text", text: "Hi **Pat**" } } } });
  assert.deepEqual(p.$("blocks").children.map((b) => b.className), ["b-user", "b-claude", "b-live"], "the turn still runs: its last line says so");
  assert.equal(p.$("blocks").querySelector(".bubble").textContent, "hello there");
  assert.equal(p.$("blocks").querySelector("strong").textContent, "Pat");
  const first = p.stream();
  await p.frame({ t: "event", seq: 9, data: { type: "message.part.updated", properties: { part: { id: "m1.1", messageID: "m1", type: "text", text: "after a hole" } } } });
  assert.equal(first.closed, true);
  assert.match(p.stream().url, /ws\?boot=&after=0&tail=50$/, "no place is claimed, so the daemon sends the conversation whole");
  assert.equal(p.$("blocks").textContent.includes("after a hole"), false, "nothing past the hole was drawn");
});

test("a running turn ends in a live line: Thinking while thoughts stream, Working else, gone when it ends", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  const live = () => p.$("blocks").querySelectorAll(".b-live").map((b) => b.textContent);
  await p.frame(snapshot({ busy: true }));
  assert.deepEqual(live(), ["Working…"], "waiting on the model after the human's message");
  await p.frame({ t: "event", seq: 6, data: { type: "message.updated", properties: { info: { id: "m1", role: "assistant" } } } });
  await p.frame({ t: "event", seq: 7, data: { type: "message.part.updated", properties: { part: { id: "m1.0", messageID: "m1", type: "reasoning", text: "Let me see" } } } });
  assert.deepEqual(live(), ["Thinking…"]);
  await p.frame({ t: "event", seq: 8, data: { type: "message.part.updated", properties: { part: { id: "m1.1", messageID: "m1", type: "tool", tool: "run_command", callID: "c1", state: { status: "running", input: { CommandLine: "go test ./..." } } } } } });
  assert.deepEqual(live(), [], "a run still going says working… itself");
  assert.equal(p.$("blocks").querySelectorAll(".b-live-gap").length, 1, "and its line keeps its place, so the end does not move");
  assert.equal(p.$("blocks").querySelector(".work-out").textContent, "working…");
  await p.frame({ t: "event", seq: 9, data: { type: "message.part.updated", properties: { part: { id: "m1.1", messageID: "m1", type: "tool", tool: "run_command", callID: "c1", state: { status: "completed", input: { CommandLine: "go test ./..." }, output: "ok" } } } } });
  assert.deepEqual(live(), ["Working…"], "between steps");
  await p.frame({ t: "event", seq: 10, data: { type: "question.asked", properties: { id: "q1", sessionID: "lead1", questions: [{ question: "Which?", header: "", options: [{ label: "A", description: "" }], multiple: false, custom: false }] } } });
  assert.deepEqual(live(), [], "a card waiting on the human is what the page shows instead");
  await p.frame({ t: "event", seq: 11, data: { type: "question.replied", properties: { requestID: "q1" } } });
  assert.deepEqual(live(), ["Working…"]);
  await p.frame({ t: "event", seq: 12, data: { type: "session.idle", properties: {} } });
  assert.deepEqual(live(), [], "the turn ended");
  assert.equal(p.$("empty").classList.contains("hidden"), true);
});

test("an Antigravity session is called Antigravity, not Claude", async () => {
  let asked = "";
  const agy = { ...lead, sdk: "antigravity" };
  const p = await boot({ sessions: [agy], search: "?s=lead1", confirm: (q) => { asked = q; return false; } });
  await p.frame(snapshot({ busy: true, info: { runtime: "antigravity" }, messages: [
    { info: { id: "m1", role: "assistant" }, parts: [{ id: "m1.0", messageID: "m1", type: "text", text: "on it" }] },
  ] }));
  assert.equal(p.$("blocks").querySelector(".who").textContent, "Antigravity · app lead");
  assert.equal(p.$("hint").textContent, "Lands as the next turn if Antigravity is busy");
  p.$("restart").click();
  await p.settle();
  assert.match(asked, /^Antigravity is still answering/);
});

test("a message from Claude says when, beside who said it, with the whole date on hover", async () => {
  const at = new Date(2026, 10, 27, 19, 42, 5).getTime();
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  await p.frame(snapshot({ messages: [
    { info: { id: "m1", role: "assistant", time: { created: at } }, parts: [{ id: "m1.0", messageID: "m1", type: "text", text: "pushed" }, { id: "m1.1", messageID: "m1", type: "text", text: "and more" }] },
    { info: { id: "m2", role: "assistant" }, parts: [{ id: "m2.0", messageID: "m2", type: "text", text: "no time" }] },
  ] }));
  const heads = p.$("blocks").querySelectorAll(".who");
  const when = heads[0].querySelector(".said-at");
  assert.equal(when.textContent, new Date(at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }));
  assert.equal(when.title, new Date(at).toLocaleString([], { dateStyle: "full", timeStyle: "medium" }));
  assert.equal(when.dateTime, new Date(at).toISOString());
  assert.equal(heads[1].querySelector(".said-at").textContent, when.textContent, "each piece of one message has the message's time");
  assert.equal(heads[2].querySelector(".said-at"), null, "a message with no time shows none");
  assert.equal(heads[2].textContent, "Claude · app lead");
});

test("a conversation that arrives before the lists is drawn again once they say whose it is", async () => {
  let release;
  const p = await boot({ sessions: [lead], search: "?s=lead1", listsWait: new Promise((r) => { release = r; }) });
  await p.frame(snapshot({ messages: [
    { info: { id: "u1", role: "user" }, parts: [{ id: "u1.0", messageID: "u1", type: "text", text: "look" }, { id: "u1.1", messageID: "u1", type: "file", mime: "image/png", name: "0123456789abcdef0123456789abcdef.png" }] },
    { info: { id: "m1", role: "assistant" }, parts: [{ id: "m1.0", messageID: "m1", type: "text", text: "seen" }] },
  ] }));
  assert.equal(p.$("blocks").querySelector("img").src, "/v1/sessions/lead1/media/0123456789abcdef0123456789abcdef.png", "the image is this session's, known from the address");
  assert.equal(p.$("blocks").querySelector(".who").textContent, "Claude");
  assert.equal(p.$("title").textContent, "…", "not called missing before the lists were read");
  release();
  await p.settle();
  assert.equal(p.$("title").textContent, "app");
  assert.equal(p.$("blocks").querySelector(".who").textContent, "Claude · app lead");
  assert.equal(p.$("blocks").children.length, 2, "drawn again, not twice");
});

test("a dropped connection dials again from where the page stands", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  await p.frame(snapshot());
  await p.frame({ t: "event", seq: 6, data: { type: "session.idle", properties: {} } });
  const dropped = p.stream();
  dropped.onclose();
  assert.equal(p.book.timers.pop().ms >= 1000, true, "after a wait, not at once");
  p.book.timers.length = 0;
  dropped.onclose(); // a second close of the same socket schedules nothing
  assert.equal(p.book.timers.length, 0);
});

test("the wait over, the page asks for the events after the last one it has", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  await p.frame(snapshot());
  await p.frame({ t: "event", seq: 6, data: { type: "session.idle", properties: {} } });
  p.stream().onclose();
  p.book.timers.pop().fn();
  assert.match(p.stream().url, /ws\?boot=b1&after=6&tail=50$/);
});

test("each conversation keeps its own unsent text: it leaves with the conversation and comes back with it", async () => {
  const other = { ...lead, id: "t2", kind: "coworker", title: "Other", createdAt: 2 };
  const p = await boot({ sessions: [lead, other], search: "?s=lead1" });
  const go = async (id) => { p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === id).click(); await p.settle(); };
  p.$("input").value = "half a thought for app";
  await go("t2");
  assert.equal(p.$("input").value, "", "another conversation starts with its own empty box");
  p.$("input").value = "for Other";
  await go("lead1");
  assert.equal(p.$("input").value, "half a thought for app", "the text comes back with its conversation");
  await go("t2");
  assert.equal(p.$("input").value, "for Other");
});

test("a picture attached in one conversation stays there and is not sent from another", async () => {
  const other = { ...lead, id: "t2", kind: "coworker", title: "Other", createdAt: 2 };
  const p = await boot({ sessions: [lead, other], search: "?s=lead1", routes: [[/^POST \/v1\/sessions\/t2\/prompt/, () => ({ id: "p1" })]] });
  const go = async (id) => { p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === id).click(); await p.settle(); };
  p.$("file").onchange({ target: { files: [{ type: "image/png", size: 100, name: "shot.png" }], value: "x" } });
  assert.equal(p.$("attached").children.length, 1);
  await go("t2");
  assert.equal(p.$("attached").children.length, 0, "Other opens with nothing attached");
  p.$("input").value = "words only";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body.images]), [["/v1/sessions/t2/prompt", []]], "lead1's picture is not sent to Other");
  await go("lead1");
  assert.equal(p.$("attached").children.length, 1, "the picture waited in its own conversation");
});

test("a question card stays with its conversation: another one opens without it", async () => {
  const other = { ...lead, id: "t2", kind: "coworker", title: "Other", createdAt: 2 };
  const p = await boot({ sessions: [lead, other], search: "?s=lead1" });
  await p.frame(snapshot({ questions: [question] }));
  assert.equal(p.$("cards").children.length, 1);
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "t2").click();
  await p.settle();
  assert.equal(p.$("cards").children.length, 0, "lead1's question is not on Other's screen");
});

test("a question is answered by a tap or by its key, through the session's card route", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  await p.frame(snapshot({ questions: [question] }));
  const card = p.$("cards").querySelector(".ask");
  assert.deepEqual(card.querySelectorAll(".key").map((k) => k.textContent), ["1", "2"]);
  // A digit typed into the composer is a digit.
  p.doc.handlers.keydown({ key: "2", target: p.$("input"), preventDefault() {} });
  await p.settle();
  assert.equal(p.posts().length, 0);
  p.doc.handlers.keydown({ key: "2", target: p.doc.body, preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [["/v1/sessions/lead1/cards/qqqqq", { kind: "question", answers: [["Blue"]] }]]);
  p.doc.handlers.keydown({ key: "4", target: p.doc.body, preventDefault() {} });
  await p.settle();
  assert.equal(p.posts().length, 1, "a key with no choice behind it answers nothing");
});

test("a permission is allowed or refused by key, and an answer the daemon will not take is said on the card", async () => {
  const perm = { id: "abcde", permission: "Write", patterns: ["/p/app/a.txt"], always: ["*"], tool: { callID: "c1" } };
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [[/^POST \/v1\/sessions\/lead1\/cards\/abcde/, () => ({ fail: 409, error: "that card is no longer waiting" })]] });
  await p.frame(snapshot({ permissions: [perm] }));
  const buttons = p.$("cards").querySelectorAll(".ac-perm-btn");
  assert.deepEqual(buttons.map((b) => b.dataset.key), ["1", "2", "3"]);
  p.doc.handlers.keydown({ key: "3", target: p.doc.body, preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.body), [{ kind: "permission", reply: "reject" }]);
  const err = p.$("cards").querySelector(".ask-error");
  assert.equal(err.textContent, "Not sent: that card is no longer waiting");
  assert.equal(buttons[0].disabled, false, "the card can be answered again");
  await p.frame({ t: "event", seq: 6, data: { type: "permission.replied", properties: { requestID: "abcde" } } });
  assert.equal(p.$("cards").children.length, 0);
});

test("a model picked is saved, said to apply on the next restart, and Restart now waits for the new runner", async () => {
  const p = await boot({ sessions: [{ ...lead, model: "opus" }], search: "?s=lead1" });
  await p.frame(snapshot({ info: { model: "claude-opus-5-5" } }));
  assert.equal(p.$("model-bar").classList.contains("hidden"), true);
  p.$("model").onchange({ target: { value: "haiku" } });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [["/v1/sessions/lead1/model", { model: "haiku" }]]);
  assert.equal(p.$("model-bar").classList.contains("hidden"), false);
  assert.equal(p.$("model-bar-text").textContent, "Haiku applies on the next restart. This session keeps running on Opus until then.");
  p.$("later").click();
  await p.settle();
  assert.equal(p.$("model-bar").classList.contains("hidden"), true);
  assert.equal(p.$("restart-later").textContent, "Restart");
  assert.match(p.$("restart-later").title, /Restart to apply Haiku/);
  assert.equal(p.$("restart-later").classList.contains("hidden"), false);
  p.$("restart-later").click();
  await p.settle();
  assert.equal(p.posts().pop().url, "/v1/sessions/lead1/restart");
  assert.equal(p.$("restarted-bar").classList.contains("hidden"), true, "not restarted until the new runner says so");
  await p.frame({ t: "snapshot", boot: "b2", seq: 0, data: { messages: [], info: { model: "claude-haiku-5-5" } } });
  assert.equal(p.$("restarted-bar").classList.contains("hidden"), false);
  assert.equal(p.$("restarted-bar").textContent, "Restarted on Haiku. The session picked up where it was.");
});

test("a model picked that applies now updates immediately without showing the restart bar", async () => {
  let applies = "now";
  const p = await boot({
    sessions: [{ ...lead, model: "opus" }],
    search: "?s=lead1",
    routes: [
      [/^POST \/v1\/sessions\/lead1\/model$/, (body) => ({ model: body.model, applies, restart: "/v1/sessions/lead1/restart" })],
    ],
  });
  await p.frame(snapshot({ info: { model: "claude-opus-5-5" } }));
  assert.equal(p.$("model-bar").classList.contains("hidden"), true);
  p.$("model").onchange({ target: { value: "haiku" } });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [["/v1/sessions/lead1/model", { model: "haiku" }]]);
  assert.equal(p.$("model").value, "haiku");
  assert.equal(p.$("model-bar").classList.contains("hidden"), true, "hotswapped model skips the restart bar");

  // When the daemon falls back to next restart, the restart bar appears, and a subsequent live swap clears it.
  applies = "on the next restart";
  p.$("model").onchange({ target: { value: "sonnet" } });
  await p.settle();
  assert.equal(p.$("model-bar").classList.contains("hidden"), false, "deferred model shows the restart bar");
  assert.match(p.$("model-bar-text").textContent, /Sonnet applies on the next restart/);

  applies = "now";
  p.$("model").onchange({ target: { value: "opus" } });
  await p.settle();
  assert.equal(p.$("model-bar").classList.contains("hidden"), true, "live swap clears an earlier pending restart bar");
});

test("live model swap guards empty info on non-Claude sessions and ignores stale in-flight tab switches", async () => {
  let resolvePost;
  const oc = { ...lead, id: "oc1", kind: "coworker", sdk: "opencode", model: "opencode/deepseek-v4.1-flash-free" };
  const s2 = { ...lead, id: "lead2", kind: "coworker", sdk: "claude", model: "opus" };
  const p = await boot({
    sessions: [oc, s2],
    search: "?s=oc1",
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: [
        { id: "claude", name: "Claude", available: true },
        { id: "opencode", name: "OpenCode", available: true, models: [
          { value: "opencode/deepseek-v4.1-flash-free", name: "DeepSeek", model: "opencode/deepseek-v4.1-flash-free" },
          { value: "openai/gpt-5.6-cyber", name: "GPT", model: "openai/gpt-5.6-cyber" },
        ] },
      ] })],
      [/^POST \/v1\/sessions\/oc1\/model$/, () => new Promise((r) => { resolvePost = r; })],
    ],
  });
  // Before any snapshot arrives (S.stream.info is {}), a live swap must NOT populate info.model without runtime (would trigger bogus SDK switch bar).
  p.$("model").onchange({ target: { value: "openai/gpt-5.6-cyber" } });
  resolvePost({ model: "openai/gpt-5.6-cyber", applies: "now" });
  await p.settle();
  assert.equal(p.$("model-bar").classList.contains("hidden"), true, "empty info guard prevents bogus SDK-switch bar");

  // In-flight tab switch: start POST on oc1, switch to lead2 with live snapshot, then resolve oc1 POST -> lead2 must stay untouched.
  p.$("model").onchange({ target: { value: "opencode/deepseek-v4.1-flash-free" } });
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "lead2").click();
  await p.settle();
  await p.frame(snapshot({ info: { model: "claude-opus-5-5" } }));
  resolvePost({ model: "opencode/deepseek-v4.1-flash-free", applies: "now" });
  await p.settle();
  assert.equal(p.$("model").value, "opus", "stale in-flight swap from oc1 must not overwrite lead2");
  assert.equal(p.$("model-bar").classList.contains("hidden"), true);
});

test("an advisor picked is saved and applies on the next restart, on the same bar as a model", async () => {
  const p = await boot({ sessions: [{ ...lead, model: "opus" }], search: "?s=lead1" });
  await p.frame(snapshot({ info: { model: "claude-opus-5-5" } }));
  assert.equal(p.$("advisor-box").classList.contains("hidden"), false, "a runner from before the picker shows it too");
  assert.equal(p.$("advisor").children[0].textContent, "Settings", "it cannot say what the settings name");
  await p.frame(snapshot({ info: { model: "claude-opus-5-5", advisor: { model: "fable", from: "settings", settings: "fable" } } }));
  assert.equal(p.$("advisor-box").classList.contains("hidden"), false);
  assert.deepEqual([...p.$("advisor").children].map((o) => o.value), ["", "fable", "opus"]);
  p.$("advisor").onchange({ target: { value: "opus" } });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [["/v1/sessions/lead1/advisor", { advisor: "opus" }]]);
  assert.equal(p.$("model-bar").classList.contains("hidden"), false);
  assert.equal(p.$("model-bar-text").textContent, "Advisor Opus applies on the next restart. This session keeps Fable as its advisor until then.");
  p.$("restart-now").click();
  await p.settle();
  assert.equal(p.posts().pop().url, "/v1/sessions/lead1/restart");
});

test("a repo row is strictly 1 row with arrows and to-do pill; clicking active repo jumps to Dashboard, another repo opens its Dashboard", async () => {
  const other = { id: "ws2", name: "web", repoPath: "/p/web", git: { isGitRepo: true, branch: "main" } };
  const app = { ...repo, git: { isGitRepo: true, branch: "dev", trackingBranch: "origin/dev", ahead: 2, defaultBranch: "main", defaultRef: "origin/main", aheadOfDefault: 74, modifiedFiles: ["a.ts"] } };
  const p = await boot({ workspaces: [app, other], sessions: [lead], search: "?s=lead1" });
  const rows = () => p.$("tree").querySelectorAll(".row");
  assert.deepEqual(rows().map((r) => r.querySelector(".row-top").children.map((c) => c.className + ":" + c.textContent)), [["row-name:app", "sync:↑"], ["row-name:web"]], "an arrow, no numbers; no changes, upstream counts or branch");
  assert.equal(rows()[0].querySelector(".sync").title, "74 commits not on origin/main yet");
  assert.equal(p.$("tree").querySelector(".ship"), null);
  assert.deepEqual(p.$("tree").querySelectorAll(".repo")[0].children.map((c) => c.className), ["row on", "side-more", "side-todo"], "strictly 1 row: row, phone menu button, to-do pill");
  const pill = p.$("tree").querySelectorAll(".repo")[0].querySelector(".side-todo");
  assert.equal(pill.querySelector(".sd-count").className, "sd-count", "the repo the page is in shows its pill with nothing on its list, so a first item can be added");
  assert.equal(pill.textContent, "0");
  assert.equal(pill.title, "To-do: nothing open");
  assert.equal(p.$("tree").querySelectorAll(".repo")[1].querySelector(".side-todo"), null, "another repo with nothing on its list has none");
  rows()[0].click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?ws=ws1&tab=dashboard", "clicking quiet active repo on a session tab jumps to Dashboard");
  assert.equal(rows()[0].className, "row on");
  rows()[1].click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?ws=ws2&tab=dashboard", "another quiet repo with no saved tab opens its Dashboard");
});

test("an agent that runs as a session opens its conversation here, and shows no model picker or repo tabs", async () => {
  const home = { id: "radar", name: "radar", agent: "radar", status: "cold", panes: null };
  const sess = { id: "a1", workspaceId: "radar", kind: "agent", name: "radar", state: "asleep", agentVersion: "1.2.0" };
  const p = await boot({ workspaces: [repo, home], sessions: [sess], windows: [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "radar"] }] });
  const row = p.$("tree").querySelectorAll(".row").find((r) => r.className.includes("agent"));
  assert.equal(row.querySelector(".dot").className, "dot asleep");
  row.click();
  await p.settle();
  assert.equal(p.where(), "", "it does not leave the page");
  assert.deepEqual(p.book.pushed.slice(-1), ["/?s=a1"]);
  assert.equal(p.$("title").textContent, "radar");
  assert.match(p.$("meta").textContent, /ChartLabs · role agent · base 1\.2\.0/);
  assert.equal(p.$("model-box").classList.contains("hidden"), true, "its base names its model");
  assert.equal(p.$("rename").classList.contains("hidden"), true, "and its name");
  assert.equal(p.$("repo-tabs").classList.contains("hidden"), true, "an agent has no repo tab strip");
  assert.equal(p.$("composer").classList.contains("hidden"), false, "a message wakes it");
  assert.equal(p.$("input").attrs["aria-label"], "Message this agent");
});

test("a group lists its repos by name, then its agents by name, and a click starts an agent that has no session", async () => {
  const api = { id: "ws2", name: "api", repoPath: "/p/api" };
  const agent = (id, status) => ({ id, name: id, agent: id, status });
  const p = await boot({ workspaces: [repo, agent("x-post", "cold"), api, agent("radar", "live")], windows: [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "x-post", "ws2", "radar"] }] });
  const rows = p.$("tree").querySelectorAll(".row");
  assert.deepEqual(rows.map((r) => r.querySelector(".row-name").textContent), ["api", "app", "radar", "x-post"]);
  assert.deepEqual(rows.slice(2).map((r) => [r.className, r.querySelector(".dot").className]), [["row agent", "dot live"], ["row agent", "dot asleep"]]);
  const body = p.$("tree").querySelector(".group-body");
  assert.deepEqual(body.children.map((c) => c.className + ":" + (c.classList.contains("side-sub") ? c.textContent : "")).slice(-3), ["side-sub:⚙Agents", "repo:", "repo:"], "the agents come under their own heading, after the repos");
  rows[3].click();
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [["/v1/windows/w1/agents/x-post", { prompt: "", createdBy: "Pat" }]]);
  assert.equal(p.where(), "", "the page stays");
});

// An attention alert opens "/?ws=<workspace>" (api/notifier.go): "go to this
// repo", never a draft of a new session.
const waitingOne = { ...lead, id: "cw9", kind: "coworker", name: "app-agy", attention: "needs_input", attentionSince: 5, paneId: "pane9", createdAt: 2 };
const radarHome = { id: "radar", name: "R radar", agent: "radar", status: "cold", panes: null };
const radarSession = { id: "a1", workspaceId: "radar", kind: "agent", name: "radar", state: "asleep" };
const sideNote = (p) => (p.$("tree").querySelector(".side-note") || { textContent: "" }).textContent;

test("an alert's address opens the repo's session that waits, and becomes that session's address", async () => {
  for (const search of ["?ws=ws1", "?w=win-old&ws=ws1", "?ws=ws1&w=win-old"]) {
    const p = await boot({ sessions: [lead, waitingOne], search });
    assert.equal(p.$("title").textContent, "app", search);
    assert.match(p.stream().url, /\/v1\/sessions\/cw9\/ws/);
    assert.deepEqual([p.book.replaced, p.book.pushed], [["/?s=cw9"], []], "the same history entry");
    assert.equal(p.posts().filter((c) => c.url === "/v1/sessions").length, 0);
  }
  const quiet = await boot({ sessions: [lead], search: "?ws=ws1" });
  assert.deepEqual(quiet.book.replaced, ["/?ws=ws1&tab=dashboard"], "a quiet repo opens as its row would");
  const draft = await boot({ search: "?ws=ws1&new=lead" });
  assert.match(draft.$("empty").textContent, /Your first message starts the session/);
});

test("an alert for a role agent's home opens its conversation; with none it says so and starts nothing", async () => {
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "radar"] }];
  const p = await boot({ workspaces: [repo, radarHome], sessions: [radarSession], windows, search: "?ws=radar" });
  assert.deepEqual(p.book.replaced, ["/?s=a1"]);
  const none = await boot({ workspaces: [repo, radarHome], windows, search: "?ws=radar" });
  assert.deepEqual(none.book.replaced, ["/"]);
  assert.match(sideNote(none), /R radar has no conversation now/);
  assert.equal(none.posts().length, 0, "an address starts nothing, or every reload would");
});

test("an alert for a helper that waits opens the helper, not its repo's Dashboard", async () => {
  const helper = { ...waitingOne, id: "h9", kind: "", role: "helper", threadId: 4 };
  const p = await boot({ sessions: [lead, helper], search: "?ws=ws1" });
  assert.deepEqual(p.book.replaced, ["/?s=h9"]);
});

test("an alert for a repo nobody knows shows the sidebar and a line, but only once the lists were read", async () => {
  let down = true;
  const p = await boot({ sessions: [lead], search: "?ws=gone", routes: [[/^GET \/v1\/workspaces$/, () => (down ? { fail: 502, error: "restarting" } : [repo])]] });
  assert.equal(p.$("title").textContent, "…", "a failed read does not read as gone");
  assert.equal(sideNote(p), "");
  down = false;
  p.book.intervals.find((i) => i.ms === 20000).fn();
  await p.settle();
  assert.match(sideNote(p), /not on this host any more/);
  assert.equal(p.$("title").textContent, "Repos");
  assert.deepEqual(p.book.replaced, ["/"]);
  assert.equal(p.$("composer").classList.contains("hidden"), true, "no draft");
  p.$("tree").querySelector(".row").click();
  await p.settle();
  assert.equal(sideNote(p), "", "the next pick takes the line away");
});

test("on a phone an alert lands on its conversation with the list beneath it, and an unknown one on the list", async () => {
  const p = await boot({ sessions: [lead, waitingOne], search: "?ws=ws1", phone: true });
  assert.equal(p.$("page").classList.contains("phone-view"), true);
  assert.deepEqual(p.book.replaced, ["/", "/?s=cw9"]);
  assert.deepEqual(p.book.pushed, ["/?ws=ws1"], "one entry above the list, whose address is then the conversation's");
  const gone = await boot({ sessions: [lead], search: "?ws=gone", phone: true });
  assert.equal(gone.$("page").classList.contains("phone-view"), false, "the list, where the line is");
  assert.match(sideNote(gone), /not on this host/);
});

const tapOn = async (p, url) => { p.book.swMessage[0]({ data: { type: "ccmux-navigate", url } }); await p.settle(); await p.settle(); };

test("a tap on an open page selects in place, clears the stash, and keeps what was typed", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1", push: true });
  p.$("input").value = "half a thou";
  p.lists.sessions = [lead, waitingOne]; // the page's own lists are old: a phone had frozen it
  p.book.stash = `/?ws=ws1&t=${Date.now()}`;
  await tapOn(p, "/?ws=ws1");
  assert.equal(p.where(), "", "no page load");
  assert.deepEqual(p.book.pushed, ["/?s=cw9"]);
  assert.equal(p.book.stash, "");
  assert.equal(p.$("input").value, "");
  assert.equal(p.$("page").classList.contains("has-drafts"), true, "update.js will not reload over it");
  await tapOn(p, "/threads.html?s=lead1"); // a notification from before the page moved
  assert.equal(p.where(), "");
  assert.equal(p.$("input").value, "half a thou");
  assert.equal(p.$("page").classList.contains("has-drafts"), false);
});

test("a tap for the conversation on screen leaves it alone, and one for Settings or for the page opens no other", async () => {
  const p = await boot({ sessions: [{ ...lead, attention: "needs_input" }], search: "?s=lead1", push: true, routes: capRoutes({}) });
  const sock = p.stream();
  for (const url of ["/?ws=ws1&w=win-a", "/?s=lead1", "/", "/?settings=keys"]) {
    await tapOn(p, url);
    assert.deepEqual([p.book.pushed, p.stream() === sock, p.where()], [[], true, ""], url);
  }
  assert.equal(p.$("settings-modal").classList.contains("hidden"), false, "the last one opened Settings");
  await tapOn(p, "/?ws=gone");
  assert.match(sideNote(p), /not on this host/);
  assert.deepEqual(p.book.pushed, ["/"]);
});

test("a stashed tap is taken once when the page is shown again, a stale one is dropped", async () => {
  const p = await boot({ sessions: [lead, waitingOne], push: true });
  const shown = async () => { p.doc.handlers.visibilitychange(); await p.settle(); await p.settle(); };
  p.book.stash = `/?ws=ws1&w=win-a&t=${Date.now() - 61000}`;
  await shown();
  assert.deepEqual([p.book.pushed, p.book.stash], [[], ""], "too old: dropped");
  p.book.stash = `/?ws=ws1&w=win-a&t=${Date.now()}`;
  await shown();
  assert.deepEqual([p.book.pushed, p.book.stash], [["/?s=cw9"], ""]);
  await shown();
  assert.equal(p.book.pushed.length, 1, "taken once");
});

test("a tap waiting when the page loads is followed, unless it is the one that loaded it", async () => {
  const stash = `/?ws=ws1&w=win-a&t=${Date.now()}`;
  const cold = await boot({ sessions: [lead, waitingOne], push: true, stash });
  await cold.settle();
  assert.deepEqual([cold.book.pushed, cold.book.stash], [["/?s=cw9"], ""], "an installed app opened at its start page");
  const own = await boot({ sessions: [lead, waitingOne], push: true, stash, search: "?ws=ws1&w=win-a" });
  await own.settle();
  assert.deepEqual([own.book.pushed, own.book.replaced, own.book.stash], [[], ["/?s=cw9"], ""]);
});

test("a click on an agent with no session starts it and opens the session it gets, or says why not", async () => {
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "radar"] }];
  const agentRow = (p) => p.$("tree").querySelectorAll(".row").find((r) => r.className.includes("agent"));
  const start = async (reply, more = {}) => {
    const p = await boot({ workspaces: [repo, radarHome], windows, routes: [[/^POST \/v1\/windows\/w1\/agents\/radar$/, () => reply(p)]], ...more });
    agentRow(p).click();
    agentRow(p).click(); // twice starts it once
    await p.settle(); await p.settle();
    assert.equal(p.where(), "");
    return p;
  };
  const made = (p) => { p.lists.sessions = [radarSession]; return { id: "pane-a", workspaceId: "radar", sessionId: "a1" }; };
  const ok = await start(made);
  assert.deepEqual(ok.posts().map((c) => [c.url, c.body]), [["/v1/windows/w1/agents/radar", { prompt: "", createdBy: "Pat" }]], "by its base's name, not the row's");
  assert.deepEqual(ok.book.pushed, ["/?s=a1"]);
  const capped = await start(() => ({ fail: 409, error: "3 agents are running, the most allowed" }));
  assert.match(sideNote(capped), /R radar did not start: 3 agents are running/);
  assert.deepEqual(capped.book.pushed, []);
  const raced = await start((p) => { made(p); return { fail: 409, error: "already being started" }; });
  assert.deepEqual(raced.book.pushed, ["/?s=a1"], "something else had just started it");
  const terminal = await start(() => ({ id: "pane-t", workspaceId: "radar" }));
  assert.match(sideNote(terminal), /runs in a terminal, which this page does not show/);
  const loose = await start(made, { windows: [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1"] }] });
  assert.match(sideNote(loose), /is in no group/);
  assert.equal(loose.posts().length, 0);
});

test("the firehose moves a session's dot and has the lists read again", async () => {
  const p = await boot({ sessions: [lead] });
  const feed = p.book.sockets[0];
  feed.onmessage({ data: JSON.stringify({ t: "attention", workspace: "ws1", pane: "pane1", state: "needs_input", since: 9 }) });
  await p.settle();
  assert.equal(p.$("tree").querySelector(".dot").className, "dot waiting");
  assert.match(p.$("tree").querySelector(".row").className, /\batt-waiting\b/, "a lead that asks something pulses orange on its repo row");
  feed.onmessage({ data: JSON.stringify({ t: "attention", workspace: "ws1", pane: "another-pane", state: "done" }) });
  const reads = () => p.book.calls.filter((c) => c.url === "/v1/sessions" && c.method === "GET").length;
  const before = reads();
  feed.onmessage({ data: JSON.stringify({ t: "sessions-changed", workspace: "ws1" }) });
  p.book.timers.pop().fn();
  await p.settle();
  assert.equal(reads(), before + 1);
  for (const t of ["no-such-kind", "constructor", "__proto__"]) feed.onmessage({ data: JSON.stringify({ t }) });
});

test("a list that could not be read is said, and unsaid by the next read that works", async () => {
  let down = true;
  const p = await boot({ sessions: [lead], routes: [[/^GET \/v1\/sessions$/, () => (down ? { fail: 502, error: "daemon restarting" } : { sessions: [lead] })]] });
  assert.equal(p.$("error-bar").textContent, "/v1/sessions: daemon restarting");
  assert.equal(p.$("error-bar").classList.contains("hidden"), false);
  assert.equal(p.$("tree").querySelectorAll(".row-name").length, 1, "the lists that were read still draw");
  down = false;
  p.book.sockets[0].onmessage({ data: JSON.stringify({ t: "sessions-changed", workspace: "ws1" }) });
  p.book.timers.pop().fn();
  await p.settle();
  assert.equal(p.$("error-bar").classList.contains("hidden"), true);
});

test("the conversation stays pinned to its end, also when a picture loads late, until the reader scrolls up", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  const box = p.$("stream");
  Object.assign(box, { scrollHeight: 1000, clientHeight: 400, scrollTop: 0 });
  await p.frame(snapshot());
  assert.equal(box.scrollTop, 1000, "a conversation just loaded opens at its end");
  box.scrollHeight = 1300; // a picture in it finished loading
  box.onload();
  assert.equal(box.scrollTop, 1300);
  box.scrollTop = 200; // the reader went up to read
  box.onscroll();
  box.scrollHeight = 1600;
  box.onload();
  await p.frame({ t: "event", seq: 6, data: { type: "message.updated", properties: { info: { id: "m1", role: "assistant" } } } });
  assert.equal(box.scrollTop, 200, "and is left where they are");
});

test("on a phone a conversation opened by its address lands at its end, in its own box", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1", phone: true });
  assert.equal(p.$("page").classList.contains("phone-view"), true, "the conversation is on screen, over the list");
  assert.deepEqual(p.book.replaced, ["/"], "the address it opened at becomes the list");
  assert.deepEqual(p.book.pushed, ["/?s=lead1"], "and the conversation one entry above it, so Back stays on the page");
  const box = p.$("stream");
  Object.assign(box, { scrollHeight: 1000, clientHeight: 400, scrollTop: 0 });
  await p.frame(snapshot());
  assert.equal(box.scrollTop, 1000, "#stream scrolls on a phone too, and opens at the end");
});

test("on a phone the list comes first, a row slides its conversation in, and ‹ Threads goes back to the list", async () => {
  const p = await boot({ sessions: [lead], phone: true });
  assert.equal(p.$("page").classList.contains("phone-view"), false, "nothing picked: the list");
  assert.equal(p.$("sheet-picks").children.includes(p.$("settings-pill")), true, "the pickers wait in the ⓘ sheet");
  assert.equal(p.$("sheet-detail").children.includes(p.$("detail")), true, "and so does the right panel");
  p.$("tree").querySelector(".row").click();
  await p.settle();
  assert.equal(p.$("page").classList.contains("phone-view"), true);
  assert.equal(p.book.pushed.pop(), "/?s=lead1", "one entry, so the phone's Back comes back to the list");
  assert.equal(p.book.pushed.length, 0);
  p.$("info").click();
  assert.equal(p.$("info-layer").classList.contains("hidden"), false, "ⓘ opens the sheet");
  assert.equal(p.$("more").open, true, "with the ⋯ entries laid out in it");
  p.$("info-scrim").click();
  assert.equal(p.$("info-layer").classList.contains("hidden"), true, "a tap beside it closes it");
  p.$("side-toggle").click();
  assert.equal(p.book.wentBack, -1, "‹ Threads is the phone's Back: the list's entry is under the conversation's");
});

test("on a phone the task queue pushes an entry of its own, so Back closes it", async () => {
  const p = await boot({ sessions: [lead], phone: true });
  const tasksRow = p.$("tree").querySelector(".side-tasks");
  assert.ok(tasksRow, "the group's Tasks row");
  tasksRow.click();
  await p.settle();
  assert.equal(p.$("page").classList.contains("phone-view"), true);
  assert.equal(p.book.pushed.length, 1, "the queue changes no address, but leaves an entry to go back from");
  p.book.winpopstate();
  await p.settle();
  assert.equal(p.$("page").classList.contains("phone-view"), false, "Back: the list again");
});

test("a finished turn nobody has looked at pulses green on its repo row, and an idle one does not pulse", async () => {
  const p = await boot({ sessions: [{ ...lead, attention: "done", attentionSince: 77 }] });
  await p.settle();
  assert.match(p.$("tree").querySelector(".row").className, /\batt-done\b/);
  const q = await boot({ sessions: [{ ...lead, attention: "idle" }] });
  assert.doesNotMatch(q.$("tree").querySelector(".row").className, /\batt-/);
});

test("a finished turn on screen is reported as seen, once", async () => {
  const p = await boot({ sessions: [{ ...lead, attention: "done", attentionSince: 77 }], search: "?s=lead1" });
  await p.settle();
  const acted = () => p.posts().filter((c) => c.url === "/v1/sessions/lead1/acted").length;
  assert.equal(acted(), 1);
  p.doc.handlers.visibilitychange();
  await p.settle();
  assert.equal(acted(), 1, "the same claim is not reported twice");
});

// --- a thread with helpers ---

const backendRepo = { id: "ws2", name: "backend", repoPath: "/p/backend", git: { isGitRepo: true, branch: "dev" } };
const threadLead = { id: "t1", workspaceId: "ws1", kind: "", title: "Trade CSV export", cwd: "/wt/app/thread-3", model: "", state: "running", attention: "idle", paneId: "pane-t1", createdAt: 2,
  threadId: 3, role: "lead", repo: "/p/app", worktree: "/wt/app/thread-3", branch: "thread/3-trade-csv-export", name: "app-thread-3" };
const helper = { id: "h1", workspaceId: "ws2", kind: "", title: "Trade CSV export", cwd: "/p/backend", model: "", state: "running", attention: "needs_input", paneId: "pane-h1", createdAt: 3,
  threadId: 3, role: "helper", repo: "/p/backend", readOnly: true, name: "backend-thread-3", goal: "Reading the trades routes." };
const detail = { thread: { id: 3, state: "open", title: "Trade CSV export" }, members: [
  { session: threadLead, repo: "app", status: "1 commit, all committed", changes: { commits: 1, files: [{ path: "src/exportLink.js", added: 1, removed: 0 }] } },
  { session: helper, repo: "backend", status: "Reading only" },
] };
const teamRoutes = [[/^GET \/v1\/threads$/, () => ({ threads: [detail.thread] })], [/^GET \/v1\/threads\/3$/, () => detail]];
// Fresh copies: the page notes attention on the session objects it was given.
const team = (over = {}) => boot({ workspaces: [repo, backendRepo], sessions: [{ ...lead, attention: "idle" }, { ...threadLead }, { ...helper }], search: "?s=t1", ...over, routes: [...(over.routes || []), ...teamRoutes] });

test("a new thread whose first message fails is not made twice by Retry, and a page that moved on stays where it is", async () => {
  let fail = true, release;
  const made = new Promise((r) => { release = r; });
  const p = await boot({ sessions: [lead], search: "?ws=ws1&new=thread", routes: [
    [/^POST \/v1\/threads$/, async () => { await made; return { thread: { id: 3 }, session: { ...threadLead, kind: "coworker" } }; }],
    [/^POST \/v1\/sessions\/t1\/prompt/, () => (fail ? { fail: 500, error: "boom" } : { id: "p2" })],
  ] });
  p.$("input").value = "Add CSV export";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "lead1").click();
  await p.settle();
  const away = p.book.pushed[p.book.pushed.length - 1];
  release();
  await p.settle();
  assert.equal(p.book.pushed[p.book.pushed.length - 1], away, "the new thread does not pull the page back");
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "t1").click();
  await p.settle();
  const retry = p.$("blocks").querySelector(".sending").querySelectorAll("button").find((b) => b.textContent === "Retry");
  fail = false;
  retry.click();
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.url), ["/v1/threads", "/v1/sessions/t1/prompt", "/v1/sessions/t1/prompt"], "one thread, the prompt sent to it twice");
  assert.equal(p.$("blocks").querySelector(".sending").textContent, "Sent, waiting for Claude");
});

test("text typed while a new thread is being made moves with it into the thread", async () => {
  let release;
  const made = new Promise((r) => { release = r; });
  const p = await boot({ sessions: [lead], search: "?ws=ws1&new=thread", routes: [
    [/^POST \/v1\/threads$/, async () => { await made; return { thread: { id: 3 }, session: { ...threadLead } }; }],
    [/^POST \/v1\/sessions\/t1\/prompt/, () => ({ id: "p1" })],
  ] });
  p.$("input").value = "Add CSV export";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  p.$("input").value = "and a header row";
  release();
  await p.settle();
  assert.equal(p.$("title").textContent.includes("New thread"), false, "the page moved to the thread");
  assert.equal(p.$("input").value, "and a header row", "what was typed meanwhile is still in the box");
});

test("text typed for a new thread the page left before it was made waits in the thread, not in the repo it went to", async () => {
  let release;
  const made = new Promise((r) => { release = r; });
  const p = await boot({ sessions: [lead], search: "?ws=ws1&new=thread", routes: [
    [/^POST \/v1\/threads$/, async () => { await made; return { thread: { id: 3 }, session: { ...threadLead, kind: "coworker" } }; }],
    [/^POST \/v1\/sessions\/t1\/prompt/, () => ({ id: "p1" })],
  ] });
  p.$("input").value = "Add CSV export";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  p.$("input").value = "and a header row";
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "lead1").click();
  await p.settle();
  p.$("input").value = "for the lead";
  release();
  await p.settle();
  assert.equal(p.$("input").value, "for the lead", "the lead's own box is untouched");
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "t1").click();
  await p.settle();
  assert.equal(p.$("input").value, "and a header row", "the thread's text waited for it");
});

test("a message with a picture uploads it, sends its name with the words, and shows the picture until its turn lands", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  await p.frame(snapshot());
  p.$("file").onchange({ target: { files: [{ type: "image/png", size: 100, name: "shot.png" }], value: "x" } });
  p.$("input").value = "look at this";
  p.$("composer").onsubmit({ preventDefault() {} });
  assert.equal(p.$("attached").children.length, 0, "the composer lets go of the picture at once");
  assert.equal(p.$("blocks").querySelectorAll(".b-user")[1].querySelector("img").src, "blob:x", "drawn from the browser while on its way");
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body && c.body.images]), [
    ["/v1/sessions/lead1/images", undefined], ["/v1/sessions/lead1/prompt", ["0123456789abcdef0123456789abcdef.png"]],
  ]);
});

test("a new thread is made as a thread, with its lead, by its first message", async () => {
  const p = await boot({ sessions: [lead], search: "?ws=ws1&new=thread", routes: [[/^POST \/v1\/threads$/, (body) => ({ thread: { id: 3 }, session: { ...threadLead, model: body.model } })]] });
  p.$("input").value = "Add CSV export in the app and in backend";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [
    ["/v1/threads", { workspaceId: "ws1", model: "", advisor: "" }],
    ["/v1/sessions/t1/prompt", { text: "Add CSV export in the app and in backend", sender: "Pat", images: [] }],
  ]);
  assert.equal(p.book.pushed.pop(), "/?s=t1");
});

test("a new thread's advisor is picked before its first message and made with it", async () => {
  const p = await boot({ sessions: [lead], search: "?ws=ws1&new=thread", routes: [[/^POST \/v1\/threads$/, (body) => ({ thread: { id: 3 }, session: { ...threadLead, model: body.model, advisor: body.advisor } })]] });
  assert.equal(p.$("advisor-box").classList.contains("hidden"), false, "beside the model, before it starts");
  p.$("advisor").onchange({ target: { value: "fable" } });
  await p.settle();
  assert.deepEqual(p.posts(), [], "nothing is saved until the thread is made");
  p.$("input").value = "Add CSV export";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts()[0].body, { workspaceId: "ws1", model: "", advisor: "fable" });
  assert.equal(p.$("model-bar").classList.contains("hidden"), true, "it starts with it: nothing to restart for");
});

test("a team's waiting helper rolls up to its repo row, keeping the sidebar strictly 1 row per repo", async () => {
  const p = await team();
  const att = (r) => (r.className.match(/att-\w+/) || [""])[0];
  const rows = p.$("tree").querySelectorAll(".row").map((r) => [r.querySelector(".row-name").textContent, r.querySelector(".dot").className, att(r)]);
  assert.deepEqual(rows, [
    ["app", "dot waiting", "att-waiting"],
    ["backend", "dot asleep", ""],
  ], "1 row per repo; the helper's waiting state rolls up to its lead's repo, not the helper's repo");
  assert.equal(p.$("tree").querySelectorAll(".row.thread").length, 0);
  assert.equal(p.$("meta").textContent, "ChartLabs · lead: app · helper: backend");
});

test("the Helpers tab lists the team, opens a member, and stands a helper down", async () => {
  const p = await team({ routes: [[/^POST \/v1\/threads\/3\/stand-down$/, () => ({ message: "Stood down backend-thread-3." })]] });
  const members = p.$("tab-team").querySelectorAll(".member");
  assert.deepEqual(members.map((m) => [m.querySelector(".row-name").textContent, m.querySelector(".role").textContent, m.querySelector(".member-doing").textContent, m.querySelector(".member-where").textContent]), [
    ["app", "lead", "Idle.", "worktree · thread/3-trade-csv-export"],
    ["backend", "helper", "Reading the trades routes.", "repo folder · read only"],
  ]);
  assert.equal(members[0].querySelectorAll(".small").length, 0, "the lead is not stood down");
  members[1].querySelector(".small").click();
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [["/v1/threads/3/stand-down", { repo: "backend" }]]);
  assert.equal(p.$("notice-bar").textContent, "Stood down backend-thread-3.");
  members[1].querySelector(".member-open").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=h1", "a member's row opens its own conversation");
  assert.equal(p.$("meta").textContent, "ChartLabs · helper in backend · lead: app");
  assert.equal(p.$("tab-team").querySelectorAll(".small").length, 0, "only the lead stands helpers down");
});

test("a session in no thread has no team, and asks for none", async () => {
  const plain = await boot({ sessions: [lead], search: "?s=lead1" });
  assert.equal(plain.$("tab-team").textContent, "No helpers. This session gets one when it asks another repo something.", "a main session gets helpers by asking, not by starting a thread");
  assert.equal(plain.book.calls.some((c) => /\/v1\/threads\/\d/.test(c.url)), false, "and no thread is asked for");
});

const hour = 3600 * 1000;
const commitsAnswer = () => ({ repo: true, branch: "dev", git: { isGitRepo: true, branch: "dev", trackingBranch: "origin/dev", ahead: 1, defaultBranch: "main", defaultRef: "origin/main", aheadOfDefault: 2, modifiedFiles: [{ path: "a.js" }] }, groups: [
  { key: "unpushed", title: "Not pushed", commits: [{ sha: "a".repeat(40), short: "aaaaaaa", subject: "Add the export link", body: "Why: people asked.", author: "Pat", time: Date.now() - 3 * hour }], more: 0 },
  { key: "pushed", title: "Pushed, not shipped", commits: [{ sha: "b".repeat(40), short: "bbbbbbb", subject: "Fix the totals", author: "Pat", time: Date.now() - 26 * hour }], more: 120 },
] });

test("the Git tab lists what the repo has not shipped, and opens messages in place", async () => {
  let lists = 0;
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [
    [/^GET \/v1\/sessions\/lead1\/commits$/, () => { lists++; return commitsAnswer(); }],
  ] });
  const tab = p.$("tab-commits");
  assert.equal(lists, 1, "read when the session is picked");
  const line = tab.querySelector(".git-line");
  assert.deepEqual(line.children.map((c) => c.className + ":" + c.textContent), ["branch:dev", "dirty:●1", "ab:↑1", "ship:↑2"], "one line over the groups: branch, changes, upstream, what a ship would send");
  assert.equal(line.querySelector(".ship").title, "2 commits not on origin/main yet: ready to ship");
  assert.deepEqual(tab.querySelectorAll(".cg").map((g) => [g.querySelector(".cg-title").textContent, g.querySelector(".cg-count").textContent,
    g.querySelectorAll(".cm-row").map((r) => [r.querySelector(".cm-sha").textContent, r.querySelector(".cm-subject").textContent, r.querySelector(".cm-when").textContent])]), [
    ["Not pushed", "1", [["aaaaaaa", "Add the export link", "3 h ago"]]],
    ["Pushed, not shipped", "121", [["bbbbbbb", "Fix the totals", "1 d ago"]]],
  ]);
  assert.ok(tab.textContent.includes("and 120 more"));
  assert.equal(tab.querySelectorAll(".cm-msg").length, 0, "every message starts closed");
  const rows = () => tab.querySelectorAll(".cm-row");
  rows()[0].click();
  await p.settle();
  rows()[1].click();
  await p.settle();
  assert.equal(tab.querySelectorAll(".cg").length, 2, "the list stays");
  assert.deepEqual(tab.querySelectorAll(".cm-msg").map((m) => [m.querySelector(".cm-body")?.textContent ?? null, m.querySelector(".cm-meta").textContent]), [
    ["Why: people asked.", "aaaaaaaaaa · Pat · 3 h ago"],
    [null, "bbbbbbbbbb · Pat · 1 d ago"],
  ], "both open at once; a commit with no body shows only its line");
  assert.equal(p.book.calls.filter((c) => c.url.includes("/commits/")).length, 0, "opening asks the daemon nothing");
  rows()[0].click();
  await p.settle();
  assert.deepEqual(tab.querySelectorAll(".cm-msg").map((m) => m.querySelector(".cm-meta").textContent), ["bbbbbbbbbb · Pat · 1 d ago"], "a second click closes it");
  await p.frame(snapshot({ busy: true }));
  assert.equal(lists, 1, "a running turn reads nothing");
  await p.frame({ t: "event", seq: 6, data: { type: "session.idle", properties: {} } });
  assert.equal(lists, 2, "a turn that ended may have committed: read again");
  assert.equal(tab.querySelectorAll(".cm-msg").length, 1, "what is open stays open across a read");
  await p.frame({ t: "event", seq: 7, data: { type: "session.info", properties: { info: {} } } });
  assert.equal(lists, 2, "and not at every frame");
});

test("the Git tab's quiet lines: nothing waiting, no repo, a failed read", async () => {
  const say = async (answer) => {
    const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [[/^GET \/v1\/sessions\/lead1\/commits$/, () => answer]] });
    return p.$("tab-commits").textContent;
  };
  assert.equal(await say({ repo: true, groups: [] }), "Nothing waiting: every commit has shipped.");
  assert.equal(await say({ repo: false, groups: [] }), "Not a git repo.");
  assert.equal(await say({}), "Nothing waiting: every commit has shipped.", "an answer with no groups is nothing to show");
  assert.equal(await say({ fail: 502, error: "git log: boom" }), "The commits could not be read: git log: boom");
  const none = await boot({ sessions: [lead] });
  assert.equal(none.book.calls.some((c) => c.url.includes("/commits")), false, "no session, no read");
});

test("a running merge shows its step and a Stop, is read again while it runs, and a failed one says where its output is", async () => {
  const merging = { job: "merge-thread-3-ab12cd", unit: "ccmux-job@merge-thread-3-ab12cd.service", state: "running", doing: "backend: checks running", startedAt: Date.now() - 5000, attempts: 1 };
  let now = { ...detail, thread: { ...detail.thread, state: "merging" }, merge: merging };
  const p = await team({ routes: [[/^GET \/v1\/threads\/3$/, () => now], [/^POST \/v1\/threads\/3\/stop-merge$/, () => ({ message: "Stopping the merge of thread #3." })]] });
  assert.equal(p.$("merge-bar").classList.contains("hidden"), false);
  assert.equal(p.$("merge-dot").classList.contains("hidden"), false, "running merge lights the merge bar dot");
  assert.match(p.$("merge-text").textContent, /^Merging · backend: checks running · \d+s$/);
  assert.equal(p.$("merge-bar").className, "bar blue");
  assert.equal(p.$("stop-merge").classList.contains("hidden"), false);
  assert.equal(p.$("state").className, "status merging");
  assert.equal(p.$("state").textContent, "Merging", "header shows Merging while the merge job runs");
  // Nothing on the feed says which step a job has reached: the page asks again.
  const reads = () => p.book.calls.filter((c) => c.method === "GET" && c.url === "/v1/threads/3").length;
  const before = reads();
  const again = p.book.timers.filter((t) => t.ms === 3000);
  assert.equal(again.length, 1, "one read is waiting, not one per draw");
  now = { ...now, merge: { ...merging, doing: "backend: moving main forward" } };
  again[0].fn();
  await p.settle();
  assert.equal(reads(), before + 1);
  assert.match(p.$("merge-text").textContent, /^Merging · backend: moving main forward · /);
  p.$("stop-merge").click();
  await p.settle();
  assert.equal(p.posts().pop().url, "/v1/threads/3/stop-merge");
  assert.equal(p.$("notice-bar").textContent, "Stopping the merge of thread #3.");
  // It failed on a check: the bar says where the whole output is, and has no Stop.
  now = { ...detail, merge: { ...merging, state: "failed", checkLog: "/wt/backend-b4/thread-3.check.log" } };
  p.book.timers.filter((t) => t.ms === 3000).pop().fn();
  await p.settle();
  assert.equal(p.$("merge-text").textContent, "The last merge failed. The failed check's whole output is in /wt/backend-b4/thread-3.check.log");
  assert.equal(p.$("merge-bar").className, "bar amber");
  assert.equal(p.$("merge-dot").classList.contains("hidden"), true, "failed merge hides the active dot");
  assert.equal(p.$("stop-merge").classList.contains("hidden"), true);
  assert.equal(p.$("state").textContent, "Idle", "header returns to Idle once the merge ends");
  // A thread with no merge job has no bar; neither has a session in no thread.
  const quiet = await team();
  assert.equal(quiet.$("merge-bar").classList.contains("hidden"), true);
  const plain = await boot({ sessions: [lead], search: "?s=lead1" });
  assert.equal(plain.$("merge-bar").classList.contains("hidden"), true);
});

test("what a thread action said shows beside the session's own notice, and neither hides the other", async () => {
  const noted = { ...threadLead, note: "start failed (1 of 5), trying again: no node" };
  const p = await boot({ workspaces: [repo, backendRepo], sessions: [noted, { ...helper }], search: "?s=t1",
    routes: [[/^POST \/v1\/threads\/3\/stand-down$/, () => ({ message: "Stood down backend-thread-3." })], ...teamRoutes] });
  assert.equal(p.$("notice-bar").textContent, "start failed (1 of 5), trying again: no node");
  p.$("tab-team").querySelector(".small").click();
  await p.settle();
  assert.equal(p.$("notice-bar").textContent, "Stood down backend-thread-3. start failed (1 of 5), trying again: no node");
});

test("a new thread in a folder that is no git repo is a plain session, as it always was", async () => {
  const notes = { id: "ws9", name: "notes", repoPath: "/p/notes", git: { isGitRepo: false } };
  const unread = { id: "ws8", name: "fresh", repoPath: "/p/fresh" }; // its git state is not read yet: not known to be no repo
  const madeIn = async (ws) => {
    const p = await boot({ workspaces: [ws], search: `?ws=${ws.id}&new=thread`, routes: [[/^POST \/v1\/threads$/, () => ({ thread: { id: 3 }, session: { ...threadLead, workspaceId: ws.id } })]] });
    p.$("input").value = "Tidy these notes";
    p.$("composer").onsubmit({ preventDefault() {} });
    await p.settle();
    return p.posts().map((c) => [c.url, c.body])[0];
  };
  assert.deepEqual(await madeIn(notes), ["/v1/sessions", { cwd: "/p/notes", workspaceId: "ws9", model: "", advisor: "" }], "nothing there lands through git, so no thread is asked for");
  assert.deepEqual(await madeIn(unread), ["/v1/threads", { workspaceId: "ws8", model: "", advisor: "" }]);
  assert.deepEqual(await madeIn(repo), ["/v1/threads", { workspaceId: "ws1", model: "", advisor: "" }]);
});

// --- skills and plugins ---

const catalog = {
  capabilities: [
    { id: "qa", kind: "plugin", source: "personal", cost: 1400, version: "1.9.0", commit: "abc1234", pinned: true, updateAvailable: "1.9.2" },
    { id: "chrome-pool", kind: "plugin", source: "personal", cost: 900, version: "2.0.0", commit: "abc1234" },
  ],
  sources: [{ id: "personal", url: "https://github.com/me/claude-personal", commit: "4f2a91c00", updated: new Date().toISOString() }],
};
const capRoutes = (repoChoices) => [
  [/^GET \/v1\/capabilities$/, () => catalog],
  [/^GET \/v1\/capabilities\/choices$/, () => ({ windows: { w1: ["qa"] }, workspaces: {} })],
  [/^GET \/v1\/workspaces\/ws1\/capabilities$/, () => ({ window: "w1", group: ["qa"], choices: repoChoices, effective: repoChoices.qa === "off" ? [] : ["qa"], missing: [] })],
  [/^GET \/v1\/windows\/w1\/capabilities$/, () => ({ on: ["qa"], missing: [] })],
];
// capsTab is this page's tab in the Settings window; capRows reads the rows
// of a panel (the sheet of one repo or group) unless handed the tab.
const capsTab = (p) => p.doc.querySelector(".caps-tab");
const capRows = (p, box = p.$("caps-sheet")) => box.querySelectorAll(".cap-item").map((r) => [r.dataset.cap, (r.querySelector(".cap-meta") || {}).textContent, (r.querySelector(".seg-opt.on") || {}).textContent]);

test("a right-click on a repo opens its menu, and Skills and plugins its panel; Off is sent and read back", async () => {
  const choices = {};
  const p = await boot({ sessions: [lead], routes: [[/^PUT \/v1\/workspaces\/ws1\/capabilities\/qa$/, (body) => { choices.qa = body.state; return {}; }], ...capRoutes(choices)] });
  let prevented = false;
  p.$("tree").querySelector(".row").oncontextmenu({ preventDefault: () => { prevented = true; }, clientX: 40, clientY: 80 });
  assert.equal(prevented, true, "the browser's own menu stays shut");
  assert.equal(p.$("caps-menu").classList.contains("hidden"), false);
  assert.deepEqual(p.$("caps-menu").querySelectorAll(".ctx-item").map((b) => b.textContent), ["Skills and plugins…", "Nightly memory: …", "Sandbox: …", "Keys…", "Hostnames…", "Start dev server", "What it owns…", "Move to group›", "No group (Other)", "New group…", "Remove repo…"], "a repo in the only group can leave it or make a new one");
  p.$("caps-menu").querySelector(".ctx-item").click();
  await p.settle();
  assert.equal(p.$("caps-menu").classList.contains("hidden"), true);
  assert.equal(p.$("caps-overlay").classList.contains("hidden"), false);
  assert.equal(p.$("caps-sheet").querySelector(".sheet-title").textContent, "app · skills and plugins");
  assert.equal(p.$("caps-sheet").querySelector(".cap-base").textContent, "Always on: CLAUDE.md, memory, the bus, thread limits.");
  assert.deepEqual(capRows(p), [["qa", "On from ChartLabs", "As group"], ["chrome-pool", "Off from ChartLabs", "As group"]]);
  assert.match(p.$("caps-sheet").querySelector(".cap-foot").textContent, /^This repo's sessions load about 1\.4k tokens of these\. Changes apply when a session next starts\.$/);
  p.$("caps-sheet").querySelector('.cap-item[data-cap="qa"] .seg-opt[data-state="off"]').click();
  await p.settle();
  assert.deepEqual(p.book.calls.filter((c) => c.method === "PUT").map((c) => [c.url, c.body]), [["/v1/workspaces/ws1/capabilities/qa", { state: "off" }]]);
  assert.deepEqual(capRows(p)[0], ["qa", "On in ChartLabs, off here", "Off"], "the panel reads its list again");
  assert.match(p.$("caps-sheet").querySelector(".cap-foot").textContent, /load none of these/);
  p.doc.handlers.keydown({ key: "Escape", target: p.doc.body, preventDefault() {} });
  assert.equal(p.$("caps-overlay").classList.contains("hidden"), true, "Escape closes it");
});

// --- the header's ⋯ menu on a session ---

const plainThread = { id: "p1", workspaceId: "ws1", kind: "coworker", title: "Plain notes", cwd: "/p/app", model: "", state: "running", attention: "idle", paneId: "pane-p1", createdAt: 4 };
const agyThread = { ...threadLead, id: "g1", kind: "coworker", title: "Gemini work", sdk: "antigravity", threadId: 0, paneId: "pane-g1", name: "app-agy" };
const rowMenu = (over = {}) => boot({ sessions: [{ ...lead }, { ...threadLead }, { ...plainThread }, { ...agyThread }], search: "?s=lead1", ...over,
  routes: [...(over.routes || []), [/^GET \/v1\/workspaces\/ws1\/memory-tidy$/, () => ({ on: true })], [/^GET \/v1\/threads$/, () => ({ threads: [detail.thread] })]] });

test("the header's ⋯ acts on the session on screen, has no Merge or Close, and ending a session returns to its repo Dashboard", async () => {
  const p = await rowMenu({ search: "?s=t1", routes: [[/^POST \/v1\/sessions\/t1\/title$/, (body) => ({ title: body.title })]] });
  assert.equal(p.$("merge-thread"), null, "Merge thread is removed");
  assert.equal(p.$("end-thread"), null, "Close thread is removed");
  const click = async (id) => { p.$(id).click(); await p.settle(); const c = p.posts().pop(); return [c.url, c.body]; };
  assert.deepEqual(await click("rename"), ["/v1/sessions/t1/title", { title: "Renamed" }]);
  assert.deepEqual(await click("sleep"), ["/v1/sessions/t1/wanted", { wanted: "asleep" }]);
  assert.deepEqual(await click("end"), ["/v1/sessions/t1/wanted", { wanted: "done" }]);
  assert.equal(p.book.pushed.pop(), "/?ws=ws1&tab=dashboard", "ending a repo session returns to its repo Dashboard");
  assert.equal(p.$("page").classList.contains("dash-mode"), true);
});

test("a read that fails after another sheet was opened leaves that sheet alone", async () => {
  let fail;
  const late = new Promise((resolve) => { fail = resolve; });
  const p = await boot({ sessions: [lead], routes: [[/^GET \/v1\/workspaces\/ws1\/capabilities$/, () => late], ...capRoutes({})] });
  p.$("tree").querySelector(".row").oncontextmenu({ preventDefault() {} });
  p.$("caps-menu").querySelector(".ctx-item").click();
  p.$("tree").querySelector(".group-head .side-more").click();
  p.$("caps-menu").querySelector(".ctx-item").click();
  await p.settle();
  fail({ fail: 500, error: "the repo's read failed" });
  await p.settle();
  assert.equal(p.$("caps-sheet").querySelector(".sheet-title").textContent, "ChartLabs · skills and plugins");
  assert.equal(p.$("caps-sheet").querySelector(".cap-error"), null, "the repo's error is not the group's");
  assert.deepEqual(capRows(p).map((r) => r[2]), ["On", "Off"]);
});

test("an Update that answers after another sheet was opened says nothing on that sheet", async () => {
  let answer;
  const late = new Promise((resolve) => { answer = resolve; });
  const p = await boot({ sessions: [lead], routes: [[/^POST \/v1\/capabilities\/sources\/personal\/update$/, () => late], ...capRoutes({})] });
  p.$("open-settings").click();
  await p.settle();
  capsTab(p).querySelector(".cap-src button").click();
  p.doc.handlers.keydown({ key: "Escape", target: p.doc.body, preventDefault() {} });
  assert.equal(p.$("settings-modal").classList.contains("hidden"), true, "Escape closes the Settings window");
  p.$("tree").querySelector(".group-head .side-more").click();
  p.$("caps-menu").querySelector(".ctx-item").click();
  await p.settle();
  answer({ fail: 502, error: "git fetch failed" });
  await p.settle();
  assert.equal(p.$("caps-sheet").querySelector(".sheet-title").textContent, "ChartLabs · skills and plugins");
  assert.equal(p.$("caps-sheet").querySelector(".cap-error"), null, "the Update's error is not the group's");
  p.$("caps-sheet").querySelector('.cap-item[data-cap="qa"] .seg-opt[data-state="off"]').click();
  await p.settle();
  assert.equal(p.$("caps-sheet").querySelector(".cap-error"), null, "an action on the sheet still open still runs");
});

test("a group's ⋯ opens the group's own panel, on or off", async () => {
  const p = await boot({ sessions: [lead], routes: capRoutes({}) });
  p.$("tree").querySelector(".group-head .side-more").click();
  p.$("caps-menu").querySelector(".ctx-item").click();
  await p.settle();
  assert.equal(p.$("caps-sheet").querySelector(".sheet-title").textContent, "ChartLabs · skills and plugins");
  assert.deepEqual(capRows(p).map((r) => r[2]), ["On", "Off"]);
});

test("the sessions on the old list are named under the panel, and restarted only after a yes", async () => {
  const stale = { ...lead, loadoutStale: true };
  let asked = "";
  const p = await boot({ sessions: [stale], routes: capRoutes({}), confirm: (q) => { asked = q; return true; } });
  p.$("tree").querySelector(".row").oncontextmenu({ preventDefault() {} });
  p.$("caps-menu").querySelector(".ctx-item").click();
  await p.settle();
  assert.equal(p.$("caps-sheet").querySelector(".cap-stale").textContent.trim(), "1 running session uses the old list.");
  assert.equal(p.posts().length, 0, "nothing restarts by itself");
  p.$("caps-sheet").querySelector(".cap-foot .apply").click();
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.url), ["/v1/sessions/lead1/restart"]);
  assert.equal(p.$("caps-sheet").querySelector(".cap-note").textContent, "Restarting 1 session.");
  assert.equal(asked, "Restart 1 session now? Each stops what it is doing and starts again on the new list.", "the page asks first");
  const no = await boot({ sessions: [stale], routes: capRoutes({}), confirm: () => false });
  no.$("tree").querySelector(".row").oncontextmenu({ preventDefault() {} });
  no.$("caps-menu").querySelector(".ctx-item").click();
  await no.settle();
  no.$("caps-sheet").querySelector(".cap-foot .apply").click();
  await no.settle();
  assert.equal(no.posts().length, 0, "a no restarts nothing");
});

test("a running session whose skills changed says so in its header, with Restart now", async () => {
  const p = await boot({ sessions: [{ ...lead, loadoutStale: true }], search: "?s=lead1" });
  assert.equal(p.$("loadout-bar").classList.contains("hidden"), false);
  p.$("loadout-restart").click();
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.url), ["/v1/sessions/lead1/restart"]);
  assert.equal(p.$("loadout-bar").classList.contains("hidden"), true, "gone while the restart is on its way");
  const fresh = await boot({ sessions: [lead], search: "?s=lead1" });
  assert.equal(fresh.$("loadout-bar").classList.contains("hidden"), true);
});

test("Settings lists the sources and every entry, and Update says what it pulled", async () => {
  const p = await boot({ sessions: [lead], routes: [[/^POST \/v1\/capabilities\/sources\/personal\/update$/, () => ({ source: { id: "personal" }, changed: [{ id: "chrome-pool" }], added: [] })], ...capRoutes({})] });
  assert.equal(p.$("settings-modal").classList.contains("hidden"), true, "closed until asked for");
  p.$("open-settings").click();
  await p.settle();
  assert.equal(p.$("settings-modal").classList.contains("hidden"), false, "the Settings button opens the one window");
  assert.equal(p.$("caps-overlay").classList.contains("hidden"), true, "and no sheet of this page's own beside it");
  const sheet = capsTab(p);
  assert.equal(sheet.classList.contains("hidden"), false, "this page's own tab is the one on show");
  assert.equal(sheet.querySelector(".cap-where").textContent, "git · me/claude-personal · 4f2a91c · checked today");
  assert.equal(sheet.querySelector(".cap-src .cap-tag").textContent, "1 update", "the pinned qa is behind");
  assert.deepEqual(capRows(p, sheet).map((r) => r[1]), [
    "~1.4k tokens · pinned at 1.9.0 · on in ChartLabs",
    "~0.9k tokens · 2.0.0 · follows newest · on nowhere",
  ]);
  const head = sheet.querySelector(".cap-group-head");
  assert.equal(head.textContent, "›personal2", "the entries sit under their source, with how many");
  assert.equal(sheet.querySelector('.cap-item[data-cap="qa"] .cap-tag').textContent, "update 1.9.0 → 1.9.2");
  head.click();
  assert.equal(capsTab(p).querySelectorAll(".cap-item").length, 0, "a click on the heading folds its section");
  capsTab(p).querySelector(".cap-group-head").click();
  assert.equal(capsTab(p).querySelectorAll(".cap-item").length, 2, "and another unfolds it");
  sheet.querySelector(".cap-src button").click();
  await p.settle();
  assert.equal(p.posts().pop().url, "/v1/capabilities/sources/personal/update");
  assert.equal(capsTab(p).querySelector(".cap-note").textContent, "personal: 1 changed.");
});

test("a folded source stays folded on the next visit, and a stored value that is not a list leaves every source open", async () => {
  const kept = new Map([["ccmux-user", "Pat"]]);
  const storage = { getItem: (k) => (kept.has(k) ? kept.get(k) : null), setItem: (k, v) => kept.set(k, String(v)) };
  const openTab = async (p) => { p.$("open-settings").click(); await p.settle(); return capsTab(p); };
  const first = await boot({ sessions: [lead], storage, routes: capRoutes({}) });
  (await openTab(first)).querySelector(".cap-group-head").click();
  assert.equal(kept.get("ccmux-caps-folded"), '["personal"]');
  const again = await boot({ sessions: [lead], storage, routes: capRoutes({}) });
  const tab = await openTab(again);
  assert.equal(tab.querySelector(".cap-group").className, "cap-group folded", "it opens the way it was left");
  kept.set("ccmux-caps-folded", "5"); // a hand edit, or another page's key
  const odd = await boot({ sessions: [lead], storage, routes: capRoutes({}) });
  assert.equal((await openTab(odd)).querySelectorAll(".cap-item").length, 2, "the list still draws, every source open");
});

test("Notifications on this page: Enable files the device under the page's own name, and one listener hears taps", async () => {
  const vapid = [/^GET \/v1\/push\/vapid/, () => ({ key: "QUJD" })];
  const p = await boot({ sessions: [lead], push: true, routes: [vapid, ...capRoutes({})] });
  p.$("open-settings").click();
  await p.settle();
  assert.equal(p.$("notif-status").textContent, "Get a push when a session needs you — even with ccmux closed.");
  assert.equal(p.$("notif-enable").classList.contains("hidden"), false);
  assert.equal(p.posts().length, 0, "opening Settings subscribes nothing");
  p.$("notif-enable").click();
  await p.settle();
  const sent = p.posts().filter((c) => c.url.startsWith("/v1/push/subscriptions"));
  assert.deepEqual(sent.map((c) => [c.url, c.body]), [["/v1/push/subscriptions?user=Pat", { endpoint: "https://push.example.invalid/abc", keys: { p256dh: "k", auth: "a" } }]]);
  assert.equal(p.book.sockets[0].url, "ws://d/v1/events?user=Pat&device=web", "the same name the page's presence goes by");
  assert.equal(p.$("notif-status").textContent, "Notifications are on for this device.");
  p.$("notif-disable").click();
  await p.settle();
  assert.deepEqual(p.book.calls.filter((c) => c.method === "DELETE").map((c) => [c.url, c.body]), [["/v1/push/subscriptions", { endpoint: "https://push.example.invalid/abc" }]]);
  assert.equal(p.book.subscription, null);
  assert.equal(p.book.swMessage.length, 1);
  // A daemon that cannot vouch: the stored name, as on the events socket.
  const plain = await boot({ sessions: [lead], push: true, routes: [vapid, [/^GET \/v1\/whoami/, () => ({ vouched: false, login: "stored-name" })], ...capRoutes({})] });
  plain.$("open-settings").click();
  await plain.settle();
  plain.$("notif-enable").click();
  await plain.settle();
  assert.deepEqual(plain.posts().map((c) => c.url), ["/v1/push/subscriptions?user=stored-name"]);
  assert.equal(plain.book.sockets[0].url, "ws://d/v1/events?user=stored-name&device=web");
});

test("the Settings window is whole, with Skills and plugins in front", async () => {
  const p = await boot({ sessions: [lead], routes: capRoutes({}) });
  const tabs = p.$("settings-tabs").querySelectorAll(".settings-tab");
  assert.deepEqual(tabs.map((t) => t.textContent), ["Skills and plugins", "Accounts", "Harnesses", "Agents", "Tasks", "Sandbox", "Tunnels", "Public links", "Notifications", "Keys"]);
  p.$("open-settings").click();
  await p.settle();
  const reads = p.book.calls.filter((c) => c.method === "GET").map((c) => c.url);
  for (const url of ["/v1/capabilities", "/v1/settings", "/v1/agents"]) assert.ok(reads.includes(url), `opening reads ${url}`);
  assert.ok(reads.some((u) => u.startsWith("/v1/whoami?user=")), "and asks who this page is, for the Notifications tab");
  assert.equal(p.$("whoami").textContent, "Signed in as Pat (pat@example.invalid).");
  assert.equal(p.$("agent-state").textContent, "No agents yet.", "the Agents tab read its list on a page with no agent menu");
  tabs[1].click();
  assert.equal(capsTab(p).classList.contains("hidden"), true, "picking Accounts puts this page's tab away");
  assert.equal(p.doc.querySelector('section[data-page="accounts"]').classList.contains("hidden"), false);
  p.$("settings-close").click();
  assert.equal(p.$("settings-modal").classList.contains("hidden"), true);
  p.$("tree").querySelector(".group-head .side-more").click();
  p.$("caps-menu").querySelector(".ctx-item").click();
  await p.settle();
  assert.equal(p.$("caps-overlay").classList.contains("hidden"), false, "a group's panel still opens as its own sheet");
  assert.equal(p.$("settings-modal").classList.contains("hidden"), true);
});

// A running task shows once in the sidebar, as its builder's session: the
// task row goes when the repo lists the session of the task's part in that
// repo, and a task that needs a person puts its amber on the session row.
test("a task whose builder session is listed shows once, as that session", async () => {
  const blog = { id: "ws2", name: "blog", repoPath: "/p/blog", git: { isGitRepo: true, branch: "main" } };
  const builder = (id, ws, task, createdAt) => ({ id, workspaceId: ws, kind: "thread", role: "builder", title: `Task #${task}: x`,
    cwd: "/w", model: "", state: "running", attention: "idle", paneId: "p-" + id, createdAt });
  const part = (id, repoPath, sessionId) => ({ id, repoPath, repo: repoPath.split("/").pop(), status: "working", plan: "p", sessionId });
  const tasks = [
    { id: 4, windowId: "w1", title: "Run", status: "running", parts: [part(1, "/p/app", "b4")], moves: [] },
    { id: 5, windowId: "w1", title: "Wait", status: "waiting", parts: [part(2, "/p/app")], moves: [] },
    { id: 6, windowId: "w1", title: "Ask", status: "needs_you", parts: [part(3, "/p/app", "b6")], moves: [] },
    { id: 7, windowId: "w1", title: "Two", status: "running", parts: [part(4, "/p/app", "b7a"), part(5, "/p/blog", "b7b")], moves: [] },
  ];
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "ws2"], taskSlots: 2 }];
  const sessions = [{ ...lead, attention: "idle" }, builder("b4", "ws1", 4, 2), builder("b6", "ws1", 6, 3), builder("b7a", "ws1", 7, 4)];
  const p = await boot({ workspaces: [repo, blog], windows, sessions, search: "?s=lead1",
    routes: [[/^GET \/v1\/tasks\?user=Pat$/, () => ({ tasks, counts: { w1: { running: 2, waiting: 1, needs_you: 1 } } })]] });
  const repoBox = (name) => p.$("tree").querySelectorAll(".repo").find((r) => r.querySelector(".row-name").textContent === name);
  assert.equal(repoBox("app").querySelectorAll(".side-task").length, 0, "sidebar is strictly 1 row per repo: no side-task rows");
  assert.equal(repoBox("app").querySelectorAll(".row.thread").length, 0, "sidebar has no indented builder rows");
  assert.ok(repoBox("app").querySelector(".row").classList.contains("att-waiting"), "a waiting task rolls up orange pulse to its repo row");
  // Live builders are already permanent tabs in the top strip, and the needy one flashes orange directly.
  const tabIds = p.$("repo-tabs").querySelectorAll(".rtab").map((t) => t.dataset.tab);
  assert.deepEqual(tabIds, ["dashboard", "lead1", "b4", "b6", "b7a"], "all live builders stay open as tabs in the top strip");
  const b6Tab = p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "b6");
  assert.ok(b6Tab.classList.contains("att-waiting"), "needing task highlights its builder tab directly");
  assert.ok(!b6Tab.classList.contains("temp"), "live builder tab is not temporary");
  assert.ok(!p.$("repo-tabs").querySelectorAll(".rtab")[0].classList.contains("att-waiting"), "Dashboard does not flash when the needing task has a live builder tab");
  // Clicking the orange-flashing repo row jumps directly to the needing builder tab.
  repoBox("app").querySelector(".row").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=b6", "clicking orange repo opens the needing builder directly");
  // Open Dashboard to see compact repo tasks preview (top 2 + "+ 2 more"); clicking a row opens its builder tab.
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "dashboard").click();
  await p.settle();
  const dashTasks = p.$("repo-dash").querySelectorAll(".dash-task-row");
  assert.deepEqual(dashTasks.map((x) => x.querySelector(".dash-preview-num").textContent), ["#6", "#4"], "needs-you task first, capped to 2 preview rows");
  assert.equal(p.$("repo-dash").querySelector(".dash-tasks .dash-more").textContent, "+ 2 more");
  assert.ok(dashTasks[0].classList.contains("needs"), "the task that needs a person is highlighted in amber");
  dashTasks[0].click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=b6", "clicking the task row opens the builder's conversation");
  assert.equal(p.$("repo-tabs").querySelector(".rtab.temp"), null, "live builder tab stays a regular tab with no close button");
});

test("multi-repo needs_you flashes only the stuck repo; switching back to a ready repo reopens its remembered tab", async () => {
  const other = { id: "ws2", name: "dukascopy", repoPath: "/p/dukascopy", git: { isGitRepo: true, branch: "main" } };
  const lead1 = { ...lead, attention: "idle" };
  const lead2 = { ...lead, id: "lead2", workspaceId: "ws2", attention: "idle" };
  const bApp = { id: "b-app", workspaceId: "ws1", threadId: 9, kind: "thread", role: "builder", title: "Task #370: Fix", cwd: "/w1", state: "running", attention: "idle", createdAt: 2 };
  const bDuk = { id: "b-duk", workspaceId: "ws2", threadId: 9, kind: "thread", role: "builder", title: "Task #370: Fix", cwd: "/w2", state: "running", attention: "needs_input", createdAt: 3 };
  const tasks = [{
    id: 370, windowId: "w1", title: "Fix", status: "needs_you",
    parts: [
      { id: 1, repo: "app", repoPath: "/p/app", status: "ready", sessionId: "b-app" },
      { id: 2, repo: "dukascopy", repoPath: "/p/dukascopy", status: "needs_you", sessionId: "b-duk" },
    ],
    moves: [],
  }];
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "ws2"], taskSlots: 1 }];
  const store = new Map();
  const storage = { getItem: (k) => (store.has(k) ? store.get(k) : null), setItem: (k, v) => store.set(k, String(v)) };
  const p = await boot({
    workspaces: [repo, other], windows, sessions: [lead1, lead2, bApp, bDuk], search: "?ws=ws1&tab=dashboard", storage,
    routes: [[/^GET \/v1\/tasks\?user=Pat$/, () => ({ tasks, counts: { w1: { needs_you: 1 } } })]],
  });
  const repoBox = (name) => p.$("tree").querySelectorAll(".repo").find((r) => r.querySelector(".row-name").textContent === name);
  assert.ok(!repoBox("app").querySelector(".row").classList.contains("att-waiting"), "ready repo does not flash orange even when sibling builder shares threadId and waits");
  assert.ok(repoBox("dukascopy").querySelector(".row").classList.contains("att-waiting"), "stuck repo flashes orange");

  // Click Claude on app, jump to dukascopy (opens Task #370 builder directly), then click app -> returns to Claude.
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "lead1").click();
  await p.settle();
  repoBox("dukascopy").querySelector(".row").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=b-duk", "clicking stuck repo opens its builder tab directly");
  repoBox("app").querySelector(".row").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=lead1", "returning to quiet repo reopens remembered Claude tab");
});

test("needing task without live builder highlights Dashboard; mixed needing tasks highlight both and toggle on second click", async () => {
  const leadIdle = { ...lead, attention: "idle" };
  const endedBuilder = { id: "b-old", workspaceId: "ws1", kind: "thread", role: "builder", title: "Task #10: Old", cwd: "/w", state: "done", attention: "idle", createdAt: 2 };
  const liveBuilder = { id: "b-live", workspaceId: "ws1", kind: "thread", role: "builder", title: "Task #11: Live", cwd: "/w", state: "running", attention: "idle", createdAt: 3 };
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1"], taskSlots: 2 }];

  // Case 1: merge_failed task whose builder has ended -> Dashboard tab gets att-waiting and clicking repo opens Dashboard.
  const p1 = await boot({
    workspaces: [repo], windows, sessions: [leadIdle, endedBuilder], search: "?s=lead1",
    routes: [[/^GET \/v1\/tasks\?user=Pat$/, () => ({
      tasks: [{ id: 10, windowId: "w1", title: "Old", status: "merge_failed", parts: [{ id: 1, repo: "app", repoPath: "/p/app", status: "ready", sessionId: "b-old" }], moves: [] }],
      counts: { w1: { merge_failed: 1 } },
    })]],
  });
  const tabs1 = p1.$("repo-tabs").querySelectorAll(".rtab");
  assert.ok(tabs1[0].classList.contains("att-waiting"), "Dashboard tab highlights when needing task has no live builder");
  p1.$("tree").querySelector(".repo .row").click();
  await p1.settle();
  assert.equal(p1.book.pushed.pop(), "/?ws=ws1&tab=dashboard", "clicking repo with builder-less needing task opens Dashboard");

  // Case 2: mixed (one live builder needs_you + one builder-less merge_failed) -> both Dashboard and builder highlight;
  // first repo click opens the live builder, second click on same repo while on that builder opens Dashboard.
  const p2 = await boot({
    workspaces: [repo], windows, sessions: [leadIdle, liveBuilder], search: "?s=lead1",
    routes: [[/^GET \/v1\/tasks\?user=Pat$/, () => ({
      tasks: [
        { id: 11, windowId: "w1", title: "Live", status: "needs_you", parts: [{ id: 2, repo: "app", repoPath: "/p/app", status: "needs_you", sessionId: "b-live" }], moves: [] },
        { id: 10, windowId: "w1", title: "Old", status: "merge_failed", parts: [{ id: 1, repo: "app", repoPath: "/p/app", status: "ready" }], moves: [] },
      ],
      counts: { w1: { needs_you: 1, merge_failed: 1 } },
    })]],
  });
  const tabs2 = p2.$("repo-tabs").querySelectorAll(".rtab");
  assert.ok(tabs2[0].classList.contains("att-waiting"), "Dashboard tab highlights for the builder-less task");
  assert.ok(tabs2.find((t) => t.dataset.tab === "b-live").classList.contains("att-waiting"), "live builder tab highlights for its needing task");
  p2.$("tree").querySelector(".repo .row").click();
  await p2.settle();
  assert.equal(p2.book.pushed.pop(), "/?s=b-live", "first click jumps to the live needing builder");
  p2.$("tree").querySelector(".repo .row").click();
  await p2.settle();
  assert.equal(p2.book.pushed.pop(), "/?ws=ws1&tab=dashboard", "second click while already on that builder toggles to Dashboard");
});

// The task queue on the thread page: a Tasks row per group with its counts,
// repo tasks inside each repo's Dashboard card, the queue in place of the
// conversation, and the header's two pickers storing the group's numbers.
test("a group's tasks show on the group row and in each repo's Dashboard card", async () => {
  const blog = { id: "ws2", name: "blog", repoPath: "/p/blog", git: { isGitRepo: true, branch: "main" } };
  const part = (id, repoPath) => ({ id, repoPath, repo: repoPath.split("/").pop(), status: "pending", plan: "p" });
  const tasks = [
    { id: 7, windowId: "w1", title: "Export", status: "waiting", parts: [part(1, "/p/app"), part(2, "/p/blog")], moves: [] },
    { id: 8, windowId: "w1", title: "Old", status: "done", parts: [part(3, "/p/app")], moves: [] },
    { id: 9, windowId: "w1", title: "Fix", status: "needs_you", parts: [part(4, "/p/blog")], moves: [] },
  ];
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "ws2"], taskSlots: 1 }];
  const p = await boot({ workspaces: [repo, blog], windows, sessions: [lead], search: "?ws=ws2&tab=dashboard",
    routes: [[/^GET \/v1\/tasks\?user=Pat$/, () => ({ tasks, counts: { w1: { waiting: 1, done: 1, needs_you: 1 } } })]] });
  const tree = p.$("tree");
  assert.deepEqual(tree.querySelectorAll(".row-name").map((n) => n.textContent), ["app", "blog"], "the Tasks rows are not repos");
  const row = tree.querySelector(".side-tasks");
  assert.equal(row.querySelector(".st-sub").textContent, "1 waiting · 1 done");
  assert.equal(row.querySelector(".st-alert").textContent, "1");
  assert.deepEqual(p.$("repo-dash").querySelectorAll(".dash-preview-num").map((n) => n.textContent), ["#9", "#7"], "blog's Dashboard lists blog's unfinished tasks, needs_you first");

  row.click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("tasks-mode"), "the queue takes the conversation's place");
  assert.ok(!p.$("tasks").classList.contains("hidden"));
  assert.equal(p.$("title").textContent, "Tasks");
  assert.equal(p.book.pushed.pop(), "/", "the conversation is left");
  assert.ok(p.$("tree").querySelector(".side-tasks").classList.contains("on"));

  p.$("tasks").onchange({ target: { dataset: { act: "priority" }, value: "2" } });
  p.$("tasks").onchange({ target: { dataset: { act: "slots" }, value: "0" } });
  await p.settle();
  const puts = p.book.calls.filter((c) => c.method === "PUT").map((c) => [c.url, c.body]);
  assert.deepEqual(puts, [["/v1/windows/w1/priority", { priority: 2 }], ["/v1/windows/w1/slots", { slots: 0 }]]);
  assert.equal(windows[0].taskPriority, 2, "the page's own window list holds the number at once");

  const reads = () => p.book.calls.filter((c) => c.url.startsWith("/v1/tasks")).length;
  const before = reads();
  p.book.sockets[0].onmessage({ data: JSON.stringify({ t: "tasks-changed" }) });
  await p.settle();
  assert.equal(reads(), before + 1, "a tasks-changed frame reads the queue again");

  p.$("tree").querySelector(".row").click();
  await p.settle();
  assert.ok(!p.$("page").classList.contains("tasks-mode"), "picking a repo closes the queue");
  assert.ok(p.$("tasks").classList.contains("hidden"));
  assert.equal(p.$("title").textContent, "app");
});

// A part's builder is a session: "Open session" in the queue shows its
// conversation here, in place of the queue. A worker from before builders
// were sessions ran in a terminal: the page says so.
test("a task part's builder opens as a conversation on this page, and a tmux worker is said to have none", async () => {
  const builder = { id: "b1", workspaceId: "ws1", threadId: 9, role: "builder", cwd: "/wt/app/task-7", worktree: "/wt/app/task-7", branch: "task/7-export",
    title: "Task #7: Export", name: "app-task-7", state: "running", attention: "running", paneId: "run-b1", createdAt: 2 };
  const part = (id, more) => ({ id, repoPath: "/p/app", repo: "app", status: "running", plan: "p", workspaceId: "ws1", ...more });
  const tasks = [{ id: 7, windowId: "w1", title: "Export", status: "running", moves: [],
    parts: [part(1, { paneId: "run-b1", sessionId: "b1" }), part(2, { paneId: "pane-old" })] }];
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1"], taskSlots: 1 }];
  const p = await boot({ workspaces: [repo], windows, sessions: [lead, builder], search: "?s=lead1",
    routes: [[/^GET \/v1\/tasks\?user=Pat$/, () => ({ tasks, counts: { w1: { running: 1 } } })]] });
  assert.equal(p.$("tree").querySelectorAll(".row").length, 1, "sidebar stays 1 row per repo");
  p.$("tree").querySelector(".side-tasks").click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("tasks-mode"));
  const press = (partId) => {
    const btn = { dataset: { act: "session" }, closest: (sel) => (sel === "[data-part]" ? { dataset: { part: String(partId) } } : null) };
    p.$("tasks").onclick({ target: { closest: (sel) => (sel === "[data-act]" ? btn : sel === ".tq-task" ? { dataset: { id: "7" } } : null) } });
  };
  press(2);
  await p.settle();
  assert.match(p.$("error-bar").textContent, /ran in a terminal/);
  assert.ok(p.$("page").classList.contains("tasks-mode"), "and the queue stays on this page");
  press(1);
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=b1", "the builder's conversation is picked");
  assert.ok(!p.$("page").classList.contains("tasks-mode"), "in place of the queue");
  assert.equal(p.$("title").textContent, "Task #7: Export");
  assert.equal(p.$("error-bar").textContent, "", "and the line about the other worker is gone");
  assert.equal(p.book.opened.length, 0, "no tab was opened for either");
});

test("the header shows how full the context is and how long the cache has left, and keeps its place blank with nothing known", async () => {
  const p = await boot({ sessions: [{ ...lead, attention: "idle" }], search: "?s=lead1" });
  assert.equal(p.$("gauge").classList.contains("hidden"), false, "its place is kept, so the pickers beside it do not move when it fills in");
  assert.equal(p.$("gauge").classList.contains("blank"), true);
  assert.equal(p.$("gauge").textContent, "");
  const result = { costUSD: 0.5, endedAt: Date.now() - 14 * 60000, cacheTtlMs: 3600000, context: { percent: 42, used: 84000, max: 200000 } };
  await p.frame({ t: "snapshot", boot: "b1", seq: 0, data: { messages: [], info: {}, result } });
  assert.equal(p.$("gauge").classList.contains("hidden"), false);
  assert.equal(p.$("gauge").classList.contains("blank"), false);
  assert.equal(p.$("gauge").textContent, "42% · cache 46 min");
  assert.match(p.$("gauge").title, /last reply 14 min ago/);
});

test("a cold cache is a snowflake beside the context share, not crossed-out words", async () => {
  const p = await boot({ sessions: [{ ...lead, attention: "idle" }], search: "?s=lead1" });
  const result = { endedAt: Date.now() - 70 * 60000, cacheTtlMs: 3600000, context: { percent: 42, used: 84000, max: 200000 } };
  await p.frame({ t: "snapshot", boot: "b1", seq: 0, data: { messages: [], info: {}, result } });
  assert.equal(p.$("gauge").textContent, "42% \u2744");
  assert.match(p.$("gauge").title, /expired 10 min ago/);
});

test("the header's status is a dot and a word, and the main session's line is short", async () => {
  const p = await boot({ sessions: [{ ...lead, attention: "idle" }], search: "?s=lead1" });
  assert.equal(p.$("state").className, "status idle");
  assert.equal(p.$("state").textContent, "Idle");
  assert.match(p.$("meta").textContent, / · main session$/);
  assert.match(p.$("model-shown").textContent, /^\S/, "the closed picker names a model");
  assert.equal(p.$("model-shown").textContent.includes("(default)"), false, "and drops (default)");
});

test("while a turn runs the header says the cache is live, not counting down", async () => {
  const p = await boot({ sessions: [{ ...lead, attention: "running" }], search: "?s=lead1" });
  const result = { endedAt: Date.now() - 70 * 60000, cacheTtlMs: 3600000, context: { percent: 42, used: 84000, max: 200000 } };
  await p.frame({ t: "snapshot", boot: "b1", seq: 0, data: { messages: [], info: {}, result, busy: true } });
  assert.equal(p.$("gauge").textContent, "42% · cache live", "a turn that runs past the hour keeps its cache warm");
});

test("the goal line shows only a goal the session wrote, never help text", async () => {
  const p = await boot({ sessions: [{ ...lead, attention: "idle" }], search: "?s=lead1" });
  assert.equal(p.$("goal").classList.contains("hidden"), true, "a lead with no goal has no goal line");
  const q = await boot({ sessions: [{ ...lead, attention: "idle", goal: "Reading the trades routes." }], search: "?s=lead1" });
  assert.equal(q.$("goal").classList.contains("hidden"), false);
  assert.equal(q.$("goal-text").textContent, "Reading the trades routes.");
});

// A repo's to-do list: its row under the repo with how many items wait and
// how urgent the worst is, the list in place of the conversation, and every
// button a person has on an item sent to the daemon as that item's change.
const todoItem = (id, over = {}) => ({ id, repo: "/p/app", text: "item " + id, urgency: "low", status: "open", addedBy: "app", createdAt: id * 1000, updatedAt: id * 1000, ...over });

async function todoPage(todos, opts = {}) {
  const blog = { id: "ws2", name: "blog", repoPath: "/p/blog-worktree", git: { isGitRepo: true, branch: "main" } };
  const state = { todos, confirmed: [] };
  const p = await boot({
    workspaces: [repo, blog], sessions: [lead], search: opts.search === undefined ? "?s=lead1" : opts.search,
    windows: [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "ws2"], taskSlots: 1 }],
    confirm: (q) => { state.confirmed.push(q); return opts.confirm !== false; },
    // blog's session is open on a worktree: the daemon names its list's key.
    routes: [[/^GET \/v1\/todos$/, () => ({ todos: state.todos, repos: { ws1: "/p/app", ws2: "/p/blog" } })], ...(opts.routes || [])],
  });
  const repoBox = (name) => p.$("tree").querySelectorAll(".repo").find((r) => r.querySelector(".row-name").textContent === name);
  const changes = () => p.book.calls.filter((c) => c.url.startsWith("/v1/todos") && c.method !== "GET").map((c) => [c.method, c.url, c.body]);
  const items = () => p.$("repo-todo").querySelectorAll(".rt-item");
  const itemOf = (id) => items().find((i) => i.dataset.id === String(id));
  return { p, state, repoBox, changes, items, itemOf };
}

test("a repo's row shows how many to-do items wait and how urgent the worst is; clicking the pill opens full To-dos", async () => {
  const { p, repoBox, items } = await todoPage([
    todoItem(1), todoItem(2, { urgency: "high", addedBy: "app-task-7" }), todoItem(3, { urgency: "medium", status: "tasked", taskId: 41 }),
    todoItem(4, { status: "done", doneBy: "Pat", doneAt: 9000 }), todoItem(5, { repo: "/p/blog", urgency: "medium" }),
  ]);
  assert.deepEqual(p.$("tree").querySelectorAll(".row-name").map((n) => n.textContent), ["app", "blog"], "the to-do pills are not repos");
  const appRow = repoBox("app").querySelector(".side-todo");
  assert.equal(appRow.querySelector(".sd-count").textContent, "2", "what a task has, and what is done, does not wait for anyone");
  assert.equal(appRow.querySelector(".sd-count").className, "sd-count u-high");
  assert.equal(appRow.title, "To-do: 1 high · 1 low · 1 tasked", "what they are is in the pill's title");
  const blogRow = repoBox("blog").querySelector(".side-todo");
  assert.equal(blogRow.querySelector(".sd-count").className, "sd-count u-medium", "a session on a worktree shows its repo's list, by the daemon's key");

  appRow.click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("todo-mode"), "clicking the pill opens full To-dos");
  assert.ok(!p.$("repo-todo").classList.contains("hidden"));
  assert.equal(p.$("title").textContent, "To-do");
  assert.ok(p.$("composer").classList.contains("hidden"), "there is nobody to message on To-dos");

  assert.deepEqual(items().map((i) => i.dataset.id), ["2", "3", "1", "4"], "high, then medium, then low; the done one last, folded");
  assert.deepEqual(items().map((i) => i.className), ["rt-item u-high s-open", "rt-item u-medium s-tasked", "rt-item u-low s-open", "rt-item s-done"]);
  assert.match(items()[0].querySelector(".rt-meta").textContent, /^#2added by app-task-7 · /);
  assert.equal(items()[1].querySelector(".rt-chip").textContent, "task #41");
  assert.deepEqual(items().map((i) => i.querySelectorAll(".rt-actions button").map((b) => b.textContent)),
    [["Make task", "Done", "Delete"], ["Done", "Delete"], ["Make task", "Done", "Delete"], ["Put back", "Delete"]]);
  const fold = p.$("repo-todo").querySelector(".rt-done");
  assert.equal(fold.open, false, "what is done is folded away");
  assert.equal(fold.querySelector("summary").textContent, "Done (1)");
  assert.match(fold.querySelector(".rt-meta").textContent, /done by Pat/);

  // Clicking ← Dashboard returns cleanly to that repo's Dashboard.
  const backBtn = p.$("repo-todo").querySelector(".rt-back");
  assert.ok(backBtn, "← Dashboard button is shown");
  backBtn.click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("dash-mode"), "← Dashboard returns to the repo Dashboard");
  assert.ok(!p.$("page").classList.contains("todo-mode"));
  assert.ok(p.$("repo-todo").classList.contains("hidden"));
  assert.equal(p.book.pushed.pop(), "/?ws=ws1&tab=dashboard");
});

test("on a to-do item a person changes its urgency, ticks it off, puts it back, deletes it and adds one", async () => {
  const { p, state, repoBox, changes, itemOf } = await todoPage([todoItem(1), todoItem(2, { urgency: "high" }), todoItem(4, { status: "done", doneBy: "Pat", doneAt: 9000 })]);
  repoBox("app").querySelector(".side-todo").click();
  await p.settle();

  const pick = itemOf(1).querySelector(".rt-urgency");
  assert.equal(pick.value, "low");
  pick.value = "high";
  pick.onchange();
  itemOf(2).querySelector(".rt-act-done").click();
  itemOf(4).querySelector(".rt-act-reopen").click();
  await p.settle();
  itemOf(2).querySelector(".rt-act-delete").click();
  await p.settle();
  assert.deepEqual(changes(), [
    ["PATCH", "/v1/todos/1", { urgency: "high" }], ["PATCH", "/v1/todos/2", { status: "done", by: "Pat" }],
    ["PATCH", "/v1/todos/4", { status: "open" }], ["DELETE", "/v1/todos/2", undefined],
  ]);
  assert.deepEqual(state.confirmed, ["Delete to-do #2? It is gone for good."], "only a delete asks first");

  const form = p.$("repo-todo").querySelector(".rt-add");
  const text = form.querySelector(".rt-text");
  await form.onsubmit({ preventDefault() {} });
  assert.equal(changes().length, 4, "an empty line adds nothing");
  text.value = "The export button does nothing on Safari";
  form.querySelector(".rt-urgency").value = "medium";
  await form.onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(changes()[4], ["POST", "/v1/todos", { repo: "/p/app", text: "The export button does nothing on Safari", urgency: "medium", by: "Pat" }]);
  assert.equal(text.value, "", "the line is emptied for the next one");
});

test("a delete that is not confirmed deletes nothing, and a refusal is said on the list", async () => {
  const { p, repoBox, changes, itemOf } = await todoPage([todoItem(1)], { confirm: false, routes: [[/^PATCH \/v1\/todos\/1$/, () => ({ fail: 409, error: "the same thing is on the list already as #9" })]] });
  repoBox("app").querySelector(".side-todo").click();
  await p.settle();
  itemOf(1).querySelector(".rt-act-delete").click();
  await p.settle();
  assert.deepEqual(changes(), []);
  itemOf(1).querySelector(".rt-act-done").click();
  await p.settle();
  const status = p.$("repo-todo").querySelector(".rt-status");
  assert.equal(status.textContent, "the same thing is on the list already as #9");
  assert.ok(status.classList.contains("bad"));
});

test("Make task puts the item in the repo's planning line through the daemon; one in the line can be sent again or put back", async () => {
  const { p, state, repoBox, changes, itemOf } = await todoPage([todoItem(1), todoItem(2, { status: "planning" }), todoItem(3, { status: "tasked" })]);
  const pill = repoBox("app").querySelector(".side-todo");
  assert.equal(pill.title, "To-do: 1 low · 1 planning · 1 tasked", "what is in the planning line is counted, and does not wait for anyone");
  assert.equal(pill.querySelector(".sd-count").textContent, "1");
  pill.click();
  await p.settle();
  assert.equal(itemOf(2).className, "rt-item u-low s-planning");
  assert.deepEqual(itemOf(2).querySelectorAll(".rt-actions button").map((b) => b.textContent), ["Send again", "Put back", "Done", "Delete"]);
  const chip = itemOf(2).querySelector(".rt-chip");
  assert.equal(chip.textContent, "planning");
  assert.equal(chip.tagName, "SPAN", "the repo has no planner yet (the daemon starts one): the chip links nowhere");
  assert.deepEqual(itemOf(3).querySelectorAll(".rt-actions button").map((b) => b.textContent), ["Send again", "Done", "Delete"], "sent to the repo's session before there were planners");
  assert.equal(itemOf(3).querySelector(".rt-chip").textContent, "sent to the repo's session to file");

  state.todos = [todoItem(1, { status: "planning" }), todoItem(2, { status: "planning" }), todoItem(3, { status: "tasked" })]; // what the daemon answers once the item is in the line
  itemOf(1).querySelector(".rt-act-task").click();
  await p.settle();
  assert.deepEqual(changes(), [["POST", "/v1/todos/1/task", { workspaceId: "ws1", sender: "Pat", model: "" }]]);
  assert.equal(p.$("repo-todo").querySelector(".rt-status").textContent, "Added #1 to app's planning line.");
  assert.equal(itemOf(1).className, "rt-item u-low s-planning", "the list is read again and shows it in the line");
  assert.equal(p.book.calls.filter((c) => c.method === "POST" && /^\/v1\/sessions/.test(c.url)).length, 0, "the daemon makes the planner; the page starts no session and prompts none");

  itemOf(2).querySelector(".rt-act-again").click();
  await p.settle();
  assert.deepEqual(changes()[1], ["POST", "/v1/todos/2/task", { workspaceId: "ws1", sender: "Pat", model: "" }]);
  assert.equal(p.$("repo-todo").querySelector(".rt-status").textContent, "Sent #2 to app's planner again.");
  itemOf(2).querySelector(".rt-act-reopen").click();
  await p.settle();
  assert.deepEqual(changes()[2], ["PATCH", "/v1/todos/2", { status: "open" }], "Put back takes it out of the line");
});

test("an item in the planning line links to the repo's planner, which opens as a temporary tab", async () => {
  const planner = { id: "plan1", workspaceId: "ws1", kind: "planner", title: "Planner", cwd: "/p/app", model: "", state: "running", attention: "idle", paneId: "pane9", createdAt: 5 };
  const blog = { id: "ws2", name: "blog", repoPath: "/p/blog-worktree", git: { isGitRepo: true, branch: "main" } };
  const p = await boot({
    workspaces: [repo, blog], sessions: [lead, planner], search: "?s=lead1",
    windows: [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "ws2"], taskSlots: 1 }],
    routes: [[/^GET \/v1\/todos$/, () => ({ todos: [todoItem(1, { status: "planning" }), todoItem(2, { repo: "/p/blog", status: "planning" })], repos: { ws1: "/p/app", ws2: "/p/blog" } })]],
  });
  const repoBox = (name) => p.$("tree").querySelectorAll(".repo").find((r) => r.querySelector(".row-name").textContent === name);
  assert.match(p.$("meta").textContent, /main session$/);
  assert.deepEqual(repoBox("app").querySelectorAll(".row-name").map((n) => n.textContent), ["app"], "sidebar is 1 row per repo: planner lives on Dashboard");

  repoBox("app").querySelector(".side-todo").click();
  await p.settle();
  const chip = p.$("repo-todo").querySelectorAll(".rt-item").find((i) => i.dataset.id === "1").querySelector(".rt-chip");
  assert.equal(chip.tagName, "A");
  assert.equal(chip.textContent, "planning");
  assert.equal(chip.getAttribute ? chip.getAttribute("href") || chip.href : chip.href, "/?s=plan1");
  chip.onclick({ preventDefault() {} });
  await p.settle();
  assert.equal(p.$("page").classList.contains("todo-mode"), false, "the planner's conversation opens");
  assert.equal(p.$("title").textContent, "Planner");
  assert.match(p.$("meta").textContent, /app's planner · plans to-do items and files them as tasks/);
  assert.ok(p.$("repo-tabs").querySelector(".rtab.temp"), "planner shows as a temporary closable tab");

  repoBox("blog").querySelector(".side-todo").click();
  await p.settle();
  const other = p.$("repo-todo").querySelectorAll(".rt-item").find((i) => i.dataset.id === "2").querySelector(".rt-chip");
  assert.equal(other.tagName, "SPAN", "blog has no planner: app's is not offered for its line");
});

test("the planning chip follows the planner: made after the list was drawn, then replaced by a new one", async () => {
  const planner = (id) => ({ id, workspaceId: "ws1", kind: "planner", title: "Planner", cwd: "/p/app", model: "", state: "running", attention: "idle", paneId: "pane-" + id, createdAt: 5 });
  const live = { sessions: [lead] };
  const { p, repoBox, itemOf } = await todoPage([todoItem(1, { status: "planning" })], { routes: [[/^GET \/v1\/sessions$/, () => ({ sessions: live.sessions })]] });
  repoBox("app").querySelector(".side-todo").click();
  await p.settle();
  assert.equal(itemOf(1).querySelector(".rt-chip").tagName, "SPAN", "no planner yet");
  const sessionsChanged = async () => {
    p.book.sockets[0].onmessage({ data: JSON.stringify({ t: "sessions-changed", workspace: "ws1" }) });
    p.book.timers.pop().fn();
    await p.settle();
  };
  // The daemon made the planner; no to-do changed, only the sessions.
  live.sessions = [lead, planner("plan1")];
  await sessionsChanged();
  assert.equal(itemOf(1).querySelector(".rt-chip").href, "/?s=plan1", "the chip links to the planner as soon as the page knows it");
  // That planner ended and the daemon started a new one for the line.
  live.sessions = [lead, { ...planner("plan1"), state: "done" }, planner("plan2")];
  await sessionsChanged();
  assert.equal(itemOf(1).querySelector(".rt-chip").href, "/?s=plan2", "never a link to a planner that ended");
  assert.ok(p.$("page").classList.contains("todo-mode"), "the full To-do list stays on screen");
});

test("a todos-changed frame reads the lists again, and switching to Tasks or a repo row leaves To-dos", async () => {
  const { p, state, repoBox, items } = await todoPage([todoItem(1)], { routes: [[/^GET \/v1\/tasks/, () => ({ tasks: [], counts: {} })]] });
  repoBox("app").querySelector(".side-todo").click();
  await p.settle();
  const reads = () => p.book.calls.filter((c) => c.method === "GET" && c.url === "/v1/todos").length;
  const before = reads();
  const typed = p.$("repo-todo").querySelector(".rt-text");
  typed.value = "half a thou";
  state.todos = [todoItem(1), todoItem(7, { urgency: "high", addedBy: "app-task-9" })]; // an agent added one meanwhile
  p.book.sockets[0].onmessage({ data: JSON.stringify({ t: "todos-changed" }) });
  await p.settle();
  assert.equal(reads(), before + 1);
  assert.deepEqual(items().map((i) => i.dataset.id), ["7", "1"], "the new item is on the list, in its urgency's place");
  assert.equal(repoBox("app").querySelector(".sd-count").textContent, "2");
  assert.equal(p.$("repo-todo").querySelector(".rt-text"), typed, "the line being typed on is the same element");
  assert.equal(typed.value, "half a thou", "and what was typed is still there");

  p.$("tree").querySelector(".side-tasks").click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("tasks-mode") && !p.$("page").classList.contains("todo-mode"), "the queue takes the To-do list's place");
  assert.ok(p.$("repo-todo").classList.contains("hidden"));
  assert.equal(p.$("title").textContent, "Tasks");
  p.$("tree").querySelectorAll(".repo")[0].querySelector(".side-todo").click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("todo-mode") && !p.$("page").classList.contains("tasks-mode"), "and To-dos take the queue's");
  assert.ok(p.$("tasks").classList.contains("hidden"));

  repoBox("app").querySelector(".row").click();
  await p.settle();
  assert.ok(!p.$("page").classList.contains("todo-mode"), "picking a sidebar repo row closes To-dos");
  assert.ok(p.$("repo-todo").classList.contains("hidden"));
});

test("the session's own step list is the Steps tab, apart from the repo's to-do list", async () => {
  const { p } = await todoPage([todoItem(1)]);
  await p.frame(snapshot({ todos: [{ id: "1", text: "Write the test", status: "in_progress" }] }));
  assert.equal(p.$("tab-todo"), null, "no tab is called to-do any more");
  assert.deepEqual(p.$("tab-steps").querySelectorAll(".todo-text").map((n) => n.textContent), ["Write the test"]);
  assert.equal(p.$("repo-todo").querySelectorAll(".todo-text").length, 0, "a session's steps are never on the repo's list");
  const html = fs.readFileSync(path.join(__dirname, "index.html"), "utf8");
  assert.deepEqual([...html.matchAll(/class="tab[^"]*"[^>]*data-tab="(\w+)"[^>]*>([^<]+)</g)].map((m) => [m[1], m[2]]),
    [["commits", "Git"], ["team", "Helpers"], ["steps", "Steps"]]);
  const empty = await todoPage([]);
  await empty.p.frame(snapshot());
  assert.equal(empty.p.$("tab-steps").textContent, "No step list in this session.");
});

// --- each person's own sidebar (threadsidectl.js) ---

const twoGroups = () => {
  const app = repo, dash = { id: "ws2", name: "shop", repoPath: "/p/shop" };
  const helpMe = { ...lead, id: "d1", workspaceId: "ws2", attention: "needs_input" };
  return {
    workspaces: [app, dash], sessions: [lead, helpMe],
    windows: [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1"] }, { id: "w2", name: "dasha", workspaceIds: ["ws2"] }],
  };
};
const groupNames = (p) => p.$("tree").querySelectorAll(".group-name").map((n) => n.textContent);
const puts = (p) => p.book.calls.filter((c) => c.method === "PUT").map((c) => [c.url, c.body]);

test("the person's order and folds draw at once: a folded group is its name, pulsing with a count", async () => {
  const mine = [{ windowId: "w2", collapsed: true, position: 0 }];
  const p = await boot({ ...twoGroups(), routes: [[/^GET \/v1\/me\/sidebar/, () => ({ groups: mine })]] });
  assert.ok(p.book.calls.some((c) => c.url === "/v1/me/sidebar?user=Pat"), "asked as the page's own name");
  assert.deepEqual(groupNames(p), ["dasha", "ChartLabs"]);
  const folded = p.$("tree").querySelector(".group.folded");
  assert.equal(folded.dataset.gid, "w2");
  assert.equal(folded.querySelectorAll(".row").length, 0, "its repos are folded away");
  const head = folded.querySelector(".group-head");
  assert.ok(head.classList.contains("att-waiting"), "a session inside needs someone");
  assert.equal(head.querySelector(".group-count").textContent, "1");
  assert.equal(head.querySelector(".group-sum").textContent, "1 repo", "folded, it still says what is inside");
  assert.equal(head.querySelector(".group-fold").textContent, "", "the arrow is a drawn icon, not a text glyph");
  assert.equal(head.querySelector(".group-fold").attrs["aria-expanded"], "false", "threads.css turns the arrow by this");
  assert.equal(folded.querySelector(".group-body"), null, "a folded group has no body");
  assert.equal(folded.children[0], head, "its header is still its first child");
  const open = p.$("tree").querySelector('.group[data-gid="w1"]');
  assert.equal(open.children.map((c) => c.className).join(","), "group-head,group-body", "an open group: its header, then its body");
  assert.equal(open.querySelector(".group-head .group-sum"), null, "open, its repos show themselves: no count");
  assert.equal(open.querySelector(".group-body .repo .row-name").textContent, "app");
  assert.equal(open.querySelector(".side-sub"), null, "a group with no agents has no Agents heading");
  head.querySelector(".group-fold").click();
  await p.settle();
  assert.deepEqual(puts(p), [["/v1/me/sidebar/w2?user=Pat", { collapsed: false }]]);
  assert.equal(p.$("tree").querySelector(".group.folded"), null, "shown at once");
  assert.equal(p.$("tree").querySelectorAll(".row-name").map((n) => n.textContent).join(","), "shop,app");
});

test("a fold that cannot be saved goes back and says so", async () => {
  const p = await boot({ ...twoGroups(), routes: [[/^PUT \/v1\/me\/sidebar\//, () => ({ fail: 503, error: "store down" })]] });
  p.$("tree").querySelector(".group-fold").click();
  await p.settle();
  assert.equal(p.$("tree").querySelector(".group.folded"), null, "back as it was");
  assert.match(p.$("tree").querySelector(".side-note").textContent, /^Could not save the fold \(store down\)/);
});

test("a group's menu moves it and opens it alone; Other has none of that", async () => {
  const p = await boot({ ...twoGroups(), workspaces: [...twoGroups().workspaces, { id: "ws3", name: "loose", repoPath: "/p/loose" }] });
  p.$("tree").querySelectorAll(".group-head .side-more")[0].click();
  const items = () => p.$("caps-menu").querySelectorAll(".ctx-item");
  assert.deepEqual(items().map((b) => b.textContent), ["Skills and plugins…", "Keys…", "Messages…", "Move down", "Open alone in a new window", "Add a repo here…", "Role agents…"]);
  items()[3].click();
  await p.settle();
  assert.deepEqual(puts(p), [["/v1/me/sidebar/order?user=Pat", { windowIds: ["w2", "w1"] }]]);
  assert.deepEqual(groupNames(p), ["dasha", "ChartLabs", "Other"], "moved at once");
  p.$("tree").querySelectorAll(".group-head .side-more")[1].click();
  assert.deepEqual(items().map((b) => b.textContent), ["Skills and plugins…", "Keys…", "Messages…", "Move up", "Open alone in a new window", "Add a repo here…", "Role agents…"]);
  items()[4].click();
  assert.deepEqual(p.book.opened, [["/?g=w1", "_blank"]]);
  assert.deepEqual(groupNames(p), ["dasha", "ChartLabs", "Other"], "Other stays last");
  assert.equal(p.$("tree").querySelectorAll(".group-fold").length, 2, "Other has no chevron");
});

test("a page opened for one group shows it alone, unfolded, and keeps to it", async () => {
  const mine = [{ windowId: "w2", collapsed: true, position: 0 }];
  const p = await boot({ ...twoGroups(), search: "?g=w2", routes: [[/^GET \/v1\/me\/sidebar/, () => ({ groups: mine })]] });
  assert.deepEqual(groupNames(p), ["dasha"]);
  assert.equal(p.$("tree").querySelector(".group-fold"), null, "nothing to fold here");
  assert.equal(p.$("tree").querySelectorAll(".row").length, 1, "its repos show though the person folded it");
  assert.equal(p.$("tree").querySelector(".side-alone").href, "/");
  p.$("tree").querySelector(".group-head .side-more").click();
  assert.deepEqual(p.$("caps-menu").querySelectorAll(".ctx-item").map((b) => b.textContent), ["Skills and plugins…", "Keys…", "Messages…", "Add a repo here…", "Role agents…"]);
  p.$("tree").querySelector(".row").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=d1&g=w2");
});

// --- groups: move a repo, add one ---

const menuOf = (p, name) => {
  const row = p.$("tree").querySelectorAll(".repo .row").find((r) => r.querySelector(".row-name").textContent === name);
  row.oncontextmenu({ preventDefault() {}, clientX: 10, clientY: 10 });
  return p.$("caps-menu");
};
const itemNamed = (box, text) => box.querySelectorAll(".ctx-item").find((b) => b.textContent === text);

test("a repo moves to another group from its menu, after the person says yes, and the lists are read again", async () => {
  const moved = [], asked = [];
  let answer = false;
  const p = await boot({ ...twoGroups(), confirm: (q) => { asked.push(q); return answer; },
    routes: [[/^PUT \/v1\/workspaces\/ws1\/group$/, (body) => { moved.push(body); return {}; }]] });
  const box = menuOf(p, "app");
  assert.deepEqual(box.querySelectorAll(".ctx-item").map((b) => b.textContent), ["Skills and plugins…", "Nightly memory: …", "Sandbox: …", "Keys…", "Hostnames…", "Start dev server", "What it owns…", "Move to group›", "dasha", "No group (Other)", "New group…", "Remove repo…"]);
  const sub = box.querySelector(".ctx-sub");
  assert.ok(sub.classList.contains("hidden"), "its groups wait behind the arrow");
  itemNamed(box, "Move to group›").click();
  assert.ok(!sub.classList.contains("hidden"), "a click opens them");
  assert.ok(!box.classList.contains("hidden"), "and leaves the menu open");
  itemNamed(box, "dasha").click();
  await p.settle();
  assert.match(asked[0], /^Move app from ChartLabs to dasha\?/);
  assert.match(asked[0], /running sessions restart/);
  assert.deepEqual(moved, [], "no: nothing moves");
  answer = true;
  const reads = p.book.calls.filter((c) => c.url === "/v1/windows").length;
  itemNamed(menuOf(p, "app"), "dasha").click();
  await p.settle();
  assert.deepEqual(moved, [{ group: "dasha" }]);
  assert.equal(p.book.calls.filter((c) => c.url === "/v1/windows").length, reads + 1, "the groups are read again");
  itemNamed(menuOf(p, "app"), "No group (Other)").click();
  await p.settle();
  assert.deepEqual(moved.pop(), { group: "" }, "out of any group");
});

test("a repo moves to a new group by name; an empty name or Other moves nothing and says why", async () => {
  const moved = [];
  let typed = "  Ops ";
  const p = await boot({ ...twoGroups(), prompt: () => typed, routes: [[/^PUT \/v1\/workspaces\/ws1\/group$/, (body) => { moved.push(body); return {}; }]] });
  itemNamed(menuOf(p, "app"), "New group…").click();
  await p.settle();
  assert.deepEqual(moved, [{ group: "Ops" }]);
  for (const bad of ["   ", "other"]) {
    typed = bad;
    itemNamed(menuOf(p, "app"), "New group…").click();
    await p.settle();
  }
  assert.equal(moved.length, 1, "neither moved it (an empty name would have taken it out of its group)");
  assert.match(p.$("error-bar").textContent, /no group are listed/);
  typed = "DASHA";
  itemNamed(menuOf(p, "app"), "New group…").click();
  await p.settle();
  assert.deepEqual(moved.pop(), { group: "dasha" }, "a name the daemon would match goes to that group");
  typed = null;
  itemNamed(menuOf(p, "app"), "New group…").click();
  await p.settle();
  assert.equal(moved.length, 1, "cancel moves nothing");
});

const projects = [[/^GET \/v1\/projects/, () => ({ path: "", projects: [{ name: "svc", path: "/p/svc", git: true }, { name: "lib", path: "/p/lib" }] })]];

test("the sidebar's + adds a folder as a repo in the group on screen, and opens it", async () => {
  const made = [];
  const p = await boot({ ...twoGroups(), search: "?s=lead1",
    routes: [...projects, [/^POST \/v1\/workspaces$/, (body) => { made.push(body); return { id: "ws9" }; }]] });
  assert.ok(p.$("repo-overlay").classList.contains("hidden"));
  p.$("add-repo").click();
  await p.settle();
  assert.ok(!p.$("repo-overlay").classList.contains("hidden"));
  const sheet = p.$("repo-sheet");
  assert.equal(sheet.querySelector(".nr-select").value, "ChartLabs", "the group of the repo on screen");
  assert.deepEqual(sheet.querySelector(".nr-select").children.map((o) => o.textContent), ["No group", "ChartLabs", "dasha", "New group…"]);
  assert.deepEqual(sheet.querySelectorAll(".nr-item").map((r) => r.textContent), ["svcgit+", "lib+"]);
  sheet.querySelector(".nr-add").click();
  await p.settle();
  assert.deepEqual(made, [{ name: "svc", repoPath: "/p/svc", createdBy: "web", startupCommand: "", group: "ChartLabs" }]);
  assert.ok(p.$("repo-overlay").classList.contains("hidden"), "the dialog closes");
  assert.equal(p.book.pushed.pop(), "/?ws=ws9&tab=dashboard", "and the new repo opens its Dashboard");
});

test("the + dialog makes a new group by name, refuses an empty one, and a group's menu opens it for that group", async () => {
  const made = [];
  const p = await boot({ ...twoGroups(), routes: [...projects, [/^POST \/v1\/workspaces$/, (body) => { made.push(body); return { id: "ws9" }; }]] });
  p.$("tree").querySelectorAll(".group-head .side-more")[1].click();
  itemNamed(p.$("caps-menu"), "Add a repo here…").click();
  await p.settle();
  const sheet = p.$("repo-sheet");
  assert.equal(sheet.querySelector(".nr-select").value, "dasha");
  const sel = sheet.querySelector(".nr-select");
  sel.value = "\n";
  sel.onchange();
  sheet.querySelector(".nr-add").click();
  await p.settle();
  assert.deepEqual(made, [], "no name: nothing made");
  assert.match(sheet.querySelector(".nr-note").textContent, /needs a name/);
  const name = sheet.querySelector(".nr-group .nr-input");
  name.value = "Ops";
  name.oninput();
  sheet.querySelector(".nr-add").click();
  await p.settle();
  assert.equal(made[0].group, "Ops");
});

test("the + dialog goes into a folder, makes one there with git init, and Escape closes it", async () => {
  const made = [], listed = [];
  const p = await boot({ ...twoGroups(), routes: [
    [/^GET \/v1\/projects/, () => { listed.push(p.book.calls[p.book.calls.length - 1].url); return { path: listed.length > 1 ? "code" : "", parent: "", projects: [{ name: "code", path: "/p/code" }] }; }],
    [/^POST \/v1\/projects$/, (body) => { made.push(body); return {}; }],
  ] });
  p.$("add-repo").click();
  await p.settle();
  const sheet = p.$("repo-sheet");
  sheet.querySelector(".nr-name").click();
  await p.settle();
  assert.equal(listed[1], "/v1/projects?path=code");
  assert.equal(sheet.querySelector(".nr-path").textContent, "/code");
  const folder = sheet.querySelector(".nr-folder .nr-input");
  folder.value = "new-svc";
  folder.oninput();
  sheet.querySelector(".nr-folder .primary").click();
  await p.settle();
  assert.deepEqual(made, [{ path: "code/new-svc", git: true }]);
  assert.equal(listed[2], "/v1/projects?path=code", "the folder is listed again");
  p.doc.dispatchEvent({ type: "keydown", key: "Escape" });
  assert.ok(p.$("repo-overlay").classList.contains("hidden"));
});

// --- an agent's earlier conversations ---

test("an agent's Earlier lists its conversations, shows one read only, and Back to now returns", async () => {
  const home = { id: "radar", name: "radar", agent: "radar", status: "cold", panes: null };
  const sess = { id: "a1", workspaceId: "radar", kind: "agent", name: "radar", state: "running", agentVersion: "1.2.0" };
  const old = { t: "snapshot", state: "past", data: { messages: [{ info: { id: "o1", role: "user" }, parts: [{ id: "o1.0", messageID: "o1", type: "text", text: "last week's brief" }] }] } };
  const reads = [];
  const p = await boot({
    workspaces: [repo, home], sessions: [sess], search: "?s=a1", windows: [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "radar"] }],
    routes: [
      [/^GET \/v1\/sessions\/a1\/conversations$/, () => ({ current: "c3", conversations: [{ id: "c3", title: "today", updated: Date.UTC(2026, 10, 20, 8), current: true }, { id: "c2", title: "the weekly brief", updated: Date.UTC(2026, 10, 13, 8) }] })],
      [/^GET \/v1\/sessions\/a1\/conversations\/c2$/, () => { reads.push("c2"); return old; }],
    ],
  });
  await p.frame(snapshot());
  const bubbles = () => p.$("blocks").querySelectorAll(".bubble").map((b) => b.textContent);
  assert.deepEqual(bubbles(), ["hello there"]);
  assert.equal(p.$("past").classList.contains("hidden"), false, "an agent's header has Earlier");
  p.$("past").click();
  await p.settle();
  const items = p.$("caps-menu").querySelectorAll(".ctx-item");
  assert.equal(items.length, 2);
  assert.match(items[0].textContent, /today \(now\)$/);
  assert.match(items[1].textContent, /^2026-11-13 \d\d:\d\d · the weekly brief$/);
  items[1].click();
  await p.settle();
  assert.deepEqual(reads, ["c2"]);
  assert.deepEqual(bubbles(), ["last week's brief"], "the earlier conversation takes the current one's place");
  assert.equal(p.$("past-bar").classList.contains("hidden"), false);
  assert.match(p.$("past-text").textContent, /^An earlier conversation, from 2026-11-13/);
  assert.equal(p.$("composer").classList.contains("hidden"), true, "it is read only");
  await p.frame({ t: "event", seq: 6, data: { type: "message.updated", properties: { info: { id: "p1", role: "user" } } } });
  await p.frame({ t: "event", seq: 7, data: { type: "message.part.updated", properties: { part: { id: "p1.0", messageID: "p1", type: "text", text: "live words" } } } });
  assert.deepEqual(bubbles(), ["last week's brief"], "what the agent says now does not land in the old conversation");
  p.$("past-back").click();
  await p.settle();
  assert.equal(p.$("past-bar").classList.contains("hidden"), true);
  assert.equal(p.$("composer").classList.contains("hidden"), false);
  assert.deepEqual(bubbles(), ["hello there", "live words"], "back to the current conversation, with what came meanwhile");
});

test("a repo's lead has no Earlier", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  assert.equal(p.$("past").classList.contains("hidden"), true);
});

// --- a repo's Notes ---

const notesShown = (p) => !p.$("notes").classList.contains("hidden");

test("the header's Notes button shows on repo session tabs, not on Dashboard, nothing picked, the task queue or an agent", async () => {
  assert.equal(notesShown(await boot()), false, "nothing picked");
  assert.equal(notesShown(await boot({ sessions: [lead], search: "?s=lead1" })), true, "a repo's main session");
  assert.equal(notesShown(await boot({ search: "?ws=ws1&new=lead" })), true, "a repo with no session yet");
  const member = { ...lead, id: "t1", kind: "coworker", title: "agy", cwd: "/p/app" };
  assert.equal(notesShown(await boot({ sessions: [lead, member], search: "?s=t1" })), true, "a co-worker, on its repo's notes");
  const home = { id: "radar", name: "radar", agent: "radar", status: "cold", panes: null };
  const agent = { id: "a1", workspaceId: "radar", kind: "agent", name: "radar", state: "running" };
  const a = await boot({ workspaces: [repo, home], sessions: [agent], search: "?s=a1", windows: [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "radar"] }] });
  assert.equal(notesShown(a), false, "a role agent has no repo");
  const dashP = await boot({ sessions: [lead], search: "?ws=ws1&tab=dashboard" });
  assert.equal(notesShown(dashP), false, "Dashboard shows Notes inline instead of the modal button");
  const { p, repoBox } = await todoPage([todoItem(1)], { routes: [[/^GET \/v1\/tasks/, () => ({ tasks: [], counts: {} })]] });
  repoBox("app").querySelector(".side-todo").click();
  await p.settle();
  assert.equal(notesShown(p), true, "full To-dos view keeps the repo's Notes button");
  p.$("tree").querySelector(".side-tasks").click();
  await p.settle();
  assert.equal(notesShown(p), false, "the task queue is a group's");
});

test("Notes opens the repo's own notes in the pop-up, saves on Esc, and a save elsewhere is read again", async () => {
  const pads = { ws1: "first line\nlast line" };
  // Before boot()'s GET /v1/workspaces, which would answer this path too.
  const routes = [
    [/^GET \/v1\/workspaces\/ws1\/scratchpad/, () => ({ content: pads.ws1, updatedAt: 1, updatedBy: "pat" })],
    [/^PUT \/v1\/workspaces\/ws1\/scratchpad/, (body) => { pads.ws1 = body.content; return { content: body.content, updatedAt: 2, updatedBy: "Pat" }; }],
  ];
  const member = { ...lead, id: "t1", kind: "", threadId: 3, role: "lead", cwd: "/p/app-wt/thread-3" };
  const p = await boot({ sessions: [lead, member], search: "?s=t1", routes });
  assert.equal(p.$("notes-overlay").classList.contains("hidden"), true);
  p.$("notes").click();
  await p.settle();
  assert.equal(p.$("notes-overlay").classList.contains("hidden"), false);
  assert.deepEqual(p.book.calls.filter((c) => c.url.includes("/scratchpad")).map((c) => [c.method, c.url]), [["GET", "/v1/workspaces/ws1/scratchpad?user=Pat"]], "the repo's workspace, never a worktree's");
  const area = p.$("notes-sheet").querySelector(".notes-text");
  assert.equal(area.value, "first line\nlast line");
  assert.equal(area.selectionStart, area.value.length, "the caret at the end");
  assert.equal(p.$("notes-sheet").querySelector(".notes-sub").textContent, "app · shared with everyone");
  area.value = "first line\nlast line\nmore";
  area.oninput();
  p.doc.dispatchEvent({ type: "keydown", key: "Escape", target: area });
  await p.settle();
  assert.equal(p.$("notes-overlay").classList.contains("hidden"), true, "Esc closes it");
  assert.equal(pads.ws1, "first line\nlast line\nmore", "and saved first");
  p.$("notes").click();
  await p.settle();
  pads.ws1 = "dasha's";
  const reads = () => p.book.calls.filter((c) => c.method === "GET" && c.url.includes("/scratchpad")).length;
  const before = reads();
  p.book.sockets[0].onmessage({ data: JSON.stringify({ t: "workspace-scratchpad", workspace: "ws1" }) });
  await p.settle();
  assert.equal(reads(), before + 1);
  assert.equal(area.value, "dasha's", "nothing unsaved here, so the change is taken");
});

// --- keys ---

// keyRoutes answer as the daemon does, over a list the case can look at.
function keyRoutes(list, sent) {
  const scopes = [{ scope: "repo", scopeId: "/p/app" }, { scope: "window", scopeId: "w1" }, { scope: "global", scopeId: "" }];
  const note = (method) => (body) => { sent.push([method, body]); return {}; };
  return [
    [/^GET \/v1\/workspaces\/ws1\/keys$/, () => ({ scopes, keys: list })],
    [/^GET \/v1\/windows\/w1\/keys$/, () => ({ scopes: scopes.slice(1), keys: list.filter((k) => k.scope !== "repo") })],
    [/^GET \/v1\/keys$/, () => ({ scopes: scopes.slice(2), keys: list.filter((k) => k.scope === "global") })],
    [/^GET \/v1\/workspaces\/ws1\/keys\/uses$/, () => ({ uses: [{ id: 1, scope: "repo", at: Date.now() - 120000, name: "STRIPE", action: "used", who: "app-task-7", command: "<b>pay</b> [STRIPE]" }] })],
    [/^POST .*\/keys$/, note("POST")], [/^PATCH \/v1\/keys\//, note("PATCH")], [/^DELETE \/v1\/keys\//, note("DELETE")],
  ];
}
const twoKeys = () => [
  { id: 1, scope: "repo", name: "STRIPE", note: "Own account", lastUsedAt: 0 },
  { id: 2, scope: "window", name: "STRIPE", note: "Test mode", lastUsedAt: 0, replacedBy: "repo" },
];
const type = (sheet, cls, text) => { const i = sheet.querySelector(cls); i.value = text; i.oninput(); };
const press = (box, text) => box.querySelectorAll("button").find((b) => b.textContent === text).click();

test("Keys on a repo's menu has a tab per level with counts, and strikes out what a closer level replaces", async () => {
  const p = await boot({ routes: keyRoutes(twoKeys(), []) });
  itemNamed(menuOf(p, "app"), "Keys…").click();
  await p.settle();
  const sheet = p.$("keys-sheet");
  assert.ok(!p.$("keys-overlay").classList.contains("hidden"));
  assert.equal(sheet.querySelector(".sheet-title").textContent, "app · keys");
  assert.deepEqual(sheet.querySelectorAll(".keys-tabs .seg-opt").map((b) => b.textContent), ["app (1)", "ChartLabs (1)", "Everywhere (0)"]);
  const rows = () => sheet.querySelectorAll(".key-row").map((r) => [r.classList.contains("off"), r.querySelector(".key-text").children.map((c) => c.textContent)]);
  assert.deepEqual(rows(), [[false, ["STRIPE", "Own account", "Never used"]]]);
  press(sheet, "ChartLabs (1)");
  assert.deepEqual(rows(), [[true, ["STRIPE", "Test mode", "Not used here: app has its own."]]]);
  press(sheet, "Use log");
  await p.settle();
  assert.equal(sheet.querySelector(".key-use").textContent, "2 min agoSTRIPE (app) used by app-task-7<b>pay</b> [STRIPE]", "a command is text");
  p.doc.handlers.keydown({ key: "Escape", target: p.doc.body, preventDefault() {} });
  assert.ok(p.$("keys-overlay").classList.contains("hidden"));
});

test("a key is added on the level picked, its value never drawn again, and the form outlives a refusal", async () => {
  const sent = [], list = twoKeys();
  let refuse = true;
  const routes = keyRoutes(list, sent);
  const p = await boot({ routes: [[/^POST \/v1\/windows\/w1\/keys$/, (body) => {
    if (refuse) throw new Error("PATH is not a name a key may have");
    sent.push(body);
    return {};
  }], ...routes] });
  itemNamed(menuOf(p, "app"), "Keys…").click();
  await p.settle();
  const sheet = p.$("keys-sheet");
  press(sheet, "+ Add key");
  const submit = async () => { await sheet.querySelector(".key-form").onsubmit({ preventDefault() {} }); await p.settle(); };
  assert.equal(sheet.querySelector(".key-value").type, "password");
  await submit();
  assert.equal(sheet.querySelector(".key-form .cap-error").textContent, "Give it a name.");
  let stopped = false;
  sheet.querySelector(".key-value").onpaste({ clipboardData: { getData: () => "a\nb" }, preventDefault: () => { stopped = true; } });
  assert.ok(stopped, "a paste of two lines does not go in as one");
  type(sheet, ".key-name", "NEW_KEY");
  type(sheet, ".key-value", "made-up-value");
  type(sheet, ".key-about", "For tests");
  const level = sheet.querySelector(".key-level");
  level.value = "window";
  level.onchange();
  await submit();
  assert.equal(sheet.querySelector(".key-name").value, "NEW_KEY", "what was typed stays after a refusal");
  p.$("keys-overlay").onclick({ target: p.$("keys-overlay") });
  assert.ok(!p.$("keys-overlay").classList.contains("hidden"), "a click beside a half-typed key keeps it");
  refuse = false;
  await submit();
  assert.deepEqual(sent, [{ name: "NEW_KEY", note: "For tests", value: "made-up-value" }]);
  assert.equal(sheet.querySelector(".key-form"), null);
  assert.match(sheet.querySelector(".cap-note").textContent, /^NEW_KEY is saved/);
  assert.equal(sheet.querySelector(".keys-tabs .seg-opt.on").textContent, "ChartLabs (1)", "the tab it was saved on");
});

test("Edit changes the note or the value, and Delete wants a second press", async () => {
  const sent = [];
  const p = await boot({ routes: keyRoutes(twoKeys(), sent) });
  itemNamed(menuOf(p, "app"), "Keys…").click();
  await p.settle();
  const sheet = p.$("keys-sheet");
  press(sheet, "Edit");
  assert.equal(sheet.querySelector(".key-value").value, "", "the value is never filled in");
  type(sheet, ".key-about", "Live");
  await sheet.querySelector(".key-form").onsubmit({ preventDefault() {} });
  await p.settle();
  press(sheet, "Edit");
  press(sheet, "Delete");
  assert.equal(sent.length, 1, "one press deletes nothing");
  press(sheet, "Really delete?");
  await p.settle();
  assert.deepEqual(sent, [["PATCH", { note: "Live" }], ["DELETE", undefined]]);
  press(sheet, "Edit");
  p.doc.handlers.keydown({ key: "Escape", target: p.doc.body, preventDefault() {} });
  assert.ok(!p.$("keys-overlay").classList.contains("hidden"), "Escape closes the form first");
});

test("a key cannot be added before the levels are read; Keys reads them again after a failure", async () => {
  let down = true;
  const p = await boot({ routes: [[/^GET \/v1\/keys$/, () => { if (down) throw new Error("db gone"); return { scopes: [{ scope: "global", scopeId: "" }], keys: [] }; }], ...keyRoutes([], [])] });
  p.$("open-settings").click();
  await p.settle();
  const tab = p.doc.querySelector(".keys-tab");
  press(tab, "+ Add key");
  assert.equal(tab.querySelector(".key-form"), null);
  assert.match(tab.querySelector(".cap-error").textContent, /could not be read: .*db gone/, "the reason stays on screen");
  down = false;
  press(tab, "Keys");
  await p.settle();
  press(tab, "+ Add key");
  type(tab, ".key-name", "A_KEY");
  type(tab, ".key-value", "made-up-value");
  await tab.querySelector(".key-form").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.book.calls.filter((c) => c.method === "POST" && c.url.endsWith("/keys")).map((c) => [c.url, c.body]), [["/v1/keys", { name: "A_KEY", note: "", value: "made-up-value" }]]);
});

test("the Settings window has a Keys tab for the ones everywhere, and a group its own dialog", async () => {
  const list = [...twoKeys(), { id: 3, scope: "global", name: "GITHUB", note: "", lastUsedAt: 0 }];
  const p = await boot({ routes: keyRoutes(list, []) });
  p.$("open-settings").click();
  await p.settle();
  const tab = p.doc.querySelector(".keys-tab");
  assert.deepEqual(tab.querySelectorAll(".key-title").map((n) => n.textContent), ["GITHUB"]);
  assert.equal(tab.querySelector(".keys-tabs"), null, "one level needs no tabs");
  const group = p.$("tree").querySelector(".group-name") || p.$("tree").querySelector(".group");
  let node = group;
  while (node && !node.oncontextmenu) node = node.parentNode;
  node.oncontextmenu({ preventDefault() {}, clientX: 1, clientY: 1 });
  itemNamed(p.$("caps-menu"), "Keys…").click();
  await p.settle();
  assert.deepEqual(p.$("keys-sheet").querySelectorAll(".keys-tabs .seg-opt").map((b) => b.textContent), ["ChartLabs (1)", "Everywhere (1)"]);
});

// --- saved site logins, the page beside the keys ---

// loginRoutes answer as the daemon does over a list of logins, beside the
// keys of twoKeys and one key everywhere. A case puts its own before them.
function loginRoutes(list, sent, over = {}) {
  const scopes = [{ scope: "repo", scopeId: "/p/app" }, { scope: "window", scopeId: "w1" }, { scope: "global", scopeId: "" }];
  const keys = [...twoKeys(), { id: 3, scope: "global", name: "ALL_PASS", note: "", lastUsedAt: 0 }, { id: 4, scope: "repo", name: "REPO_PASS", note: "", lastUsedAt: 0 }];
  const note = (method, answer = {}) => (body) => { sent.push([method, body]); return answer; };
  return [
    [/^GET \/v1\/workspaces\/ws1\/logins$/, () => ({ scopes, logins: list, off: over.off || "" })],
    [/^GET \/v1\/windows\/w1\/logins$/, () => ({ scopes: scopes.slice(1), logins: list.filter((l) => l.scope !== "repo"), off: "" })],
    [/^GET \/v1\/logins$/, () => ({ scopes: scopes.slice(2), logins: list.filter((l) => l.scope === "global"), off: "" })],
    [/^GET \/v1\/workspaces\/ws1\/logins\/uses$/, () => ({ uses: [{ id: 1, scope: "repo", at: Date.now() - 120000, name: "heritage", action: "opened", who: "pat", note: "from the Logins page" }] })],
    [/^POST \/v1\/logins\/[^/]+\/check$/, note("CHECK", { login: { state: "signed_out" } })],
    [/^POST \/v1\/logins\/[^/]+\/detect$/, note("DETECT", { login: { state: "signed_in", check: { url: "https://www.myheritage.com/home", signedInSelector: "#me" } } })],
    [/^POST \/v1\/logins\/[^/]+\/open$/, note("OPEN", { screen: "vnc://100.64.0.9:5902", said: "The site is open on the server's screen (vnc://100.64.0.9:5902), in the window LOGIN heritage-1. Log in there, then press I've signed in." })],
    [/^POST .*\/logins$/, note("POST", { door: over.door || "", detectNote: over.detectNote || "" })], [/^PATCH \/v1\/logins\//, note("PATCH", { door: "" })], [/^DELETE \/v1\/logins\//, note("DELETE")],
    ...keyRoutes(keys, []),
  ];
}
const heritage = (over) => ({ id: "heritage-1", scope: "repo", name: "heritage", address: "https://www.myheritage.com/login",
  check: { url: "https://www.myheritage.com/login", signedInSelector: "#me" }, form: {}, username: "pat", passwordKey: "", ask: false,
  state: "signed_in", lastingCookie: false, lastChecked: Date.now() - 60000, lastUsed: Date.now() - 120000, lastUsedBy: "app-s-1", ...over });

// loginsOf opens a repo's Keys… and its Site logins page.
async function loginsOf(list, sent, over) {
  const p = await boot({ routes: [...(over && over.routes || []), ...loginRoutes(list, sent, over)] });
  itemNamed(menuOf(p, "app"), "Keys…").click();
  await p.settle();
  const sheet = p.$("keys-sheet");
  press(sheet, "Site logins");
  await p.settle();
  return { p, sheet };
}
const loginRows = (sheet) => sheet.querySelectorAll(".login-row").map((r) => r.querySelector(".key-text").children.map((c) => c.textContent));

test("Site logins beside the keys: a tab per level, the state, won't last a restart, and who used it last", async () => {
  const list = [heritage(), heritage({ id: "arkiv-1", name: "arkiv", address: "https://arkiv.example/", state: "unknown", lastChecked: 0, lastUsed: 0 }),
    heritage({ id: "w-1", scope: "window", replacedBy: "repo", state: "signed_out", lastingCookie: true })];
  const { p, sheet } = await loginsOf(list, []);
  assert.equal(sheet.querySelector(".sheet-title").textContent, "app · logins");
  assert.equal(p.book.calls.filter((c) => /\/logins/.test(c.url)).length, 1, "the logins are read when their page is picked");
  assert.deepEqual(sheet.querySelectorAll(".logins-levels .seg-opt").map((b) => b.textContent), ["app (2)", "ChartLabs (1)", "Everywhere (0)"]);
  assert.deepEqual(loginRows(sheet), [
    ["heritage", "https://www.myheritage.com/login", "Signed in · checked 1 min ago · won't last a restart", "Last used 2 min ago by app-s-1"],
    ["arkiv", "https://arkiv.example/", "Unknown: not checked yet", "Never used"],
  ]);
  assert.equal(sheet.querySelectorAll(".login-in").length, 1, "only a signed-in login reads as signed in");
  press(sheet, "ChartLabs (1)");
  assert.deepEqual(loginRows(sheet), [["heritage", "https://www.myheritage.com/login", "Signed out · checked 1 min ago", "Not used here: app has its own."]]);
  press(sheet, "Use log");
  await p.settle();
  assert.equal(sheet.querySelector(".key-use").textContent, "2 min agoheritage (app) opened on the server's screen by patfrom the Logins page");
  press(sheet, "API keys");
  await p.settle();
  assert.equal(sheet.querySelector(".sheet-title").textContent, "app · keys");
  assert.deepEqual(sheet.querySelectorAll(".key-row .key-title").map((n) => n.textContent), ["STRIPE", "REPO_PASS"]);
});

test("Check now and Log in again ask the daemon, and Log in again says where the server's screen is", async () => {
  const sent = [];
  let let_go;
  const slow = new Promise((r) => { let_go = r; });
  const { p, sheet } = await loginsOf([heritage()], sent, { routes: [[/^POST \/v1\/logins\/heritage-1\/check$/, async () => { await slow; sent.push(["CHECK"]); return { login: { state: "unknown" } }; }]] });
  press(sheet, "Check now");
  await p.settle();
  const busy = sheet.querySelectorAll(".login-row button").find((b) => b.textContent === "Checking…");
  assert.ok(busy && busy.disabled, "the row says it is busy");
  let_go();
  await p.settle();
  assert.equal(sheet.querySelector(".cap-note").textContent, "heritage: Unknown: not checked yet.", "an unknown answer is never signed in");
  press(sheet, "Log in again");
  await p.settle();
  assert.deepEqual(sent.map((c) => c[0]), ["CHECK", "OPEN"]);
  assert.match(sheet.querySelector(".cap-note").textContent, /^heritage: The site is open on the server's screen \(vnc:\/\/100\.64\.0\.9:5902\)/);
});

test("I've signed in on a login that is set up checks it, and never detects again", async () => {
  const sent = [];
  let state = "signed_out";
  const check = (body) => { sent.push(["CHECK", body]); return { login: { state } }; };
  const { p, sheet } = await loginsOf([heritage({ state: "signed_out" })], sent, { routes: [[/^POST \/v1\/logins\/[^/]+\/check$/, check]] });
  press(sheet, "Log in again");
  await p.settle();
  press(sheet, "I've signed in");
  await p.settle();
  assert.ok(sheet.querySelector(".login-signin-strip"), "the strip stays while the site says signed out");
  state = "signed_in";
  press(sheet, "I've signed in");
  await p.settle();
  assert.deepEqual(sent.map((c) => c[0]), ["OPEN", "CHECK", "CHECK"]);
  assert.equal(sheet.querySelector(".login-signin-strip"), null, "and goes when it says signed in");
});

test("a detection that fails keeps the way back: the strip, its button and why", async () => {
  const sent = [];
  const routes = [[/^POST \/v1\/logins\/[^/]+\/detect$/, () => { sent.push(["DETECT"]); return { fail: 409, error: "could not find a log out button" }; }]];
  const { p, sheet } = await loginsOf([heritage({ state: "unknown", lastChecked: 0, check: { url: "", signedInSelector: "" } })], sent, { routes });
  press(sheet, "Log in");
  await p.settle();
  press(sheet, "I've signed in");
  await p.settle();
  assert.match(sheet.querySelector(".cap-error").textContent, /^heritage: could not find a log out button/);
  assert.ok(sheet.querySelector(".login-signin-strip"), "the strip stays");
  assert.equal(sheet.querySelector(".login-signed-in-btn").disabled, false);
  press(sheet, "I've signed in");
  await p.settle();
  assert.deepEqual(sent.map((c) => c[0]), ["OPEN", "DETECT", "DETECT"], "and can be pressed again");
});

test("Re-detect asks for the passkey first on a login that asks first, and not on another", async () => {
  for (const ask of [true, false]) {
    const sent = [];
    const k = await keyPage({ routes: loginRoutes([heritage({ ask, state: "unknown" })], sent) });
    await k.tap(k.sheet, "Site logins");
    await k.tap(k.sheet, "Re-detect");
    assert.equal(k.asks(), ask);
    if (ask) {
      assert.match(k.ask.textContent, /re-detect heritage/);
      assert.deepEqual(sent, [], "nothing before the touch");
      await k.go();
    }
    assert.deepEqual(sent.map((c) => c[0]), ["DETECT"]);
    assert.equal(k.note(), "heritage: Signed in.");
  }
});

test("simple login saves with only name + URL + password, and Log in -> I've signed in calls /detect", async () => {
  const sent = [];
  const { p, sheet } = await loginsOf([heritage({ id: "fresh-1", name: "fresh", state: "unknown", lastChecked: 0, check: { url: "", signedInSelector: "" } })], sent, { detectNote: "This site uses a multi-step login form." });
  assert.match(loginRows(sheet)[0][2], /Not set up yet: click Log in to sign in once/);
  press(sheet, "Log in");
  await p.settle();
  assert.ok(sheet.querySelector(".login-signin-strip"), "sign-in strip appears after opening");
  assert.equal(sheet.querySelector(".login-vnc-link").href, "vnc://100.64.0.9:5902");
  press(sheet, "I've signed in");
  await p.settle();
  assert.deepEqual(sent.map((c) => c[0]), ["OPEN", "DETECT"]);
  assert.equal(sheet.querySelector(".login-signin-strip"), null, "strip clears after detect succeeds");
  assert.equal(sheet.querySelector(".cap-note").textContent, "fresh: Signed in.");
  // Adding a new login needs only name + address (+ optional password), with Advanced collapsed.
  press(sheet, "+ Add login");
  assert.equal(sheet.querySelector(".login-advanced").open, false, "Advanced selectors are collapsed by default");
  type(sheet, ".login-name", "simple");
  type(sheet, ".login-address", "https://simple.example/login");
  type(sheet, ".login-password", "my-pass-1");
  await sheet.querySelector(".login-form").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(sent.at(-1), ["POST", { name: "simple", address: "https://simple.example/login", username: "", password: "my-pass-1" }]);
  assert.match(sheet.querySelector(".cap-note").textContent, /multi-step login form/);
});

test("a login can pick an existing key from its level or wider, and Add a key opens Keys there", async () => {
  const sent = [];
  const { p, sheet } = await loginsOf([], sent, { door: "chrome-pool did not answer" });
  press(sheet, "+ Add login");
  press(sheet, "Or pick an existing key…");
  const keyOptions = () => sheet.querySelector(".login-key").children.map((o) => o.value);
  assert.deepEqual(keyOptions(), ["", "ALL_PASS", "REPO_PASS", "STRIPE"]);
  const level = sheet.querySelector(".login-level");
  level.value = "window";
  level.onchange();
  assert.deepEqual(keyOptions(), ["", "ALL_PASS", "STRIPE"], "a repo's key is not offered to a group's login");
  const submit = async () => { await sheet.querySelector(".login-form").onsubmit({ preventDefault() {} }); await p.settle(); };
  type(sheet, ".login-name", "heritage");
  type(sheet, ".login-address", "https://www.myheritage.com/login");
  type(sheet, ".login-signed-in", "#me");
  const pick = sheet.querySelector(".login-key");
  pick.value = "ALL_PASS";
  pick.onchange();
  for (const [cls, v] of [[".login-user-field", "#u"], [".login-pass-field", "#p"], [".login-button", "#go"]]) type(sheet, cls, v);
  await submit();
  assert.deepEqual(sent, [["POST", { name: "heritage", address: "https://www.myheritage.com/login", check: { url: "", signedInSelector: "#me" },
    username: "", passwordKey: "ALL_PASS", form: { usernameSelector: "#u", passwordSelector: "#p", submitSelector: "#go" } }]]);
  assert.equal(p.book.calls.filter((c) => c.method === "POST").at(-1).url, "/v1/windows/w1/logins");
  assert.match(sheet.querySelector(".cap-note").textContent, /^heritage is saved\. .*chrome-pool was not told yet \(chrome-pool did not answer\)/);
  press(sheet, "+ Add login");
  sheet.querySelector(".login-level").value = "window";
  sheet.querySelector(".login-level").onchange();
  press(sheet, "Or pick an existing key…");
  press(sheet, "Add a key…");
  await p.settle();
  assert.equal(sheet.querySelector(".sheet-title").textContent, "app · keys");
  assert.ok(sheet.querySelector(".key-form .key-name"), "the keys' form is open");
  assert.equal(sheet.querySelector(".keys-tabs .seg-opt.on").textContent, "ChartLabs (1)", "on the login's level");
});

test("a keys list that could not be read says so in the password picker, and a kept key is not called gone", async () => {
  const { sheet } = await loginsOf([heritage({ passwordKey: "MH_PASS", form: { usernameSelector: "#u", passwordSelector: "#p", submitSelector: "#go" } })], [],
    { routes: [[/^GET \/v1\/workspaces\/ws1\/keys$/, () => { throw new Error("db gone"); }]] });
  assert.equal(sheet.querySelector(".cap-error"), null, "the logins themselves were read");
  press(sheet, "Edit");
  press(sheet, "Or pick an existing key…");
  assert.match(sheet.querySelector(".login-keys-error").textContent, /keys could not be read.*db gone/);
  assert.deepEqual(sheet.querySelector(".login-key").children.map((o) => o.textContent), ["No key: a person logs in by hand", "MH_PASS"]);
  assert.equal(sheet.querySelector(".login-key").value, "MH_PASS");
});

test("a key a login names that is not on its levels is said to be missing, once the keys were read", async () => {
  const { sheet } = await loginsOf([heritage({ passwordKey: "GONE", form: { usernameSelector: "#u", passwordSelector: "#p", submitSelector: "#go" } })], []);
  press(sheet, "Edit");
  press(sheet, "Or pick an existing key…");
  assert.equal(sheet.querySelector(".login-keys-error"), null);
  assert.deepEqual(sheet.querySelector(".login-key").children.map((o) => o.value), ["", "ALL_PASS", "REPO_PASS", "STRIPE", "GONE"]);
  assert.equal(sheet.querySelector(".login-key").children.at(-1).textContent, "GONE (no such key here)");
});

test("Edit sends only what changed, Delete wants a second press, and Ask me first is switched on the row", async () => {
  const sent = [];
  const { p, sheet } = await loginsOf([heritage({ passwordKey: "ALL_PASS", form: { usernameSelector: "#u", passwordSelector: "#p", submitSelector: "#go" } })], sent);
  const tick = sheet.querySelector(".login-ask-row");
  tick.checked = true;
  await tick.onchange();
  await p.settle();
  press(sheet, "Edit");
  assert.equal(sheet.querySelector(".login-name"), null, "a name is not changed");
  assert.equal(sheet.querySelector(".login-password").type, "password", "inline password field is available on edit");
  type(sheet, ".login-username", "sam");
  await sheet.querySelector(".login-form").onsubmit({ preventDefault() {} });
  await p.settle();
  press(sheet, "Edit");
  press(sheet, "Delete");
  assert.equal(sent.length, 2, "one press deletes nothing");
  press(sheet, "Really delete? Its browser profile goes too.");
  await p.settle();
  assert.deepEqual(sent, [["PATCH", { ask: true }], ["PATCH", { username: "sam" }], ["DELETE", undefined]]);
  assert.match(sheet.querySelector(".cap-note").textContent, /deleted, and its browser profile with it/);
  press(sheet, "Edit");
  p.doc.handlers.keydown({ key: "Escape", target: p.doc.body, preventDefault() {} });
  assert.ok(!p.$("keys-overlay").classList.contains("hidden"), "Escape closes the form first");
});

test("logins that do not work here say why, a refusal stays on screen, and Settings > Keys has the ones everywhere", async () => {
  const { p, sheet } = await loginsOf([], [], { off: "no key for chrome-pool", routes: [[/^POST \/v1\/workspaces\/ws1\/logins$/, () => { throw new Error("a login of that name is there already"); }]] });
  assert.match(sheet.querySelector(".login-off").textContent, /do not work on this server yet: no key for chrome-pool/);
  press(sheet, "+ Add login");
  for (const [cls, v] of [[".login-name", "x"], [".login-address", "https://x.example"], [".login-signed-in", ".me"]]) type(sheet, cls, v);
  await sheet.querySelector(".login-form").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.equal(sheet.querySelector(".login-form .cap-error").textContent, "a login of that name is there already");
  assert.equal(sheet.querySelector(".login-name").value, "x", "what was typed stays");
  p.doc.handlers.keydown({ key: "Escape", target: p.doc.body, preventDefault() {} });
  p.doc.handlers.keydown({ key: "Escape", target: p.doc.body, preventDefault() {} });
  p.$("open-settings").click();
  await p.settle();
  const tab = p.doc.querySelector(".keys-tab");
  press(tab, "Site logins");
  await p.settle();
  assert.ok(p.book.calls.some((c) => c.method === "GET" && c.url === "/v1/logins"));
  assert.equal(tab.querySelector(".logins-levels"), null, "one level needs no tabs");
  assert.equal(tab.querySelector(".quiet").textContent, "No logins here yet.");
});

// --- Copy and Show, behind a passkey ---

// keeper is the daemon's side of it: locked until a touch, like the real one
// (api/passkeys.go), over a device that says yes unless told otherwise.
const SECRET = "made-up-value-5521";
const buf = (text) => new Uint8Array(Buffer.from(text)).buffer;
async function keyPage(opts = {}) {
  const at = { open: false, devices: [{ id: "d1", label: "Mac", createdAt: 1, lastUsedAt: 0 }], origin: "https://d.example.invalid", clipboard: [], device: [], ...opts.at };
  const locked = { fail: 401, code: "locked", error: "Touch your passkey first." };
  const touch = async () => { if (at.no) throw Object.assign(new Error("no"), { name: "NotAllowedError" }); return { id: "Y3JlZA", rawId: buf("cred"), type: "public-key", response: { clientDataJSON: buf("c"), authenticatorData: buf("a"), signature: buf("s"), attestationObject: buf("o") } }; };
  const challenge = { challenge: "AQID", rpId: "d.example.invalid" };
  const routes = [
    ...(opts.routes || []),
    [/^GET \/v1\/passkeys$/, () => at.refused || { login: "pat@example.invalid", origin: at.origin, device: "iPhone", devices: at.devices, msLeft: at.open ? 300000 : 0 }],
    [/register\/start$/, () => (at.devices.length && !at.open ? locked : { publicKey: { ...challenge, user: { id: "AQ", name: "pat" } } })],
    [/register\/finish$/, (b) => { at.devices.push({ id: "d" + (at.devices.length + 1), label: b.label, createdAt: 2 }); return {}; }],
    [/unlock\/start$/, () => (at.devices.length ? { publicKey: challenge } : { fail: 409, code: "no-passkey", error: "none" })],
    [/unlock\/finish$/, () => { at.open = true; return { msLeft: 300000 }; }],
    [/passkeys\/lock$/, () => { at.open = false; return {}; }],
    [/^DELETE \/v1\/passkeys\//, () => { if (!at.open) return locked; at.devices.pop(); return {}; }],
    [/^POST \/v1\/keys\/\d+\/reveal$/, async () => { if (at.wait) await at.wait; return at.open ? { value: SECRET } : locked; }],
    ...keyRoutes(opts.keys || twoKeys(), []),
  ];
  const p = await boot({ routes, globals: {
    Date: class extends Date { static now() { return Date.now() + (at.later || 0); } },
    Uint8Array, atob, btoa, PublicKeyCredential: function () {}, ClipboardItem: at.plain ? undefined : function (parts) { this.parts = parts; },
    location: { search: "", protocol: "https:", host: "d", href: "", origin: opts.here || "https://d.example.invalid" },
    navigator: {
      credentials: { get: (o) => { at.device.push(["get", o.publicKey]); return touch(); }, create: (o) => { at.device.push(["create", o.publicKey]); return touch(); } },
      clipboard: {
        write: async ([item]) => { if (at.stiff) throw new Error("not in a press"); at.clipboard.push(await (await item.parts["text/plain"]).text()); },
        writeText: async (text) => { if (at.stiff) throw new Error("not in a press"); at.clipboard.push(text); },
      },
    },
  } });
  if (opts.settings) p.$("open-settings").click(); else itemNamed(menuOf(p, "app"), "Keys…").click();
  await p.settle();
  const sheet = opts.settings ? p.doc.querySelector(".keys-tab") : p.$("keys-sheet"), ask = p.$("passkey-sheet");
  const asks = () => !p.$("passkey-overlay").classList.contains("hidden");
  const tap = async (box, text) => { press(box, text); await p.settle(); };
  const go = async () => { ask.querySelector(".pk-go").click(); await p.settle(); };
  const reveals = () => p.book.calls.filter((c) => c.url.endsWith("/reveal")).map((c) => [c.url, c.body.for]);
  return { p, at, sheet, ask, asks, tap, go, reveals, names: () => sheet.querySelectorAll("button").map((b) => b.textContent), note: () => (sheet.querySelector(".cap-note") || {}).textContent };
}
const hide = (p) => { p.doc.visibilityState = "hidden"; p.doc.handlers.visibilitychange(); };

test("Copy asks for a touch, then copies without showing the value, and five minutes need no other", async () => {
  const k = await keyPage();
  await k.tap(k.sheet, "Copy");
  assert.ok(k.asks());
  assert.match(k.ask.textContent, /Use your passkey to copy STRIPE/);
  assert.deepEqual([k.reveals(), k.at.clipboard], [[], []], "nothing before the touch");
  await k.go();
  assert.ok(!k.asks());
  assert.deepEqual([k.at.clipboard, k.reveals()], [[SECRET], [["/v1/keys/1/reveal", "copy"]]]);
  assert.equal(k.note(), "STRIPE is copied.");
  assert.ok(!k.p.doc.body.textContent.includes(SECRET), "a copy never draws the value");
  assert.match(k.sheet.querySelector(".pk-chip").textContent, /^Unlocked [45]:\d\d · Lock now$/);
  await k.tap(k.sheet, "Copy");
  assert.equal(k.at.device.length, 1, "one touch was enough");
  assert.equal(k.at.clipboard.length, 2);
});

test("Show puts the value on screen and drops it: after 30 seconds, on Hide, another tab, a hidden page, closing, and Lock now", async () => {
  const k = await keyPage({ at: { open: true } });
  const shown = () => k.p.doc.body.textContent.includes(SECRET);
  const show = async () => { await k.tap(k.sheet, "Show"); assert.ok(shown()); };
  await show();
  k.p.book.timers.filter((t) => t.ms === 30000).pop().fn();
  assert.ok(!shown(), "30 seconds");
  const ways = { hide: () => press(k.sheet, "Hide"), level: () => press(k.sheet, "ChartLabs (1)"), log: () => press(k.sheet, "Use log"), hidden: () => hide(k.p) };
  for (const [name, way] of Object.entries(ways)) {
    await show();
    way();
    assert.ok(!shown(), name);
    k.p.doc.visibilityState = "visible";
    await k.tap(k.sheet, "Keys");
    press(k.sheet, "app (1)");
  }
  await show();
  await k.tap(k.sheet, k.sheet.querySelector(".pk-chip").textContent);
  assert.ok(!shown(), "Lock now");
  assert.equal(k.at.open, false);
  assert.equal(k.sheet.querySelector(".pk-chip"), null);
  k.at.open = true;
  k.p.doc.handlers.keydown({ key: "Escape", target: k.p.doc.body, preventDefault() {} });
  itemNamed(menuOf(k.p, "app"), "Keys…").click();
  await k.p.settle();
  await show();
  k.p.doc.handlers.keydown({ key: "Escape", target: k.p.doc.body, preventDefault() {} });
  assert.ok(!shown(), "closing");
});

test("a timer from an earlier Show does not hide a later one early", async () => {
  const k = await keyPage({ at: { open: true } });
  await k.tap(k.sheet, "Show");
  const first = k.p.book.timers.filter((t) => t.ms === 30000).pop();
  await k.tap(k.sheet, "Hide");
  await k.tap(k.sheet, "Show");
  first.fn();
  assert.ok(k.sheet.textContent.includes(SECRET));
});

test("a value that comes back to a page out of sight, or to a closed dialog, is dropped", async () => {
  for (const leave of [(k) => hide(k.p), (k) => k.p.doc.handlers.keydown({ key: "Escape", target: k.p.doc.body, preventDefault() {} })]) {
    let answer;
    const k = await keyPage({ at: { open: true, wait: new Promise((r) => { answer = r; }) } });
    await k.tap(k.sheet, "Show");
    leave(k);
    answer();
    await k.p.settle();
    assert.equal(k.reveals().length, 1);
    assert.ok(!k.p.doc.body.textContent.includes(SECRET));
  }
});

test("a copy the browser refuses is said, with a button that copies at once", async () => {
  const k = await keyPage({ at: { open: true, stiff: true } });
  await k.tap(k.sheet, "Copy");
  assert.equal(k.note(), undefined, "never says copied of a copy that was not made");
  assert.match(k.sheet.textContent, /Not copied yet/);
  assert.ok(!k.sheet.textContent.includes(SECRET));
  await k.tap(k.sheet, "Copy now");
  assert.match(k.sheet.querySelector(".cap-error").textContent, /still refuses/);
  k.at.stiff = false;
  await k.tap(k.sheet, "Copy now");
  assert.deepEqual([k.at.clipboard, k.note(), k.reveals().length], [[SECRET], "STRIPE is copied.", 1], "the second press asks the daemon for nothing");
  assert.ok(!k.names().includes("Copy now"));
});

test("a lock the daemon never heard of is said on both views, and one it took says nothing", async () => {
  for (const view of ["Keys", "Use log"]) {
    for (const down of [true, false]) {
      const k = await keyPage({ at: { open: true }, routes: down ? [[/passkeys\/lock$/, () => ({ fail: 500, error: "boom" })]] : [] });
      await k.tap(k.sheet, view);
      k.sheet.querySelector(".pk-chip").click();
      await k.p.settle();
      assert.equal(/could not be told to lock: boom/.test(k.sheet.textContent), down, `${view}, ${down}`);
      assert.equal(k.sheet.querySelector(".pk-chip"), null, "the page itself forgets at once");
    }
  }
});

test("a daemon that forgot the unlock is asked again, and what was pressed goes on", async () => {
  const k = await keyPage({ at: { open: true } });
  k.at.open = false;
  await k.tap(k.sheet, "Show");
  assert.ok(k.asks());
  assert.ok(!k.sheet.querySelector(".pk-chip"));
  await k.go();
  assert.ok(k.sheet.textContent.includes(SECRET));
});

test("no touch, no value: the dialog says it and takes another try, and Escape closes only the dialog", async () => {
  const k = await keyPage({ at: { no: true } });
  await k.tap(k.sheet, "Show");
  await k.go();
  assert.match(k.ask.querySelector(".cap-error").textContent, /Nothing was confirmed/);
  assert.deepEqual(k.reveals(), []);
  assert.ok(!k.ask.querySelector(".pk-go").disabled);
  k.p.doc.handlers.keydown({ key: "Escape", target: k.p.doc.body, preventDefault() {} });
  assert.ok(!k.asks());
  assert.ok(!k.p.$("keys-overlay").classList.contains("hidden"));
});

test("a touch that comes after Cancel does nothing", async () => {
  const k = await keyPage();
  await k.tap(k.sheet, "Copy");
  k.ask.querySelector(".pk-go").click();
  press(k.ask, "Cancel");
  await k.p.settle();
  assert.deepEqual([k.at.open, k.reveals(), k.at.clipboard], [false, [], []]);
});

test("a person with no passkey sets one up first, then goes on to what they pressed", async () => {
  const k = await keyPage({ at: { devices: [] } });
  await k.tap(k.sheet, "Copy");
  assert.match(k.ask.textContent, /Set up this device.*To copy STRIPE you need a passkey.*Everyone in ccmux gets a notice/);
  assert.equal(k.ask.querySelector(".pk-label").value, "iPhone");
  type(k.ask, ".pk-label", "My phone");
  await k.go();
  assert.equal(k.at.devices[0].label, "My phone");
  assert.match(k.ask.textContent, /One touch more: use your passkey to copy STRIPE/);
  await k.go();
  assert.deepEqual([k.at.device.map((d) => d[0]), k.at.clipboard], [["create", "get"], [SECRET]]);
});

test("where Copy and Show cannot work there are no such buttons, and one line says why", async () => {
  const cases = [
    [{ at: { refused: { fail: 403, code: "this-machine", error: "no" } } }, /open ccmux on another device/],
    [{ at: { refused: { fail: 503, code: "no-address", error: "no" } } }, /need an https address/],
    [{ here: "https://ccmux.dev.example.invalid" }, /work only at https:\/\/d\.example\.invalid$/],
  ];
  for (const [opts, says] of cases) {
    const k = await keyPage(opts);
    assert.match(k.sheet.querySelector(".pk-off").textContent, says);
    assert.ok(k.names().includes("Edit"));
    assert.ok(!k.names().includes("Copy") && !k.names().includes("Show"));
  }
});

test("Settings lists the person's devices; removing one wants a second press and a touch, and so does adding one", async () => {
  const k = await keyPage({ settings: true, at: { devices: [{ id: "d1", label: "Mac", createdAt: 1 }, { id: "d2", label: "Old phone", createdAt: 1 }] } });
  const listed = () => k.sheet.querySelectorAll(".pk-name").map((n) => n.textContent);
  assert.deepEqual(listed(), ["Mac", "Old phone"]);
  const remove = (n) => k.sheet.querySelector(".pk-block").querySelectorAll("button")[n].click();
  remove(1);
  assert.ok(!k.asks());
  remove(1);
  await k.p.settle();
  assert.match(k.ask.textContent, /to remove Old phone/);
  await k.go();
  assert.deepEqual(listed(), ["Mac"]);
  k.at.open = false; // the daemon restarted: the page finds out, and asks again
  await k.tap(k.sheet, "+ Add a device");
  assert.match(k.ask.textContent, /Is it you\?/);
  await k.go();
  assert.match(k.ask.textContent, /Set up this device/);
  await k.go();
  assert.deepEqual(listed(), ["Mac", "iPhone"]);
  assert.ok(!k.asks());
});

test("the end of the five minutes drops the value and keeps what is being typed", async () => {
  const k = await keyPage({ at: { open: true } });
  await k.tap(k.sheet, "Show");
  press(k.sheet, "+ Add key");
  type(k.sheet, ".key-name", "HALF");
  k.sheet.querySelector(".key-name").focus();
  k.sheet.querySelector(".key-name").setSelectionRange(2, 2);
  k.at.later = 301000;
  k.p.book.timers.filter((t) => t.ms === 1000).pop().fn();
  assert.ok(!k.sheet.textContent.includes(SECRET));
  assert.equal(k.sheet.querySelector(".pk-chip"), null);
  const now = k.p.doc.activeElement;
  assert.deepEqual([now.className.includes("key-name"), now.value, now.selectionStart], [true, "HALF", 2]);
});

// --- a repo's Hostnames ---

test("Hostnames opens from a repo's menu with what listens, maps a port, saves the names and reads the lists again", async () => {
  const saved = [];
  const ws = { ...repo, hostnames: [{ name: "app", port: 3000, url: "https://app.example.invalid", listening: true }] };
  const p = await boot({ workspaces: [ws], routes: [
    [/^GET \/v1\/workspaces\/ws1\/port-suggestions$/, () => ({ listening: [{ port: 3000, process: "node" }, { port: 5173, process: "vite" }] })],
    [/^PUT \/v1\/workspaces\/ws1\/hostnames$/, (body) => { saved.push(body); return {}; }],
  ] });
  const box = menuOf(p, "app");
  assert.deepEqual(box.querySelectorAll(".ctx-item").map((b) => b.textContent).slice(0, 6), ["Skills and plugins…", "Nightly memory: …", "Sandbox: …", "Keys…", "Hostnames…", "● app : 3000"], "a saved name opens from the menu");
  itemNamed(box, "● app : 3000").click();
  assert.deepEqual(p.book.opened.at(-1), ["https://app.example.invalid", "_blank"]);
  menuOf(p, "app");
  itemNamed(box, "Hostnames…").click();
  await p.settle();
  const sheet = p.$("hosts-sheet");
  assert.ok(!p.$("hosts-overlay").classList.contains("hidden"));
  assert.equal(sheet.querySelector(".sheet-title").textContent, "app · hostnames");
  const live = () => sheet.querySelectorAll(".hn-live-row").map((li) => li.children.map((c) => c.textContent));
  assert.deepEqual(live(), [["3000", "node", "mapped"], ["5173", "vite", "map"]]);
  sheet.querySelectorAll(".hn-live-row")[1].querySelector(".hn-link").click();
  assert.deepEqual(sheet.querySelectorAll(".hn-row").map((r) => [r.querySelector(".hn-name").value, r.querySelector(".hn-port").value]), [["app", "3000"], ["app-2", "5173"]]);
  const reads = p.book.calls.filter((c) => c.url === "/v1/workspaces").length;
  sheet.querySelector(".hn-actions .primary").click();
  await p.settle();
  assert.deepEqual(saved, [{ hostnames: [{ name: "app", port: 3000 }, { name: "app-2", port: 5173 }] }], "no devCommand: a save here keeps the saved one");
  assert.ok(p.$("hosts-overlay").classList.contains("hidden"));
  assert.ok(p.book.calls.filter((c) => c.url === "/v1/workspaces").length > reads, "the lists are read again");
});

test("Hostnames says why a save was refused and stays open", async () => {
  const p = await boot({ routes: [
    [/^GET \/v1\/workspaces\/ws1\/port-suggestions$/, () => ({ fail: 500, error: "down" })],
    [/^PUT \/v1\/workspaces\/ws1\/hostnames$/, () => ({ fail: 409, error: "app is held by blog" })],
  ] });
  itemNamed(menuOf(p, "app"), "Hostnames…").click();
  await p.settle();
  const sheet = p.$("hosts-sheet");
  assert.match(sheet.querySelector(".hn-note").textContent, /Could not read/, "a failed read is not 'nothing listens'");
  const save = () => sheet.querySelector(".hn-actions .primary").click();
  const row = sheet.querySelector(".hn-row");
  row.querySelector(".hn-name").value = "app";
  row.querySelector(".hn-name").oninput();
  row.querySelector(".hn-port").value = "70000";
  row.querySelector(".hn-port").oninput();
  save();
  assert.match(sheet.querySelector(".hn-error").textContent, /1 to 65535/);
  row.querySelector(".hn-port").value = "80";
  row.querySelector(".hn-port").oninput();
  save();
  await p.settle();
  assert.equal(sheet.querySelector(".hn-error").textContent, "Saving failed: app is held by blog");
  assert.ok(!p.$("hosts-overlay").classList.contains("hidden"));
});

test("Make public asks first, then shows the share with Copy link and Stop, and leaves what is typed alone", async () => {
  const ws = { ...repo, hostnames: [{ name: "app", port: 3000, url: "https://app.example.invalid", listening: true }] };
  let shares = [];
  const share = { id: 4, workspaceId: "ws1", name: "app", port: 3000, state: "waiting for DNS", expiresAt: Date.now() + 86400000 };
  const p = await boot({ workspaces: [ws], routes: [
    [/^GET \/v1\/public-shares$/, () => ({ shares, origin: "" })],
    [/^GET \/v1\/public-shares\/4\/link$/, () => ({ link: "https://p-x.example.invalid/?ccmux_key=k" })],
    [/^POST \/v1\/workspaces\/ws1\/hostnames\/app\/public$/, () => { shares = [share]; return share; }],
    [/^DELETE \/v1\/public-shares\/4$/, () => { shares = []; return { ok: true }; }],
  ] });
  itemNamed(menuOf(p, "app"), "Hostnames…").click();
  await p.settle();
  const sheet = p.$("hosts-sheet");
  const press = async (label) => { sheet.querySelectorAll(".hn-share .hn-link").find((b) => b.textContent === label).click(); await p.settle(); };
  const posted = () => p.posts().filter((c) => c.url.endsWith("/public")).length;
  await press("Make public");
  assert.equal(posted(), 0, "the first press only asks");
  assert.equal(sheet.querySelector(".hn-pub-ask").textContent, "Anyone with the link can use this app for 24 hours.");
  const typed = sheet.querySelector(".hn-name");
  await press("Make public");
  assert.equal(posted(), 1);
  assert.match(sheet.querySelector(".hn-pub-state").textContent, /Waiting for DNS/);
  assert.equal(sheet.querySelector(".hn-name"), typed, "the row being typed in was not drawn again");
  assert.ok(itemNamed(menuOf(p, "app"), "● app : 3000 · public"), "the menu marks it");
  await press("Copy link");
  assert.equal(sheet.querySelector(".hn-pub-link").textContent, "https://p-x.example.invalid/?ccmux_key=k", "a browser that cannot copy shows the link");
  await press("Stop");
  assert.equal(sheet.querySelector(".hn-pub-state"), null);
  typed.value = "other";
  typed.oninput();
  assert.equal(sheet.querySelectorAll(".hn-share .hn-link").length, 0, "a name that is not saved cannot be public");
});

test("public links that cannot be read are never shown as not public", async () => {
  const ws = { ...repo, hostnames: [{ name: "app", port: 3000, url: "https://app.example.invalid" }] };
  const share = { id: 4, workspaceId: "ws1", name: "app", port: 3000, state: "live", expiresAt: Date.now() + 86400000 };
  let answer = { fail: 500, error: "disk" };
  const p = await boot({ workspaces: [ws], routes: [[/^GET \/v1\/public-shares$/, () => answer]] });
  itemNamed(menuOf(p, "app"), "Hostnames…").click();
  await p.settle();
  const sheet = p.$("hosts-sheet");
  const links = () => sheet.querySelectorAll(".hn-share .hn-link").map((b) => b.textContent);
  const again = async () => { p.book.timers.filter((t) => t.ms === 2000).pop().fn(); await p.settle(); };
  assert.deepEqual(links(), [], "no offer on a guess");
  assert.equal(sheet.querySelector(".hn-pub-bad").textContent, "Could not read the public links: disk");
  answer = { shares: [share], origins: [] };
  await again();
  assert.deepEqual(links(), ["Copy link", "Stop"]);
  assert.equal(sheet.querySelector(".hn-pub-bad"), null, "a read that works takes the complaint down");
  answer = { fail: 500, error: "disk" };
  await again();
  assert.deepEqual(links(), ["Copy link", "Stop"], "a later failure keeps what was read");
  assert.match(sheet.querySelector(".hn-pub-bad").textContent, /disk/);
  answer = { shares: [], origins: [] };
  await again();
  assert.deepEqual(links(), ["Make public"], "an empty list that was read is an offer");
});

test("Make public leads to the main address from any other", async () => {
  const ws = { ...repo, hostnames: [{ name: "app", port: 3000 }] };
  const p = await boot({ workspaces: [ws], routes: [[/^GET \/v1\/public-shares$/, () => ({ shares: [], origins: ["https://main.example.invalid"] })]] });
  itemNamed(menuOf(p, "app"), "Hostnames…").click();
  await p.settle();
  const a = p.$("hosts-sheet").querySelector(".hn-share .hn-link");
  assert.deepEqual([a.tagName, a.href], ["A", "https://main.example.invalid/"]);
});

// --- Edit: going back to a sent message ---

test("Edit on a sent message goes back to it, after a yes, and puts its words back in the box", async () => {
  const asked = [];
  const p = await boot({ sessions: [lead], search: "?s=lead1", confirm: (q) => { asked.push(q); return true; }, routes: [
    [/^POST \/v1\/sessions\/lead1\/rewind$/, (body) => (body.dry ? { dropped: 1, files: { canRewind: true, files: ["/p/app/a.txt"] } } : { dropped: 1, files: { canRewind: true }, conversation: "f1" })],
  ] });
  await p.frame(snapshot());
  const edit = p.$("blocks").querySelector(".b-user .b-edit");
  assert.ok(edit, "a sent message has Edit");
  edit.click();
  await p.settle();
  assert.deepEqual(p.book.calls.filter((c) => c.url.endsWith("/rewind")).map((c) => c.body), [{ to: "u1", dry: true }, { to: "u1" }]);
  assert.match(asked[0], /put back \(1\): a\.txt/);
  assert.equal(p.$("input").value, "hello there");
  assert.match(p.$("notice-bar").textContent, /Went back/);
});

test("Antigravity sessions show Edit on sent messages like Claude, and omit dollar cost when unreported", async () => {
  const claude = await boot({ sessions: [lead], search: "?s=lead1" });
  await claude.frame(snapshot());
  assert.ok(claude.$("blocks").querySelector(".b-user .b-edit"), "a Claude session shows Edit");

  const agyBySdk = await boot({ sessions: [{ ...lead, sdk: "antigravity" }], search: "?s=lead1" });
  await agyBySdk.frame(snapshot({ result: { durationMs: 2400, costUSD: null } }));
  assert.ok(agyBySdk.$("blocks").querySelector(".b-user .b-edit"), "an Antigravity session (sdk) shows Edit");
  assert.match(agyBySdk.$("tab-steps").textContent, /Last turn 2\.4 s/);
  assert.doesNotMatch(agyBySdk.$("tab-steps").textContent, /\$/);

  const agyByRuntime = await boot({ sessions: [lead], search: "?s=lead1" });
  await agyByRuntime.frame(snapshot({ info: { runtime: "antigravity" } }));
  assert.ok(agyByRuntime.$("blocks").querySelector(".b-user .b-edit"), "an Antigravity session (info.runtime) shows Edit");
});

// --- the predicted next prompt ---

test("Claude's predicted next message shows in the empty box, Tab or the button fills it in, and typing hides it", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  await p.frame(snapshot({ suggestion: "run the tests" }));
  const input = p.$("input");
  assert.equal(input.placeholder, "run the tests");
  assert.ok(!p.$("suggest").classList.contains("hidden"));
  let prevented = false;
  input.onkeydown({ key: "Tab", preventDefault: () => { prevented = true; } });
  assert.equal(input.value, "run the tests", "Tab takes it");
  assert.equal(prevented, true, "and does not move the focus");
  assert.equal(input.placeholder, "", "typed now, so no grey text");
  assert.ok(p.$("suggest").classList.contains("hidden"));
  input.value = "";
  input.oninput();
  p.$("suggest").click();
  assert.equal(input.value, "run the tests", "the button does the same, for a phone");
  input.value = "";
  input.oninput();
  prevented = false;
  await p.frame({ t: "event", seq: 6, data: { type: "session.suggestion", properties: { suggestion: "" } } });
  input.onkeydown({ key: "Tab", preventDefault: () => { prevented = true; } });
  assert.equal(prevented, false, "with nothing offered, Tab moves the focus as always");
  assert.equal(input.placeholder, "");
});

// --- what a running session does besides talking ---

test("a running session's mode switches from the header, its background tasks stop from the bar, and a near limit warns", async () => {
  const asked = [];
  const p = await boot({ sessions: [{ ...lead, state: "running" }], search: "?s=lead1", routes: [
    [/^POST \/v1\/sessions\/lead1\/(mode|tasks\/b1\/stop)$/, (body) => { asked.push(body || "stop"); return {}; }],
  ] });
  await p.frame(snapshot({ info: { permissionMode: "default", tasks: [{ id: "b1", type: "local_bash", description: "npm run dev" }],
    limit: { status: "allowed_warning", type: "five_hour", utilization: 0.9 } } }));
  assert.ok(!p.$("mode-box").classList.contains("hidden"));
  assert.equal(p.$("mode").value, "default");
  p.$("mode").value = "plan";
  p.$("mode").onchange({ target: p.$("mode") });
  await p.settle();
  assert.deepEqual(asked, [{ mode: "plan" }]);
  const one = p.$("bgtasks-bar").querySelector(".bg-head");
  assert.deepEqual([one.querySelector(".bg-kind").textContent, one.querySelector(".bg-name").textContent], ["Shell", "npm run dev"], "one task: its kind and words on the one line, with its Stop");
  p.$("bgtasks-bar").querySelector(".bg-stop").click();
  await p.settle();
  assert.deepEqual(asked, [{ mode: "plan" }, "stop"]);
  assert.match(p.$("limit-bar").textContent, /near your 5-hour usage limit \(90% used\)/);
  await p.frame({ t: "event", seq: 6, data: { type: "session.info", properties: { info: { permissionMode: "plan", tasks: [], limit: null } } } });
  assert.equal(p.$("mode").value, "plan");
  assert.ok(p.$("bgtasks-bar").classList.contains("hidden"), "no tasks, no bar");
  assert.ok(p.$("limit-bar").classList.contains("hidden"));
});

test("several background tasks fold into one line that opens to a row each, every row with its Stop", async () => {
  const p = await boot({ sessions: [{ ...lead, state: "running" }], search: "?s=lead1" });
  const agent = (id, description) => ({ id, type: "local_agent", agent: "qa:" + id, description, since: Date.now() - 12 * 60000 });
  await p.frame(snapshot({ info: { tasks: [agent("a1", "Code review"), agent("a2", "Silent-failure review"), agent("a3", "Test coverage")] } }));
  const bar = p.$("bgtasks-bar");
  assert.equal(bar.querySelector(".bg-head").textContent, "3 running · Code review, Silent-failure review, +1⌃", "folded: one line");
  assert.equal(bar.querySelectorAll(".bg-row").length, 0);
  bar.querySelector(".bg-head").click();
  const rows = p.$("bgtasks-bar").querySelectorAll(".bg-row");
  assert.deepEqual(rows.map((r) => [r.querySelector(".bg-name").textContent, r.querySelector(".bg-time").textContent]), [
    ["Code review · qa:a1", "12m"], ["Silent-failure review · qa:a2", "12m"], ["Test coverage · qa:a3", "12m"],
  ]);
  rows[1].querySelector(".bg-stop").click();
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.url), ["/v1/sessions/lead1/tasks/a2/stop"], "Stop on a row stops that task");
  p.$("bgtasks-bar").querySelector(".bg-head").click();
  assert.equal(p.$("bgtasks-bar").querySelectorAll(".bg-row").length, 0, "and the line folds again");
  assert.equal(p.doc.activeElement, p.$("bgtasks-bar").querySelector(".bg-head"), "the keyboard stays on the line it pressed");
  p.$("bgtasks-bar").querySelector(".bg-head").click();
  const stop = p.$("bgtasks-bar").querySelectorAll(".bg-row")[0].querySelector(".bg-stop");
  const time = p.$("bgtasks-bar").querySelectorAll(".bg-row")[0].querySelector(".bg-time");
  time.textContent = "stale";
  p.book.intervals.find((i) => i.ms === 30000).fn(); // the page's minute hand
  assert.equal(time.textContent, "12m", "the minutes move on");
  assert.equal(p.$("bgtasks-bar").querySelectorAll(".bg-row")[0].querySelector(".bg-stop"), stop, "and nothing is rebuilt: focus and a Stop on its way stay put");
});

test("a task marked stoppable: false omits the Stop button", async () => {
  const p = await boot({ sessions: [{ ...lead, state: "running", sdk: "antigravity" }], search: "?s=lead1" });
  const a1 = { id: "agy-c1", type: "local_agent", agent: "research", description: "Codebase Researcher", since: Date.now() - 60000, stoppable: false };
  const a2 = { id: "agy-c2", type: "local_bash", description: "go test ./...", since: Date.now() - 60000, stoppable: false };
  await p.frame(snapshot({ info: { runtime: "antigravity", tasks: [a1] } }));
  assert.equal(p.$("bgtasks-bar").querySelector(".bg-head .bg-name").textContent, "Codebase Researcher · research");
  assert.equal(p.$("bgtasks-bar").querySelector(".bg-stop"), null, "single unskippable task has no Stop button");
  await p.frame({ t: "event", seq: 6, data: { type: "session.info", properties: { info: { runtime: "antigravity", tasks: [a1, a2] } } } });
  p.$("bgtasks-bar").querySelector(".bg-head").click();
  const rows = p.$("bgtasks-bar").querySelectorAll(".bg-row");
  assert.equal(rows.length, 2);
  assert.equal(p.$("bgtasks-bar").querySelector(".bg-stop"), null, "expanded unskippable tasks have no Stop button either");
});

test("a running session's effort is picked from the header, from the levels its model takes, and says when a restart is needed", async () => {
  let applies = "now";
  const p = await boot({ sessions: [{ ...lead, state: "running", effort: "high" }], search: "?s=lead1", routes: [
    [/^POST \/v1\/sessions\/lead1\/effort$/, (body) => ({ effort: body.effort, applies })],
  ] });
  await p.frame(snapshot({ info: { model: "claude-opus-5-5", settingsEffort: "medium", models: [{ value: "default", name: "Opus", model: "claude-opus-5-5", efforts: ["low", "medium", "high", "max"] }] } }));
  assert.ok(!p.$("effort-box").classList.contains("hidden"));
  assert.equal(p.$("effort").value, "high");
  assert.equal(p.$("effort-shown").textContent, "High");
  assert.deepEqual(p.$("effort").children.map((o) => o.value), ["", "low", "medium", "high", "max"], "only the levels its model takes");
  p.$("effort").value = "max";
  p.$("effort").onchange({ target: p.$("effort") });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [["/v1/sessions/lead1/effort", { effort: "max" }]]);
  assert.equal(p.$("effort").value, "max");
  assert.ok(p.$("notice-bar").classList.contains("hidden"), "taken at once: nothing to say");
  applies = "on the next restart";
  p.$("effort").value = "";
  p.$("effort").onchange({ target: p.$("effort") });
  await p.settle();
  assert.equal(p.$("effort-shown").textContent, "Medium");
  assert.match(p.$("notice-bar").textContent, /Effort Default \(Medium\) is saved and applies when the session restarts/);
});

// The header's places are kept from the first moment, so a picker that
// fills in when its session runs never moves the ones beside it.
test("an asleep session keeps the Effort and Mode places, waiting and not pickable", async () => {
  const p = await boot({ sessions: [{ ...lead, state: "asleep" }], search: "?s=lead1" });
  for (const id of ["effort", "mode"]) {
    assert.ok(!p.$(id + "-box").classList.contains("hidden"), id + " keeps its place");
    assert.equal(p.$(id).disabled, true, id + " cannot be picked yet");
    assert.equal(p.$(id + "-shown").textContent, "\u2026");
  }
  assert.ok(!p.$("gauge").classList.contains("hidden") && p.$("gauge").classList.contains("blank"), "the gauge's place too");
});

test("a running session's Mode and Effort unlock once it says them, without the waiting option", async () => {
  const p = await boot({ sessions: [{ ...lead, state: "running" }], search: "?s=lead1" });
  assert.equal(p.$("mode").disabled, true, "before its snapshot it has said nothing");
  await p.frame(snapshot({ info: { permissionMode: "auto", model: "claude-opus-5-5", settingsEffort: "medium", models: [] } }));
  for (const id of ["mode", "effort"]) {
    assert.equal(p.$(id).disabled, false, id + " can be picked");
    assert.ok(!p.$(id).children.some((o) => o.textContent === "\u2026"), id + " lost its waiting option");
  }
  assert.equal(p.$("mode-shown").textContent, "Auto");
  assert.equal(p.$("effort-shown").textContent, "Medium");
});

test("a new thread's header already holds every place the session will fill", async () => {
  const p = await boot({ sessions: [lead], search: "?ws=ws1&new=thread" });
  for (const id of ["model-box", "advisor-box", "effort-box", "mode-box", "gauge", "more"]) assert.ok(!p.$(id).classList.contains("hidden"), id + " keeps its place");
  assert.ok(p.$("more").classList.contains("blank"), "the menu has nothing for a thread not started: a blank place");
  assert.equal(p.$("mode").disabled, true);
});

test("a done session gives up the places: nothing to pick", async () => {
  const p = await boot({ sessions: [{ ...lead, state: "done" }], search: "?s=lead1" });
  for (const id of ["effort-box", "mode-box", "gauge", "more"]) assert.ok(p.$(id).classList.contains("hidden"), id);
});

test("an agent's effort is its base's: no Effort picker", async () => {
  const p = await boot({ sessions: [{ ...lead, kind: "agent", state: "running" }], search: "?s=lead1" });
  await p.frame(snapshot());
  assert.ok(p.$("effort-box").classList.contains("hidden"));
});

test("the tray is not rebuilt while its tasks are the same: a Stop on its way stays disabled through the lists' reload", async () => {
  let release;
  const p = await boot({ sessions: [{ ...lead, state: "running" }], search: "?s=lead1", routes: [
    [/^POST \/v1\/sessions\/lead1\/tasks\/b1\/stop$/, () => new Promise((r) => { release = () => r({}); })],
  ] });
  const task = { id: "b1", type: "local_bash", description: "npm run dev", since: Date.now() - 3 * 60000 };
  await p.frame(snapshot({ info: { tasks: [task] } }));
  const stop = p.$("bgtasks-bar").querySelector(".bg-stop");
  stop.click();
  await p.settle();
  assert.equal(stop.disabled, true, "the Stop is on its way");
  p.book.intervals.find((i) => i.ms === 20000).fn(); // the lists' reload
  await p.settle();
  await p.frame({ t: "event", seq: 6, data: { type: "session.info", properties: { info: { tasks: [{ ...task }] } } } });
  assert.equal(p.$("bgtasks-bar").querySelector(".bg-stop"), stop, "the same tasks: nothing is rebuilt");
  assert.equal(stop.disabled, true, "so a second Stop cannot be sent");
  release();
  await p.settle();
  assert.equal(stop.disabled, false);
  await p.frame({ t: "event", seq: 7, data: { type: "session.info", properties: { info: { tasks: [task, { id: "b2", type: "monitor", description: "tail log" }] } } } });
  assert.equal(p.$("bgtasks-bar").querySelector(".bg-head .bg-what").textContent, "npm run dev, tail log", "another task: the tray is drawn anew");
  await p.frame({ t: "event", seq: 8, data: { type: "session.info", properties: { info: { tasks: [] } } } });
  assert.ok(p.$("bgtasks-bar").classList.contains("hidden"), "no tasks, no bar");
});

test("typing @ lists the session's matching files, and a pick puts the path in the box", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [
    [/^GET \/v1\/sessions\/lead1\/files\?q=he$/, () => ({ files: ["src/head.go", "README.md"] })],
  ] });
  await p.frame(snapshot());
  const input = p.$("input");
  input.value = "look at @he";
  input.selectionStart = input.value.length;
  input.oninput();
  p.book.timers.pop().fn(); // the pause after typing
  await p.settle();
  const rows = p.$("mentions").querySelectorAll(".cmd");
  assert.deepEqual(rows.map((r) => r.textContent), ["@src/head.go", "@README.md"]);
  let prevented = false;
  input.onkeydown({ key: "Enter", preventDefault: () => { prevented = true; } });
  assert.equal(prevented, true, "Enter picks; it does not send");
  assert.equal(input.value, "look at @src/head.go ");
  assert.ok(p.$("mentions").classList.contains("hidden"));
  assert.equal(p.book.calls.filter((c) => c.url.endsWith("/prompt")).length, 0);
});

test("an @ list that cannot be read says why on the page", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [
    [/^GET \/v1\/sessions\/lead1\/files/, () => ({ fail: 502, error: "the files could not be listed: git ls-files: exit status 128: fatal: detected dubious ownership" })],
  ] });
  await p.frame(snapshot());
  const input = p.$("input");
  input.value = "@he";
  input.selectionStart = 3;
  input.oninput();
  p.book.timers.pop().fn();
  await p.settle();
  assert.match(p.$("error-bar").textContent, /Files to mention could not be listed: .*dubious ownership/);
  assert.ok(p.$("mentions").classList.contains("hidden"));
});

test("a message on a cold cache asks first: Start clean sends its key, Cancel sends nothing", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [[/^POST \/v1\/sessions\/lead1\/prompt/, () => ({ id: "p1" })]] });
  const result = { endedAt: Date.now() - 2 * 3600000, cacheTtlMs: 3600000, context: { used: 84000, max: 200000, percent: 42 } };
  await p.frame(snapshot({ result }));
  const box = p.$("clean-ask");
  let pick = "", asked = 0;
  box.showModal = () => { asked++; box.returnValue = pick; box.onclose(); };
  pick = "";
  p.$("input").value = "not yet";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.equal(asked, 1);
  assert.match(p.$("clean-text").textContent, /re-reads 84k tokens \(42% of the context window\)/);
  assert.deepEqual(p.posts(), [], "Cancel sends nothing");
  assert.equal(p.$("input").value, "not yet", "and keeps the words");
  pick = "clean";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.equal(p.posts().length, 1);
  assert.match(p.posts()[0].body.clean, /^c[0-9a-z]+$/, "the message carries its clean-start key");
  assert.equal(p.posts()[0].body.text, "not yet");
  pick = "continue";
  p.$("input").value = "go on";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.equal(p.posts()[1].body.clean, undefined, "Continue sends it plainly");
});

test("the conversations a clean start left show above the one it runs now, read only, each ending in a divider", async () => {
  const todayStart = new Date();
  todayStart.setHours(0, 0, 0, 0);
  const at = Math.max(todayStart.getTime() + 1000, Date.now() - 60000);
  const moved = { ...lead, conversation: "c2", leftConversations: [{ id: "c1", at }] };
  const old = snapshot({ messages: [{ info: { id: "o1", role: "user" }, parts: [{ id: "o1.0", messageID: "o1", type: "text", text: "earlier words" }] }] });
  const p = await boot({ sessions: [moved], search: "?s=lead1", routes: [[/^GET \/v1\/sessions\/lead1\/conversations\/c1$/, () => ({ ...old, state: "past" })]] });
  await p.frame(snapshot());
  await p.settle();
  const blocks = p.$("blocks");
  assert.deepEqual(blocks.children.map((b) => b.className), ["b-user", "b-divider", "b-user"]);
  assert.deepEqual(blocks.querySelectorAll(".bubble").map((b) => b.textContent), ["earlier words", "hello there"]);
  assert.match(blocks.querySelector(".b-divider").textContent, /^New clean conversation, started \d\d:\d\d\./);
  assert.equal(blocks.children[0].querySelector(".b-edit"), null, "an earlier conversation's message has no Edit");
  assert.notEqual(blocks.children[2].querySelector(".b-edit"), null, "the current one's does");
});

// --- a main session's side helpers ---

test("a main session's Helpers tab says its helpers end by themselves, and standing one down warns that its scratch copy goes", async () => {
  const asked = [];
  const sideHelper = { id: "sh1", workspaceId: "ws2", kind: "", title: "Helping app", cwd: "/wt/backend/thread-9", model: "", state: "running", attention: "done", paneId: "pane-sh1", createdAt: 4,
    threadId: 9, role: "helper", repo: "/p/backend", worktree: "/wt/backend/thread-9", branch: "thread/9-x", name: "backend-for-app" };
  const side = { id: 9, kind: "side", leadSession: "lead1", state: "open" };
  const p = await boot({ workspaces: [repo, backendRepo], sessions: [{ ...lead }, sideHelper], search: "?s=lead1", confirm: (q) => { asked.push(q); return true; }, routes: [
    [/^GET \/v1\/threads$/, () => ({ threads: [side] })],
    [/^GET \/v1\/threads\/9$/, () => ({ thread: side, members: [{ session: sideHelper, repo: "backend", status: "No changes yet" }] })],
    [/^POST \/v1\/threads\/9\/stand-down$/, () => ({ message: "Stood down backend-for-app." })],
  ] });
  await p.settle();
  const tab = p.$("tab-team");
  assert.match(tab.querySelector(".quiet").textContent, /ends by itself an hour after its last answer/);
  const members = tab.querySelectorAll(".member");
  assert.equal(members.length, 2, "the main session and its helper");
  members[1].querySelector(".small").click();
  await p.settle();
  assert.deepEqual(asked, ["Stand the backend helper down? Its scratch copy is deleted; nothing in it is kept."]);
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [["/v1/threads/9/stand-down", { repo: "backend" }]]);
});

test("a thread's Helpers tab keeps the lead's wording, and standing a helper down says its uncommitted work stays", async () => {
  const asked = [];
  const p = await team({ confirm: (q) => { asked.push(q); return true; }, routes: [[/^POST \/v1\/threads\/3\/stand-down$/, () => ({ message: "ok" })]] });
  assert.equal(p.$("tab-team").querySelector(".quiet").textContent, "Helpers this thread stood up. The lead stands them down when it is done.");
  p.$("tab-team").querySelectorAll(".member")[1].querySelector(".small").click();
  await p.settle();
  assert.deepEqual(asked, ["Stand the backend helper down? Work it has not committed stays in its worktree."]);
});

// --- Start over ---

test("Start over asks the daemon for a new conversation, and a typed /clear does the same instead of going to Claude Code", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [[/^POST \/v1\/sessions\/lead1\/start-over$/, () => ({ startedOver: "lead1" })]] });
  await p.frame(snapshot());
  assert.equal(p.$("start-over").classList.contains("hidden"), false, "a running session can start over");
  p.$("start-over").click();
  await p.settle();
  p.$("input").value = "  /clear ";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.url), ["/v1/sessions/lead1/start-over", "/v1/sessions/lead1/start-over"], "no prompt is sent");
  assert.equal(p.$("input").value, "", "the composer is emptied");
  assert.equal(p.$("notice-bar").textContent, "Started a new conversation. The last one is kept above.");
  await p.frame({ t: "snapshot", boot: "b2", seq: 0, data: { messages: [], info: {} } }); // the runner comes back on the new conversation
  assert.equal(p.$("restarted-bar").classList.contains("hidden"), true, "no restart bar: it did not pick up where it was");
  p.$("input").value = "/clear the redis cache, please";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.url).slice(2), ["/v1/sessions/lead1/prompt"], "words after /clear are a message");
});

test("a typed \"! command\" runs in the session's shell, never as a prompt, and its output is drawn from the stream", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [[/^POST \/v1\/sessions\/lead1\/shell$/, (body) => (body && body.command === "busy" ? { fail: 409, error: "a shell command is still running in this session" } : { stdout: "hi\n", stderr: "", code: 0 })]] });
  await p.frame(snapshot());
  p.$("input").value = "! echo hi";
  p.$("input").oninput();
  assert.equal(p.$("input").classList.contains("shell-mode"), true, "the composer says it holds a command");
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts().map((c) => [c.url, c.body]), [["/v1/sessions/lead1/shell", { command: "echo hi" }]], "no prompt is sent");
  assert.equal(p.$("input").value, "", "the composer is emptied");
  assert.equal(p.$("input").classList.contains("shell-mode"), false);
  p.$("input").value = "!";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.equal(p.posts().length, 1, "a lone ! does nothing");
  p.$("input").value = "! busy";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.equal(p.$("input").value, "! busy", "a command that did not run goes back in the box");
  assert.match(p.$("error-bar").textContent, /did not run/);
  p.$("input").value = "";
  await p.frame({ t: "event", seq: 6, data: { type: "message.updated", properties: { info: { id: "sh_1", role: "note" } } } });
  await p.frame({ t: "event", seq: 7, data: { type: "message.part.updated", properties: { part: { id: "sh_1.0", messageID: "sh_1", type: "shell", command: "echo hi", stdout: "hi\n", stderr: "", code: 0 } } } });
  const block = p.$("blocks").querySelector(".b-shell");
  assert.ok(block, "the shell entry is drawn");
  assert.equal(block.querySelector(".sh-cmd").textContent, "! echo hi");
});

test("an agent's /clear is not sent: it is told how an agent starts fresh, and it has no Start over", async () => {
  const agentSess = { ...lead, id: "ag1", kind: "agent", paneId: "pane-ag1" };
  const p = await boot({ sessions: [agentSess], search: "?s=ag1" });
  await p.frame(snapshot());
  assert.equal(p.$("start-over").classList.contains("hidden"), true);
  p.$("input").value = "/clear";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.deepEqual(p.posts(), [], "nothing reaches the agent");
  assert.match(p.$("error-bar").textContent, /put to sleep/);
});

test("a session the daemon could not start shows red on its repo's row and its agent's row, and says so in the header", async () => {
  const agentWs = { id: "ws2", name: "x-publish", agent: "x-publish", status: "closed" };
  const p = await boot({ workspaces: [repo, agentWs], sessions: [
    { ...lead, state: "asleep", stuck: true, note: "put to sleep: it failed to start 5 times" },
    { ...lead, id: "ag1", workspaceId: "ws2", kind: "agent", state: "asleep", stuck: true, paneId: "pane2" },
  ], search: "?s=lead1" });
  const dots = p.$("tree").querySelectorAll(".dot");
  assert.ok(dots.length >= 2 && dots.every((d) => d.className.includes("stuck")), dots.map((d) => d.className).join(" | "));
  assert.equal(p.$("state").textContent, "Could not start");
});

test("More has Restart: it starts the session again on its conversation, asking first only while a turn runs", async () => {
  let asked = 0;
  const p = await boot({ sessions: [lead], search: "?s=lead1", confirm: () => { asked++; return false; }, routes: [[/^POST \/v1\/sessions\/lead1\/restart$/, () => ({})]] });
  await p.frame(snapshot());
  assert.equal(p.$("restart").classList.contains("hidden"), false, "a running session can restart");
  p.$("restart").click();
  await p.settle();
  assert.deepEqual(p.posts().map((c) => c.url), ["/v1/sessions/lead1/restart"]);
  assert.equal(asked, 0, "nothing running: no question");
  await p.frame(snapshot({ busy: true }));
  p.$("restart").click();
  await p.settle();
  assert.equal(asked, 1, "a turn running: it asks first");
  assert.equal(p.posts().length, 1, "and a no sends nothing");
});

test("an agent has no Restart in More: its editor restarts it", async () => {
  const p = await boot({ sessions: [{ ...lead, id: "ag1", kind: "agent", paneId: "pane-ag1" }], search: "?s=ag1" });
  await p.frame(snapshot());
  assert.equal(p.$("restart").classList.contains("hidden"), true);
});

// A repo's menu reads its nightly memory switch when it opens, shows last
// night's cost, and a click sends the other state; a switch that could
// not be read is shown, unknown, and cannot be picked.
test("a repo's menu switches its nightly memory and shows what last night cost", async () => {
  const sent = [];
  let fail = false, putFail = false;
  const night = { at: new Date().toISOString(), result: "applied", costUSD: 0.42, conversations: 3 };
  const p = await boot({ sessions: [lead], routes: [
    [/^GET \/v1\/workspaces\/ws1\/memory-tidy$/, () => (fail ? { fail: 500, error: "db gone" } : { on: true, running: true, last: night })],
    [/^PUT \/v1\/workspaces\/ws1\/memory-tidy$/, (body) => { sent.push(body); return putFail ? { fail: 500, error: "db gone" } : { on: false, running: true, last: night }; }],
  ] });
  const open = async () => { p.$("tree").querySelector(".row").oncontextmenu({ preventDefault() {}, clientX: 40, clientY: 80 }); await p.settle(); };
  const item = () => p.$("caps-menu").querySelectorAll(".ctx-item")[1];
  await open();
  assert.equal(item().textContent, "Nightly memory: on · last night $0.42");
  item().click();
  await p.settle();
  assert.deepEqual(sent, [{ on: false }]);
  assert.equal(p.$("caps-menu").classList.contains("hidden"), true);
  fail = true;
  await open();
  assert.equal(item().textContent, "Nightly memory: unknown");
  assert.equal(item().disabled, true);
  item().click();
  assert.equal(sent.length, 1, "an unknown switch sends nothing");
  fail = false;
  putFail = true;
  await open();
  item().click();
  await p.settle();
  assert.equal(p.$("error-bar").textContent, "Nightly memory for app was not switched: db gone");
});

// --- a long conversation comes cut, and the turns above are read as the reader scrolls up (threadolder.js) ---

const prompts = (n, from = 0) => Array.from({ length: n }, (_, i) => ({ info: { id: "u" + (from + i), role: "user" }, parts: [{ id: `u${from + i}.0`, messageID: "u" + (from + i), type: "text", text: "said " + (from + i) }] }));
const tail = (n, from, earlier) => snapshot({ messages: prompts(n, from), earlier });
const before = (n, from, earlier, over = {}) => ({ t: "before", boot: "b1", seq: 5, data: { messages: prompts(n, from), earlier }, ...over });
const beforeRoute = (answer) => [/^GET \/v1\/sessions\/lead1\/messages\/before\?/, answer];

// observing is a browser's IntersectionObserver as the page uses it: what
// is watched, and in() says the watched line came into view.
function observing() {
  const io = { watched: null, made: 0 };
  io.IntersectionObserver = function (fn, opts) {
    io.made++;
    io.opts = opts;
    this.observe = (el) => { io.watched = el; io.fn = fn; };
    this.unobserve = (el) => { if (io.watched === el) io.watched = null; };
  };
  io.in = () => io.fn([{ isIntersecting: true, target: io.watched }]);
  return io;
}

// tall makes every drawn block 10 high, so what is drawn above moves the end down.
function tall(p) {
  const box = p.$("stream"), blocks = p.$("blocks");
  Object.defineProperty(box, "scrollHeight", { get: () => blocks.children.length * 10 });
  Object.assign(box, { clientHeight: 400, scrollTop: 0 });
  return { box, blocks };
}

test("a long session opens with its tail, and the line at the top reads the turns above, where the reader stays", async () => {
  const io = observing();
  const p = await boot({ sessions: [lead], search: "?s=lead1", globals: io, routes: [beforeRoute(() => before(50, 500, 500))] });
  const { box, blocks } = tall(p);
  box.clientHeight = 100; // a short screen, so the reader can be well up from the end
  assert.match(p.stream().url, /&tail=50$/, "it asks for the tail");
  await p.frame(tail(50, 600, 600));
  assert.equal(blocks.children.length, 51, "the tail and the line above it");
  assert.equal(blocks.children[0].querySelector("span").textContent, "600 earlier messages not shown.");
  assert.equal(blocks.children[1].querySelector(".bubble").textContent, "said 600");
  assert.equal(box.scrollTop, 510, "it opens at its end");
  assert.equal(io.watched, blocks.children[0], "the line is watched");
  box.scrollTop = 100; // the reader went up, 410 from the end
  box.onscroll();
  const kept = blocks.children[5];
  io.in();
  await p.settle();
  const reads = p.book.calls.filter((c) => c.url.includes("/messages/before"));
  assert.deepEqual(reads.map((c) => c.url), ["/v1/sessions/lead1/messages/before?turn=u600&parts=50"]);
  assert.equal(blocks.children.length, 101);
  assert.equal(blocks.children[0].querySelector("span").textContent, "500 earlier messages not shown.");
  assert.equal(blocks.children[1].querySelector(".bubble").textContent, "said 500");
  assert.equal(blocks.children[55], kept, "what was drawn stays drawn: nothing is built again");
  assert.equal(box.scrollHeight - box.scrollTop, 410, "the reader is where they were");
  assert.equal(io.watched, blocks.children[0], "the new line is watched, so a page still short reads on");
  const at = box.scrollTop;
  await p.frame({ t: "event", seq: 6, data: { type: "message.updated", properties: { info: { id: "m1", role: "assistant" } } } });
  await p.frame({ t: "event", seq: 7, data: { type: "message.part.updated", properties: { part: { id: "m1.0", messageID: "m1", type: "text", text: "a new word" } } } });
  assert.equal(blocks.children[1].querySelector(".bubble").textContent, "said 500", "a turn streaming in leaves the top as it is");
  assert.equal(box.scrollTop, at, "and the reader where they are");
});

test("one read at a time, \"Loading earlier…\" while it runs, and a failed one offers Show earlier again", async () => {
  let answer = null, release;
  const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [beforeRoute(() => new Promise((r) => { release = () => r(answer); }))] });
  await p.frame(tail(3, 10, 10));
  const line = () => p.$("blocks").children[0];
  line().querySelector(".b-more-btn").click();
  await p.settle();
  assert.equal(line().querySelector("span").textContent, "Loading earlier…");
  assert.equal(line().querySelector(".b-more-btn"), null, "no button while it runs");
  answer = { fail: 500, error: "runner gone" };
  release();
  await p.settle();
  assert.equal(p.book.calls.filter((c) => c.url.includes("/messages/before")).length, 1);
  assert.equal(line().querySelector("span").textContent, "Earlier messages could not be read (runner gone).");
  answer = before(10, 0, 0);
  line().querySelector(".b-more-btn").click();
  await p.settle();
  release();
  await p.settle();
  assert.equal(p.$("blocks").children.length, 13, "all of it, and no line");
  assert.equal(p.$("blocks").children[0].querySelector(".bubble").textContent, "said 0");
});

test("a read from another runner process, or above a turn that is gone, is dropped for a fresh snapshot", async () => {
  for (const answer of [before(3, 7, 7, { boot: "b2" }), { fail: 409, error: "that turn is not in the conversation; read it again" }]) {
    const p = await boot({ sessions: [lead], search: "?s=lead1", routes: [beforeRoute(() => answer)] });
    await p.frame(tail(3, 10, 10));
    const dialled = p.book.sockets.length;
    p.$("blocks").children[0].querySelector(".b-more-btn").click();
    await p.settle();
    assert.equal(p.book.sockets.length, dialled + 1, "dialled again");
    assert.match(p.stream().url, /ws\?boot=&after=0&tail=50$/, "for a snapshot");
    assert.equal(p.$("blocks").children.length, 4, "nothing put in front");
  }
});

test("a read that lands after another session was picked is dropped", async () => {
  const other = { ...lead, id: "t2", kind: "coworker", title: "Other", createdAt: 2 };
  let release;
  const p = await boot({ sessions: [lead, other], search: "?s=lead1", routes: [beforeRoute(() => new Promise((r) => { release = () => r(before(3, 7, 7)); }))] });
  await p.frame(tail(3, 10, 10));
  p.$("blocks").children[0].querySelector(".b-more-btn").click();
  await p.settle();
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "t2").click();
  await p.settle();
  await p.frame(tail(2, 50, 5));
  release();
  await p.settle();
  assert.deepEqual(p.$("blocks").children.slice(1).map((b) => b.querySelector(".bubble").textContent), ["said 50", "said 51"]);
  assert.equal(p.$("blocks").children[0].querySelector("span").textContent, "5 earlier messages not shown.", "the new session's line, not held up by the old read");
});

test("a page that dials again on the same runner says which turn it holds first", async () => {
  const p = await boot({ sessions: [lead], search: "?s=lead1" });
  await p.frame(tail(3, 10, 10));
  p.stream().onclose();
  p.book.timers.pop().fn();
  assert.match(p.stream().url, /ws\?boot=b1&after=5&tail=50&from=u10$/);
});

test("a long conversation's left conversations are read and drawn only once it is read whole", async () => {
  const moved = { ...lead, conversation: "c2", leftConversations: [{ id: "c1", at: Date.now() - 60000 }] };
  const old = snapshot({ messages: prompts(1, 5000).map((t) => ({ ...t, parts: [{ ...t.parts[0], text: "earlier words" }] })) });
  const p = await boot({ sessions: [moved], search: "?s=lead1", routes: [[/^GET \/v1\/sessions\/lead1\/conversations\/c1$/, () => ({ ...old, state: "past" })], beforeRoute(() => before(300, 0, 0))] });
  await p.frame(tail(200, 300, 300));
  const read = () => p.book.calls.filter((c) => c.url.includes("/conversations/c1")).length;
  const blocks = p.$("blocks");
  assert.equal(read(), 0, "not read while the current one is cut");
  assert.equal(blocks.querySelector(".b-divider"), null);
  blocks.children[0].querySelector(".b-more-btn").click();
  await p.settle();
  await p.settle();
  assert.equal(read(), 1);
  assert.equal(blocks.querySelector(".b-more"), null, "read whole: no line");
  assert.deepEqual(blocks.children.slice(0, 3).map((b) => b.className), ["b-user", "b-divider", "b-user"]);
  assert.equal(blocks.children[0].querySelector(".bubble").textContent, "earlier words");
});

// --- keys that ask a person first ---

const D = "https://d.example.invalid";
const keyAsk = (over) => ({ id: 7, sessionId: "lead1", workspaceId: "ws1", project: "app", who: "app", keys: [{ name: "PROD", note: "Live payments", ask: true }], command: "./deploy <b>now</b>", createdAt: 1, endsAt: 3600001, ...over });
// askPage is the page over a daemon with these asks; state is what it answers.
async function askPage(asks, opts = {}) {
  const state = { asks, cannot: "", origin: D, sent: [], ...opts.state };
  const p = await boot({
    sessions: [{ ...lead, attention: "idle" }, { ...lead, attention: "idle", paneId: "pane2", id: "t2", kind: "coworker", title: "Other", createdAt: 2 }], search: opts.search || "?s=lead1",
    routes: [
      [/^GET \/v1\/key-asks$/, () => { if (state.down) throw new Error("gone"); return { asks: state.asks, cannot: state.cannot, origin: state.origin }; }],
      [/^POST \/v1\/key-asks\/7$/, (body) => { state.sent.push(body); if (state.refuse) return { fail: 409, error: state.refuse }; state.asks = state.asks.filter((a) => a.id !== 7); return { state: "allowed" }; }],
      ...keyRoutes([], []),
    ],
    globals: { location: { search: opts.search || "?s=lead1", protocol: "https:", host: "d", href: "", origin: opts.here || D } },
  });
  const changed = async () => { p.book.sockets.find((s) => s.url.includes("/v1/events")).onmessage({ data: JSON.stringify({ t: "key-asks-changed" }) }); await p.settle(); };
  const row = (name) => p.$("tree").querySelectorAll(".row").find((r) => r.textContent.includes(name));
  const tab = (id) => p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === id);
  return { p, state, changed, row, tab, box: p.$("key-asks"), card: () => p.$("key-asks").querySelector(".key-ask") };
}
const waits = (row) => row.classList.contains("att-waiting");

test("an ask for a key is a card in its own session's conversation, marks its row and tab, and is allowed once", async () => {
  const k = await askPage([]);
  assert.equal(k.card(), null);
  k.state.asks = [keyAsk()];
  await k.changed();
  const text = k.card().textContent;
  for (const want of ["app wants to use PROD", "Live payments", "./deploy <b>now</b>"]) assert.ok(text.includes(want), want);
  assert.ok(waits(k.row("app")) && waits(k.tab("lead1")) && !waits(k.tab("t2")));
  assert.equal(k.p.$("state").textContent, "Needs you");
  // The session's own signal does not take the mark away.
  k.p.book.sockets.find((s) => s.url.includes("/v1/events")).onmessage({ data: JSON.stringify({ t: "attention", pane: "pane1", state: "running" }) });
  await k.p.settle();
  assert.ok(waits(k.row("app")));
  // A digit answers the runner's cards, never this one.
  k.p.doc.handlers.keydown({ key: "1", target: k.p.doc.body, preventDefault() {} });
  await k.p.settle();
  assert.deepEqual(k.state.sent, []);
  k.tab("t2").click();
  await k.p.settle();
  assert.equal(k.card(), null, "not in another conversation");
  k.tab("lead1").click();
  await k.p.settle();
  press(k.box, "Allow once");
  await k.p.settle();
  assert.deepEqual(k.state.sent, [{ allow: true }]);
  assert.equal(k.card(), null);
  assert.ok(!waits(k.row("app")));
});

// --- saved site logins that wait for a person ---

const loginAsk = (over) => ({ id: 4, kind: "login", sessionId: "lead1", workspaceId: "ws1", project: "app", who: "app", name: "tree", site: "tree.example.com", address: "https://tree.example.com/home", why: "to read <b>the tree</b>", createdAt: 1, endsAt: 3600001, ...over });
// loginPage is the page over a daemon with these login cards; state is
// what it answers. says maps a word to the daemon's refusal of it.
async function loginPage(asks, opts = {}) {
  const state = { asks, cannot: "", origin: D, sent: [], says: {}, ...opts.state };
  const p = await boot({
    sessions: [{ ...lead, attention: "idle" }, { ...lead, attention: "idle", paneId: "pane2", id: "t2", kind: "coworker", title: "Other", createdAt: 2 }], search: "?s=lead1",
    routes: [
      [/^GET \/v1\/login-asks$/, () => { if (state.down) throw new Error("gone"); return { asks: state.asks, cannot: state.cannot, origin: state.origin }; }],
      [/^POST \/v1\/login-asks\/\d+$/, (body) => {
        state.sent.push(body.do);
        if (state.says[body.do]) return { fail: 409, error: state.says[body.do] };
        if (body.do === "open") return { state: "open", message: "The site is open on the server's screen, in the window LOGIN tree-1a2b. Log in there, then press Done." };
        state.asks = [];
        return { state: body.do === "no" ? "denied" : "allowed", message: "Signed in." };
      }],
    ],
    globals: { location: { search: "?s=lead1", protocol: "https:", host: "d", href: "", origin: opts.here || D } },
  });
  const changed = async () => { p.book.sockets.find((s) => s.url.includes("/v1/events")).onmessage({ data: JSON.stringify({ t: "login-asks-changed" }) }); await p.settle(); };
  const row = (name) => p.$("tree").querySelectorAll(".row").find((r) => r.textContent.includes(name));
  const tab = (id) => p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === id);
  const labels = () => p.$("login-asks").querySelectorAll("button").map((b) => b.textContent);
  return { p, state, changed, row, tab, labels, box: p.$("login-asks"), card: () => p.$("login-asks").querySelector(".login-ask") };
}

test("a login that needs a person is a card in its session's conversation: Open leaves it, Done that is not true says why, Done ends it", async () => {
  const k = await loginPage([]);
  assert.equal(k.card(), null);
  k.state.asks = [loginAsk()];
  await k.changed();
  const text = k.card().textContent;
  for (const want of ["app needs a login for tree.example.com", "tree: https://tree.example.com/home", "to read <b>the tree</b>", "Press Open"]) assert.ok(text.includes(want), want);
  assert.deepEqual(k.labels(), ["Open", "Done", "No"]);
  assert.ok(waits(k.row("app")) && waits(k.tab("lead1")) && !waits(k.tab("t2")));
  assert.equal(k.p.$("state").textContent, "Needs you");
  assert.equal(k.p.$("key-asks").querySelector(".ask"), null, "not among the keys' cards");
  k.tab("t2").click();
  await k.p.settle();
  assert.equal(k.card(), null, "not in another conversation");
  k.tab("lead1").click();
  await k.p.settle();
  press(k.box, "Open");
  await k.p.settle();
  assert.match(k.card().querySelector(".login-ask-said").textContent, /LOGIN tree-1a2b/);
  assert.deepEqual(k.labels(), ["Open", "Done", "No"], "the card stays for Done");
  k.state.says.done = "the site still says nobody is signed in. Log in on the server's screen (Open), then press Done again";
  press(k.box, "Done");
  await k.p.settle();
  assert.match(k.card().querySelector(".ask-error").textContent, /still says nobody is signed in/);
  assert.equal(k.card().querySelector(".ask-label").textContent, "Needs you", "still open: the person can try again");
  assert.ok(waits(k.row("app")));
  k.state.says = {};
  press(k.box, "Done");
  await k.p.settle();
  assert.deepEqual(k.state.sent, ["open", "done", "done"]);
  assert.equal(k.card(), null);
  assert.ok(!waits(k.row("app")));
});

test("a login marked Ask me first is allowed or denied on its card, and a page that cannot answer has no buttons", async () => {
  const k = await loginPage([loginAsk({ kind: "use", who: "app-task-7" })]);
  assert.match(k.card().textContent, /app-task-7 \(app\) wants to use the login tree/);
  assert.deepEqual(k.labels(), ["Allow", "No"]);
  press(k.box, "No");
  await k.p.settle();
  assert.deepEqual(k.state.sent, ["no"]);
  assert.equal(k.card(), null);
  // In a browser on the server itself the daemon takes no answer.
  const here = await loginPage([loginAsk()], { state: { cannot: "this-machine" } });
  assert.deepEqual(here.labels(), []);
  assert.match(here.card().textContent, /open ccmux on another device/);
  // At another address than the daemon's own, the card links to the right one.
  const dev = await loginPage([loginAsk()], { here: "https://dev.example.invalid" });
  assert.deepEqual(dev.labels(), []);
  assert.equal(dev.card().querySelector("a").href, D + "/?s=lead1");
  // A read that fails says so and keeps what was there.
  k.state.asks = [loginAsk()];
  await k.changed();
  k.state.down = true;
  await k.changed();
  assert.ok(k.card(), "the card is kept");
  assert.match(k.p.$("error-bar").textContent, /waits for a login could not be read/);
});

test("an answer that came too late stays on screen with why until it is dismissed, in the conversation and in Settings", async () => {
  const k = await askPage([keyAsk(), keyAsk({ id: 8, command: "./other" })]);
  // As the daemon does: the ask is no longer open, and the answer is refused.
  k.state.refuse = "pat has answered this already: allowed";
  k.state.asks = [k.state.asks[1]];
  press(k.box, "Deny");
  await k.p.settle();
  await k.changed();
  const tab = k.p.doc.querySelector(".keys-tab");
  k.p.$("open-settings").click();
  await k.p.settle();
  for (const box of [k.box, tab]) {
    const cards = box.querySelectorAll(".key-ask");
    assert.equal(cards.length, 2);
    assert.match(cards[0].textContent, /Not sent: pat has answered this already: allowed/);
    assert.deepEqual(cards.map((c) => c.querySelectorAll("button").map((b) => b.textContent)), [["OK"], ["Allow once", "Deny"]], "the one that waits can still be answered");
    assert.deepEqual(cards.map((c) => c.querySelector(".ask-label").textContent), ["Over", "Needs you"]);
  }
  press(k.box, "OK");
  await k.p.settle();
  assert.deepEqual([k.box, tab].map((b) => b.querySelectorAll(".key-ask").length), [1, 1]);
  assert.ok(waits(k.row("app")), "the other one still waits");
  Object.assign(k.state, { asks: [] });
  await k.changed();
  assert.equal(k.card(), null);
  assert.ok(!waits(k.row("app")));
});

test("Deny says no, a failure leaves the ask to be answered again, and somebody else's answer takes it away", async () => {
  const k = await askPage([keyAsk({ cut: 40 })], { state: { refuse: "the keys could not be read" } });
  assert.match(k.card().textContent, /40 more characters are not shown/);
  press(k.box, "Deny");
  await k.p.settle();
  assert.deepEqual(k.state.sent, [{ allow: false }]);
  assert.match(k.card().querySelector(".ask-error").textContent, /^Not sent: the keys could not be read/);
  k.state.refuse = "";
  k.state.asks = [keyAsk({ id: 9 })];
  await k.changed();
  assert.equal(k.box.querySelectorAll(".key-ask").length, 2, "what was not sent is still told beside a new one");
  press(k.box, "OK");
  await k.p.settle();
  k.state.down = true;
  await k.changed();
  assert.ok(k.card(), "a read that fails keeps the card");
  Object.assign(k.state, { down: false, asks: [] });
  await k.changed();
  assert.equal(k.card(), null);
});

test("a page that may not answer has no buttons, but says where to", async () => {
  for (const [opts, want] of [[{ state: { cannot: "this-machine" } }, /open ccmux on another device/], [{ here: "https://dev.example.invalid" }, /only at https:\/\/d\.example\.invalid\/\?s=lead1/]]) {
    const k = await askPage([keyAsk()], opts);
    assert.deepEqual(k.card().querySelectorAll("button"), []);
    assert.match(k.card().textContent, want);
  }
});

test("the Keys tab has every open ask, also of a session with no conversation, and a notification opens it", async () => {
  const k = await askPage([keyAsk(), keyAsk({ id: 8, sessionId: undefined, who: "shop", project: "shop" })], { search: "?settings=keys" });
  assert.ok(!k.p.$("settings-modal").classList.contains("hidden"));
  const tab = k.p.doc.querySelector(".keys-tab");
  assert.ok(!tab.classList.contains("hidden"), "the Keys tab is the one on show");
  const cards = () => tab.querySelectorAll(".key-ask");
  assert.deepEqual(cards().map((c) => (c.querySelector(".key-ask-open") || {}).href), ["/?s=lead1", undefined]);
  press(cards()[0], "Allow once");
  await k.p.settle();
  assert.equal(cards().length, 1, "the answered one is gone from the open tab");
});

test("Ask me first: a tick on the form, a tag on the row, and a touch to take it off", async () => {
  const sent = [];
  let open = false;
  const list = [{ id: 1, scope: "repo", name: "PROD", note: "", lastUsedAt: 0, ask: true }];
  const k = await keyPage({ keys: list, routes: [
    [/^PATCH \/v1\/keys\/1$/, (body) => { sent.push(body); return open ? {} : { fail: 401, code: "locked", error: "use your passkey" }; }],
    [/unlock\/finish$/, () => { open = true; return { msLeft: 300000 }; }],
  ] });
  assert.equal(k.sheet.querySelector(".key-tag").textContent, "Asks first");
  const save = async () => { await k.sheet.querySelector(".key-form").onsubmit({ preventDefault() {} }); await k.p.settle(); };
  await k.tap(k.sheet, "Edit");
  type(k.sheet, ".key-about", "Live");
  const tick = k.sheet.querySelector(".key-ask-first");
  assert.equal(tick.checked, true);
  tick.checked = false;
  tick.onchange();
  await save();
  assert.ok(k.asks(), "the touch comes first");
  assert.deepEqual(sent, []);
  k.at.no = true;
  await k.go();
  assert.deepEqual(sent, [], "no touch, no change");
  assert.equal(k.sheet.querySelector(".key-about.nr-input").value, "Live", "and the form is as it was typed");
  k.at.no = false;
  await k.go();
  assert.deepEqual(sent, [{ note: "Live", ask: false }]);
  assert.equal(k.note(), "PROD is changed.");
  // The daemon was restarted: its unlock is gone, though this page counts on.
  open = false;
  await k.tap(k.sheet, "Edit");
  type(k.sheet, ".key-value", "made-up-value");
  await save();
  assert.ok(k.asks(), "a refused unlock asks for another touch");
  await k.go();
  assert.deepEqual(sent.slice(1), [{ value: "made-up-value" }, { value: "made-up-value" }]);
  assert.equal(k.sheet.querySelector(".key-form"), null);
});

test("asks that cannot be read are said on the page and in Settings, not taken for none", async () => {
  const k = await askPage([keyAsk()], { search: "?settings=keys", state: { down: true } });
  const tab = k.p.doc.querySelector(".keys-tab");
  const said = /Whether a session waits for a key could not be read: gone/;
  assert.match(tab.textContent, said);
  assert.match(k.p.doc.body.textContent.replace(tab.textContent, ""), said, "the page's own bar");
  k.state.down = false;
  await k.changed();
  assert.doesNotMatch(k.p.doc.body.textContent, said);
  assert.equal(tab.querySelectorAll(".key-ask").length, 1);
});

test("Restart on a session that waits for a key asks first, and an idle one does not", async () => {
  const asked = [];
  const p = await boot({
    sessions: [{ ...lead, attention: "idle" }, { ...threadLead, attention: "running", state: "running" }], search: "?s=t1",
    confirm: (q) => { asked.push(q); return false; },
    routes: [[/^GET \/v1\/key-asks$/, () => ({ asks: [keyAsk({ sessionId: threadLead.id })], cannot: "", origin: D })], ...capRoutes({})],
  });
  await p.frame(snapshot({ busy: true }));
  const sent = () => p.posts().filter((c) => c.url.endsWith("/restart")).map((c) => c.url);
  p.$("restart").click();
  await p.settle();
  assert.deepEqual([asked.length, sent()], [1, []]);
  const idle = await boot({ sessions: [{ ...lead, attention: "idle" }], search: "?s=lead1", confirm: (q) => { asked.push(q); return false; } });
  idle.$("restart").click();
  await idle.settle();
  assert.deepEqual([asked.length, idle.posts().filter((c) => c.url.endsWith("/restart")).map((c) => c.url)], [1, ["/v1/sessions/lead1/restart"]]);
});

// --- the document reader (threaddocctl.js) ---

const PAD = "/tmp/claude-1000/-p-app/lead1/scratchpad";
const docTurn = (path, say) => [
  { info: { id: "u1", role: "user" }, parts: [{ id: "u1.0", type: "text", text: "write it" }] },
  { info: { id: "a1", role: "assistant" }, parts: [
    { id: "a1.0", type: "tool", tool: "Write", callID: "c1", state: { status: "completed", input: { file_path: path }, diff: { path, added: 1, removed: 0, hunks: [{ oldStart: 0, lines: [] }] }, output: "" } },
    { id: "a1.1", type: "text", text: say || `Read [the plan](${path}) and [the code](/p/app/x.go).` },
  ] },
];
// docPage is the lead's conversation with one document; files is what the
// daemon has by path, changed by a case as it goes.
async function docPage(over = {}) {
  const files = over.files || { [PAD + "/plan.md"]: "# The plan\n\nFirst. See [more](sub/more.md).", [PAD + "/sub/more.md"]: "# More" };
  const asked = [];
  const p = await boot({
    sessions: [lead], search: "?s=lead1", phone: over.phone, globals: over.width ? { innerWidth: over.width } : {}, storage: over.storage, state: over.state,
    routes: [[/^GET \/v1\/sessions\/lead1\/document/, () => {
      const path = new URLSearchParams(p0().url.split("?")[1]).get("path");
      asked.push(path);
      return files[path] === undefined ? { fail: 404, error: "This file is gone" } : { path, name: path.split("/").pop(), content: files[path], size: 5000, modifiedAt: Date.now() };
    }]],
  });
  function p0() { return book.calls[book.calls.length - 1]; }
  const book = p.book;
  await p.frame(snapshot({ messages: docTurn(PAD + "/plan.md"), ...over.snap }));
  await p.settle();
  const doc = p.$("doc");
  return { p, files, asked, doc, open: () => !doc.classList.contains("hidden"), words: () => doc.querySelector(".doc-body").textContent,
    link: () => p.$("blocks").querySelector(".md-doc"), card: () => p.$("blocks").querySelector(".b-doc"),
    press: async (el) => { el.click(); await p.settle(); await p.settle(); },
    escape: async (more) => { p.doc.handlers.keydown({ key: "Escape", target: p.doc.body, preventDefault() {}, ...more }); await p.settle(); } };
}

test("a document the session wrote has a card under its turn, and its link opens it beside the chat", async () => {
  const k = await docPage();
  assert.match(k.card().textContent, /The plan.*Markdown · 5 KB · just now.*Open/);
  assert.equal(k.p.$("blocks").querySelectorAll(".md-doc").length, 1, "the .go file is no button");
  const other = k.p.$("blocks").querySelector(".md-path");
  assert.deepEqual([other.textContent, other.title], ["the code", "/p/app/x.go"]);
  k.p.$("input").value = "half a thought";
  await k.press(k.link());
  assert.ok(k.open() && k.p.$("page").classList.contains("doc-side"));
  assert.equal(k.doc.querySelector(".doc-name").textContent, "plan.md");
  assert.equal(k.doc.querySelector(".doc-when").textContent, "Updated just now");
  assert.match(k.words(), /The plan.*First/);
  assert.ok(k.card().classList.contains("on"));
  assert.equal(k.p.$("input").value, "half a thought");
  await k.press(k.doc.querySelector(".doc-close"));
  assert.ok(!k.open() && !k.p.$("page").classList.contains("doc-side") && !k.card().classList.contains("on"));
});

test("a document's own link opens in the reader from its folder, and the back button returns", async () => {
  const k = await docPage();
  await k.press(k.card());
  const back = k.doc.querySelector(".doc-back");
  assert.ok(back.classList.contains("hidden"));
  await k.press(k.doc.querySelector(".md-doc"));
  assert.equal(k.asked.pop(), PAD + "/sub/more.md");
  assert.equal(k.words(), "More");
  assert.ok(!back.classList.contains("hidden"));
  await k.press(back);
  assert.match(k.words(), /First/);
  assert.ok(back.classList.contains("hidden"));
});

test("the open file is read again when the session changed it, keeps its place, and a failed read keeps the old text", async () => {
  const k = await docPage();
  await k.press(k.card());
  const body = k.doc.querySelector(".doc-body"), path = PAD + "/plan.md";
  body.scrollTop = 120;
  const edit = async (id) => {
    const at = docTurn(path);
    at[1].parts.push(...Array.from({ length: id }, (_, i) => ({ id: "e" + i, type: "tool", tool: "Edit", state: { status: "completed", input: { file_path: path }, diff: { added: 1, removed: 1, hunks: [{ oldStart: 3, lines: [] }] } } })));
    await k.p.frame(snapshot({ messages: at }));
    await k.p.settle(); await k.p.settle();
  };
  k.files[path] = "# The plan\n\nSecond.";
  await edit(1);
  assert.match(k.words(), /Second/);
  assert.equal(body.scrollTop, 120);
  delete k.files[path];
  await edit(2);
  assert.match(k.words(), /Second/);
  assert.match(k.doc.querySelector(".doc-note").textContent, /Not read again: This file is gone\. This is the text from before\./);
  const reads = k.asked.length;
  await k.p.frame(snapshot({ messages: docTurn(path) }));
  assert.ok(k.asked.length - reads <= 2, "a failed read is not asked for over and over");
});

test("a file that cannot be opened says why, and a link to none has no card", async () => {
  const k = await docPage({ files: {} });
  assert.equal(k.card(), null);
  await k.press(k.link());
  assert.equal(k.doc.querySelector(".doc-note").textContent, "This file is gone.");
  assert.equal(k.words(), "");
});

test("Escape closes the reader last: a dialog, a menu and the key's own taker go first", async () => {
  const k = await docPage();
  await k.press(k.card());
  await k.escape({ defaultPrevented: true });
  await k.escape({ isComposing: true });
  k.p.$("clean-ask").open = true;
  await k.escape();
  k.p.$("clean-ask").open = false;
  k.p.$("more").open = true;
  await k.escape();
  assert.ok(k.open());
  assert.equal(k.p.$("more").open, false);
  await k.escape();
  assert.ok(!k.open());
});

test("picking another tab closes the reader", async () => {
  const k = await docPage();
  await k.press(k.card());
  k.p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "dashboard").click();
  await k.p.settle();
  assert.ok(!k.open());
});

test("on a phone, and in a narrow window, the file takes the screen and Back closes it and nothing else", async () => {
  for (const over of [{ phone: true, width: 390 }, { width: 700 }]) {
    const k = await docPage(over);
    const sockets = k.p.book.sockets.length;
    const close = [() => k.press(k.doc.querySelector(".doc-close")), () => k.escape(), async () => { k.p.$("side-toggle").click(); await k.p.settle(); }];
    for (const how of over.phone ? close : close.slice(0, 2)) {
      await k.press(k.card());
      assert.ok(k.p.$("page").classList.contains("doc-full"));
      assert.equal(k.p.$("main").inert, true);
      await how();
      assert.ok(!k.open());
      assert.equal(k.p.$("main").inert, false);
      assert.ok(k.card(), "the conversation is still drawn");
    }
    assert.equal(k.p.book.sockets.length, sockets, "and was not opened anew");
    assert.equal(k.p.book.wentBack, undefined, "nor was the list gone back to");
  }
});

test("a page reloaded with a file open opens the next one on the same history entry, so one Back closes it", async () => {
  const k = await docPage({ phone: true, width: 390 });
  await k.press(k.card());
  const pushed = k.p.book.pushed.length;
  k.p.book.winpopstate(); // Forward to the entry: nothing to do
  await k.p.settle();
  assert.ok(k.open());
  assert.equal(k.p.book.pushed.length, pushed);
  const r = await docPage({ phone: true, width: 390, state: { view: 1, doc: true } });
  const before = r.p.book.pushed.length;
  await r.press(r.card());
  assert.equal(r.p.book.pushed.length, before);
  await r.press(r.doc.querySelector(".doc-close"));
  assert.ok(!r.open() && r.card());
});

test("a digit answers no card under a document that covers the page", async () => {
  const k = await docPage({ width: 700, snap: { questions: [question] } });
  await k.press(k.card());
  const before = k.p.posts().length;
  k.p.doc.handlers.keydown({ key: "1", target: k.p.doc.body, preventDefault() {} });
  await k.p.settle();
  assert.equal(k.p.posts().length, before);
});

test("the reader's width is dragged within what the chat needs, and kept in this browser", async () => {
  const kept = new Map();
  const storage = { getItem: (key) => kept.get(key) ?? null, setItem: (key, v) => kept.set(key, v), removeItem: (key) => kept.delete(key) };
  const k = await docPage({ storage, width: 1440 });
  await k.press(k.card());
  assert.equal(k.doc.style.width, "720px");
  k.doc.getBoundingClientRect = () => ({ right: 1440 });
  const grip = k.doc.querySelector(".doc-grip");
  const drag = (x) => { grip.onpointerdown({ preventDefault() {} }); grip.onpointermove({ clientX: x }); grip.onpointerup({ type: "pointerup", clientX: x }); };
  drag(840);
  assert.deepEqual([k.doc.style.width, kept.get("ccmux-doc-width")], ["600px", "0.4167"], "kept as its share of the room");
  drag(10);
  assert.equal(k.doc.style.width, "1020px", "the chat keeps 420");
  grip.ondblclick();
  assert.deepEqual([k.doc.style.width, kept.has("ccmux-doc-width")], ["720px", false]);
});

// --- Co-workers & 2-column Repo Dashboard (Option A) ---

test("1-row sidebar click rule: flashing jumps to flashing session, quiet remembers last tab, active repo click jumps to Dashboard", async () => {
  const kept = new Map();
  const storage = { getItem: (k) => kept.get(k) ?? null, setItem: (k, v) => kept.set(k, v), removeItem: (k) => kept.delete(k) };
  const other = { id: "ws2", name: "hq", repoPath: "/p/hq", git: { isGitRepo: true, branch: "main" } };
  const appLead = { ...lead, id: "l1", workspaceId: "ws1", attention: "idle" };
  const appAgy = { ...lead, id: "a1", workspaceId: "ws1", kind: "coworker", title: "agy", sdk: "antigravity", attention: "idle", createdAt: 2 };
  const hqLead = { ...lead, id: "hl1", workspaceId: "ws2", attention: "done", attentionSince: 100, createdAt: 1 };
  const hqAgy = { ...lead, id: "ha1", workspaceId: "ws2", kind: "coworker", title: "agy", sdk: "antigravity", attention: "needs_input", attentionSince: 200, createdAt: 2 };

  const p = await boot({ workspaces: [repo, other], sessions: [appLead, appAgy, hqLead, hqAgy], storage });
  const rowOf = (name) => p.$("tree").querySelectorAll(".repo").find((r) => r.querySelector(".row-name").textContent === name).querySelector(".row");

  // Flashing orange beats green: clicking hq jumps straight to agy (ha1).
  assert.ok(rowOf("hq").classList.contains("att-waiting"), "hq pulses orange");
  rowOf("hq").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=ha1", "jumped straight to the waiting coworker");

  // Quiet app with no saved tab opens Dashboard; switching to agy saves it as last tab.
  rowOf("app").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?ws=ws1&tab=dashboard");
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "a1").click();
  await p.settle();
  assert.equal(kept.get("ccmux-repo-tab:ws1"), "a1", "last tab saved in localStorage");

  // Clicking already-selected quiet repo while on a session tab jumps to Dashboard.
  rowOf("app").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?ws=ws1&tab=dashboard");

  // Switch to a1, then move away to Tasks, then click quiet app -> reopens last tab a1.
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "a1").click();
  await p.settle();
  p.$("tree").querySelector(".side-tasks").click();
  await p.settle();
  rowOf("app").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=a1", "quiet repo reopens saved last tab");
});

test("+ Co-worker modal creates a coworker session via POST /v1/sessions and switches directly to its tab", async () => {
  const sdks = [
    { id: "claude", name: "Claude", available: true },
    { id: "antigravity", name: "Antigravity", available: true, models: [{ value: "gemini-4-neon", name: "Gemini 4 Neon", model: "gemini-4-neon" }] },
  ];
  const p = await boot({
    sessions: [lead], search: "?ws=ws1&tab=dashboard",
    routes: [[/^GET \/v1\/sdks$/, () => ({ sdks })]],
  });
  assert.equal(p.$("cw-overlay").classList.contains("hidden"), true);
  p.$("repo-tabs").querySelector("#add-coworker").click();
  await p.settle();
  assert.equal(p.$("cw-overlay").classList.contains("hidden"), false);
  const sheet = p.$("cw-sheet");
  assert.equal(sheet.querySelector("#cw-name").value, "agy", "defaults to agy when unused");
  assert.equal(sheet.querySelector("#cw-sdk").value, "antigravity");
  assert.equal(sheet.querySelector("#cw-model").value, "gemini-4-neon");

  // Submit form -> POST /v1/sessions with kind: "coworker" and switch to new tab.
  await sheet.querySelector("form").onsubmit({ preventDefault() {} });
  await p.settle();
  assert.equal(p.$("cw-overlay").classList.contains("hidden"), true, "modal closes on success");
  const post = p.posts().find((c) => c.url === "/v1/sessions");
  assert.deepEqual(post.body, { workspaceId: "ws1", cwd: "/p/app", kind: "coworker", name: "agy", title: "agy", sdk: "antigravity", model: "gemini-4-neon" });
  assert.equal(p.book.pushed.pop(), "/?s=cw1", "switches directly to new coworker tab");
  assert.ok(p.$("repo-tabs").querySelectorAll(".rtab").some((t) => t.dataset.tab === "cw1" && t.classList.contains("on")));
});

test("2-column Repo Dashboard: docs list, Track in git toggle, Save to Docs promote, inline Notes, and doc reader actions", async () => {
  const now = Date.now();
  const state = {
    tracked: false,
    docs: [{ name: "design.md", path: "/p/app/.ccmux/docs/design.md", title: "Design Plan", author: "agy", status: "active", updated: now - 60000, modifiedAt: now - 60000, tracked: false }],
    recent: [{ sessionId: "cw1", path: "/brain/scratch.md", name: "scratch.md", title: "Scratch Ideas", source: "brain", modifiedAt: now - 120000, size: 420 }],
    notes: "Shared note line",
  };
  const agy = { ...lead, id: "cw1", kind: "coworker", title: "agy", sdk: "antigravity", createdAt: 2 };
  const planner = { ...lead, id: "pl1", kind: "planner", title: "Planner", createdAt: 3 };
  const p = await boot({
    sessions: [lead, agy, planner], search: "?ws=ws1&tab=dashboard",
    routes: [
      [/^GET \/v1\/workspaces\/ws1\/docs$/, () => ({ dir: state.tracked ? "/p/app/docs" : "/p/app/.ccmux/docs", tracked: state.tracked, docs: state.docs, recent: state.recent })],
      [/^PUT \/v1\/workspaces\/ws1\/docs\/settings$/, (body) => { state.tracked = !!body.tracked; state.docs = state.docs.map((d) => ({ ...d, tracked: state.tracked })); return { dir: state.tracked ? "/p/app/docs" : "/p/app/.ccmux/docs", tracked: state.tracked }; }],
      [/^POST \/v1\/workspaces\/ws1\/docs\/promote$/, () => {
        const added = { name: "scratch.md", path: "/p/app/.ccmux/docs/scratch.md", title: "Scratch Ideas", author: "agy", status: "draft", updated: now, modifiedAt: now, tracked: state.tracked };
        state.docs = [added, ...state.docs];
        state.recent = [];
        return added;
      }],
      [/^GET \/v1\/workspaces\/ws1\/docs\/file/, () => ({ ...state.docs[0], content: "# Design Plan\n\nDetails here." })],
      [/^DELETE \/v1\/workspaces\/ws1\/docs\/file/, () => { state.docs = state.docs.slice(1); return {}; }],
      [/^GET \/v1\/workspaces\/ws1\/scratchpad/, () => ({ content: state.notes, updatedAt: now, updatedBy: "Pat" })],
      [/^PUT \/v1\/workspaces\/ws1\/scratchpad/, (body) => { state.notes = body.content; return { content: body.content, updatedAt: now, updatedBy: "Pat" }; }],
      [/^POST \/v1\/todos$/, () => ({ todo: { id: 99 }, added: true })],
      [/^POST \/v1\/todos\/99\/task$/, () => ({ ok: true })],
      [/^POST \/v1\/sessions\/lead1\/prompt$/, () => ({ id: "p99" })],
    ],
  });

  // Mode chrome toggling: session-only controls hidden on Dashboard.
  assert.equal(p.$("page").classList.contains("dash-mode"), true);
  assert.equal(p.$("model-box").classList.contains("hidden"), true);
  assert.equal(p.$("gauge").classList.contains("hidden"), true);
  assert.equal(p.$("composer").classList.contains("hidden"), true);

  // Docs & Plans card + Notes + Planner in Tasks card.
  const dash = p.$("repo-dash");
  assert.match(dash.querySelector(".dash-docs .dash-sub").textContent, /\.ccmux\/docs\/ \(excluded from git\)/);
  assert.equal(dash.querySelectorAll(".dash-doc-row").length, 1);
  assert.equal(dash.querySelectorAll(".dash-promote-row").length, 1);
  assert.equal(dash.querySelector("#dash-notes-area").value, "Shared note line");
  assert.match(dash.querySelector(".dash-tasks").textContent, /Planner/);

  // Promote unsaved recent doc.
  dash.querySelector(".dash-promote-row button").click();
  await p.settle();
  await p.settle();
  assert.equal(dash.querySelectorAll(".dash-doc-row").length, 2);
  assert.equal(dash.querySelectorAll(".dash-promote-row").length, 0);

  // Toggle Track in git.
  const chk = dash.querySelector("#dash-git-toggle");
  chk.checked = true;
  chk.onchange();
  await p.settle();
  await p.settle();
  assert.match(dash.querySelector(".dash-docs .dash-sub").textContent, /app\/docs\/ \(tracked in git\)/);

  // Open doc in side reader, verify actions (Ask Claude to review, Make task, Delete).
  dash.querySelectorAll(".dash-doc-row")[0].click();
  await p.settle();
  await p.settle();
  assert.equal(p.$("doc").classList.contains("hidden"), false);
  assert.equal(p.$("page").classList.contains("doc-side"), true);
  assert.match(p.$("doc").querySelector(".doc-review").textContent, /Ask Main to review/, "defaults to non-author co-worker");
  assert.ok(p.$("doc").querySelector(".doc-pick"), "dropdown shown when 2+ co-workers exist");

  // Make task from doc reader.
  p.$("doc").querySelector(".doc-maketask").click();
  await p.settle();
  assert.ok(p.posts().some((c) => c.url === "/v1/todos" && /scratch\.md/.test(c.body.text)));
  assert.ok(p.posts().some((c) => c.url === "/v1/todos/99/task"));

  // Delete doc from reader.
  p.$("doc").querySelector(".doc-delete").click();
  await p.settle();
  assert.ok(p.book.calls.some((c) => c.method === "DELETE" && c.url.includes("/docs/file?name=scratch.md")));
  assert.equal(p.$("doc").classList.contains("hidden"), true);

  // Open remaining doc and Ask Claude to review -> sends prompt and switches to Claude tab.
  dash.querySelectorAll(".dash-doc-row")[0].click();
  await p.settle();
  await p.settle();
  p.$("doc").querySelector(".doc-review").click();
  await p.settle();
  const reviewPost = p.posts().find((c) => c.url === "/v1/sessions/lead1/prompt");
  assert.ok(reviewPost && /Review .*design\.md/.test(reviewPost.body.text));
  assert.equal(p.book.pushed.pop(), "/?s=lead1");
  assert.equal(p.$("page").classList.contains("dash-mode"), false, "switched to session tab, restoring session chrome");
  assert.equal(p.$("composer").classList.contains("hidden"), false);

  // Opening Planner from Dashboard shows temporary closable tab; clicking × returns to Dashboard.
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "dashboard").click();
  await p.settle();
  p.$("repo-dash").querySelector(".dash-tasks .dash-task-row").click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=pl1");
  const x = p.$("repo-tabs").querySelector(".rtab-x");
  assert.ok(x, "planner tab has close button");
  x.click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?ws=ws1&tab=dashboard", "closing temporary tab returns to Dashboard");
});

test("Dashboard compact To-dos and Tasks cards show at most 2 rows and open full views on click", async () => {
  const planner = { ...lead, id: "pl1", kind: "planner", title: "Planner", state: "running", attention: "idle", createdAt: 3 };
  const tasks = [
    { id: 10, windowId: "w1", title: "Fix login", status: "needs_you", parts: [{ repo: "app", repoPath: "/p/app", status: "needs_you" }] },
    { id: 11, windowId: "w1", title: "Add metrics", status: "running", parts: [{ repo: "app", repoPath: "/p/app", status: "running" }] },
    { id: 12, windowId: "w1", title: "Cleanup", status: "waiting", parts: [{ repo: "app", repoPath: "/p/app", status: "pending" }] },
  ];
  const todos = [
    todoItem(1, { urgency: "high", text: "Critical bug" }),
    todoItem(2, { urgency: "medium", text: "Medium task" }),
    todoItem(3, { urgency: "low", text: "Low polish" }),
  ];
  const p = await boot({
    sessions: [{ ...lead, attention: "idle" }, planner], search: "?ws=ws1&tab=dashboard",
    windows: [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1"], taskSlots: 1 }],
    routes: [
      [/^GET \/v1\/todos$/, () => ({ todos, repos: { ws1: "/p/app" } })],
      [/^GET \/v1\/tasks/, () => ({ tasks, counts: { needs_you: 1, running: 1, waiting: 1 } })],
    ],
  });

  const dash = p.$("repo-dash");
  const todosCard = dash.querySelector(".dash-todos");
  const tasksCard = dash.querySelector(".dash-tasks");

  // Compact To-dos card: 2 rows + "+ 1 more", summary header.
  assert.equal(todosCard.querySelector(".dash-sub").textContent, "3 open · 1 high");
  assert.equal(todosCard.querySelectorAll(".dash-todo-row").length, 2);
  assert.equal(todosCard.querySelector(".dash-more").textContent, "+ 1 more");

  // Compact Tasks card: 2 rows (needs_you task #10 + Planner) + "+ 2 more".
  assert.equal(tasksCard.querySelector(".dash-sub").textContent, "1 needs you · 1 running");
  const taskRows = tasksCard.querySelectorAll(".dash-task-row");
  assert.equal(taskRows.length, 2);
  assert.match(taskRows[0].textContent, /#10.*Fix login/);
  assert.ok(taskRows[0].classList.contains("needs"));
  assert.match(taskRows[1].textContent, /Planner/);
  assert.equal(tasksCard.querySelector(".dash-more").textContent, "+ 2 more");

  // Clicking a preview task row opens that planner/task directly (stopPropagation).
  taskRows[1].click();
  await p.settle();
  assert.equal(p.book.pushed.pop(), "/?s=pl1", "clicking Planner row opens planner session");
  assert.ok(!p.$("page").classList.contains("tasks-mode"), "does not trigger card click into Tasks queue");

  // Return to Dashboard, then click Tasks card -> opens group Tasks queue.
  p.$("repo-tabs").querySelector(".rtab-x").click();
  await p.settle();
  p.$("repo-dash").querySelector(".dash-tasks").click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("tasks-mode"), "clicking Tasks card opens full Tasks view");

  // Return to Dashboard, then click To-dos card -> opens full #repo-todo, and ← Dashboard returns.
  p.$("tree").querySelector(".repo .row").click();
  await p.settle();
  p.$("repo-dash").querySelector(".dash-todos").click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("todo-mode"), "clicking To-dos card opens full To-dos view");
  assert.equal(p.$("repo-todo").querySelectorAll(".rt-item").length, 3);
  p.$("repo-todo").querySelector(".rt-back").click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("dash-mode"), "← Dashboard returns to Dashboard");
  assert.ok(p.$("repo-todo").classList.contains("hidden"));
});

test("live Tasks row spins when active, pulses orange when waiting, and repo task pill opens the task without firing repo click", async () => {
  const blog = { id: "ws2", name: "blog", repoPath: "/p/blog", git: { isGitRepo: true, branch: "main" } };
  const docs = { id: "ws3", name: "docs", repoPath: "/p/docs", git: { isGitRepo: true, branch: "main" } };
  const part = (id, repoPath) => ({ id, repoPath, repo: repoPath.split("/").pop(), status: "working", plan: "p" });
  const tasks = [
    { id: 354, windowId: "w1", title: "Live sidebar", status: "running", parts: [part(1, "/p/app")], moves: [] },
    { id: 355, windowId: "w1", title: "Merge PR", status: "merging", parts: [part(2, "/p/app")], moves: [] },
    { id: 356, windowId: "w1", title: "Blocked fix", status: "needs_you", parts: [part(3, "/p/blog")], moves: [] },
    { id: 357, windowId: "w1", title: "Queued work", status: "waiting", parts: [part(4, "/p/docs")], moves: [] },
  ];
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1", "ws2", "ws3"], taskSlots: 2 }];
  const p = await boot({
    workspaces: [repo, blog, docs], windows, sessions: [lead], search: "?s=lead1",
    routes: [
      [/^GET \/v1\/tasks\?user=Pat$/, () => ({ tasks, counts: { w1: { running: 1, merging: 1, waiting: 1, needs_you: 1, done: 52 } } })],
    ],
  });
  const tree = p.$("tree");
  const tasksRow = tree.querySelector(".side-tasks");
  assert.ok(tasksRow.classList.contains("is-working"), "Tasks row gets active tint when tasks run or merge");
  assert.ok(tasksRow.classList.contains("att-waiting"), "Tasks row pulses orange when a task needs a person");
  assert.ok(tasksRow.querySelector(".st-spin"), "Tasks row replaces static icon with spinner");
  assert.equal(tasksRow.querySelector(".st-icon"), null, "static ☰ icon is gone while spinning");
  assert.equal(tasksRow.querySelector(".st-live").textContent, "2 working");
  assert.equal(tasksRow.querySelector(".st-sub").textContent, "+1");
  assert.equal(tasksRow.querySelector(".st-alert").textContent, "1");

  const repoBox = (name) => tree.querySelectorAll(".repo").find((r) => r.querySelector(".row-name").textContent === name);
  // app has merging #355 and running #354 -> spinning pill #355 +1
  const appPill = repoBox("app").querySelector(".side-repo-task");
  assert.ok(appPill, "app gets compact task pill");
  assert.ok(repoBox("app").classList.contains("has-task") && repoBox("app").classList.contains("has-task-more"));
  assert.ok(appPill.querySelector(".st-spin"), "app pill spins");
  assert.equal(appPill.textContent, "#355 +1");
  assert.equal(appPill.parentNode, repoBox("app"), "pill is a sibling of .row, not nested inside button.row");
  assert.equal(repoBox("app").querySelectorAll(".side-task").length, 0, "no extra sub-rows added");

  // blog has needs_you #356 only -> amber pill, no spinner
  const blogPill = repoBox("blog").querySelector(".side-repo-task");
  assert.ok(blogPill && blogPill.classList.contains("needs"), "blog gets amber pill");
  assert.equal(blogPill.querySelector(".st-spin"), null, "amber needs-you pill does not spin");
  assert.equal(blogPill.textContent, "#356");

  // docs has only waiting #357 -> no pill
  assert.equal(repoBox("docs").querySelector(".side-repo-task"), null, "queued-only repo gets no pill");

  // Clicking app's task pill opens Tasks view directly without triggering repo click (no dash-mode).
  appPill.click();
  await p.settle();
  assert.ok(p.$("page").classList.contains("tasks-mode"), "clicking repo task pill opens Tasks view");
  assert.ok(!p.$("page").classList.contains("dash-mode"), "does not fire repo row click");
});

test("folded group header shows green spinning indicator when tasks are active and nothing waits or finished", async () => {
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1"], taskSlots: 1 }];
  const quietLead = { id: "lead1", workspaceId: "ws1", kind: "lead", cwd: "/p/app", model: "", state: "running", attention: "idle", paneId: "pane1", createdAt: 1 };
  const p = await boot({
    workspaces: [repo], windows, sessions: [quietLead], search: "?s=lead1",
    routes: [
      [/^GET \/v1\/me\/sidebar/, () => ({ groups: [{ windowId: "w1", collapsed: true, position: 0 }] })],
      [/^GET \/v1\/tasks\?user=Pat$/, () => ({ tasks: [], counts: { w1: { running: 1, waiting: 0, done: 5 } } })],
    ],
  });
  const head = p.$("tree").querySelector(".group-head");
  assert.ok(head.classList.contains("att-working"), "folded group header shows working class, got: " + head.className);
  const count = head.querySelector(".group-count");
  assert.ok(count && count.querySelector(".st-spin"), "folded group header shows spinning indicator");
  assert.equal(count.textContent, "1");
});

test("Dashboard To-dos card surfaces load errors, Other-group Tasks card is not clickable, and card keyboard/stopPropagation work", async () => {
  const p = await boot({
    sessions: [{ ...lead, attention: "idle" }], search: "?ws=ws1&tab=dashboard",
    windows: [], // ws1 is in "Other" (no window)
    routes: [
      [/^GET \/v1\/todos$/, () => { throw new Error("db locked"); }],
    ],
  });
  const dash = p.$("repo-dash");
  const todosCard = dash.querySelector(".dash-todos");
  const tasksCard = dash.querySelector(".dash-tasks");

  // Failed /v1/todos shows error inline instead of "Nothing open".
  assert.equal(todosCard.querySelector(".dash-sub").textContent, "Unavailable");
  assert.match(todosCard.querySelector(".dash-err").textContent, /Couldn't read to-dos: db locked/);
  assert.equal(todosCard.querySelector(".dash-empty"), null);

  // Repo in "Other" group has non-clickable Tasks card with clear guidance.
  assert.ok(!tasksCard.classList.contains("clickable"), "Other-group Tasks card is not clickable");
  assert.equal(tasksCard.onclick, null);
  assert.ok(tasksCard.querySelector(".dash-btn").classList.contains("hidden"), "Open → hidden for Other-group repo");
  assert.match(tasksCard.textContent, /Move this repo to a group to use Tasks/);

  // Nested button inside To-dos card calls stopPropagation so click does not double-fire card onclick.
  let stopped = false;
  const openBtn = todosCard.querySelector(".dash-btn");
  openBtn.onclick({ stopPropagation: () => { stopped = true; } });
  await p.settle();
  assert.ok(stopped, "nested Open button stops propagation");
  assert.ok(p.$("page").classList.contains("todo-mode"));

  // Keyboard Enter/Space on To-dos card opens To-dos only when e.target === card.
  p.$("repo-todo").querySelector(".rt-back").click();
  await p.settle();
  const todosCard2 = p.$("repo-dash").querySelector(".dash-todos");
  let prevented = false;
  todosCard2.onkeydown({ target: todosCard2.querySelector(".dash-btn"), key: "Enter", preventDefault: () => { prevented = true; } });
  assert.equal(prevented, false, "child element Enter does not trigger card handler");
  todosCard2.onkeydown({ target: todosCard2, key: "Enter", preventDefault: () => { prevented = true; } });
  await p.settle();
  assert.equal(prevented, true);
  assert.ok(p.$("page").classList.contains("todo-mode"), "Enter on card opens To-dos");
});

test("repo right-click menu shows Sandbox mode, opens the Sandbox dialog, saves changes, and shows Open badge and Restart bar", async () => {
  const saved = [];
  const restarted = [];
  const confirms = [];
  let failGet = false;
  let globalOn = false;
  let policy = { mode: "standard", denyRepoEnv: false, extraWrite: ["/opt/a"], allowedPorts: [5432], allowedHosts: ["db.internal:5432"] };
  const liveLead = { ...lead, sandboxMode: "off", sandboxStale: true };
  let currentSessions = [liveLead];
  const p = await boot({
    sessions: currentSessions,
    search: "?s=lead1",
    confirm: (q) => { confirms.push(q); return true; },
    routes: [
      [/^GET \/v1\/sessions$/, () => ({ sessions: currentSessions, sandboxGlobalOn: globalOn })],
      [/^GET \/v1\/workspaces\/ws1\/memory-tidy$/, () => ({ on: true, running: true, last: null })],
      [/^GET \/v1\/workspaces\/ws1\/sandbox$/, () => (failGet ? { fail: 500, error: "db error" } : { policy, defaults: { mode: "standard", denyRepoEnv: false, extraWrite: [], allowedPorts: [], allowedHosts: [] }, globalOn, hostReady: true })],
      [/^PUT \/v1\/workspaces\/ws1\/sandbox$/, (body) => { saved.push(body); policy = body; return { policy, defaults: { mode: "standard", denyRepoEnv: false, extraWrite: [], allowedPorts: [], allowedHosts: [] }, globalOn, hostReady: true }; }],
      [/^POST \/v1\/sessions\/lead1\/restart$/, () => { restarted.push("lead1"); currentSessions = [{ ...liveLead, sandboxMode: "strict", sandboxStale: false }]; return {}; }],
    ],
  });

  // Global sandbox off -> no Open (unsandboxed) badge; stale bar still shows for stale session.
  assert.equal(p.$("sandbox-badge").classList.contains("hidden"), true);
  assert.equal(p.$("sandbox-bar").classList.contains("hidden"), false);
  assert.match(p.$("sandbox-bar-text").textContent, /Sandbox changed/);

  // Open right-click menu -> shows fetched "Sandbox: standard".
  const openMenu = async () => { p.$("tree").querySelector(".row").oncontextmenu({ preventDefault() {}, clientX: 40, clientY: 80 }); await p.settle(); };
  await openMenu();
  const sbMenu = () => p.$("caps-menu").querySelectorAll(".ctx-item")[2];
  assert.equal(sbMenu().textContent, "Sandbox: standard");

  // Failed read shows "Sandbox: unknown" (never guesses).
  failGet = true;
  await openMenu();
  assert.equal(sbMenu().textContent, "Sandbox: unknown");
  failGet = false;

  // Clicking opens the Sandbox dialog; global-off note is visible with Open Settings button.
  await openMenu();
  sbMenu().click();
  await p.settle();
  assert.equal(p.$("sandbox-overlay").classList.contains("hidden"), false);
  const sheet = p.$("sandbox-sheet");
  assert.equal(sheet.querySelector(".sheet-title").textContent, "app · sandbox");
  assert.match(sheet.textContent, /Global Sandbox is off/);

  // Footer with Save is a sibling of .sb-body so it stays pinned, and redraws preserve .sb-body scrollTop.
  const sbBody0 = sheet.querySelector(".sb-body");
  const sbFoot0 = sheet.querySelector(".sb-foot");
  assert.ok(sbBody0 && sbFoot0, "dialog has both .sb-body and .sb-foot");
  assert.equal(sbFoot0.parentNode, sheet, ".sb-foot is a direct child of sheet, not inside .sb-body");
  assert.equal(sbBody0.querySelector(".sb-foot"), null);
  sbBody0.scrollTop = 180;

  // Switch to Strict, toggle Hide repo .env files, select Remote SSH agent, add a folder/port/host, and Save.
  const radios = sheet.querySelectorAll(".sb-radio");
  radios[1].checked = true;
  radios[1].onchange();
  assert.equal(sheet.querySelector(".sb-body").scrollTop, 180, "redraw preserves .sb-body scroll position");
  const cb = sheet.querySelector(".sb-cb");
  cb.checked = true;
  cb.onchange();
  // Select Read-only ~/.ssh first to verify warning note renders, then switch to SSH agent only.
  const sshReadonly = sheet.querySelectorAll(".sb-radio").find((r) => r.name === "sb-ssh" && r.value === "readonly");
  sshReadonly.checked = true;
  sshReadonly.onchange();
  assert.match(sheet.textContent, /can read your SSH private keys/);
  const sshAgent = sheet.querySelectorAll(".sb-radio").find((r) => r.name === "sb-ssh" && r.value === "agent");
  sshAgent.checked = true;
  sshAgent.onchange();
  const inputs = sheet.querySelectorAll(".sb-input");
  const addBtns = sheet.querySelectorAll(".sb-add-btn");
  inputs[0].value = "/opt/b"; inputs[0].oninput(); addBtns[0].click();
  inputs[1].value = "3000"; inputs[1].oninput(); addBtns[1].click();
  inputs[2].value = "api.example.com"; inputs[2].oninput(); addBtns[2].click();
  const saveBtn = sheet.querySelector(".sb-foot").querySelectorAll("button").find((b) => b.textContent === "Save");
  saveBtn.click();
  await p.settle();
  assert.equal(saved.length, 1);
  assert.ok(sheet.querySelector(".sb-foot-status .sb-saved"), "saved confirmation renders in pinned footer");
  assert.deepEqual(saved[0], {
    mode: "strict",
    denyRepoEnv: true,
    sshOptIn: "agent",
    extraWrite: ["/opt/a", "/opt/b"],
    allowedPorts: [5432, 3000],
    allowedHosts: ["db.internal:5432", "api.example.com"],
  });

  // Invalid input shows error in .sb-foot-status in place of saved note.
  const portInput = sheet.querySelectorAll(".sb-input")[1];
  const portAdd = sheet.querySelectorAll(".sb-add-btn")[1];
  portInput.value = "99999"; portInput.oninput(); portAdd.click();
  assert.ok(sheet.querySelector(".sb-foot-status .hn-error"), "validation error renders in pinned footer");
  assert.equal(sheet.querySelector(".sb-foot-status .sb-saved"), null, "error takes precedence over saved note");

  // Escape closes dialog.
  p.doc.dispatchEvent({ type: "keydown", key: "Escape", preventDefault() {} });
  assert.equal(p.$("sandbox-overlay").classList.contains("hidden"), true);

  // When global Sandbox is on and session runs with sandboxMode="off", Open badge appears.
  globalOn = true;
  await openMenu();
  sbMenu().click();
  await p.settle();
  assert.equal(p.$("sandbox-badge").classList.contains("hidden"), false);
  assert.equal(p.$("sandbox-badge").textContent, "Open (unsandboxed)");

  // Clicking Restart on the top bar confirms, restarts, and clears the stale bar and Open badge.
  p.$("sandbox-restart").click();
  await p.settle();
  assert.equal(confirms.length, 1);
  assert.deepEqual(restarted, ["lead1"]);
  assert.equal(p.$("sandbox-bar").classList.contains("hidden"), true);
  assert.equal(p.$("sandbox-badge").classList.contains("hidden"), true);
});

test("in-chat Blocked by sandbox card and dialog Recent blocks support live allow, persist, folder allow, and ignore", async () => {
  const sbLead = { ...lead, sandboxMode: "standard", sandboxStale: false };
  const allows = [];
  const restarted = [];
  const confirms = [];
  let violations = [
    { at: "2026-12-26T10:00:01Z", kind: "network", target: "api.example.com:8443", reason: "blocked by proxy" },
    { at: "2026-12-26T10:00:02Z", kind: "network", target: "127.0.0.1:5432", reason: "loopback blocked" },
    { at: "2026-12-26T10:00:03Z", kind: "network", target: "metrics.internal", reason: "blocked by proxy" },
  ];
  let policy = { mode: "standard", denyRepoEnv: false, extraWrite: [], allowedPorts: [], allowedHosts: [] };
  const p = await boot({
    search: "?s=lead1",
    sessions: [sbLead],
    confirm: (q) => { confirms.push(q); return true; },
    routes: [
      [/^GET \/v1\/sessions$/, () => ({ sessions: [sbLead], sandboxGlobalOn: true })],
      [/^GET \/v1\/sessions\/lead1\/sandbox-violations$/, () => ({ violations })],
      [/^POST \/v1\/sessions\/lead1\/sandbox-allow$/, (body) => {
        allows.push(body);
        if (body.folder) {
          policy = { ...policy, extraWrite: [...policy.extraWrite, body.folder] };
          return { ok: true, allowed: body.folder, persisted: true, restartRequired: true };
        }
        if (body.port) {
          policy = { ...policy, allowedPorts: [...policy.allowedPorts, body.port] };
          return { ok: true, allowed: `127.0.0.1:${body.port}`, port: body.port, persisted: true, restartRequired: true };
        }
        if (body.persist) {
          policy = { ...policy, allowedHosts: [...policy.allowedHosts, body.host || body.domain] };
        }
        return { ok: true, allowed: body.host || body.domain, persisted: !!body.persist };
      }],
      [/^POST \/v1\/sessions\/lead1\/restart$/, () => { restarted.push("lead1"); return {}; }],
      [/^GET \/v1\/workspaces\/ws1\/sandbox$/, () => ({ policy, defaults: { mode: "standard", denyRepoEnv: false, extraWrite: [], allowedPorts: [], allowedHosts: [] }, globalOn: true, hostReady: true })],
      [/^PUT \/v1\/workspaces\/ws1\/sandbox$/, (body) => { policy = body; return { policy, defaults: { mode: "standard", denyRepoEnv: false, extraWrite: [], allowedPorts: [], allowedHosts: [] }, globalOn: true, hostReady: true }; }],
      ...capRoutes({}),
    ],
  });

  // Deliver a snapshot with a write-block tool error outside the repo.
  await p.frame(snapshot({
    messages: [{
      info: { id: "m1", role: "assistant", time: { created: 1700000000000 } },
      parts: [{ type: "tool", id: "p1", tool: "Bash", state: { status: "error", error: "open '/opt/data/out.txt': Read-only file system" } }],
    }],
  }));

  // In-chat card renders all 4 blocks (1 write + 3 network).
  const box = p.$("sandbox-blocks");
  assert.ok(box.querySelector(".sb-card"), "Blocked by sandbox card rendered");
  assert.equal(box.querySelectorAll(".sb-block-row").length, 4);

  // Click [Allow once] on api.example.com:8443.
  const findRow = (root, target) => root.querySelectorAll(".sb-block-row").find((r) => r.textContent.includes(target));
  const clickBtn = (row, label) => row.querySelectorAll("button").find((b) => b.textContent === label).click();

  clickBtn(findRow(box, "api.example.com:8443"), "Allow once");
  await p.settle();
  assert.deepEqual(allows[0], { host: "api.example.com:8443" });
  assert.equal(findRow(box, "api.example.com:8443"), undefined, "allowed row clears from card");

  // Click [Allow for this repo & restart] on 127.0.0.1:5432.
  clickBtn(findRow(box, "127.0.0.1:5432"), "Allow for this repo & restart");
  await p.settle();
  assert.deepEqual(allows[1], { port: 5432, persist: true });
  assert.deepEqual(restarted, ["lead1"]);

  // Click [Allow folder for this repo & restart] on /opt/data.
  clickBtn(findRow(box, "/opt/data"), "Allow folder for this repo & restart");
  await p.settle();
  assert.deepEqual(allows[2], { folder: "/opt/data" });
  assert.equal(restarted.length, 2);

  // Open the repo Sandbox dialog -> Recent blocks shows remaining metrics.internal.
  const repoBtn = p.$("tree").querySelectorAll("button").find((b) => b.textContent.includes("app"));
  repoBtn.oncontextmenu({ preventDefault() {}, clientX: 10, clientY: 10 });
  await p.settle();
  p.$("caps-menu").querySelectorAll("button").find((b) => b.textContent.startsWith("Sandbox:")).click();
  await p.settle();
  const sheet = p.$("sandbox-sheet");
  const dlgRow = findRow(sheet, "metrics.internal");
  assert.ok(dlgRow, "Recent blocks section in dialog shows remaining block");
  clickBtn(dlgRow, "Ignore");
  await p.settle();
  assert.equal(findRow(sheet, "metrics.internal"), undefined, "Ignore dismisses block from dialog and card");
});

const manyOpenCodeModels = [
  { value: "opencode/deepseek-v4.1-flash-free", name: "opencode/deepseek-v4.1-flash-free", model: "opencode/deepseek-v4.1-flash-free" },
  { value: "opencode/qwen-3-free", name: "opencode/qwen-3-free", model: "opencode/qwen-3-free" },
  ...Array.from({ length: 12 }, (_, i) => ({ value: `openai/gpt-5-${i}`, name: `openai/gpt-5-${i}`, model: `openai/gpt-5-${i}` })),
  { value: "openrouter/claude-sonnet", name: "openrouter/claude-sonnet", model: "openrouter/claude-sonnet" },
];

const threeSDKCatalog = [
  { id: "claude", name: "Claude", available: true },
  { id: "antigravity", name: "Antigravity", available: true, models: [{ value: "gemini-4-neon", name: "Gemini 4 Neon", model: "gemini-4-neon" }] },
  { id: "opencode", name: "OpenCode", available: true, version: "1.2.3", models: manyOpenCodeModels },
];

test("+ Co-worker modal supports OpenCode, suggests name 'opencode', filters >12 models, and submits sdk/model", async () => {
  const p = await boot({
    sessions: [lead],
    search: "?ws=ws1&tab=dashboard",
    routes: [[/^GET \/v1\/sdks$/, () => ({ sdks: threeSDKCatalog })]],
  });
  p.$("repo-tabs").querySelector("#add-coworker").click();
  await p.settle();
  const sheet = p.$("cw-sheet");
  const sdkSel = sheet.querySelector("#cw-sdk");
  const nameIn = sheet.querySelector("#cw-name");
  const modelFilter = sheet.querySelector("#cw-model-filter");
  const modelSel = sheet.querySelector("#cw-model");

  assert.deepEqual(sdkSel.querySelectorAll("option").map((o) => o.value), ["claude", "antigravity", "opencode"]);
  assert.equal(modelFilter.classList.contains("hidden"), true, "Antigravity (<=12 models) hides filter");

  // Switch Harness to OpenCode -> suggests "opencode", unhides filter, defaults to deepseek-v4.1-flash-free.
  sdkSel.value = "opencode";
  sdkSel.onchange();
  assert.equal(nameIn.value, "opencode");
  assert.equal(modelFilter.classList.contains("hidden"), false, ">12 OpenCode models shows filter");
  assert.equal(modelSel.value, "opencode/deepseek-v4.1-flash-free");
  assert.deepEqual(modelSel.querySelectorAll("optgroup").map((g) => g.label), ["opencode", "openai", "openrouter"]);

  // Filter to "openrouter" -> narrows options and selects matching model.
  modelFilter.value = "openrouter";
  modelFilter.oninput();
  assert.deepEqual(modelSel.querySelectorAll("option").map((o) => o.value), ["openrouter/claude-sonnet"]);
  assert.equal(modelSel.value, "openrouter/claude-sonnet");

  // Filter with no match -> shows disabled "No matching models".
  modelFilter.value = "no-such-model-xyz";
  modelFilter.oninput();
  assert.equal(modelSel.querySelectorAll("option")[0].textContent, "No matching models");
  assert.equal(modelSel.querySelectorAll("option")[0].disabled, true);

  // Clear filter -> restores default deepseek-v4.1-flash-free and submits.
  modelFilter.value = "deepseek";
  modelFilter.oninput();
  assert.equal(modelSel.value, "opencode/deepseek-v4.1-flash-free");
  sheet.querySelector("form").onsubmit({ preventDefault() {} });
  await p.settle();

  const post = p.posts().find((c) => c.url === "/v1/sessions");
  assert.ok(post);
  assert.deepEqual(post.body, {
    workspaceId: "ws1",
    cwd: "/p/app",
    kind: "coworker",
    name: "opencode",
    title: "opencode",
    sdk: "opencode",
    model: "opencode/deepseek-v4.1-flash-free",
  });
});

test("OpenCode session header shows OpenCode runtime, hides advisor, shows effort picker, and filters >12 models", async () => {
  const oc = { ...lead, id: "oc1", kind: "coworker", title: "opencode", sdk: "opencode", model: "opencode/deepseek-v4.1-flash-free", createdAt: 2 };
  const p = await boot({
    sessions: [lead, oc],
    search: "?s=oc1",
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: threeSDKCatalog })],
      [/^POST \/v1\/sessions\/oc1\/sdk$/, () => ({ ok: true })],
    ],
  });
  await p.frame(snapshot({
    info: {
      runtime: "opencode",
      opencodeVersion: "1.2.3",
      model: "opencode/deepseek-v4.1-flash-free",
      models: manyOpenCodeModels,
      permissionMode: "default",
    },
    messages: [
      { info: { id: "u1", role: "user" }, parts: [{ id: "u1.0", messageID: "u1", type: "text", text: "hi" }] },
      { info: { id: "a1", role: "assistant" }, parts: [{ id: "a1.0", messageID: "a1", type: "text", text: "hello" }] },
    ],
  }));

  assert.equal(p.$("side-version").textContent, "OpenCode 1.2.3");
  assert.equal(p.$("advisor-box").classList.contains("hidden"), true, "Claude advisor hidden on OpenCode");
  assert.equal(p.$("effort-box").classList.contains("hidden"), false, "effort picker shown on OpenCode");
  assert.deepEqual(p.$("effort").querySelectorAll("option").map((o) => o.value), ["", "low", "high", "max"]);
  assert.equal(p.$("sdk-box").classList.contains("hidden"), false);
  assert.equal(p.$("sdk").value, "opencode");
  assert.equal(p.$("model-filter").classList.contains("hidden"), false, ">12 models shows header filter");
  assert.equal(p.$("model-shown").textContent, "opencode/deepseek-v4.1-flash-free", "threadpill resolves shortLabel through optgroup");
  assert.match(p.$("blocks").querySelector(".who").textContent, /^OpenCode · app/);
  assert.match(p.$("hint").textContent, /if OpenCode is busy/);

  // Filter header model picker -> groups narrow to matching provider.
  p.$("model-filter").value = "qwen";
  p.$("model-filter").oninput();
  assert.deepEqual(p.$("model").querySelectorAll("option").map((o) => o.value), ["__ccmux_pick_model__", "opencode/qwen-3-free"]);
  assert.equal(p.$("model").value, "__ccmux_pick_model__", "filtered-out current model stays on placeholder so clicking sole match triggers onchange");
  p.$("model").value = "opencode/qwen-3-free";
  p.$("model").onchange({ target: { value: "opencode/qwen-3-free" } });
  await p.settle();
  const modelPost = p.posts().find((c) => c.url === "/v1/sessions/oc1/model");
  assert.deepEqual(modelPost.body, { model: "opencode/qwen-3-free" });

  // Switch SDK from OpenCode to Claude -> clears filter, hides filter (<=12 models), sends POST /sdk.
  p.$("sdk").value = "claude";
  p.$("sdk").onchange({ target: { value: "claude" } });
  await p.settle();
  const sdkPost = p.posts().find((c) => c.url === "/v1/sessions/oc1/sdk");
  assert.deepEqual(sdkPost.body, { sdk: "claude", model: "opus" });
  assert.equal(p.$("model-filter").classList.contains("hidden"), true, "Claude hides model filter");
  assert.equal(p.$("advisor-box").classList.contains("hidden"), false, "switching back to Claude shows advisor");
});

const customAccounts = [
  { name: "claude-max", kind: "claude", manualOnly: false },
  { name: "openrouter", kind: "openai", manualOnly: false },
  { name: "z.ai", kind: "openai", manualOnly: true },
  { name: "codex-acct", kind: "codex", manualOnly: false },
  { name: "meridian-acct", kind: "meridian", manualOnly: false },
];

const manyOpenRouterModels = [
  "anthropic/claude-sonnet-4",
  "deepseek/deepseek-r1",
  ...Array.from({ length: 12 }, (_, i) => `openai/gpt-5-${i}`),
];

test("+ Co-worker modal supports Claude custom accounts (OpenRouter /v1/models + filter, Z.ai 404 fallback + custom model)", async () => {
  const p = await boot({
    sessions: [lead],
    search: "?ws=ws1&tab=dashboard",
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: threeSDKCatalog })],
      [/^GET \/v1\/settings$/, () => ({ llmAccounts: customAccounts })],
      [/^GET \/v1\/llm\/accounts\/openrouter\/models$/, () => ({ models: manyOpenRouterModels })],
      [/^GET \/v1\/llm\/accounts\/z\.ai\/models$/, () => ({ fail: 404, error: "not found" })],
    ],
  });

  // 1. OpenRouter co-worker with >12 models + filter.
  p.$("repo-tabs").querySelector("#add-coworker").click();
  await p.settle();
  const sheet = p.$("cw-sheet");
  const sdkSel = sheet.querySelector("#cw-sdk");
  const acctField = sheet.querySelector("#cw-account-field");
  const acctSel = sheet.querySelector("#cw-account");
  const nameIn = sheet.querySelector("#cw-name");
  const modelFilter = sheet.querySelector("#cw-model-filter");
  const modelSel = sheet.querySelector("#cw-model");
  const modelCustom = sheet.querySelector("#cw-model-custom");

  // Initial SDK is Antigravity -> Account field hidden.
  assert.equal(sdkSel.value, "antigravity");
  assert.equal(acctField.classList.contains("hidden"), true, "Account hidden on Antigravity");

  // Switch Harness to Claude -> Account field shown, codex filtered out.
  sdkSel.value = "claude";
  sdkSel.onchange();
  assert.equal(acctField.classList.contains("hidden"), false, "Account shown on Claude");
  assert.deepEqual(acctSel.querySelectorAll("option").map((o) => [o.value, o.textContent]), [
    ["", "Default (Claude pool)"],
    ["claude-max", "claude-max (claude)"],
    ["openrouter", "openrouter (openai)"],
    ["z.ai", "z.ai (openai, manual)"],
  ]);
  assert.equal(modelCustom.classList.contains("hidden"), true, "custom model input hidden on Default pool");

  // Pick OpenRouter -> suggests name "openrouter", fetches models, shows filter & custom input.
  acctSel.value = "openrouter";
  acctSel.onchange();
  await p.settle();
  assert.equal(nameIn.value, "openrouter");
  assert.equal(modelCustom.classList.contains("hidden"), false, "custom model input shown on OpenRouter");
  assert.equal(modelFilter.classList.contains("hidden"), false, ">12 OpenRouter models shows filter");
  assert.equal(modelSel.value, "", "defaults to Provider default");

  modelFilter.value = "provider";
  modelFilter.oninput();
  assert.deepEqual(modelSel.querySelectorAll("option").map((o) => [o.value, o.textContent]), [["", "Provider default"]]);
  assert.equal(modelSel.value, "");

  modelFilter.value = "deepseek";
  modelFilter.oninput();
  assert.deepEqual(modelSel.querySelectorAll("option").map((o) => o.value), ["deepseek/deepseek-r1"]);
  assert.equal(modelSel.value, "deepseek/deepseek-r1");

  sheet.querySelector("form").onsubmit({ preventDefault() {} });
  await p.settle();
  const orPost = p.posts().find((c) => c.url === "/v1/sessions");
  assert.deepEqual(orPost.body, {
    workspaceId: "ws1",
    cwd: "/p/app",
    kind: "coworker",
    name: "openrouter",
    title: "openrouter",
    sdk: "claude",
    model: "deepseek/deepseek-r1",
    llmAccount: "openrouter",
  });

  // 2. Z.ai co-worker when /v1/models returns 404 -> falls back to Provider default or custom typed model.
  p.$("repo-tabs").querySelector("#add-coworker").click();
  await p.settle();
  const sdk2 = p.$("cw-sheet").querySelector("#cw-sdk");
  const acct2 = p.$("cw-sheet").querySelector("#cw-account");
  const name2 = p.$("cw-sheet").querySelector("#cw-name");
  const filter2 = p.$("cw-sheet").querySelector("#cw-model-filter");
  const model2 = p.$("cw-sheet").querySelector("#cw-model");
  const custom2 = p.$("cw-sheet").querySelector("#cw-model-custom");

  sdk2.value = "claude";
  sdk2.onchange();
  acct2.value = "z.ai";
  acct2.onchange();
  await p.settle();
  assert.equal(name2.value, "z.ai");
  assert.equal(filter2.classList.contains("hidden"), true, "404 leaves only Provider default, hiding filter");
  assert.deepEqual(model2.querySelectorAll("option").map((o) => [o.value, o.textContent]), [["", "Provider default"]]);
  assert.equal(custom2.classList.contains("hidden"), false, "custom model input available on Z.ai");
  custom2.value = "glm-4.7";
  p.$("cw-sheet").querySelector("form").onsubmit({ preventDefault() {} });
  await p.settle();

  const zaiPost = p.posts().filter((c) => c.url === "/v1/sessions")[1];
  assert.deepEqual(zaiPost.body, {
    workspaceId: "ws1",
    cwd: "/p/app",
    kind: "coworker",
    name: "z.ai",
    title: "z.ai",
    sdk: "claude",
    model: "glm-4.7",
    llmAccount: "z.ai",
  });
});

test("session header shows Account picker, hides Advisor on custom account, filters >12 models, and posts /account", async () => {
  const pinned = { ...lead, id: "or1", kind: "coworker", title: "openrouter", sdk: "claude", llmAccount: "openrouter", model: "deepseek/deepseek-r1", createdAt: 2 };
  const p = await boot({
    sessions: [lead, pinned],
    search: "?s=or1",
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: threeSDKCatalog })],
      [/^GET \/v1\/settings$/, () => ({ llmAccounts: customAccounts })],
      [/^GET \/v1\/llm\/accounts\/openrouter\/models$/, () => ({ models: manyOpenRouterModels })],
      [/^GET \/v1\/llm\/accounts\/z\.ai\/models$/, () => ({ fail: 404, error: "not found" })],
      [/^POST \/v1\/sessions\/or1\/account$/, () => ({ account: "z.ai", model: "", applies: "on the next restart" })],
      [/^POST \/v1\/sessions\/or1\/sdk$/, () => ({ ok: true })],
    ],
  });
  await p.frame(snapshot({ info: { model: "deepseek/deepseek-r1" } }));

  assert.equal(p.$("account-box").classList.contains("hidden"), false, "Account picker shown on Claude session");
  assert.equal(p.$("account").value, "openrouter");
  assert.equal(p.$("account-shown").textContent, "openrouter");
  assert.equal(p.$("advisor-box").classList.contains("hidden"), true, "Advisor hidden on openai account");
  assert.equal(p.$("model-filter").classList.contains("hidden"), false, ">12 OpenRouter models shows header filter");
  assert.equal(p.$("model").value, "deepseek/deepseek-r1");

  // Switch account to z.ai -> POST /v1/sessions/or1/account and show restart bar.
  p.$("account").value = "z.ai";
  p.$("account").onchange({ target: { value: "z.ai" } });
  await p.settle();
  const acctPost = p.posts().find((c) => c.url === "/v1/sessions/or1/account");
  assert.deepEqual(acctPost.body, { account: "z.ai", model: "" });
  assert.equal(p.$("model-bar").classList.contains("hidden"), false, "restart bar shown after account change");
  assert.equal(p.$("advisor-box").classList.contains("hidden"), true, "Advisor stays hidden on manualOnly z.ai account");

  // Switch SDK away from Claude -> hides #account-box.
  p.$("sdk").value = "antigravity";
  p.$("sdk").onchange({ target: { value: "antigravity" } });
  await p.settle();
  assert.equal(p.$("account-box").classList.contains("hidden"), true, "Account picker hidden on non-Claude SDK");
});

test("draft thread with custom account posts llmAccount with empty advisor and ignores model placeholder sentinel", async () => {
  const p = await boot({
    sessions: [lead],
    search: "?ws=ws1&new=thread",
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: threeSDKCatalog })],
      [/^GET \/v1\/settings$/, () => ({ llmAccounts: customAccounts })],
      [/^GET \/v1\/llm\/accounts\/openrouter\/models$/, () => ({ models: manyOpenRouterModels })],
      [/^POST \/v1\/threads$/, () => ({ thread: { id: 9 }, session: { ...lead, id: "t9", threadId: 9, llmAccount: "openrouter", model: "deepseek/deepseek-r1" } })],
      [/^POST \/v1\/sessions\/t9\/prompt$/, () => ({ id: "p1" })],
    ],
  });
  p.$("advisor").value = "opus";
  p.$("advisor").onchange({ target: { value: "opus" } });
  p.$("account").value = "openrouter";
  p.$("account").onchange({ target: { value: "openrouter" } });
  await p.settle();

  // Filter out current selection -> placeholder is a no-op if onchange fires with sentinel.
  p.$("model-filter").value = "deepseek";
  p.$("model-filter").oninput();
  assert.equal(p.$("model").value, "__ccmux_pick_model__");
  p.$("model").onchange({ target: { value: "__ccmux_pick_model__" } });
  p.$("model").value = "deepseek/deepseek-r1";
  p.$("model").onchange({ target: { value: "deepseek/deepseek-r1" } });

  p.$("input").value = "hello thread";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  const thPost = p.posts().find((c) => c.url === "/v1/threads");
  assert.deepEqual(thPost.body, { workspaceId: "ws1", llmAccount: "openrouter", model: "deepseek/deepseek-r1", advisor: "" });
});

test("ccmux-accounts-changed updates #account-box live, guards stale model fetches, and handles removal", async () => {
  const defaultOnly = [{ name: "sub", kind: "claude", manualOnly: false }];
  let currentAccounts = defaultOnly;
  let resolveStale = null;
  let modelFetches = 0;
  const p = await boot({
    sessions: [lead],
    search: "?s=" + lead.id,
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: threeSDKCatalog })],
      [/^GET \/v1\/settings$/, () => ({ llmAccounts: currentAccounts })],
      [/^GET \/v1\/llm\/accounts\/openrouter\/models$/, () => {
        modelFetches++;
        if (modelFetches === 1) return new Promise((r) => { resolveStale = r; });
        return { models: ["fresh/model-2"] };
      }],
      [new RegExp(`^POST /v1/sessions/${lead.id}/account$`), () => ({ account: "openrouter", model: "" })],
    ],
  });
  assert.equal(p.$("account-box").classList.contains("hidden"), true, "hidden when only default claude account exists");

  // Event carrying detail.accounts shows #account-box immediately without extra GET /v1/settings.
  p.doc.dispatchEvent({ type: "ccmux-accounts-changed", detail: { accounts: customAccounts } });
  await p.settle();
  assert.equal(p.$("account-box").classList.contains("hidden"), false, "account picker appears immediately");

  // Start a slow model fetch (#1), then fire ccmux-accounts-changed again -> starts fetch (#2) returning fresh/model-2.
  p.$("account").value = "openrouter";
  p.$("account").onchange({ target: { value: "openrouter" } });
  await p.settle();
  assert.equal(modelFetches, 1);

  currentAccounts = customAccounts;
  p.doc.dispatchEvent({ type: "ccmux-accounts-changed" });
  await p.settle();
  assert.equal(modelFetches, 2);
  // Now resolve the stale #1 fetch -> must NOT overwrite fresh/model-2.
  resolveStale({ models: ["stale/model-1"] });
  await p.settle();
  const modelVals = p.$("model").querySelectorAll("option").map((o) => o.value);
  assert.ok(modelVals.includes("fresh/model-2"));
  assert.ok(!modelVals.includes("stale/model-1"));

  // Removing custom accounts hides #account-box again when session is back on default.
  p.$("account").value = "";
  p.$("account").onchange({ target: { value: "" } });
  p.doc.dispatchEvent({ type: "ccmux-accounts-changed", detail: { accounts: defaultOnly } });
  await p.settle();
  assert.equal(p.$("account-box").classList.contains("hidden"), true, "hides again after last custom account removed");
});

const codexModels = [
  { value: "gpt-6-astra", name: "gpt-6-astra", model: "gpt-6-astra", efforts: ["low", "medium", "high", "xhigh", "ultra"] },
  { value: "gpt-6-sol", name: "gpt-6-sol", model: "gpt-6-sol", efforts: ["low", "medium", "high", "xhigh", "ultra"] },
  { value: "gpt-5.5", name: "gpt-5.5", model: "gpt-5.5", efforts: ["low", "medium", "high"] },
];

const fourSDKCatalog = [
  ...threeSDKCatalog,
  { id: "codex", name: "Codex", available: true, version: "0.42.0", models: codexModels },
];

test("+ Co-worker modal supports Codex, suggests name 'codex', hides account, and submits sdk/model", async () => {
  const p = await boot({
    sessions: [lead],
    search: "?ws=ws1&tab=dashboard",
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: fourSDKCatalog })],
      [/^GET \/v1\/settings$/, () => ({ llmAccounts: customAccounts })],
    ],
  });
  p.$("repo-tabs").querySelector("#add-coworker").click();
  await p.settle();
  const sheet = p.$("cw-sheet");
  const sdkSel = sheet.querySelector("#cw-sdk");
  const nameIn = sheet.querySelector("#cw-name");
  const acctField = sheet.querySelector("#cw-account-field");
  const modelFilter = sheet.querySelector("#cw-model-filter");
  const modelSel = sheet.querySelector("#cw-model");

  assert.deepEqual(sdkSel.querySelectorAll("option").map((o) => o.value), ["claude", "antigravity", "opencode", "codex"]);

  sdkSel.value = "codex";
  sdkSel.onchange();
  assert.equal(nameIn.value, "codex");
  assert.equal(acctField.classList.contains("hidden"), true, "Claude account picker hidden on Codex");
  assert.equal(modelFilter.classList.contains("hidden"), true, "<=12 Codex models hides filter");
  assert.equal(modelSel.value, "gpt-6-astra");

  modelSel.value = "gpt-6-sol";
  sheet.querySelector("form").onsubmit({ preventDefault() {} });
  await p.settle();

  const post = p.posts().find((c) => c.url === "/v1/sessions");
  assert.ok(post);
  assert.deepEqual(post.body, {
    workspaceId: "ws1",
    cwd: "/p/app",
    kind: "coworker",
    name: "codex",
    title: "codex",
    sdk: "codex",
    model: "gpt-6-sol",
  });
});

test("Codex session header shows Codex version, hides advisor/account, switches ultra effort, and live-hotswaps models", async () => {
  const cx = { ...lead, id: "cx1", kind: "coworker", title: "codex", sdk: "codex", model: "gpt-6-astra", createdAt: 2 };
  const p = await boot({
    sessions: [lead, cx],
    search: "?s=cx1",
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: fourSDKCatalog })],
      [/^GET \/v1\/settings$/, () => ({ llmAccounts: customAccounts })],
      [/^POST \/v1\/sessions\/cx1\/effort$/, () => ({ ok: true, applies: "now" })],
      [/^POST \/v1\/sessions\/cx1\/model$/, () => ({ ok: true, applies: "now" })],
    ],
  });
  await p.frame(snapshot({
    info: {
      runtime: "codex",
      codexVersion: "0.42.0",
      model: "gpt-6-astra",
      models: codexModels,
      permissionMode: "default",
    },
    messages: [
      { info: { id: "u1", role: "user" }, parts: [{ id: "u1.0", messageID: "u1", type: "text", text: "hi" }] },
      { info: { id: "a1", role: "assistant" }, parts: [{ id: "a1.0", messageID: "a1", type: "text", text: "hello from codex" }] },
    ],
  }));

  assert.equal(p.$("side-version").textContent, "Codex 0.42.0");
  assert.equal(p.$("advisor-box").classList.contains("hidden"), true, "Claude advisor hidden on Codex");
  assert.equal(p.$("account-box").classList.contains("hidden"), true, "Claude account hidden on Codex");
  assert.equal(p.$("sdk").value, "codex");
  assert.deepEqual(p.$("effort").querySelectorAll("option").map((o) => o.value), ["", "low", "medium", "high", "xhigh", "ultra"]);
  assert.match(p.$("blocks").querySelector(".who").textContent, /^Codex · app/);
  assert.match(p.$("hint").textContent, /if Codex is busy/);

  // Switch effort to ultra -> posts to /effort and updates closed pill label.
  p.$("effort").value = "ultra";
  p.$("effort").onchange({ target: { value: "ultra" } });
  await p.settle();
  const effPost = p.posts().find((c) => c.url === "/v1/sessions/cx1/effort");
  assert.deepEqual(effPost.body, { effort: "ultra" });
  assert.equal(p.$("effort-shown").textContent, "Ultra");

  // Live model hotswap (applies: "now") updates model without showing the restart bar.
  p.$("model").value = "gpt-6-sol";
  p.$("model").onchange({ target: { value: "gpt-6-sol" } });
  await p.settle();
  const modPost = p.posts().find((c) => c.url === "/v1/sessions/cx1/model");
  assert.deepEqual(modPost.body, { model: "gpt-6-sol" });
  assert.equal(p.$("model-bar").classList.contains("hidden"), true, "live hotswap skips restart bar");
  assert.equal(p.$("model-shown").textContent, "gpt-6-sol");
});

// --- what a repo owns, removing a repo, and a group's role agents ---

const pressIn = async (p, sheet, label, at = 0) => { sheet.querySelectorAll("button").filter((b) => b.textContent === label)[at].click(); await p.settle(); };
const openItem = async (p, box, label) => { itemNamed(box, label).click(); await p.settle(); };
const groupMenu = (p) => { p.$("tree").querySelector(".group-head .side-more").click(); return p.$("caps-menu"); };

test("What it owns shows the line, saves a typed one, and Use summary hands it back", async () => {
  const puts = [];
  const p = await boot({ routes: [
    [/^GET \/v1\/workspaces\/ws1\/owns$/, () => ({ auto: "API, database", manual: "API, auth", line: "API, auth" })],
    [/^PUT \/v1\/workspaces\/ws1\/owns$/, (body) => { puts.push(body); return { auto: "API, database", manual: body.manual, line: body.manual }; }],
  ] });
  const sheet = p.$("owns-sheet"), hidden = () => p.$("owns-overlay").classList.contains("hidden");
  await openItem(p, menuOf(p, "app"), "What it owns…");
  assert.deepEqual([sheet.querySelector(".own-line").value, sheet.querySelector(".own-auto").textContent], ["API, auth", "Summary: API, database"]);
  sheet.querySelector(".own-line").value = " API, billing ";
  await pressIn(p, sheet, "Save");
  assert.ok(hidden());
  await openItem(p, menuOf(p, "app"), "What it owns…");
  await pressIn(p, sheet, "Use summary");
  assert.deepEqual(puts, [{ manual: "API, billing" }, { manual: "" }]);
  assert.ok(hidden());
});

test("What it owns cannot be saved before it was read, and a refused save keeps what was typed", async () => {
  let read = { fail: 503, error: "owns lines are not configured on this daemon" };
  const p = await boot({ routes: [[/^GET \/v1\/workspaces\/ws1\/owns$/, () => read], [/^PUT \/v1\/workspaces\/ws1\/owns$/, () => ({ fail: 400, error: "keep it to one short line" })]] });
  const sheet = p.$("owns-sheet");
  const off = () => ["Save", "Use summary"].map((l) => sheet.querySelectorAll("button").find((b) => b.textContent === l).disabled);
  await openItem(p, menuOf(p, "app"), "What it owns…");
  assert.deepEqual(off(), [true, true]);
  assert.match(sheet.querySelector(".own-auto").textContent, /^Could not read/);
  assert.match(sheet.querySelector(".hn-error").textContent, /not configured/);
  read = [repo]; // another route's answer, with a 200
  await openItem(p, menuOf(p, "app"), "What it owns…");
  assert.deepEqual(off(), [true, true], "a 200 of another shape is no line");
  read = { auto: "", manual: "", line: "" };
  await openItem(p, menuOf(p, "app"), "What it owns…");
  sheet.querySelector(".own-line").value = "a very long line";
  await pressIn(p, sheet, "Save");
  assert.equal(sheet.querySelector(".own-line").value, "a very long line");
  assert.equal(sheet.querySelector(".hn-error").textContent, "keep it to one short line");
  assert.equal(p.$("owns-overlay").classList.contains("hidden"), false);
  p.doc.handlers.keydown({ key: "Escape", target: p.doc.body });
  assert.ok(p.$("owns-overlay").classList.contains("hidden"), "Escape closes it");
});

test("Remove repo is last and marked, asks first, and the page leaves the repo", async () => {
  const asked = [];
  let yes = false;
  const p = await boot({ sessions: [lead], search: "?s=lead1", confirm: (q) => { asked.push(q); return yes; },
    routes: [[/^DELETE \/v1\/workspaces\/ws1$/, () => { p.lists.workspaces.length = 0; p.lists.sessions = []; return { warning: "app was removed, but one of its sessions may still run: x" }; }]] });
  const dels = () => p.book.calls.filter((c) => c.method === "DELETE").map((c) => c.url);
  const items = menuOf(p, "app").querySelectorAll(".ctx-item");
  assert.deepEqual([items.at(-1).textContent, items.at(-1).className], ["Remove repo…", "ctx-item ctx-danger"]);
  items.at(-1).click();
  await p.settle();
  assert.deepEqual(dels(), [], "no is no");
  assert.match(asked[0], /The folder \/p\/app stays[^]*Ends its 1 session now, 1 of them running/);
  yes = true;
  await openItem(p, menuOf(p, "app"), "Remove repo…");
  assert.deepEqual(dels(), ["/v1/workspaces/ws1"]);
  assert.equal(p.book.pushed.at(-1), "/", "nothing of it is on screen any more");
  assert.match(p.$("tree").querySelector(".side-note").textContent, /^app was removed, but .* may still run/, "what was left of it is said, not as a failure");
});

test("a repo with work in it stays: the daemon's reason is shown, with no way to force it", async () => {
  const asked = [];
  const p = await boot({ confirm: (q) => { asked.push(q); return true; },
    routes: [[/^DELETE \/v1\/workspaces\/ws1/, () => ({ fail: 409, code: "repo-in-use", error: 'Unfinished tasks have a part in this repo: #7 "Export" (running). Finish or cancel them first.' })]] });
  await openItem(p, menuOf(p, "app"), "Remove repo…");
  assert.equal(asked.length, 1);
  assert.equal(p.book.calls.filter((c) => c.method === "DELETE").length, 1);
  assert.match(p.$("tree").querySelector(".side-note").textContent, /app was not removed\. Unfinished tasks .*#7/);
});

const bases = (over = {}) => ({ agents: [
  { name: "radar", icon: "📡", description: "Reads sources.", version: "1", state: "absent" },
  { name: "x-post", icon: "", description: "Posts.", version: "1", state: "running", workspace: "wsx", pane: "px", session: "sx", ...over },
] });
const withAgent = (over) => {
  const ws = { id: "wsx", name: "x-post", repoPath: "/w/agents/x-post", agent: "x-post" };
  return { workspaces: [repo, ws], sessions: [{ ...lead, id: "sx", kind: "agent", workspaceId: "wsx" }], ...over };
};

test("Role agents lists every base with its state here, and adds and removes one", async () => {
  const asked = [], posts = [];
  const p = await boot(withAgent({ confirm: (q) => { asked.push(q); return true; }, routes: [
    [/^GET \/v1\/windows\/w1\/agents$/, () => bases()],
    [/^POST \/v1\/windows\/w1\/agents\/radar$/, (body) => { posts.push(body); return { fail: 409, error: "agent concurrency cap reached (6 running)" }; }],
    [/^DELETE \/v1\/workspaces\/wsx$/, () => ({ fail: 409, error: "kim still has ChartLabs open — pass force=1 to archive anyway" })],
    [/^DELETE \/v1\/workspaces\/wsx\?force=1$/, () => ({})],
  ] }));
  await openItem(p, groupMenu(p), "Role agents…");
  const sheet = p.$("agents-sheet");
  assert.equal(sheet.querySelector(".sheet-title").textContent, "ChartLabs · role agents");
  assert.deepEqual(sheet.querySelectorAll(".mg-row").map((r) => [r.querySelector(".mg-title").textContent, r.querySelector(".mg-state").textContent, r.querySelectorAll("button").map((b) => b.textContent)]),
    [["📡 radar", "Not in this group", ["Add"]], ["x-post", "Running", ["Schedules…", "Remove"]]]);
  await pressIn(p, sheet, "Add");
  assert.deepEqual(posts, [{ prompt: "", createdBy: "Pat" }]);
  assert.match(sheet.querySelector(".hn-error").textContent, /radar was not added: agent concurrency cap/, "a refusal stays on screen over the list read again");
  assert.equal(sheet.querySelectorAll(".mg-row").length, 2);
  await pressIn(p, sheet, "Remove");
  assert.match(asked[0], /^Remove x-post from ChartLabs\?/);
  assert.equal(asked[1], "kim still has ChartLabs open.\n\nRemove x-post anyway?");
  assert.deepEqual(p.book.calls.filter((c) => c.method === "DELETE").map((c) => c.url), ["/v1/workspaces/wsx", "/v1/workspaces/wsx?force=1"], "its home goes; the agents route would only put it to sleep");
});

test("one broken base is named, never shown as no agents", async () => {
  let answer = { fail: 500, error: "agent x-watch: agent.json: unexpected end of JSON input" };
  const p = await boot({ routes: [[/^GET \/v1\/windows\/w1\/agents$/, () => answer]] });
  const sheet = p.$("agents-sheet");
  await openItem(p, groupMenu(p), "Role agents…");
  assert.match(sheet.querySelector(".hn-error").textContent, /Could not read the role agents: agent x-watch: agent\.json/);
  assert.equal(sheet.querySelector(".mg-line"), null);
  answer = { agents: [] };
  await openItem(p, groupMenu(p), "Role agents…");
  assert.match(sheet.querySelector(".mg-line").textContent, /^No role agents are defined/);
});

test("an agent's Schedules opens from its row, and pauses, resumes and removes one", async () => {
  let list = [{ id: 4, windowId: "w1", agent: "x-post", cron: "0 7 * * 1", prompt: "Weekly sweep.", paused: false, createdAt: 1, nextRunAt: 2, nextRun: "Mon 4 Jan 07:00 CET" }];
  const asked = [], posts = [];
  const p = await boot(withAgent({ confirm: (q) => { asked.push(q); return true; }, routes: [
    [/^GET \/v1\/windows\/w1\/agents\/x-post\/schedules$/, () => ({ schedules: list })],
    [/^POST \/v1\/windows\/w1\/agents\/x-post\/schedules$/, (body) => {
      posts.push(body);
      if (body.action === "resume") return { fail: 400, error: "that cron line never fires again; remove it" };
      list = body.action === "remove" ? [] : [{ ...list[0], paused: true, nextRun: "" }];
      return { message: "ok", schedules: list };
    }],
  ] }));
  p.$("tree").querySelector(".row.agent").oncontextmenu({ preventDefault() {}, clientX: 5, clientY: 5 });
  assert.deepEqual(p.$("caps-menu").querySelectorAll(".ctx-item").map((b) => b.textContent), ["Put to sleep", "End this session", "Schedules…"]);
  await openItem(p, p.$("caps-menu"), "Schedules…");
  const sheet = p.$("agents-sheet");
  const row = () => [".mg-title", ".mg-state", ".mg-about"].map((c) => sheet.querySelector(c).textContent);
  assert.deepEqual(row(), ["0 7 * * 1", "Next run Mon 4 Jan 07:00 CET", "Weekly sweep."]);
  await pressIn(p, sheet, "Pause");
  assert.equal(row()[1], "Paused");
  await pressIn(p, sheet, "Resume");
  assert.match(sheet.querySelector(".hn-error").textContent, /Schedule #4 was not changed: that cron line never fires/);
  await pressIn(p, sheet, "Remove");
  assert.deepEqual(asked, ["Remove schedule #4 (0 7 * * 1)?"]);
  assert.deepEqual(posts, [{ action: "pause", id: 4 }, { action: "resume", id: 4 }, { action: "remove", id: 4 }]);
  assert.equal(sheet.querySelector(".mg-line").textContent, 'No schedules. Ask x-post in the chat, e.g. "run this every Monday at 07:00".');
});

test("schedules that cannot be read say so, and lead back to the group's agents", async () => {
  const p = await boot(withAgent({ routes: [[/^GET \/v1\/windows\/w1\/agents$/, () => bases({ state: "asleep" })], [/^GET \/v1\/windows\/w1\/agents\/x-post\/schedules$/, () => ({ fail: 503, error: "schedules are not available on this daemon" })]] }));
  await openItem(p, groupMenu(p), "Role agents…");
  const sheet = p.$("agents-sheet");
  await pressIn(p, sheet, "Schedules…");
  assert.match(sheet.querySelector(".hn-error").textContent, /Could not read the schedules: schedules are not available/);
  assert.equal(sheet.querySelector(".mg-line"), null);
  await pressIn(p, sheet, "‹ Role agents");
  assert.equal(sheet.querySelectorAll(".mg-row").length, 2);
});

test("what went wrong with an agent is said above the sidebar when its dialog was closed meanwhile, and only then", async () => {
  let answer;
  const p = await boot(withAgent({ routes: [
    [/^GET \/v1\/windows\/w1\/agents$/, () => bases()],
    [/^DELETE \/v1\/workspaces\/wsx$/, () => new Promise((done) => { answer = done; })],
  ] }));
  const sheet = p.$("agents-sheet"), note = () => (p.$("tree").querySelector(".side-note") || {}).textContent;
  const run = async (close, said) => {
    await openItem(p, groupMenu(p), "Role agents…");
    await pressIn(p, sheet, "Remove");
    if (close) p.doc.handlers.keydown({ key: "Escape", target: p.doc.body });
    answer(said);
    await p.settle();
  };
  await run(false, { fail: 500, error: "session x did not stop" });
  assert.equal(note(), undefined, "an open dialog says it itself");
  assert.match(sheet.querySelector(".hn-error").textContent, /did not stop/);
  await run(true, {});
  assert.equal(note(), undefined, "a removal that worked has nothing to say");
  await run(true, { fail: 500, error: "session x did not stop" });
  assert.equal(note(), "x-post was not removed. session x did not stop");
  await run(true, { warning: "x-post was removed, but one of its sessions may still run" });
  assert.match(note(), /may still run/);
});

test("a What it owns save that fails after its dialog was closed is said above the sidebar", async () => {
  let answer;
  const p = await boot({ routes: [
    [/^GET \/v1\/workspaces\/ws1\/owns$/, () => ({ auto: "", manual: "", line: "" })],
    [/^PUT \/v1\/workspaces\/ws1\/owns$/, () => new Promise((done) => { answer = done; })],
  ] });
  const note = () => (p.$("tree").querySelector(".side-note") || {}).textContent;
  for (const [said, want] of [[{ auto: "", manual: "API", line: "API" }, undefined], [{ fail: 503, error: "db gone" }, "What the repo owns was not saved: db gone"]]) {
    await openItem(p, menuOf(p, "app"), "What it owns…");
    await pressIn(p, p.$("owns-sheet"), "Save");
    p.doc.handlers.keydown({ key: "Escape", target: p.doc.body });
    answer(said);
    await p.settle();
    assert.equal(note(), want);
  }
});

// --- "Waiting for you" (threadboardctl.js) ---

// boardPage is the page over sessions that wait, each {id, since, cards} or
// {id, since, read}: read is what its GET .../messages answers instead. Every
// session is a co-worker of its own pane in ws1 but for what it overrides.
async function boardPage(list, opts = {}) {
  const now = Date.now();
  const reads = new Map(list.map((s) => [s.id, s]));
  const sessions = list.map((s, i) => ({ ...lead, id: s.id, kind: "coworker", title: s.id, paneId: "p-" + s.id, createdAt: i, attention: "needs_input", attentionReason: "question", attentionSince: now - s.since * 60000, ...s.over }));
  const state = { asks: [], origin: "https://d.example.invalid", cannot: "", tasks: [], ...opts.state };
  const answers = [];
  const p = await boot({
    sessions, ...opts, routes: [
      ...(opts.routes || []),
      [/^GET \/v1\/sessions\/[^/]+\/messages\?tail=12$/, (_body, url) => { const s = reads.get(url.split("/")[3]); return s.read || { ...snapshot({ permissions: [], questions: [], messages: [{ info: { id: "a1", role: "assistant" }, parts: [{ id: "a1.0", type: "text", text: `words of ${s.id}` }] }], ...s.cards }), state: "running" }; }],
      [/^POST \/v1\/sessions\/[^/]+\/cards\//, (body) => { answers.push(body); return state.refuse ? { fail: 409, error: "that card is no longer waiting", ...state.refuse } : {}; }],
      [/^GET \/v1\/key-asks$/, () => ({ asks: state.asks, cannot: state.cannot, origin: state.origin })],
      [/^GET \/v1\/tasks\?/, () => (state.tasksDown ? { fail: 500, error: "db gone" } : { tasks: state.tasks, counts: {} })],
    ],
    globals: { location: { search: opts.search || "", protocol: "https:", host: "d", href: "", origin: "https://d.example.invalid" }, ...opts.globals },
  });
  const row = () => p.$("tree").querySelector(".side-wait");
  const tile = (id) => p.$("board").querySelectorAll(".wb-tile").find((t) => t.dataset.tile === "s" + id) || null;
  const feed = async (id, attention, since) => { p.book.sockets[0].onmessage({ data: JSON.stringify({ t: "attention", pane: "p-" + id, state: attention, reason: attention === "needs_input" ? "question" : "", since }) }); await p.settle(); await p.settle(); };
  const open = async () => { row().click(); await p.settle(); await p.settle(); };
  const order = () => p.$("board").querySelectorAll(".wb-tile").map((t) => t.dataset.tile.slice(1) + (t.classList.contains("gone") ? "!" : ""));
  const reading = (id) => p.book.calls.filter((c) => c.url === `/v1/sessions/${id}/messages?tail=12`).length;
  const cool = async () => { p.book.timers.filter((t) => t.ms === 600 || t.ms === 4000).forEach((t) => t.fn()); await p.settle(); };
  return { p, state, reads, answers, row, tile, feed, open, order, reading, cool, grid: () => p.$("board").querySelector(".wb-grid") };
}
const asking = (id, over) => ({ questions: [{ ...question, id, ...over }] });
const tap = (tile, label) => tile.querySelectorAll(".ac-q-opt").find((b) => b.querySelector(".ac-q-label").textContent === label).click();

test("the Waiting row is there only while something waits, and its board has the longest wait first", async () => {
  const b = await boardPage([{ id: "young", since: 3, cards: asking("q1") }, { id: "old", since: 40, cards: asking("q2") }, { id: "green", since: 90, over: { attention: "done", attentionReason: "finished" } }]);
  assert.equal(b.row().querySelector(".st-alert").textContent, "2");
  assert.equal(b.p.$("tree").children[0], b.row(), "the first thing in the sidebar");
  assert.equal(b.reading("old"), 0, "nothing is read before the board opens");
  await b.open();
  assert.deepEqual(b.order(), ["old", "young"], "finished is not waiting");
  assert.equal(b.p.$("title").textContent, "Waiting for you");
  assert.ok(b.p.$("page").classList.contains("view-mode") && !b.p.$("board").classList.contains("hidden"));
  const t = b.tile("old");
  assert.deepEqual([".wb-repo", ".wb-session", ".wb-wait"].map((c) => t.querySelector(c).textContent), ["app", "old", "40 min"]);
  assert.match(t.querySelector(".wb-context").textContent, /words of old/);
  assert.match(t.querySelector(".ask").textContent, /Red or blue\?/);
  assert.equal(b.p.book.sockets.length, 1, "no socket for a tile");
  await b.feed("old", "running", 0);
  await b.feed("young", "running", 0);
  assert.equal(b.row(), null, "hidden at zero");
  assert.deepEqual(b.order(), []);
  assert.equal(b.p.$("board").textContent, "Nothing waits for you.");
});

test("a tile's card is answered in place by its own name, and the tile leaves when the session goes on", async () => {
  const b = await boardPage([{ id: "one", since: 5, cards: asking("q1") }, { id: "two", since: 2, cards: asking("q2") }]);
  await b.open();
  b.reads.get("one").cards = {};
  tap(b.tile("one"), "Blue");
  await b.p.settle();
  await b.p.settle();
  assert.deepEqual(b.p.posts().map((c) => [c.url, c.body]), [["/v1/sessions/one/cards/q1", { kind: "question", answers: [["Blue"]] }]]);
  assert.equal(b.tile("one").querySelector(".ask"), null);
  assert.equal(b.tile("one").querySelector(".wb-say").textContent, "Answered.");
  await b.feed("one", "running", 0);
  assert.deepEqual(b.order(), ["two"]);
  b.tile("two").querySelector(".wb-open").click();
  await b.p.settle();
  assert.equal(b.p.book.pushed.pop(), "/?s=two", "its header opens the conversation");
  assert.ok(b.p.$("board").classList.contains("hidden"));
});

test("while someone types in a tile nothing moves and the words stay; let go, an answered one leaves", async () => {
  const b = await boardPage([{ id: "one", since: 9, cards: asking("q1") }, { id: "two", since: 5, cards: asking("q2") }, { id: "late", since: 1, over: { attention: "running", attentionSince: 0 }, cards: asking("q3") }]);
  await b.open();
  const box = b.tile("two").querySelector(".ac-q-custom");
  box.value = "half an ans";
  box.focus();
  await b.feed("one", "running", 0);
  await b.feed("late", "needs_input", Date.now() - 60 * 60000);
  assert.deepEqual(b.order(), ["one!", "two", "late"], "one stays in its place, the new one goes last");
  assert.ok(b.tile("one").querySelectorAll("button").filter((x) => x.classList.contains("ac-q-opt")).every((x) => x.disabled), "what is over cannot be pressed");
  assert.equal(b.tile("one").querySelector(".wb-say").textContent, "No longer waiting.");
  assert.equal(b.tile("two").querySelector(".ac-q-custom"), box, "the same box");
  b.p.doc.activeElement = null;
  b.grid().onfocusout();
  b.p.book.timers.pop().fn();
  await b.p.settle();
  assert.deepEqual(b.order(), ["late", "two"], "the order is the wait's again");
  assert.equal(b.tile("two").querySelector(".ac-q-custom").value, "half an ans", "and the words are still there");
});

test("a mouse over the board holds it still: a card that changed is locked, not swapped, until the mouse rests", async () => {
  const b = await boardPage([{ id: "one", since: 9, cards: asking("q1") }]);
  await b.open();
  b.grid().onpointermove();
  b.reads.get("one").cards = asking("q9");
  await b.feed("one", "needs_input", Date.now());
  const shown = () => b.tile("one").querySelectorAll(".ask").map((a) => a.dataset.card);
  assert.deepEqual(shown(), ["q1"]);
  tap(b.tile("one"), "Red");
  assert.equal(b.answers.length, 0, "a press on it goes nowhere, and never to the new card");
  await b.cool();
  assert.deepEqual(shown(), ["q9"]);
});

test("a card that was over for a moment while the board was held can be answered again", async () => {
  const b = await boardPage([{ id: "one", since: 9, cards: asking("q1") }]);
  await b.open();
  b.grid().onpointermove();
  await b.feed("one", "running", 0);
  assert.deepEqual(b.order(), ["one!"]);
  await b.feed("one", "needs_input", Date.now());
  tap(b.tile("one"), "Red");
  await b.p.settle();
  assert.equal(b.answers.length, 1);
});

test("a builder that is asleep shows its last words from disk, and no failure: its tile asks for no card", async () => {
  const tasks = [{ id: 7, windowId: "w1", title: "Ship it", status: "needs_you", note: "which one?", updatedAt: 5, parts: [{ repo: "app", repoPath: "/p/app", status: "needs_you", sessionId: "b1" }], moves: [] }];
  const b = await boardPage([{ id: "b1", since: 9, over: { state: "asleep", attention: "done" }, read: { ...snapshot(), state: "asleep" } }], { state: { tasks } });
  await b.open();
  assert.match(b.tile("b1").textContent, /which one\?.*hello there/);
  assert.equal(b.tile("b1").querySelector(".wb-say").textContent, "");
});

test("an answer to a card answered elsewhere is refused and said, until the person has read it", async () => {
  const b = await boardPage([{ id: "one", since: 9, cards: asking("q1") }], { state: { refuse: true } });
  await b.open();
  b.reads.get("one").cards = {};
  tap(b.tile("one"), "Red");
  await b.p.settle();
  await b.feed("one", "running", 0);
  assert.deepEqual(b.order(), ["one!"]);
  const say = b.tile("one").querySelector(".wb-say");
  assert.match(say.textContent, /^Not sent: that card is no longer waiting/);
  say.querySelector("button").click();
  await b.p.settle();
  assert.deepEqual(b.order(), []);
});

test("an answer that did not get through is said once, by its card while that waits and by the tile after", async () => {
  const b = await boardPage([{ id: "one", since: 9, cards: asking("q1") }, { id: "two", since: 5, cards: asking("q2") }], { state: { refuse: { fail: 502, error: "runner away" } } });
  await b.open();
  const says = (id) => b.tile(id).querySelector(".wb-say").textContent;
  tap(b.tile("one"), "Red");
  await b.p.settle();
  await b.p.settle();
  assert.match(b.tile("one").querySelector(".ask-error").textContent, /runner away/);
  assert.equal(says("one"), "", "not twice");
  await b.feed("one", "running", 0);
  await b.feed("two", "running", 0);
  assert.deepEqual(b.order(), ["one!"], "the tile with nothing unheard left");
  assert.match(says("one"), /^Not sent: runner away/);
});

test("two answers refused for the same reason are both told, and one OK is enough; another session's No stays", async () => {
  const two = { questions: [{ ...question, id: "q1" }, { ...question, id: "q2" }] };
  const b = await boardPage([{ id: "one", since: 9, cards: two }, { id: "other", since: 5, cards: asking("q3") }], { state: { refuse: true } });
  await b.open();
  const reds = b.tile("one").querySelectorAll(".ac-q-opt").filter((x) => /Red/.test(x.textContent));
  for (const s of ["one", "other"]) b.reads.get(s).cards = {};
  reds.forEach((x) => x.click());
  tap(b.tile("other"), "Red");
  await b.p.settle();
  await b.p.settle();
  for (const s of ["one", "other"]) await b.feed(s, "running", 0);
  assert.match(b.tile("one").querySelector(".wb-say").textContent, /^2 answers were not sent: that card is no longer waiting/);
  b.tile("one").querySelector(".wb-say button").click();
  await b.p.settle();
  assert.deepEqual(b.order(), ["other!"]);
  assert.equal(b.row().querySelector(".st-alert").textContent, "1");
});

test("a task's own tile that ends while the board is held says so, whatever became of a session's answer", async () => {
  const tasks = [{ id: 7, windowId: "w1", title: "Ship it", status: "merge_failed", note: "red", updatedAt: 5, parts: [{ repo: "app", repoPath: "/p/app", status: "ready" }], moves: [] }];
  const b = await boardPage([{ id: "one", since: 9, cards: asking("q1") }], { state: { tasks, refuse: true } });
  await b.open();
  tap(b.tile("one"), "Red");
  await b.p.settle();
  await b.p.settle();
  b.grid().onpointermove();
  b.state.tasks = [];
  b.p.book.sockets[0].onmessage({ data: JSON.stringify({ t: "tasks-changed" }) });
  await b.p.settle();
  await b.p.settle();
  assert.deepEqual(b.order(), ["7!", "one"]);
  assert.equal(b.p.$("board").querySelector(".wb-say").textContent, "No longer waiting.");
  assert.match(b.tile("one").textContent, /no longer waiting/, "the session's tile still tells its own");
});

test("a No that comes after the tile left or the board closed still reaches the person; a Yes leaves nothing", async () => {
  const waits = {};
  const late = [/^POST \/v1\/sessions\/[^/]+\/cards\//, (_body, url) => new Promise((done) => { waits[url.split("/")[3]] = done; })];
  const b = await boardPage([{ id: "one", since: 9, cards: asking("q1") }, { id: "two", since: 5, cards: asking("q2") }], { routes: [late] });
  await b.open();
  tap(b.tile("one"), "Red");
  tap(b.tile("two"), "Red");
  await b.p.settle();
  await b.feed("one", "running", 0);
  await b.feed("two", "running", 0);
  assert.equal(b.tile("one").querySelector(".wb-say").textContent, "Sending your answer…");
  assert.equal(b.row(), null, "on its way is nothing to do for a person");
  b.p.$("tree").querySelector(".row").click();
  await b.p.settle();
  waits.one({ fail: 502, error: "runner away" });
  waits.two({});
  await b.p.settle();
  await b.p.settle();
  assert.equal(b.row().querySelector(".st-alert").textContent, "1");
  await b.open();
  assert.deepEqual(b.order(), ["one!"]);
  const say = b.tile("one").querySelector(".wb-say");
  assert.match(say.textContent, /^Not sent: runner away/);
  say.querySelector("button").click();
  await b.p.settle();
  assert.equal(b.row(), null);
});

test("a session whose card cannot be read says so and never that nothing waits; its half-typed answer is kept", async () => {
  const b = await boardPage([{ id: "one", since: 9, read: { fail: 502, error: "runner away" } }, { id: "two", since: 8, read: { ...snapshot(), state: "starting" } }, { id: "three", since: 7 }, { id: "four", since: 6, cards: asking("q4") },
    { id: "five", since: 5, over: { state: "unknown" }, read: {} }]);
  await b.open();
  const says = (id) => b.tile(id).querySelector(".wb-say").textContent;
  assert.match(says("one"), /^Its card could not be read: runner away\./);
  assert.match(says("two"), /^Its card could not be read: the session is not answering now\./, "a conversation from disk holds no cards");
  assert.match(says("three"), /^It says it waits for you, but it has no open card\./);
  assert.match(says("five"), /^Its card could not be read/);
  assert.doesNotMatch(b.p.$("board").textContent, /Nothing waits/);
  b.reads.get("one").read = null;
  b.reads.get("one").cards = asking("q1");
  b.tile("one").querySelector(".wb-say button").click();
  await b.p.settle();
  await b.p.settle();
  assert.ok(b.tile("one").querySelector(".ask"), "Try again reads it");
  const box = b.tile("four").querySelector(".ac-q-custom");
  box.value = "typed";
  b.reads.get("four").read = { fail: 502, error: "runner away" };
  await b.feed("four", "needs_input", Date.now());
  assert.equal(b.tile("four").querySelector(".ac-q-custom").value, "typed");
  assert.match(says("four"), /could not be read/);
  b.reads.get("four").read = null;
  b.tile("four").querySelector(".wb-say button").click();
  await b.p.settle();
  await b.p.settle();
  assert.equal(b.tile("four").querySelector(".ac-q-custom").value, "typed", "and stays through Try again");
  assert.ok(b.tile("four").querySelectorAll(".ac-q-opt").every((x) => !x.disabled), "ready to press");
});

test("a board with a list it could not read says that, not that nothing waits", async () => {
  const b = await boardPage([{ id: "one", since: 9 }], { state: { tasksDown: true } });
  await b.open();
  await b.feed("one", "running", 0);
  assert.equal(b.p.$("board").textContent, "The task list could not be read: 500 db gone");
  assert.equal(b.row(), null);
  assert.equal(b.p.$("error-bar").textContent, "The task list could not be read: 500 db gone", "said without the board too, which has no row now");
  b.state.tasksDown = false;
  b.p.book.intervals.find((x) => x.ms === 20000).fn();
  await b.p.settle();
  await b.p.settle();
  assert.ok(b.p.$("error-bar").classList.contains("hidden"), "a read that works takes it down");
  assert.equal(b.p.$("board").textContent, "Nothing waits for you.");
});

test("a key ask is on its session's tile under its own rule: who may not answer here is told so", async () => {
  const b = await boardPage([{ id: "lead1", since: 9, over: { kind: "lead", title: "", attention: "running", attentionSince: 0 } }], { state: { asks: [keyAsk()], cannot: "this-machine" } });
  assert.equal(b.row().querySelector(".st-alert").textContent, "1");
  await b.open();
  const card = b.tile("lead1").querySelector(".key-ask");
  assert.match(card.textContent, /open ccmux on another device/);
  assert.equal(card.querySelectorAll("button").length, 0);
  b.state.asks = [];
  b.p.book.sockets[0].onmessage({ data: JSON.stringify({ t: "key-asks-changed" }) });
  await b.p.settle();
  await b.p.settle();
  assert.deepEqual(b.order(), [], "answered on another device, it leaves");
});

test("a key's Allow on the board goes the conversation's way, and one refused stays until read", async () => {
  const sent = [];
  const b = await boardPage([{ id: "lead1", since: 9, over: { kind: "lead", attention: "running" } }], { state: { asks: [keyAsk()] },
    routes: [[/^POST \/v1\/key-asks\/7$/, (body) => { sent.push(body); b.state.asks = []; return { fail: 409, error: "it has ended" }; }]] });
  await b.open();
  b.tile("lead1").querySelectorAll(".key-ask button").find((x) => x.textContent === "Allow once").click();
  await b.p.settle();
  await b.p.settle();
  assert.deepEqual(sent, [{ allow: true }]);
  assert.deepEqual(b.order(), ["lead1!"]);
  assert.match(b.tile("lead1").textContent, /Not sent: it has ended/);
  b.tile("lead1").querySelectorAll(".key-ask button").find((x) => x.textContent === "OK").click();
  await b.p.settle();
  assert.deepEqual(b.order(), []);
});

test("a task that needs a person has a tile, and a page opened for one group counts only its own", async () => {
  const windows = [{ id: "w1", name: "One", workspaceIds: ["ws1"] }, { id: "w2", name: "Two", workspaceIds: ["ws2"] }];
  const workspaces = [repo, { ...repo, id: "ws2", name: "blog", repoPath: "/p/blog" }];
  const tasks = [{ id: 7, windowId: "w2", title: "Ship it", status: "merge_failed", note: "checks are red", updatedAt: 5, parts: [{ repo: "blog", repoPath: "/p/blog", status: "ready" }], moves: [] }];
  const list = [{ id: "here", since: 9, cards: asking("q1") }, { id: "there", since: 8, over: { workspaceId: "ws2" }, cards: asking("q2") }];
  const all = await boardPage(list, { windows, workspaces, state: { tasks } });
  assert.equal(all.row().querySelector(".st-alert").textContent, "3");
  await all.open();
  const t = all.p.$("board").querySelectorAll(".wb-tile").find((x) => x.dataset.tile === "t7");
  assert.match(t.textContent, /blog.*Task #7.*Ship it.*Merge failed.*checks are red/);
  t.querySelector(".wb-open").click();
  await all.p.settle();
  assert.equal(all.p.$("title").textContent, "Tasks");
  assert.ok(all.p.$("board").classList.contains("hidden"), "one view at a time");
  const alone = await boardPage(list, { windows, workspaces, state: { tasks }, search: "?g=w1" });
  assert.equal(alone.row().querySelector(".st-alert").textContent, "1");
  await alone.open();
  assert.deepEqual(alone.order(), ["here"]);
});

// --- a group's "Messages…" (threadpeersctl.js) ---

test("a group's Messages shows its history and live words, by the sidebar's names, as text and never as markup", async () => {
  const two = { ...lead, id: "t2", kind: "coworker", name: "app-review", title: "Review", createdAt: 2 };
  const history = [{ id: 1, from_id: "x", from_name: "app-s-lead1", to_id: "y", to_name: "app-review", text: "**look** at <img src=x onerror=alert(1)>", sent_at: new Date().toISOString() }];
  const asked = [];
  const p = await boot({ sessions: [lead, two], search: "?s=lead1", routes: [
    [/^GET \/v1\/peers\/viewer$/, () => ({ bus: "", token: "" })], [/^GET \/v1\/peers\/messages\?/, (_body, url) => { asked.push(url); return history; }],
  ] });
  await openItem(p, groupMenu(p), "Messages…");
  await p.settle();
  await p.settle();
  assert.equal(p.$("title").textContent, "Messages");
  assert.equal(asked[0], "/v1/peers/messages?group=ChartLabs&limit=200", "the bus knows a group by its name");
  const rows = () => p.$("messages").querySelectorAll(".pm");
  assert.deepEqual([".pm-from", ".pm-to"].map((c) => rows()[0].querySelector(c).textContent), ["app", "to app · Review"]);
  assert.match(rows()[0].querySelector(".md").textContent, /^look at <img src=x/);
  assert.equal(rows()[0].querySelector("img"), null);
  const sock = p.book.sockets.find((s) => s.url.includes("/v1/peers/ws"));
  assert.equal(sock.url, "ws://d/v1/peers/ws?mode=listen&group=ChartLabs");
  sock.onmessage({ data: JSON.stringify({ type: "message", seq: 2, from_id: "z", from_name: "elsewhere", to_id: "x", to_name: "app-s-lead1", text: "hi", sent_at: "" }) });
  await p.settle();
  assert.deepEqual(rows().map((r) => r.querySelector(".pm-from").textContent), ["app", "elsewhere"]);
  assert.equal(p.posts().length, 0, "a viewer sends nothing");
  assert.equal(p.$("messages").querySelectorAll("textarea").length + p.$("messages").querySelectorAll("input").length, 0);
  p.$("tree").querySelector(".row").click();
  await p.settle();
  assert.ok(sock.closed && p.$("messages").classList.contains("hidden"), "picking a repo ends it");
});

test("messages that cannot be read say so, not that there are none", async () => {
  const p = await boot({ sessions: [lead], routes: [[/^GET \/v1\/peers\/messages\?/, () => ({})]] });
  await openItem(p, groupMenu(p), "Messages…");
  await p.settle();
  await p.settle();
  assert.match(p.$("messages").textContent, /can't read the reply/);
  assert.ok(!p.book.sockets.some((s) => s.url.includes("/v1/peers/ws")), "and no live rows hide it");
});

// --- a repo's dev server ---

// The daemon's answers, as GET and POST /v1/workspaces/{id}/dev-server
// give them (devserver.Status).
const devStopped = { state: "stopped", command: "npm run dev", source: "package.json dev script", wanted: false };
const devStarting = { state: "starting", command: "npm run dev", source: "package.json dev script", wanted: true, since: 1, last: { action: "start", by: "Pat", kind: "person", at: Date.now() - 1000 } };
const devRunning = { ...devStarting, state: "running", ports: [3000] };
const devFailed = { state: "failed", command: "npm run dev", exitCode: 1, result: "exit-code", tail: ["> next dev", "Error: boom"], wanted: true, last: { action: "restart", by: "app-agy", kind: "session", at: Date.now() - 1000 } };
const devRepo = { ...repo, hostnames: [{ name: "app", port: 3000, url: "https://app.example.invalid", listening: false }] };

test("the Dashboard's Dev server line shows the daemon's state, starts it, and follows the feed", async () => {
  let state = devStopped;
  const posts = [];
  const p = await boot({ workspaces: [devRepo], search: "?ws=ws1&tab=dashboard", routes: [
    [/^GET \/v1\/workspaces\/ws1\/dev-server$/, () => state],
    [/^POST \/v1\/workspaces\/ws1\/dev-server\?user=/, (body, url) => { posts.push([url, body]); state = devStarting; return { message: "Started app's dev server (npm run dev)", devServer: devStarting }; }],
  ] });
  const line = () => p.$("repo-dash").querySelector(".dash-dev");
  const text = (cls) => (line().querySelector(cls) || { textContent: "" }).textContent;
  const buttons = () => line().querySelectorAll(".dev-acts .dash-btn").map((b) => b.textContent);
  assert.equal(text(".dev-title"), "Dev server");
  assert.equal(text(".dev-state"), "Stopped");
  assert.equal(text(".dev-cmd"), "npm run dev");
  assert.deepEqual(buttons(), ["Start", "Log"]);
  const reads = () => p.book.calls.filter((c) => c.method === "GET" && c.url === "/v1/workspaces/ws1/dev-server").length;
  assert.equal(reads(), 1, "the state is read once, not at every draw");

  line().querySelectorAll(".dev-acts .dash-btn")[0].click();
  await p.settle();
  assert.deepEqual(posts, [["/v1/workspaces/ws1/dev-server?user=Pat", { action: "start" }]], "the action and nothing else, under the person's name");
  assert.equal(text(".dev-state"), "Starting…");
  assert.match(text(".dev-sub"), /^Started by Pat · just now/);
  assert.deepEqual(buttons(), ["Restart", "Stop", "Log"]);
  assert.equal(reads(), 1, "the answer to the action is the new state");

  // The daemon says the repo changed: the lists are read again, and the
  // line with them. Its port is now the hostname that leads there.
  state = devRunning;
  p.lists.workspaces = [{ ...devRepo, devServer: { state: "running", ports: [3000], wanted: true }, hostnames: [{ ...devRepo.hostnames[0], listening: true }] }];
  p.book.sockets.find((s) => s.url.includes("/v1/events")).onmessage({ data: JSON.stringify({ t: "workspace-status", workspace: "ws1" }) });
  p.book.timers.filter((t) => t.ms === 250).pop().fn();
  await p.settle();
  assert.equal(reads(), 2);
  assert.equal(text(".dev-state"), "Running");
  const place = line().querySelector("a.dev-place");
  assert.deepEqual([place.textContent, place.href, place.target], ["app : 3000", "https://app.example.invalid", "_blank"]);

  // A crash: the exit code and its last lines, who restarted it last, and
  // Start again. Nothing restarts it by itself.
  state = devFailed;
  p.lists.workspaces = [{ ...devRepo, devServer: { state: "failed", exitCode: 1, wanted: true } }];
  p.book.sockets.find((s) => s.url.includes("/v1/events")).onmessage({ data: JSON.stringify({ t: "workspace-status", workspace: "ws1" }) });
  p.book.timers.filter((t) => t.ms === 250).pop().fn();
  await p.settle();
  assert.equal(text(".dev-state"), "Failed (exit 1)");
  assert.equal(text(".dev-tail"), "> next dev\nError: boom");
  assert.match(text(".dev-sub"), /^Restarted by session app-agy/);
  assert.deepEqual(buttons(), ["Start again", "Log"]);
  assert.equal(posts.length, 1, "a crashed server is not started again by the page");
});

test("a refused start says why on the line, and a repo with no command links to where it is set", async () => {
  const p = await boot({ workspaces: [devRepo], search: "?ws=ws1&tab=dashboard", routes: [
    [/^GET \/v1\/workspaces\/ws1\/dev-server$/, () => devStopped],
    [/^POST \/v1\/workspaces\/ws1\/dev-server/, () => ({ fail: 409, code: "port-held", error: "app's dev server is already running in app-codex (port 3000). ccmux starts no second one." })],
  ] });
  const line = () => p.$("repo-dash").querySelector(".dash-dev");
  line().querySelectorAll(".dev-acts .dash-btn")[0].click();
  await p.settle();
  assert.equal(line().querySelector(".dash-err").textContent, "app's dev server is already running in app-codex (port 3000). ccmux starts no second one.");
  assert.equal(line().querySelector(".dev-state").textContent, "Stopped", "a refusal changes nothing");

  // The usual answer in these tests: no command saved or found.
  let noneState = { state: "stopped", wanted: false, why: "No dev command: none is saved and none was found in the repo's files." };
  const none = await boot({ workspaces: [devRepo], search: "?ws=ws1&tab=dashboard", routes: [
    [/^GET \/v1\/workspaces\/ws1\/dev-server$/, () => noneState],
    [/^POST \/v1\/workspaces\/ws1\/dev-server\?user=/, () => ({
      asking: true,
      sessionId: "lead1",
      message: "No dev command set yet. Asked app's main session to find it and start the server.",
      devServer: noneState,
    })],
  ] });
  const bare = none.$("repo-dash").querySelector(".dash-dev");
  assert.deepEqual(bare.querySelectorAll(".dev-acts .dash-btn").map((b) => b.textContent), ["Start", "Set a command…", "Log"]);
  assert.match(bare.querySelector(".dev-sub").textContent, /No dev command/);
  // Clicking Start when no command exists shows the non-error asking line.
  bare.querySelectorAll(".dev-acts .dash-btn")[0].click();
  await none.settle();
  assert.equal(bare.querySelector(".dash-err"), null, "auto-ask is not a red error");
  assert.match(bare.querySelector(".dev-ask").textContent, /Asked app's main session/);
  assert.ok(bare.querySelector(".dev-ask .dash-btn"), "offers link to open main session");
  // A subsequent status read error must still show v.note rather than being masked by askMsg.
  noneState = { fail: 500, error: "daemon busy" };
  none.lists.workspaces = [{ ...devRepo, devCommand: " " }];
  none.book.sockets.find((s) => s.url.includes("/v1/events")).onmessage({ data: JSON.stringify({ t: "workspace-status", workspace: "ws1" }) });
  none.book.timers.filter((t) => t.ms === 250).pop().fn();
  await none.settle();
  assert.match(bare.querySelector(".dev-sub").textContent, /daemon busy/, "read error is not masked by askMsg");
  assert.ok(bare.querySelector(".dev-ask"), "ask banner survives transient read error");
  // Once the server starts running, .dev-ask clears automatically.
  noneState = devRunning;
  none.lists.workspaces = [{ ...devRepo, devCommand: "pnpm dev", devServer: { state: "running", ports: [3000], wanted: true } }];
  none.book.sockets.find((s) => s.url.includes("/v1/events")).onmessage({ data: JSON.stringify({ t: "workspace-status", workspace: "ws1" }) });
  none.book.timers.filter((t) => t.ms === 250).pop().fn();
  await none.settle();
  assert.equal(bare.querySelector(".dev-ask"), null, "ask banner clears once dev server is running");
  // Re-test Set a command… and Open main session wiring on a fresh bare dashboard.
  const none2 = await boot({ workspaces: [devRepo], sessions: [lead], search: "?ws=ws1&tab=dashboard", routes: [
    [/^POST \/v1\/workspaces\/ws1\/dev-server\?user=/, () => ({
      asking: true,
      sessionId: "lead1",
      message: "No dev command set yet. Asked app's main session to find it and start the server.",
    })],
  ] });
  const bare2 = none2.$("repo-dash").querySelector(".dash-dev");
  bare2.querySelectorAll(".dev-acts .dash-btn")[1].click();
  await none2.settle();
  assert.ok(!none2.$("hosts-overlay").classList.contains("hidden"), "the command is set in the Hostnames dialog");
  assert.equal(none2.$("hosts-sheet").querySelector(".sheet-title").textContent, "app · hostnames");
  none2.$("hosts-overlay").classList.add("hidden");
  bare2.querySelectorAll(".dev-acts .dash-btn")[0].click();
  await none2.settle();
  bare2.querySelector(".dev-ask .dash-btn").click();
  await none2.settle();
  assert.equal(none2.book.pushed.at(-1), "/?s=lead1", "Open main session navigates to lead1");

  // Off-dashboard right-click Start dev server surfaces the 202 asking notice in the sidebar note.
  const off = await boot({ workspaces: [devRepo], sessions: [lead], search: "?session=lead1", routes: [
    [/^POST \/v1\/workspaces\/ws1\/dev-server\?user=/, () => ({
      asking: true,
      sessionId: "lead1",
      message: "No dev command set yet. Asked app's main session to find it and start the server.",
    })],
  ] });
  itemNamed(menuOf(off, "app"), "Start dev server").click();
  await off.settle();
  assert.match(sideNote(off), /Asked app's main session/, "off-dashboard auto-ask surfaces feedback");
});

test("a dev server state that cannot be read is not drawn as stopped, and is read again", async () => {
  let down = true;
  const p = await boot({ workspaces: [devRepo], search: "?ws=ws1&tab=dashboard", routes: [
    [/^GET \/v1\/workspaces\/ws1\/dev-server$/, () => (down ? { fail: 500, error: "database is locked" } : devRunning)],
  ] });
  const line = () => p.$("repo-dash").querySelector(".dash-dev");
  assert.equal(line().querySelector(".dev-state").textContent, "Could not be read");
  assert.match(line().querySelector(".dev-sub").textContent, /database is locked/);
  assert.deepEqual(line().querySelectorAll(".dev-acts .dash-btn").map((b) => b.textContent), []);
  const reads = () => p.book.calls.filter((c) => c.method === "GET" && c.url === "/v1/workspaces/ws1/dev-server").length;
  const retries = () => p.book.timers.filter((t) => t.ms === 5000);
  assert.equal(retries().length, 1, "one retry is waiting, however often the page draws");
  // Still down: it asks again, once, and waits again.
  retries().pop().fn();
  await p.settle();
  assert.equal(reads(), 2);
  assert.equal(line().querySelector(".dev-state").textContent, "Could not be read");
  // The daemon answers: the line is right, and nothing asks any more.
  down = false;
  retries().pop().fn();
  await p.settle();
  assert.equal(line().querySelector(".dev-state").textContent, "Running");
  const after = retries().length;
  await p.settle();
  assert.equal(retries().length, after, "a state that was read is not asked for again");
  assert.equal(reads(), 3);
});

test("Log opens the end of the dev server's output and reads it again while open", async () => {
  let lines = ["ready on 3000"];
  const p = await boot({ workspaces: [devRepo], search: "?ws=ws1&tab=dashboard", routes: [
    [/^GET \/v1\/workspaces\/ws1\/dev-server$/, () => devRunning],
    [/^GET \/v1\/workspaces\/ws1\/dev-server\/log\?lines=300$/, () => ({ lines })],
  ] });
  const btn = p.$("repo-dash").querySelectorAll(".dev-acts .dash-btn").find((b) => b.textContent === "Log");
  btn.click();
  await p.settle();
  assert.ok(!p.$("devlog-overlay").classList.contains("hidden"));
  const sheet = p.$("devlog-sheet");
  assert.equal(sheet.querySelector(".sheet-title").textContent, "app · dev server log");
  assert.equal(sheet.querySelector(".dev-log").textContent, "ready on 3000");
  lines = ["ready on 3000", "GET / 200"];
  p.book.timers.filter((t) => t.ms === 2000).pop().fn();
  await p.settle();
  assert.equal(sheet.querySelector(".dev-log").textContent, "ready on 3000\nGET / 200");
  const logReads = () => p.book.calls.filter((c) => c.url.includes("/dev-server/log")).length;
  const before = logReads();
  sheet.querySelector(".sheet-close").click();
  assert.ok(p.$("devlog-overlay").classList.contains("hidden"));
  p.book.timers.filter((t) => t.ms === 2000).pop().fn();
  await p.settle();
  assert.equal(logReads(), before, "a closed log is not read again");
});

test("a repo's menu starts its dev server, and offers Stop while one is on", async () => {
  const posts = [];
  const routes = [[/^POST \/v1\/workspaces\/ws1\/dev-server\?user=/, (body) => { posts.push(body); return { message: "ok", devServer: devStarting }; }]];
  const off = await boot({ workspaces: [devRepo], routes });
  itemNamed(menuOf(off, "app"), "Start dev server").click();
  await off.settle();
  assert.deepEqual(posts, [{ action: "start" }]);
  assert.equal(itemNamed(menuOf(off, "app"), "Stop dev server"), undefined);

  const on = await boot({ workspaces: [{ ...devRepo, devServer: { state: "running", ports: [3000], wanted: true } }], routes });
  const box = menuOf(on, "app");
  assert.equal(itemNamed(box, "Start dev server"), undefined);
  itemNamed(box, "Stop dev server").click();
  await on.settle();
  assert.deepEqual(posts, [{ action: "start" }, { action: "stop" }]);

  // A refusal from the menu is said above the sidebar: the line is not on screen.
  const refused = await boot({ workspaces: [devRepo], sessions: [lead], search: "?session=lead1", routes: [
    [/^POST \/v1\/workspaces\/ws1\/dev-server/, () => ({ fail: 409, code: "no-command", error: "app has no dev command: none is saved and none was found in the repo's files." })],
  ] });
  itemNamed(menuOf(refused, "app"), "Start dev server").click();
  await refused.settle();
  assert.match(sideNote(refused), /app has no dev command/);
});

test("the Hostnames dialog sets the dev command, and leaves it out of a save that did not change it", async () => {
  const saved = [];
  const ws = { ...devRepo, devCommand: "make dev" };
  const p = await boot({ workspaces: [ws], routes: [
    [/^GET \/v1\/workspaces\/ws1\/port-suggestions$/, () => ({ listening: [], suggestions: [], devCommand: "make dev", devCommandSource: "workspace setting", detectedCommand: "npm run dev" })],
    [/^PUT \/v1\/workspaces\/ws1\/hostnames$/, (body) => { saved.push(body); return {}; }],
  ] });
  const open = async () => { itemNamed(menuOf(p, "app"), "Hostnames…").click(); await p.settle(); return p.$("hosts-sheet"); };
  let sheet = await open();
  const input = () => sheet.querySelector(".hn-cmd");
  assert.deepEqual([input().value, input().placeholder], ["make dev", "npm run dev"]);
  sheet.querySelector(".hn-actions .primary").click();
  await p.settle();
  assert.deepEqual(saved.pop(), { hostnames: [{ name: "app", port: 3000 }] }, "untouched: left out, which keeps the saved one");

  sheet = await open();
  input().value = "  pnpm dev  ";
  input().oninput();
  sheet.querySelector(".hn-actions .primary").click();
  await p.settle();
  assert.deepEqual(saved.pop(), { hostnames: [{ name: "app", port: 3000 }], devCommand: "pnpm dev" });

  sheet = await open();
  input().value = "";
  input().oninput();
  sheet.querySelector(".hn-actions .primary").click();
  await p.settle();
  assert.deepEqual(saved.pop(), { hostnames: [{ name: "app", port: 3000 }], devCommand: "" }, "emptied: back to the one found in the repo's files");

  // A repo with none saved says what its files give.
  const bare = await boot({ workspaces: [devRepo], routes: [
    [/^GET \/v1\/workspaces\/ws1\/port-suggestions$/, () => ({ listening: [], suggestions: [], devCommand: "npm run dev", detectedCommand: "npm run dev" })],
  ] });
  itemNamed(menuOf(bare, "app"), "Hostnames…").click();
  await bare.settle();
  assert.equal(bare.$("hosts-sheet").querySelector(".hn-cmd").value, "");
  assert.match(bare.$("hosts-sheet").querySelector(".hn-cmd-hint").textContent, /found in the repo's files: npm run dev/);
});

test("defaultSessionSdk syncs Main draft tab, respects explicit Claude override, and updates live on ccmux-default-sdk-changed", async () => {
  const sdks = [
    { id: "claude", name: "Claude", available: true },
    { id: "antigravity", name: "Antigravity", available: true, models: [{ value: "gemini-4-neon", name: "Gemini 4 Neon", model: "gemini-4-neon" }] },
    { id: "codex", name: "Codex", available: true, models: [{ value: "gpt-6-astra", name: "GPT-6-Astra", model: "gpt-6-astra" }] },
  ];
  const p = await boot({
    search: "?ws=ws1&new=lead",
    routes: [
      [/^GET \/v1\/settings$/, () => ({ defaultSessionSdk: "antigravity", llmAccounts: [] })],
      [/^GET \/v1\/sdks$/, () => ({ sdks })],
    ],
  });
  const leadTab = () => p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "lead-draft");
  assert.match(leadTab().textContent, /Main/);
  assert.match(leadTab().textContent, /agy/);

  // Live settings change updates the untouched draft tab tag.
  p.doc.dispatchEvent({ type: "ccmux-default-sdk-changed", detail: { sdk: "codex" } });
  await p.settle();
  assert.match(leadTab().textContent, /codex/);

  // Reset back to antigravity via event and send a message -> creates lead with sdk: "antigravity".
  p.doc.dispatchEvent({ type: "ccmux-default-sdk-changed", detail: { sdk: "antigravity" } });
  await p.settle();
  p.$("input").value = "Hello from agy lead";
  p.$("composer").onsubmit({ preventDefault() {} });
  await p.settle();
  const createCall = p.posts().find((c) => c.url === "/v1/sessions");
  assert.equal(createCall.body.kind, "lead");
  assert.equal(createCall.body.sdk, "antigravity");

  // Explicitly picking Claude on a draft sends sdk: "claude" even when defaultSessionSdk is "antigravity".
  const p2 = await boot({
    search: "?ws=ws1&new=lead",
    routes: [
      [/^GET \/v1\/settings$/, () => ({ defaultSessionSdk: "antigravity", llmAccounts: [] })],
      [/^GET \/v1\/sdks$/, () => ({ sdks })],
    ],
  });
  p2.$("sdk").value = "claude";
  p2.$("sdk").onchange({ target: p2.$("sdk") });
  await p2.settle();
  p2.$("input").value = "Hello from explicit Claude lead";
  p2.$("composer").onsubmit({ preventDefault() {} });
  await p2.settle();
  const overrideCall = p2.posts().find((c) => c.url === "/v1/sessions");
  assert.equal(overrideCall.body.kind, "lead");
  assert.equal(overrideCall.body.sdk, "claude");
});

test("Rename is enabled for main (lead) sessions, updates tab and header meta, and stays hidden for role agents", async () => {
  const renamed = [];
  const p = await boot({
    sessions: [lead],
    search: "?s=lead1",
    prompt: () => "Architect",
    routes: [
      [/^POST \/v1\/sessions\/lead1\/title$/, (body) => { renamed.push(body); return { title: body.title }; }],
    ],
  });
  assert.equal(p.$("rename").classList.contains("hidden"), false, "Rename button is visible for a lead session");
  p.$("rename").click();
  await p.settle();
  assert.deepEqual(renamed, [{ title: "Architect" }]);
  const tab = p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "lead1");
  assert.match(tab.textContent, /Architect/, "renamed lead tab shows custom title");
  assert.match(p.$("meta").textContent, /main session · Architect/, "header meta shows custom lead title");

  // Role agents still hide Rename.
  const agentWs = { id: "ws-ag", name: "radar", agent: "radar", repoPath: "/p/radar" };
  const agentSess = { id: "ag1", workspaceId: "ws-ag", kind: "agent", cwd: "/p/radar", state: "running", attention: "idle", createdAt: 2 };
  const pa = await boot({
    workspaces: [repo, agentWs],
    sessions: [agentSess],
    search: "?s=ag1",
  });
  assert.equal(pa.$("rename").classList.contains("hidden"), true, "Rename stays hidden for role agents");
});

test("+ Co-worker modal and session header support keyed custom accounts for OpenCode and Codex (hidden on Antigravity)", async () => {
  const keyedAccounts = [
    { name: "claude-max", kind: "claude", apiKeySet: true, manualOnly: false },
    { name: "openrouter", kind: "openai", apiKeySet: true, manualOnly: true },
    { name: "zai", kind: "anthropic", apiKeySet: true, manualOnly: true },
    { name: "ollama-keyless", kind: "openai", apiKeySet: false, manualOnly: true },
    { name: "codex-pass", kind: "codex", apiKeySet: false, manualOnly: false },
  ];
  const p = await boot({
    sessions: [lead],
    search: "?ws=ws1&tab=dashboard",
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: fourSDKCatalog })],
      [/^GET \/v1\/settings$/, () => ({ llmAccounts: keyedAccounts })],
      [/^GET \/v1\/llm\/accounts\/openrouter\/models$/, () => ({ models: manyOpenRouterModels })],
      [/^GET \/v1\/llm\/accounts\/zai\/models$/, () => ({ models: ["glm-4.7"] })],
    ],
  });

  // 1. OpenCode co-worker shows keyed claude/openai/anthropic accounts (omits keyless & codex).
  p.$("repo-tabs").querySelector("#add-coworker").click();
  await p.settle();
  const sheet = p.$("cw-sheet");
  const sdkSel = sheet.querySelector("#cw-sdk");
  const acctField = sheet.querySelector("#cw-account-field");
  const acctSel = sheet.querySelector("#cw-account");
  const nameIn = sheet.querySelector("#cw-name");
  const modelSel = sheet.querySelector("#cw-model");

  sdkSel.value = "opencode";
  sdkSel.onchange();
  assert.equal(acctField.classList.contains("hidden"), false, "Account shown on OpenCode with keyed accounts");
  assert.deepEqual(acctSel.querySelectorAll("option").map((o) => o.value), ["", "claude-max", "openrouter", "zai"]);

  acctSel.value = "zai";
  acctSel.onchange();
  await p.settle();
  assert.equal(nameIn.value, "zai");
  modelSel.value = "glm-4.7";
  sheet.querySelector("form").onsubmit({ preventDefault() {} });
  await p.settle();
  const ocPost = p.posts().find((c) => c.url === "/v1/sessions");
  assert.deepEqual(ocPost.body, {
    workspaceId: "ws1", cwd: "/p/app", kind: "coworker",
    name: "zai", title: "zai", sdk: "opencode", model: "glm-4.7", llmAccount: "zai",
  });

  // 2. Codex co-worker shows ONLY keyed openai accounts (openrouter) and submits llmAccount.
  p.$("repo-tabs").querySelector("#add-coworker").click();
  await p.settle();
  const sdk2 = p.$("cw-sheet").querySelector("#cw-sdk");
  const acctField2 = p.$("cw-sheet").querySelector("#cw-account-field");
  const acct2 = p.$("cw-sheet").querySelector("#cw-account");
  const model2 = p.$("cw-sheet").querySelector("#cw-model");
  sdk2.value = "codex";
  sdk2.onchange();
  assert.equal(acctField2.classList.contains("hidden"), false, "Account shown on Codex with keyed openai account");
  assert.deepEqual(acct2.querySelectorAll("option").map((o) => o.value), ["", "openrouter"]);
  acct2.value = "openrouter";
  acct2.onchange();
  await p.settle();
  model2.value = "deepseek/deepseek-r1";
  p.$("cw-sheet").querySelector("form").onsubmit({ preventDefault() {} });
  await p.settle();
  const cxPost = p.posts().filter((c) => c.url === "/v1/sessions")[1];
  assert.deepEqual(cxPost.body, {
    workspaceId: "ws1", cwd: "/p/app", kind: "coworker",
    name: "openrouter", title: "openrouter", sdk: "codex", model: "deepseek/deepseek-r1", llmAccount: "openrouter",
  });

  // 3. Session header on pinned OpenCode session shows account picker, loads models, strips ccmux/ when comparing running model, and posts /account.
  const pinnedOC = { ...lead, id: "oc-pin", kind: "coworker", title: "openrouter", sdk: "opencode", llmAccount: "openrouter", model: "deepseek/deepseek-r1", createdAt: 2 };
  const p2 = await boot({
    sessions: [lead, pinnedOC],
    search: "?s=oc-pin",
    routes: [
      [/^GET \/v1\/sdks$/, () => ({ sdks: fourSDKCatalog })],
      [/^GET \/v1\/settings$/, () => ({ llmAccounts: keyedAccounts })],
      [/^GET \/v1\/llm\/accounts\/openrouter\/models$/, () => ({ models: manyOpenRouterModels })],
      [/^POST \/v1\/sessions\/oc-pin\/account$/, () => ({ account: "", model: "opencode/deepseek-v4.1-flash-free", applies: "on the next restart" })],
    ],
  });
  await p2.frame(snapshot({ info: { runtime: "opencode", model: "ccmux/deepseek/deepseek-r1" } }));
  assert.equal(p2.$("account-box").classList.contains("hidden"), false, "Account picker shown on OpenCode session");
  assert.equal(p2.$("account").value, "openrouter");
  assert.equal(p2.$("model").value, "deepseek/deepseek-r1");
  assert.equal(p2.$("model-bar").classList.contains("hidden"), true, "ccmux/ prefix matches saved model without false restart banner");

  // Clearing account resets model to OpenCode default and posts /account.
  p2.$("account").value = "";
  p2.$("account").onchange({ target: { value: "" } });
  await p2.settle();
  const clearPost = p2.posts().find((c) => c.url === "/v1/sessions/oc-pin/account");
  assert.deepEqual(clearPost.body, { account: "", model: "opencode/deepseek-v4.1-flash-free" });
});

test("a draft never pairs one SDK with another's model, and never guesses the SDK when the default could not be read", async () => {
  const sdks = [
    { id: "claude", name: "Claude", available: true },
    { id: "codex", name: "Codex", available: true, models: [{ value: "gpt-6-astra", name: "GPT-6-Astra", model: "gpt-6-astra" }] },
  ];
  const sendFrom = async (p) => {
    p.$("input").value = "Hello";
    p.$("composer").onsubmit({ preventDefault() {} });
    await p.settle();
    return p.posts().find((c) => c.url === "/v1/sessions").body;
  };
  const boots = (settings) => boot({
    search: "?ws=ws1&new=lead",
    routes: [[/^GET \/v1\/settings$/, settings], [/^GET \/v1\/sdks$/, () => ({ sdks })]],
  });

  // Codex picked on one draft, then the default applies again: the GPT model goes with Codex.
  const p = await boots(() => ({ defaultSessionSdk: "claude", llmAccounts: [] }));
  p.$("sdk").value = "codex";
  p.$("sdk").onchange({ target: p.$("sdk") });
  await p.settle();
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "dashboard").click();
  await p.settle();
  p.$("repo-tabs").querySelectorAll(".rtab").find((t) => t.dataset.tab === "lead-draft").click();
  await p.settle();
  const body = await sendFrom(p);
  assert.equal(body.sdk, "claude");
  assert.equal(body.model, "", "the other SDK's model is not kept");

  // Settings not read: the daemon is asked to use its own default, or refuse.
  const blind = await boots(() => { throw new Error("503"); });
  assert.equal("sdk" in (await sendFrom(blind)), false);
});

test("Make task sends the SDK with the model the person picked, and no SDK when nothing was picked", async () => {
  const sdks = [
    { id: "claude", name: "Claude", available: true },
    { id: "codex", name: "Codex", available: true, models: [{ value: "gpt-6-astra", name: "GPT-6-Astra", model: "gpt-6-astra" }] },
  ];
  const taskBody = async (defaultSessionSdk, pick) => {
    const { p, repoBox, changes, itemOf } = await todoPage([todoItem(1)], { search: "?ws=ws1&new=lead", routes: [
      [/^GET \/v1\/settings$/, () => ({ defaultSessionSdk, llmAccounts: [] })],
      [/^GET \/v1\/sdks$/, () => ({ sdks })],
    ] });
    if (pick) {
      p.$("sdk").value = pick;
      p.$("sdk").onchange({ target: p.$("sdk") });
      await p.settle();
    }
    repoBox("app").querySelector(".side-todo").click();
    await p.settle();
    itemOf(1).querySelector(".rt-act-task").click();
    await p.settle();
    return changes().find((c) => c[1] === "/v1/todos/1/task")[2];
  };
  const codex = await taskBody("claude", "codex");
  assert.deepEqual([codex.sdk, codex.model], ["codex", "gpt-6-astra"]);
  const claude = await taskBody("codex", "claude");
  assert.equal(claude.sdk, "claude", "a picked Claude is said, or the daemon would use the default");
  const none = await taskBody("codex", "");
  assert.deepEqual(["sdk" in none, none.model], [false, ""], "nothing picked: the planner follows the repo's main session");
});
