import { test } from "node:test";
import assert from "node:assert/strict";
import { AgyAgent } from "./agyagent.mjs";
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
