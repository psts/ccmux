// Rules of route.js: which window a browser window shows, and what a relaunch
// brings back. Run: node --test daemon/web/route_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert");
const R = require("./route.js");

function memStorage() {
  const m = new Map();
  return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, String(v)) };
}

test("the address round-trips window and session", () => {
  assert.deepStrictEqual(R.parse(R.href("win-1", "ws-2").split("?")[1]), { w: "win-1", ws: "ws-2" });
  assert.strictEqual(R.href("", ""), "/old.html"); // the terminal page's links stay on it
  assert.deepStrictEqual(R.parse("?ws=ws-9"), { w: "", ws: "ws-9" }); // a notification link from before
});

test("a session's window comes from the shared membership", () => {
  const windows = [{ id: "a", workspaceIds: ["s1"] }, { id: "b", workspaceIds: ["s2", "s3"] }];
  assert.strictEqual(R.windowOf(windows, "s3"), "b");
  assert.strictEqual(R.windowOf(windows, "loose"), "");
});

test("each window remembers its own last session", () => {
  const s = memStorage();
  R.remember(s, "a", "s1");
  R.remember(s, "b", "s2");
  assert.strictEqual(R.recall(s, "a"), "s1");
  assert.strictEqual(R.recall(s, "b"), "s2");
  assert.strictEqual(R.recall(s, "c"), "");
});

test("a quit brings back every window that was open, once", () => {
  const s = memStorage();
  R.beat(s, "p1", "mixed", 1000);
  R.beat(s, "p2", "chartlabs", 1000);
  R.ended(s, "p1", 5000);
  R.ended(s, "p2", 5001);
  assert.deepStrictEqual(R.takeRestoreSet(s, "new", new Set()), ["mixed", "chartlabs"]);
  assert.deepStrictEqual(R.takeRestoreSet(s, "new", new Set()), []);
});

test("a window closed by hand long before the quit stays closed", () => {
  const s = memStorage();
  R.beat(s, "p1", "mixed", 0);
  R.beat(s, "p2", "chartlabs", 0);
  R.ended(s, "p1", 1000);
  R.ended(s, "p2", 1000 + R.BURST_MS + 1);
  assert.deepStrictEqual(R.takeRestoreSet(s, "new", new Set()), ["chartlabs"]);
});

test("Cmd+N while other windows are open restores nothing and forgets nothing", () => {
  const s = memStorage();
  R.beat(s, "p1", "mixed", 0);
  assert.deepStrictEqual(R.takeRestoreSet(s, "new", new Set(["p1"])), []);
  R.ended(s, "p1", 10);
  assert.deepStrictEqual(R.takeRestoreSet(s, "new", new Set()), ["mixed"]);
});

test("a reload is not a goodbye", () => {
  const s = memStorage();
  R.beat(s, "p1", "mixed", 0);
  R.ended(s, "p1", 10);
  R.beat(s, "p1", "mixed", 11); // the same browser window, reloaded
  assert.deepStrictEqual(R.takeRestoreSet(s, "p1", new Set()), []);
});

test("a window that crashed counts as gone at its last beat; the picker is not restored", () => {
  const s = memStorage();
  R.beat(s, "p1", "mixed", 100);
  R.beat(s, "p2", "", 100);
  assert.deepStrictEqual(R.takeRestoreSet(s, "new", new Set()), ["mixed"]);
});

test("unreadable storage means nothing remembered, never a throw", () => {
  const broken = { getItem: () => { throw new Error("blocked"); }, setItem: () => { throw new Error("blocked"); } };
  assert.strictEqual(R.recall(broken, "a"), "");
  R.beat(broken, "p1", "a", 1);
  assert.deepStrictEqual(R.takeRestoreSet(broken, "p1", new Set()), []);
});

test("a browser window keeps its window unless the session belongs to another", () => {
  const windows = [{ id: "a", workspaceIds: ["s1"] }, { id: "b", workspaceIds: ["s2"] }];
  assert.strictEqual(R.bootTarget(windows, "a", "s2"), "b"); // s2 moved to b after the link was made
  assert.strictEqual(R.bootTarget(windows, "gone", "s1"), "a"); // window deleted
  assert.strictEqual(R.bootTarget(windows, "a", ""), "a");
  assert.strictEqual(R.bootTarget(windows, "gone", ""), "");
  // A session in no window, live (AVAILABLE) or deleted, leaves the address's
  // window to stand; pagewin.js decides whether it can be shown there.
  assert.strictEqual(R.bootTarget(windows, "a", "loose"), "a");
  assert.strictEqual(R.bootTarget(windows, "a", "deleted"), "a");
  assert.strictEqual(R.bootTarget(windows, "", "loose"), "");
  assert.strictEqual(R.bootTarget(windows, "gone", "deleted"), "");
});

test("a missed tap is taken by whoever reads it, unless it is stale", () => {
  const now = 1000000;
  const tap = (t) => `/?w=a&ws=s1&t=${t}`;
  assert.strictEqual(R.takesNav(tap(now), now), "take");
  assert.strictEqual(R.takesNav(tap(now - R.NAV_TTL_MS), now), "take"); // exactly at the limit
  assert.strictEqual(R.takesNav(tap(now - R.NAV_TTL_MS - 1), now), "drop");
  assert.strictEqual(R.takesNav("/?ws=s1", now), "take"); // a stash from before windows
});

