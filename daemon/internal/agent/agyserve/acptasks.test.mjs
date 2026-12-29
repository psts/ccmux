import { test } from "node:test";
import assert from "node:assert/strict";
import { LiveTasks } from "./acptasks.mjs";
import { toolNameOf } from "./acptranslate.mjs";

const call = (sessionUpdate, toolCallId, name, status, rawInput) => ({ sessionUpdate, toolCallId, name, status, kind: "other", rawInput });

test("a sub-agent stays listed after its call completes, until the turn ends", () => {
  const t = new LiveTasks(() => 42);
  const input = { Prompt: "List the files\nand report", Role: "Directory Lister", TypeName: "self" };
  assert.equal(t.observe(call("tool_call", "c1", "invoke_subagent", "in_progress", input), toolNameOf), true);
  assert.equal(t.observe(call("tool_call_update", "c1", "invoke_subagent", "completed", input), toolNameOf), false, "completed is sent off, not done");
  assert.deepEqual(t.list(), [{ id: "agy-c1", type: "local_agent", description: "Directory Lister", agent: "", since: 42, stoppable: false }]);
  assert.equal(t.clear(), true);
  assert.deepEqual(t.list(), []);
  assert.equal(t.clear(), false, "nothing to clear says so");
});

test("a background command is listed while it runs; a plain one and other tools never", () => {
  const t = new LiveTasks(() => 7);
  const bg = { CommandLine: "sleep 45; echo finished", WaitMsBeforeAsync: 500, toolSummary: "Background sleep command" };
  assert.equal(t.observe({ sessionUpdate: "tool_call", toolCallId: "c2", name: "run_command", kind: "execute", status: "in_progress", rawInput: bg }, toolNameOf), true);
  assert.equal(t.list()[0].description, "Background sleep command");
  assert.equal(t.list()[0].type, "local_bash");
  assert.equal(t.observe({ sessionUpdate: "tool_call_update", toolCallId: "c2", status: "completed" }, toolNameOf), true, "an update without a name still ends it");
  assert.deepEqual(t.list(), []);
  assert.equal(t.observe({ sessionUpdate: "tool_call", toolCallId: "c3", name: "run_command", kind: "execute", status: "in_progress", rawInput: { CommandLine: "ls" } }, toolNameOf), false);
  assert.equal(t.observe(call("tool_call", "c4", "read_file", "in_progress", { Path: "/a" }), toolNameOf), false);
  assert.equal(t.observe(call("tool_call", "c5", "invoke_subagent", "failed", { Role: "x" }), toolNameOf), false, "a sub-agent that failed to start is no task");
  assert.equal(t.observe({ sessionUpdate: "agent_message_chunk" }, toolNameOf), false);
});

test("a queued prompt waits on the oldest running command once the agent has been quiet", async () => {
  const { queuedBehind, saysSomething } = await import("./acptasks.mjs");
  const cmd = (id, since, description) => ({ id, type: "local_bash", description, since });
  const sub = { id: "s", type: "local_agent", description: "helper", since: 1 };
  assert.deepEqual(queuedBehind([], 0, 100000, 30000), { behind: null, wait: -1 }, "nothing runs");
  assert.deepEqual(queuedBehind([sub], 0, 100000, 30000), { behind: null, wait: -1 }, "a sub-agent is not a command");
  assert.deepEqual(queuedBehind([cmd("a", 5, "train")], 90000, 100000, 30000), { behind: null, wait: 20000 }, "still talking: ask again later");
  assert.deepEqual(queuedBehind([cmd("b", 9, "poll"), cmd("a", 5, "train"), sub], 60000, 100000, 30000),
    { behind: { description: "train", since: 5 }, wait: -1 });
  assert.equal(saysSomething({ sessionUpdate: "agent_message_chunk" }), true);
  assert.equal(saysSomething({ sessionUpdate: "tool_call" }), true);
  assert.equal(saysSomething({ sessionUpdate: "tool_call_update" }), false, "a command's own progress is not the agent at work");
  assert.equal(saysSomething(null), false);
});

