// node --test threadloginasks_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const A = require("./threadloginasks.js");
const Model = require("./threadmodel.js");

const ask = (over) => ({ id: 1, kind: "login", sessionId: "s1", project: "app", who: "app", name: "tree", site: "tree.example.com", address: "https://tree.example.com/home", why: "to read the tree", createdAt: 1, endsAt: 2, ...over });
const clock = (ms) => `t${ms}`;

test("a session waits while it has an open login card, whatever its own signals say, and no longer", () => {
  const list = [{ id: "s1", state: "running", attention: "running" }, { id: "s2", state: "running", attention: "running" }, { id: "s3", state: "done" }];
  const states = () => list.map(Model.stateOf);
  assert.equal(A.mark(list, [ask(), ask({ id: 2, sessionId: "s3" })]), true);
  assert.deepEqual(states(), ["waiting", "running", "ended"]);
  assert.equal(A.mark(list, [ask(), ask({ id: 2, sessionId: "s3" })]), false, "nothing new to draw");
  list[0].attention = "idle"; // the agent's own signal
  assert.equal(Model.stateOf(list[0]), "waiting");
  // A key's ask and a login's card are marks of their own.
  list[1].keyAsk = true;
  assert.equal(A.mark(list, []), true);
  assert.deepEqual(states(), ["idle", "waiting", "ended"]);
});

test("a card that asks to log in names the project and the site, and says how; its buttons are Open, Done and No", () => {
  const c = A.card(ask(), clock);
  assert.equal(c.title, "app needs a login for tree.example.com");
  assert.equal(c.when, "asked t1, waits until t2");
  assert.equal(c.site, "tree: https://tree.example.com/home");
  assert.equal(c.why, "to read the tree");
  assert.match(c.how, /^app cannot go on until someone is signed in\. Press Open: .*then press Done\.$/);
  assert.match(A.card(ask({ who: "app-task-7", why: "  " }), clock).how, /^app-task-7 \(app\) cannot go on/);
  assert.equal(A.card(ask({ why: undefined }), clock).why, "");
  assert.deepEqual(A.buttons(ask()).map((b) => [b.do, b.label]), [["open", "Open"], ["done", "Done"], ["no", "No"]]);
  assert.equal(A.pathOf(ask()), "/threads.html?s=s1");
});

test("a card that asks for the use says who wants which login; its buttons are Allow and No", () => {
  const c = A.card(ask({ kind: "use", who: "app-task-7" }), clock);
  assert.equal(c.title, "app-task-7 (app) wants to use the login tree");
  assert.match(c.how, /a tab of its own/);
  assert.deepEqual(A.buttons(ask({ kind: "use" })).map((b) => [b.do, b.label]), [["allow", "Allow"], ["no", "No"]]);
});

test("Open leaves a card standing, every other word the daemon took closes it", () => {
  assert.deepEqual(["open", "done", "allow", "no"].map(A.closes), [false, true, true, true]);
});
