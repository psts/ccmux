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
  let persisted = 0;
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
    sdk: { writeFile: () => {}, rename: () => {} },
    persist: () => { persisted++; },
    ensureReady: async () => {},
    acp: { forkSession: async () => ({ sessionId: "33333333-3333-3333-3333-333333333333" }) },
  };
  const walled = await agyRewind(agent, "u3", false);
  assert.equal(walled.conversation, "33333333-3333-3333-3333-333333333333");
  assert.equal(persisted, 1);
  assert.equal(agent.state.acpSessionFor("33333333-3333-3333-3333-333333333333"), "33333333-3333-3333-3333-333333333333");

  agent.rewound = false;
  const fresh = await agyRewind(agent, "u1", false);
  assert.match(fresh.conversation, /^[0-9a-f-]{36}$/);
  assert.notEqual(fresh.conversation, "33333333-3333-3333-3333-333333333333");
  assert.equal(agent.state.acpSessionFor(fresh.conversation), "");
});
