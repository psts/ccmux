// node --test threadmanage_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const M = require("./threadmanage.js");

const repo = { id: "ws1", name: "app", path: "/p/app" };

test("the question about a repo says what ends, what is deleted and that its folder stays", () => {
  const q = M.removeRepoQuestion(repo, [{ state: "running" }, { state: "asleep" }, { state: "done" }]);
  assert.match(q, /^Remove app from ccmux\?/);
  assert.match(q, /The folder \/p\/app stays\. No file in it is deleted\./);
  assert.match(q, /Ends its 2 sessions now, 1 of them running/);
  assert.match(q, /Deletes its hostnames, notes/);
  assert.match(q, /scratch copies are deleted/);
  assert.doesNotMatch(q, /worktree/);
  assert.match(M.removeRepoQuestion(repo, [{ state: "asleep", role: "lead", worktree: "/wt/a" }]), /Ends its 1 session now, even .*[^]*worktree with work that has not landed stays/);
  assert.doesNotMatch(M.removeRepoQuestion(repo, [{ state: "asleep", role: "helper", worktree: "/wt/b" }]), /stays on disk/, "a side helper's copy is not promised");
  assert.doesNotMatch(M.removeRepoQuestion(repo, []), /Ends/, "nothing to end, nothing said of it");
});

test("the question about an agent says its memory stays, its schedules pause, and that a message adds it again", () => {
  const q = M.removeAgentQuestion("radar", "ChartLabs");
  for (const said of [/^Remove radar from ChartLabs\?/, /folder stays on disk with its memory/, /schedules are paused/, /messages it adds it again/]) assert.match(q, said);
});

// daemon is a call that answers a removal with each of answers in turn.
function daemon(...answers) {
  const calls = [], asked = [];
  const d = {
    calls, asked, yes: true, confirm: (q) => { asked.push(q); return d.yes; },
    call: async (method, path) => {
      calls.push(`${method} ${path}`);
      const e = answers.shift();
      if (e) throw Object.assign(new Error(e.error), e);
      return {};
    },
  };
  return d;
}
const guard = { status: 409, error: "kim still has ChartLabs open — pass force=1 to archive anyway" };

test("force is sent only after the daemon's warning was shown and answered", async () => {
  const plain = daemon();
  assert.deepEqual(await M.removeWorkspace(plain, "ws1", "app"), { warning: "" });
  assert.deepEqual([plain.calls, plain.asked], [["DELETE /v1/workspaces/ws1"], []]);

  const warned = daemon(guard);
  assert.deepEqual(await M.removeWorkspace(warned, "ws1", "app"), { warning: "" });
  assert.deepEqual(warned.calls, ["DELETE /v1/workspaces/ws1", "DELETE /v1/workspaces/ws1?force=1"]);
  assert.deepEqual(warned.asked, ["kim still has ChartLabs open.\n\nRemove app anyway?"]);

  const no = Object.assign(daemon(guard), { yes: false });
  assert.equal(await M.removeWorkspace(no, "ws1", "app"), null);
  assert.equal(no.calls.length, 1);
});

test("work that force cannot pass, and any other failure, is never offered as anyway", async () => {
  for (const e of [{ status: 409, code: "repo-in-use", error: "Unfinished tasks" }, { status: 503, error: "window state unreadable" }, { status: 500, error: "did not stop" }]) {
    const d = daemon(e);
    await assert.rejects(M.removeWorkspace(d, "ws1", "app"), new RegExp(e.error));
    assert.deepEqual([d.calls.length, d.asked.length], [1, 0], e.error);
  }
});

test("an answer of another shape is an error, never an empty list", () => {
  for (const wrong of [null, {}, [], { agents: null, schedules: null }]) {
    assert.throws(() => M.agentRows(wrong));
    assert.throws(() => M.scheduleRows(wrong));
  }
  assert.deepEqual(M.agentRows({ agents: [] }), []);
  assert.deepEqual(M.scheduleRows({ schedules: [] }), []);
});
