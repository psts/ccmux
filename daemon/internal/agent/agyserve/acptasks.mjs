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
//   open until all of it is done. So nothing outlives a turn that returned,
//   and its end clears the list. A turn ccmux hands over to the next
//   message (acphandover.mjs) is the one exception: its commands run on and
//   stay listed, and agy ends them under their old ids in a later turn.
// ACP cannot stop one of them. A command is stopped all the same, by ending
// its processes (acpcommands.mjs, where /proc says which they are); a
// sub-agent cannot (stoppable: false).
//
// Stop, and a second prompt, while a command holds the turn open (seen live
// on agy 1.5.25, 2026-12-08, a scratch \`agy acp\` driven by acpclient.mjs,
// the command \`sleep 601\` with WaitMsBeforeAsync):
// - With nothing sent, session/prompt stayed open past 70 s, the command
//   running.
// - session/cancel (interrupt) killed the command at once (no sleep left,
//   its tool_call_update said failed) and session/prompt returned
//   stopReason "cancelled" in the same moment. The next session/prompt ran
//   normally. So Stop frees runOneTurn and the queued prompt runs next.
// - A second session/prompt sent while the first was open ended the first
//   at once with stopReason "end_turn", and the second ran and answered; the
//   command was not ended then (its failed update came only when a cancel of
//   that second turn killed it). Since task #312 ccmux does this on purpose
//   for a turn that only waits on commands: acphandover.mjs has what was
//   seen and when.

// QUIET_MS is how long the agent must have said and started nothing before
// a prompt queued behind a running command is said to wait on it. A turn
// that only waits on commands is handed over sooner than that
// (acphandover.mjs), so this is said where it cannot be: a sub-agent out,
// another tool call open, or an agy that did not end a turn handed over.
export const QUIET_MS = 30000;

// queuedBehind is what a prompt queued behind the open turn waits on: the
// oldest command still running, once the agent has been quiet (no words, no
// new tool call) for quietMs since quietSince. null while it still works or
// no command runs. wait is how long until it would say so, or -1 for never.
export function queuedBehind(tasks, quietSince, now, quietMs = QUIET_MS) {
  const cmds = tasks.filter((t) => t.type === "local_bash");
  if (!cmds.length) return { behind: null, wait: -1 };
  const left = quietSince + quietMs - now;
  if (left > 0) return { behind: null, wait: left };
  const oldest = cmds.reduce((a, b) => ((b.since || 0) < (a.since || 0) ? b : a));
  return { behind: { description: oldest.description, since: oldest.since }, wait: -1 };
}

// saysSomething is a session/update that shows the agent at work: its
// words, its thinking, or a tool call it starts.
export const saysSomething = (update) =>
  !!update && ["agent_message_chunk", "agent_thought_chunk", "tool_call"].includes(update.sessionUpdate);

// taskOf is a tool call as a task, or null when it is not background work.
function taskOf(name, input, callID, now, stoppable) {
  if (name === "invoke_subagent") {
    const agent = input.TypeName && input.TypeName !== "self" ? String(input.TypeName) : "";
    const words = input.Role || input.Description || firstLine(input.Prompt) || "sub-agent";
    return { id: "agy-" + callID, type: "local_agent", description: String(words), agent, since: now, stoppable: false };
  }
  if (name === "run_workflow") {
    const words = input.Description || firstLine(input.ScriptPath) || firstLine(input.Script) || "workflow";
    return { id: "agy-" + callID, type: "workflow", description: String(words), agent: "", since: now, stoppable: false };
  }
  if (name === "run_command" && (input.WaitMsBeforeAsync !== undefined || input.IsDaemon)) {
    const words = input.toolSummary || firstLine(input.CommandLine || input.command) || "command";
    return { id: "agy-" + callID, type: "local_bash", description: String(words), agent: "", since: now, stoppable: stoppable && !!lineOf(input) };
  }
  return null;
}

const firstLine = (s) => String(s || "").split("\n")[0].slice(0, 120);
const lineOf = (input) => String(input.CommandLine || input.command || "");
const ended = new Set(["completed", "failed", "error", "cancelled"]);

