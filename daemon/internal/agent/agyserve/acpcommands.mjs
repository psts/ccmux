// Stopping one command of an Antigravity session (Stop on its row in the
// tray). ACP has no word for it: session/cancel ends the whole turn and
// every command with it, and manage_task is the agent's own tool. So ccmux
// ends the command's processes itself, and agy takes it from there.
//
// Seen live on agy 1.5.25, 2026-12-08 (a scratch `agy acp`, and serve.mjs on
// a scratch socket):
// - agy runs a run_command as `bash -c <CommandLine>`: a child of the
//   `agy acp` process, leading a process group of its own (pgid = its pid).
// - SIGTERM to that group from outside: agy sends tool_call_update "failed"
//   for the command ("Command was terminated by signal or canceled",
//   exit_code -1), which takes it out of the tray, and a turn that only
//   waited on it returns.
//
// The match is exact or it is refused: only a child of this session's own
// agy, whose arguments are a shell, -c and the command's whole line, and
// which leads its own group. A wrong guess here would kill something else.
import { readdirSync, readFileSync } from "node:fs";

// procFS reads Linux's /proc. Anything else has none: the tray offers no
// Stop there (AgyAgent says stoppable only on linux).
export function procFS(root = "/proc") {
  return {
    pids: () => readdirSync(root).filter((n) => /^\d+$/.test(n)).map(Number),
    stat: (pid) => readFileSync(`${root}/${pid}/stat`, "utf8"),
    cmdline: (pid) => readFileSync(`${root}/${pid}/cmdline`, "utf8"),
  };
}

// parseStat reads the fields of /proc/<pid>/stat that say whose child a
// process is, which group it is in and when it started. The name (field 2)
// is in brackets and may hold spaces and brackets itself, so the rest is
// counted from the last ")".
export function parseStat(text) {
  const rest = String(text).slice(String(text).lastIndexOf(")") + 2).split(" ");
  // rest[0] is field 3 (state): ppid is field 4, pgrp 5, starttime 22.
  return { ppid: Number(rest[1]), pgrp: Number(rest[2]), start: Number(rest[19]) };
}

// runs is a process as {pid, start} when it is agy's own child, leads its
// own group and runs exactly this line; null for every other one, and for
// one that is gone or cannot be read (it ended meanwhile).
function runs(pid, agyPid, line, fs) {
  try {
    const stat = parseStat(fs.stat(pid));
    if (stat.ppid !== agyPid || stat.pgrp !== pid) return null;
    const argv = fs.cmdline(pid).split("\0");
    if (argv[argv.length - 1] === "") argv.pop();
    return argv.length === 3 && argv[1] === "-c" && argv[2] === line ? { pid, start: stat.start } : null;
  } catch {
    return null;
  }
}

// countCommands returns how many child processes of agyPid are currently
// running line (same exact match as findCommand). Returns 0 when agyPid or
// line is missing or /proc cannot be read.
export function countCommands({ agyPid, line, fs }) {
  if (!agyPid || !line || !fs) return 0;
  try {
    return fs.pids().reduce((n, pid) => n + (runs(pid, agyPid, line, fs) ? 1 : 0), 0);
  } catch {
    return 0;
  }
}

// findCommand is the process group to end for one running command, as
// {pid}, or {refuse: why} when it cannot be told for sure.
//   agyPid: this session's `agy acp` process
//   line: the command's whole CommandLine
//   index, count: which of the count running commands with that same line
//   this is, oldest first (two alike are told apart by when they started)
export function findCommand({ agyPid, line, index, count, fs }) {
  if (!agyPid) return { refuse: "this session's agy is not running, so there is no command to stop" };
  if (!line) return { refuse: "ccmux does not know this command's line, so it cannot find its process" };
  let found;
  try {
    found = fs.pids().map((pid) => runs(pid, agyPid, line, fs)).filter(Boolean);
  } catch (err) {
    return { refuse: `ccmux could not look for the command's process (${err && err.message ? err.message : err})` };
  }
  if (!found.length) return { refuse: "the command's process is gone: it may have just ended" };
  if (found.length !== count) {
    return { refuse: `ccmux found ${found.length} process${found.length === 1 ? "" : "es"} running this command where it expected ${count}, so it stopped nothing. Stop ends the whole turn.` };
  }
  found.sort((a, b) => a.start - b.start || a.pid - b.pid);
  return { pid: found[index].pid };
}
