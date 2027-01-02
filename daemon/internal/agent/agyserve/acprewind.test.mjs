import { test } from "node:test";
import assert from "node:assert/strict";
import { findRewindTarget, agyRewind, NO_FILE_REWIND } from "./acprewind.mjs";
import { RunnerState } from "../claudeserve/runnerstate.mjs";

const turns = [
  { info: { id: "u1", role: "user" }, parts: [] },
  { info: { id: "a1", role: "assistant", acpMessageId: "step-1" }, parts: [] },
  { info: { id: "u2", role: "user" }, parts: [] },
  { info: { id: "a2", role: "assistant", acpMessageId: "step-3" }, parts: [] },
  { info: { id: "u3", role: "user" }, parts: [] },
];

test("findRewindTarget finds fresh start for first prompt and previous acpMessageId for later prompts", () => {
  assert.deepEqual(findRewindTarget(turns, "u1"), { dropped: 3, fresh: true, messageId: "" });
  assert.deepEqual(findRewindTarget(turns, "u2"), { dropped: 2, fresh: false, messageId: "step-1" });
  assert.deepEqual(findRewindTarget(turns, "u3"), { dropped: 1, fresh: false, messageId: "step-3" });
  assert.match(findRewindTarget(turns, "a1").error, /not a prompt/);
  assert.match(findRewindTarget(turns, "missing").error, /not in this conversation/);
  const unmarked = [{ info: { id: "u1", role: "user" } }, { info: { id: "a1", role: "assistant" } }, { info: { id: "u2", role: "user" } }];
  assert.match(findRewindTarget(unmarked, "u2").error, /no message markers/);
  // u2 failed before any answer: editing u3 would silently take u2 along.
  const failed = [turns[0], turns[1], turns[2], { info: { id: "e2", role: "assistant" }, parts: [] }, turns[4]];
  assert.match(findRewindTarget(failed, "u3").error, /edit that earlier prompt/);
  assert.equal(findRewindTarget(failed, "u2").messageId, "step-1");
});

test("agyRewind dry run and real fork write sibling state file for open sessions", async () => {
  const written = new Map();
  const calls = [];
  const agent = {
    sid: "11111111-1111-1111-1111-111111111111",
    cwd: "/repo",
    turns: {},
    busy: false,
    rewound: false,
    rewinding: false,
    canFork: true,
    acpSessionId: "acp-orig",
    o: { state: "/st/11111111-1111-1111-1111-111111111111.state.json" },
    state: new RunnerState(),
    transcript: { turns },
    sdk: {
      writeFile: (p, t) => written.set(p, t),
      rename: (a, b) => { written.set(b, written.get(a)); written.delete(a); },
    },
    persist: () => {},
    ensureReady: async () => {},
    acp: {
      forkSession: async (params) => {
        calls.push(params);
        return { sessionId: "22222222-2222-2222-2222-222222222222" };
      },
    },
  };

  const dry = await agyRewind(agent, "u2", true);
  assert.deepEqual(dry, { dropped: 2, files: NO_FILE_REWIND });
  assert.equal(calls.length, 0);
  assert.equal(agent.rewound, false);

  const real = await agyRewind(agent, "u2", false);
  assert.equal(real.conversation, "22222222-2222-2222-2222-222222222222");
  assert.equal(real.dropped, 2);
  assert.equal(real.files.canRewind, false);
  assert.equal(agent.rewound, true);
  assert.equal(agent.rewinding, false);
  assert.deepEqual(calls[0]._meta, { jetbrains: { air: { fork: { messageId: "step-1" } } } });
  const seeded = JSON.parse(written.get("/st/22222222-2222-2222-2222-222222222222.state.json"));
  assert.equal(seeded.acpSessions["22222222-2222-2222-2222-222222222222"], "22222222-2222-2222-2222-222222222222");
  assert.equal(seeded.acpCwds["22222222-2222-2222-2222-222222222222"], "/repo");
});

