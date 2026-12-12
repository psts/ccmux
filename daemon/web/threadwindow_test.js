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
  const turns = [user("u0"), ...Array.from({ length: 2 * Win.PARTS }, (_, i) => (i % 10 === 9 ? said("s" + i) : tool("x" + i)))];
  const { at } = Win.place(Win.fresh("k"), "k", turns);
  assert.ok(at > 0 && turns[at].info.id.startsWith("s"), "cut at Claude's words, not back at the only prompt");
  assert.ok(turns.length - at >= Win.PARTS, "at least the budget is drawn");
});

test("a conversation with nowhere to cut is drawn whole", () => {
  const turns = [user("u0"), ...Array.from({ length: 2 * Win.PARTS }, (_, i) => tool("x" + i))];
  assert.equal(Win.place(Win.fresh("k"), "k", turns).at, 0);
});

test("fewer parts than the window draws them all, with no Show earlier", () => {
  const turns = conversation(Win.PARTS / 2);
  const { at } = Win.place(Win.fresh("k"), "k", turns);
  assert.equal(at, 0);
  assert.equal(Win.more(at), null);
});

test("the newest turns are drawn first, and each Show earlier adds a step more", () => {
  const turns = Array.from({ length: 1000 }, (_, i) => user("u" + i));
  let { win, at } = Win.place(Win.fresh("k"), "k", turns);
  assert.equal(at, 1000 - Win.PARTS);
  assert.deepEqual(Win.more(at), { kind: "more", id: "more", text: `${1000 - Win.PARTS} earlier messages not shown.` });
  win = Win.grow(win, turns);
  assert.equal(Win.place(win, "k", turns).at, Math.max(0, 1000 - 2 * Win.PARTS));
  for (let i = 0; i < Math.ceil(1000 / Win.PARTS); i++) win = Win.grow(win, turns);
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
  assert.equal(other.at, 1000 - Win.PARTS);
  assert.equal(other.win.key, "b");
});

test("the empty conversation before a snapshot does not settle on drawing it all", () => {
  const empty = Win.place(Win.fresh("k"), "k", []);
  assert.equal(empty.at, 0);
  const turns = Array.from({ length: 1000 }, (_, i) => user("u" + i));
  assert.equal(Win.place(empty.win, "k", turns).at, 1000 - Win.PARTS);
});

test("a window whose first turn is gone (a rewind) starts again from the newest turns, never all of it", () => {
  const turns = Array.from({ length: 1000 }, (_, i) => user("u" + i));
  const { win } = Win.place(Win.fresh("k"), "k", turns);
  const rewound = turns.filter((t) => t.info.id !== win.from);
  const again = Win.place(win, "k", rewound);
  assert.equal(again.at, rewound.length - Win.PARTS);
});

// --- sized in parts: Claude's turns are small, Antigravity's large ---

// partsFrom is how many parts are drawn from index at to the end.
const partsFrom = (turns, at) => turns.slice(at).reduce((n, t) => n + Win.size(t), 0);

// claudeShaped is n turns of 1 to 3 parts each, every kind among them.
function claudeShaped(n, seed = 3) {
  const out = conversation(n, seed);
  return out.map((t, i) => (i % 3 === 2 && t.info.role === "assistant" && t.parts.length ? { ...t, parts: [...t.parts, { id: t.info.id + ".x", type: "reasoning", text: "hmm" }] } : t));
}

// agyTurn is one Antigravity assistant turn: k parts, a run of tool calls
// and thoughts with a few words among them, ending in words.
function agyTurn(id, k) {
  const parts = [];
  for (let j = 0; j < k - 1; j++) {
    const pid = `${id}.${j}`;
    if (j % 7 === 3) parts.push({ id: pid, type: "text", text: "and so" });
    else if (j % 7 === 5) parts.push({ id: pid, type: "reasoning", text: "hmm" });
    else parts.push({ id: pid, type: "tool", tool: "Bash", callID: "c" + pid, state: { status: "completed", input: { command: "ls" } } });
  }
  parts.push({ id: `${id}.end`, type: "text", text: "done" });
  return { info: { id, role: "assistant" }, parts };
}

// agyShaped is n turns, prompts and ~45-part answers, with one answer of
// 700 parts near the end, as the measured agy session looks.
function agyShaped(n) {
  const out = [];
  for (let i = 0; i < n; i++) {
    if (i % 2 === 0) out.push(user("u" + i));
    else out.push(agyTurn("a" + i, i === n - 21 ? 700 : 30 + (i * 7) % 31));
  }
  return out;
}

