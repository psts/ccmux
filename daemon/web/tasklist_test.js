// Rules of tasklist.js: how the task queue reads on screen.
// Run: node --test daemon/web/tasklist_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const L = require("./tasklist.js");

const part = (repo, status) => ({ repo, status: status || "pending" });
const tasks = [
  { id: 1, title: "Export route", status: "done", parts: [part("backend", "ready")] },
  { id: 2, title: "Export", status: "waiting", afterIds: [1], parts: [part("app"), part("backend")] },
  { id: 3, title: "Dark mode", status: "waiting", parts: [part("app")] },
  { id: 4, title: "Login", status: "needs_you", parts: [part("app", "needs_you")] },
  { id: 5, title: "Search", status: "cancelled", parts: [part("backend")] },
  { id: 6, title: "Settings", status: "planning", afterIds: [5], parts: [part("admin")] },
  { id: 7, title: "Billing", status: "merge_failed", parts: [part("backend", "ready")] },
];

test("sections put what needs a person first and keep queue order", () => {
  const got = L.sections(tasks, "");
  assert.deepStrictEqual(got.map((s) => s.key), ["needs_you", "merge_failed", "waiting", "planning", "done", "cancelled"]);
  assert.deepStrictEqual(got[2].tasks.map((t) => t.id), [2, 3]);
});

test("a repo filter keeps the features with a part in that repo", () => {
  const got = L.sections(tasks, "backend");
  assert.deepStrictEqual(got.map((s) => s.key), ["merge_failed", "waiting", "done", "cancelled"]);
  assert.deepStrictEqual(got[1].tasks.map((t) => t.id), [2]);
  assert.deepStrictEqual(L.repos(tasks), ["admin", "app", "backend"]);
});

test("the summary counts running, merging, waiting and done, and alerts on what needs a person", () => {
  assert.deepStrictEqual(L.summary({ running: 1, waiting: 2, done: 4, needs_you: 1, merge_failed: 1, ready_to_merge: 2, merging: 1 }),
    { text: "1 running · 3 merging · 2 waiting · 4 done", alert: 2, running: 1, merging: 3, active: 4, waiting: 2, done: 4 });
  assert.deepStrictEqual(L.summary({ waiting: 2, merging: 1 }),
    { text: "1 merging · 2 waiting", alert: 0, running: 0, merging: 1, active: 1, waiting: 2, done: 0 });
  assert.deepStrictEqual(L.summary(undefined),
    { text: "", alert: 0, running: 0, merging: 0, active: 0, waiting: 0, done: 0 });
});

test("waitsOn names the task it waits for and flags a dead one", () => {
  assert.strictEqual(L.waitsOn(tasks[2], tasks), null);
  assert.strictEqual(L.waitsOn({ afterIds: [] }, tasks), null);
  assert.deepStrictEqual(L.waitsOn(tasks[1], tasks), { text: "after #1 Export route (done)", blocked: false });
  assert.deepStrictEqual(L.waitsOn(tasks[5], tasks), { text: "blocked: #5 Search is cancelled", blocked: true });
  assert.deepStrictEqual(L.waitsOn({ afterIds: [9] }, tasks), { text: "blocked: #9 (removed)", blocked: true });
});

test("a task that starts after several names them all, and only the dead ones once one is", () => {
  assert.deepStrictEqual(L.waitsOn({ afterIds: [1, 3, 4] }, tasks),
    { text: "after #1 Export route (done), #3 Dark mode, #4 Login", blocked: false });
  assert.deepStrictEqual(L.waitsOn({ afterIds: [3, 5, 9] }, tasks),
    { text: "blocked: #5 Search is cancelled, #9 (removed)", blocked: true });
});

test("a part's status reads as words", () => {
  assert.strictEqual(L.partWord("ready"), "done");
  assert.strictEqual(L.partWord("odd"), "odd");
});

test("a failed merge is offered again by name", () => {
  assert.strictEqual(L.moveLabel("ready_to_merge"), "Try merge again");
  assert.strictEqual(L.moveLabel("done"), "Mark merged");
});

test("the slots picker offers Paused to 3 and marks the window's number", () => {
  assert.deepStrictEqual(L.slotChoices(0).map((c) => [c.value, c.label, c.selected]),
    [[0, "Paused", true], [1, "1 at a time", false], [2, "2 at a time", false], [3, "3 at a time", false]]);
  assert.deepStrictEqual(L.slotChoices(2).filter((c) => c.selected).map((c) => c.value), [2]);
});

