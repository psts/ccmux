import { test } from "node:test";
import assert from "node:assert/strict";
import { AgyAgent, mapToolForFence } from "./agyagent.mjs";
import { parseAgyArgs } from "./agyargs.mjs";

function makeStubACP() {
  const calls = [];
  let opts = null;
  const acp = {
    calls,
    async initialize() {
      calls.push(["initialize"]);
      return { protocolVersion: 1, agentInfo: { name: "Antigravity ACP Server", version: "1.5.25" } };
    },
    async newSession(params) {
      calls.push(["newSession", params]);
      return {
        sessionId: "acp-sess-1",
        configOptions: [
          { id: "model", currentValue: "gemini-4-neon", options: [{ value: "gemini-4-neon", name: "Gemini 4 Neon" }, { value: "gemini-4-hydrogen", name: "Gemini 4 Hydrogen" }] },
          { id: "thought_level", currentValue: "high", options: [{ value: "low" }, { value: "medium" }, { value: "high" }, { value: "xhigh" }] },
          { id: "mode", currentValue: "default", options: [{ value: "default" }, { value: "accept-edits" }, { value: "plan" }] },
        ],
      };
    },
    async setConfigOption(sid, cid, val) {
      calls.push(["setConfigOption", sid, cid, val]);
      return {};
    },
    async setMode(sid, mode) {
      calls.push(["setMode", sid, mode]);
      return {};
    },
    async prompt(sid, blocks) {
      calls.push(["prompt", sid, blocks]);
      opts.onUpdate({ sessionId: sid, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Answer!" } } });
      return { stopReason: "end_turn", usage: { inputTokens: 100, outputTokens: 20 } };
    },
    async cancel(sid) { calls.push(["cancel", sid]); },
    async closeSession(sid) { calls.push(["closeSession", sid]); },
    close() { calls.push(["close"]); },
  };
  return {
    acp,
    factory: (o) => { opts = o; return acp; },
    triggerRequest: (method, params) => opts.onRequest(method, params),
  };
}

test("AgyAgent opens ACP session, persists acpSessionId, streams prompt, and handles permissions", async () => {
  const files = {};
  const logs = [];
  const signals = [];
  const stub = makeStubACP();
  const o = parseAgyArgs([
    "--socket", "/tmp/s.sock", "--state", "/tmp/s.state.json", "--session-auto", "conv-1",
    "--agy", "/usr/bin/agy", "--model", "gemini-4-hydrogen", "--effort", "medium", "--peers-command", "/bin/peers",
  ]);
  const agent = new AgyAgent(o, {
    cwd: "/tmp/repo",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => {
      if (files[p]) return files[p];
      const e = new Error("enoent"); e.code = "ENOENT"; throw e;
    },
    writeFile: (p, t) => { files[p] = t; },
    rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {},
    fetch: async (url, req) => { signals.push([url, JSON.parse(req.body)]); return { ok: true, json: async () => ({}) }; },
    out: (s) => logs.push(s),
    err: () => {},
    createACPClient: stub.factory,
  });

  await agent.preload();
  assert.equal(agent.hello().runtime, "antigravity");
  assert.equal(agent.hello().sdk, "1.5.25");
  assert.equal(agent.state.acpSessionFor("conv-1"), "acp-sess-1");
  assert.ok(stub.acp.calls.some((c) => c[0] === "setConfigOption" && c[2] === "model" && c[3] === "gemini-4-hydrogen"));
  assert.ok(stub.acp.calls.some((c) => c[0] === "setConfigOption" && c[2] === "thought_level" && c[3] === "medium"));

  // Send a prompt and wait for turn completion.
  assert.equal(agent.prompt("hello world", "inbox-1"), true);
  assert.equal(agent.prompt("hello world", "inbox-1"), false, "duplicate inbox id is dropped");
  await new Promise((r) => setTimeout(r, 30));
  assert.deepEqual(agent.delivered(["inbox-1", "other"]), ["inbox-1"]);
  const snap = agent.snapshot();
  assert.equal(snap.messages.length, 2);
  assert.equal(snap.messages[1].parts[0].text, "Answer!");
  assert.equal(snap.busy, false);

  // Permission card flow.
  const permPromise = stub.triggerRequest("session/request_permission", {
    toolCall: { toolCallId: "t1", kind: "execute", title: "rm -rf /tmp/x", rawInput: { CommandLine: "rm -rf /tmp/x" } },
    options: [{ optionId: "allow1", kind: "allow_once" }, { optionId: "deny1", kind: "reject_once" }],
  });
  await new Promise((r) => setTimeout(r, 10));
  const pending = agent.pendingPermissions();
  assert.equal(pending.length, 1);
  assert.equal(agent.replyPermission(pending[0].id, "once"), true);
  const outcome = await permPromise;
  assert.deepEqual(outcome, { outcome: { outcome: "selected", optionId: "allow1" } });

  // Mode and effort switching.
  await agent.setMode("acceptEdits");
  assert.ok(stub.acp.calls.some((c) => c[0] === "setMode" && c[2] === "accept-edits"));
  await assert.rejects(agent.rewind("x", false), /rewind is not supported/);
  await agent.shutdown();
});

test("AgyAgent preserves open turn on shutdown and enforces fences even in acceptEdits/auto mode", async () => {
  const files = {};
  const signals = [];
  let resolvePrompt = null;
  const stub = makeStubACP();
  stub.acp.prompt = async () => new Promise((r) => { resolvePrompt = r; });
  stub.acp.close = () => { if (resolvePrompt) resolvePrompt = null; };

  const o = parseAgyArgs([
    "--socket", "/tmp/s.sock", "--state", "/tmp/s.state.json", "--session-auto", "conv-fence",
    "--agy", "/usr/bin/agy", "--permission-mode", "auto", "--keep-out-files", "/repo",
  ]);
  const agent = new AgyAgent(o, {
    cwd: "/wt",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; },
    rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {},
    fetch: async (url, req) => { signals.push(JSON.parse(req.body).state); return { ok: true, json: async () => ({}) }; },
    out: () => {},
    err: () => {},
    createACPClient: stub.factory,
  });

  await agent.preload();
  // With a fence active, ACP must stay in "default" mode (not "accept-edits").
  const modeCall = stub.acp.calls.find((c) => c[0] === "setMode");
  assert.equal(modeCall[2], "default");

  // A write into /repo (outside /wt) must be denied even in auto mode.
  const denied = await stub.triggerRequest("session/request_permission", {
    toolCall: { toolCallId: "t2", kind: "edit", title: "Edit /repo/a.go", rawInput: { path: "/repo/a.go" } },
    options: [{ optionId: "allow1", kind: "allow_once" }, { optionId: "deny1", kind: "reject_once" }],
  });
  assert.deepEqual(denied, { outcome: { outcome: "selected", optionId: "deny1" } });

  // Shutdown mid-turn must keep open turn in state and signal "stopped", not "idle".
  agent.prompt("long work", "inbox-open");
  await new Promise((r) => setTimeout(r, 20));
  await agent.shutdown();
  assert.equal(agent.state.open.length, 1);
  assert.equal(signals[signals.length - 1], "stopped");
  assert.ok(!signals.includes("idle"));
});

function quietAgent(stub, args, sent = []) {
  const files = {};
  const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/s.state.json", ...args]);
  return new AgyAgent(o, {
    cwd: "/tmp/repo",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; },
    rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {},
    fetch: async (url, req) => { sent.push([url, JSON.parse(req.body)]); return { ok: true, json: async () => ({}) }; },
    out: () => {},
    err: () => {},
    createACPClient: stub.factory,
  });
}

