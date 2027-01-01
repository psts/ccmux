// node --test threadboard_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const B = require("./threadboard.js");
const L = require("./tasklist.js");

const sess = (id, over) => ({ id, state: "running", attention: "needs_input", attentionReason: "question", attentionSince: 100, ...over });
const waiting = (over) => B.waiting({ sessions: [], asks: [], tasks: [], partNeeds: L.repoNeedsPerson, ...over });
const keys = (list) => list.map((e) => e.key + (e.gone ? "!" : ""));

test("one tile for each session that waits, the longest wait first, and none for a turn that finished", () => {
  const out = waiting({
    sessions: [
      sess("new", { attentionSince: 300 }), sess("old", { attentionSince: 100 }), sess("keyed", { attention: "running", attentionSince: 0 }),
      sess("done", { attention: "done", attentionReason: "finished" }), sess("turn", { attentionReason: "finished" }),
      sess("slept", { state: "asleep" }), sess("ended", { state: "done" }),
    ],
    asks: [{ sessionId: "keyed", createdAt: 200 }, { sessionId: "new", createdAt: 250 }, { sessionId: "ended", createdAt: 1 }],
  });
  assert.deepEqual(keys(out), ["sold", "skeyed", "snew"]);
  assert.deepEqual(out.map((e) => [e.card, e.since]), [[true, 100], [false, 200], [true, 250]], "a session with a card and an ask has one tile, and waits since the first");
});

test("a session whose state could not be read keeps its tile, and a wait with no start is the longest", () => {
  assert.deepEqual(keys(waiting({ sessions: [sess("a"), sess("lost", { state: "unknown", attentionSince: 0 })] })), ["slost", "sa"]);
});

test("a task that needs a person is on its builder's tile, and on one of its own when no builder is left", () => {
  const part = (repo, sessionId, status) => ({ repo, repoPath: "/p/" + repo, sessionId, status });
  const tasks = [
    { id: 7, status: "needs_you", updatedAt: 50, parts: [part("app", "b1", "needs_you"), part("api", "b2", "ready")] },
    { id: 8, status: "merge_failed", updatedAt: 20, parts: [part("app", "gone", "ready")] },
  ];
  const out = waiting({ sessions: [sess("b1", { attention: "done" }), sess("b2", { attention: "done" })], tasks });
  assert.deepEqual(keys(out), ["t8", "sb1"], "the part that is done has no tile");
  assert.deepEqual(out[1].tasks.map((t) => t.id), [7]);
});

test("while held nothing moves: a tile that left stays in place, and a new one goes last even when it waited longer", () => {
  const shown = waiting({ sessions: [sess("a"), sess("b", { attentionSince: 200 })] });
  const live = waiting({ sessions: [sess("b", { attentionSince: 200 }), sess("older", { attentionSince: 10 })] });
  const held = B.arrange(shown, live, true);
  assert.deepEqual(keys(held), ["sa!", "sb", "solder"]);
  assert.deepEqual(keys(B.arrange(held, live, false)), ["solder", "sb"], "let go, it leaves and the order is the wait's");
});

test("a session with an answer whose fate is unheard keeps a place, ended or not; one that waits anyway is an ordinary tile", () => {
  const sessions = [sess("waits"), sess("over", { state: "done" }), sess("quiet", { attention: "running" })];
  assert.deepEqual(keys(waiting({ sessions, unheard: ["waits", "over"] })), ["sover!", "swaits"]);
});

test("how long, and which words a tile shows", () => {
  const min = 60000;
  assert.deepEqual([0, 100 * min - 20000, 60 * min, 30 * min].map((since) => B.waited(since, 100 * min)), ["", "just now", "40 min", "1 h"]);
  assert.equal(B.waited(1, 2 * 1440 * min), "2 d");
  assert.deepEqual(B.context([{ kind: "user", id: 1 }, { kind: "claude", id: 2 }, { kind: "work", id: 3 }, { kind: "claude", id: 4 }, { kind: "error", id: 5 }]).map((b) => b.id), [2, 4, 5]);
});
