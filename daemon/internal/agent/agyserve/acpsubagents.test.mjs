import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { SPAWN_SKEW_MS, SubagentWatcher, brainDirOf } from "./acpsubagents.mjs";

function makeBrainFixture(t, convId = "conv-main") {
  const home = mkdtempSync(join(tmpdir(), "ccmux-subagents-"));
  t.after(() => rmSync(home, { recursive: true, force: true }));
  const brain = brainDirOf(home, convId);
  mkdirSync(join(brain, ".system_generated", "subagents"), { recursive: true });
  mkdirSync(join(brain, ".system_generated", "messages"), { recursive: true });
  return { home, brain, subDir: join(brain, ".system_generated", "subagents"), msgDir: join(brain, ".system_generated", "messages") };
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

test("SubagentWatcher binds subagents, marks them done on report or kill, and never re-binds claimed ids", (t) => {
  const { brain, subDir, msgDir } = makeBrainFixture(t);
  const t0 = 1_800_000_000_000;
  writeAt(join(msgDir, "read.json"), { old: true }, t0 - 1000);
  writeAt(join(msgDir, "old-msg.json"), { sender: "sub-old", timestamp: new Date(t0 - 120_000).toISOString() }, t0 - 120_000);
  writeAt(join(subDir, "sub-1.json"), { conversationId: "sub-1", subagentDescriptor: { typeName: "code-reviewer", role: "Code Reviewer" }, state: "SUBAGENT_STATE_ALIVE" }, t0 + 100);
  writeAt(join(subDir, "sub-2.json"), { conversationId: "sub-2", subagentDescriptor: { typeName: "security-reviewer", role: "Security Reviewer" }, state: "SUBAGENT_STATE_ALIVE" }, t0 + 200);

  const w = new SubagentWatcher();
  const active = [
    { callID: "c1", role: "Code Reviewer", typeName: "code-reviewer", since: t0, convId: "" },
    { callID: "c2", role: "Security Reviewer", typeName: "security-reviewer", since: t0 + 50, convId: "" },
  ];
  const first = w.scan(brain, active);
  assert.deepEqual(first.bound, [{ callID: "c1", convId: "sub-1" }, { callID: "c2", convId: "sub-2" }]);
  assert.deepEqual(first.done, []);
  active[0].convId = "sub-1";
  active[1].convId = "sub-2";

  writeAt(join(msgDir, "msg-1.json"), { sender: "sub-1", timestamp: new Date(t0 + 5000).toISOString(), content: "No findings." }, t0 + 5000);
  assert.deepEqual(w.scan(brain, active), { bound: [], done: ["c1"] });

  writeAt(join(subDir, "sub-2.json"), { conversationId: "sub-2", subagentDescriptor: { typeName: "security-reviewer", role: "Security Reviewer" }, state: "SUBAGENT_STATE_KILLED" }, t0 + 6000);
  assert.deepEqual(w.scan(brain, [active[1]]), { bound: [], done: ["c2"] });

  // A new invoke_subagent with the same role/type right after kill must NOT re-bind to claimed sub-1 or killed sub-2.
  const newCall = [{ callID: "c3", role: "Security Reviewer", typeName: "security-reviewer", since: t0 + 6500, convId: "" }];
  assert.deepEqual(w.scan(brain, newCall), { bound: [], done: [] });
});

test("SubagentWatcher enforces SPAWN_SKEW_MS, duplicate 1-to-1 binding, and matchScore tiers", (t) => {
  const { brain, subDir } = makeBrainFixture(t);
  const t0 = 1_800_000_000_000;
  // Stale candidate from before since - SPAWN_SKEW_MS must be ignored.
  writeAt(join(subDir, "stale.json"), { conversationId: "stale", subagentDescriptor: { typeName: "rev", role: "Worker" }, state: "SUBAGENT_STATE_ALIVE" }, t0 - SPAWN_SKEW_MS - 5000);
  // Two identical-role candidates for 1-to-1 binding.
  writeAt(join(subDir, "dup-a.json"), { conversationId: "dup-a", subagentDescriptor: { typeName: "rev", role: "Worker" }, state: "SUBAGENT_STATE_ALIVE" }, t0 + 100);
  writeAt(join(subDir, "dup-b.json"), { conversationId: "dup-b", subagentDescriptor: { typeName: "rev", role: "Worker" }, state: "SUBAGENT_STATE_ALIVE" }, t0 + 200);
  // Score 3 (exact role+type) beats score 2 (role only) even when score 2 is closer in time.
  writeAt(join(subDir, "role-only.json"), { conversationId: "role-only", subagentDescriptor: { typeName: "other", role: "Audit" }, state: "SUBAGENT_STATE_ALIVE" }, t0 + 10);
  writeAt(join(subDir, "exact.json"), { conversationId: "exact", subagentDescriptor: { typeName: "sec", role: "Audit" }, state: "SUBAGENT_STATE_ALIVE" }, t0 + 500);
  // Type-only candidate (score 1 when entry.role is empty), and role mismatch (score 0).
  writeAt(join(subDir, "type-hit.json"), { conversationId: "type-hit", subagentDescriptor: { typeName: "research", role: "Explorer" }, state: "SUBAGENT_STATE_ALIVE" }, t0 + 300);

  const w = new SubagentWatcher();
  const res = w.scan(brain, [
    { callID: "d1", role: "Worker", typeName: "rev", since: t0, convId: "" },
    { callID: "d2", role: "Worker", typeName: "rev", since: t0 + 150, convId: "" },
    { callID: "e1", role: "Audit", typeName: "sec", since: t0, convId: "" },
    { callID: "t1", role: "", typeName: "research", since: t0, convId: "" },
    { callID: "miss", role: "Different", typeName: "research", since: t0, convId: "" },
  ]);
  assert.deepEqual(res.bound, [
    { callID: "d1", convId: "dup-a" },
    { callID: "d2", convId: "dup-b" },
    { callID: "e1", convId: "exact" },
    { callID: "t1", convId: "type-hit" },
  ]);
});

test("SubagentWatcher handles follow-up wakes, mid-write JSON retry, corrupt/IO error logging once, and brainDir switch", (t) => {
  const { home, brain, subDir, msgDir } = makeBrainFixture(t);
  const t0 = 1_800_000_000_000;
  writeAt(join(subDir, "sub-1.json"), { conversationId: "sub-1", subagentDescriptor: { typeName: "rev", role: "Reviewer" }, state: "SUBAGENT_STATE_ALIVE" }, t0);
  writeAt(join(msgDir, "m1.json"), { sender: "sub-1", timestamp: new Date(t0 + 1000).toISOString() }, t0 + 1000);

  const logs = [];
  const w = new SubagentWatcher(null, { log: (m) => logs.push(m) });
  assert.deepEqual(w.scan(brain, [{ callID: "c1", role: "Reviewer", typeName: "rev", since: t0, convId: "sub-1" }]).done, ["c1"]);

  // Follow-up wake at t0 + 5000 ignores old m1 (t0 + 1000).
  const followUp = [{ callID: "sub:sub-1", role: "Reviewer", typeName: "rev", since: t0 + 5000, convId: "sub-1" }];
  assert.deepEqual(w.scan(brain, followUp).done, []);

  // Corrupt JSON retries silently once, then logs once on the second failure and stops re-parsing.
  const bad = join(msgDir, "bad.json");
  writeAt(bad, "{corrupt", t0 + 6000);
  assert.deepEqual(w.scan(brain, followUp).done, []);
  assert.equal(logs.length, 0);
  assert.deepEqual(w.scan(brain, followUp).done, []);
  assert.equal(logs.length, 1);
  assert.ok(logs[0].includes("invalid JSON"));
  assert.deepEqual(w.scan(brain, followUp).done, []);
  assert.equal(logs.length, 1, "persistent corrupt JSON logs only once");

  // Message without timestamp falls back to mtimeMs.
  writeAt(join(msgDir, "m2.json"), { sender: "sub-1" }, t0 + 7000);
  assert.deepEqual(w.scan(brain, followUp).done, ["sub:sub-1"]);

  // Switching brainDir resets populated caches cleanly.
  const other = brainDirOf(home, "conv-other");
  assert.deepEqual(w.scan(other, [{ callID: "c9", role: "Reviewer", typeName: "rev", since: t0, convId: "sub-1" }]).done, []);

  // Non-ENOENT filesystem error logs once via injected fs.
  const fsLogs = [];
  const eacces = Object.assign(new Error("permission denied"), { code: "EACCES" });
  const wErr = new SubagentWatcher({ readdir: () => { throw eacces; }, stat: () => null, readFile: () => "" }, { log: (m) => fsLogs.push(m) });
  wErr.scan(brain, followUp);
  wErr.scan(brain, followUp);
  assert.equal(fsLogs.length, 2, "logs readdir failure once per dir (subagents + messages), not on repeat polls");
});

test("SubagentWatcher preserves createdMs across rewrites and recovers mid-write or updated corrupt JSON", (t) => {
  const { brain, subDir, msgDir } = makeBrainFixture(t);
  const t0 = 1_800_000_000_000;
  // 1. Unclaimed subagent seen at t0, rewritten as killed much later: createdMs must stay t0 so a new call does not bind it.
  writeAt(join(subDir, "old-unclaimed.json"), { conversationId: "old-unclaimed", subagentDescriptor: { typeName: "rev", role: "Worker" }, state: "SUBAGENT_STATE_ALIVE" }, t0);
  const w = new SubagentWatcher();
  w.scan(brain, [{ callID: "probe", role: "Other", typeName: "other", since: t0, convId: "" }]);
  const later = t0 + SPAWN_SKEW_MS + 5000;
  writeAt(join(subDir, "old-unclaimed.json"), { conversationId: "old-unclaimed", subagentDescriptor: { typeName: "rev", role: "Worker" }, state: "SUBAGENT_STATE_KILLED" }, later);
  assert.deepEqual(w.scan(brain, [{ callID: "c-new", role: "Worker", typeName: "rev", since: later + 500, convId: "" }]), { bound: [], done: [] });

  // 2. Corrupt message JSON fails twice at mtime1 (logs once, stops reading), then recovers when mtime advances to mtime2.
  const logs = [];
  let msgReads = 0;
  const baseFS = { readdir: (d) => w.fs.readdir(d), stat: (p) => w.fs.stat(p), readFile: (p) => { if (p.includes("m-rec.json")) msgReads++; return w.fs.readFile(p); } };
  const w2 = new SubagentWatcher(baseFS, { log: (m) => logs.push(m) });
  writeAt(join(subDir, "sub-r.json"), { conversationId: "sub-r", subagentDescriptor: { typeName: "rev", role: "Rec" }, state: "SUBAGENT_STATE_ALIVE" }, later);
  const recMsg = join(msgDir, "m-rec.json");
  writeAt(recMsg, "{partial", later + 100);
  const act = [{ callID: "cr", role: "Rec", typeName: "rev", since: later, convId: "sub-r" }];
  assert.deepEqual(w2.scan(brain, act).done, []);
  assert.deepEqual(w2.scan(brain, act).done, []);
  assert.equal(logs.length, 1);
  assert.equal(msgReads, 2);
  assert.deepEqual(w2.scan(brain, act).done, []);
  assert.equal(msgReads, 2, "unchanged corrupt mtime does not re-read");
  writeAt(recMsg, { sender: "sub-r", timestamp: new Date(later + 200).toISOString() }, later + 200);
  assert.deepEqual(w2.scan(brain, act).done, ["cr"], "recovers once mtime advances with valid JSON");
});
