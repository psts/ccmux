import { test } from "node:test";
import assert from "node:assert/strict";
import { OpenCalls, handover, handoverNote, stoppedNote, stripNotes, turnResult, usageOf, HANDOVER_QUIET_MS } from "./acphandover.mjs";
import { ACPTranscript, toolNameOf } from "./acptranslate.mjs";

const cmd = { id: "agy-c1", type: "local_bash", description: "Poll the training run", since: 1000 };
const base = { calls: ["run_command"], tasks: [cmd], cards: 0, spoke: true, interrupting: false, off: false, quietSince: 1000, now: 1000 + HANDOVER_QUIET_MS };

test("proven-safe mid-turn states hand over once the agent has been quiet", () => {
  assert.equal(HANDOVER_QUIET_MS, 250);
  assert.deepEqual(handover(base), { go: true, wait: -1 }, "one command");
  assert.deepEqual(handover({ ...base, calls: ["run_command", "run_command"] }), { go: true, wait: -1 }, "two commands");
  assert.deepEqual(handover({ ...base, tasks: [] }), { go: true, wait: -1 }, "a command the tray does not list is a command still");
  assert.deepEqual(handover({ ...base, calls: [], tasks: [] }), { go: true, wait: -1 }, "between tool calls / thinking / pause in streaming");
  assert.deepEqual(handover({ ...base, calls: ["read_file"], tasks: [] }), { go: true, wait: -1 }, "in-flight file read");
  assert.deepEqual(handover({ ...base, calls: ["run_command", "read_file"] }), { go: true, wait: -1 }, "command plus file read");
  assert.deepEqual(handover({ ...base, calls: ["call_mcp_tool"], tasks: [] }), { go: true, wait: -1 }, "in-flight MCP tool call");
  assert.deepEqual(handover({ ...base, calls: ["mcp__claude-peers__send_message"], tasks: [] }), { go: true, wait: -1 }, "eager MCP tool call");
  assert.deepEqual(handover({ ...base, calls: [], tasks: [{ type: "local_agent", description: "Lister" }] }), { go: true, wait: -1 }, "sub-agent running");
  assert.deepEqual(handover({ ...base, tasks: [cmd, { type: "local_agent", description: "Lister" }] }), { go: true, wait: -1 }, "command plus sub-agent");
});

test("the agent still at work keeps the queue, and says how long until it could be handed over", () => {
  assert.deepEqual(handover({ ...base, now: 1000 + HANDOVER_QUIET_MS - 100 }), { go: false, wait: 100 });
  assert.deepEqual(handover({ ...base, quietMs: 50, now: 1049 }), { go: false, wait: 1 });
  assert.deepEqual(handover({ ...base, quietMs: 50, now: 1050 }), { go: true, wait: -1 });
});

test("unsafe and unprobed states keep the queue, however quiet", () => {
  const never = { go: false, wait: -1 };
  assert.deepEqual(handover({ ...base, calls: ["ask_question"], tasks: [] }), never, "question tool call open before elicitation arrives");
  assert.deepEqual(handover({ ...base, calls: ["run_workflow"], tasks: [] }), never, "workflow tool call is unprobed");
  assert.deepEqual(handover({ ...base, calls: [], tasks: [{ type: "workflow", description: "Audit" }] }), never, "running workflow task is unprobed");
  assert.deepEqual(handover({ ...base, calls: [], tasks: [{ type: "unknown_future", description: "X" }] }), never, "unknown task type fails closed");
  assert.deepEqual(handover({ ...base, cards: 1 }), never, "a card waits on the person");
  assert.deepEqual(handover({ ...base, interrupting: true }), never, "the turn is being stopped");
  assert.deepEqual(handover({ ...base, spoke: false }), never, "the agent has not answered this turn's own message yet");
  assert.deepEqual(handover({ ...base, off: true }), never, "agy did not end a turn before");
});

const call = (id, status, extra = {}) => ({ sessionUpdate: "tool_call", toolCallId: id, status, ...extra });
const upd = (id, status, extra = {}) => ({ sessionUpdate: "tool_call_update", toolCallId: id, status, ...extra });