test("agyRewind reuses walled state file and returns fresh UUID for first prompt", async () => {
  const written = new Map();
  const agent = {
    sid: "11111111-1111-1111-1111-111111111111",
    cwd: "/wt",
    turns: {},
    busy: false,
    rewound: false,
    rewinding: false,
    canFork: true,
    acpSessionId: "acp-orig",
    o: { state: "/st/sess.own/state.json" },
    state: new RunnerState(),
    transcript: { turns },
    sdk: {
      writeFile: (p, t) => written.set(p, t),
      rename: (a, b) => { written.set(b, written.get(a)); written.delete(a); },
    },
    ensureReady: async () => {},
    acp: { forkSession: async () => ({ sessionId: "33333333-3333-3333-3333-333333333333" }) },
  };
  const walled = await agyRewind(agent, "u3", false);
  assert.equal(walled.conversation, "33333333-3333-3333-3333-333333333333");
  assert.ok(JSON.parse(written.get("/st/sess.own/state.json")).acpSessions["33333333-3333-3333-3333-333333333333"]);
  assert.equal(agent.state.acpSessionFor("33333333-3333-3333-3333-333333333333"), "33333333-3333-3333-3333-333333333333");

  agent.rewound = false;
  const goodWrite = agent.sdk.writeFile;
  agent.sdk.writeFile = () => { throw new Error("disk full"); };
  await assert.rejects(agyRewind(agent, "u3", false), /disk full/);
  assert.equal(agent.rewound, false, "a fork that was not saved is not a rewind");
  agent.sdk.writeFile = goodWrite;

  // A fork agy refused, or answered with nothing, leaves a session that still takes prompts.
  const goodFork = agent.acp.forkSession;
  for (const [fork, why] of [[async () => { throw new Error("boom"); }, /boom/], [async () => ({}), /no sessionId/]]) {
    agent.acp.forkSession = fork;
    await assert.rejects(agyRewind(agent, "u3", false), why);
    assert.equal(agent.rewound, false);
    assert.equal(agent.rewinding, false);
  }
  agent.acp.forkSession = goodFork;
  await assert.rejects(agyRewind({ ...agent, busy: true }, "u3", false), /stop the turn first/);
  await assert.rejects(agyRewind({ ...agent, rewound: true }, "u3", false), /already going back/);
  await assert.rejects(agyRewind({ ...agent, canFork: false }, "u3", false), /cannot fork/);

  const fresh = await agyRewind(agent, "u1", false);
  assert.match(fresh.conversation, /^[0-9a-f-]{36}$/);
  assert.notEqual(fresh.conversation, "33333333-3333-3333-3333-333333333333");
  assert.equal(agent.state.acpSessionFor(fresh.conversation), "");
});

test("agyRewind removes outgoing loadoutDir on real fork and fresh rewind, never on dry run or failure", async () => {
  const makeAgent = (overrides = {}) => {
    const written = new Map();
    const removed = [];
    const logs = [];
    const agent = {
      sid: "11111111-1111-1111-1111-111111111111",
      cwd: "/repo",
      turns: {},
      busy: false,
      rewound: false,
      rewinding: false,
      canFork: true,
      acpSessionId: "acp-orig",
      loadoutDir: "/st/11111111-1111-1111-1111-111111111111.agy-loadout",
      o: { state: "/st/11111111-1111-1111-1111-111111111111.state.json" },
      state: new RunnerState(),
      transcript: { turns },
      log: (m) => logs.push(m),
      sdk: {
        writeFile: (p, t) => written.set(p, t),
        rename: (a, b) => { written.set(b, written.get(a)); written.delete(a); },
        bridgeFS: { rm: (p) => removed.push(p) },
      },
      ensureReady: async () => {},
      acp: { forkSession: async () => ({ sessionId: "22222222-2222-2222-2222-222222222222" }) },
      ...overrides,
    };
    return { agent, removed, logs };
  };

  // Dry run leaves loadoutDir untouched.
  const dryCase = makeAgent();
  await agyRewind(dryCase.agent, "u2", true);
  assert.deepEqual(dryCase.removed, []);

  // Real fork removes loadoutDir after seedForkState succeeds.
  const forkCase = makeAgent();
  const forkRes = await agyRewind(forkCase.agent, "u2", false);
  assert.equal(forkRes.conversation, "22222222-2222-2222-2222-222222222222");
  assert.deepEqual(forkCase.removed, [forkCase.agent.loadoutDir]);

  // Real fresh rewind removes loadoutDir before returning.
  const freshCase = makeAgent();
  const freshRes = await agyRewind(freshCase.agent, "u1", false);
  assert.match(freshRes.conversation, /^[0-9a-f-]{36}$/);
  assert.deepEqual(freshCase.removed, [freshCase.agent.loadoutDir]);

  // Failed fork leaves loadoutDir untouched.
  const failFork = makeAgent({ acp: { forkSession: async () => { throw new Error("fork failed"); } } });
  await assert.rejects(agyRewind(failFork.agent, "u2", false), /fork failed/);
  assert.deepEqual(failFork.removed, []);

  // An rm error is logged cleanly without aborting the committed fork.
  const rmErr = makeAgent();
  rmErr.agent.sdk.bridgeFS.rm = () => { throw new Error("EACCES"); };
  const okAfterRmErr = await agyRewind(rmErr.agent, "u2", false);
  assert.equal(okAfterRmErr.conversation, "22222222-2222-2222-2222-222222222222");
  assert.ok(rmErr.logs.some((l) => /EACCES/.test(l)));
});
