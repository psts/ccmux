// node --test shellmode.test.mjs — a person's "! command": how it runs (a
// real /bin/sh), what Claude is handed with the next prompt, how a stored
// prompt is read back, and what the runner keeps between the two.
import { test } from "node:test";
import assert from "node:assert/strict";
import { runShell, heldText, withHeld, splitHeld, shellRun, showHeld } from "./shellmode.mjs";
import { RunnerState } from "./runnerstate.mjs";
import { RichTranscript } from "./richtranscript.mjs";

const env = { ...process.env, SHELL: "/bin/sh" };

test("a command runs in the folder it is given and answers its output and exit code", async () => {
  const r = await runShell("pwd; echo oops >&2; exit 3", { cwd: "/tmp", env });
  assert.equal(r.stdout, "/tmp\n");
  assert.equal(r.stderr, "oops\n");
  assert.equal(r.code, 3);
});

test("a command that runs too long is stopped with everything it started, and says so", async () => {
  const t0 = Date.now();
  const r = await runShell("sleep 30 & sleep 30; echo never", { cwd: "/tmp", env, timeoutMs: 300 });
  assert.ok(Date.now() - t0 < 5000, "it did not wait for the command");
  assert.equal(r.stdout, "");
  assert.match(r.stderr, /\[ccmux: stopped after 0 s\]$/);
  assert.notEqual(r.code, 0);
});

test("a huge output is cut while it is read, and the cut is said", async () => {
  const r = await runShell("yes | head -c 200000", { cwd: "/tmp", env, cap: 1000 });
  assert.ok(r.stdout.startsWith("y\ny\n"));
  assert.match(r.stdout, /\n\[ccmux: output cut at 1000 characters, 199000 more not kept\]$/);
  assert.equal(r.code, 0);
});

test("a command left running in the background does not hold the answer", async () => {
  const t0 = Date.now();
  const r = await runShell("sleep 5 & echo started", { cwd: "/tmp", env });
  assert.equal(r.stdout, "started\n");
  assert.ok(Date.now() - t0 < 3000, "answered when the shell exited");
});

test("a shell that does not start is an answer, not a crash", async () => {
  const r = await runShell("true", { cwd: "/no/such/folder", env });
  assert.equal(r.code, -1);
  assert.match(r.stderr, /ccmux: the shell did not start/);
});

test("Claude gets Claude Code's bash-mode tags before the person's words, and they read back as they were", () => {
  const held = [
    { command: "git status", stdout: "clean\n", stderr: "", code: 0 },
    { command: "cat x", stdout: "has </bash-stdout> in it", stderr: "no x", code: 1 },
  ];
  assert.equal(heldText(held[0]), "<bash-input>git status</bash-input>\n<bash-stdout>clean\n</bash-stdout><bash-stderr></bash-stderr>");
  const text = withHeld(held, "what changed?");
  assert.ok(text.endsWith("<bash-exit-code>1</bash-exit-code>\n\nwhat changed?"));
  assert.equal(withHeld([], "hi"), "hi");
  const back = splitHeld(text);
  assert.equal(back.rest, "what changed?");
  assert.deepEqual(back.shells, held);
});

test("only the start of a message is read as shell results", () => {
  assert.deepEqual(splitHeld("see <bash-input>ls</bash-input> here"), { shells: [], rest: "see <bash-input>ls</bash-input> here" });
  // Claude Code's terminal writes the output as a message of its own.
  assert.deepEqual(splitHeld("<bash-stdout>hi</bash-stdout><bash-stderr></bash-stderr>").shells, [{ command: "", stdout: "hi", stderr: "", code: 0 }]);
});

// fakeAgent is what shellRun and showHeld read of the agent.
function fakeAgent(sid = "c1") {
  const a = {
    turns: {}, rewound: false, cwd: "/tmp", sid, shells: 0, sdk: { env }, state: new RunnerState(),
    transcript: new RichTranscript(sid), events: [], persisted: 0, logged: [],
    emit(evs) { a.events.push(...evs); }, persist() { a.persisted++; }, log(l) { a.logged.push(l); },
  };
  return a;
}

test("a run shows on the page as it starts and as it ends, beside the conversation, and is held for the next prompt", async () => {
  const a = fakeAgent();
  const out = await shellRun(a, "echo shell-ok");
  assert.deepEqual(out, { stdout: "shell-ok\n", stderr: "", code: 0 });
  const parts = a.events.filter((e) => e.type === "message.part.updated").map((e) => e.properties.part);
  assert.equal(parts.length, 2);
  assert.equal(parts[0].running, true);
  assert.equal(parts[1].running, undefined);
  assert.equal(parts[1].stdout, "shell-ok\n");
  assert.equal(parts[0].id, parts[1].id, "the same entry, updated");
  assert.equal(a.events[0].properties.info.role, "note", "it starts no turn");
  assert.equal(a.state.heldFor("c1").length, 1);
  assert.equal(a.persisted, 1);
  assert.equal(a.shells, 0);
});

test("a run is refused while another runs, after going back, and outside a runner", async () => {
  const a = fakeAgent();
  const first = shellRun(a, "sleep 0.2");
  await assert.rejects(shellRun(a, "true"), (e) => e.refused && /still running/.test(e.message));
  await first;
  a.rewound = true;
  await assert.rejects(shellRun(a, "true"), (e) => e.refused);
  await assert.rejects(shellRun({ ...fakeAgent(), turns: null }, "true"), (e) => e.refused);
});

test("held results come back on the page after a restart, and belong to their conversation only", () => {
  const st = new RunnerState();
  st.hold("c1", { id: "sh_1", command: "ls", stdout: "a\n", stderr: "", code: 0 });
  const restarted = new RunnerState(JSON.parse(JSON.stringify(st)));
  const a = { ...fakeAgent(), state: restarted };
  showHeld(a);
  assert.equal(a.transcript.messages().length, 1);
  assert.equal(a.transcript.messages()[0].parts[0].command, "ls");
  assert.deepEqual(restarted.heldFor("c2"), [], "a clean start's new conversation holds nothing");
  restarted.hold("c2", { id: "sh_2", command: "pwd" });
  assert.deepEqual(restarted.heldFor("c1"), [], "the old conversation's result was dropped");
  assert.equal(restarted.takeHeld("c2").length, 1);
  assert.equal(JSON.parse(JSON.stringify(restarted)).held, undefined, "nothing held, nothing written");
});
