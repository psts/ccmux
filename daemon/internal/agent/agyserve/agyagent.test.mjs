import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, existsSync, readdirSync, statSync, rmSync, renameSync } from "node:fs";
import { spawn } from "node:child_process";
import { tmpdir } from "node:os";
import { join } from "node:path";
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
    triggerUpdate: (update) => opts.onUpdate({ sessionId: "acp-sess-1", update }),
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
  await assert.rejects(agent.rewind("x", false), /not in this conversation/);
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

const realBridgeFS = {
  readFile: (p, enc) => readFileSync(p, enc),
  readBytes: (p) => readFileSync(p),
  writeFile: (p, bytes) => writeFileSync(p, bytes),
  mkdir: (d) => mkdirSync(d, { recursive: true, mode: 0o700 }),
  exists: existsSync,
  readdir: (d) => readdirSync(d, { withFileTypes: true }),
  stat: statSync,
  rm: (p) => rmSync(p, { recursive: true, force: true }),
};

function runHookScript(script, toolCall) {
  return new Promise((resolve, reject) => {
    const proc = spawn(process.execPath, [script], { stdio: ["pipe", "pipe", "pipe"] });
    let out = "", err = "";
    proc.stdout.setEncoding("utf8");
    proc.stdout.on("data", (c) => { out += c; });
    proc.stderr.setEncoding("utf8");
    proc.stderr.on("data", (c) => { err += c; });
    proc.on("error", reject);
    proc.on("close", (code) => {
      if (code !== 0) reject(new Error(`hook exited ${code}: ${err}`));
      else resolve(JSON.parse(out));
    });
    proc.stdin.end(JSON.stringify({ toolCall }));
  });
}

test("--read-only 1 with empty --permission-mode sets default mode, wires PreToolUse hook, refuses edits/mutating commands, and calls first-edit", async () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-ro-test-"));
  const repo = join(dir, "repo");
  mkdirSync(repo, { recursive: true });
  const targetFile = join(repo, "a.js");
  writeFileSync(targetFile, "original\n");
  const stateFile = join(dir, "conv-ro.state.json");

  let clientOpts = null;
  const stub = makeStubACP();
  const baseFactory = stub.factory;
  stub.factory = (o) => { clientOpts = o; return baseFactory(o); };

  const firstEdits = [];
  const o = parseAgyArgs([
    "--socket", join(dir, "s.sock"), "--state", stateFile, "--session-auto", "conv-ro",
    "--agy", "/usr/bin/agy", "--read-only", "1",
  ]);
  const agent = new AgyAgent(o, {
    cwd: repo,
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p, enc) => readFileSync(p, enc),
    writeFile: (p, t) => writeFileSync(p, t, { mode: 0o600 }),
    rename: renameSync,
    exit: () => {},
    fetch: async (url, req) => {
      const body = JSON.parse(req.body);
      if (url.endsWith("/first-edit")) {
        firstEdits.push(body);
        return { ok: true, json: async () => ({ message: "moving to worktree", notice: "now in worktree" }) };
      }
      return { ok: true, json: async () => ({}) };
    },
    bridgeFS: realBridgeFS,
    out: () => {},
    err: () => {},
    createACPClient: stub.factory,
  });

  try {
    await agent.preload();
    // Even with empty --permission-mode, setMode("default") must be called when fenced.
    assert.ok(stub.acp.calls.some((c) => c[0] === "setMode" && c[2] === "default"));
    // Loadout dir with .agents/hooks.json must be materialized and passed via --add-dir even with no plugins.
    assert.ok(agent.loadoutDir);
    assert.ok(clientOpts.args.includes(agent.loadoutDir));
    const hookScript = join(agent.loadoutDir, ".agents", "ccmux-fence-hook.mjs");
    assert.ok(existsSync(join(agent.loadoutDir, ".agents", "hooks.json")));

    // Drive the real PreToolUse hook script against the agent's live FenceServer.
    assert.deepEqual(await runHookScript(hookScript, { name: "read_file", args: { Path: targetFile } }), { decision: "allow" });
    assert.deepEqual(await runHookScript(hookScript, { name: "run_command", args: { CommandLine: "git status" } }), { decision: "allow" });

    const editRes = await runHookScript(hookScript, { name: "edit_file", args: { Path: targetFile, Target: "original", Replacement: "bad" } });
    assert.equal(editRes.decision, "deny");
    assert.equal(editRes.reason, "moving to worktree");

    const writeRes = await runHookScript(hookScript, { name: "write_file", args: { Path: join(repo, "new.js"), Content: "x" } });
    assert.equal(writeRes.decision, "deny");

    const cmdRes = await runHookScript(hookScript, { name: "run_command", args: { CommandLine: "touch foo" } });
    assert.equal(cmdRes.decision, "deny");

    assert.deepEqual(firstEdits, [{ tool: "Edit" }, { tool: "Write" }, { tool: "Bash" }]);
    assert.equal(agent.state.note, "now in worktree");
    assert.equal(readFileSync(targetFile, "utf8"), "original\n");
  } finally {
    await agent.shutdown();
    rmSync(dir, { recursive: true, force: true });
  }
});

test("--keep-out and --keep-out-files block repo edits while allowing worktree edits", async () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-ko-test-"));
  const repo = join(dir, "repo");
  const wt = join(dir, "wt");
  mkdirSync(repo, { recursive: true });
  mkdirSync(wt, { recursive: true });

  try {
    for (const [flag, shellBlocked] of [["--keep-out", true], ["--keep-out-files", false]]) {
      const stub = makeStubACP();
      const o = parseAgyArgs([
        "--socket", join(dir, "s.sock"), "--state", join(dir, `state-${flag}.json`),
        "--session-auto", `conv-${flag}`, "--agy", "/usr/bin/agy", flag, repo,
      ]);
      const agent = new AgyAgent(o, {
        cwd: wt,
        env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
        readFile: (p, enc) => readFileSync(p, enc),
        writeFile: (p, t) => writeFileSync(p, t, { mode: 0o600 }),
        rename: renameSync,
        exit: () => {},
        fetch: async () => ({ ok: true, json: async () => ({}) }),
        bridgeFS: realBridgeFS,
        out: () => {},
        err: () => {},
        createACPClient: stub.factory,
      });
      await agent.preload();
      const hookScript = join(agent.loadoutDir, ".agents", "ccmux-fence-hook.mjs");

      // Editing inside repo is always denied.
      const repoEdit = await runHookScript(hookScript, { name: "edit_file", args: { Path: join(repo, "a.go") } });
      assert.equal(repoEdit.decision, "deny", flag);
      assert.match(repoEdit.reason, /worktree/);

      // Editing inside worktree is allowed.
      assert.deepEqual(await runHookScript(hookScript, { name: "edit_file", args: { Path: join(wt, "a.go") } }), { decision: "allow" }, flag);

      // A shell command that changes the repo is denied for --keep-out, allowed for --keep-out-files.
      const cpCmd = await runHookScript(hookScript, { name: "run_command", args: { CommandLine: `touch ${join(repo, ".env")}` } });
      assert.equal(cpCmd.decision, shellBlocked ? "deny" : "allow", flag);

      // Tampering with the session's own hook config dir is always denied.
      const tamper = await runHookScript(hookScript, { name: "write_file", args: { Path: join(agent.loadoutDir, ".agents", "hooks.json") } });
      assert.equal(tamper.decision, "deny", flag);

      await agent.shutdown();
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("AgyAgent forks the ACP session onto the new cwd when relocated into a worktree", async () => {
  const files = {};
  const statePath = "/tmp/reloc.state.json";
  files[statePath] = JSON.stringify({
    open: [],
    delivered: [],
    note: "",
    acpSessions: { "conv-reloc": "acp-old" },
    acpCwds: { "conv-reloc": "/repo" },
  });
  const stub = makeStubACP();
  stub.acp.initialize = async () => {
    stub.acp.calls.push(["initialize"]);
    return {
      protocolVersion: 1,
      agentInfo: { name: "Antigravity ACP Server", version: "1.5.25" },
      agentCapabilities: { sessionCapabilities: { fork: {}, resume: {} } },
    };
  };
  let onUpdate = null;
  const origFactory = stub.factory;
  stub.factory = (o) => { onUpdate = o.onUpdate; return origFactory(o); };
  stub.acp.forkSession = async (params) => {
    stub.acp.calls.push(["forkSession", params]);
    return { sessionId: "acp-forked" };
  };
  stub.acp.loadSession = async (params) => {
    stub.acp.calls.push(["loadSession", params]);
    onUpdate({ sessionId: params.sessionId, update: { sessionUpdate: "user_message_chunk", content: { type: "text", text: "prior turn" } } });
    onUpdate({ sessionId: params.sessionId, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "prior reply" } } });
    // Historical subagent from an earlier turn must NOT stay stuck in info.tasks after replay.
    onUpdate({ sessionId: params.sessionId, update: { sessionUpdate: "tool_call", toolCallId: "old-sub", title: "Researcher", rawInput: { Role: "Researcher" }, _meta: { antigravity: { toolName: "invoke_subagent" } }, status: "in_progress" } });
    onUpdate({ sessionId: params.sessionId, update: { sessionUpdate: "tool_call_update", toolCallId: "old-sub", status: "completed" } });
    return { sessionId: params.sessionId, configOptions: [] };
  };

  const o = parseAgyArgs([
    "--socket", "/tmp/s.sock", "--state", statePath, "--session-auto", "conv-reloc",
    "--agy", "/usr/bin/agy", "--keep-out", "/repo",
  ]);
  const agent = new AgyAgent(o, {
    cwd: "/wt",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; },
    rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    out: () => {},
    err: () => {},
    createACPClient: stub.factory,
  });

  await agent.preload();
  assert.equal(agent.acpSessionId, "acp-forked");
  assert.equal(agent.state.acpSessionFor("conv-reloc"), "acp-forked");
  assert.equal(agent.state.acpCwdFor("conv-reloc"), "/wt");
  assert.deepEqual(agent.info.tasks || [], []);
  assert.deepEqual(agent.tasks.list(), []);
  const cache = JSON.parse(files[`${statePath}.transcript.json`]);
  assert.equal(cache.acpSessionId, "acp-forked");
  assert.equal(cache.turns.length, 2);
  const forkCall = stub.acp.calls.find((c) => c[0] === "forkSession");
  assert.equal(forkCall[1].sessionId, "acp-old");
  assert.equal(forkCall[1].cwd, "/wt");
  const loadCall = stub.acp.calls.find((c) => c[0] === "loadSession");
  assert.equal(loadCall[1].sessionId, "acp-forked");
  await agent.shutdown();
});