test("a window with no number from the daemon gets no picker", () => {
  assert.deepStrictEqual(L.slotChoices(undefined), []);
  assert.deepStrictEqual(L.slotChoices(null), []);
});

test("a part says what it is built with, and one from before says nothing", () => {
  assert.strictEqual(L.builtWith({ repo: "app", model: "opus", effort: "medium" }), "opus · medium effort");
  assert.strictEqual(L.builtWith({ repo: "app", model: "fable", effort: "high" }), "fable · high effort");
  assert.strictEqual(L.builtWith({ repo: "app", sdk: "antigravity", model: "gemini-4-neon", effort: "medium" }), "Antigravity · gemini-4-neon · medium effort");
  assert.strictEqual(L.builtWith({ repo: "app", sdk: "antigravity" }), "Antigravity");
  assert.strictEqual(L.builtWith({ repo: "app", model: "opus" }), "opus");
  assert.strictEqual(L.builtWith(part("app")), "");
  // A part yet to start shows what the daemon resolved it starts with now:
  // an Antigravity-filed part saved with Claude's model shows Antigravity.
  assert.strictEqual(L.builtWith({ repo: "app", model: "opus", effort: "medium", willRun: { sdk: "antigravity", model: "gemini-4-neon", effort: "medium" } }),
    "Antigravity · gemini-4-neon · medium effort");
  assert.strictEqual(L.builtWith({ repo: "app", sdk: "antigravity", model: "gemini-4-neon", effort: "high", willRun: { model: "fable", effort: "high" } }),
    "fable · high effort");
  assert.strictEqual(L.builtWith({ repo: "app", sdk: "opencode", effort: "medium" }), "OpenCode · medium effort");
  assert.strictEqual(L.builtWith({ repo: "app", sdk: "opencode", model: "openai/gpt-5", effort: "high" }), "OpenCode · openai/gpt-5 · high effort");
  assert.strictEqual(L.builtWith({ repo: "app", sdk: "codex", effort: "high" }), "Codex · high effort");
  assert.strictEqual(L.builtWith({ repo: "app", sdk: "codex", model: "o3", effort: "high" }), "Codex · o3 · high effort");
});

test("done lists the latest finished first", () => {
  const ts = [
    { id: 1, status: "done", finishedAt: 100 },
    { id: 2, status: "done", finishedAt: 300 },
    { id: 3, status: "done", finishedAt: 200 },
    { id: 4, status: "waiting" },
  ];
  const done = L.sections(ts, "").find((s) => s.key === "done");
  assert.deepStrictEqual(done.tasks.map((t) => t.id), [2, 3, 1]);
});

test("waiting lists the next to start first: the daemon's ahead, then queue order", () => {
  // ahead is what the daemon sends (taskq.Ahead): 0 can start now, -1 holds
  // until a person acts and goes last.
  const ts = [
    { id: 10, status: "running", ahead: 0 },
    { id: 11, status: "waiting", ahead: 1 },
    { id: 12, status: "waiting", ahead: 2 },
    { id: 14, status: "waiting", ahead: -1 },
    { id: 13, status: "waiting", ahead: 1 },
    { id: 15, status: "waiting", ahead: 0 },
    { id: 16, status: "waiting", ahead: 0 },
    { id: 7, status: "done", finishedAt: 1, ahead: 0 },
  ];
  const waiting = L.sections(ts, "").find((s) => s.key === "waiting");
  assert.deepStrictEqual(waiting.tasks.map((t) => t.id), [15, 16, 11, 13, 12, 14]);
  const running = L.sections(ts, "").find((s) => s.key === "running");
  assert.deepStrictEqual(running.tasks.map((t) => t.id), [10], "other lists keep queue order");
});

test("the priority picker offers none and 1 to 9, on the number the window has", () => {
  const c = L.priorityChoices(1, undefined);
  assert.deepStrictEqual(c.map((x) => x.value), [0, 1, 2, 3, 4, 5, 6, 7, 8, 9]);
  assert.deepStrictEqual(c.filter((x) => x.selected).map((x) => x.label), ["No priority"]);
  assert.deepStrictEqual(L.priorityChoices(0, 2).filter((x) => x.selected).map((x) => x.label), ["Priority 2"]);
});

test("no task runner, no priority picker", () => {
  assert.deepStrictEqual(L.priorityChoices(undefined, 1), []);
  assert.deepStrictEqual(L.priorityChoices(null, undefined), []);
});

