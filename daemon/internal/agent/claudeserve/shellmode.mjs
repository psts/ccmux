// A person's "! command" on the thread page, as Claude Code's own bash mode
// does it: the command runs in the session's folder with the login shell,
// inside this runner's own process (so a walled session's walls, caps and
// environment hold for it), the page sees it at once, and Claude sees it
// only with the person's next message (no turn starts, nothing is spent).
// Claude Code's SDK path does not run "!" itself: "!echo hi" reaches the
// model as plain text (tried 2026-12-05 on Claude Code 2.1.332).
//
// It asks no permission: it is the person typing, as in Claude Code. It is
// not one of Claude's tools, so a thread member's read-only fence and Claude
// Code's own shell sandbox (shellbox.mjs) do not judge it; the unit's walls do.
//
// What a function here reads from the agent: turns, rewound, cwd, sid,
// shells, sdk.env, sdk.spawn, state, transcript, emit(), persist(), log().
import { spawn as nodeSpawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { refusal } from "./rewind.mjs";

export const SHELL_TIMEOUT_MS = 120_000;
export const OUTPUT_CAP = 30_000; // characters kept of each of stdout and stderr
const EXIT_GRACE_MS = 250; // output still in the pipes when the shell has exited

// runShell runs command and settles with {stdout, stderr, code}. Output is
// capped while it is read (a "! yes" never fills the memory), and a cut or
// a timeout is said at the end of the output, where both the person and
// Claude read it. It settles when the shell has exited: a command it left
// running in the background ("! server &") holds the pipes open, and is
// not waited for. On a timeout the command's whole process group is killed.
export function runShell(command, o = {}) {
  const spawn = o.spawn || nodeSpawn;
  const cap = o.cap || OUTPUT_CAP;
  const env = o.env || process.env;
  const shell = env.SHELL || "/bin/bash";
  return new Promise((resolve) => {
    const out = { stdout: capped(cap), stderr: capped(cap) };
    let timedOut = false;
    let done = false;
    let child;
    try {
      child = spawn(shell, ["-lc", command], { cwd: o.cwd, env, stdio: ["ignore", "pipe", "pipe"], detached: true });
    } catch (err) {
      resolve({ stdout: "", stderr: "ccmux: the shell did not start: " + (err && err.message ? err.message : String(err)), code: -1 });
      return;
    }
    child.stdout.setEncoding("utf8");
    child.stderr.setEncoding("utf8");
    child.stdout.on("data", (d) => out.stdout.add(d));
    child.stderr.on("data", (d) => out.stderr.add(d));
    const timer = setTimeout(() => {
      timedOut = true;
      killGroup(child);
    }, o.timeoutMs || SHELL_TIMEOUT_MS);
    const finish = (code) => {
      if (done) return;
      done = true;
      clearTimeout(timer);
      child.stdout.destroy();
      child.stderr.destroy();
      let stderr = out.stderr.text(cap);
      if (timedOut) stderr = said(stderr, `[ccmux: stopped after ${Math.round((o.timeoutMs || SHELL_TIMEOUT_MS) / 1000)} s]`);
      resolve({ stdout: out.stdout.text(cap), stderr, code: typeof code === "number" ? code : -1 });
    };
    let exitCode = null;
    child.on("error", (err) => {
      out.stderr.add("ccmux: the shell did not start: " + (err && err.message ? err.message : String(err)));
      finish(-1);
    });
    child.on("exit", (code) => {
      exitCode = code;
      setTimeout(() => finish(exitCode), EXIT_GRACE_MS);
    });
    child.on("close", () => finish(exitCode));
  });
}

// killGroup ends the command and everything it started: it leads its own
// process group (detached). A pid that is not there (it never started) is
// left alone, since kill(-0) would hit the runner's own group.
function killGroup(child) {
  if (!child || !child.pid) return;
  try {
    process.kill(-child.pid, "SIGKILL");
  } catch (_) {
    try { child.kill("SIGKILL"); } catch (__) { /* already gone */ }
  }
}

// capped keeps the first cap characters of a stream and counts the rest.
function capped(cap) {
  let text = "";
  let dropped = 0;
  return {
    add(d) {
      const room = cap - text.length;
      if (room > 0) text += d.slice(0, room);
      dropped += Math.max(0, d.length - Math.max(room, 0));
    },
    text() {
      return dropped ? said(text, `[ccmux: output cut at ${cap} characters, ${dropped} more not kept]`) : text;
    },
  };
}

const said = (text, line) => (text && !text.endsWith("\n") ? text + "\n" : text) + line;

// --- what Claude is handed with the next message ---

// A closing tag inside a command or its output would end the block early
// when it is read back; it is written with a backslash and read back as it
// was.
const closing = /<\/(bash-[a-z-]+)>/g;
const guard = (text) => String(text || "").replace(closing, "<\\/$1>");
const unguard = (text) => text.replace(/<\\\/(bash-[a-z-]+)>/g, "</$1>");

// heldText is one result in Claude Code's own bash-mode form, the tags the
// SDK knows: bash-input, bash-stdout, bash-stderr (and bash-exit-code when
// it failed).
export function heldText(r) {
  let text = `<bash-input>${guard(r.command)}</bash-input>\n<bash-stdout>${guard(r.stdout)}</bash-stdout><bash-stderr>${guard(r.stderr)}</bash-stderr>`;
  if (r.code) text += `<bash-exit-code>${r.code}</bash-exit-code>`;
  return text;
}

// withHeld is the text Claude gets: the held results first, then the
// person's own words.
export function withHeld(held, text) {
  if (!held.length) return text;
  const prefix = held.map(heldText).join("\n\n");
  return text ? prefix + "\n\n" + text : prefix;
}

const tag = (name) => new RegExp(`^\\s*<${name}>([\\s\\S]*?)</${name}>`);
const tags = { command: tag("bash-input"), stdout: tag("bash-stdout"), stderr: tag("bash-stderr"), code: tag("bash-exit-code") };

// splitHeld reads results off the start of a stored prompt: {shells, rest},
// rest being the person's own words. Only the start is read, so a person
// who writes a bash tag inside their message keeps it as written.
export function splitHeld(text) {
  const shells = [];
  let rest = String(text || "");
  for (;;) {
    const one = readOne(rest);
    if (!one) break;
    shells.push(one.shell);
    rest = one.rest;
  }
  return { shells, rest: shells.length ? rest.replace(/^\s+/, "") : rest };
}

// readOne reads one result: a command and the output after it, or output
// alone (Claude Code's terminal writes the two as separate messages).
function readOne(text) {
  const shell = { command: "", stdout: "", stderr: "", code: 0 };
  let rest = text;
  let found = false;
  for (const key of ["command", "stdout", "stderr", "code"]) {
    if (key === "command" && found) break;
    const m = tags[key].exec(rest);
    if (!m) continue;
    found = true;
    shell[key] = key === "code" ? Number(m[1]) || 0 : unguard(m[1]);
    rest = rest.slice(m[0].length);
  }
  return found ? { shell, rest } : null;
}

// --- the agent's side ---

// shellRun is the runner's "POST shell": it runs one command, shows it to
// the page as it starts and as it ends, and holds the result for the next
// prompt (kept in the state file, so a restart in between loses nothing).
export async function shellRun(a, command) {
  if (!a.turns) throw refusal("only a session runner runs shell commands");
  if (a.rewound) throw refusal("this session went back to an earlier message and starts again in a moment; run the command after that");
  if (a.shells > 0) throw refusal("a shell command is still running in this session; wait for it to end");
  const id = "sh_" + randomUUID();
  const entry = { id, command, stdout: "", stderr: "", code: 0, at: Date.now() };
  a.shells += 1;
  a.emit(a.transcript.shellTurn(id, { ...entry, running: true }));
  a.log("! " + command);
  try {
    Object.assign(entry, await runShell(command, { cwd: a.cwd, env: a.sdk.env, spawn: a.sdk.spawn }));
  } finally {
    a.shells -= 1;
  }
  a.emit(a.transcript.shellTurn(id, entry));
  a.state.hold(a.sid, entry);
  a.persist();
  return { stdout: entry.stdout, stderr: entry.stderr, code: entry.code };
}

// showHeld puts back on the page the results a restart found held: they
// are not in Claude Code's store until the next prompt carries them.
export function showHeld(a) {
  for (const entry of a.state.heldFor(a.sid)) a.emit(a.transcript.shellTurn(entry.id, entry));
}
