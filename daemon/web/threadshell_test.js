// node --test threadshell_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const m = require("./threadshell.js");
const work = require("./threadwork.js");

test("a message is a command when it starts with !, and the command is what follows", () => {
  assert.equal(m.commandOf("! git status"), "git status");
  assert.equal(m.commandOf("  !ls -la  "), "ls -la");
  assert.equal(m.commandOf("!"), "");
  assert.equal(m.commandOf("hello !"), null);
  assert.equal(m.commandOf(""), null);
});

test("a command goes to the session's shell route, and a refusal is said", async () => {
  const calls = [];
  const said = [];
  let fail = null;
  const s = m.create({ call: async (...a) => { calls.push(a); if (fail) throw new Error(fail); return {}; }, failed: (t) => said.push(t) });
  assert.equal(await s.run("s 1", "git status"), true);
  assert.deepEqual(calls, [["POST", "/v1/sessions/s%201/shell", { command: "git status" }]]);
  assert.deepEqual(said, []);
  fail = "the session is not running, so there is nothing to run a shell command in";
  assert.equal(await s.run("s1", "ls"), false);
  assert.deepEqual(said, [`"! ls" did not run: ${fail}`]);
});

test("a shell entry in the conversation is a shell block, beside the person's words", () => {
  const turns = [
    { info: { id: "sh_1", role: "note" }, parts: [{ id: "sh_1.0", type: "shell", command: "ls", stdout: "a\n", stderr: "", code: 0, running: true }] },
    { info: { id: "u1", role: "user" }, parts: [{ id: "u1.0", type: "text", text: "what is in it?" }] },
    { info: { id: "n1", role: "note", level: "warning" }, parts: [{ id: "n1.0", type: "text", text: "retrying" }] },
  ];
  const out = work.blocks(turns, "/r", "app");
  assert.deepEqual(out[0], { kind: "shell", id: "sh_1", command: "ls", stdout: "a\n", stderr: "", code: 0, running: true });
  assert.equal(out[1].kind, "user");
  assert.equal(out[1].text, "what is in it?");
  assert.deepEqual([out[2].kind, out[2].level], ["note", "warning"]);
});
