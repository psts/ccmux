import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { SubagentWatcher, brainDirOf } from "./acpsubagents.mjs";

function makeBrainFixture(t) {
  const home = mkdtempSync(join(tmpdir(), "ccmux-subagents-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const brain = brainDirOf(home, "conv-main");
  mkdirSync(join(brain, ".system_generated", "subagents"), { recursive: true });
  mkdirSync(join(brain, ".system_generated", "messages"), { recursive: true });
  return { home, brain };
}

function writeAt(path, content, ms) {
  writeFileSync(path, typeof content === "string" ? content : JSON.stringify(content));
  const sec = ms / 1000;
  utimesSync(path, sec, sec);
}

test("brainDirOf validates inputs and blocks path traversal", () => {
  assert.equal(brainDirOf("", "conv-1"), "");
  assert.equal(brainDirOf("/home/u", ""), "");
  assert.equal(brainDirOf("/home/u", ".."), "");
  assert.equal(brainDirOf("/home/u", "../other"), "");
  assert.equal(brainDirOf("/home/u", "conv-1"), "/home/u/.gemini/antigravity-cli/brain/conv-1");
});

test("SubagentWatcher binds subagents, marks them done on report message or kill, and skips old messages", (t) => {
  const { brain } = makeBrainFixture(t);
  const t0 = 1_800_000_000_000;
  const subDir = join(brain, ".system_generated", "subagents");
  const msgDir = join(brain, ".system_generated", "messages");

  // Pre-existing old message from an earlier turn must be skipped without blocking.
  writeAt(join(msgDir, "read.json"), { old: true }, t0 - 1000);
  writeAt(join(msgDir, "old-msg.json"), { sender: "sub-old", timestamp: new Date(t0 - 120_000).toISOString() }, t0 - 120_000);

  // Two subagents launched in the current turn.
  writeAt(join(subDir, "sub-1.json"), {
    conversationId: "sub-1",
    subagentDescriptor: { typeName: "code-reviewer", role: "Code Reviewer" },
    state: "SUBAGENT_STATE_ALIVE",
  }, t0 + 100);
  writeAt(join(subDir, "sub-2.json"), {
    conversationId: "sub-2",
    subagentDescriptor: { typeName: "security-reviewer", role: "Security Reviewer" },
    state: "SUBAGENT_STATE_ALIVE",
  }, t0 + 200);

  const w = new SubagentWatcher();
  const active = [
    { callID: "c1", role: "Code Reviewer", typeName: "code-reviewer", since: t0, convId: "" },
    { callID: "c2", role: "Security Reviewer", typeName: "security-reviewer", since: t0 + 50, convId: "" },
  ];

  // Neither has reported yet: both bind, neither is done.
  const first = w.scan(brain, active);
  assert.deepEqual(first.bound, [{ callID: "c1", convId: "sub-1" }, { callID: "c2", convId: "sub-2" }]);
  assert.deepEqual(first.done, []);
  active[0].convId = "sub-1";
  active[1].convId = "sub-2";

  // sub-1 sends its report (its subagent JSON still says SUBAGENT_STATE_ALIVE).
  writeAt(join(msgDir, "msg-1.json"), {
    id: "msg-1",
    sender: "sub-1",
    timestamp: new Date(t0 + 5000).toISOString(),
    content: "No findings.",
  }, t0 + 5000);
  assert.deepEqual(w.scan(brain, active), { bound: [], done: ["c1"] });

  // sub-2 is killed without sending a message.
  writeAt(join(subDir, "sub-2.json"), {
    conversationId: "sub-2",
    subagentDescriptor: { typeName: "security-reviewer", role: "Security Reviewer" },
    state: "SUBAGENT_STATE_KILLED",
  }, t0 + 6000);
  assert.deepEqual(w.scan(brain, [active[1]]), { bound: [], done: ["c2"] });
});

test("SubagentWatcher handles follow-up wakes, partial JSON writes, and missing brain dirs", (t) => {
  const { brain } = makeBrainFixture(t);
  const t0 = 1_800_000_000_000;
  const subDir = join(brain, ".system_generated", "subagents");
  const msgDir = join(brain, ".system_generated", "messages");
  writeAt(join(subDir, "sub-1.json"), {
    conversationId: "sub-1",
    subagentDescriptor: { typeName: "code-reviewer", role: "Reviewer" },
    state: "SUBAGENT_STATE_ALIVE",
  }, t0);
  writeAt(join(msgDir, "msg-1.json"), { sender: "sub-1", timestamp: new Date(t0 + 1000).toISOString() }, t0 + 1000);

  const w = new SubagentWatcher();
  // Missing folder returns empty cleanly.
  assert.deepEqual(w.scan(join(brain, "does-not-exist"), [{ callID: "c1", role: "Reviewer", typeName: "code-reviewer", since: t0, convId: "" }]), { bound: [], done: [] });

  // First report completes c1.
  assert.deepEqual(w.scan(brain, [{ callID: "c1", role: "Reviewer", typeName: "code-reviewer", since: t0, convId: "sub-1" }]).done, ["c1"]);

  // Parent wakes sub-1 again at t0 + 5000; old msg-1 (t0 + 1000) must NOT mark the follow-up done.
  const followUp = [{ callID: "sub:sub-1", role: "Reviewer", typeName: "code-reviewer", since: t0 + 5000, convId: "sub-1" }];
  assert.deepEqual(w.scan(brain, followUp).done, []);

  // Partial/corrupt JSON mid-write is retried once valid.
  const m2 = join(msgDir, "msg-2.json");
  writeAt(m2, "{partial", t0 + 6000);
  assert.deepEqual(w.scan(brain, followUp).done, []);
  writeAt(m2, { sender: "sub-1", timestamp: new Date(t0 + 6500).toISOString() }, t0 + 6500);
  assert.deepEqual(w.scan(brain, followUp).done, ["sub:sub-1"]);
});
