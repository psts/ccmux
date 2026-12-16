import { test } from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { countCommands, findCommand, parseStat, procFS } from "./acpcommands.mjs";
import { LiveTasks } from "./acptasks.mjs";
import { toolNameOf } from "./acptranslate.mjs";

// stat is a /proc/<pid>/stat line with the fields findCommand reads.
const stat = (pid, name, ppid, pgrp, start) =>
  `${pid} (${name}) S ${ppid} ${pgrp} ${pgrp} 0 -1 4194304 100 0 0 0 1 2 0 0 20 0 1 0 ${start} 1000 200 18446744073709551615`;

function fakeProc(procs) {
  return {
    pids: () => Object.keys(procs).map(Number),
    stat: (pid) => { if (!procs[pid]) throw new Error("ESRCH"); return stat(pid, procs[pid].name || "bash", procs[pid].ppid, procs[pid].pgrp ?? pid, procs[pid].start || 0); },
    cmdline: (pid) => { if (procs[pid].unreadable) throw new Error("EACCES"); return procs[pid].argv.join("\0") + "\0"; },
  };
}

const AGY = 500;
const line = "ssh gpu 'while true; do sleep 60; done'";
const cmd = (over = {}) => ({ ppid: AGY, argv: ["bash", "-c", line], ...over });

test("parseStat reads parent, group and start, whatever the process is called", () => {
  assert.deepEqual(parseStat(stat(7, "bash", 500, 7, 1234)), { ppid: 500, pgrp: 7, start: 1234 });
  assert.deepEqual(parseStat(stat(7, "a) b (c", 500, 7, 1234)), { ppid: 500, pgrp: 7, start: 1234 }, "a name with brackets and spaces");
});

test("a command's process is agy's own child, leading its group, running exactly that line", () => {
  const fs = fakeProc({
    1: { ppid: 0, argv: ["init"] },
    500: { ppid: 1, argv: ["agy", "acp"] },
    600: cmd({ start: 50 }),
    601: { ppid: 600, pgrp: 600, argv: ["ssh", "gpu", "while true; do sleep 60; done"] },
    700: { ppid: 999, argv: ["bash", "-c", line] }, // another session's agy runs the same line
    701: cmd({ pgrp: 500 }), // not leading a group of its own
    702: cmd({ argv: ["bash", "-c", line + " "] }),
    703: cmd({ argv: ["bash", "-lc", line] }),
    704: cmd({ argv: ["bash", "-c", line, "extra"] }),
    705: cmd({ unreadable: true }),
  });
  assert.deepEqual(findCommand({ agyPid: AGY, line, index: 0, count: 1, fs }), { pid: 600 });
  assert.deepEqual(findCommand({ agyPid: AGY, line: "sh -c other", index: 0, count: 1, fs }), { refuse: "the command's process is gone: it may have just ended" });
  assert.equal(countCommands({ agyPid: AGY, line, fs }), 1);
  assert.equal(countCommands({ agyPid: AGY, line: "sh -c other", fs }), 0);
  assert.equal(countCommands({ agyPid: 0, line, fs }), 0);
  assert.equal(countCommands({ agyPid: AGY, line: "", fs }), 0);
  assert.equal(countCommands({ agyPid: AGY, line, fs: { pids: () => { throw new Error("ENOENT"); } } }), 0);
});

test("two commands alike are told apart by when they started; a count that does not fit stops nothing", () => {
  const fs = fakeProc({ 600: cmd({ start: 90 }), 610: cmd({ start: 40 }), 620: cmd({ argv: ["bash", "-c", "other"] }) });
  assert.deepEqual(findCommand({ agyPid: AGY, line, index: 0, count: 2, fs }), { pid: 610 }, "the older task is the older process");
  assert.deepEqual(findCommand({ agyPid: AGY, line, index: 1, count: 2, fs }), { pid: 600 });
  assert.match(findCommand({ agyPid: AGY, line, index: 0, count: 1, fs }).refuse, /found 2 processes running this command where it expected 1, so it stopped nothing/);
  assert.match(findCommand({ agyPid: AGY, line, index: 0, count: 3, fs }).refuse, /found 2 processes .* expected 3/);
});

