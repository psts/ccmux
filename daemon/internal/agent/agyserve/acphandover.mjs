// Handing a turn over: what ccmux does with a message that arrives while an
// Antigravity turn only waits on commands. It sends the message as the next
// session/prompt at once, and agy itself ends the waiting turn and keeps the
// commands running. Before this the message was queued until the commands
// ended (a hung 2-hour ssh poll left "Status?" unread for hours, 2026-12-08).
//
// The plan (task #312) was for ccmux to run agy's commands itself, as ACP
// client terminals, and to cancel the turn. agy has no client terminals, and
// does not need them. Seen live on agy 1.5.25, 2026-12-08, eleven runs of a
// scratch `agy acp` in a temp folder, driven by acpclient.mjs:
//
// - clientCapabilities.terminal: true changes nothing. agy ran run_command in
//   its own pty and never called terminal/create; none of the ACP terminal/*
//   method names is in the agy binary.
// - A session/prompt sent while another is open (17 times, with a `sleep`
//   command running): the open one returns in the same moment with
//   stopReason "end_turn", and the agent answers the new one 1 to 6 s later
//   (twice it took 13 s and 20 s). The command is not ended. A third and a
//   fourth prompt do the same.
// - It does not matter whether the agent had sent the command to the
//   background (a short WaitMsBeforeAsync) or was still waiting inside it
//   (WaitMsBeforeAsync 300000): agy moves the command to a background task,
//   the agent says so, then answers.
// - The newest prompt stays open until the command ends. Then agy tells the
//   agent itself: a tool_call_update "completed" under the command's old
//   toolCallId, the agent's words about it, and the prompt returns. So ccmux
//   sends no "command ended" notice of its own: a turn is always open to
//   hear it.
// - Sent while the agent was still writing (or between a tool result and its
//   next words): nothing is lost. The words keep streaming, now under the new
//   prompt, and the answer to the new message follows them.
// - The agent reads a background command with its own manage_task tool and
//   the log agy keeps (~/.gemini/antigravity-cli/brain/<session>/
//   .system_generated/tasks/task-N.log).
// - session/cancel still kills every command of the session, whichever turn
//   started it (acptasks.mjs). So Stop on the turn is as before.
// - A runner that is ended (SIGTERM: session/close, then agy closed) takes
//   its commands with it: the sleep was gone within 3 s, with no systemd
//   around it. Under systemd the unit's control group ends what is left.
//
// Not probed, so these keep the queue: a turn with a sub-agent out, with a
// card open, with any tool call open that is not a command, or one being
// stopped. And so does a turn the agent has said nothing in yet: it is
// about to answer the message that opened it.
//
// Also through ccmux's own runner (serve.mjs on a scratch socket, the same
// day): a second and a third message were answered 10 to 14 s after they
// were sent while `sleep 92` ran on; the command stayed in the tray; and
// when it ended the agent said so in the turn that was open, which then
// returned.

// HANDOVER_QUIET_MS is how long the agent must have said and started nothing
// before a waiting turn is handed over. The longest pause seen between a
// command starting and the agent's next words was 5.5 s, so 10 s is rarely
// inside one; and when it is, nothing is lost (above). A person's message is
// read 10 s after the agent went quiet at the latest.
export const HANDOVER_QUIET_MS = 10000;

// HANDOVER_REPLY_MS is how long the turn that was handed over may take to
// return once the next prompt is sent. Live it was the same moment. A turn
// that has not returned by then means agy no longer works this way: the
// session goes back to queueing, and says so in its log.
export const HANDOVER_REPLY_MS = 5000;

const COMMAND = "run_command";
const ended = new Set(["completed", "failed", "error", "cancelled"]);
const started = new Set(["pending", "in_progress", "running"]);

// OpenCalls keeps the tool calls agy has started and not ended, by name.
// LiveTasks (acptasks.mjs) keeps only what shows in the tray; this is every
// call, so "only commands are open" can be said. A call keeps the name it
// was first known by: an update may leave the name, kind and title out, and
// a command read as some other tool would never be handed over.
export class OpenCalls {
  constructor() {
    this.byCall = new Map();
  }

  observe(update, nameOf) {
    if (!update || (update.sessionUpdate !== "tool_call" && update.sessionUpdate !== "tool_call_update")) return;
    const callID = String(update.toolCallId || "");
    if (!callID) return;
    if (ended.has(update.status)) {
      this.byCall.delete(callID);
      return;
    }
    // An update with no status for a call that is not open is a late word
    // about an ended one: it opens nothing.
    const opens = update.sessionUpdate === "tool_call" || started.has(update.status);
    const known = this.byCall.get(callID);
    if (known === undefined && !opens) return;
    this.byCall.set(callID, update.name || known === undefined ? nameOf(update) : known);
  }

