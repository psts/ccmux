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
  assert.deepEqual(targets.map((t) => [t.id, t.label, t.draft]), [["s1", "Claude", false], ["s2", "agy", false]]);
  assert.equal(D.pickReviewer(targets, "agy").id, "s1", "doc authored by agy defaults to Claude");
  assert.equal(D.pickReviewer(targets, "Claude").id, "s2", "doc authored by Claude defaults to agy");
  assert.equal(D.pickReviewer(targets, "").id, "s1", "no author defaults to first target");

  const emptyRepo = { id: "ws2", name: "empty", lead: null, threads: [] };
  const fallback = D.reviewTargets(emptyRepo, { id: "ws2", name: "empty" });
  assert.deepEqual(fallback.map((t) => [t.id, t.label, t.draft]), [["lead-draft", "Claude", true]]);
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