test("nothing is guessed without agy's pid, the command's line, or a readable /proc", () => {
  const fs = fakeProc({ 600: cmd() });
  assert.match(findCommand({ agyPid: 0, line, index: 0, count: 1, fs }).refuse, /agy is not running/);
  assert.match(findCommand({ agyPid: AGY, line: "", index: 0, count: 1, fs }).refuse, /does not know this command's line/);
  const none = { pids: () => { throw new Error("ENOENT: /proc"); } };
  assert.match(findCommand({ agyPid: AGY, line, index: 0, count: 1, fs: none }).refuse, /could not look for the command's process \(ENOENT: \/proc\)/);
});

test("on Linux the real /proc finds a real `bash -c` child of this process, and its group can be ended", { skip: process.platform !== "linux" }, async () => {
  const real = "sleep 61; echo ccmux-acpcommands-test";
  const child = spawn("bash", ["-c", real], { detached: true, stdio: "ignore" });
  try {
    await new Promise((r) => setTimeout(r, 100));
    const found = findCommand({ agyPid: process.pid, line: real, index: 0, count: 1, fs: procFS() });
    assert.deepEqual(found, { pid: child.pid });
    const gone = new Promise((r) => child.on("exit", (code, signal) => r(signal)));
    process.kill(-found.pid, "SIGTERM");
    assert.equal(await gone, "SIGTERM");
    await new Promise((r) => setTimeout(r, 50));
    assert.match(findCommand({ agyPid: process.pid, line: real, index: 0, count: 1, fs: procFS() }).refuse, /process is gone/);
  } finally {
    try { process.kill(-child.pid, "SIGKILL"); } catch {}
  }
});

const run = (id, status, CommandLine) => ({
  sessionUpdate: status === "in_progress" ? "tool_call" : "tool_call_update", toolCallId: id, name: "run_command", kind: "execute", status,
  rawInput: { CommandLine, WaitMsBeforeAsync: 2000 },
});

test("LiveTasks says which running command a task is: its whole line, and its place among those alike", () => {
  let clock = 10;
  const tasks = new LiveTasks(() => clock++, { stoppable: true });
  tasks.observe(run("c1", "in_progress", "npm test\n# second line"), toolNameOf);
  tasks.observe(run("c2", "in_progress", "sleep 5"), toolNameOf);
  tasks.observe(run("c3", "in_progress", "npm test\n# second line"), toolNameOf);
  tasks.observe({ sessionUpdate: "tool_call", toolCallId: "c4", name: "invoke_subagent", status: "in_progress", rawInput: { Role: "Lister" } }, toolNameOf);
  assert.deepEqual(tasks.list().map((t) => [t.id, t.stoppable]), [["agy-c1", true], ["agy-c2", true], ["agy-c3", true], ["agy-c4", false]]);
  assert.deepEqual(tasks.commandOf("agy-c1"), { line: "npm test\n# second line", index: 0, count: 2 });
  assert.deepEqual(tasks.commandOf("agy-c3"), { line: "npm test\n# second line", index: 1, count: 2 });
  assert.deepEqual(tasks.commandOf("agy-c2"), { line: "sleep 5", index: 0, count: 1 });
  assert.equal(tasks.commandOf("agy-c4"), null, "a sub-agent is no command");
  assert.equal(tasks.commandOf("agy-nope"), null);
  tasks.observe(run("c1", "completed", "npm test\n# second line"), toolNameOf);
  assert.deepEqual(tasks.commandOf("agy-c3"), { line: "npm test\n# second line", index: 0, count: 1 }, "the first one ended");
  tasks.clear();
  assert.equal(tasks.commandOf("agy-c3"), null);
  const noProc = new LiveTasks(() => 1);
  noProc.observe(run("c1", "in_progress", "sleep 5"), toolNameOf);
  assert.equal(noProc.list()[0].stoppable, false, "a host with no /proc offers no Stop");
});
