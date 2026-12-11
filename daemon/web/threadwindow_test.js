// node --test threadwindow_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const Win = require("./threadwindow.js");
const Work = require("./threadwork.js");

const user = (id, text = "do it") => ({ info: { id, role: "user" }, parts: [{ id: id + ".0", type: "text", text }] });
const note = (id) => ({ info: { id, role: "note" }, parts: [{ id: id + ".0", type: "text", text: "a note" }] });
const said = (id, text = "done") => ({ info: { id, role: "assistant" }, parts: [{ id: id + ".0", type: "text", text }] });
const tool = (id) => ({ info: { id, role: "assistant" }, parts: [{ id: id + ".0", type: "tool", tool: "Bash", callID: "c" + id, state: { status: "completed", input: { command: "ls" } } }] });
const think = (id) => ({ info: { id, role: "assistant" }, parts: [{ id: id + ".0", type: "reasoning", text: "hmm" }] });
const toolThenText = (id) => ({ info: { id, role: "assistant" }, parts: [tool(id).parts[0], { id: id + ".1", type: "text", text: "and so" }] });
const failed = (id) => ({ info: { id, role: "assistant", error: { name: "boom" } }, parts: [] });

// conversation is n turns in a mix that has every kind of turn, long runs
// of tool calls among them, from a seeded pseudo-random walk.
function conversation(n, seed = 7) {
  const makers = [user, note, said, tool, tool, tool, think, toolThenText, failed];
  const out = [];
  let x = seed;
  for (let i = 0; i < n; i++) {
    x = (x * 1103515245 + 12345) % 2147483648;
    out.push(makers[x % makers.length]("t" + i));
  }
  return out;
}

test("a cut never splits a run of tool calls: the blocks after it are the tail of the whole conversation's, ids and all", () => {
  for (const seed of [1, 2, 3, 4, 5, 6, 7, 8]) {
    const turns = conversation(400, seed);
    const whole = Work.blocks(turns, "/p", "");
    for (let i = 0; i < turns.length; i += 7) {
      const cut = Win.cutAt(turns, i);
      assert.ok(cut <= Math.max(i, 0));
      const tail = Work.blocks(turns.slice(cut), "/p", "");
      assert.deepEqual(tail, whole.slice(whole.length - tail.length), `seed ${seed}, cut ${cut} for ${i}`);
    }
  }
});

test("a long run of tool calls is cut where Claude spoke, not only at a prompt", () => {
  const turns = [user("u0"), ...Array.from({ length: 400 }, (_, i) => (i % 10 === 9 ? said("s" + i) : tool("x" + i)))];
  const { at } = Win.place(Win.fresh("k"), "k", turns);
  assert.ok(at > 0 && turns[at].info.id.startsWith("s"), "cut at Claude's words, not back at the only prompt");
  assert.ok(turns.length - at >= Win.STEP);
});

test("a conversation with nowhere to cut is drawn whole", () => {
  const turns = [user("u0"), ...Array.from({ length: 300 }, (_, i) => tool("x" + i))];
  assert.equal(Win.place(Win.fresh("k"), "k", turns).at, 0);
});

test("fewer turns than the window draws them all, with no Show earlier", () => {
  const turns = conversation(Win.STEP - 1);
  const { at } = Win.place(Win.fresh("k"), "k", turns);
  assert.equal(at, 0);
  assert.equal(Win.more(at), null);
});

test("the newest turns are drawn first, and each Show earlier adds a step more", () => {
  const turns = Array.from({ length: 1000 }, (_, i) => user("u" + i));
  let { win, at } = Win.place(Win.fresh("k"), "k", turns);
  assert.equal(at, 1000 - Win.STEP);
  assert.deepEqual(Win.more(at), { kind: "more", id: "more", text: "850 earlier messages not shown." });
  win = Win.grow(win, turns);
  assert.equal(Win.place(win, "k", turns).at, 1000 - 2 * Win.STEP);
  for (let i = 0; i < 10; i++) win = Win.grow(win, turns);
  assert.equal(Win.place(win, "k", turns).at, 0, "grown to the start: all of it");
  assert.equal(win.from, "");
});

test("turns streaming in at the end leave the cut where it is", () => {
  const turns = Array.from({ length: 500 }, (_, i) => user("u" + i));
  const first = Win.place(Win.fresh("k"), "k", turns);
  turns.push(user("new1"), said("new2"), user("new3"));
  const later = Win.place(first.win, "k", turns);
  assert.equal(later.at, first.at);
  assert.equal(later.win, first.win, "the same window: nothing to keep anew");
});

test("another key (another session, an earlier conversation) starts again from the newest turns", () => {
  const turns = Array.from({ length: 1000 }, (_, i) => user("u" + i));
  let { win } = Win.place(Win.fresh("a"), "a", turns);
  win = Win.grow(win, turns);
  const other = Win.place(win, "b", turns);
  assert.equal(other.at, 1000 - Win.STEP);
  assert.equal(other.win.key, "b");
});

test("the empty conversation before a snapshot does not settle on drawing it all", () => {
  const empty = Win.place(Win.fresh("k"), "k", []);
  assert.equal(empty.at, 0);
  const turns = Array.from({ length: 1000 }, (_, i) => user("u" + i));
  assert.equal(Win.place(empty.win, "k", turns).at, 1000 - Win.STEP);
});

test("a window whose first turn is gone (a rewind) starts again from the newest turns, never all of it", () => {
  const turns = Array.from({ length: 1000 }, (_, i) => user("u" + i));
  const { win } = Win.place(Win.fresh("k"), "k", turns);
  const rewound = turns.filter((t) => t.info.id !== win.from);
  const again = Win.place(win, "k", rewound);
  assert.equal(again.at, rewound.length - Win.STEP);
});