  names() {
    return [...this.byCall.values()];
  }

  clear() {
    this.byCall.clear();
  }
}

// handover decides between "end the turn" and "queue" for a prompt waiting
// behind the open turn. go is true when the turn only waits on commands and
// the agent has been quiet for quietMs since quietSince; wait is how long
// until that could be so, or -1 when time alone will not make it so.
//   calls: names of the open tool calls   tasks: LiveTasks.list()
//   cards: open permission and question cards
//   spoke: the agent has said or started something in this turn
//   interrupting: the turn is being stopped   off: handing over is switched off
export function handover({ calls, tasks, cards, spoke, interrupting, off, quietSince, now, quietMs = HANDOVER_QUIET_MS }) {
  const never = { go: false, wait: -1 };
  if (off || interrupting || cards > 0 || !spoke) return never;
  if (!calls.length || calls.some((name) => name !== COMMAND)) return never;
  if (tasks.some((t) => t.type !== "local_bash")) return never;
  const left = quietSince + quietMs - now;
  return left > 0 ? { go: false, wait: left } : { go: true, wait: -1 };
}

const NOTE_START = "[ccmux: this message came in while you were waiting on ";
const NOTE_END = "Answer the message, then carry on with what you were doing. Do not start a running command again.]";

function runningFor(since, now) {
  const min = Math.round((now - since) / 60000);
  return min < 1 ? "under a minute" : `${min} min`;
}

// handoverNote is what ccmux says to the agent on top of the prompt its turn
// was handed over to: why the turn ended, that its commands still run, and
// to go back to its work after the answer. The message may be a teammate's
// note in the middle of a job (seen live: a job that had to write a file
// once its command ended did so after answering such a note).
export function handoverNote(tasks, now) {
  const cmds = tasks.filter((t) => t.type === "local_bash");
  const what = cmds.length === 1 ? "a command" : "commands";
  const lines = cmds.map((t) => `- ${t.description} (running for ${runningFor(t.since || now, now)})`);
  return [
    `${NOTE_START}${what}, so ccmux ended that turn to bring it to you. Still running in the background:`,
    ...lines,
    `You are told when ${cmds.length === 1 ? "it ends" : "they end"}. ${NOTE_END}`,
  ].join("\n");
}

const STOP_START = "[ccmux: the person stopped your command ";
const STOP_END = "Do not start it again unless they ask.]";

// stoppedNote tells the agent, on top of its next prompt, that a command of
// its own was stopped by the person (acpcommands.mjs): agy only says it was
// "terminated by signal or canceled", which reads like a fault to retry.
export function stoppedNote(description) {
  return `${STOP_START}"${description}" (Stop on its row in the tray). ${STOP_END}`;
}

const NOTES = [[NOTE_START, NOTE_END], [STOP_START, STOP_END]];

// stripNotes takes ccmux's notes off a prompt's text again: when agy
// replays a conversation (session/load) they come back as the person's
// words, and they were never theirs.
export function stripNotes(text) {
  let s = String(text || "");
  for (;;) {
    const note = NOTES.find(([start]) => s.startsWith(start));
    const end = note ? s.indexOf(note[1]) : -1;
    if (end < 0) return s;
    s = s.slice(end + note[1].length).replace(/^\n+/, "");
  }
}

// usageOf is a session/prompt reply's token counts as session.result keeps
// them.
export function usageOf(usage = {}) {
  return {
    input: Number(usage.inputTokens || usage.input_tokens) || 0,
    output: Number(usage.outputTokens || usage.output_tokens) || 0,
    cacheRead: Number(usage.cachedReadTokens || usage.cache_read_tokens) || 0,
    cacheWrite: Number(usage.cachedWriteTokens || usage.cache_write_tokens) || 0,
  };
}

// turnResult is session.result after a turn that ended at now. A turn that
// was handed over has no reply yet, so it keeps the last turn's token counts.
export function turnResult(prev, startedAt, now, res) {
  const last = prev || {};
  return {
    ...last,
    costUSD: null,
    durationMs: now - startedAt,
    turns: (last.turns || 0) + 1,
    usage: res && res.handedOver ? last.usage || usageOf() : usageOf(res?.usage),
    endedAt: now,
    cacheTtlMs: 0,
  };
}