for (const [name, make] of [["Claude-shaped", () => claudeShaped(1000)], ["Antigravity-shaped", () => agyShaped(300)]]) {
  test(`${name}: opens with about the budget, never splits a run, and Show earlier adds about the budget more`, () => {
    const turns = make();
    const whole = Work.blocks(turns, "/p", "");
    let { win, at } = Win.place(Win.fresh("k"), "k", turns);
    assert.ok(at > 0, "cut");
    const drawn = partsFrom(turns, at);
    assert.ok(drawn >= Win.PARTS, `at least the budget: ${drawn}`);
    assert.ok(drawn < Win.PARTS + 800, `not nearly all of it: ${drawn} of ${partsFrom(turns, 0)}`);
    const tail = Work.blocks(turns.slice(at), "/p", "");
    assert.deepEqual(tail, whole.slice(whole.length - tail.length));
    win = Win.grow(win, turns);
    const grown = Win.place(win, "k", turns).at;
    assert.ok(grown < at);
    const added = partsFrom(turns, grown) - drawn;
    assert.ok(added >= Win.PARTS || grown === 0, `about the budget more: ${added}`);
    assert.ok(added < Win.PARTS + 800, `not much more: ${added}`);
    const tail2 = Work.blocks(turns.slice(grown), "/p", "");
    assert.deepEqual(tail2, whole.slice(whole.length - tail2.length));
  });
}

test("the Antigravity shape draws far fewer turns than a Claude one", () => {
  const agy = agyShaped(300), claude = claudeShaped(1000);
  const agyTurns = agy.length - Win.place(Win.fresh("k"), "k", agy).at;
  const claudeTurns = claude.length - Win.place(Win.fresh("k"), "k", claude).at;
  assert.ok(agyTurns < Win.PARTS / 10, `agy: ${agyTurns} turns`);
  assert.ok(claudeTurns > Win.PARTS * 0.35, `claude: ${claudeTurns} turns`);
});

test("a last turn bigger than the budget is drawn alone, whole", () => {
  const big = agyTurn("big", Win.PARTS + 341);
  big.parts.unshift({ id: "big.first", type: "text", text: "on it" }); // it opens with words: a safe cut
  const turns = [...Array.from({ length: 50 }, (_, i) => user("u" + i)), big];
  const { at } = Win.place(Win.fresh("k"), "k", turns);
  assert.equal(at, turns.length - 1, "only the big turn, cut before it");
  assert.deepEqual(Win.more(at), { kind: "more", id: "more", text: "50 earlier messages not shown." });
});

test("a big last turn that carries on a run is drawn with where the run began", () => {
  const big = agyTurn("big", Win.PARTS + 100);
  big.parts.unshift({ id: "big.first", type: "tool", tool: "Bash", callID: "cfirst", state: { status: "completed", input: { command: "ls" } } });
  const turns = [user("u0"), said("s1"), user("u2"), tool("x3"), big];
  const { at } = Win.place(Win.fresh("k"), "k", turns);
  assert.equal(at, 2, "back to the prompt the run follows");
});

// --- the cut the daemon makes (api/sessioncut.go) ---

test("the cut falls where testdata/threadcut.json says, as the daemon's does", () => {
  const { vectors } = JSON.parse(require("node:fs").readFileSync(require("node:path").join(__dirname, "testdata", "threadcut.json"), "utf8"));
  assert.ok(vectors.length >= 20);
  for (const v of vectors) {
    const end = v.before ? v.turns.findIndex((t) => t.info.id === v.before) : v.turns.length;
    assert.ok(end >= 0, v.name);
    assert.equal(Win.tailCut(v.turns.slice(0, end), v.budget), v.cut, v.name);
  }
});

test("a cut by tailCut never splits a run of tool calls either", () => {
  for (const seed of [11, 12, 13]) {
    const turns = conversation(300, seed);
    const whole = Work.blocks(turns, "/p", "");
    for (const budget of [3, 40, 200]) {
      const cut = Win.tailCut(turns, budget);
      const tail = Work.blocks(turns.slice(cut), "/p", "");
      assert.deepEqual(tail, whole.slice(whole.length - tail.length), `seed ${seed}, budget ${budget}`);
    }
  }
});