test("agy's elicitation/create is a question card, and the answer goes back as its form", async () => {
  const stub = makeStubACP();
  const sent = [];
  const agent = quietAgent(stub, ["--session-auto", "conv-q"], sent);
  const seen = [];
  agent.clients.add({ write: (line) => seen.push(line), end: () => {} });
  await agent.preload();
  const reply = stub.triggerRequest("elicitation/create", {
    sessionId: "acp-sess-1", toolCallId: "call_9", mode: "form", message: "The agent has 1 questions.",
    requestedSchema: { type: "object", properties: {
      q1: { type: "string", title: "Which colour?", oneOf: [{ const: "1", title: "Red" }, { const: "2", title: "Blue" }] },
      q1_other: { type: "string", title: "Other", description: "Optional free-form answer to: Which colour?" },
    } },
  });
  await new Promise((r) => setTimeout(r, 5));
  const [card] = agent.pendingQuestions();
  assert.deepEqual(card.questions[0].options.map((o) => o.label), ["Red", "Blue"]);
  assert.ok(seen.some((l) => l.includes('"question.asked"')));
  assert.ok(sent.some(([url, body]) => url.endsWith("/agent-ask") && body.kind === "question"), "the card is relayed to the bus too");
  assert.equal(agent.replyQuestion(card.id, [["Blue"]]), true);
  assert.deepEqual(await reply, { action: "accept", content: { q1: "2" } });
  await agent.shutdown();
});

