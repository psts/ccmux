// Which tool calls of an Antigravity session a person is asked about.
//
// With toolPermission "always-proceed" in Antigravity's own settings, agy
// asks about nothing in its "default" and "accept-edits" modes. The
// PreToolUse hook that carries the fence (fence.mjs) can make it ask: an
// answer of "force_ask" raises an ordinary session/request_permission, which
// is a card. So on such a host the hook is in every session, and this file
// says which calls it forces a question for. A mode is read at each call, so
// a switch holds from the next tool call on.
//
// Seen live on agy 1.5.32, 2026-12-16 (the stub agy in the tests proves none
// of it, so probe the real one before changing this):
//
// - "ask" from the hook is not enough (the command ran); "force_ask" is. A no
//   stops the call. The hook has answered by then, so its 120 s timeout does
//   not limit the person: a yes after 140 s still ran the command.
// - A forced request offers Allow and Deny only, with no "always", so its
//   card has no "Allow always" and nothing has to be remembered: the same
//   command is asked about again.
// - It works for commands, edits, MCP tools and agy's own tools, in both
//   modes, once per call. A sub-agent's calls go through the same hook and
//   ask on the same ACP connection.
// - "allow" from the hook does not silence a question agy asks by itself
//   (tried with settings that do not say always-proceed).
// - An MCP tool is "call_mcp_tool" {ServerName, ToolName, Arguments}, or
//   "mcp_<server>_<tool>" for a server the session loads eagerly, as the bus
//   is. The hook sees only a name and arguments: the kind ("execute" for
//   call_mcp_tool) is on the ACP request alone.
// - Without always-proceed agy itself never asks about the tools in
//   insideAgy.
import { BROWSER_SERVER } from "../claudeserve/browsertools.mjs";
import { inMedia } from "../claudeserve/media.mjs";
import { plainRead } from "../claudeserve/readcommands.mjs";
import { WRITE_TOOLS, wallVerdict } from "../claudeserve/walls.mjs";
import { fenceCandidates, protectDirVerdict, runsShell } from "./fence.mjs";

// FORCED is the hook's answer that makes agy ask a person.
export const FORCED = { decision: "force_ask", reason: "ccmux: this session asks a person first." };

// asksFirst is a mode in which a person is asked.
export const asksFirst = (mode) => mode === "default" || mode === "acceptEdits";

// callOf is one tool call as both sides judge it: the hook, which knows its
// name and arguments, and the permission request (tc).
export function callOf(tool, input, tc = {}) {
  const raw = input && typeof input === "object" ? input : {};
  const { name, inputs } = fenceCandidates(tool, raw, tc);
  return { tool: String(tool || "").toLowerCase(), raw, name, inputs };
}

// isPeersTool is a tool of the peers bus, under every name agy gives one.
export function isPeersTool({ tool, raw }) {
  if (tool === "call_mcp_tool") return String(raw.ServerName || "").toLowerCase() === "claude-peers";
  return /^(mcp_claude-peers_|mcp__claude-peers__|claude-peers)/.test(tool);
}

// isBrowserTool is a tool of the session's own browser: agy's two names for
// one, and OpenCode's (<server>_<tool>).
export function isBrowserTool({ tool, raw }) {
  if (tool === "call_mcp_tool") return String(raw.ServerName || "").toLowerCase() === BROWSER_SERVER;
  return ["mcp_", "mcp__", ""].some((p) => tool.startsWith(p + BROWSER_SERVER + "_"));
}

const every = (call, test) => call.inputs.length > 0 && call.inputs.every(test);

// freeEdit is an edit that Accept edits takes without asking: any but one
// that names no file, or that changes the folder the hook itself is in.
function freeEdit(call, s) {
  return !!WRITE_TOOLS[call.name] && every(call, (i) => !protectDirVerdict(call.name, i, s.ownDir, s.cwd));
}

// answeredHere is a call the runner says yes to itself, with no card: media
// the person attached, a write the walls allow, an edit in Accept edits, the
// session's own browser, and the bus. s is the session: {mode, o (its flags), cwd, ownDir}.
export function answeredHere(call, s) {
  if (call.name === "Read" && s.o.socket && every(call, (i) => inMedia(s.o.media, i.file_path, s.cwd))) return true;
  if (every(call, (i) => wallVerdict(call.name, i, s.o, s.cwd) === "allow")) return true;
  if (s.mode === "acceptEdits" && freeEdit(call, s)) return true;
  if (s.o.browser && isBrowserTool(call)) return true;
  return !!s.o.peersCommand && isPeersTool(call);
}

// onlyReads is a file read, or a command every line of which plainly reads.
export function onlyReads(call) {
  if (call.name === "Read") return true;
  return runsShell(call.tool) && every(call, (i) => typeof i.command === "string" && plainRead(i.command));
}

// insideAgy are agy's own tools that change nothing outside the
// conversation, each with the actions that do not (null for any). A
// sub-agent's own calls are judged one by one when it makes them, and one
// that wants its own worktree is not here (fence.mjs names it "Agent").
const insideAgy = {
  ask_question: null, update_steps: null, search_web: null, schedule: null,
  define_subagent: null, invoke_subagent: null, send_message: null,
  manage_subagents: ["list"], manage_task: ["list", "kill"], swarm: ["status"],
};

export function staysInside(call) {
  if (call.name === "Agent" || !Object.hasOwn(insideAgy, call.tool)) return false;
  const actions = insideAgy[call.tool];
  return !actions || actions.includes(String(call.raw.Action || call.raw.action || "").toLowerCase());
}

// forcesAsk is whether the hook makes agy ask a person about a call the
// fence lets through. A tool this file does not know is asked about. Auto
// asks nothing, and Plan is agy's own to keep.
export function forcesAsk(call, s) {
  if (!asksFirst(s.mode)) return false;
  return !(answeredHere(call, s) || onlyReads(call) || staysInside(call));
}
