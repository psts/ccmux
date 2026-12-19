// A message that arrives while an Antigravity turn only waits on commands
// (acphandover.mjs), through AgyAgent with a fake agy that does what the
// real one did live: a new session/prompt ends the open one with "end_turn".
import { test } from "node:test";
import assert from "node:assert/strict";
import { AgyAgent } from "./agyagent.mjs";
import { parseAgyArgs } from "./agyargs.mjs";

const tick = (ms = 15) => new Promise((r) => setTimeout(r, ms));
const text = (t) => ({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: t } });
const command = (id, status, line = "ssh gpu poll.sh") => ({
  sessionUpdate: status === "in_progress" ? "tool_call" : "tool_call_update", toolCallId: id, name: "run_command", kind: "execute", status,
  rawInput: { CommandLine: line, WaitMsBeforeAsync: 2000, toolSummary: line === "ssh gpu poll.sh" ? "Poll the training run" : line },
});

// fakeAgy plays one script per session/prompt. Each script gets say (a
// session/update) and end (the prompt returns); a prompt left open is ended
// by the next one, as agy does, unless endsOldTurn is false.
function fakeAgy(scripts, { endsOldTurn = true } = {}) {
  const sent = [];
  let opts = null;
  let open = null;
  let cancel = null;
  const acp = {
    sent,
    async initialize() { return { protocolVersion: 1, agentInfo: { version: "1.5.25" } }; },
    async newSession() { return { sessionId: "acp-1" }; },
    async setConfigOption() { return {}; },
    async setMode() { return {}; },
    prompt(sid, blocks) {
      if (open && endsOldTurn) open({ stopReason: "end_turn" });
      sent.push(blocks);
      const say = (update) => opts.onUpdate({ sessionId: sid, update });
      return new Promise((resolve) => {
        open = resolve;
        const end = (stopReason = "end_turn") => { if (open === resolve) open = null; resolve({ stopReason, usage: { inputTokens: 7 } }); };
        cancel = () => { say(command("c1", "failed")); end("cancelled"); };
        scripts[sent.length - 1]({ say, end });
      });
    },
    async cancel() { cancel(); },
    pid: () => 500,
    async closeSession() {},
    close() {},
  };
  return { acp, factory: (o) => { opts = o; return acp; }, ask: (method, params) => opts.onRequest(method, params) };
}

function agentOn(agy, deps = {}) {
  const files = {};
  const logs = [];
  const events = [];
  const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/s.state.json", "--session-auto", "conv-h"]);
  const agent = new AgyAgent(o, {
    cwd: "/tmp/repo", env: {}, platform: "linux",
    readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; }, rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: (s) => logs.push(s), err: () => {},
    createACPClient: agy.factory, handoverMs: 30, handoverReplyMs: 30, quietMs: 100000, ...deps,
  });
  agent.clients.add({ write: (line) => events.push(JSON.parse(line.slice(line.indexOf("data: ") + 6))), end: () => {} });
  return { agent, logs, events };
}

const texts = (blocks) => blocks.map((b) => b.text);
const tasksOf = (agent) => agent.snapshot().info.tasks.map((t) => t.description);