export class LiveTasks {
  // stoppable: this host can end one command by itself (acpcommands.mjs).
  constructor(now = () => Date.now(), { stoppable = false } = {}) {
    this.now = now;
    this.stoppable = stoppable;
    this.byCall = new Map();
    this.names = new Map(); // a call's name: a tool_call_update may leave it out
    this.lines = new Map(); // a command's whole line, by its call
    this.detached = new Set(); // commands still running after their turn returned (e.g. IsDaemon)
    this.subagents = new Map(); // callID -> { role, typeName, convId }
    this.knownSubagents = new Map(); // convId -> { role, typeName } for send_message follow-ups
    this.pendingMeta = new Map(); // callID -> { input, at } for send_message / manage_subagents
  }

  // commandOf is what finds a running command's process: its whole line,
  // and which of the running commands with that same line it is, oldest
  // first. null for a task that is not a running command.
  commandOf(id) {
    const callID = [...this.byCall.keys()].find((c) => this.byCall.get(c).id === id);
    const line = callID === undefined ? "" : this.lines.get(callID) || "";
    if (!line) return null;
    const alike = [...this.byCall.keys()].filter((c) => this.lines.get(c) === line);
    return { line, index: alike.indexOf(callID), count: alike.length };
  }

  list() {
    return [...this.byCall.values()];
  }

  // turnList is the tasks of the open turn only (excluding detached daemons
  // left running from an earlier turn, which do not block queued prompts).
  turnList() {
    return [...this.byCall.entries()].filter(([c]) => !this.detached.has(c)).map(([, t]) => t);
  }

  hasDetached() {
    return this.detached.size > 0;
  }

  hasSubagents() {
    return this.subagents.size > 0;
  }

  subagentEntries() {
    const out = [];
    for (const [callID, meta] of this.subagents) {
      const task = this.byCall.get(callID);
      if (task) out.push({ callID, role: meta.role, typeName: meta.typeName, since: task.since, convId: meta.convId });
    }
    return out;
  }

  bindSubagent(callID, convId) {
    const meta = this.subagents.get(callID);
    if (!meta || !convId || meta.convId === convId) return false;
    meta.convId = String(convId);
    this.knownSubagents.set(meta.convId, { role: meta.role, typeName: meta.typeName });
    return true;
  }

  completeSubagents(callIDs) {
    let changed = false;
    for (const callID of callIDs || []) {
      if (this.byCall.has(callID)) {
        this.dropCall(callID);
        changed = true;
      }
    }
    return changed;
  }

  // observe folds one session/update in; true when the list changed.
  observe(update, nameOf) {
    if (!update || (update.sessionUpdate !== "tool_call" && update.sessionUpdate !== "tool_call_update")) return false;
    const callID = String(update.toolCallId || "");
    if (!callID) return false;
    if (update.name) this.names.set(callID, String(update.name));
    const name = this.names.get(callID) || nameOf(update);
    const aborted = update.status === "failed" || update.status === "error" || update.status === "cancelled";
    if (name === "invoke_subagent" && !aborted) return this.add(name, update, callID); // completed means sent off
    if (name === "send_message") return this.observeSendMessage(update, callID);
    if (name === "manage_subagents") return this.observeManageSubagents(update, callID);
    if (ended.has(update.status)) return this.dropCall(callID);
    return this.add(name, update, callID);
  }

  cachePending(callID, update) {
    const raw = update.rawInput && typeof update.rawInput === "object" && Object.keys(update.rawInput).length ? update.rawInput : null;
    const prev = this.pendingMeta.get(callID);
    const entry = { input: raw || (prev && prev.input) || {}, at: prev ? prev.at : this.now() };
    this.pendingMeta.set(callID, entry);
    return entry;
  }

  observeSendMessage(update, callID) {
    const meta = this.cachePending(callID, update);
    if (!ended.has(update.status)) return false;
    this.names.delete(callID);
    this.pendingMeta.delete(callID);
    if (update.status !== "completed") return false;
    const convId = String(meta.input.Recipient || "");
    const known = convId ? this.knownSubagents.get(convId) : null;
    if (!known) return false;
    for (const [cid, sub] of this.subagents) {
      if (sub.convId === convId) {
        const task = this.byCall.get(cid);
        if (task) task.since = meta.at;
        return false;
      }
    }
    const subCallID = "sub:" + convId;
    const agent = known.typeName && known.typeName !== "self" ? known.typeName : "";
    this.byCall.set(subCallID, { id: "agy-" + subCallID, type: "local_agent", description: known.role || "sub-agent", agent, since: meta.at, stoppable: false });
    this.subagents.set(subCallID, { role: known.role, typeName: known.typeName, convId });
    return true;
  }