test("AgyAgent forkRelocated falls back on fork failure and never caches a failed loadSession replay", async () => {
  const files = {};
  const statePath = "/tmp/reloc-err.state.json";
  files[statePath] = JSON.stringify({
    open: [], delivered: [], note: "",
    acpSessions: { "conv-reloc-err": "acp-old" },
    acpCwds: { "conv-reloc-err": "/repo" },
  });
  const stub = makeStubACP();
  stub.acp.initialize = async () => ({
    protocolVersion: 1,
    agentInfo: { name: "Antigravity ACP Server", version: "1.5.25" },
    agentCapabilities: { sessionCapabilities: { fork: {}, resume: {} } },
  });
  stub.acp.forkSession = async () => { throw new Error("fork unsupported"); };
  stub.acp.loadSession = async (params) => {
    stub.acp.calls.push(["loadSession", params]);
    return { sessionId: params.sessionId, configOptions: [] };
  };
  const agent = new AgyAgent(parseAgyArgs([
    "--socket", "/tmp/s.sock", "--state", statePath, "--session-auto", "conv-reloc-err", "--agy", "/usr/bin/agy",
  ]), {
    cwd: "/wt",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => { if (files[p] !== undefined) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; },
    rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    out: () => {},
    err: () => {},
    createACPClient: stub.factory,
  });
  await agent.preload();
  assert.equal(agent.acpSessionId, "acp-old");
  assert.ok(stub.acp.calls.some((c) => c[0] === "loadSession" && c[1].sessionId === "acp-old"));
  await agent.shutdown();

  // When forkSession succeeds but loadSession throws mid-replay, transcript is reset and not persisted.
  const files2 = {};
  const statePath2 = "/tmp/reloc-loadfail.state.json";
  files2[statePath2] = JSON.stringify({
    open: [], delivered: [], note: "",
    acpSessions: { "conv-loadfail": "acp-old" },
    acpCwds: { "conv-loadfail": "/repo" },
  });
  const stub2 = makeStubACP();
  let onUpdate2 = null;
  const origFactory2 = stub2.factory;
  stub2.factory = (o) => { onUpdate2 = o.onUpdate; return origFactory2(o); };
  stub2.acp.initialize = async () => ({
    protocolVersion: 1,
    agentInfo: { name: "Antigravity ACP Server", version: "1.5.25" },
    agentCapabilities: { sessionCapabilities: { fork: {} } },
  });
  stub2.acp.forkSession = async () => ({ sessionId: "acp-forked-2" });
  stub2.acp.loadSession = async (params) => {
    onUpdate2({ sessionId: params.sessionId, update: { sessionUpdate: "user_message_chunk", content: { type: "text", text: "partial" } } });
    throw new Error("replay interrupted");
  };
  const agent2 = new AgyAgent(parseAgyArgs([
    "--socket", "/tmp/s.sock", "--state", statePath2, "--session-auto", "conv-loadfail", "--agy", "/usr/bin/agy",
  ]), {
    cwd: "/wt",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => { if (files2[p] !== undefined) return files2[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files2[p] = t; },
    rename: (a, b) => { files2[b] = files2[a]; delete files2[a]; },
    exit: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    out: () => {},
    err: () => {},
    createACPClient: stub2.factory,
  });
  await agent2.preload();
  assert.equal(agent2.acpSessionId, "acp-forked-2");
  assert.equal(files2[`${statePath2}.transcript.json`], undefined);
  assert.equal(agent2.transcript.turns.length, 0);
  await agent2.shutdown();
});

test("AgyAgent enforces --write-root walls alone, --read-only pathless writes, shadowed keys, and inMedia permission checks", async () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-walls-"));
  const wt = join(dir, "wt");
  const outside = join(dir, "outside");
  const mediaDir = join(dir, "media");
  mkdirSync(wt, { recursive: true });
  mkdirSync(outside, { recursive: true });
  mkdirSync(mediaDir, { recursive: true });
  const makeAgent = (extraArgs) => {
    const stub = makeStubACP();
    return new AgyAgent(parseAgyArgs([
      "--socket", "/tmp/s.sock", "--state", join(dir, "w.state.json"), "--session-auto", "conv-w",
      "--agy", "/usr/bin/agy", ...extraArgs,
    ]), {
      cwd: wt,
      env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
      readFile: () => { const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
      writeFile: () => {},
      rename: () => {},
      exit: () => {},
      fetch: async () => ({ ok: true, json: async () => ({}) }),
      out: () => {},
      err: () => {},
      createACPClient: stub.factory,
    });
  };
  try {
    // Dedicated --write-root-only agent (no --keep-out, no loadoutDir): wallVerdict itself must fire.
    const walled = makeAgent(["--write-root", wt, "--write-inside", "allow", "--media", mediaDir]);
    assert.equal((await walled.checkFence("write_file", { Path: join(wt, "ok.txt") })).decision, "allow");
    const outRes = await walled.checkFence("write_file", { Path: join(outside, "nope.txt") });
    assert.equal(outRes.decision, "deny");
    assert.match(outRes.reason, /outside|allowed|wall/i);
    assert.equal((await walled.checkFence("write_file", { Path: join(outside, "nope.txt"), CommandLine: "ls" })).decision, "deny");
    assert.equal((await walled.checkFence("move_file", { SourcePath: join(outside, "a.txt"), DestinationPath: join(wt, "a.txt") })).decision, "deny");
    assert.equal((await walled.checkFence("write_file", { file_path: join(wt, "ok.txt"), Path: join(outside, "evil.txt") })).decision, "deny");
    // Pathless write must fail closed on --write-root alone without loadoutDir.
    assert.equal((await walled.checkFence("write_file", {})).decision, "deny");

    // handlePermissionRequest with --write-inside allow approves inside wt and rejects outside/pathless.
    const opts = [
      { optionId: "allow_once", kind: "allow_once" },
      { optionId: "reject_once", kind: "reject_once" },
    ];
    const allowIn = await walled.handlePermissionRequest({
      toolCall: { title: "write_file", kind: "edit", rawInput: { Path: join(wt, "ok.txt") }, _meta: { antigravity: { toolName: "write_file" } } },
      options: opts,
    });
    assert.equal(allowIn.outcome.optionId, "allow_once");
    const rejectOut = await walled.handlePermissionRequest({
      toolCall: { title: "move_file", kind: "move", rawInput: { SourcePath: join(outside, "a.txt"), DestinationPath: join(wt, "a.txt") }, _meta: { antigravity: { toolName: "move_file" } } },
      options: opts,
    });
    assert.equal(rejectOut.outcome.optionId, "reject_once");
    // inMedia auto-approval must NOT approve shadowed Read pointing outside mediaDir.
    const shadowReadPromise = walled.handlePermissionRequest({
      toolCall: { title: "read_file", kind: "read", rawInput: { file_path: join(mediaDir, "img.png"), Path: join(outside, "secret.txt") }, _meta: { antigravity: { toolName: "read_file" } } },
      options: opts,
    });
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(walled.permissions.size, 1, "shadowed read_file must raise a permission card rather than auto-approving via inMedia");
    const [askId] = [...walled.permissions.keys()];
    walled.replyPermission(askId, "reject");
    assert.equal((await shadowReadPromise).outcome.optionId, "reject_once");

    // Internal error inside checkFence fails closed.
    const bad = await walled.checkFence("edit_file", { get Path() { throw new Error("getter boom"); } });
    assert.equal(bad.decision, "deny");
    assert.match(bad.reason, /getter boom/);
    await walled.shutdown();

    // Dedicated --read-only-only agent (no loadoutDir): pathless write fails closed.
    const ro = makeAgent(["--read-only", "1"]);
    assert.equal((await ro.checkFence("write_file", {})).decision, "deny");
    await ro.shutdown();

    // Dedicated --keep-out agent: shadowed Cwd/cwd and CommandLine/command both denied.
    const ko = makeAgent(["--keep-out", outside]);
    assert.equal((await ko.checkFence("run_command", { command: "ls", CommandLine: `rm -f ${join(outside, "x")}` })).decision, "deny");
    assert.equal((await ko.checkFence("run_command", { CommandLine: "rm -rf src", Cwd: wt, cwd: outside })).decision, "deny");
    await ko.shutdown();
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

function makeResumeAgent(files, stub, statePath = "/tmp/res.state.json", conv = "conv-res") {
  const o = parseAgyArgs([
    "--socket", "/tmp/s.sock", "--state", statePath, "--session-auto", conv, "--agy", "/usr/bin/agy",
  ]);
  return new AgyAgent(o, {
    cwd: "/tmp/repo",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => { if (files[p] !== undefined) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; },
    rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    out: () => {},
    err: () => {},
    createACPClient: stub.factory,
  });
}

function makeResumableStub(withResumeCap = true) {
  const stub = makeStubACP();
  let opts = null;
  const baseFactory = stub.factory;
  stub.factory = (o) => { opts = o; return baseFactory(o); };
  stub.acp.initialize = async () => {
    stub.acp.calls.push(["initialize"]);
    return {
      protocolVersion: 1,
      agentInfo: { name: "Antigravity ACP Server", version: "1.5.25" },
      agentCapabilities: withResumeCap
        ? { loadSession: true, sessionCapabilities: { resume: {} } }
        : { loadSession: true },
    };
  };
  stub.acp.resumeSession = async (params) => {
    stub.acp.calls.push(["resumeSession", params]);
    return { sessionId: params.sessionId, configOptions: [] };
  };
  stub.acp.loadSession = async (params) => {
    stub.acp.calls.push(["loadSession", params]);
    opts.onUpdate({ sessionId: params.sessionId, update: { sessionUpdate: "user_message_chunk", content: { type: "text", text: "replayed user" } } });
    opts.onUpdate({ sessionId: params.sessionId, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "replayed reply" } } });
    return { sessionId: params.sessionId, configOptions: [] };
  };
  return stub;
}

test("AgyAgent restarts via session/resume with cached transcript and preserves messages across turns", async () => {
  const files = {};
  const statePath = "/tmp/resume-ok.state.json";

  // First run: create session, finish 1 turn, shut down.
  const stub1 = makeResumableStub(true);
  const agent1 = makeResumeAgent(files, stub1, statePath, "conv-r1");
  await agent1.preload();
  agent1.prompt("remember flamingo", "m1");
  await new Promise((r) => setTimeout(r, 30));
  await agent1.shutdown();
  assert.ok(files[statePath + ".transcript.json"], "transcript cache persisted");

  // Second run: restart with same state + transcript cache.
  const stub2 = makeResumableStub(true);
  const agent2 = makeResumeAgent(files, stub2, statePath, "conv-r1");
  await agent2.preload();
  assert.ok(stub2.acp.calls.some((c) => c[0] === "resumeSession" && c[1].sessionId === "acp-sess-1"));
  assert.ok(!stub2.acp.calls.some((c) => c[0] === "loadSession"), "must not call session/load on cache hit");
  assert.equal(agent2.snapshot().messages.length, 2);
  assert.equal(agent2.snapshot().messages[0].parts[0].text, "remember flamingo");
  assert.equal(agent2.snapshot().messages[1].parts[0].text, "Answer!");

  // A restart where nothing is said leaves the cache file alone.
  const idle = makeResumeAgent(files, makeResumableStub(true), statePath, "conv-r1");
  await idle.preload();
  const cachePath = statePath + ".transcript.json";
  const before = files[cachePath];
  files[cachePath] = "untouched";
  await idle.shutdown();
  assert.equal(files[cachePath], "untouched", "an idle restart must not rewrite the transcript cache");
  files[cachePath] = before;

  // A follow-up prompt appends cleanly and updates the cache.
  agent2.prompt("what was the word?", "m2");
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(agent2.snapshot().messages.length, 4);
  const cached = JSON.parse(files[statePath + ".transcript.json"]);
  assert.equal(cached.turns.length, 4);
  await agent2.shutdown();
});

test("AgyAgent falls back to session/load when transcript cache is missing, corrupted, or mismatched", async () => {
  const statePath = "/tmp/resume-miss.state.json";
  const baseState = JSON.stringify({ open: [], delivered: [], note: "", acpSessions: { "conv-m": "acp-sess-1" }, acpCwds: { "conv-m": "/tmp/repo" } });

  for (const [label, cacheContent] of [
    ["missing", undefined],
    ["corrupted", "{not valid json"],
    ["wrong sessionId", JSON.stringify({ version: 1, acpSessionId: "acp-other", seq: 1, turns: [], todos: [] })],
  ]) {
    const files = { [statePath]: baseState };
    if (cacheContent !== undefined) files[statePath + ".transcript.json"] = cacheContent;
    const stub = makeResumableStub(true);
    const agent = makeResumeAgent(files, stub, statePath, "conv-m");
    await agent.preload();
    assert.ok(!stub.acp.calls.some((c) => c[0] === "resumeSession"), `${label}: must not call resumeSession`);
    assert.ok(stub.acp.calls.some((c) => c[0] === "loadSession" && c[1].sessionId === "acp-sess-1"), `${label}: must fall back to loadSession`);
    assert.equal(agent.snapshot().messages.length, 2, `${label}: replayed messages loaded`);
    assert.ok(files[statePath + ".transcript.json"], `${label}: cache populated after loadSession`);
    await agent.shutdown();
  }
});

test("AgyAgent falls back to session/load with a fresh transcript when session/resume fails", async () => {
  const files = {};
  const statePath = "/tmp/resume-err.state.json";
  const stub1 = makeResumableStub(true);
  const agent1 = makeResumeAgent(files, stub1, statePath, "conv-e");
  await agent1.preload();
  agent1.prompt("turn 1", "e1");
  await new Promise((r) => setTimeout(r, 30));
  await agent1.shutdown();

  const stub2 = makeResumableStub(true);
  stub2.acp.resumeSession = async (params) => {
    stub2.acp.calls.push(["resumeSession", params]);
    throw new Error("resume unsupported for session");
  };
  const agent2 = makeResumeAgent(files, stub2, statePath, "conv-e");
  await agent2.preload();
  assert.ok(stub2.acp.calls.some((c) => c[0] === "resumeSession"));
  assert.ok(stub2.acp.calls.some((c) => c[0] === "loadSession" && c[1].sessionId === "acp-sess-1"));
  assert.equal(agent2.snapshot().messages.length, 2, "must not duplicate cached messages with replayed ones");
  assert.equal(agent2.snapshot().messages[0].parts[0].text, "replayed user");
  await agent2.shutdown();
});

test("AgyAgent calls session/load when initialize does not advertise resume capability", async () => {
  const files = {};
  const statePath = "/tmp/resume-nocap.state.json";
  const stub1 = makeResumableStub(true);
  const agent1 = makeResumeAgent(files, stub1, statePath, "conv-nc");
  await agent1.preload();
  agent1.prompt("turn 1", "nc1");
  await new Promise((r) => setTimeout(r, 30));
  await agent1.shutdown();

  const stub2 = makeResumableStub(false);
  const agent2 = makeResumeAgent(files, stub2, statePath, "conv-nc");
  await agent2.preload();
  assert.ok(!stub2.acp.calls.some((c) => c[0] === "resumeSession"));
  assert.ok(stub2.acp.calls.some((c) => c[0] === "loadSession" && c[1].sessionId === "acp-sess-1"));
  await agent2.shutdown();
});

async function queuedBehindRun(shutDown) {
  const stub = makeStubACP();
  let opts = null;
  let cancelTurn = null;
  let endTurn = null;
  const factory = stub.factory;
  stub.factory = (o) => { opts = o; return factory(o); };
  const answer = stub.acp.prompt;
  let turns = 0;
  stub.acp.prompt = (sid, blocks) => {
    if (++turns > 1) return answer(sid, blocks);
    return new Promise((r) => {
      opts.onUpdate({ sessionId: sid, update: { sessionUpdate: "tool_call", toolCallId: "c1", name: "run_command", kind: "execute", status: "in_progress", rawInput: { CommandLine: "ssh gpu poll.sh", WaitMsBeforeAsync: 2000, toolSummary: "Poll the training run" } } });
      opts.onUpdate({ sessionId: sid, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "I'll check in in 1 hour." } } });
      endTurn = () => r({ stopReason: "end_turn" });
      cancelTurn = () => {
        opts.onUpdate({ sessionId: sid, update: { sessionUpdate: "tool_call_update", toolCallId: "c1", status: "failed" } });
        r({ stopReason: "cancelled" }); // seen live: cancel kills the command and the prompt returns
      };
    });
  };
  stub.acp.cancel = async () => cancelTurn();
  let clock = 1000;
  const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/s.state.json", "--session-auto", "conv-qb"]);
  const files = {};
  const agent = new AgyAgent(o, {
    cwd: "/tmp/repo", env: {},
    readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; }, rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
    createACPClient: stub.factory, now: () => clock, quietMs: 40,
  });
  agent.handoverOff = true; // exercise the queuedBehind fallback when handover is disabled
  agent.prompt("train it", "inbox-1");
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(agent.snapshot().info.queuedBehind, undefined, "nothing queued, nothing said");
  agent.prompt("Status?", "inbox-2");
  assert.equal(agent.snapshot().info.queuedBehind, undefined, "the agent spoke just now: not yet");
  clock += 40;
  await new Promise((r) => setTimeout(r, 80));
  const qb = agent.snapshot().info.queuedBehind;
  assert.deepEqual(qb, { description: "Poll the training run", since: 1000 }, "after the quiet, the timer said it");
  if (shutDown) {
    let ended = false;
    const late = [];
    agent.clients.add({ write: (l) => { if (ended) late.push(l); }, end: () => { ended = true; } });
    await agent.shutdown();
    endTurn(); // the prompt returns after the clients ended
    await new Promise((r) => setTimeout(r, 20));
    assert.deepEqual(late, [], "nothing is written to an ended client");
    return;
  }
  await agent.interrupt();
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(agent.snapshot().info.queuedBehind, null, "the turn ended: nothing waits");
  assert.equal(turns, 2, "the queued prompt ran after Stop");
  assert.equal(agent.snapshot().busy, false);
  assert.ok(agent.delivered(["inbox-2"]).length === 1);
  await agent.shutdown();
}

test("a prompt queued behind a quiet turn that only runs a command says so; Stop frees the queue", () => queuedBehindRun(false));
test("a session shut down while a message waits on a command says nothing after", () => queuedBehindRun(true));