test("OpenCalls keeps the calls agy started and has not ended, by name", () => {
  const c = new OpenCalls();
  c.observe(call("c1", "in_progress", { name: "run_command" }), toolNameOf);
  c.observe(call("c2", "in_progress", { name: "read_file" }), toolNameOf);
  c.observe(call("c3", "pending", { kind: "execute", title: "ls -la" }), toolNameOf);
  assert.deepEqual(c.names(), ["run_command", "read_file", "run_command"]);
  c.observe(upd("c2", "completed"), toolNameOf);
  c.observe(upd("c3", "failed"), toolNameOf);
  assert.deepEqual(c.names(), ["run_command"]);
  c.observe(upd("c2", undefined, { content: [] }), toolNameOf);
  assert.deepEqual(c.names(), ["run_command"], "a late word about an ended call opens nothing");
  c.observe(upd("c1", undefined, { name: "run_command" }), toolNameOf);
  assert.deepEqual(c.names(), ["run_command"], "a word about an open call keeps it open");
  c.observe(upd("c1", "in_progress"), toolNameOf);
  c.observe(upd("c1", undefined, { content: [{ type: "content", content: { type: "text", text: "50%" } }] }), toolNameOf);
  assert.deepEqual(c.names(), ["run_command"], "an update with no name, kind or title leaves the call the command it is");
  c.observe(upd("c1", "in_progress", { name: "run_command_v2" }), toolNameOf);
  assert.deepEqual(c.names(), ["run_command_v2"], "a name agy does give is taken");
  c.observe(upd("c1", "in_progress", { name: "run_command" }), toolNameOf);
  c.observe(upd("c4", "in_progress", { name: "write_file" }), toolNameOf);
  assert.deepEqual(c.names(), ["run_command", "write_file"], "an update can be the first word of a call");
  c.observe({ sessionUpdate: "agent_message_chunk" }, toolNameOf);
  c.observe(call("", "in_progress"), toolNameOf);
  assert.equal(c.names().length, 2);
  c.clear();
  assert.deepEqual(c.names(), []);
});

test("the note on top of the next prompt lists running commands, or uses the general mid-turn note", () => {
  const one = handoverNote([cmd], 1000 + 4 * 60000);
  assert.match(one, /^\[ccmux: this message came in while you were waiting on a command, so ccmux ended that turn/);
  assert.match(one, /\n- Poll the training run \(running for 4 min\)\n/);
  assert.match(one, /You are told when it ends\. Answer the message, then carry on with what you were doing\. Do not start a running command again\.\]$/);
  const two = handoverNote([cmd, { ...cmd, description: "npm test", since: 1000 + 4 * 60000 }, { type: "local_agent", description: "Lister" }], 1000 + 4 * 60000);
  assert.match(two, /waiting on commands,/);
  assert.match(two, /\n- npm test \(running for under a minute\)\n/);
  assert.match(two, /told when they end/);
  assert.doesNotMatch(two, /Lister/);
  const mid = handoverNote([], 2000);
  assert.equal(mid, "[ccmux: new message from the user while you were working. Fold it into your current work and carry on without dropping what you were doing.]");
  assert.equal(handoverNote([{ type: "local_agent", description: "Lister" }], 2000), mid, "sub-agent without commands uses general mid-turn note");
});

