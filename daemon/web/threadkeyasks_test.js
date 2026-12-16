// node --test threadkeyasks_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const A = require("./threadkeyasks.js");
const Model = require("./threadmodel.js");

const ask = (over) => ({ id: 1, sessionId: "s1", project: "app", who: "app", keys: [{ name: "PROD", note: "Live" }], command: "./deploy", createdAt: 1, endsAt: 2, ...over });
const clock = (ms) => `t${ms}`;

test("a session waits while it has an open ask, whatever its own signals say, and no longer", () => {
  const list = [{ id: "s1", state: "running", attention: "running" }, { id: "s2", state: "running", attention: "running" }, { id: "s3", state: "done" }, { id: "s4", state: "asleep" }];
  const states = () => list.map(Model.stateOf);
  assert.equal(A.mark(list, [ask(), ask({ id: 2, sessionId: "s3" }), ask({ id: 3, sessionId: undefined })]), true);
  assert.deepEqual(states(), ["waiting", "running", "ended", "asleep"]);
  assert.equal(A.mark(list, [ask(), ask({ id: 2, sessionId: "s3" })]), false, "nothing new to draw");
  list[0].attention = "idle"; // the agent's own signal
  assert.equal(Model.stateOf(list[0]), "waiting");
  assert.equal(A.mark(list, []), true);
  assert.deepEqual(states(), ["idle", "running", "ended", "asleep"]);
});

test("where a page cannot answer it says where to", () => {
  const here = "https://d.example.invalid";
  assert.equal(A.off({ cannot: "", origin: here }, here, "/x"), null);
  assert.match(A.off({ cannot: "this-machine", origin: here }, here, "/x").text, /another device/);
  assert.match(A.off({ cannot: "new-word", origin: here }, here, "/x").text, /cannot answer/);
  assert.equal(A.off({ cannot: "", origin: here }, "https://dev.example.invalid", A.pathOf(ask())).link, here + "/threads.html?s=s1");
  assert.equal(A.pathOf(ask({ sessionId: undefined })), "/threads.html?settings=keys");
});

test("a card says who wants which keys, what each is for, and that a long command was cut", () => {
  assert.deepEqual(A.card(ask(), clock), { title: "app wants to use PROD", when: "asked t1, waits until t2", keys: [{ name: "PROD", note: "Live" }], command: "./deploy", cut: "" });
  const c = A.card(ask({ who: "app-task-7", cut: 12, keys: [{ name: "A" }, { name: "B" }, { name: "C" }] }), clock);
  assert.equal(c.title, "app-task-7 (app) wants to use A, B and C");
  assert.match(c.keys[0].note, /No note/);
  assert.match(c.cut, /12 more characters are not shown/);
});