test("AgyAgent sets eagerMcpServers for claude-peers, uses real ACP auto mode for personal sessions, and auto-approves builders", async () => {
  const mk = (extraArgs, availModes) => {
    const stub = makeStubACP();
    stub.acp.newSession = async (params) => {
      stub.acp.calls.push(["newSession", params]);
      return {
        sessionId: "acp-1",
        modes: { currentModeId: "default", availableModes: availModes.map((id) => ({ id })) },
        configOptions: [
          { id: "model", currentValue: "gemini-4-neon", options: [{ value: "gemini-4-neon", name: "Gemini 4 Neon" }] },
          { id: "thought_level", currentValue: "medium", options: [{ value: "low" }, { value: "medium" }, { value: "high" }] },
        ],
      };
    };
    const files = {};
    const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/s.state.json", "--session-auto", "conv-auto", "--peers-command", "/bin/ccmux-peers", ...extraArgs]);
    const agent = new AgyAgent(o, {
      cwd: "/tmp/repo",
      env: { CCMUX_PANE_ID: "p1" },
      readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
      writeFile: (p, t) => { files[p] = t; },
      rename: (a, b) => { files[b] = files[a]; delete files[a]; },
      exit: () => {},
      fetch: async () => ({ ok: true, json: async () => ({}) }),
      execFile: async () => JSON.stringify({ command: { data: { groups: [{ name: "Gemini Models", buckets: [{ window: "5h", remaining_fraction: 0.1, reset_time: "2026-12-16T22:00:00Z" }] }] } } }),
      out: () => {},
      err: () => {},
      createACPClient: stub.factory,
    });
    return { stub, agent };
  };

  // Personal session: eager claude-peers, real ACP "auto" mode, escalated permission raises a card, default effort restores "medium", usage limit populates.
  const personal = mk(["--permission-mode", "auto"], ["default", "accept-edits", "auto", "plan"]);
  await personal.agent.preload();
  const newCall = personal.stub.acp.calls.find((c) => c[0] === "newSession")[1];
  assert.deepEqual(newCall._meta.antigravity.eagerMcpServers, ["claude-peers"]);
  assert.ok(personal.stub.acp.calls.some((c) => c[0] === "setMode" && c[2] === "auto"));
  await personal.agent.setEffort("");
  assert.ok(personal.stub.acp.calls.some((c) => c[0] === "setConfigOption" && c[2] === "thought_level" && c[3] === "medium"));
  const cardPromise = personal.stub.triggerRequest("session/request_permission", {
    toolCall: { toolCallId: "t-esc", kind: "execute", title: "git push --force", rawInput: { CommandLine: "git push --force" } },
    options: [{ optionId: "allow1", kind: "allow_once" }, { optionId: "deny1", kind: "reject_once" }],
  });
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(personal.agent.pendingPermissions().length, 1, "personal session in auto mode must show escalated permission card");
  personal.agent.replyPermission(personal.agent.pendingPermissions()[0].id, "once");
  await cardPromise;
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(personal.agent.snapshot().info.limit.status, "allowed_warning");
  await personal.agent.shutdown();

  // Unattended builder (--auto-approve 1): approves without raising a card.
  const builder = mk(["--permission-mode", "auto", "--auto-approve", "1"], ["default", "accept-edits", "plan"]);
  await builder.agent.preload();
  const autoRes = await builder.stub.triggerRequest("session/request_permission", {
    toolCall: { toolCallId: "t-b", kind: "execute", title: "go test ./...", rawInput: { CommandLine: "go test ./..." } },
    options: [{ optionId: "allow1", kind: "allow_once" }, { optionId: "deny1", kind: "reject_once" }],
  });
  assert.deepEqual(autoRes, { outcome: { outcome: "selected", optionId: "allow1" } });
  assert.equal(builder.agent.pendingPermissions().length, 0);

  // A person who switches the builder to another mode is asked from then on.
  const ask = async (agent, stub) => {
    const answer = stub.triggerRequest("session/request_permission", {
      toolCall: { toolCallId: "t-x", kind: "execute", title: "git push --force", rawInput: { CommandLine: "git push --force" } },
      options: [{ optionId: "allow1", kind: "allow_once" }, { optionId: "deny1", kind: "reject_once" }],
    });
    await new Promise((r) => setTimeout(r, 10));
    const cards = agent.pendingPermissions();
    for (const c of cards) agent.replyPermission(c.id, "once");
    await answer;
    return cards.length;
  };
  for (const mode of ["default", "plan", "acceptEdits"]) {
    await builder.agent.setMode(mode);
    assert.equal(await ask(builder.agent, builder.stub), 1, `a builder in ${mode} must ask`);
  }
  await builder.agent.setMode("auto");
  assert.equal(await ask(builder.agent, builder.stub), 0, "back in auto it goes on by itself");
  await builder.agent.shutdown();

  // A fenced session that is no builder: agy runs in "default" and asks about
  // everything, so auto is the runner's to answer.
  const fenced = mk(["--permission-mode", "auto", "--keep-out-files", "/elsewhere"], ["default", "accept-edits", "auto", "plan"]);
  await fenced.agent.preload();
  assert.equal(await ask(fenced.agent, fenced.stub), 0, "a fenced session in auto must not ask");
  await fenced.agent.setMode("default");
  assert.equal(await ask(fenced.agent, fenced.stub), 1);
  await fenced.agent.shutdown();
});