test("the note is taken off again when agy replays the prompt as the person's words", () => {
  const note = handoverNote([{ ...cmd, description: "echo ] [ccmux: x]" }], 2000);
  const mid = handoverNote([], 2000);
  assert.equal(stripNotes(note + "\nStatus?"), "Status?");
  assert.equal(stripNotes(note), "");
  assert.equal(stripNotes(mid + "\nAlso include PINEAPPLE"), "Also include PINEAPPLE");
  assert.equal(stripNotes(mid), "");
  assert.equal(stripNotes("Status?"), "Status?");
  assert.equal(stripNotes("[ccmux: 1 image attached to this message could not be read]"), "[ccmux: 1 image attached to this message could not be read]");
  assert.equal(stripNotes(undefined), "");
  const stopped = stoppedNote('echo "] [ccmux: x"');
  assert.match(stopped, /^\[ccmux: the person stopped your command "echo .*" \(Stop on its row in the tray\)\. Do not start it again unless they ask\.\]$/);
  assert.equal(stripNotes(stopped + "\n" + note + "\nStatus?"), "Status?", "both notes, in the order they are sent");
  assert.equal(stripNotes(stopped + "\n" + mid + "\nCarry on"), "Carry on", "stopped note plus general mid-turn note");
  assert.equal(stripNotes(stopped), "");
  assert.equal(stripNotes("[ccmux: the person stopped your command and the note was cut"), "[ccmux: the person stopped your command and the note was cut", "half a note is left as it is");
  assert.equal(stripNotes("[ccmux: new message from the user while you were working. cut"), "[ccmux: new message from the user while you were working. cut", "half a mid-turn note is left as it is");
  const t = new ACPTranscript("s1", () => 5);
  t.applyUpdate({ sessionUpdate: "user_message_chunk", content: { type: "text", text: note } });
  t.applyUpdate({ sessionUpdate: "user_message_chunk", content: { type: "text", text: "Status?" } });
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Running." } });
  t.applyUpdate({ sessionUpdate: "user_message_chunk", content: { type: "text", text: mid + "\nAlso PINEAPPLE" } });
  assert.deepEqual(
    t.messages().map((m) => [m.info.role, m.parts.map((p) => p.text).join("")]),
    [["user", "Status?"], ["assistant", "Running."], ["user", "Also PINEAPPLE"]],
  );
});

test("a command's end is written on its own tool call, turns after the one that started it", () => {
  const t = new ACPTranscript("s1", () => 5);
  t.userTurn("train it", "u1");
  t.applyUpdate(call("c1", "in_progress", { name: "run_command", title: "sleep 95", rawInput: { CommandLine: "sleep 95", WaitMsBeforeAsync: 2000 } }));
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "started" } });
  t.endAssistantTurn(); // handed over
  t.userTurn("Status?", "u2");
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Still running." } });
  t.endAssistantTurn();
  t.userTurn("2+3?", "u3");
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Five" } });
  const { events } = t.applyUpdate(upd("c1", "completed", { name: "run_command", content: [{ type: "content", content: { type: "text", text: "done-312" } }] }));
  t.applyUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: " It ended." } });
  const msgs = t.messages();
  assert.deepEqual(msgs.map((m) => m.info.role), ["user", "assistant", "user", "assistant", "user", "assistant"]);
  const tool = msgs[1].parts.find((p) => p.type === "tool");
  assert.equal(tool.state.status, "completed", "the first turn's tool call is the one that ended");
  assert.equal(tool.state.output, "done-312");
  assert.equal(events.length, 1);
  assert.equal(events[0].properties.part.messageID, msgs[1].info.id, "and the page is told about that part");
  assert.deepEqual(msgs[5].parts.map((p) => [p.type, p.text]), [["text", "Five It ended."]], "no second tool part in the last turn");
});

test("a turn handed over keeps the last token counts; one that returned has its own", () => {
  const first = turnResult(null, 100, 400, { stopReason: "end_turn", usage: { inputTokens: 10, outputTokens: 2, cachedReadTokens: 7 } });
  assert.deepEqual(first, { costUSD: null, durationMs: 300, turns: 1, usage: { input: 10, output: 2, cacheRead: 7, cacheWrite: 0 }, endedAt: 400, cacheTtlMs: 0 });
  const over = turnResult({ ...first, context: { used: 1 } }, 500, 900, { handedOver: true });
  assert.deepEqual(over, { ...first, context: { used: 1 }, durationMs: 400, turns: 2, endedAt: 900 });
  assert.deepEqual(turnResult(null, 0, 1, { handedOver: true }).usage, usageOf());
  assert.deepEqual(turnResult(first, 0, 1, undefined).usage, usageOf(), "a reply with no usage counts nothing");
});