test("a message sent while the turn only waits on a command ends that turn, and the command keeps running", async () => {
  const turn = [];
  const agy = fakeAgy([
    ({ say }) => {
      say(command("c1", "in_progress"));
      say({ sessionUpdate: "tool_call_update", toolCallId: "c1", status: "in_progress" }); // no name, kind or title: still the command
      say(text("started"));
    }, // held open by the command
    (t) => { turn[2] = t; t.say(text("Still running.")); }, // held open by it too
    (t) => { turn[3] = t; t.say(text("Five")); },
  ]);
  const { agent, logs, events } = agentOn(agy);
  agent.prompt("train it", "inbox-1");
  await tick();
  agent.prompt("Status?", "inbox-2");
  assert.equal(agy.acp.sent.length, 1, "the agent spoke just now: the message waits");
  await tick(80);

  assert.equal(agy.acp.sent.length, 2, "after the quiet it is sent, though the first prompt never returned by itself");
  assert.match(agy.acp.sent[1][0].text, /^\[ccmux: this message came in while you were waiting on a command/);
  assert.match(agy.acp.sent[1][0].text, /- Poll the training run \(running for under a minute\)/);
  assert.match(agy.acp.sent[1][0].text, /Answer the message, then carry on with what you were doing\./);
  assert.deepEqual(texts(agy.acp.sent[1]).slice(1), ["Status?"]);
  assert.deepEqual(tasksOf(agent), ["Poll the training run"], "the command is still in the tray, and still holds a restart");
  assert.equal(agent.snapshot().busy, true);
  assert.deepEqual(agent.state.open.map((p) => p.id), ["inbox-2"], "the first turn is closed: a restart resends nothing of it");
  assert.deepEqual(agent.delivered(["inbox-1", "inbox-2"]), ["inbox-1", "inbox-2"]);
  assert.equal(agent.snapshot().result.turns, 1);

  assert.equal(events.filter((e) => e.type === "session.idle").length, 0, "the session is not idle, and the page is not told so");

  agent.prompt("2+3?", "inbox-3");
  await tick(80);
  assert.equal(agy.acp.sent.length, 3, "and a third message the same way");
  assert.match(agy.acp.sent[2][0].text, /^\[ccmux: this message came in/);
  turn[3].say(command("c1", "completed")); // agy tells the agent itself, in the turn that is open
  turn[3].say(text(" The poll ended."));
  turn[3].end();
  await tick();

  assert.deepEqual(tasksOf(agent), []);
  assert.equal(agent.snapshot().busy, false);
  assert.deepEqual(agent.state.open, []);
  assert.equal(agent.snapshot().result.turns, 3);
  assert.deepEqual(agent.snapshot().result.usage.input, 7, "the last turn's own counts");
  const msgs = agent.snapshot().messages;
  assert.deepEqual(msgs.map((m) => m.info.role), ["user", "assistant", "user", "assistant", "user", "assistant"]);
  assert.deepEqual(msgs.filter((m) => m.info.role === "user").map((m) => m.parts[0].text), ["train it", "Status?", "2+3?"], "the note is the agent's to read, not the person's words");
  assert.equal(msgs[1].parts.find((p) => p.type === "tool").state.status, "completed");
  assert.equal(msgs[5].parts.map((p) => p.text).join(""), "Five The poll ended.");
  assert.ok(!msgs.some((m) => m.info.error), "no turn shows an error");
  assert.equal(events.filter((e) => e.type === "session.error").length, 0);
  assert.equal(events.filter((e) => e.type === "session.idle").length, 1, "idle is said once, when the last turn returned");
  assert.equal(agent.handoverOff, false);
  assert.ok(!logs.some((l) => l.startsWith("!")), logs.join(""));
  await agent.shutdown();
});

test("a turn with an unprobed workflow open keeps the queue, and hands over once the workflow ends", async () => {
  let first = null;
  const agy = fakeAgy([
    (t) => {
      first = t;
      t.say(command("c1", "in_progress"));
      t.say({ sessionUpdate: "tool_call", toolCallId: "w1", name: "run_workflow", status: "in_progress", rawInput: { Description: "Audit all files" } });
    },
    ({ say, end }) => { say(command("c1", "completed")); say(text("Done.")); end(); },
  ]);
  const { agent } = agentOn(agy, { quietMs: 20 });
  agent.prompt("train it", "inbox-1");
  await tick();
  agent.prompt("Status?", "inbox-2");
  await tick(80);
  assert.equal(agy.acp.sent.length, 1, "an unprobed workflow is open: keeps the queue");
  assert.deepEqual(agent.snapshot().info.queuedBehind?.description, "Poll the training run", "and the page still says what the message waits on");
  first.say({ sessionUpdate: "tool_call_update", toolCallId: "w1", status: "completed" });
  await tick(80);
  assert.equal(agy.acp.sent.length, 2, "workflow ended: handed over");
  assert.equal(agent.snapshot().info.queuedBehind, null);
  assert.equal(agent.snapshot().busy, false);
  assert.deepEqual(agent.snapshot().info.tasks, []);
  await agent.shutdown();
});

test("mid-turn messages hand over between tool calls, during MCP calls, and with a sub-agent running", async () => {
  const agy = fakeAgy([
    ({ say }) => {
      say({ sessionUpdate: "tool_call", toolCallId: "r1", name: "read_file", kind: "read", status: "in_progress", rawInput: { Path: "/tmp/a.txt" } });
      say({ sessionUpdate: "tool_call_update", toolCallId: "r1", status: "completed" });
    },
    ({ say }) => {
      say({ sessionUpdate: "tool_call", toolCallId: "m1", name: "call_mcp_tool", status: "in_progress", rawInput: { ServerName: "s", ToolName: "slow" } });
      say({ sessionUpdate: "tool_call", toolCallId: "sub1", name: "invoke_subagent", status: "in_progress", rawInput: { Role: "Inspector" } });
      say({ sessionUpdate: "tool_call_update", toolCallId: "sub1", status: "completed" });
    },
    ({ say, end }) => {
      say({ sessionUpdate: "tool_call_update", toolCallId: "m1", status: "completed" });
      say(text("All done with PINEAPPLE and KIWI."));
      end();
    },
  ]);
  const { agent, events } = agentOn(agy);
  agent.prompt("read files and write summary", "m-1");
  await tick();
  agent.prompt("Also include PINEAPPLE", "m-2");
  await tick(80);
  assert.equal(agy.acp.sent.length, 2, "handed over between tool calls with no command running");
  assert.equal(
    agy.acp.sent[1][0].text,
    "[ccmux: new message from the user while you were working. Fold it into your current work and carry on without dropping what you were doing.]",
  );
  assert.deepEqual(texts(agy.acp.sent[1]).slice(1), ["Also include PINEAPPLE"]);
  assert.equal(events.filter((e) => e.type === "session.idle").length, 0, "still busy during handover");

  agent.prompt("Also include KIWI", "m-3");
  await tick(80);
  assert.equal(agy.acp.sent.length, 3, "handed over while MCP tool and sub-agent are in flight");
  assert.equal(
    agy.acp.sent[2][0].text,
    "[ccmux: new message from the user while you were working. Fold it into your current work and carry on without dropping what you were doing.]",
  );
  assert.deepEqual(texts(agy.acp.sent[2]).slice(1), ["Also include KIWI"]);
  assert.equal(agent.snapshot().busy, false);
  assert.deepEqual(tasksOf(agent), []);
  assert.equal(events.filter((e) => e.type === "session.idle").length, 1);
  await agent.shutdown();
});

test("a card that waits on the person keeps the queue, and hands over once answered", async () => {
  const agy = fakeAgy([
    ({ say }) => { say(command("c1", "in_progress")); },
    ({ say, end }) => { say(command("c1", "completed")); say(text("Answered.")); end(); },
  ]);
  const { agent } = agentOn(agy);
  agent.prompt("train it", "inbox-1");
  await tick();
  const answer = agy.ask("session/request_permission", {
    toolCall: { toolCallId: "c9", kind: "execute", title: "rm -rf /tmp/x", rawInput: { CommandLine: "rm -rf /tmp/x" } },
    options: [{ optionId: "allow1", kind: "allow_once" }, { optionId: "deny1", kind: "reject_once" }],
  });
  await tick();
  agent.prompt("Status?", "inbox-2");
  await tick(80);
  assert.equal(agy.acp.sent.length, 1, "does not butt in while permission card is open");
  agent.replyPermission(agent.pendingPermissions()[0].id, "once");
  await answer;
  await tick(80);
  assert.equal(agy.acp.sent.length, 2, "hands over after the card is answered and debounce passes");
  assert.equal(agent.snapshot().busy, false);
  await agent.shutdown();
});

test("an ask_question tool call keeps the queue even before elicitation arrives", async () => {
  let first = null;
  const agy = fakeAgy([
    (t) => {
      first = t;
      t.say({ sessionUpdate: "tool_call", toolCallId: "q1", name: "ask_question", status: "in_progress" });
    },
    ({ say, end }) => { say(text("Got it.")); end(); },
  ]);
  const { agent } = agentOn(agy);
  agent.prompt("help me pick", "q-1");
  await tick();
  agent.prompt("pick option A", "q-2");
  await tick(80);
  assert.equal(agy.acp.sent.length, 1, "ask_question open blocks handover");
  first.say({ sessionUpdate: "tool_call_update", toolCallId: "q1", status: "completed" });
  await tick(80);
  assert.equal(agy.acp.sent.length, 2, "hands over once ask_question closes");
  await agent.shutdown();
});

test("Stop on a turn that was handed to ends it and its commands, with no error", async () => {
  const agy = fakeAgy([
    ({ say }) => { say(command("c1", "in_progress")); say(text("started")); },
    ({ say }) => { say(text("Still running.")); },
  ]);
  const { agent, events } = agentOn(agy);
  agent.prompt("train it", "inbox-1");
  await tick();
  agent.prompt("Status?", "inbox-2");
  await tick(80);
  assert.equal(agy.acp.sent.length, 2);
  await agent.interrupt(); // seen live: cancel kills the session's commands, whichever turn started them
  await tick();
  assert.deepEqual(agent.snapshot().info.tasks, []);
  assert.equal(agent.snapshot().busy, false);
  assert.deepEqual(agent.state.open, []);
  assert.equal(events.filter((e) => e.type === "session.error").length, 0);
  await agent.shutdown();
});

test("an agy that does not end the turn handed over sends the session back to queueing, and its log says so", async () => {
  const turn = [];
  const agy = fakeAgy([
    ({ say }) => { say(command("c1", "in_progress")); say(text("started")); },
    (t) => { turn[2] = t; t.say(text("Still running.")); },
    ({ end }) => end(),
  ], { endsOldTurn: false });
  const { agent, logs } = agentOn(agy);
  agent.prompt("train it", "inbox-1");
  await tick();
  agent.prompt("Status?", "inbox-2");
  await tick(120);
  assert.equal(agy.acp.sent.length, 2);
  assert.equal(agent.handoverOff, true);
  assert.equal(logs.filter((l) => l.includes("did not end the turn ccmux handed over (no reply after 30 ms)")).length, 1, logs.join(""));
  agent.prompt("2+3?", "inbox-3");
  await tick(80);
  assert.equal(agy.acp.sent.length, 2, "the third message waits for the turn to end, as before");
  turn[2].say(command("c1", "completed"));
  turn[2].end();
  await tick();
  assert.equal(agy.acp.sent.length, 3);
  assert.equal(agent.snapshot().busy, false);
  await agent.shutdown();
});

test("two messages waiting: the second is not sent before the agent has begun to answer the first", async () => {
  const turn = [];
  const agy = fakeAgy([
    ({ say }) => { say(command("c1", "in_progress")); say(text("started")); },
    (t) => { turn[2] = t; }, // agy is slow to answer (seen live: up to 20 s)
    (t) => { turn[3] = t; t.say(command("c1", "completed")); t.say(text("Five")); t.end(); },
  ]);
  const { agent } = agentOn(agy);
  agent.prompt("train it", "inbox-1");
  await tick();
  agent.prompt("Status?", "inbox-2");
  agent.prompt("2+3?", "inbox-3");
  await tick(120);
  assert.equal(agy.acp.sent.length, 2, "the first of them is sent; the other waits for its answer to begin");
  turn[2].say(text("Still running."));
  await tick(80);
  assert.equal(agy.acp.sent.length, 3);
  assert.equal(agent.snapshot().busy, false);
  await agent.shutdown();
});

test("Stop on a command's row ends that command's process group only, and the agent is told with its next message", async () => {
  let first = null;
  const agy = fakeAgy([
    (t) => {
      first = t;
      t.say(command("c1", "in_progress"));
      t.say(command("c2", "in_progress", "npm test"));
      t.say({ sessionUpdate: "tool_call", toolCallId: "c3", name: "invoke_subagent", status: "in_progress", rawInput: { Role: "Lister" } });
    },
    ({ end }) => end(),
  ]);
  const killed = [];
  const procs = { 600: "ssh gpu poll.sh", 610: "npm test" };
  const procFS = {
    pids: () => Object.keys(procs).map(Number),
    stat: (pid) => `${pid} (bash) S 500 ${pid} ${pid} 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 ${pid} 0 0`,
    cmdline: (pid) => ["bash", "-c", procs[pid]].join("\0") + "\0",
  };
  const { agent, logs } = agentOn(agy, { procFS, kill: (pid, signal) => killed.push([pid, signal]) });
  agent.prompt("train it", "inbox-1");
  await tick();
  const tasks = agent.snapshot().info.tasks;
  assert.deepEqual(tasks.map((t) => [t.type, t.stoppable]), [["local_bash", true], ["local_bash", true], ["local_agent", false]]);

  await assert.rejects(agent.stopTask(tasks[2].id), (err) => err.refused && /only a command can be stopped by itself/.test(err.message));
  await assert.rejects(agent.stopTask("agy-nope"), (err) => err.refused && /not running any more/.test(err.message));
  assert.deepEqual(killed, []);

  agent.sdk.kill = () => { const e = new Error("kill ESRCH"); e.code = "ESRCH"; throw e; };
  await assert.rejects(agent.stopTask(tasks[1].id), (err) => err.refused && /could not be stopped \(kill ESRCH\): it may have just ended/.test(err.message), "a process that went in that moment is a no, not a failure");
  agent.sdk.kill = (pid, signal) => killed.push([pid, signal]);
  await agent.stopTask(tasks[1].id);
  assert.deepEqual(killed, [[-610, "SIGTERM"]], "the group of `npm test`, not of the poll");
  assert.ok(logs.some((l) => l.includes('stopped the command "npm test" (process group 610)')), logs.join(""));
  delete procs[610];
  await assert.rejects(agent.stopTask(tasks[1].id), (err) => err.refused && /process is gone/.test(err.message), "a second click stops nothing else");
  assert.deepEqual(killed.length, 1);

  first.say(command("c2", "failed", "npm test")); // agy: "Command was terminated by signal or canceled"
  first.say(command("c1", "completed"));
  first.say({ sessionUpdate: "tool_call_update", toolCallId: "c3", status: "failed" });
  first.end();
  await tick();
  assert.deepEqual(agent.snapshot().info.tasks, []);
  agent.prompt("what happened?", "inbox-2");
  await tick();
  assert.match(agy.acp.sent[1][0].text, /^\[ccmux: the person stopped your command "npm test" \(Stop on its row in the tray\)\. Do not start it again unless they ask\.\]$/);
  assert.deepEqual(texts(agy.acp.sent[1]).slice(1), ["what happened?"]);
  agent.prompt("and now?", "inbox-3");
  await tick();
  assert.deepEqual(texts(agy.acp.sent[2]), ["and now?"], "said once");
  await agent.shutdown();
});

test("a question card keeps the queue, and hands over once answered or rejected", async () => {
  for (const reject of [false, true]) {
    const agy = fakeAgy([
      ({ say }) => { say(text("Need input.")); },
      ({ say, end }) => { say(text("Got it.")); end(); },
    ]);
    const { agent } = agentOn(agy);
    agent.prompt("pick one", "qc-1");
    await tick();
    const answer = agy.ask("elicitation/create", {
      message: "Choose a color",
      requestedSchema: { type: "object", properties: { color: { type: "string", enum: ["red", "blue"] } } },
    });
    await tick();
    agent.prompt("actually make it green", "qc-2");
    await tick(80);
    assert.equal(agy.acp.sent.length, 1, "does not butt in while question card is open");
    const qid = agent.pendingQuestions()[0].id;
    if (reject) agent.rejectQuestion(qid);
    else agent.replyQuestion(qid, [["red"]]);
    await answer;
    assert.equal(agy.acp.sent.length, 1, "quietSince resets on card close so handover waits for quietMs");
    await tick(80);
    assert.equal(agy.acp.sent.length, 2, "hands over once question card closes");
    assert.equal(agent.snapshot().busy, false);
    await agent.shutdown();
  }
});

test("watchHandedOver broadcasts session.error and logs overlapping rejections after handoverOff", async () => {
  const agy = fakeAgy([
    ({ say }) => { say(text("Working...")); },
    ({ say, end }) => { say(text("Next.")); end(); },
  ]);
  const { agent, logs } = agentOn(agy, { quietMs: 20, handoverReplyMs: 200 });
  const events = [];
  agent.clients.add({ write(chunk) { events.push(chunk); }, end() {} });

  let failFirst;
  const origPrompt = agy.acp.prompt.bind(agy.acp);
  let calls = 0;
  agy.acp.prompt = (sid, blocks) => {
    calls++;
    if (calls === 1) {
      origPrompt(sid, blocks);
      return new Promise((_, reject) => { failFirst = reject; });
    }
    return origPrompt(sid, blocks);
  };

  agent.prompt("first", "err-1");
  await tick();
  agent.prompt("second", "err-2");
  await tick(60);
  assert.equal(agy.acp.sent.length, 2, "handed over to second prompt");

  failFirst(new Error("upstream 500"));
  await tick();
  assert.ok(events.some((c) => c.includes("session.error") && c.includes("upstream 500")), "surfaces handed-over RPC rejection as session.error");
  assert.ok(logs.some((l) => l.includes("upstream 500")), "logs handed-over rejection");

  // Second rejection after handoverOff is already set still logs and broadcasts.
  agent.watchHandedOver(Promise.reject(new Error("second boom")));
  await tick();
  assert.ok(logs.some((l) => l.includes("handed-over turn failed: second boom")));
  assert.ok(events.some((c) => c.includes("second boom")));
  await agent.shutdown();
});

test("a daemon command that outlives its turn stays in the tray until its process exits or is stopped", async () => {
  const daemonCmd = {
    sessionUpdate: "tool_call", toolCallId: "d1", name: "run_command", kind: "execute", status: "in_progress",
    rawInput: { CommandLine: "npm run dev", IsDaemon: true, WaitMsBeforeAsync: 500, toolSummary: "Dev server" },
  };
  const agy = fakeAgy([
    ({ say, end }) => { say(daemonCmd); say(text("Started dev server.")); end(); },
    ({ say }) => { say(text("Thinking...")); },
    ({ end }) => end(),
  ]);
  const procs = { 620: "npm run dev" };
  const killed = [];
  const procFS = {
    pids: () => Object.keys(procs).map(Number),
    stat: (pid) => `${pid} (bash) S 500 ${pid} ${pid} 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 ${pid} 0 0`,
    cmdline: (pid) => ["bash", "-c", procs[pid]].join("\0") + "\0",
  };
  const { agent } = agentOn(agy, { procFS, bgPollMs: 25, quietMs: 20, kill: (pid, sig) => { killed.push([pid, sig]); delete procs[-pid]; } });

  agent.prompt("start server", "inbox-d1");
  await tick();
  assert.equal(agent.snapshot().busy, false, "the turn returned while the daemon keeps running");
  assert.deepEqual(tasksOf(agent), ["Dev server"], "the daemon stays visible in the tray across turns");

  // A queued message in a later turn is not told it waits on the detached daemon,
  // and if it hands over mid-turn it gets the general mid-turn note (not the daemon command).
  agent.prompt("explain architecture", "inbox-d2");
  await tick();
  agent.prompt("also check tests", "inbox-d3");
  await tick(80);
  assert.equal(agent.snapshot().info.queuedBehind, undefined, "a detached daemon does not make a queued prompt say it waits on a command");
  assert.equal(agy.acp.sent.length, 3, "handed over mid-turn while daemon runs in background");
  assert.equal(
    agy.acp.sent[2][0].text,
    "[ccmux: new message from the user while you were working. Fold it into your current work and carry on without dropping what you were doing.]",
    "detached daemon from an earlier turn is not listed as a running turn command",
  );
  assert.deepEqual(tasksOf(agent), ["Dev server"], "still visible after the next turn too");

  // Stopping it from the tray kills its process group and the poller removes it.
  await agent.stopTask(agent.snapshot().info.tasks[0].id);
  assert.deepEqual(killed, [[-620, "SIGTERM"]]);
  await tick(60);
  assert.deepEqual(agent.snapshot().info.tasks, [], "dropped once its process is gone");
  await agent.shutdown();
});