test("a repo lists the unfinished tasks it has a part in, in its window, needs-you first", () => {
  const p = (repoPath) => ({ repo: repoPath.split("/").pop(), repoPath });
  const ts = [
    { id: 1, windowId: "w", status: "waiting", parts: [p("/r/app")] },
    { id: 2, windowId: "w", status: "running", parts: [p("/r/blog"), p("/r/app")] }, // filed by blog, has a part in app
    { id: 3, windowId: "w", status: "done", parts: [p("/r/app")] },
    { id: 4, windowId: "w", status: "cancelled", parts: [p("/r/app")] },
    { id: 5, windowId: "other", status: "waiting", parts: [p("/r/app")] },
    { id: 6, windowId: "w", status: "needs_you", parts: [p("/r/app")] },
    { id: 7, windowId: "w", status: "planning", parts: [p("/r/blog")] },
  ];
  assert.deepStrictEqual(L.repoTasks(ts, "w", "/r/app").map((t) => t.id), [6, 2, 1]);
  assert.deepStrictEqual(L.repoTasks(ts, "w", "/r/blog").map((t) => t.id), [2, 7]);
  assert.deepStrictEqual(L.repoTasks(ts, "w", "/r/none"), []);
  assert.strictEqual(L.statusWord("needs_you"), "Needs you");
  assert.ok(L.needsPerson(ts[5]) && !L.needsPerson(ts[0]));
});

test("forYou lists the builders' lines, naming the repo only when there are several parts", () => {
  assert.deepStrictEqual(L.forYou({ parts: [{ repo: "app" }] }), []);
  assert.deepStrictEqual(L.forYou({ parts: [{ repo: "app", forYou: ["Prices change."] }] }), ["Prices change."]);
  assert.deepStrictEqual(L.forYou({ parts: [{ repo: "app", forYou: ["Email goes out."] }, { repo: "api" }, { repo: "web", forYou: ["New endpoint."] }] }),
    ["app: Email goes out.", "web: New endpoint."]);
});

test("preview is a note's first line, cut short", () => {
  assert.strictEqual(L.preview("\n  DECISIONS I MADE\n- one"), "DECISIONS I MADE");
  assert.strictEqual(L.preview(""), "");
  const long = L.preview("x".repeat(300));
  assert.ok(long.length === 120 && long.endsWith("…"), long);
});