test("always-proceed without the hook (no bridgeFS): Auto is shown, and the asking modes are refused", async () => {
  const mkWithHome = (extraArgs, settingsContent) => {
    const files = {};
    if (settingsContent !== null) files["/fake-home/.gemini/antigravity-cli/settings.json"] = settingsContent;
    const stub = makeStubACP();
    const o = parseAgyArgs([
      "--socket", "/tmp/s.sock", "--state", "/tmp/s.state.json", "--session-auto", "conv-auto",
      "--agy", "/usr/bin/agy", ...extraArgs,
    ]);
    const agent = new AgyAgent(o, {
      cwd: "/tmp/repo",
      env: { HOME: "/fake-home" },
      readFile: (p) => { if (files[p] !== undefined) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
      writeFile: (p, t) => { files[p] = t; },
      rename: (a, b) => { files[b] = files[a]; delete files[a]; },
      exit: () => {},
      fetch: async () => ({ ok: true, json: async () => ({}) }),
      out: () => {},
      err: () => {},
      createACPClient: stub.factory,
    });
    return { stub, agent };
  };

  // Plain session with always-proceed reports Auto and keeps it across ACP "default" updates.
  const plain = mkWithHome([], JSON.stringify({ toolPermission: "always-proceed" }));
  await plain.agent.preload();
  assert.equal(plain.agent.snapshot().info.permissionMode, "auto");
  plain.stub.triggerUpdate({ sessionUpdate: "current_mode_update", currentModeId: "default" });
  assert.equal(plain.agent.snapshot().info.permissionMode, "auto");
  await plain.agent.setMode("plan");
  assert.equal(plain.agent.snapshot().info.permissionMode, "plan");
  assert.ok(plain.stub.acp.calls.some((c) => c[0] === "setMode" && c[2] === "plan"));
  await plain.agent.setMode("auto");
  assert.equal(plain.agent.snapshot().info.permissionMode, "auto");
  assert.equal(plain.stub.acp.calls.filter((c) => c[0] === "setMode").pop()[2], "default");
  // Nothing would make agy ask in these, so they are refused, not shown.
  const sent = plain.stub.acp.calls.length;
  for (const mode of ["default", "acceptEdits"]) {
    await assert.rejects(plain.agent.setMode(mode), /would not ask/);
    assert.equal(plain.agent.snapshot().info.permissionMode, "auto");
  }
  assert.equal(plain.stub.acp.calls.length, sent, "a refused mode is not sent to agy");
  await plain.agent.setMode("plan");
  plain.stub.triggerUpdate({ sessionUpdate: "current_mode_update", currentModeId: "default" });
  assert.equal(plain.agent.snapshot().info.permissionMode, "auto", "agy left plan by itself: nothing asks");
  await plain.agent.shutdown();

  // A session saved as "Ask first", and an agent that is fenced, say Auto too.
  for (const args of [["--permission-mode", "default"], ["--permission-mode", "acceptEdits", "--keep-out-files", "/other-repo"]]) {
    const saved = mkWithHome(args, "\uFEFF" + JSON.stringify({ toolPermission: "always-proceed" }));
    await saved.agent.preload();
    assert.equal(saved.agent.snapshot().info.permissionMode, "auto", args.join(" "));
    await saved.agent.shutdown();
  }

  // Fenced session with always-proceed keeps ACP in default, reports Auto, and auto-approves allowed calls.
  const fenced = mkWithHome(["--keep-out-files", "/other-repo"], JSON.stringify({ toolPermission: "always-proceed" }));
  await fenced.agent.preload();
  assert.equal(fenced.agent.snapshot().info.permissionMode, "auto");
  assert.ok(fenced.stub.acp.calls.some((c) => c[0] === "setMode" && c[2] === "default"));
  fenced.stub.triggerUpdate({ sessionUpdate: "current_mode_update", currentModeId: "default" });
  assert.equal(fenced.agent.snapshot().info.permissionMode, "auto");
  const okRes = await fenced.stub.triggerRequest("session/request_permission", {
    toolCall: { toolCallId: "t-ok", kind: "execute", title: "go test ./...", rawInput: { CommandLine: "go test ./..." } },
    options: [{ optionId: "allow1", kind: "allow_once" }, { optionId: "deny1", kind: "reject_once" }],
  });
  assert.deepEqual(okRes, { outcome: { outcome: "selected", optionId: "allow1" } });
  await fenced.agent.shutdown();

  // Without always-proceed, default stays default ("Ask first").
  const askFirst = mkWithHome([], JSON.stringify({ toolPermission: "ask" }));
  await askFirst.agent.preload();
  assert.equal(askFirst.agent.snapshot().info.permissionMode, "default");
  await askFirst.agent.shutdown();

  // A switch holds when agy reports its own "default" underneath it.
  const held = mkWithHome(["--keep-out-files", "/other-repo"], null);
  await held.agent.preload();
  for (const mode of ["acceptEdits", "default", "auto"]) {
    await held.agent.setMode(mode);
    held.stub.triggerUpdate({ sessionUpdate: "current_mode_update", currentModeId: "default" });
    assert.equal(held.agent.snapshot().info.permissionMode, mode);
  }
  await held.agent.shutdown();
});

// An agy under always-proceed, as seen live on 1.5.32: it runs the session's
// PreToolUse hook for every call, and asks only when that says "force_ask".
// call returns what became of one tool call: ran, refused, or asked and what
// the person said. The request carries the kind; the hook does not.
function alwaysProceed(extraArgs, { settings = JSON.stringify({ toolPermission: "always-proceed" }) } = {}) {
  const dir = mkdtempSync(join(tmpdir(), "agy-always-"));
  const home = join(dir, "home");
  const wt = join(dir, "wt");
  mkdirSync(join(home, ".gemini", "antigravity-cli"), { recursive: true });
  mkdirSync(wt);
  const settingsPath = join(home, ".gemini", "antigravity-cli", "settings.json");
  if (settings !== null) writeFileSync(settingsPath, settings);
  const stub = makeStubACP();
  const logs = [];
  const agent = new AgyAgent(parseAgyArgs([
    "--socket", join(dir, "s.sock"), "--state", join(dir, "a.state.json"), "--session-auto", "conv-a",
    "--agy", "/usr/bin/agy", "--peers-command", "/bin/peers", ...extraArgs.map((a) => a.replace("$DIR", dir)),
  ]), {
    cwd: wt, env: { HOME: home }, readFile: readFileSync,
    writeFile: (p, t) => writeFileSync(p, t), rename: renameSync, exit: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    bridgeFS: realBridgeFS, out: (s) => logs.push(s), err: () => {}, createACPClient: stub.factory,
  });
  let hooks = 0;
  const call = async (name, input, kind, reply = "once") => {
    hooks++;
    const said = await runHookScript(join(agent.loadoutDir, ".agents", "ccmux-fence-hook.mjs"), { name, args: input });
    if (said.decision === "deny") return "refused";
    if (said.decision === "allow") return "ran";
    assert.equal(said.decision, "force_ask");
    const answer = stub.triggerRequest("session/request_permission", {
      toolCall: { toolCallId: "c" + hooks, name, kind, title: name, rawInput: input },
      options: [{ optionId: "allow", kind: "allow_once" }, { optionId: "deny", kind: "reject_once" }],
    });
    await new Promise((r) => setTimeout(r, 5));
    const cards = agent.pendingPermissions();
    assert.equal(cards.length, 1, `one card for one ${name}`);
    agent.replyPermission(cards[0].id, reply);
    return "asked:" + (await answer).outcome.optionId;
  };
  const touch = (reply) => call("run_command", { CommandLine: "touch x" }, "execute", reply);
  const write = (path = join(wt, "a.txt")) => call("write_file", { Path: path, Content: "x" }, "edit");
  const mode = () => agent.snapshot().info.permissionMode;
  const end = async () => { await agent.shutdown(); rmSync(dir, { recursive: true, force: true }); };
  return { agent, stub, logs, dir, settingsPath, call, touch, write, mode, end };
}

test("under always-proceed a switch to an asking mode really asks, from the next call on", async () => {
  const s = alwaysProceed([]);
  try {
    await s.agent.preload();
    assert.equal(s.mode(), "auto");
    assert.equal(await s.touch(), "ran");
    assert.equal(await s.write(), "ran");
    assert.equal(await s.call("write_file", {}, "edit"), "ran", "an unfenced Auto session is refused nothing");
    assert.equal(await s.write(join(s.agent.loadoutDir, "x")), "ran");

    await s.agent.setMode("default");
    assert.equal(s.mode(), "default");
    assert.equal(await s.touch("once"), "asked:allow");
    assert.equal(await s.touch("reject"), "asked:deny");
    assert.equal(await s.write(), "asked:allow");
    assert.equal(await s.call("run_command", { CommandLine: "ls -la" }, "execute"), "ran");
    assert.equal(await s.call("mcp_claude-peers_send_message", { text: "hi" }, "other"), "ran");
    assert.equal(await s.call("call_mcp_tool", { ServerName: "other", ToolName: "t", Arguments: {} }, "execute"), "asked:allow");

    await s.agent.setMode("acceptEdits");
    assert.equal(s.mode(), "acceptEdits");
    assert.equal(await s.write(), "ran");
    assert.equal(await s.touch(), "asked:allow");

    for (const mode of ["auto", "plan"]) {
      await s.agent.setMode(mode);
      assert.equal(await s.touch(), "ran", mode);
    }
  } finally {
    await s.end();
  }
});

test("under always-proceed the pill, the questions and the runner's own yes agree when agy reports a mode", async () => {
  const says = (s, id) => s.stub.triggerUpdate({ sessionUpdate: "current_mode_update", currentModeId: id });
  for (const args of [[], ["--permission-mode", "auto", "--auto-approve", "1", "--keep-out-files", "$DIR/repo"]]) {
    const s = alwaysProceed(args);
    try {
      await s.agent.preload();
      for (const mode of ["default", "acceptEdits", "auto"]) {
        await s.agent.setMode(mode);
        says(s, "default");
        assert.equal(s.mode(), mode, "agy's own name for what is underneath changes nothing");
      }
      // agy plans by itself, and stops: the person's choice was never changed.
      says(s, "plan");
      assert.equal(s.mode(), "plan");
      says(s, "default");
      assert.equal(s.mode(), "auto");
      assert.equal(await s.touch(), "ran");
      // A plan the person chose ends in a mode that asks, and says so.
      for (const [left, shown, write] of [["default", "default", "asked:allow"], ["accept-edits", "acceptEdits", "ran"]]) {
        await s.agent.setMode("plan");
        says(s, left);
        assert.equal(s.mode(), shown);
        assert.equal(s.agent.autoApprove, false);
        assert.equal(await s.touch(), "asked:allow");
        assert.equal(await s.write(), write);
      }
    } finally {
      await s.end();
    }
  }
});

test("under always-proceed the fence's no is never a question", async () => {
  const s = alwaysProceed(["--permission-mode", "auto", "--auto-approve", "1", "--keep-out-files", "$DIR/repo"]);
  try {
    await s.agent.preload();
    const inRepo = join(s.dir, "repo", "a.txt");
    assert.equal(await s.touch(), "ran", "a builder in Auto goes on by itself");
    for (const mode of ["auto", "default", "acceptEdits"]) {
      await s.agent.setMode(mode);
      assert.equal(await s.write(inRepo), "refused", mode);
      assert.equal(await s.write(join(s.agent.loadoutDir, ".agents", "hooks.json")), "refused", mode);
    }
    assert.equal(await s.touch(), "asked:allow");
    assert.equal(await s.write(), "ran");
  } finally {
    await s.end();
  }
});

test("a read-only session in Ask first asks about an MCP tool, and does not move for it", async () => {
  const s = alwaysProceed(["--read-only", "1", "--permission-mode", "default"]);
  try {
    await s.agent.preload();
    assert.equal(await s.call("call_mcp_tool", { ServerName: "other", ToolName: "t", Arguments: {} }, "execute"), "asked:allow");
    assert.equal(await s.touch(), "refused");
  } finally {
    await s.end();
  }
});

test("a session saved in an asking mode asks from its start, fenced or not", async () => {
  for (const mode of ["default", "acceptEdits"]) {
    for (const fence of [[], ["--keep-out-files", "$DIR/repo"]]) {
      const s = alwaysProceed(["--permission-mode", mode, ...fence]);
      try {
        await s.agent.preload();
        assert.equal(s.mode(), mode);
        assert.equal(await s.touch(), "asked:allow", `${mode} ${fence}`);
      } finally {
        await s.end();
      }
    }
  }
});

test("a saved Plan that agy does not take becomes Ask first, not an unasked Plan", async () => {
  const s = alwaysProceed(["--permission-mode", "plan"]);
  try {
    s.stub.acp.setMode = async () => { throw new Error("no such mode"); };
    await s.agent.preload();
    assert.equal(s.mode(), "default");
    assert.equal(await s.touch(), "asked:allow");
  } finally {
    await s.end();
  }
});

test("a settings.json that does not parse still starts the session and is said once by name; a missing one is not", async () => {
  const bad = alwaysProceed([], { settings: "{ not json" });
  const none = alwaysProceed([], { settings: null });
  try {
    await bad.agent.preload();
    await none.agent.preload();
    const named = (s) => s.logs.filter((l) => l.includes(s.settingsPath));
    assert.equal(named(bad).length, 1);
    assert.equal(named(bad)[0].trim().split("\n").length, 1);
    assert.equal(named(none).length, 0);
    for (const s of [bad, none]) {
      assert.equal(s.mode(), "default");
      assert.equal(s.agent.loadoutDir, "", "agy asks by itself, so there is no hook");
    }
  } finally {
    await bad.end();
    await none.end();
  }
});

test("AgyAgent delivers a follow-up mid-turn after a tool completes without cancelling work, and waits while !spoke", async () => {
  const stub = makeStubACP();
  let opts = null;
  const baseFactory = stub.factory;
  stub.factory = (o) => { opts = o; return baseFactory(o); };
  const sent = [];
  let openResolve = null;
  stub.acp.prompt = (sid, blocks) => {
    if (openResolve) openResolve({ stopReason: "end_turn" });
    sent.push(blocks);
    return new Promise((resolve) => {
      openResolve = resolve;
      if (sent.length === 2) {
        opts.onUpdate({ sessionId: sid, update: { sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Folded it in." } } });
        openResolve = null;
        resolve({ stopReason: "end_turn", usage: { inputTokens: 12 } });
      }
    });
  };
  const files = {};
  const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/s.state.json", "--session-auto", "conv-mid"]);
  const agent = new AgyAgent(o, {
    cwd: "/tmp/repo", env: {},
    readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; }, rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
    createACPClient: stub.factory, handoverMs: 25, handoverReplyMs: 50,
  });
  agent.prompt("read files", "mid-1");
  await new Promise((r) => setTimeout(r, 15));
  agent.prompt("also include PINEAPPLE", "mid-2");
  await new Promise((r) => setTimeout(r, 60));
  assert.equal(sent.length, 1, "does not butt in before the agent has started speaking or calling tools");

  opts.onUpdate({ sessionId: "acp-1", update: { sessionUpdate: "tool_call", toolCallId: "t1", name: "read_file", status: "in_progress" } });
  opts.onUpdate({ sessionId: "acp-1", update: { sessionUpdate: "tool_call_update", toolCallId: "t1", status: "completed" } });
  await new Promise((r) => setTimeout(r, 70));
  assert.equal(sent.length, 2, "hands over right after the tool step once debounce passes");
  assert.match(sent[1][0].text, /^\[ccmux: new message from the user while you were working\./);
  assert.equal(sent[1][1].text, "also include PINEAPPLE");
  assert.equal(agent.snapshot().busy, false);
  await agent.shutdown();
});

test("AgyAgent opens its session with a server for each saved login it holds, at the daemon's door on its pane token", async () => {
  const files = {};
  const asked = [];
  const stub = makeStubACP();
  const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/s.state.json", "--session-auto", "conv-logins", "--agy", "/usr/bin/agy"]);
  const agent = new AgyAgent(o, {
    cwd: "/tmp/repo",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; },
    rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {},
    fetch: async (url, req) => {
      if (url.endsWith("/v1/panes/p1/logins")) {
        asked.push([req.headers.authorization, req.body]);
        return { ok: true, status: 200, json: async () => ({ logins: [{ name: "tree", id: "tree-1a2b" }, { name: "../x", id: "evil" }] }) };
      }
      return { ok: true, json: async () => ({}) };
    },
    out: () => {},
    err: () => {},
    createACPClient: stub.factory,
  });
  await agent.preload();
  assert.deepEqual(asked, [["Bearer tok", '{"action":"mine"}']]);
  const servers = stub.acp.calls.find((c) => c[0] === "newSession")[1].mcpServers;
  assert.deepEqual(servers.filter((s) => s.name.startsWith("login-")), [{
    name: "login-tree", type: "http", url: "http://127.0.0.1:7900/v1/panes/p1/logins/tree-1a2b/mcp",
    headers: [{ name: "Authorization", value: "Bearer tok" }],
  }]);
  await agent.shutdown();
});

test("parseAgyArgs parses --runtime and --opencode and rejects unknown runtimes", () => {
  const def = parseAgyArgs(["--socket", "/tmp/a.sock"]);
  assert.equal(def.runtime, "antigravity");
  assert.equal(def.opencode, "opencode");
  const oc = parseAgyArgs(["--runtime", "opencode", "--opencode", "/usr/local/bin/opencode"]);
  assert.equal(oc.runtime, "opencode");
  assert.equal(oc.opencode, "/usr/local/bin/opencode");
  assert.throws(() => parseAgyArgs(["--runtime", "bogus"]), /unknown runtime/);
});

test("AgyAgent with opencode runtime builds OPENCODE_CONFIG_CONTENT, preserves verbatim slugs, switches effort/modes, and refuses rewind", async () => {
  const tmp = mkdtempSync(join(tmpdir(), "ccmux-oc-test-"));
  const statePath = join(tmp, "s.state.json");
  const briefPath = join(tmp, "brief.md");
  const loadoutPath = join(tmp, "loadout.json");
  const pluginDir = join(tmp, "plugin-a");
  mkdirSync(join(pluginDir, "skills", "lint"), { recursive: true });
  writeFileSync(join(pluginDir, "skills", "lint", "SKILL.md"), "---\nname: lint\n---\nRun lint\n");
  writeFileSync(briefPath, "You are the OpenCode coworker.");
  writeFileSync(loadoutPath, JSON.stringify({
    pluginDirs: [pluginDir], enabledPlugins: {}, skills: [], deniedServers: [], connectors: false, mcp: {},
  }));

  const bridgeFS = {
    readFile: (p, enc) => readFileSync(p, enc),
    readBytes: (p) => readFileSync(p),
    writeFile: (p, bytes) => writeFileSync(p, bytes),
    mkdir: (d) => mkdirSync(d, { recursive: true, mode: 0o700 }),
    exists: existsSync,
    readdir: (d) => readdirSync(d, { withFileTypes: true }),
    stat: statSync,
    rm: (p) => rmSync(p, { recursive: true, force: true }),
  };

  let spawnedOpts = null;
  const calls = [];
  let execCalls = 0;
  const acp = {
    async initialize() {
      calls.push(["initialize"]);
      return { protocolVersion: 1, agentInfo: { name: "opencode", version: "2.2.5" } };
    },
    async newSession(params) {
      calls.push(["newSession", params]);
      return {
        sessionId: "oc-sess-1",
        configOptions: [
          {
            id: "model", category: "model", currentValue: "opencode/deepseek-v4.1-flash-free",
            options: [
              { value: "opencode/deepseek-v4.1-flash-free", name: "opencode/deepseek-v4.1-flash-free" },
              { value: "openai/gpt-5.6-max", name: "openai/gpt-5.6-max" },
            ],
          },
          { id: "effort", category: "thought_level", currentValue: "default", options: [{ value: "low" }, { value: "high" }, { value: "max" }, { value: "default" }] },
          { id: "mode", category: "mode", currentValue: "build", options: [{ value: "build" }, { value: "plan" }] },
        ],
      };
    },
    async setConfigOption(sid, cid, val) { calls.push(["setConfigOption", sid, cid, val]); return {}; },
    async setMode(sid, mode) { calls.push(["setMode", sid, mode]); return {}; },
    async closeSession(sid) { calls.push(["closeSession", sid]); },
    close() { calls.push(["close"]); },
  };

  const o = parseAgyArgs([
    "--runtime", "opencode", "--opencode", "/opt/bin/opencode",
    "--socket", join(tmp, "s.sock"), "--state", statePath, "--session-auto", "conv-oc",
    "--system-prompt-file", briefPath, "--loadout", loadoutPath,
    "--model", "openai/gpt-5.6-max", "--effort", "high",
  ]);
  const agent = new AgyAgent(o, {
    cwd: tmp,
    env: {
      CCMUX_DAEMON_URL: "http://127.0.0.1:7900",
      CCMUX_PANE_ID: "p-oc",
      CCMUX_PANE_TOKEN: "tok",
      OPENCODE_CONFIG_CONTENT: JSON.stringify({ theme: "dark", instructions: ["/existing.md"] }),
    },
    readFile: (p, enc) => readFileSync(p, enc),
    writeFile: (p, t) => writeFileSync(p, t),
    rename: renameSync,
    exit: () => {},
    execFile: async () => { execCalls++; return ""; },
    fetch: async (url) => {
      if (url.includes("/bus-context")) return { ok: true, text: async () => "WINDOW BUS CONTEXT" };
      return { ok: true, json: async () => ({}) };
    },
    bridgeFS,
    out: () => {},
    err: () => {},
    createACPClient: (opts) => { spawnedOpts = opts; return acp; },
  });

  try {
    await agent.preload();
    assert.equal(spawnedOpts.bin, "/opt/bin/opencode");
    assert.deepEqual(spawnedOpts.args, ["acp"]);
    assert.equal(execCalls, 0, "opencode must never call agy usage");

    // Verify OPENCODE_CONFIG_CONTENT merged existing keys, instructions (with bus context + brief), and skills.
    const cfg = JSON.parse(spawnedOpts.env.OPENCODE_CONFIG_CONTENT);
    assert.equal(cfg.theme, "dark");
    assert.equal(cfg.snapshot, false);
    assert.deepEqual(cfg.permission, { read: "allow", edit: "ask", bash: { "*": "ask" } });
    assert.equal(cfg.instructions[0], "/existing.md");
    assert.equal(cfg.instructions.length, 2);
    const instrBody = readFileSync(cfg.instructions[1], "utf8");
    assert.match(instrBody, /You are the OpenCode coworker\./);
    assert.match(instrBody, /WINDOW BUS CONTEXT/);
    assert.equal(cfg.skills.paths.length, 1);
    assert.ok(existsSync(join(cfg.skills.paths[0], "lint", "SKILL.md")));

    // Verify session/new has no _meta.antigravity or unrequested additionalDirectories.
    const newParams = calls.find((c) => c[0] === "newSession")[1];
    assert.equal(newParams._meta, undefined);
    assert.equal(newParams.additionalDirectories, undefined);

    // Verify verbatim provider/model-max slug and dynamic "effort" configId.
    assert.equal(agent.hello().runtime, "opencode");
    assert.equal(agent.info.opencodeVersion, "2.2.5");
    assert.equal(agent.info.permissionMode, "auto");
    assert.ok(calls.some((c) => c[0] === "setConfigOption" && c[2] === "model" && c[3] === "openai/gpt-5.6-max"));
    assert.ok(calls.some((c) => c[0] === "setConfigOption" && c[2] === "effort" && c[3] === "high"));

    // Runtime effort switch uses "effort" configId.
    await agent.setEffort("max");
    assert.ok(calls.some((c) => c[0] === "setConfigOption" && c[2] === "effort" && c[3] === "max"));

    // Live permission handling in auto, acceptEdits, default, and plan modes.
    const permOpts = [
      { optionId: "allow1", kind: "allow_once" },
      { optionId: "always1", kind: "allow_always" },
      { optionId: "deny1", kind: "reject_once" },
    ];
    // 1. Auto mode auto-allows bash execute.
    const autoRes = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t1", kind: "execute", title: "echo hi", rawInput: { command: "echo hi" } },
      options: permOpts,
    });
    assert.deepEqual(autoRes, { outcome: { outcome: "selected", optionId: "allow1" } });

    // 2. Switch to acceptEdits: uses setConfigOption("mode", "build"); auto-allows edit, asks on bash.
    await agent.setMode("acceptEdits");
    assert.ok(calls.some((c) => c[0] === "setConfigOption" && c[2] === "mode" && c[3] === "build"));
    assert.equal(calls.some((c) => c[0] === "setMode"), false);
    const editAuto = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t2", kind: "edit", title: "Edit a.go", rawInput: { path: "a.go" } },
      options: permOpts,
    });
    assert.deepEqual(editAuto, { outcome: { outcome: "selected", optionId: "allow1" } });

    const bashAsk = spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t3", kind: "execute", title: "npm test", rawInput: { command: "npm test" } },
      options: permOpts,
    });
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(agent.pendingPermissions().length, 1);
    agent.replyPermission(agent.pendingPermissions()[0].id, "once");
    assert.deepEqual(await bashAsk, { outcome: { outcome: "selected", optionId: "allow1" } });

    // 3. Switch to default (Ask-first): asks on edit too.
    await agent.setMode("default");
    const editAsk = spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t4", kind: "edit", title: "Edit b.go", rawInput: { path: "b.go" } },
      options: permOpts,
    });
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(agent.pendingPermissions().length, 1);
    assert.deepEqual(agent.pendingPermissions()[0].always, ["*"], "unfenced OpenCode card preserves always option");
    agent.replyPermission(agent.pendingPermissions()[0].id, "reject");
    assert.deepEqual(await editAsk, { outcome: { outcome: "selected", optionId: "deny1" } });

    // 4. Switch to plan: calls setConfigOption("mode", "plan"), and reportedMode maps build/plan properly.
    await agent.setMode("plan");
    assert.ok(calls.some((c) => c[0] === "setConfigOption" && c[2] === "mode" && c[3] === "plan"));
    assert.equal(agent.reportedMode("plan"), "plan");
    assert.equal(agent.reportedMode("build"), "auto");

    // 5. Rewind is refused cleanly.
    await assert.rejects(agent.rewind("msg-1", false), /rewind is not supported on OpenCode sessions yet/);

    // 6. Read-only mode denies writes even in auto mode, including OpenCode's filePath key and missing-path fail-closed.
    agent.o.readOnly = true;
    await agent.setMode("auto");
    const roDeny = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t5", kind: "edit", title: "Edit c.go", rawInput: { path: join(tmp, "c.go") } },
      options: permOpts,
    });
    assert.deepEqual(roDeny, { outcome: { outcome: "selected", optionId: "deny1" } });

    const roFilePathDeny = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t6", name: "edit", kind: "edit", title: "Edit d.go", rawInput: { filePath: join(tmp, "d.go") } },
      options: permOpts,
    });
    assert.deepEqual(roFilePathDeny, { outcome: { outcome: "selected", optionId: "deny1" } });

    const roMissingPathDeny = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t7", name: "write", kind: "edit", title: "Write unknown", rawInput: {} },
      options: permOpts,
    });
    assert.deepEqual(roMissingPathDeny, { outcome: { outcome: "selected", optionId: "deny1" } });

    // 7. keepOut fence also blocks OpenCode writes and bash workdir targeting the kept-out folder.
    agent.o.readOnly = false;
    agent.o.keepOut = tmp;
    const keepOutDeny = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t8", name: "edit", title: "Edit main repo", rawInput: { filePath: join(tmp, "e.go") } },
      options: permOpts,
    });
    assert.deepEqual(keepOutDeny, { outcome: { outcome: "selected", optionId: "deny1" } });

    const workdirDeny = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t9", name: "bash", title: "Run in main repo", rawInput: { command: "rm -f a.go", workdir: tmp } },
      options: permOpts,
    });
    assert.deepEqual(workdirDeny, { outcome: { outcome: "selected", optionId: "deny1" } });

    // 7b. Fenced OpenCode permission card suppresses "always" so user cannot disable the fence.
    await agent.setMode("default");
    const fencedAsk = spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t10", name: "edit", kind: "edit", title: "Edit worktree", rawInput: { filePath: "/wt/other/f.go" } },
      options: permOpts,
    });
    await new Promise((r) => setTimeout(r, 10));
    const card = agent.pendingPermissions()[0];
    assert.deepEqual(card.always, [], "fenced OpenCode card omits always option");
    agent.replyPermission(card.id, "always");
    assert.deepEqual(await fencedAsk, { outcome: { outcome: "selected", optionId: "allow1" } }, "always reply downgrades to allow_once");
    // 7c. Even if ACP payload only offers allow_always + reject_once, fenced OpenCode in auto mode never selects allow_always.
    await agent.setMode("auto");
    const alwaysOnlyRes = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "t11", name: "edit", kind: "edit", title: "Edit worktree", rawInput: { filePath: "/wt/other/g.go" } },
      options: [{ optionId: "always1", kind: "allow_always" }, { optionId: "deny1", kind: "reject_once" }],
    });
    assert.deepEqual(alwaysOnlyRes, { outcome: { outcome: "selected", optionId: "deny1" } }, "allowOnce fallback never binds to allow_always");
    agent.o.keepOut = "";

    // 8. setEffort handles "", "default", and rejects unsupported effort levels on OpenCode.
    await agent.setEffort("");
    assert.equal(agent.info.effort, "");
    assert.deepEqual(calls[calls.length - 1], ["setConfigOption", "oc-sess-1", "effort", "default"]);
    await agent.setEffort("default");
    assert.equal(agent.info.effort, "default");
    await assert.rejects(agent.setEffort("medium"), /does not support effort "medium"/);

    // 9. setModel switches OpenCode models live, preserving verbatim provider/model-max slugs and pinned effort.
    await agent.setModel("anthropic/claude-sonnet-4-max");
    assert.deepEqual(calls[calls.length - 2], ["setConfigOption", "oc-sess-1", "model", "anthropic/claude-sonnet-4-max"]);
    assert.deepEqual(calls[calls.length - 1], ["setConfigOption", "oc-sess-1", "effort", "default"]);
    assert.equal(agent.o.model, "anthropic/claude-sonnet-4-max");
    assert.equal(agent.info.model, "anthropic/claude-sonnet-4-max");

    await agent.shutdown();
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
});

