// The task queue's view (taskview.js over tasklist.js), over a fake box and
// daemon. Run: node --test daemon/web/taskview_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const settle = async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setImmediate(r)); };
const check = (what, cond, detail) => assert.ok(cond, what + (detail ? ": " + detail : ""));
const load = (ctx, files) => { for (const f of files) vm.runInContext(fs.readFileSync(path.join(__dirname, f), "utf8"), ctx, { filename: f }); };

const waiting = (over) => ({ id: 2, title: "y", status: "waiting", windowId: "win-a", moves: [], editable: true, parts: [
  { id: 5, repo: "app", status: "pending", plan: "p", busName: "app-task-2", model: "fable", effort: "high" },
  { id: 6, repo: "api", status: "pending", plan: "p", busName: "api-task-2" }], ...over });

// queue opens window win-a's queue with one task in it, opened. The box keeps
// what is drawn into it and the handlers hung on it; a redraw replaces the
// status line, as innerHTML does in a browser.
async function queue() {
  const on = {}, line = { textContent: "", classList: { toggle() {} } };
  let html = "", reply = { tasks: [waiting()], counts: {} };
  const box = { dataset: {}, classList: { add() {}, remove() {}, toggle() {} },
    get innerHTML() { return html; }, set innerHTML(v) { html = v; line.textContent = ""; },
    contains: () => false, querySelector: (sel) => (sel === ".tq-status" ? line : null), addEventListener: (t, f) => { on[t] = f; } };
  const r = { box, on, line, puts: [], opened: [], windows: [{ id: "win-a", name: "Mixed", taskSlots: 1 }], setReply: (v) => { reply = v; } };
  const ctx = { console: { ...console, warn() {} }, document: { activeElement: null }, confirm: () => true, setTimeout, clearTimeout };
  ctx.fetch = async (u, opts) => {
    if (opts && opts.method === "PUT") r.puts.push([String(u), JSON.parse(opts.body)]);
    return { ok: true, status: 200, json: async () => reply, text: async () => "" };
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  load(ctx, ["dom.js", "threadmd.js", "tasklist.js", "taskview.js"]);
  r.ctx = ctx;
  r.view = ctx.ccmuxTaskView.create({ user: () => "pat", windows: () => r.windows, box: () => box, show() {}, hide() {}, changed() {},
    openSession: (ws, pane, session) => r.opened.push([ws, pane, session || ""]) });
  r.view.open(r.windows[0]);
  await settle();
  const toggle = { dataset: { act: "toggle" }, closest: () => null };
  on.click({ target: { closest: (sel) => (sel === "[data-act]" ? toggle : sel === ".tq-task" ? { dataset: { id: "2" } } : null) } });
  return r;
}

test("how many run at once and the window's priority are picked in the header; a failed change says why and changes nothing", async () => {
  const r = await queue();
  const pick = async (act, value) => { r.on.change({ target: { dataset: { act }, value } }); await settle(); };
  const shows = (act, value, words) => new RegExp(`data-act="${act}"[^]*?<option value="${value}" selected>${words}`).test(r.box.innerHTML);
  assert.ok(shows("slots", 1, "1 at a time") && shows("priority", 0, "No priority"), r.box.innerHTML.slice(0, 900));
  await pick("slots", "0");
  assert.ok(shows("slots", 0, "Paused"));
  const ok = r.ctx.fetch;
  r.ctx.fetch = async (u, opts) => { if (opts && opts.method === "PUT") throw new Error("network down"); return ok(u, opts); };
  await pick("slots", "2");
  assert.match(r.line.textContent, /Couldn't change how many run at once/);
  assert.ok(shows("slots", 0, "Paused"), "the picker stays at the stored number");
  r.ctx.fetch = ok;
  await pick("priority", "1");
  assert.ok(shows("priority", 1, "Priority 1"));
  assert.deepEqual(r.puts, [["/v1/windows/win-a/slots", { slots: 0 }], ["/v1/windows/win-a/priority", { priority: 1 }]]);
});

test("an opened task's part says what it is built with, and nothing where nothing was saved", async () => {
  const { box } = await queue();
  assert.ok(box.innerHTML.includes(">fable · high effort</span>"), box.innerHTML.slice(0, 1200));
  assert.ok(box.innerHTML.includes('data-part="6"') && box.innerHTML.split("this part starts with").length === 2);
  assert.ok(box.innerHTML.includes('data-act="partsdk"'), "an editable part offers the Builder SDK picker");
  assert.ok(box.innerHTML.includes('value="opencode"') && box.innerHTML.includes('value="codex"'),
    "the Builder SDK picker offers OpenCode and Codex");
});

test("a part's SDK is picked on it, and a refusal puts the old one back", async () => {
  const r = await queue(), { box, on, line, setReply } = r;
  setReply({ tasks: [{ id: 2, title: "y", status: "waiting", windowId: "win-a", moves: [], editable: true, parts: [
    { id: 5, repo: "app", status: "pending", plan: "p", busName: "app-task-2", model: "fable", effort: "high", sdk: "claude" },
    { id: 6, repo: "api", status: "pending", plan: "p", busName: "api-task-2" }] }], counts: {} });
  await r.view.refresh();
  const prevFetch = r.ctx.fetch;
  const patches = [];
  let failPatch = false;
  r.ctx.fetch = async (url, opts) => {
    if (opts && opts.method === "PATCH") {
      patches.push([url, opts.body]);
      if (failPatch) {
        const body = { error: "Antigravity (agy) is not installed on this host" };
        return { ok: false, status: 409, json: async () => body, text: async () => JSON.stringify(body) };
      }
      return { ok: true, status: 200, json: async () => ({}), text: async () => "{}" };
    }
    return prevFetch(url, opts);
  };
  const target = {
    dataset: { act: "partsdk" }, value: "antigravity",
    closest: (sel) => (sel === ".tq-task" ? { dataset: { id: "2" } } : sel === "[data-part]" ? { dataset: { part: "5" } } : null),
  };
  on.change({ target });
  await settle();
  check("picking a part's SDK sends PATCH to that part",
    patches.some(([u, b]) => u.startsWith("/v1/tasks/2/parts/5?") && JSON.parse(b).sdk === "antigravity"), JSON.stringify(patches));
  failPatch = true;
  target.value = "antigravity";
  on.change({ target });
  await settle();
  check("a rejected part SDK PATCH reverts the select to the stored non-empty SDK", target.value === "claude", target.value);
  check("a rejected part SDK PATCH surfaces the daemon's 409 error",
    line.textContent.includes("Antigravity (agy) is not installed"), line.textContent);
  r.ctx.fetch = prevFetch;
  setReply({ tasks: [{ id: 2, title: "y", status: "needs_you", windowId: "win-a", moves: [], parts: [
    { id: 5, repo: "app", status: "running", plan: "p", busName: "app-task-2" },
    { id: 6, repo: "api", status: "failed", plan: "p", busName: "api-task-2", retryable: true }] }], counts: {} });
  await r.view.refresh();
  check("non-editable task shows SDK picker only on retryable failed part",
    box.innerHTML.split('data-act="partsdk"').length === 2, box.innerHTML.slice(0, 1500));
});


test("Open session hands the page the part's worker, and only where there is one", async () => {
  const r = await queue(), { box, on, setReply } = r;
  const parts = [
    { id: 5, repo: "app", status: "running", plan: "p", busName: "app-task-2", workspaceId: "ws-1", paneId: "run-5", sessionId: "sess-9" },
    { id: 6, repo: "api", status: "running", plan: "p", busName: "api-task-2", workspaceId: "ws-1", paneId: "pane-6" },
    { id: 7, repo: "old", status: "failed", plan: "p", busName: "old-task-2" }];
  setReply({ tasks: [{ id: 2, title: "y", status: "running", windowId: "win-a", moves: [], parts }], counts: {} });
  await r.view.refresh();
  check("a part with a worker offers its session, one without does not", box.innerHTML.split('data-act="session"').length === 3, box.innerHTML.slice(0, 1500));
  const press = (partId) => {
    const btn = { dataset: { act: "session" }, closest: (sel) => (sel === "[data-part]" ? { dataset: { part: String(partId) } } : null) };
    on.click({ target: { closest: (sel) => (sel === "[data-act]" ? btn : sel === ".tq-task" ? { dataset: { id: "2" } } : null) } });
  };
  press(5);
  press(6);
  assert.deepEqual(r.opened, [["ws-1", "run-5", "sess-9"], ["ws-1", "pane-6", ""]]);
});


test("a task that waits on two can stop waiting on one", async () => {
  const r = await queue(), { box, on, setReply } = r;
  setReply({ tasks: [{ id: 2, title: "y", status: "waiting", windowId: "win-a", moves: [], editable: true, orderable: true,
    afterIds: [7, 8], parts: [{ id: 5, repo: "app", status: "pending", plan: "p", busName: "app-task-2" }] }], counts: {} });
  await r.view.refresh();
  check("a task that starts after two offers to stop waiting on each",
    box.innerHTML.includes('data-to="7">Stop waiting on #7<') && box.innerHTML.includes('data-to="8">Stop waiting on #8<'), box.innerHTML.slice(0, 1500));
  check("its row flags both as gone", box.innerHTML.includes("blocked: #7 (removed), #8 (removed)"), box.innerHTML.slice(0, 600));
  const sent = [], okFetch = r.ctx.fetch;
  r.ctx.fetch = async (u, opts) => { if (opts && opts.method === "PATCH") sent.push([String(u).split("?")[0], opts.body]); return okFetch(u, opts); };
  const button = { dataset: { act: "unwait", to: "7" }, closest: () => null };
  on.click({ target: { closest: (sel) => (sel === "[data-act]" ? button : sel === ".tq-task" ? { dataset: { id: "2" } } : null) } });
  await settle();
  r.ctx.fetch = okFetch;
  check("stopping one wait keeps the other",
    sent.length === 1 && sent[0][0] === "/v1/tasks/2" && JSON.stringify(JSON.parse(sent[0][1]).afterIds) === "[8]", JSON.stringify(sent));
});


test("For you: marked until a person read the lines, and the report is folded away", async () => {
  const r = await queue(), { box, on, setReply } = r;
  const report = "## Built\n- the `prices` table\n\nchecked with go test";
  const task = (marked, forYou) => ({ id: 2, title: "y", status: "done", windowId: "win-a", moves: [], removable: true, look: true, marked,
    parts: [{ id: 5, repo: "app", status: "ready", plan: "p", busName: "app-task-2", note: report, forYou }] });
  setReply({ tasks: [task(false)], counts: {} });
  await r.view.refresh();
  check("a task with no For-you lines shows no mark, even with the planner's look",
    !box.innerHTML.includes("tq-look") && !box.innerHTML.includes("Mark as read") && !box.innerHTML.includes("tq-foryou"), box.innerHTML.slice(0, 900));
  check("its report is folded away under Full report and read as Markdown, not shown inline",
    box.innerHTML.includes('<details class="tq-report" data-report="5"><summary>Full report</summary>') &&
    box.innerHTML.includes('<div class="md-h md-h2">Built</div>') && box.innerHTML.includes("<code>prices</code>") &&
    box.innerHTML.includes('<span class="tq-note">## Built</span>'), box.innerHTML.slice(0, 1500));
  setReply({ tasks: [task(true, ["Prices change for every plan: check the table."])], counts: {} });
  await r.view.refresh();
  check("a task with lines says For you on its row",
    box.innerHTML.includes('class="tq-look"') && box.innerHTML.includes(">For you</span>"), box.innerHTML.slice(0, 900));
  check("and shows the lines in a box",
    box.innerHTML.includes('<div class="tq-foryou"><div class="tq-foryou-head">For you</div><ul><li>Prices change for every plan: check the table.</li></ul></div>'),
    box.innerHTML.slice(0, 1500));
  check("and offers to mark it read", box.innerHTML.includes('data-act="read">Mark as read<'), box.innerHTML.slice(0, 1500));
  const sent = [], okFetch = r.ctx.fetch;
  r.ctx.fetch = async (u, opts) => { if (opts && opts.method === "PATCH") sent.push([String(u).split("?")[0], opts.body]); return okFetch(u, opts); };
  const button = { dataset: { act: "read" }, closest: () => null };
  on.click({ target: { closest: (sel) => (sel === "[data-act]" ? button : sel === ".tq-task" ? { dataset: { id: "2" } } : null) } });
  await settle();
  r.ctx.fetch = okFetch;
  check("Mark as read sends read and nothing else",
    sent.length === 1 && sent[0][0] === "/v1/tasks/2" && sent[0][1] === '{"read":true}', JSON.stringify(sent));
  setReply({ tasks: [task(false, ["Prices change for every plan: check the table."])], counts: {} });
  await r.view.refresh();
  check("once read, the mark goes and the lines stay, quieter",
    !box.innerHTML.includes('class="tq-look"') && !box.innerHTML.includes("Mark as read") &&
    box.innerHTML.includes('<div class="tq-foryou read"><div class="tq-foryou-head">For you · read</div>'), box.innerHTML.slice(0, 1500));
});
