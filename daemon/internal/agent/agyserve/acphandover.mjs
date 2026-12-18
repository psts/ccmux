// Handing a turn over: what ccmux does with a message that arrives while an
// Antigravity turn is still running. It sends the message as the next
// session/prompt right away, and agy itself ends the open prompt RPC
// (stopReason "end_turn") while queuing the new message into its own active
// session without aborting running tools, streams, commands, or sub-agents.
//
// Seen live on agy 1.5.25, 2026-12-08 (task #312), eleven runs of a scratch
// `agy acp` in a temp folder, driven by acpclient.mjs:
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
// Seen live on agy 1.6.1, 2026-12-18 (task #355), isolated `agy acp
// --gemini-dir <tmp>` runs driven by acpclient.mjs (no native mid-turn steer
// or queue ACP method exists in the binary or initialize agentCapabilities):
//
// - Multi-step file mission (between tool calls): sending P2 right after step
//   1's `read_file` completed resolved P1 with stopReason "end_turn" in 13-18
//   ms. All 3 cases succeeded without aborting or forgetting original work:
//   (1) adding a requirement (PINEAPPLE + all 3 secrets written to file),
//   (2) unrelated side question (answered 19*23=437 mid-mission and still
//   completed all 4 steps), (3) mid-mission course correction (read f4.txt
//   instead of f3.txt, wrote JSON).
// - In-flight non-command tool calls: (1) mid-flight 3.5 s stdio MCP tool
//   (`call_mcp_tool` -> `slow_lookup`), P2 sent 700 ms in: P1 resolved
//   "end_turn" in 10 ms, MCP server log showed no cancellation and full 3.5 s
//   completion, `tool_call_update` reported "completed", and both the MCP
//   result and P2's addition were written in one `write_file`; (2) fast
//   `read_file` with P2 and P3 sent at 0 ms on consecutive `tool_call`
//   in_progress events: both resolved "end_turn" in 20 ms with zero failed
//   tools and all 3 secrets + both additions written.
// - Sub-agent running (`invoke_subagent`, TypeName "research"): P2 sent 1.5 s
//   after launch resolved P1 "end_turn" in 10 ms; the sub-agent stayed alive,
//   reported back, and the main agent wrote both its findings and P2's note.
// - Actively streaming text and thoughts: P2 sent mid-stream after 5-8
//   `agent_message_chunk` updates or on the 1st `agent_thought_chunk`
//   resolved P1 "end_turn" in 12-17 ms with zero dropped characters; agy
//   finished its current response and then answered P2.
// - Running shell command (`run_command`, WaitMsBeforeAsync 10000): P2 sent
//   at 0 ms and 300 ms after `tool_call` resolved P1 "end_turn" in 13-20 ms;
//   the command finished normally, output was written, and `session/load`
//   replayed the merged user prompt cleanly so stripNotes removes the note.
//
// Still kept queued (never butt in): a turn with a permission/question card
// open (or `ask_question` tool call open before elicitation arrives), an
// unprobed `run_workflow` call/task, a turn being stopped (`interrupting`),
// a session where agy failed to end a handed-over turn (`off`), or a turn
// the agent has said/started nothing in yet (`!spoke`).

// HANDOVER_QUIET_MS is the short debounce after the agent's last update
// before handing a turn over. 250 ms feels immediate while letting a
// PreToolUse permission request or elicitation card arrive before handover
// fires and letting short text bursts finish naturally without splitting.
export const HANDOVER_QUIET_MS = 250;

// HANDOVER_REPLY_MS is how long the turn that was handed over may take to
// return once the next prompt is sent. Live it was 10 to 21 ms. A turn
// that has not returned by then means agy no longer works this way: the
// session goes back to queueing, and says so in its log.
export const HANDOVER_REPLY_MS = 5000;

const BLOCKED_CALLS = new Set(["ask_question", "run_workflow"]);
const ALLOWED_TASKS = new Set(["local_bash", "local_agent"]);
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

// handover decides between "hand the turn over" and "queue" for a prompt
// waiting behind the open turn. go is true when the turn is in a proven-safe
// state and quiet for quietMs since quietSince; wait is how long until that
// could be so, or -1 when time alone will not make it so.
//   calls: names of the open tool calls   tasks: LiveTasks.turnList()
//   cards: open permission and question cards
//   spoke: the agent has said or started something in this turn
//   interrupting: the turn is being stopped   off: handing over is switched off
export function handover({ calls, tasks, cards, spoke, interrupting, off, quietSince, now, quietMs = HANDOVER_QUIET_MS }) {
  const never = { go: false, wait: -1 };
  if (off || interrupting || cards > 0 || !spoke) return never;
  if (calls.some((name) => BLOCKED_CALLS.has(name))) return never;
  if (tasks.some((t) => !ALLOWED_TASKS.has(t.type))) return never;
  const left = quietSince + quietMs - now;
  return left > 0 ? { go: false, wait: left } : { go: true, wait: -1 };
}

const NOTE_START = "[ccmux: this message came in while you were waiting on ";
const NOTE_END = "Answer the message, then carry on with what you were doing. Do not start a running command again.]";

const MIDTURN_START = "[ccmux: new message from the user while you were working.";
const MIDTURN_END = "Fold it into your current work and carry on without dropping what you were doing.]";
const MIDTURN_NOTE = `${MIDTURN_START} ${MIDTURN_END}`;

function runningFor(since, now) {
  const min = Math.round((now - since) / 60000);
  return min < 1 ? "under a minute" : `${min} min`;
}

// handoverNote is what ccmux says to the agent on top of the prompt its turn
// was handed over to. When background commands are running in the open turn,
// it lists them so the agent does not restart them; otherwise it sends a
// short general mid-turn note so the agent folds the message in without
// dropping its ongoing work.
export function handoverNote(tasks, now) {
  const cmds = tasks.filter((t) => t.type === "local_bash");
  if (!cmds.length) return MIDTURN_NOTE;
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

const NOTES = [[NOTE_START, NOTE_END], [MIDTURN_START, MIDTURN_END], [STOP_START, STOP_END]];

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