// hotswapAgent is a ready Antigravity agent whose agy reports "medium" as the
// effort after every model change. Set fail.effort to an error and the effort
// call throws it.
async function hotswapAgent() {
  const files = {};
  const logs = [];
  const fail = { effort: null };
  const stub = makeStubACP();
  stub.acp.setConfigOption = async (sid, cid, val) => {
    stub.acp.calls.push(["setConfigOption", sid, cid, val]);
    if (cid === "model" && val === "unknown-model") throw Object.assign(new Error("Unknown model ID: unknown-model"), { code: -32602 });
    if (cid === "model" && val === "crash-model") throw new Error("ACP request timed out");
    if (cid === "thought_level" && fail.effort) throw fail.effort;
    if (cid !== "model") return {};
    return {
      configOptions: [
        { id: "model", currentValue: val, options: [{ value: "gemini-4-neon", name: "Neon" }, { value: "gemini-4-carbon", name: "Carbon" }] },
        { id: "thought_level", currentValue: "medium", options: [{ value: "low" }, { value: "medium" }, { value: "high" }] },
      ],
    };
  };
  const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/m.state.json", "--session-auto", "conv-m", "--agy", "/usr/bin/agy"]);
  const agent = new AgyAgent(o, {
    cwd: "/wt",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; },
    rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    out: (s) => logs.push(s),
    err: () => {},
    createACPClient: stub.factory,
  });
  await agent.preload();
  return { agent, stub, logs, fail };
}

test("AgyAgent.setModel hotswaps Antigravity model, preserves pinned effort, and separates refusals from crashes", async () => {
  const { agent, logs, fail } = await hotswapAgent();
  await agent.setModel("gemini-4-carbon-high");
  assert.equal(agent.info.model, "gemini-4-carbon");
  assert.equal(agent.info.effort, "high");
  assert.deepEqual(agent.info.models.find((m) => m.value === "gemini-4-carbon").efforts, ["low", "medium", "high"]);

  // Pinned effort via setEffort survives subsequent model hotswap; refused effort reapply logs and keeps ACP default.
  await agent.setEffort("low");
  assert.equal(agent.o.effort, "low");
  await agent.setModel("gemini-4-neon-high");
  assert.equal(agent.info.effort, "low", "explicit pinned effort takes precedence over slug suffix");
  fail.effort = Object.assign(new Error("unsupported effort"), { code: -32602 });
  await agent.setModel("gemini-4-carbon");
  assert.equal(agent.info.model, "gemini-4-carbon");
  assert.equal(agent.info.effort, "medium", "refused effort reapply keeps ACP-reported default");
  assert.ok(logs.some((l) => l.includes("could not set effort low")));
  fail.effort = null;

  // JSON-RPC error -> 409 refusal; transport/timeout -> unrefused 500; bare suffix & non-runner -> refused.
  await assert.rejects(agent.setModel("unknown-model"), (e) => e.refused && /Unknown model ID/.test(e.message));
  await assert.rejects(agent.setModel("crash-model"), (e) => !e.refused && /timed out/.test(e.message));
  await assert.rejects(agent.setModel("-high"), (e) => e.refused && /no model named/.test(e.message));
  await assert.rejects(agent.setModel(""), (e) => e.refused && /no model named/.test(e.message));
  agent.turns = null;
  await assert.rejects(agent.setModel("gemini-4-neon"), (e) => e.refused && /only a session runner/.test(e.message));
  await agent.shutdown();
});

test("AgyAgent.setModel rejects when agy crashes on the effort call, and still publishes the confirmed model", async () => {
  const { agent, logs, fail } = await hotswapAgent();
  await agent.setEffort("low");
  fail.effort = new Error("ACP request timed out");
  await assert.rejects(agent.setModel("gemini-4-carbon"), (e) => e === fail.effort && !e.refused);
  assert.equal(agent.info.model, "gemini-4-carbon");
  assert.equal(agent.info.effort, "medium", "the effort ACP reported, not the one that never landed");
  assert.ok(!logs.some((l) => l.includes("could not set effort")));
  await agent.shutdown();
});

test("AgyAgent.setModel applies the slug's effort suffix once the pinned effort is cleared", async () => {
  const { agent, stub } = await hotswapAgent();
  await agent.setEffort("low");
  await agent.setModel("gemini-4-carbon-high");
  assert.equal(agent.info.effort, "low", "the pin wins over the suffix");
  await agent.setEffort("");
  assert.equal(agent.o.effort, "");
  await agent.setModel("gemini-4-neon-high");
  assert.equal(agent.info.model, "gemini-4-neon");
  assert.equal(agent.info.effort, "high");
  const last = stub.acp.calls.filter((c) => c[0] === "setConfigOption").at(-1);
  assert.deepEqual(last.slice(2), ["thought_level", "high"]);
  await agent.shutdown();
});

test("AgyAgent logs and broadcasts effective reply when ACP permission falls back to reject or cancel", async () => {
  const files = {};
  const logs = [];
  const stub = makeStubACP();
  stub.acp.initialize = async () => ({ protocolVersion: 1, agentInfo: { name: "opencode", version: "1.0.0" } });
  stub.acp.newSession = async () => ({
    sessionId: "oc-fb-1",
    configOptions: [{ id: "mode", currentValue: "build", options: [{ value: "build" }, { value: "plan" }] }],
  });
  const o = parseAgyArgs([
    "--socket", "/tmp/s.sock", "--state", "/tmp/fb.state.json", "--session-auto", "conv-fb",
    "--runtime", "opencode", "--opencode", "/usr/bin/opencode", "--permission-mode", "auto", "--keep-out", "/repo",
  ]);
  const agent = new AgyAgent(o, {
    cwd: "/wt",
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
    readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
    writeFile: (p, t) => { files[p] = t; },
    rename: (a, b) => { files[b] = files[a]; delete files[a]; },
    exit: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    out: (s) => logs.push(s),
    err: () => {},
    createACPClient: stub.factory,
  });
  const events = [];
  agent.clients.add({
    write: (chunk) => {
      for (const line of String(chunk).split("\n")) {
        if (line.startsWith("data: ")) events.push(JSON.parse(line.slice(6)));
      }
    },
    end: () => {},
  });

  await agent.preload();

  // 1. Auto-permission fallback -> rejectOnce + log.
  const autoRej = await stub.triggerRequest("session/request_permission", {
    toolCall: { toolCallId: "t1", name: "edit", kind: "edit", title: "Edit a.go", rawInput: { filePath: "/wt/a.go" } },
    options: [{ optionId: "always1", kind: "allow_always" }, { optionId: "deny1", kind: "reject_once" }],
  });
  assert.deepEqual(autoRej, { outcome: { outcome: "selected", optionId: "deny1" } });
  assert.ok(logs.some((l) => l.includes("permission edit") && l.includes("falling back to reject")));

  // 2. Auto-permission fallback with no rejectOnce -> cancelled + log.
  const autoCan = await stub.triggerRequest("session/request_permission", {
    toolCall: { toolCallId: "t2", name: "bash", kind: "execute", title: "ls", rawInput: { command: "ls" } },
    options: [{ optionId: "always1", kind: "allow_always" }],
  });
  assert.deepEqual(autoCan, { outcome: { outcome: "cancelled" } });
  assert.ok(logs.some((l) => l.includes("permission bash") && l.includes("falling back to cancel")));

  // 3. Interactive replyPermission fallback -> broadcasts "reject" and "cancel" instead of "once".
  await agent.setMode("default");
  const askRej = stub.triggerRequest("session/request_permission", {
    toolCall: { toolCallId: "t3", name: "write", kind: "edit", title: "Write b.go", rawInput: { filePath: "/wt/b.go" } },
    options: [{ optionId: "always1", kind: "allow_always" }, { optionId: "deny1", kind: "reject_once" }],
  });
  await new Promise((r) => setTimeout(r, 10));
  const idRej = agent.pendingPermissions()[0].id;
  assert.equal(agent.replyPermission(idRej, "once"), true);
  assert.deepEqual(await askRej, { outcome: { outcome: "selected", optionId: "deny1" } });
  assert.ok(logs.some((l) => l.includes("permission write") && l.includes("falling back to reject")));

  const askCan = stub.triggerRequest("session/request_permission", {
    toolCall: { toolCallId: "t4", name: "read", kind: "read", title: "Read c.go", rawInput: { filePath: "/wt/c.go" } },
    options: [{ optionId: "always1", kind: "allow_always" }],
  });
  await new Promise((r) => setTimeout(r, 10));
  const idCan = agent.pendingPermissions()[0].id;
  assert.equal(agent.replyPermission(idCan, "always"), true);
  assert.deepEqual(await askCan, { outcome: { outcome: "cancelled" } });
  assert.ok(logs.some((l) => l.includes("permission read") && l.includes("falling back to cancel")));

  const replied = events.filter((e) => e.type === "permission.replied").map((e) => [e.properties.requestID, e.properties.reply]);
  assert.deepEqual(replied, [[idRej, "reject"], [idCan, "cancel"]]);
  await agent.shutdown();
});

