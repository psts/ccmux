// node --test threadolder_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const Older = require("./threadolder.js");
const Stream = require("./threadstream.js");

const cut = (earlier) => Object.assign(Stream.fresh(), { boot: "b1", earlier, turns: [{ info: { id: "u9", role: "user" }, parts: [] }] });

test("the line above a cut conversation says how much is above, that it is being read, or why it was not", () => {
  assert.equal(Older.more(cut(0)), null, "whole: no line");
  assert.deepEqual(Older.more(cut(1)), { kind: "more", id: "more", state: "idle", text: "1 earlier message not shown." });
  assert.equal(Older.more(Object.assign(cut(7), { reading: true })).text, "Loading earlier…");
  assert.equal(Older.more(Object.assign(cut(7), { failed: "boom" })).state, "failed");
});

test("one read at a time, kept on its stream, and only an idle line in view starts one", async () => {
  let s = cut(5), calls = [], answer = Promise.resolve({ t: "before" }), prepended = [];
  const o = Older.create({ call: (m, p) => { calls.push(p); return answer; }, stream: () => s, sid: () => "s 1", parts: 400, prepend: (st, f) => prepended.push([st, f]), redial() {}, changed() {} });
  o.load();
  o.load();
  assert.deepEqual(calls, ["/v1/sessions/s%201/messages/before?turn=u9&parts=400"]);
  await answer;
  assert.equal(prepended.length, 1);
  assert.equal(prepended[0][0], s);
  const first = s;
  s = cut(5); // another session
  first.reading = false;
  answer = Promise.reject(Object.assign(new Error("gone"), { status: 500 }));
  o.load();
  await answer.catch(() => {});
  await null;
  assert.equal(s.failed, "gone");
  assert.equal(s.reading, false);
});