test("reportHtml draws headings, lists and code, and escapes every text", () => {
  const esc = (s) => String(s).replace(/[<>&"']/g, (c) => ({ "<": "&lt;", ">": "&gt;", "&": "&amp;", '"': "&quot;", "'": "&#39;" }[c]));
  const md = require("./threadmd.js");
  const html = L.reportHtml(md.parse("## Built\n- a `<b>` tag\n  - nested **bold**\n\n```go\nx := 1 < 2\n```\n[docs](https://e.x/\"a)"), esc);
  assert.ok(html.includes('<div class="md-h md-h2">Built</div>'), html);
  assert.ok(html.includes('<span class="md-item">a <code>&lt;b&gt;</code> tag</span>'), html);
  assert.ok(html.includes('margin-left:16px') && html.includes("<strong>bold</strong>"), html);
  assert.ok(html.includes('<pre class="md-code"><code>x := 1 &lt; 2</code></pre>'), html);
  assert.ok(!html.includes("<b>") && !html.includes('"a)'), html);
});

test("reportHtml draws every form threadmd.js reads, and a link to a file as its words", () => {
  const md = require("./threadmd.js");
  const esc = (x) => String(x).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
  const html = L.reportHtml(md.parse("---\na: <b>\n---\n> [!TIP]\n> *it* ~~no~~ **a `b`**\n\n- [x] [plan](file:///p/\"x.md)\n- [ ] <i>\n\n---"), esc);
  assert.equal(html, '<div class="md-front">a: &lt;b&gt;</div><div class="md-quote"><div class="md-alert-name">Tip</div><p class="md-p"><em>it</em> <del>no</del> <strong>a <code>b</code></strong></p></div>' +
    '<div class="md-li" style="margin-left:0px"><span class="md-mark">☑</span><span class="md-item"><span title="/p/&quot;x.md">plan</span></span></div>' +
    '<div class="md-li" style="margin-left:0px"><span class="md-mark">☐</span><span class="md-item">&lt;i&gt;</span></div><hr class="md-hr">');
});

test("reportHtml draws a table, escaping every cell", () => {
  const md = require("./threadmd.js");
  const esc = (x) => String(x).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/"/g, "&quot;");
  const html = L.reportHtml(md.parse("| a | b |\n|---|--:|\n| <i>x</i> | **2** |"), esc);
  assert.equal(html, '<div class="md-table-wrap"><table class="md-table"><thead><tr><th>a</th><th style="text-align:right">b</th></tr></thead>' +
    '<tbody><tr><td>&lt;i&gt;x&lt;/i&gt;</td><td style="text-align:right"><strong>2</strong></td></tr></tbody></table></div>');
});

test("Mark merged is a button only when the daemon offers the move", () => {
  const labels = (t) => L.buttons(t).map((b) => b.label);
  // Where the daemon merges, its moves from ready to merge are cancel only.
  assert.deepStrictEqual(labels({ status: "ready_to_merge", moves: ["cancelled"] }), ["Cancel"]);
  assert.deepStrictEqual(labels({ status: "merge_failed", moves: ["ready_to_merge", "cancelled"] }), ["Try merge again", "Cancel"]);
  // A daemon with no jobs: merging by hand is the only way out.
  assert.deepStrictEqual(labels({ status: "ready_to_merge", moves: ["done", "cancelled"] }), ["Mark merged", "Cancel"]);
  assert.deepStrictEqual(L.buttons({ moves: ["done"] })[0], { act: "move", label: "Mark merged", to: "done" });
});

const lockBlock = (over) => ({ kind: "lock", repo: "kullio-hq", lock: "/r/kullio-hq/.git/index.lock", since: 1, needsPerson: true, clearable: true, ...over });
const when = () => "2 Nov 2026, 10:00";

test("a merge held by an old lock asks a person, says so plainly and offers the removal", () => {
  const t = { status: "ready_to_merge", moves: ["cancelled"], block: lockBlock() };
  assert.ok(L.needsPerson(t));
  assert.strictEqual(L.blockText(t, when), "Merge waits: kullio-hq has a git lock file from 2 Nov 2026, 10:00, and no git command is running there.");
  assert.deepStrictEqual(L.buttons(t).map((b) => b.act), ["clearlock", "move"]);
  assert.strictEqual(L.buttons(t)[0].label, "Remove the stale lock");
  const running = { ...t, block: lockBlock({ gitRunning: true, clearable: false }) };
  assert.match(L.blockText(running, when), /and a git command is running there\.$/);
  assert.ok(!L.buttons(running).some((b) => b.act === "clearlock"));
  assert.match(L.blockText({ block: lockBlock({ gitUnknown: true, clearable: false }) }, when), /cannot tell whether a git command is running/);
});

test("a young block neither asks nor shows; other folder blocks say which", () => {
  const young = { status: "ready_to_merge", block: lockBlock({ needsPerson: false, clearable: false }) };
  assert.ok(!L.needsPerson(young));
  assert.strictEqual(L.blockText(young, when), "");
  assert.ok(!L.buttons(young).some((b) => b.act === "clearlock"));
  assert.strictEqual(L.blockText({ block: { kind: "uncommitted", repo: "app", since: 1, needsPerson: true } }, when),
    "Merge waits: app has uncommitted changes on its trunk, since 2 Nov 2026, 10:00.");
  assert.strictEqual(L.blockText({ block: { kind: "elsewhere", repo: "app", since: 1, needsPerson: true } }, when),
    "Merge waits: app has its trunk checked out in another worktree, since 2 Nov 2026, 10:00.");
  assert.ok(L.needsPerson({ status: "ready_to_merge", block: { kind: "uncommitted", needsPerson: true } }));
});

test("the sidebar alert counts the merges stuck long enough to ask a person", () => {
  assert.deepStrictEqual(L.summary({ ready_to_merge: 1, merge_stuck: 1 }),
    { text: "1 merging", alert: 1, running: 0, merging: 1, active: 1, waiting: 0, done: 0 });
});

test("activeRepoTask picks a spinning task first (merging over running), else a needy one, else null", () => {
  assert.strictEqual(L.activeRepoTask([]), null);
  assert.strictEqual(L.activeRepoTask([{ id: 1, status: "waiting" }, { id: 2, status: "planning" }]), null);
  const runAndMerge = L.activeRepoTask([{ id: 10, status: "running" }, { id: 11, status: "merging" }, { id: 12, status: "waiting" }]);
  assert.deepStrictEqual({ id: runAndMerge.task.id, count: runAndMerge.count, extra: runAndMerge.extra, spinning: runAndMerge.spinning, needsPerson: runAndMerge.needsPerson },
    { id: 11, count: 2, extra: 1, spinning: true, needsPerson: false });
  const needyOnly = L.activeRepoTask([{ id: 20, status: "needs_you" }, { id: 21, status: "waiting" }]);
  assert.deepStrictEqual({ id: needyOnly.task.id, count: needyOnly.count, extra: needyOnly.extra, spinning: needyOnly.spinning, needsPerson: needyOnly.needsPerson },
    { id: 20, count: 1, extra: 0, spinning: false, needsPerson: true });
  const stuckMerge = L.activeRepoTask([{ id: 30, status: "ready_to_merge", block: { kind: "lock", needsPerson: true } }]);
  assert.strictEqual(stuckMerge.spinning, false, "a merge stuck waiting on a person shows amber, not a green spinner");
  assert.strictEqual(stuckMerge.needsPerson, true);
  // Spinning beats needs_you when both exist; extra counts only spinning tasks; running beats non-stuck ready_to_merge.
  const mixed = L.activeRepoTask([
    { id: 40, status: "needs_you" },
    { id: 41, status: "ready_to_merge" },
    { id: 42, status: "running" },
  ]);
  assert.deepStrictEqual({ id: mixed.task.id, count: mixed.count, extra: mixed.extra, spinning: mixed.spinning, needsPerson: mixed.needsPerson },
    { id: 42, count: 2, extra: 1, spinning: true, needsPerson: false });
});

test("a repo's task is matched to its builder's session only by the repo's own part", () => {
  const p = (repoPath, sessionId) => ({ repo: repoPath.split("/").pop(), repoPath, sessionId });
  const ts = [
    { id: 1, status: "running", parts: [p("/r/app", "s1")] },
    { id: 2, status: "waiting", parts: [p("/r/app")] },
    { id: 3, status: "running", parts: [p("/r/app", "s3"), p("/r/blog", "s4")] },
    { id: 4, status: "running", parts: [p("/r/app", "gone")] },
  ];
  const app = L.builderTasks(ts, "/r/app", new Set(["s1", "s3", "s4"]));
  assert.deepStrictEqual([...app.entries()].map(([s, t]) => [s, t.id]), [["s1", 1], ["s3", 3]]);
  const blog = L.builderTasks(ts, "/r/blog", new Set(["s4"]));
  assert.deepStrictEqual([...blog.entries()].map(([s, t]) => [s, t.id]), [["s4", 3]]);
  assert.strictEqual(L.builderTasks(ts, "/r/blog", new Set(["s3"])).size, 0, "app's builder does not hide blog's row");
  assert.strictEqual(L.builderTasks(null, "/r/app", new Set()).size, 0);
});

test("repoNeedsPerson scopes multi-repo needs_you and merge blocks to the affected repo", () => {
  const multi = {
    id: 370, status: "needs_you",
    parts: [
      { repo: "backend", repoPath: "/r/backend", status: "ready" },
      { repo: "dukascopy", repoPath: "/r/dukascopy", status: "needs_you" },
    ],
  };
  assert.strictEqual(L.repoNeedsPerson(multi, "/r/backend"), false, "ready part does not flash orange");
  assert.strictEqual(L.repoNeedsPerson(multi, "/r/dukascopy"), true, "stuck part flashes orange");
  assert.strictEqual(L.activeRepoTask([multi], "/r/backend"), null, "ready repo gets no amber pill");
  assert.strictEqual(L.activeRepoTask([multi], "/r/dukascopy").needsPerson, true, "stuck repo gets amber pill");

  const untagged = { id: 371, status: "needs_you", parts: [{ repo: "a", repoPath: "/r/a", status: "working" }] };
  assert.strictEqual(L.repoNeedsPerson(untagged, "/r/a"), true, "task-level needs_you falls back to all parts");

  const blocked = {
    id: 372, status: "ready_to_merge", block: { kind: "lock", repo: "backend", needsPerson: true },
    parts: [{ repo: "backend", repoPath: "/r/backend", status: "ready" }, { repo: "app", repoPath: "/r/app", status: "ready" }],
  };
  assert.strictEqual(L.repoNeedsPerson(blocked, "/r/backend"), true);
  assert.strictEqual(L.repoNeedsPerson(blocked, "/r/app"), false);
  assert.strictEqual(L.activeRepoTask([blocked], "/r/backend").needsPerson, true);
  assert.strictEqual(L.activeRepoTask([blocked], "/r/backend").spinning, false);
  assert.strictEqual(L.activeRepoTask([blocked], "/r/app"), null, "blocked merge does not spin on sibling repo");

  const failed = { id: 373, status: "merge_failed", parts: [{ repo: "backend", repoPath: "/r/backend", status: "ready" }] };
  assert.strictEqual(L.repoNeedsPerson(failed, "/r/backend"), true);
});
