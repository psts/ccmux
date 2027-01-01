// The page's address and a notification tap that waited (route.js).
// Run: node --test daemon/web/route_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const R = require("./route.js");

test("a missed tap is taken by whoever reads it, unless it is stale", () => {
  const now = 1000000;
  const tap = (t) => `/?w=a&ws=s1&t=${t}`;
  assert.strictEqual(R.takesNav(tap(now), now), "take");
  assert.strictEqual(R.takesNav(tap(now - R.NAV_TTL_MS), now), "take"); // exactly at the limit
  assert.strictEqual(R.takesNav(tap(now - R.NAV_TTL_MS - 1), now), "drop");
  assert.strictEqual(R.takesNav("/?ws=s1", now), "take"); // a stash with no time
});

test("the page's address names a session, a dashboard, or a lead or thread not made yet", () => {
  assert.strictEqual(R.threadHref({ kind: "session", id: "0a1b" }), "/?s=0a1b");
  assert.strictEqual(R.threadHref({ kind: "dash", ws: "ws1" }), "/?ws=ws1&tab=dashboard");
  assert.strictEqual(R.threadHref({ kind: "draft", ws: "ws1", as: "thread" }), "/?ws=ws1&new=thread");
  assert.strictEqual(R.threadHref({ kind: "draft", ws: "ws1", as: "lead" }), "/?ws=ws1&new=lead");
  assert.strictEqual(R.threadHref({ kind: "none" }), "/");
  assert.strictEqual(R.threadHref(null), "/");
  for (const sel of [{ kind: "session", id: "0a1b" }, { kind: "dash", ws: "ws1" }, { kind: "draft", ws: "ws1", as: "thread" }, { kind: "draft", ws: "ws1", as: "lead" }, { kind: "repo", ws: "ws1" }, { kind: "none" }]) {
    assert.deepStrictEqual(R.parseThread(R.threadHref(sel).split("?")[1] || ""), sel);
  }
});

test("an address that names nothing, or only a group, shows no session", () => {
  assert.deepStrictEqual(R.parseThread(""), { kind: "none" });
  assert.deepStrictEqual(R.parseThread("?w=mixed&ws="), { kind: "none" }, "an empty ws is not a workspace");
  assert.deepStrictEqual(R.parseThread("?s=abc&ws=ws1"), { kind: "session", id: "abc" }, "a session wins over a draft");
});

// The daemon's attention alerts open exactly "/?ws=<id>" (api/notifier.go),
// and older links add a w=: that means "go to this repo", never a new session.
test("a bare ?ws= is a repo to go to; only new=lead or new=thread makes a draft", () => {
  for (const q of ["?ws=ws1", "?w=win-a&ws=ws1", "?ws=ws1&w=win-a&t=5", "?ws=ws1&new=something", "?ws=ws1&g=w1"]) {
    assert.deepStrictEqual(R.parseThread(q), { kind: "repo", ws: "ws1" }, q);
  }
  assert.deepStrictEqual(R.parseThread("?ws=ws1&new=lead"), { kind: "draft", ws: "ws1", as: "lead" });
  assert.deepStrictEqual(R.parseThread("?ws=ws1&new=thread&g=w1"), { kind: "draft", ws: "ws1", as: "thread" });
  assert.deepStrictEqual(R.parseThread("?w=win-a&ws=ws1&tab=dashboard"), { kind: "dash", ws: "ws1" });
  assert.deepStrictEqual(R.parseThread("?s=x&w=win-a"), { kind: "session", id: "x" });
  assert.deepStrictEqual(R.parseThread("?settings=keys"), { kind: "none" });
});