test("a launch opens every open window, the one last on screen first", () => {
  assert.deepStrictEqual(R.launchSet(["a", "b", "c"], ["b"]), ["b", "a", "c"]);
  assert.deepStrictEqual(R.launchSet(["a", "b"], []), ["a", "b"]); // nothing remembered
  assert.deepStrictEqual(R.launchSet(["a", "b"], ["gone", "b"]), ["b", "a"]); // closed since
  assert.deepStrictEqual(R.launchSet([], ["a"]), []);
});

test("a reload knows its page; a new window does not", () => {
  const s = memStorage();
  assert.strictEqual(R.known(s, "p1"), false);
  R.beat(s, "p1", "", 1);
  assert.strictEqual(R.known(s, "p1"), true);
  assert.strictEqual(R.known(s, "p2"), false);
});

// A fake browser window: its opener, the windows it opened, and the ccmux
// window it shows.
function fakeWin(w, opener) {
  const kids = [];
  const win = { opener: opener || null, closed: false, ccmuxPage: { current: () => w, kids: () => kids } };
  if (opener) opener.ccmuxPage.kids().push(win);
  return win;
}

test("a window reaches its opener, its siblings and their children, not a window opened by hand", () => {
  const first = fakeWin("mixed");
  const chart = fakeWin("chartlabs", first);
  const saac = fakeWin("saac", first);
  const grand = fakeWin("other", saac);
  const byHand = fakeWin("chartlabs"); // Cmd+N: no opener, nobody opened it
  assert.deepStrictEqual(new Set(R.reachable(chart)), new Set([first, saac, grand]));
  assert.strictEqual(R.showing(saac, "chartlabs"), chart);
  assert.strictEqual(R.showing(chart, "mixed"), first);
  assert.strictEqual(R.showing(byHand, "mixed"), null);
  assert.strictEqual(R.showing(first, ""), null);
});

test("a closed window, or one of another origin, is not reached", () => {
  const first = fakeWin("mixed");
  const chart = fakeWin("chartlabs", first);
  chart.closed = true;
  const foreign = { closed: false, get ccmuxPage() { throw new Error("cross-origin"); } };
  first.ccmuxPage.kids().push(foreign);
  assert.strictEqual(R.showing(first, "chartlabs"), null);
  assert.deepStrictEqual(R.reachable(first), []);
});

test("another window shows w only while it is open and says so", () => {
  const s = memStorage();
  R.beat(s, "me", "mixed", 1);
  assert.strictEqual(R.othersShow(s, "me", "mixed"), false); // only this window
  R.beat(s, "p2", "chartlabs", 1);
  assert.strictEqual(R.othersShow(s, "me", "chartlabs"), true);
  R.ended(s, "p2", 2);
  assert.strictEqual(R.othersShow(s, "me", "chartlabs"), false);
  assert.strictEqual(R.othersShow(s, "me", ""), false);
});

test("the thread page's address names a session, a dashboard, or a lead or thread not made yet", () => {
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

test("a thread address that names nothing, or the lens's own fields, shows no session", () => {
  assert.deepStrictEqual(R.parseThread(""), { kind: "none" });
  assert.deepStrictEqual(R.parseThread("?w=mixed&ws="), { kind: "none" }, "an empty ws is not a workspace");
  assert.deepStrictEqual(R.parseThread("?s=abc&ws=ws1"), { kind: "session", id: "abc" }, "a session wins over a draft");
  // And the lens's own parse is as it was: it reads w and ws, nothing else.
  assert.deepStrictEqual(R.parse("?s=abc"), { w: "", ws: "" });
});

// The daemon's attention alerts open exactly "/?ws=<id>" (api/notifier.go),
// and sw.js may add a w=: that means "go to this repo", never a new session.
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

test("a role agent that runs as a session opens on the thread page", () => {
  assert.equal(R.sessionHome({ id: "h", agent: "radar", status: "cold" }), true, "an agent's home with no terminal behind it");
  assert.equal(R.sessionHome({ id: "h", agent: "radar", panes: [] }), true);
  assert.equal(R.sessionHome({ id: "h", agent: "radar", panes: [{ id: "p" }] }), false, "an agent still in a terminal opens there");
  assert.equal(R.sessionHome({ id: "r", panes: null }), false, "a repo is never one");
  assert.equal(R.sessionHome(undefined), false);
  const sessions = [
    { id: "t1", workspaceId: "h", kind: "", state: "running" },
    { id: "old", workspaceId: "h", kind: "agent", state: "done" },
    { id: "a1", workspaceId: "h", kind: "agent", state: "asleep" },
  ];
  assert.equal(R.agentSessionHref(sessions, "h"), "/?s=a1", "its session that has not ended, asleep or not");
  assert.equal(R.agentSessionHref(sessions, "other"), "", "a home with no session yet");
  assert.equal(R.agentSessionHref(undefined, "h"), "");
});