test("run_workflow and IsDaemon commands are tracked; clearTurn keeps live commands across turns and pruneDetached drops exited ones", () => {
  const t = new LiveTasks(() => 10, { stoppable: true });
  assert.equal(t.observe(call("tool_call", "w1", "run_workflow", "in_progress", { Description: "Fan out reviews" }), toolNameOf), true);
  assert.equal(t.observe(call("tool_call", "d1", "run_command", "in_progress", { CommandLine: "npm run dev", IsDaemon: true, toolSummary: "Dev server" }), toolNameOf), true);
  assert.equal(t.observe(call("tool_call", "c1", "run_command", "in_progress", { CommandLine: "go test ./...", WaitMsBeforeAsync: 5000, toolSummary: "Go tests" }), toolNameOf), true);
  assert.deepEqual(t.list().map((x) => [x.id, x.type, x.description]), [
    ["agy-w1", "workflow", "Fan out reviews"],
    ["agy-d1", "local_bash", "Dev server"],
    ["agy-c1", "local_bash", "Go tests"],
  ]);
  const alive = new Map([["npm run dev", 1], ["go test ./...", 0]]);
  assert.equal(t.clearTurn((line) => alive.get(line) || 0), true, "workflow and finished command drop, live daemon stays");
  assert.deepEqual(t.list().map((x) => x.id), ["agy-d1"]);
  assert.deepEqual(t.turnList(), [], "detached daemons do not count as holding the next turn open");
  assert.equal(t.hasDetached(), true);
  assert.equal(t.pruneDetached((line) => alive.get(line) || 0), false, "still alive: unchanged");
  alive.set("npm run dev", 0);
  assert.equal(t.pruneDetached((line) => alive.get(line) || 0), true, "process exited: dropped");
  assert.deepEqual(t.list(), []);
  assert.equal(t.hasDetached(), false);
});

test("bound subagents drop on completeSubagents, re-track on completed send_message, and clear on manage_subagents kill", () => {
  let now = 100;
  const t = new LiveTasks(() => now);
  const input = { Prompt: "Review diff", Role: "Code Reviewer", TypeName: "code-reviewer" };
  assert.equal(t.observe(call("tool_call", "c1", "invoke_subagent", "in_progress", input), toolNameOf), true);
  assert.equal(t.bindSubagent("c1", "sub-1"), true);
  assert.equal(t.observe(call("tool_call_update", "r1", "read_file", "completed", { Path: "/a" }), toolNameOf), false);

  // send_message to an already-active subagent advances since on completed without duplicating.
  now = 250;
  assert.equal(t.observe(call("tool_call", "s0", "send_message", "in_progress", { Recipient: "sub-1" }), toolNameOf), false);
  assert.equal(t.observe({ sessionUpdate: "tool_call_update", toolCallId: "s0", status: "completed" }, toolNameOf), false);
  assert.equal(t.list().length, 1);
  assert.equal(t.list()[0].since, 250);

  // Subagent reports back -> dropped; failed/cancelled/unknown send_message does NOT re-add it.
  assert.equal(t.completeSubagents(["c1"]), true);
  assert.deepEqual(t.list(), []);
  for (const status of ["failed", "error", "cancelled"]) {
    assert.equal(t.observe(call("tool_call", "sf-" + status, "send_message", "in_progress", { Recipient: "sub-1" }), toolNameOf), false);
    assert.equal(t.observe({ sessionUpdate: "tool_call_update", toolCallId: "sf-" + status, status }, toolNameOf), false);
  }
  assert.equal(t.observe(call("tool_call", "su", "send_message", "completed", { Recipient: "unknown-sub" }), toolNameOf), false);
  assert.deepEqual(t.list(), []);

  // Completed send_message (with rawInput omitted on update) re-tracks the known subagent.
  now = 500;
  assert.equal(t.observe(call("tool_call", "s1", "send_message", "in_progress", { Recipient: "sub-1", Message: "diff" }), toolNameOf), false);
  assert.equal(t.observe({ sessionUpdate: "tool_call_update", toolCallId: "s1", status: "completed" }, toolNameOf), true);
  assert.deepEqual(t.list(), [{ id: "agy-sub:sub-1", type: "local_agent", description: "Code Reviewer", agent: "code-reviewer", since: 500, stoppable: false }]);

  // Selective manage_subagents kill (rawInput omitted on completed) preserves sibling subagents and commands.
  assert.equal(t.observe(call("tool_call", "c2", "invoke_subagent", "in_progress", { Role: "Sec", TypeName: "self" }), toolNameOf), true);
  assert.equal(t.bindSubagent("c2", "sub-2"), true);
  assert.equal(t.observe({ sessionUpdate: "tool_call", toolCallId: "cmd1", name: "run_command", kind: "execute", status: "in_progress", rawInput: { CommandLine: "sleep 9", WaitMsBeforeAsync: 500, toolSummary: "Sleep" } }, toolNameOf), true);
  assert.equal(t.observe(call("tool_call", "m1", "manage_subagents", "in_progress", { Action: "kill", ConversationIds: ["sub-1"] }), toolNameOf), false);
  assert.equal(t.observe({ sessionUpdate: "tool_call_update", toolCallId: "m1", status: "completed" }, toolNameOf), true);
  assert.deepEqual(t.list().map((x) => x.id), ["agy-c2", "agy-cmd1"]);

  // kill_all clears remaining subagents while keeping commands.
  assert.equal(t.observe(call("tool_call", "m2", "manage_subagents", "in_progress", { Action: "kill_all" }), toolNameOf), false);
  assert.equal(t.observe({ sessionUpdate: "tool_call_update", toolCallId: "m2", status: "completed" }, toolNameOf), true);
  assert.deepEqual(t.list().map((x) => x.id), ["agy-cmd1"]);

  // clearTurn preserves knownSubagents for cross-turn follow-up; clear() wipes it.
  t.clearTurn();
  now = 900;
  assert.equal(t.observe(call("tool_call", "s2", "send_message", "completed", { Recipient: "sub-2" }), toolNameOf), true);
  assert.deepEqual(t.list(), [{ id: "agy-sub:sub-2", type: "local_agent", description: "Sec", agent: "", since: 900, stoppable: false }]);
  assert.equal(t.clear(), true);
  assert.equal(t.observe(call("tool_call", "s3", "send_message", "completed", { Recipient: "sub-2" }), toolNameOf), false);
});