test("a sub-agent shows in session.info.tasks while the turn runs, and leaves when it ends", async () => {
  const stub = makeStubACP();
  let finish = null;
  let opts = null;
  const factory = stub.factory;
  stub.factory = (o) => { opts = o; return factory(o); };
  stub.acp.prompt = (sid) => new Promise((r) => {
    opts.onUpdate({ sessionId: sid, update: { sessionUpdate: "tool_call", toolCallId: "c1", name: "invoke_subagent", kind: "other", status: "in_progress", rawInput: { Role: "Sleep Runner", TypeName: "self" } } });
    opts.onUpdate({ sessionId: sid, update: { sessionUpdate: "tool_call_update", toolCallId: "c1", name: "invoke_subagent", kind: "other", status: "completed" } });
    finish = () => r({ stopReason: "end_turn" });
  });
  const agent = quietAgent(stub, ["--session-auto", "conv-t"]);
  agent.prompt("go", "inbox-t");
  await new Promise((r) => setTimeout(r, 20));
  assert.deepEqual(agent.snapshot().info.tasks.map((t) => [t.type, t.description, t.stoppable]), [["local_agent", "Sleep Runner", false]]);
  finish();
  await new Promise((r) => setTimeout(r, 20));
  assert.deepEqual(agent.snapshot().info.tasks, []);
  await agent.shutdown();
});

test("a turn that fails or is cut off clears its tasks too", async () => {
  for (const cut of [false, true]) {
    const stub = makeStubACP();
    let fail = null;
    let opts = null;
    const factory = stub.factory;
    stub.factory = (o) => { opts = o; return factory(o); };
    stub.acp.prompt = (sid) => new Promise((_, reject) => {
      opts.onUpdate({ sessionId: sid, update: { sessionUpdate: "tool_call", toolCallId: "c1", name: "invoke_subagent", kind: "other", status: "completed", rawInput: { Role: "Lister" } } });
      fail = () => reject(new Error(cut ? "cancelled" : "agy fell over"));
    });
    const agent = quietAgent(stub, ["--session-auto", "conv-f" + cut]);
    agent.prompt("go", "inbox-f");
    await new Promise((r) => setTimeout(r, 20));
    assert.equal(agent.snapshot().info.tasks.length, 1);
    if (cut) await agent.interrupt();
    fail();
    await new Promise((r) => setTimeout(r, 20));
    assert.deepEqual(agent.snapshot().info.tasks, [], cut ? "interrupted" : "failed");
    assert.equal(agent.snapshot().busy, false);
    await agent.shutdown();
  }
});

test("mapToolForFence falls back on the call's kind for a name it does not list", () => {
  assert.equal(mapToolForFence("some_new_shell", { CommandLine: "ls" }, { kind: "execute" }).name, "Bash");
  assert.equal(mapToolForFence("peek_file", { Path: "/m/a.txt" }, { kind: "read" }).name, "Read");
  assert.equal(mapToolForFence("peek_file", { Path: "/m/a.txt" }, { kind: "read" }).input.file_path, "/m/a.txt");
  assert.equal(mapToolForFence("write_to_file", { TargetFile: "/a" }, { kind: "other" }).name, "Write");
  assert.equal(mapToolForFence("search_web", {}, { kind: "fetch" }).name, "search_web");
});