  observeManageSubagents(update, callID) {
    const meta = this.cachePending(callID, update);
    if (!ended.has(update.status)) return false;
    this.names.delete(callID);
    this.pendingMeta.delete(callID);
    if (update.status !== "completed") return false;
    if (meta.input.Action === "kill_all") return this.completeSubagents([...this.subagents.keys()]);
    if (meta.input.Action === "kill" && Array.isArray(meta.input.ConversationIds)) {
      const targets = new Set(meta.input.ConversationIds.map(String));
      const hit = [...this.subagents.entries()].filter(([, m]) => targets.has(m.convId)).map(([cid]) => cid);
      return this.completeSubagents(hit);
    }
    return false;
  }

  add(name, update, callID) {
    if (this.byCall.has(callID)) return false;
    const input = update.rawInput && typeof update.rawInput === "object" ? update.rawInput : {};
    const task = taskOf(name, input, callID, this.now(), this.stoppable);
    if (!task) return false;
    this.byCall.set(callID, task);
    if (task.type === "local_bash") this.lines.set(callID, lineOf(input));
    if (task.type === "local_agent") {
      this.subagents.set(callID, { role: String(input.Role || ""), typeName: String(input.TypeName || ""), convId: "" });
    }
    return true;
  }

  // clearTurn ends a turn's tasks, keeping commands whose process is still
  // running in /proc (such as IsDaemon: true dev servers that outlive a turn).
  // True when the list changed.
  clearTurn(countAlive) {
    let changed = false;
    const byLine = new Map();
    for (const [callID, task] of [...this.byCall.entries()]) {
      const line = task.type === "local_bash" ? this.lines.get(callID) || "" : "";
      if (line && typeof countAlive === "function") {
        let list = byLine.get(line);
        if (!list) { list = []; byLine.set(line, list); }
        list.push(callID);
        continue;
      }
      this.dropCall(callID);
      changed = true;
    }
    for (const [line, ids] of byLine) {
      const alive = Math.max(0, Number(countAlive(line)) || 0);
      const drop = Math.max(0, ids.length - alive);
      for (let i = 0; i < drop; i++) {
        this.dropCall(ids[i]);
        changed = true;
      }
      for (let i = drop; i < ids.length; i++) this.detached.add(ids[i]);
    }
    return changed;
  }

  // pruneDetached drops detached commands whose process has exited in /proc.
  // True when any task was removed.
  pruneDetached(countAlive) {
    if (!this.detached.size || typeof countAlive !== "function") return false;
    let changed = false;
    const byLine = new Map();
    for (const callID of [...this.detached]) {
      const line = this.lines.get(callID) || "";
      if (!line || !this.byCall.has(callID)) {
        this.dropCall(callID);
        changed = true;
        continue;
      }
      let list = byLine.get(line);
      if (!list) { list = []; byLine.set(line, list); }
      list.push(callID);
    }
    for (const [line, ids] of byLine) {
      const alive = Math.max(0, Number(countAlive(line)) || 0);
      const drop = Math.max(0, ids.length - alive);
      for (let i = 0; i < drop; i++) {
        this.dropCall(ids[i]);
        changed = true;
      }
    }
    return changed;
  }

  dropCall(callID) {
    const had = this.byCall.delete(callID);
    this.names.delete(callID);
    this.lines.delete(callID);
    this.detached.delete(callID);
    this.subagents.delete(callID);
    this.pendingMeta.delete(callID);
    return had;
  }

  // clear ends every task: cancel, replay, or shutdown. True when there were any.
  clear() {
    const had = this.byCall.size > 0;
    this.byCall.clear();
    this.names.clear();
    this.lines.clear();
    this.detached.clear();
    this.subagents.clear();
    this.knownSubagents.clear();
    this.pendingMeta.clear();
    return had;
  }
}
