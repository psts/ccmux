// node --test threadkeys_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const K = require("./threadkeys.js");

const ago = (t) => `${t} ago`;
const app = { kind: "repo", id: "ws/1", name: "app" };
const scopes = [{ scope: "repo", scopeId: "/p/app" }, { scope: "window", scopeId: "w1" }, { scope: "global", scopeId: "" }];
const levels = K.levels(app, scopes, (id) => ({ w1: "Shop" })[id]);

test("each level is called by its name, and a key for it goes to its own address", () => {
  assert.deepEqual(levels.map((l) => [l.scope, l.name, l.pick, l.path]), [
    ["repo", "app", "Only app", "/v1/workspaces/ws%2F1/keys"],
    ["window", "Shop", "Every project in Shop", "/v1/windows/w1/keys"],
    ["global", "Everywhere", "Everywhere", "/v1/keys"],
  ]);
  assert.deepEqual(K.levels({ kind: "window", id: "w1", name: "Shop" }, scopes.slice(1), () => "").map((l) => l.name), ["Shop", "Everywhere"]);
  assert.deepEqual(K.levels({ kind: "all" }, scopes.slice(2), () => "").map((l) => l.path), ["/v1/keys"]);
});

test("tabs count their keys, and a key a closer level replaces says which", () => {
  const keys = [
    { id: 1, scope: "repo", name: "STRIPE", note: "Own account", lastUsedAt: 5 },
    { id: 2, scope: "window", name: "STRIPE", note: "", replacedBy: "repo", lastUsedAt: 9 },
    { id: 3, scope: "window", name: "DNS", note: "", lastUsedAt: 0 },
  ];
  assert.deepEqual(K.tabs(levels, keys).map((t) => t.count), [1, 2, 0]);
  assert.deepEqual(K.rows(keys, "repo", levels, ago), [{ id: 1, name: "STRIPE", note: "Own account", ask: false, off: false, state: "Last used 5 ago" }]);
  assert.deepEqual(K.rows(keys, "window", levels, ago).map((r) => [r.name, r.off, r.state]), [["STRIPE", true, "Not used here: app has its own."], ["DNS", false, "Never used"]]);
});

test("a form is refused for a bad name, no value or a long note", () => {
  const form = { name: " OK_1 ", note: "", value: "v" };
  assert.equal(K.check(form), "");
  assert.match(K.check({ ...form, name: " " }), /Give it a name/);
  for (const name of ["1A", "A-B", "A B", "Å"]) assert.match(K.check({ ...form, name }), /letters, numbers and _/);
  assert.match(K.check({ ...form, value: "" }), /Paste the value/);
  assert.equal(K.check({ ...form, note: "å".repeat(80) }), "");
  assert.match(K.check({ ...form, note: "å".repeat(81) }), /1 character too long/);
  assert.equal(K.check({ id: 3, name: "A", note: "", value: "" }), "", "an edit may leave the value alone");
});

test("an edit sends only what changed, and an empty value keeps the one there is", () => {
  assert.deepEqual(K.body({ name: " A ", note: " n ", value: " v " }), { name: "A", note: "n", value: " v " }, "a value is sent as it was typed");
  assert.deepEqual(K.body({ id: 1, name: "A", was: "n", note: "n", value: "" }), {});
  assert.deepEqual(K.body({ id: 1, name: "A", was: "n", note: "", value: "" }), { note: "" });
  assert.deepEqual(K.body({ id: 1, name: "A", was: "n", note: "n", value: "v" }), { value: "v" });
});

test("a paste of several lines is refused, since the field would join them", () => {
  assert.match(K.pasteProblem("a\nb"), /more than one line/);
  assert.match(K.pasteProblem("a\r\nb\r\n"), /more than one line/);
  assert.equal(K.pasteProblem("abc\n"), "");
  assert.equal(K.pasteProblem(null), "");
});

test("the use log says who did what, with the command", () => {
  assert.deepEqual(K.uses([
    { at: 1, scope: "window", name: "A", action: "used", who: "app-task-7", command: "curl [A]" }, { at: 2, name: "B", action: "added", who: "pat" }, { at: 3, name: "C", action: "moved", who: "" },
  ], levels, ago).map((u) => [u.when, u.name, u.level, u.text, u.command]), [["1 ago", "A", "Shop", "used by app-task-7", "curl [A]"], ["2 ago", "B", "", "added by pat", ""], ["3 ago", "C", "", "moved someone", ""]]);
  assert.equal(K.uses([{ at: 1, scope: "global", name: "A", action: "added", who: "pat" }], levels.slice(2), ago)[0].level, "", "one level needs no name");
});

test("a copy and a show are in the use log with the device", () => {
  assert.deepEqual(K.uses([
    { at: 1, name: "A", action: "copied", who: "pat", device: "iPhone, passkey Mac" }, { at: 2, name: "A", action: "shown", who: "", device: "" },
  ], [], ago).map((u) => u.text), ["copied by pat on iPhone, passkey Mac", "shown to someone"]);
});

test("Ask me first is sent when it was ticked or changed, and taking it off or a new value wants a touch", () => {
  const form = (over) => ({ id: 1, name: "A", note: "n", was: "n", value: "", ask: true, asked: true, ...over });
  assert.deepEqual(K.body({ name: "A", note: "", value: "v", ask: true }), { name: "A", note: "", value: "v", ask: true });
  assert.deepEqual(K.body({ name: "A", note: "", value: "v", ask: false }), { name: "A", note: "", value: "v" });
  const cases = [
    [{}, {}, false], [{ note: "m" }, { note: "m" }, false],
    [{ ask: false }, { ask: false }, true], [{ value: "v" }, { value: "v" }, true],
    [{ asked: false }, { ask: true }, false], [{ asked: false, value: "v" }, { value: "v", ask: true }, false],
    [{ asked: false, ask: false, value: "v" }, { value: "v" }, false],
  ];
  for (const [over, body, touch] of cases) {
    assert.deepEqual(K.body(form(over)), body);
    assert.equal(K.needsTouch(form(over)), touch, JSON.stringify(over));
  }
  assert.equal(K.needsTouch({ name: "A", note: "", value: "v", ask: true }), false, "a new key");
});

test("the use log says who asked, who answered and what came of it", () => {
  assert.deepEqual(K.uses(["asked", "allowed", "denied", "expired", "ask-on", "ask-off"].map((action) => ({ at: 1, name: "A", action, who: "pat" })), [], ago).map((u) => u.text),
    ["asked for by pat", "allowed once by pat", "denied by pat", "no longer waits: the ask ended unused, from pat", "set to ask first by pat", "set to ask no more by pat"]);
});
