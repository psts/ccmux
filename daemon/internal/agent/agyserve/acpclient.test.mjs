import { test } from "node:test";
import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { PassThrough } from "node:stream";
import { ACPClient } from "./acpclient.mjs";

function fakeProc() {
  const proc = new EventEmitter();
  proc.stdin = new PassThrough();
  proc.stdout = new PassThrough();
  proc.stderr = new PassThrough();
  proc.written = [];
  proc.stdin.setEncoding("utf8");
  proc.stdin.on("data", (chunk) => {
    for (const line of chunk.split("\n")) {
      if (line.trim()) proc.written.push(JSON.parse(line));
    }
  });
  proc.kill = () => { proc.emit("exit", 0, "SIGTERM"); };
  return proc;
}

test("ACPClient correlates requests, notifications, and server requests", async () => {
  const proc = fakeProc();
  const updates = [];
  const client = new ACPClient({
    bin: "agy",
    spawn: () => proc,
    onUpdate: (u) => updates.push(u),
    onRequest: async (method, params) => {
      assert.equal(method, "session/request_permission");
      return { outcome: { outcome: "selected", optionId: params.options[0].optionId } };
    },
  });

  const initP = client.initialize();
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(proc.written[0].method, "initialize");
  assert.deepEqual(proc.written[0].params.clientCapabilities, { elicitation: { form: {} } }, "form elicitation declared, or agy asks in plain text");
  proc.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: proc.written[0].id, result: { protocolVersion: 1, agentInfo: { version: "1.5.25" } } }) + "\n");
  const initRes = await initP;
  assert.equal(initRes.agentInfo.version, "1.5.25");

  // Incoming notification
  proc.stdout.write(JSON.stringify({ jsonrpc: "2.0", method: "session/update", params: { sessionId: "s1", update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "hi" } } } }) + "\n");
  // Incoming server->client request
  proc.stdout.write(JSON.stringify({ jsonrpc: "2.0", id: 99, method: "session/request_permission", params: { options: [{ optionId: "allow_once" }] } }) + "\n");
  await new Promise((r) => setTimeout(r, 20));

  assert.equal(updates.length, 1);
  assert.equal(updates[0].update.content.text, "hi");
  const reply = proc.written.find((m) => m.id === 99);
  assert.equal(reply.result.outcome.optionId, "allow_once");

  // session/cancel must be sent as a JSON-RPC notification (no id).
  await client.cancel("s1");
  await new Promise((r) => setTimeout(r, 10));
  const cancelMsg = proc.written.find((m) => m.method === "session/cancel");
  assert.ok(cancelMsg);
  assert.equal("id" in cancelMsg, false);

  client.close();
});

test("ACPClient rejects in-flight requests on unexpected process exit", async () => {
  const proc = fakeProc();
  let exited = false;
  const client = new ACPClient({
    bin: "agy",
    spawn: () => proc,
    onExit: () => { exited = true; },
  });
  const p = client.initialize();
  await new Promise((r) => setTimeout(r, 10));
  proc.emit("exit", 1, null);
  await assert.rejects(p, /agy acp exited/);
  assert.equal(exited, true);
});