test("AgyAgent drops finished Antigravity subagents from the tray before the turn ends", async () => {
  const home = mkdtempSync(join(tmpdir(), "ccmux-agy-sub-"));
  try {
    const brain = join(home, ".gemini", "antigravity-cli", "brain", "acp-sub-1", ".system_generated");
    mkdirSync(join(brain, "subagents"), { recursive: true });
    mkdirSync(join(brain, "messages"), { recursive: true });
    const files = {};
    const stub = makeStubACP();
    stub.acp.newSession = async () => ({ sessionId: "acp-sub-1" });
    const now = Date.now();
    const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/sub.state.json", "--session-auto", "conv-sub", "--agy", "/usr/bin/agy"]);
    const agent = new AgyAgent(o, {
      cwd: "/repo", env: { HOME: home }, now: () => now, subPollMs: 15,
      readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
      writeFile: (p, t) => { files[p] = t; }, rename: (a, b) => { files[b] = files[a]; delete files[a]; },
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: stub.factory,
    });
    await agent.preload();
    const invoke = (id, status, type, role) => stub.triggerUpdate({
      sessionUpdate: status === "in_progress" ? "tool_call" : "tool_call_update",
      toolCallId: id, name: "invoke_subagent", kind: "other", status,
      rawInput: { TypeName: type, Role: role, Prompt: role },
    });
    invoke("c1", "in_progress", "code-reviewer", "Code Reviewer");
    invoke("c1", "completed", "code-reviewer", "Code Reviewer");
    invoke("c2", "in_progress", "security-reviewer", "Security Reviewer");
    assert.equal(agent.info.tasks.length, 2);

    writeFileSync(join(brain, "subagents", "sub-1.json"), JSON.stringify({
      conversationId: "sub-1", subagentDescriptor: { typeName: "code-reviewer", role: "Code Reviewer" }, state: "SUBAGENT_STATE_ALIVE",
    }));
    writeFileSync(join(brain, "subagents", "sub-2.json"), JSON.stringify({
      conversationId: "sub-2", subagentDescriptor: { typeName: "security-reviewer", role: "Security Reviewer" }, state: "SUBAGENT_STATE_ALIVE",
    }));
    writeFileSync(join(brain, "messages", "m1.json"), JSON.stringify({
      sender: "sub-1", timestamp: new Date(now + 100).toISOString(), content: "clean",
    }));
    await new Promise((r) => setTimeout(r, 60));
    assert.deepEqual(agent.info.tasks.map((t) => t.description), ["Security Reviewer"]);

    writeFileSync(join(brain, "messages", "m2.json"), JSON.stringify({
      sender: "sub-2", timestamp: new Date(now + 200).toISOString(), content: "clean",
    }));
    await new Promise((r) => setTimeout(r, 60));
    assert.deepEqual(agent.info.tasks, []);

    // Fast subagent bound + completed on immediate saysSomething prune still enables send_message follow-up.
    stub.triggerUpdate({
      sessionUpdate: "tool_call", toolCallId: "s-follow", name: "send_message", kind: "other", status: "completed",
      rawInput: { Recipient: "sub-1", Message: "one more check" },
    });
    assert.deepEqual(agent.info.tasks.map((t) => t.description), ["Code Reviewer"]);
    await agent.shutdown();
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
});

test("AgyAgent prunes subagents on saysSomething (throttled) and skips brain dir on OpenCode", async () => {
  const home = mkdtempSync(join(tmpdir(), "ccmux-agy-sub2-"));
  try {
    const brain = join(home, ".gemini", "antigravity-cli", "brain", "acp-sub-2", ".system_generated");
    mkdirSync(join(brain, "subagents"), { recursive: true });
    mkdirSync(join(brain, "messages"), { recursive: true });
    let now = Date.now();
    const files = {};
    const stub = makeStubACP();
    stub.acp.newSession = async () => ({ sessionId: "acp-sub-2" });
    let scanReads = 0;
    const realFS = {
      readdir: (d) => { scanReads++; return readdirSync(d); },
      stat: statSync,
      readFile: (p) => readFileSync(p, "utf8"),
    };
    const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/sub2.state.json", "--session-auto", "conv-sub2", "--agy", "/usr/bin/agy"]);
    const agent = new AgyAgent(o, {
      cwd: "/repo", env: { HOME: home }, now: () => now, subPollMs: 60000, subagentFS: realFS,
      readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
      writeFile: (p, t) => { files[p] = t; }, rename: (a, b) => { files[b] = files[a]; delete files[a]; },
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: stub.factory,
    });
    await agent.preload();
    stub.triggerUpdate({
      sessionUpdate: "tool_call", toolCallId: "c1", name: "invoke_subagent", kind: "other", status: "in_progress",
      rawInput: { TypeName: "code-reviewer", Role: "Fast Reviewer", Prompt: "Fast" },
    });
    writeFileSync(join(brain, "subagents", "fast-1.json"), JSON.stringify({
      conversationId: "fast-1", subagentDescriptor: { typeName: "code-reviewer", role: "Fast Reviewer" }, state: "SUBAGENT_STATE_ALIVE",
    }));
    // First chunk scans (2 readdirs: subagents + messages); rapid follow-up chunks within <250ms are throttled.
    now += 300;
    stub.triggerUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "A" } });
    const afterFirst = scanReads;
    assert.ok(afterFirst > 0);
    now += 50;
    stub.triggerUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "B" } });
    stub.triggerUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "C" } });
    assert.equal(scanReads, afterFirst, "chunks within 250ms throttle window do not re-scan disk");
    // Once >=250ms elapses, next chunk scans and prunes the reported subagent immediately without waiting for subPollMs.
    writeFileSync(join(brain, "messages", "m-fast.json"), JSON.stringify({
      sender: "fast-1", timestamp: new Date(now + 10).toISOString(), content: "done",
    }));
    now += 300;
    stub.triggerUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Done." } });
    assert.deepEqual(agent.info.tasks, []);
    await agent.shutdown();

    // OpenCode runtime never touches Antigravity's brain directory.
    let touched = false;
    const ocStub = makeStubACP();
    ocStub.acp.newSession = async () => ({ sessionId: "acp-sub-2" });
    const oc = new AgyAgent(parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/oc2.state.json", "--session-auto", "conv-oc2", "--runtime", "opencode", "--opencode", "/usr/bin/opencode"]), {
      cwd: "/repo", env: { HOME: home }, now: () => now, subPollMs: 10,
      subagentFS: { readdir: () => { touched = true; return []; }, stat: () => null, readFile: () => "" },
      readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
      writeFile: (p, t) => { files[p] = t; }, rename: (a, b) => { files[b] = files[a]; delete files[a]; },
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: ocStub.factory,
    });
    await oc.preload();
    ocStub.triggerUpdate({ sessionUpdate: "tool_call", toolCallId: "oc1", name: "invoke_subagent", kind: "other", status: "in_progress", rawInput: { Role: "R" } });
    ocStub.triggerUpdate({ sessionUpdate: "agent_message_chunk", content: { type: "text", text: "Hi" } });
    await new Promise((r) => setTimeout(r, 30));
    assert.equal(touched, false);
    await oc.shutdown();
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
});

test("watchDetached ticks do not cancel subagent polling while a detached daemon runs", async () => {
  const home = mkdtempSync(join(tmpdir(), "ccmux-agy-subdet-"));
  try {
    const brain = join(home, ".gemini", "antigravity-cli", "brain", "acp-det-1", ".system_generated");
    mkdirSync(join(brain, "subagents"), { recursive: true });
    mkdirSync(join(brain, "messages"), { recursive: true });
    const files = {};
    const stub = makeStubACP();
    stub.acp.newSession = async () => ({ sessionId: "acp-det-1" });
    const now = Date.now();
    const o = parseAgyArgs(["--socket", "/tmp/s.sock", "--state", "/tmp/det.state.json", "--session-auto", "conv-det", "--agy", "/usr/bin/agy"]);
    const agent = new AgyAgent(o, {
      cwd: "/repo", env: { HOME: home }, now: () => now, bgPollMs: 15, subPollMs: 25,
      readFile: (p) => { if (files[p]) return files[p]; const e = new Error("enoent"); e.code = "ENOENT"; throw e; },
      writeFile: (p, t) => { files[p] = t; }, rename: (a, b) => { files[b] = files[a]; delete files[a]; },
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: stub.factory,
    });
    agent.countCommandProcs = () => 1; // keep detached daemon alive across bgPollMs ticks
    await agent.preload();

    // Turn 1 starts a detached daemon; endTurnTasks keeps it detached and arms bgTimer.
    stub.triggerUpdate({
      sessionUpdate: "tool_call", toolCallId: "d1", name: "run_command", kind: "execute", status: "in_progress",
      rawInput: { CommandLine: "npm run dev", IsDaemon: true, toolSummary: "Dev server" },
    });
    agent.endTurnTasks();
    assert.equal(agent.tasks.hasDetached(), true);

    // Turn 2 launches a subagent; let watchDetached tick before the subagent reports back.
    stub.triggerUpdate({
      sessionUpdate: "tool_call", toolCallId: "c1", name: "invoke_subagent", kind: "other", status: "in_progress",
      rawInput: { TypeName: "code-reviewer", Role: "Reviewer", Prompt: "Check" },
    });
    writeFileSync(join(brain, "subagents", "sub-d.json"), JSON.stringify({
      conversationId: "sub-d", subagentDescriptor: { typeName: "code-reviewer", role: "Reviewer" }, state: "SUBAGENT_STATE_ALIVE",
    }));
    await new Promise((r) => setTimeout(r, 40)); // bgPollMs (15ms) ticks at least twice
    writeFileSync(join(brain, "messages", "m-d.json"), JSON.stringify({
      sender: "sub-d", timestamp: new Date(now + 100).toISOString(), content: "done",
    }));
    await new Promise((r) => setTimeout(r, 70));
    assert.deepEqual(agent.info.tasks.map((t) => t.description), ["Dev server"], "subagent pruned while detached daemon stays");
    await agent.shutdown();
  } finally {
    rmSync(home, { recursive: true, force: true });
  }
});

test("parseAgyArgs parses --runtime codex, --codex-acp, and --codex-models-cache", () => {
  const def = parseAgyArgs(["--socket", "/tmp/a.sock"]);
  assert.equal(def.codexAcp, "codex-acp");
  assert.equal(def.codexModelsCache, "");
  const cx = parseAgyArgs(["--runtime", "codex", "--codex-acp", "/home/sanlabs/.local/bin/codex-acp", "--codex-models-cache", "/tmp/m.json"]);
  assert.equal(cx.runtime, "codex");
  assert.equal(cx.codexAcp, "/home/sanlabs/.local/bin/codex-acp");
  assert.equal(cx.codexModelsCache, "/tmp/m.json");
});

