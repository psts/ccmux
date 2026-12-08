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
