// LiveTasks: an Antigravity session's background work, as session.info.tasks
// (the tray on the thread page's chat box, threadlive.js; and what holds a
// restart, runner/refresh.go snapshotHold).
//
// agy sends no list of background tasks. What it sends (seen live on agy
// 1.5.25, 2026-12-06):
// - invoke_subagent: a tool_call in_progress, then completed at once. That
//   is the sub-agent sent off, not done: its report comes later as the
//   main agent's words, with no update of its own.
// - run_command with WaitMsBeforeAsync: in_progress until the command ends,
//   then completed, even after the agent said it would not wait.
// - session/prompt does not return while either still runs: the turn stays
//   open until all of it is done. So nothing outlives the turn, and the
//   turn's end clears the list.
// None of them can be stopped one by one from here (stoppable: false).

// taskOf is a tool call as a task, or null when it is not background work.
function taskOf(name, input, callID, now) {
  if (name === "invoke_subagent") {
    const agent = input.TypeName && input.TypeName !== "self" ? String(input.TypeName) : "";
    const words = input.Role || input.Description || firstLine(input.Prompt) || "sub-agent";
    return { id: "agy-" + callID, type: "local_agent", description: String(words), agent, since: now, stoppable: false };
  }
  if (name === "run_command" && input.WaitMsBeforeAsync !== undefined) {
    const words = input.toolSummary || firstLine(input.CommandLine || input.command) || "command";
    return { id: "agy-" + callID, type: "local_bash", description: String(words), agent: "", since: now, stoppable: false };
  }
  return null;
}

const firstLine = (s) => String(s || "").split("\n")[0].slice(0, 120);
const ended = new Set(["completed", "failed", "error", "cancelled"]);

export class LiveTasks {
  constructor(now = () => Date.now()) {
    this.now = now;
    this.byCall = new Map();
    this.names = new Map(); // a call's name: a tool_call_update may leave it out
  }

  list() {
    return [...this.byCall.values()];
  }

  // observe folds one session/update in; true when the list changed.
  observe(update, nameOf) {
    if (!update || (update.sessionUpdate !== "tool_call" && update.sessionUpdate !== "tool_call_update")) return false;
    const callID = String(update.toolCallId || "");
    if (!callID) return false;
    if (update.name) this.names.set(callID, String(update.name));
    const name = this.names.get(callID) || nameOf(update);
    const failed = update.status === "failed" || update.status === "error";
    if (name === "invoke_subagent" && !failed) return this.add(name, update, callID); // completed means sent off
    if (ended.has(update.status)) return this.byCall.delete(callID);
    return this.add(name, update, callID);
  }

  add(name, update, callID) {
    if (this.byCall.has(callID)) return false;
    const input = update.rawInput && typeof update.rawInput === "object" ? update.rawInput : {};
    const task = taskOf(name, input, callID, this.now());
    if (!task) return false;
    this.byCall.set(callID, task);
    return true;
  }

  // clear ends every task: the turn is over. True when there were any.
  clear() {
    const had = this.byCall.size > 0;
    this.byCall.clear();
    this.names.clear();
    return had;
  }
}