test("invoke_subagent abort, send_message meta.at with empty rawInput, and non-completed manage_subagents are handled cleanly", () => {
  let now = 100;
  const t = new LiveTasks(() => now);
  // in_progress -> cancelled and in_progress -> failed both drop the subagent cleanly.
  for (const status of ["cancelled", "failed"]) {
    assert.equal(t.observe(call("tool_call", "ab-" + status, "invoke_subagent", "in_progress", { Role: "R" }), toolNameOf), true);
    assert.equal(t.observe({ sessionUpdate: "tool_call_update", toolCallId: "ab-" + status, status }, toolNameOf), true);
    assert.equal(t.hasSubagents(), false);
  }
  assert.equal(t.observe(call("tool_call", "ab-init", "invoke_subagent", "cancelled", { Role: "R" }), toolNameOf), false);

  // Bind and complete a subagent, then send_message where completed arrives later with empty rawInput: {}.
  assert.equal(t.observe(call("tool_call", "c1", "invoke_subagent", "in_progress", { Role: "Rev", TypeName: "rev" }), toolNameOf), true);
  t.bindSubagent("c1", "sub-1");
  t.completeSubagents(["c1"]);
  now = 500;
  assert.equal(t.observe(call("tool_call", "s1", "send_message", "in_progress", { Recipient: "sub-1" }), toolNameOf), false);
  now = 580;
  assert.equal(t.observe({ sessionUpdate: "tool_call_update", toolCallId: "s1", status: "completed", rawInput: {} }, toolNameOf), true);
  assert.equal(t.list()[0].since, 500, "preserves in_progress meta.at instead of completed time and keeps cached Recipient");

  // Failed/error/cancelled manage_subagents must leave active subagents untouched.
  for (const status of ["failed", "error", "cancelled"]) {
    assert.equal(t.observe(call("tool_call", "mk-" + status, "manage_subagents", "in_progress", { Action: "kill_all" }), toolNameOf), false);
    assert.equal(t.observe({ sessionUpdate: "tool_call_update", toolCallId: "mk-" + status, status }, toolNameOf), false);
  }
  assert.equal(t.list().length, 1);
});
