// node --test daemon/web/threaddash_test.js
"use strict";
const { test } = require("node:test");
const assert = require("node:assert/strict");
const D = require("./threaddash.js");

test("folderSubtitle and emptyDocsText reflect git-tracked vs excluded docs", () => {
  assert.equal(D.folderSubtitle("ccmux", false), ".ccmux/docs/ (excluded from git)");
  assert.equal(D.folderSubtitle("hq", true), "hq/docs/ (tracked in git)");
  assert.match(D.emptyDocsText(false), /\.ccmux\/docs\//);
  assert.match(D.emptyDocsText(true), /docs\//);
});

test("statusBadge normalizes known statuses and omits blank ones", () => {
  assert.deepEqual(D.statusBadge("active"), { text: "active", cls: "active" });
  assert.deepEqual(D.statusBadge("Draft"), { text: "Draft", cls: "draft" });
  assert.deepEqual(D.statusBadge("done"), { text: "done", cls: "done" });
  assert.deepEqual(D.statusBadge("review"), { text: "review", cls: "" });
  assert.equal(D.statusBadge(""), null);
  assert.equal(D.statusBadge(null), null);
});

test("docMeta and recentMeta format badges, authors, and relative times", () => {
  const now = 10_000_000;
  const m = D.docMeta({ status: "active", author: "agy + Claude", tracked: true, updated: now - 120_000 }, now);
  assert.deepEqual(m, { badge: { text: "active", cls: "active" }, tracked: true, byline: "agy + Claude · 2 min ago" });

  const anon = D.docMeta({ status: "", author: "", tracked: false, modifiedAt: now - 7_200_000 }, now);
  assert.deepEqual(anon, { badge: null, tracked: false, byline: "2 h ago" });

  assert.equal(D.recentMeta({ source: "brain", modifiedAt: now - 1_500_000 }, now), "agy brain · 25 min ago");
  assert.equal(D.recentMeta({ source: "plans", modifiedAt: now - 3_600_000 }, now), "Claude plan · 1 h ago");
  assert.equal(D.recentMeta({ source: "scratchpad", modifiedAt: 0 }, now), "scratchpad");
});

test("docRelPath, reviewPrompt, and taskTodoText produce repo-relative paths", () => {
  const doc = { name: "plan.md", path: "/p/app/.ccmux/docs/plan.md", title: "Migration Plan", tracked: false };
  assert.equal(D.docRelPath(doc, "/p/app"), ".ccmux/docs/plan.md");
  assert.equal(D.docRelPath({ name: "copy.md", tracked: true }, "/p/hq"), "docs/copy.md");
  assert.equal(D.reviewPrompt(doc, "/p/app"), "Review .ccmux/docs/plan.md and share your thoughts.");
  assert.equal(D.taskTodoText(doc, "/p/app"), "Implement Migration Plan (.ccmux/docs/plan.md)");
});

test("reviewTargets and pickReviewer pick the non-author co-worker by default", () => {
  const ws = { id: "ws1", name: "ccmux", repoPath: "/p/ccmux" };
  const lead = { id: "s1", workspaceId: "ws1", kind: "lead", sdk: "claude", state: "running" };
  const agy = { id: "s2", workspaceId: "ws1", kind: "coworker", title: "agy", sdk: "antigravity", state: "running" };
  const r = { id: "ws1", name: "ccmux", lead, threads: [{ session: agy, state: "idle" }] };

  const targets = D.reviewTargets(r, ws);
  assert.deepEqual(targets.map((t) => [t.id, t.label, t.draft]), [["s1", "Main", false], ["s2", "agy", false]]);
  assert.equal(D.pickReviewer(targets, "agy").id, "s1", "doc authored by agy defaults to Main");
  assert.equal(D.pickReviewer(targets, "Claude").id, "s2", "doc authored by Claude defaults to agy");
  assert.equal(D.pickReviewer(targets, "").id, "s1", "no author defaults to first target");

  const emptyRepo = { id: "ws2", name: "empty", lead: null, threads: [] };
  const fallback = D.reviewTargets(emptyRepo, { id: "ws2", name: "empty" });
  assert.deepEqual(fallback.map((t) => [t.id, t.label, t.draft, t.sdk]), [["lead-draft", "Main", true, "claude"]]);
  const agyFallback = D.reviewTargets(emptyRepo, { id: "ws2", name: "empty" }, "antigravity");
  assert.deepEqual(agyFallback.map((t) => [t.id, t.label, t.draft, t.sdk]), [["lead-draft", "Main", true, "antigravity"]]);
});

test("defaultCoworkerForm picks agy when antigravity is available and unused", () => {
  const catalog = [
    { id: "claude", name: "Claude", available: true },
    { id: "antigravity", name: "Antigravity", available: true, models: [{ value: "gemini-4-neon", name: "Gemini 4 Neon", model: "gemini-4-neon" }] },
  ];
  const fresh = D.defaultCoworkerForm([{ id: "s1", kind: "lead", sdk: "claude", state: "running" }], catalog);
  assert.equal(fresh.sdk, "antigravity");
  assert.equal(fresh.name, "agy");
  assert.equal(fresh.model, "gemini-4-neon");

  const withAgy = D.defaultCoworkerForm([
    { id: "s1", kind: "lead", sdk: "claude", state: "running" },
    { id: "s2", kind: "coworker", title: "agy", sdk: "antigravity", state: "running" },
  ], catalog);
  assert.equal(withAgy.sdk, "claude");
  assert.equal(withAgy.name, "");
});

test("defaultCoworkerForm includes OpenCode and Codex and suggestedCoworkerName suggests codex when unused", () => {
  const catalog = [
    { id: "claude", name: "Claude", available: true },
    { id: "antigravity", name: "Antigravity", available: true, models: [{ value: "gemini-4-neon", name: "Gemini 4 Neon", model: "gemini-4-neon" }] },
    { id: "opencode", name: "OpenCode", available: true, models: [{ value: "opencode/deepseek-v4.1-flash-free", name: "opencode/deepseek-v4.1-flash-free", model: "opencode/deepseek-v4.1-flash-free" }] },
    { id: "codex", name: "Codex", available: true, models: [{ value: "gpt-6-astra", name: "gpt-6-astra", model: "gpt-6-astra" }] },
  ];
  const form = D.defaultCoworkerForm([], catalog);
  assert.deepEqual(form.sdks.map((s) => s.value), ["claude", "antigravity", "opencode", "codex"]);
  assert.equal(form.sdk, "antigravity");
  assert.equal(form.name, "agy");

  assert.equal(D.suggestedCoworkerName("opencode", []), "opencode");
  assert.equal(D.suggestedCoworkerName("opencode", [{ id: "oc1", kind: "coworker", sdk: "opencode", state: "running" }]), "");
  assert.equal(D.suggestedCoworkerName("opencode", [{ id: "oc0", kind: "coworker", sdk: "opencode", state: "done" }]), "opencode");
  assert.equal(D.suggestedCoworkerName("codex", []), "codex");
  assert.equal(D.suggestedCoworkerName("codex", [{ id: "cx1", kind: "coworker", sdk: "codex", state: "running" }]), "");
  assert.equal(D.suggestedCoworkerName("codex", [{ id: "cx0", kind: "coworker", sdk: "codex", state: "done" }]), "codex");
  assert.equal(D.suggestedCoworkerName("claude", []), "");
  assert.equal(D.suggestedCoworkerName("claude", [], "openrouter"), "openrouter");
  assert.equal(D.suggestedCoworkerName("claude", [], "z.ai"), "z.ai");
  assert.equal(D.suggestedCoworkerName("opencode", [], "openrouter"), "openrouter");
  assert.equal(D.suggestedCoworkerName("codex", [], "openrouter"), "openrouter");
  assert.equal(D.suggestedCoworkerName("antigravity", [], "openrouter"), "agy");
});

test("applySettingsUpdate, applyPromote, and applyDelete update dashboard doc state cleanly", () => {
  const base = {
    dir: "/p/app/.ccmux/docs",
    tracked: false,
    docs: [{ name: "a.md", title: "A", updated: 100 }],
    recent: [{ path: "/brain/b.md", name: "b.md", title: "B" }],
  };
  const tracked = D.applySettingsUpdate(base, { dir: "/p/app/docs", tracked: true });
  assert.equal(tracked.tracked, true);
  assert.equal(tracked.dir, "/p/app/docs");

  const promoted = D.applyPromote(tracked, { name: "b.md", title: "B", updated: 200 }, "/brain/b.md");
  assert.deepEqual(promoted.docs.map((x) => x.name), ["b.md", "a.md"], "newest doc sorted first");
  assert.equal(promoted.recent.length, 0, "promoted source removed from recent");

  const deleted = D.applyDelete(promoted, "a.md");
  assert.deepEqual(deleted.docs.map((x) => x.name), ["b.md"]);
});

test("plannerOf finds the active non-ended planner for a workspace", () => {
  const sessions = [
    { id: "p0", workspaceId: "ws1", kind: "planner", state: "done" },
    { id: "p1", workspaceId: "ws1", kind: "planner", state: "running" },
    { id: "p2", workspaceId: "ws2", kind: "planner", state: "running" },
  ];
  assert.equal(D.plannerOf(sessions, "ws1").id, "p1");
  assert.equal(D.plannerOf(sessions, "ws3"), null);
});

test("todoPreview formats counts, truncates to 2 rows, and computes +N more", () => {
  assert.deepEqual(D.todoPreview([], { open: 0 }), { sub: "Nothing open", rows: [], more: 0 });

  const items = [
    { id: 10, urgency: "high", text: "Fix auth crash", status: "open" },
    { id: 11, urgency: "high", text: "Patch token leak", status: "open" },
    { id: 12, urgency: "medium", text: "Tidy logs", status: "open" },
    { id: 13, urgency: "low", text: "Old done item", status: "done" },
  ];
  const withHigh = D.todoPreview(items, { open: 93 });
  assert.equal(withHigh.sub, "93 open · 2 high");
  assert.deepEqual(withHigh.rows, [
    { id: 10, urgency: "high", text: "Fix auth crash", status: "open" },
    { id: 11, urgency: "high", text: "Patch token leak", status: "open" },
  ]);
  assert.equal(withHigh.more, 1, "done items excluded from remaining count");

  const noHigh = D.todoPreview([
    { id: 1, urgency: "medium", text: "One", status: "open" },
    { id: 2, urgency: "low", text: "Two", status: "planning" },
    { id: 3, urgency: "low", text: "Three", status: "open" },
  ], { open: 2 });
  assert.equal(noHigh.sub, "2 open");
  assert.equal(noHigh.rows.length, 2);
  assert.equal(noHigh.more, 1);
});

test("taskPreview prioritizes needs_you, planner, running/merging, then rest and caps to 2", () => {
  assert.deepEqual(D.taskPreview([], null), { sub: "No active tasks", rows: [], more: 0, needs: false });

  const planner = { id: "pl1", kind: "planner", state: "running", attention: "idle" };
  const tasks = [
    { id: 1, title: "Queued work", status: "waiting" },
    { id: 2, title: "Building feature", status: "running" },
    { id: 3, title: "Blocked merge", status: "merge_failed" },
  ];
  const prev = D.taskPreview(tasks, planner);
  assert.equal(prev.sub, "1 needs you · 1 running");
  assert.equal(prev.needs, true);
  assert.equal(prev.more, 2);
  assert.deepEqual(prev.rows.map((r) => [r.kind, r.id, r.needs]), [
    ["task", 3, true],
    ["planner", "pl1", false],
  ]);

  // Without needs_you or planner: running/merging beats waiting.
  const runFirst = D.taskPreview([
    { id: 5, title: "Wait", status: "waiting" },
    { id: 6, title: "Merge", status: "merging" },
    { id: 7, title: "Plan", status: "planning" },
  ], null);
  assert.equal(runFirst.sub, "1 running");
  assert.equal(runFirst.needs, false);
  assert.deepEqual(runFirst.rows.map((r) => r.id), [6, 5]);
  assert.equal(runFirst.more, 1);

  // Only waiting/planning tasks -> "N active".
  const idleOnly = D.taskPreview([
    { id: 8, title: "Wait 1", status: "waiting" },
    { id: 9, title: "Wait 2", status: "planning" },
  ], null);
  assert.equal(idleOnly.sub, "2 active");
  assert.equal(idleOnly.more, 0);

  // Waiting Planner sets needs and increments needsCount; running Planner increments activeRunCount.
  const waitingPlanner = D.taskPreview([], { id: "pl2", kind: "planner", state: "running", attention: "needs_input" });
  assert.equal(waitingPlanner.sub, "1 needs you");
  assert.equal(waitingPlanner.needs, true);
  assert.equal(waitingPlanner.rows[0].needs, true);

  const runningPlanner = D.taskPreview([], { id: "pl3", kind: "planner", state: "running", attention: "running" });
  assert.equal(runningPlanner.sub, "1 running");
  assert.equal(runningPlanner.needs, false);
  assert.equal(runningPlanner.rows[0].state, "running");
});