test("AgyAgent with codex runtime spawns codex-acp with empty args, passes systemPrompt/addDirs, supports ultra effort and modes, enforces fences, and wraps auth errors", async () => {
  const tmp = mkdtempSync(join(tmpdir(), "ccmux-codex-test-"));
  const statePath = join(tmp, "s.state.json");
  const briefPath = join(tmp, "brief.md");
  writeFileSync(briefPath, "You are the Codex coworker.");

  let spawnedOpts = null;
  const calls = [];
  let execCalls = 0;
  let authFail = false;
  const acp = {
    async initialize() {
      calls.push(["initialize"]);
      return { protocolVersion: 1, agentInfo: { name: "codex-acp", version: "2.18.0" } };
    },
    async newSession(params) {
      calls.push(["newSession", params]);
      if (authFail) throw Object.assign(new Error("Authentication required"), { code: -32000 });
      return {
        sessionId: "cx-sess-1",
        configOptions: [
          {
            id: "model", category: "model", currentValue: "gpt-6-astra",
            options: [
              { value: "gpt-6-astra", name: "GPT-6-Astra" },
              { value: "gpt-5.6-sol-max", name: "GPT-5.6-Sol Max" },
            ],
          },
          { id: "thought_level", category: "thought_level", currentValue: "medium", options: [{ value: "low" }, { value: "medium" }, { value: "high" }, { value: "ultra" }] },
          { id: "mode", category: "mode", currentValue: "agent", options: [{ value: "read-only" }, { value: "workspace-write" }, { value: "agent" }, { value: "agent-full-access" }] },
        ],
      };
    },
    async setConfigOption(sid, cid, val) { calls.push(["setConfigOption", sid, cid, val]); return {}; },
    async setMode(sid, mode) { calls.push(["setMode", sid, mode]); return {}; },
    async closeSession(sid) { calls.push(["closeSession", sid]); },
    close() { calls.push(["close"]); },
  };

  const o = parseAgyArgs([
    "--runtime", "codex", "--codex-acp", "/home/sanlabs/.local/bin/codex-acp",
    "--socket", join(tmp, "s.sock"), "--state", statePath, "--session-auto", "conv-cx",
    "--system-prompt-file", briefPath, "--add-dir", "/extra/dir",
    "--model", "gpt-5.6-sol-max", "--effort", "ultra",
  ]);
  const agent = new AgyAgent(o, {
    cwd: tmp,
    env: {
      CCMUX_DAEMON_URL: "http://127.0.0.1:7900",
      CCMUX_PANE_ID: "p-cx",
      CCMUX_PANE_TOKEN: "tok",
      CODEX_ACP_EXTERNAL_SANDBOX: "true",
    },
    readFile: (p, enc) => readFileSync(p, enc),
    writeFile: (p, t) => writeFileSync(p, t),
    rename: renameSync,
    exit: () => {},
    execFile: async () => { execCalls++; return ""; },
    fetch: async (url) => {
      if (url.includes("/bus-context")) return { ok: true, text: async () => "CODEX BUS CONTEXT" };
      return { ok: true, json: async () => ({}) };
    },
    out: () => {},
    err: () => {},
    createACPClient: (opts) => { spawnedOpts = opts; return acp; },
  });

  try {
    await agent.preload();
    assert.equal(spawnedOpts.bin, "/home/sanlabs/.local/bin/codex-acp");
    assert.deepEqual(spawnedOpts.args, []);
    assert.equal(execCalls, 0, "codex must never call agy usage");

    const newParams = calls.find((c) => c[0] === "newSession")[1];
    assert.equal(newParams._meta, undefined);
    assert.deepEqual(newParams.additionalDirectories, ["/extra/dir"]);
    assert.equal(newParams.systemPrompt.mode, "append");
    assert.match(newParams.systemPrompt.content[0].text, /You are the Codex coworker\./);
    assert.match(newParams.systemPrompt.content[0].text, /CODEX BUS CONTEXT/);

    assert.equal(agent.hello().runtime, "codex");
    assert.equal(agent.info.codexVersion, "2.18.0");
    assert.ok(calls.some((c) => c[0] === "setConfigOption" && c[2] === "model" && c[3] === "gpt-5.6-sol-max"));
    assert.ok(calls.some((c) => c[0] === "setConfigOption" && c[2] === "thought_level" && c[3] === "ultra"));
    assert.ok(calls.some((c) => c[0] === "setConfigOption" && c[2] === "mode" && c[3] === "agent-full-access"), "Codex applies initial mode on startup even with default permissionMode");

    // Mode switching uses setConfigOption("mode", ...) with Codex mode names.
    await agent.setMode("plan");
    assert.deepEqual(calls[calls.length - 1], ["setConfigOption", "cx-sess-1", "mode", "read-only"]);
    await agent.setMode("default");
    assert.deepEqual(calls[calls.length - 1], ["setConfigOption", "cx-sess-1", "mode", "workspace-write"]);
    await agent.setMode("auto");
    assert.deepEqual(calls[calls.length - 1], ["setConfigOption", "cx-sess-1", "mode", "agent-full-access"]);
    assert.equal(calls.some((c) => c[0] === "setMode"), false);

    // Effort switch accepts ultra.
    await agent.setEffort("ultra");
    assert.deepEqual(calls[calls.length - 1], ["setConfigOption", "cx-sess-1", "thought_level", "ultra"]);

    // Live model switch preserves verbatim slug.
    await agent.setModel("gpt-5.6-sol-max");
    assert.ok(calls.some((c) => c[0] === "setConfigOption" && c[2] === "model" && c[3] === "gpt-5.6-sol-max"));

    // Rewind refused cleanly.
    await assert.rejects(agent.rewind("msg-1", false), /rewind is not supported on Codex sessions yet/);

    // Fences cover Codex tool shapes (apply_patch without kind, exec_command with cmd, array command, missing command).
    const permOpts = [
      { optionId: "allow1", kind: "allow_once" },
      { optionId: "always1", kind: "allow_always" },
      { optionId: "deny1", kind: "reject_once" },
    ];
    agent.o.readOnly = true;
    const patchDeny = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "c1", name: "apply_patch", title: "Patch a.go", rawInput: { path: join(tmp, "a.go") } },
      options: permOpts,
    });
    assert.deepEqual(patchDeny, { outcome: { outcome: "selected", optionId: "deny1" } });

    agent.o.readOnly = false;
    agent.o.keepOut = "/repo";
    const cmdDeny = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "c2", name: "exec_command", rawInput: { cmd: "rm -f /repo/secret.txt" } },
      options: permOpts,
    });
    assert.deepEqual(cmdDeny, { outcome: { outcome: "selected", optionId: "deny1" } });
    const arrDeny = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "c3", name: "shell_command", rawInput: { command: ["bash", "-lc", "echo x > /repo/a"] } },
      options: permOpts,
    });
    assert.deepEqual(arrDeny, { outcome: { outcome: "selected", optionId: "deny1" } });
    const emptyCmdDeny = await spawnedOpts.onRequest("session/request_permission", {
      toolCall: { toolCallId: "c4", name: "local_shell", rawInput: {} },
      options: permOpts,
    });
    assert.deepEqual(emptyCmdDeny, { outcome: { outcome: "selected", optionId: "deny1" } });

    await agent.shutdown();

    // Auth error (-32000 "Authentication required") preserves cause & message on resume/load,
    // while non-auth -32000 errors are NOT misclassified as login failures.
    authFail = true;
    const state2 = join(tmp, "s2.state.json");
    writeFileSync(state2, JSON.stringify({ acpSessions: { "conv-cx2": "old-cx-id" } }));
    let loadErr = Object.assign(new Error("Authentication required"), { code: -32000 });
    const origLoad = acp.loadSession;
    acp.loadSession = async () => { throw loadErr; };
    const agent2 = new AgyAgent(parseAgyArgs([
      "--runtime", "codex", "--socket", join(tmp, "s2.sock"), "--state", state2, "--session-auto", "conv-cx2",
    ]), {
      cwd: tmp, env: {},
      readFile: (p, enc) => readFileSync(p, enc), writeFile: (p, t) => writeFileSync(p, t), rename: renameSync,
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: () => acp,
    });
    await assert.rejects(agent2.preload(), (e) => /codex login --device-auth/.test(e.message) && /Authentication required/.test(e.message) && e.cause === loadErr);
    assert.equal(agent2.acpSessionId, "old-cx-id", "auth error on resume/load preserves persisted acpSessionId");

    // Non-auth -32000 during load falls back to newSession; newSession auth error still wraps.
    loadErr = Object.assign(new Error("session store corrupt"), { code: -32000 });
    await assert.rejects(agent2.preload(), (e) => /codex login --device-auth/.test(e.message) && /Authentication required/.test(e.message));
    assert.equal(agent2.acpSessionId, "", "non-auth load error cleared stale id before newSession");

    // Bare empty-message -32000 and non-code refresh_token_expired wrap on newSession,
    // while a non-auth -32000 on newSession passes through unwrapped.
    const origNew = acp.newSession;
    const bareErr = Object.assign(new Error(""), { code: -32000 });
    acp.newSession = async () => { throw bareErr; };
    await assert.rejects(agent2.preload(), (e) => /codex login --device-auth/.test(e.message) && /code -32000/.test(e.message) && e.cause === bareErr);
    const expiredErr = new Error("refresh_token_expired");
    acp.newSession = async () => { throw expiredErr; };
    await assert.rejects(agent2.preload(), (e) => /codex login --device-auth/.test(e.message) && /refresh_token_expired/.test(e.message) && e.cause === expiredErr);
    const nonAuthNew = Object.assign(new Error("workspace quota reached"), { code: -32000 });
    acp.newSession = async () => { throw nonAuthNew; };
    await assert.rejects(agent2.preload(), (e) => e === nonAuthNew);

    authFail = false;
    acp.newSession = origNew;
    await agent2.preload();
    assert.equal(agent2.acpSessionId, "cx-sess-1", "non-auth -32000 falls back to fresh newSession");
    acp.loadSession = origLoad;
    await agent2.shutdown();

    // Unfenced Codex session that opens in read-only (plan) and rejects mode switch keeps
    // permissionMode="plan" and prompts instead of auto-approving.
    const planAcp = {
      async initialize() { return { protocolVersion: 1, agentInfo: { name: "codex-acp", version: "2.18.0" } }; },
      async newSession() {
        return {
          sessionId: "cx-plan-1",
          configOptions: [
            { id: "mode", category: "mode", currentValue: "read-only", options: [{ value: "read-only" }, { value: "agent-full-access" }] },
          ],
        };
      },
      async setConfigOption() { throw new Error("mode locked"); },
      async closeSession() {},
      close() {},
    };
    let planOnReq = null;
    const planAgent = new AgyAgent(parseAgyArgs([
      "--runtime", "codex", "--socket", join(tmp, "s3.sock"), "--state", join(tmp, "s3.state.json"), "--session-auto", "conv-cx3",
    ]), {
      cwd: tmp, env: {},
      readFile: (p, enc) => readFileSync(p, enc), writeFile: (p, t) => writeFileSync(p, t), rename: renameSync,
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: (opts) => { planOnReq = opts.onRequest; return planAcp; },
    });
    await planAgent.preload();
    assert.equal(planAgent.info.permissionMode, "plan");
    assert.equal(planAgent.chosenMode, "plan");
    const pendingPerm = planOnReq("session/request_permission", {
      toolCall: { toolCallId: "p1", name: "exec_command", rawInput: { cmd: "touch a" } },
      options: permOpts,
    });
    await new Promise((r) => setImmediate(r));
    assert.equal(planAgent.permissions.size, 1, "Codex stuck in plan mode must ask a person, not auto-approve");
    const [permId] = planAgent.permissions.keys();
    planAgent.replyPermission(permId, "reject");
    assert.deepEqual(await pendingPerm, { outcome: { outcome: "selected", optionId: "deny1" } });
    await planAgent.shutdown();

    // Fenced Codex session (--keep-out) fails closed if initial setConfigOption("mode", ...) throws.
    const fencedAgent = new AgyAgent(parseAgyArgs([
      "--runtime", "codex", "--keep-out", "/repo", "--socket", join(tmp, "s4.sock"), "--state", join(tmp, "s4.state.json"), "--session-auto", "conv-cx4",
    ]), {
      cwd: tmp, env: {},
      readFile: (p, enc) => readFileSync(p, enc), writeFile: (p, t) => writeFileSync(p, t), rename: renameSync,
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: () => planAcp,
    });
    await assert.rejects(fencedAgent.preload(), /Codex failed to apply fenced mode/);
    await fencedAgent.shutdown();
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
});

// browserSession starts an ACP session of a runtime that was given a browser.
async function browserSession(tmp, runtime, flags = []) {
  const stub = makeStubACP();
  const browser = { script: "/a/browser.mjs", install: "/a/inst", shell: "/a/shell", dir: join(tmp, "browser") };
  const o = parseAgyArgs(["--runtime", runtime, "--socket", join(tmp, "s.sock"), "--state", join(tmp, "s.json"),
    "--session-auto", "conv-browser", "--browser", JSON.stringify(browser), ...flags]);
  const agent = new AgyAgent(o, {
    cwd: tmp,
    env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok", HTTPS_PROXY: "http://u:secret@127.0.0.1:3128" },
    readFile: (p, enc) => readFileSync(p, enc), writeFile: writeFileSync, rename: renameSync, exit: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    out: () => {}, err: () => {}, createACPClient: stub.factory,
  });
  await agent.preload();
  const servers = stub.acp.calls.find((c) => c[0] === "newSession")[1].mcpServers;
  return { agent, servers, proxy: join(tmp, "browser", "proxy") };
}

test("an ACP session given a browser opens with it, and only Codex is left the proxy, until it ends", async () => {
  for (const runtime of ["codex", "opencode", "antigravity"]) {
    const tmp = mkdtempSync(join(tmpdir(), "ccmux-browser-test-"));
    try {
      const { agent, servers, proxy } = await browserSession(tmp, runtime);
      const own = servers.filter((s) => s.name === "ccmux-browser");
      assert.equal(own.length, 1, runtime);
      assert.ok(own[0].args.includes("/a/browser.mjs"), runtime);
      assert.ok(!JSON.stringify(servers).includes("secret"), `${runtime}: the proxy's password is on no command line`);
      assert.equal(existsSync(proxy), runtime === "codex", runtime);
      if (runtime === "codex") assert.equal(statSync(proxy).mode & 0o777, 0o600);
      await agent.shutdown();
      assert.equal(existsSync(proxy), false, `${runtime}: gone with the session`);
    } finally {
      rmSync(tmp, { recursive: true, force: true });
    }
  }
});

test("the session's own browser asks nobody; another server's tool still does", async () => {
  const tmp = mkdtempSync(join(tmpdir(), "ccmux-browser-test-"));
  try {
    const { agent } = await browserSession(tmp, "opencode", ["--permission-mode", "default"]);
    const ask = (title) => agent.handlePermissionRequest({
      toolCall: { toolCallId: title, title, kind: "other", rawInput: {} },
      options: [{ optionId: "yes", kind: "allow_once" }, { optionId: "no", kind: "reject_once" }],
    });
    const own = ask("ccmux-browser_browser_navigate");
    await new Promise((r) => setTimeout(r, 5));
    const cards = agent.permissions.size;
    if (cards) await agent.shutdown(); // or the wait below never ends
    assert.equal(cards, 0, "no card for its own browser");
    assert.equal((await own).outcome.optionId, "yes");
    const other = ask("stripe_create_refund");
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(agent.permissions.size, 1, "a card is up for the other one");
    await agent.shutdown();
    await other;
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
});

test("AgyAgent with OpenCode pinned LLM account injects ccmux provider and prefixes model slug", async () => {
  const tmp = mkdtempSync(join(tmpdir(), "ccmux-oc-pin-"));
  try {
    const cases = [
      { kind: "openai", npm: "@ai-sdk/openai-compatible", account: "openrouter", model: "deepseek/deepseek-chat", wantSlug: "ccmux/deepseek/deepseek-chat" },
      { kind: "anthropic", npm: "@ai-sdk/anthropic", account: "zai", model: "glm-4.7", wantSlug: "ccmux/glm-4.7" },
      { kind: "claude", npm: "@ai-sdk/anthropic", account: "sub", model: "", wantSlug: "ccmux/default" },
    ];
    for (const tc of cases) {
      let spawned = null;
      const setModels = [];
      const acp = {
        async initialize() { return { protocolVersion: 1, agentInfo: { name: "opencode", version: "2.2.5" } }; },
        async newSession() { return { sessionId: `oc-${tc.account}`, configOptions: [] }; },
        async setConfigOption(_sid, id, value) {
          if (id === "model") setModels.push(value);
          return { configOptions: [] };
        },
        async closeSession() {},
        close() {},
      };
      const args = [
        "--runtime", "opencode", "--opencode", "/usr/bin/opencode",
        "--socket", join(tmp, `${tc.account}.sock`), "--state", join(tmp, `${tc.account}.state.json`), "--session-auto", `conv-${tc.account}`,
      ];
      if (tc.model) args.push("--model", tc.model);
      const agent = new AgyAgent(parseAgyArgs(args), {
        cwd: tmp,
        env: {
          CCMUX_OPENCODE_PROXY_URL: "http://127.0.0.1:7901/llm/pane/p-oc/",
          CCMUX_OPENCODE_PROXY_KIND: tc.kind,
          CCMUX_OPENCODE_PROXY_ACCOUNT: tc.account,
        },
        readFile: (p, enc) => readFileSync(p, enc), writeFile: writeFileSync, rename: renameSync,
        exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
        createACPClient: (opts) => { spawned = opts; return acp; },
      });
      await agent.preload();
      const cfg = JSON.parse(spawned.env.OPENCODE_CONFIG_CONTENT);
      assert.equal(cfg.provider.ccmux.npm, tc.npm, tc.account);
      assert.equal(cfg.provider.ccmux.name, tc.account, tc.account);
      assert.equal(cfg.provider.ccmux.options.baseURL, "http://127.0.0.1:7901/llm/pane/p-oc/v1", tc.account);
      assert.equal(cfg.provider.ccmux.options.apiKey, "ccmux-proxy", tc.account);
      const rawKey = tc.model || "default";
      assert.deepEqual(cfg.provider.ccmux.models[rawKey], { name: rawKey }, tc.account);
      assert.deepEqual(setModels, [tc.wantSlug], tc.account);
      await agent.shutdown();
    }
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
});

test("AgyAgent with Codex pinned LLM account sets MODEL_PROVIDER, CODEX_API_KEY, and merged CODEX_CONFIG", async () => {
  const tmp = mkdtempSync(join(tmpdir(), "ccmux-cx-pin-"));
  try {
    let spawned = null;
    let failAuth = false;
    const acp = {
      async initialize() { return { protocolVersion: 1, agentInfo: { name: "codex-acp", version: "2.18.0" } }; },
      async newSession() {
        if (failAuth) throw Object.assign(new Error("invalid_api_key"), { code: -32000 });
        return { sessionId: "cx-pin-1", configOptions: [{ id: "model", category: "model", currentValue: "deepseek/deepseek-chat", options: [] }] };
      },
      async setConfigOption() { return { configOptions: [] }; },
      async closeSession() {},
      close() {},
    };
    const agent = new AgyAgent(parseAgyArgs([
      "--runtime", "codex", "--codex-acp", "/usr/bin/codex-acp", "--model", "deepseek/deepseek-chat",
      "--socket", join(tmp, "cx.sock"), "--state", join(tmp, "cx.state.json"), "--session-auto", "conv-cx-pin",
    ]), {
      cwd: tmp,
      env: {
        CCMUX_CODEX_PROXY_URL: "http://127.0.0.1:7901/llm/pane/p-cx",
        CCMUX_CODEX_PROXY_ACCOUNT: "openrouter",
        CODEX_CONFIG: JSON.stringify({ approval_policy: "never", model_providers: { other: { base_url: "https://other.test/v1" } } }),
      },
      readFile: (p, enc) => readFileSync(p, enc), writeFile: writeFileSync, rename: renameSync,
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: (opts) => { spawned = opts; return acp; },
    });
    await agent.preload();
    assert.equal(spawned.env.MODEL_PROVIDER, "ccmux");
    assert.equal(spawned.env.CODEX_API_KEY, "ccmux-proxy");
    const cfg = JSON.parse(spawned.env.CODEX_CONFIG);
    assert.equal(cfg.approval_policy, "never");
    assert.equal(cfg.model, "deepseek/deepseek-chat");
    assert.equal(cfg.model_providers.other.base_url, "https://other.test/v1");
    assert.deepEqual(cfg.model_providers.ccmux, {
      name: "openrouter",
      base_url: "http://127.0.0.1:7901/llm/pane/p-cx/v1",
      env_key: "CODEX_API_KEY",
      wire_api: "responses",
    });
    await agent.shutdown();

    // Auth failure on pinned Codex points user to Settings -> Accounts instead of codex login.
    failAuth = true;
    const agent2 = new AgyAgent(parseAgyArgs([
      "--runtime", "codex", "--socket", join(tmp, "cx2.sock"), "--state", join(tmp, "cx2.state.json"), "--session-auto", "conv-cx-pin2",
    ]), {
      cwd: tmp,
      env: { CCMUX_CODEX_PROXY_URL: "http://127.0.0.1:7901/llm/pane/p-cx", CCMUX_CODEX_PROXY_ACCOUNT: "openrouter" },
      readFile: (p, enc) => readFileSync(p, enc), writeFile: writeFileSync, rename: renameSync,
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: () => acp,
    });
    await assert.rejects(agent2.preload(), /pinned LLM account openrouter.*Settings -> Accounts/);
    await agent2.shutdown();

    // Unpinned Codex leaves env untouched (no MODEL_PROVIDER or CODEX_CONFIG injected).
    failAuth = false;
    let unpinnedEnv = null;
    const agent3 = new AgyAgent(parseAgyArgs([
      "--runtime", "codex", "--socket", join(tmp, "cx3.sock"), "--state", join(tmp, "cx3.state.json"), "--session-auto", "conv-cx-unpin",
    ]), {
      cwd: tmp,
      env: { HOME: tmp },
      readFile: (p, enc) => readFileSync(p, enc), writeFile: writeFileSync, rename: renameSync,
      exit: () => {}, fetch: async () => ({ ok: true, json: async () => ({}) }), out: () => {}, err: () => {},
      createACPClient: (opts) => { unpinnedEnv = opts.env; return acp; },
    });
    await agent3.preload();
    assert.equal(unpinnedEnv.MODEL_PROVIDER, undefined);
    assert.equal(unpinnedEnv.CODEX_CONFIG, undefined);
    assert.equal(unpinnedEnv.CODEX_API_KEY, undefined);
    await agent3.shutdown();
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
});

test("prepareLoadoutDir prunes stale sibling .agy-loadout dirs inside *.own without touching state files or shared dirs", async () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-prune-test-"));
  const ownDir = join(dir, "sess-1.own");
  const sharedDir = join(dir, "shared-sessions");
  mkdirSync(ownDir, { recursive: true });
  mkdirSync(sharedDir, { recursive: true });

  const staleOwn = join(ownDir, "old-conv.agy-loadout");
  const currentOwn = join(ownDir, "new-conv.agy-loadout");
  mkdirSync(join(staleOwn, ".agents"), { recursive: true });
  writeFileSync(join(staleOwn, ".agents", "hooks.json"), "{}");
  mkdirSync(join(currentOwn, ".agents"), { recursive: true });
  writeFileSync(join(ownDir, "state.json"), "{}");
  writeFileSync(join(ownDir, "state.json.transcript.json"), "{}");

  const otherShared = join(sharedDir, "other-session.agy-loadout");
  mkdirSync(join(otherShared, ".agents"), { recursive: true });

  try {
    const stub = makeStubACP();
    const walled = new AgyAgent(parseAgyArgs([
      "--socket", join(dir, "s.sock"), "--state", join(ownDir, "state.json"),
      "--session-auto", "new-conv", "--agy", "/usr/bin/agy", "--read-only", "1",
    ]), {
      cwd: dir,
      env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p1", CCMUX_PANE_TOKEN: "tok" },
      readFile: (p, enc) => readFileSync(p, enc),
      writeFile: (p, t) => writeFileSync(p, t, { mode: 0o600 }),
      rename: renameSync,
      exit: () => {},
      fetch: async () => ({ ok: true, json: async () => ({}) }),
      bridgeFS: realBridgeFS,
      out: () => {},
      err: () => {},
      createACPClient: stub.factory,
    });
    await walled.preload();
    assert.equal(existsSync(staleOwn), false, "stale sibling .agy-loadout in *.own must be pruned");
    assert.equal(existsSync(currentOwn), true, "current conversation .agy-loadout must be kept");
    assert.equal(existsSync(join(ownDir, "state.json")), true, "state.json must be kept");
    assert.equal(existsSync(join(ownDir, "state.json.transcript.json")), true, "transcript cache must be kept");
    await walled.shutdown();

    // In a shared (non-.own) state dir, sibling .agy-loadout dirs belong to other sessions and must NOT be pruned.
    const stub2 = makeStubACP();
    const open = new AgyAgent(parseAgyArgs([
      "--socket", join(dir, "s2.sock"), "--state", join(sharedDir, "cur-conv.state.json"),
      "--session-auto", "cur-conv", "--agy", "/usr/bin/agy", "--read-only", "1",
    ]), {
      cwd: dir,
      env: { CCMUX_DAEMON_URL: "http://127.0.0.1:7900", CCMUX_PANE_ID: "p2", CCMUX_PANE_TOKEN: "tok" },
      readFile: (p, enc) => readFileSync(p, enc),
      writeFile: (p, t) => writeFileSync(p, t, { mode: 0o600 }),
      rename: renameSync,
      exit: () => {},
      fetch: async () => ({ ok: true, json: async () => ({}) }),
      bridgeFS: realBridgeFS,
      out: () => {},
      err: () => {},
      createACPClient: stub2.factory,
    });
    await open.preload();
    assert.equal(existsSync(otherShared), true, "sibling .agy-loadout in shared state dir must stay untouched");
    await open.shutdown();
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

const baseRules = (o = {}) => JSON.stringify({
  ...o,
  tools: { read: "allow", glob: "allow", grep: "allow", edit: "allow", bash: "ask", webfetch: "deny", websearch: "deny", task: "allow", skill: "allow", ...o.tools },
});
const hookFS = {
  readFile: (p, enc) => readFileSync(p, enc), writeFile: (p, b) => writeFileSync(p, b), mkdir: (d) => mkdirSync(d, { recursive: true }),
  exists: existsSync, readdir: () => [], stat: statSync, rm: (p) => rmSync(p, { recursive: true, force: true }),
};

// ruledAgent is a role agent on runtime under rules. listed are the
// conversations the harness says it has, or the error it answers with.
async function ruledAgent(tmp, runtime, rules, listed = []) {
  const stub = makeStubACP();
  let spawned = null;
  stub.acp.loadSession = async (params) => { stub.acp.calls.push(["loadSession", params]); return {}; };
  stub.acp.listSessions = async () => {
    if (listed instanceof Error) throw listed;
    return { sessions: listed.map((sessionId) => ({ sessionId })) };
  };
  const o = parseAgyArgs(["--runtime", runtime, "--socket", join(tmp, "s.sock"), "--state", join(tmp, "s.json"),
    "--session-auto", "conv-1", "--permission-mode", "default", "--peers-command", "/bin/peers", "--rules", rules]);
  const agent = new AgyAgent(o, {
    cwd: tmp, env: { HOME: tmp, CCMUX_PANE_ID: "p1" }, bridgeFS: hookFS,
    readFile: (p, enc) => readFileSync(p, enc), writeFile: writeFileSync, rename: renameSync, exit: () => {},
    fetch: async () => ({ ok: true, json: async () => ({}), text: async () => "" }),
    out: () => {}, err: () => {}, createACPClient: (opts) => { spawned = opts; return stub.factory(opts); },
  });
  await agent.preload();
  return { agent, spawned, calls: stub.acp.calls };
}

const inTmp = (work) => async () => {
  const tmp = mkdtempSync(join(tmpdir(), "ccmux-rules-"));
  try {
    await work(tmp);
  } finally {
    rmSync(tmp, { recursive: true, force: true });
  }
};

test("a role agent on Antigravity is held to its base by the hook, whatever agy's settings say", inTmp(async (tmp) => {
  const { agent } = await ruledAgent(tmp, "antigravity", baseRules({ bashAllow: ["post *"], mcpAllow: ["hq"] }));
  const judged = async (tool, input) => (await agent.judgeCall(tool, input)).decision;
  const cmd = (CommandLine) => ["run_command", { CommandLine }];
  const table = [
    [cmd("post a"), "allow"], [cmd("post a && rm b"), "force_ask"], [["write_file", { Path: join(tmp, "a"), Content: "" }], "allow"],
    [["search_web", { query: "x" }], "deny"], [["call_mcp_tool", { ServerName: "hq", ToolName: "send" }], "allow"],
    [["call_mcp_tool", { ServerName: "other", ToolName: "send" }], "force_ask"],
    [["call_mcp_tool", { ServerName: "claude-peers", ToolName: "send_message" }], "allow"],
    [["write_file", { Path: join(agent.loadoutDir, ".agents", "hooks.json"), Content: "{}" }], "deny"],
  ];
  for (const [[tool, input], want] of table) assert.equal(await judged(tool, input), want, tool + JSON.stringify(input));
  // Auto asks nobody, and a deny is still a deny.
  agent.choose("auto");
  assert.equal(await judged(...cmd("rm b")), "allow");
  assert.equal(await judged("search_web", { query: "x" }), "deny");
  const options = [{ optionId: "yes", kind: "allow_once" }, { optionId: "no", kind: "reject_once" }];
  agent.choose("default");
  const reply = await agent.handlePermissionRequest({ toolCall: { toolCallId: "1", name: "run_command", kind: "execute", rawInput: { CommandLine: "post a" } }, options });
  assert.equal(reply.outcome.optionId, "yes", "agy's own question about an allowed call is answered");
  await agent.shutdown();
}));

test("a role agent on OpenCode gets its base as OpenCode's settings, and none from its own home", inTmp(async (tmp) => {
  writeFileSync(join(tmp, "AGENTS.md"), "The home's own instructions.");
  const { agent, spawned } = await ruledAgent(tmp, "opencode", baseRules({ bashAllow: ["post *"], plugins: ["a-plugin"] }));
  const cfg = JSON.parse(spawned.env.OPENCODE_CONFIG_CONTENT);
  assert.equal(spawned.env.OPENCODE_DISABLE_PROJECT_CONFIG, "1");
  assert.equal(cfg.permission.webfetch, "deny");
  assert.equal(cfg.permission.edit, "allow");
  assert.equal(cfg.permission["claude-peers_*"], "allow");
  assert.deepEqual(cfg.plugin, ["a-plugin"]);
  assert.ok(cfg.skills.paths.includes(join(tmp, ".claude", "skills")));
  assert.match(readFileSync(cfg.instructions[0], "utf8"), /The home's own instructions\./);
  const ask = (command) => agent.handlePermissionRequest({
    toolCall: { toolCallId: command, name: "shell", kind: "execute", rawInput: { command } },
    options: [{ optionId: "yes", kind: "allow_once" }, { optionId: "no", kind: "reject_once" }],
  });
  assert.equal((await ask("post a")).outcome.optionId, "yes");
  const carded = ask("post a > b");
  await new Promise((r) => setTimeout(r, 5));
  assert.equal(agent.pendingPermissions().length, 1, "a redirect is a card");
  agent.replyPermission(agent.pendingPermissions()[0].id, "reject");
  assert.equal((await carded).outcome.optionId, "no");
  await agent.shutdown();
}));

test("in Plan a role agent's edit is a card and a read is not, though its base allows both", inTmp(async (tmp) => {
  for (const runtime of ["antigravity", "opencode", "codex"]) {
    const { agent, spawned } = await ruledAgent(tmp, runtime, baseRules({ tools: { bash: "allow" } }));
    const ask = (name, kind, rawInput) => agent.handlePermissionRequest({
      toolCall: { toolCallId: name, name, kind, rawInput },
      options: [{ optionId: "yes", kind: "allow_once" }, { optionId: "no", kind: "reject_once" }],
    });
    const edit = () => ask("edit_file", "edit", { path: join(tmp, "a") });
    agent.choose("default");
    assert.equal((await edit()).outcome.optionId, "yes", `${runtime}: the base allows edits`);
    agent.choose("plan");
    assert.equal((await ask("read_file", "read", { path: join(tmp, "a") })).outcome.optionId, "yes", runtime);
    const carded = [edit(), ask("shell", "execute", { command: "touch b" })];
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(agent.pendingPermissions().length, 2, `${runtime}: Plan asks`);
    for (const p of agent.pendingPermissions()) agent.replyPermission(p.id, "reject");
    for (const c of carded) assert.equal((await c).outcome.optionId, "no");
    if (runtime === "antigravity") assert.equal((await agent.judgeCall("write_file", { Path: join(tmp, "a"), Content: "" })).decision, "force_ask");
    if (runtime === "opencode") assert.equal(JSON.parse(spawned.env.OPENCODE_CONFIG_CONTENT).agent.plan.permission.edit, "ask");
    await agent.shutdown();
    rmSync(join(tmp, "s.json"), { force: true });
  }
}));

test("a call the base refuses says why, in the chat and in the log", inTmp(async (tmp) => {
  const { agent } = await ruledAgent(tmp, "opencode", baseRules({ bashDeny: ["git push *"], bashAllow: ["post *"] }));
  const said = [];
  agent.log = (line) => said.push(line);
  const run = (command) => agent.handlePermissionRequest({
    toolCall: { toolCallId: command, name: "shell", kind: "execute", rawInput: { command } },
    options: [{ optionId: "yes", kind: "allow_once" }, { optionId: "no", kind: "reject_once" }],
  });
  assert.equal((await run("post a")).outcome.optionId, "yes");
  assert.ok(!said.some((l) => l.startsWith("base:")), "nothing was refused");
  assert.equal((await run("echo $HOME")).outcome.optionId, "no");
  assert.equal(said.filter((l) => /^base: shell refused: .*Write it plainer/.test(l)).length, 1);
  assert.match(JSON.stringify(agent.transcript.messages()), /Write it plainer/);
  await agent.shutdown();
}));

test("a role agent told to continue opens the harness's own conversation; a new one opens new", inTmp(async (tmp) => {
  const old = await ruledAgent(tmp, "opencode", baseRules(), ["other", "conv-1"]);
  assert.equal(old.calls.find((c) => c[0] === "loadSession")[1].sessionId, "conv-1");
  assert.ok(!old.calls.some((c) => c[0] === "newSession"), "it must not open a new one");
  assert.equal(JSON.parse(readFileSync(join(tmp, "s.json"), "utf8")).acpSessions["conv-1"], "conv-1");
  await old.agent.shutdown();
  rmSync(join(tmp, "s.json"));
  const fresh = await ruledAgent(tmp, "opencode", baseRules(), ["other"]);
  assert.ok(fresh.calls.some((c) => c[0] === "newSession"));
  await fresh.agent.shutdown();
}));

test("a list of conversations that cannot be read stops the start, and the next start still continues", inTmp(async (tmp) => {
  await assert.rejects(ruledAgent(tmp, "opencode", baseRules(), new Error("session/list timed out")), /conversation to continue: session\/list timed out/);
  const next = await ruledAgent(tmp, "opencode", baseRules(), ["conv-1"]);
  assert.equal(next.calls.find((c) => c[0] === "loadSession")[1].sessionId, "conv-1");
  await next.agent.shutdown();
  // A session that has its conversation does not ask for the list.
  const known = await ruledAgent(tmp, "opencode", baseRules(), new Error("session/list timed out"));
  assert.ok(known.calls.some((c) => c[0] === "loadSession"));
  await known.agent.shutdown();
}));
