// What a role agent's base allows and forbids (agent.SessionRules, the
// --rules flag), held here for the SDKs that are not Claude. Pure: no I/O.
//
// - OpenCode gets the rules as its own permission settings
//   (openCodePermission), which it holds for its sub-agents too. Only an
//   asking shell comes here: OpenCode lets "echo hi > file" through on a
//   pattern "echo *", so the patterns are matched in this file.
// - Antigravity asks the PreToolUse hook about every call, also a
//   sub-agent's (gate, denied).
// - Codex asks about what its own sandbox stops, and is answered by gate.
//
// Every call is judged in one place (AgyAgent.decide): the fence and what is
// denied first, then Plan, then what is allowed or asks (settle).
//
// Seen live on OpenCode 2.2.5, 2027-01-02: the last matching rule wins; a
// command is split, so "echo a && touch b" needs both allowed; a server's
// tools are "<server>_<tool>", called through a tool named "execute" whose
// question does not say which, so they cannot be told apart here; and a
// project's own settings come after ours for the agents they name, which is
// why a session with rules reads none (agyagent.mjs).
import { lex, plainRead } from "../claudeserve/readcommands.mjs";
import { answeredHere, asksFirst, isPeersTool, onlyReads, staysInside } from "./asking.mjs";
import { WRITE_TOOLS } from "../claudeserve/walls.mjs";

const VALUES = new Set(["allow", "ask", "deny", ""]);
const strings = (v) => (Array.isArray(v) ? v.map(String) : []);

// parseRules reads the flag. A rule it cannot read stops the start: a
// session must not run on fewer rules than its base has.
export function parseRules(text) {
  const raw = JSON.parse(text);
  if (!raw || typeof raw.tools !== "object" || raw.tools === null) throw new Error("--rules has no tools");
  for (const [kind, v] of Object.entries(raw.tools)) {
    if (!VALUES.has(v)) throw new Error(`--rules: ${kind} is ${JSON.stringify(v)}`);
  }
  return {
    tools: { ...raw.tools },
    bashAllow: strings(raw.bashAllow),
    bashDeny: strings(raw.bashDeny),
    mcpAllow: strings(raw.mcpAllow),
    mcpDeny: strings(raw.mcpDeny),
    plugins: strings(raw.plugins),
  };
}

// A kind the base says nothing about asks; asking a person is itself free.
const toolValue = (rules, kind) => rules.tools[kind] || (kind === "question" ? "allow" : "ask");

function globRE(glob) {
  return new RegExp("^" + glob.split("*").map((s) => s.replace(/[.+?^${}()|[\]\\]/g, "\\$&")).join("[^]*") + "$");
}
const matches = (globs, text) => globs.some((g) => globRE(g).test(text));

// bashValue is the rules' answer to one command line. One that only reads
// needs no rule, as in Claude Code. A line lex cannot
// follow (a variable, a substitution, a redirect into a file) matches no
// allow pattern; and where something is denied it is refused, since what it
// runs cannot be told.
function bashValue(line, rules) {
  const gate = toolValue(rules, "bash");
  if (gate === "deny") return "deny";
  const cmds = typeof line === "string" && line.trim() ? lex(line) : null;
  if (rules.bashDeny.length && (!cmds || cmds.some((words) => deniedCommand(words, rules)))) return "deny";
  if (gate === "allow") return "allow";
  if (cmds && cmds.length && cmds.every((words) => matches(rules.bashAllow, words.join(" ")))) return "allow";
  return plainRead(line) ? "allow" : "ask";
}

function deniedCommand(words, rules) {
  let i = 0;
  while (i < words.length && /^[A-Za-z_][A-Za-z0-9_]*=/.test(words[i])) i++;
  return matches(rules.bashDeny, words.slice(i).join(" "));
}

// agyKinds are agy's tools that are neither a file edit nor a shell, by kind.
const agyKinds = {
  list_dir: "glob", list_directory: "glob", find_by_name: "glob", search_directory: "grep", grep_search: "grep",
  codebase_search: "grep", find_all_references: "grep", read_notebook: "read",
  search_web: "websearch", read_url: "webfetch", read_url_content: "webfetch", view_content_chunk: "webfetch",
  open_browser_url: "webfetch", read_browser_page: "webfetch", list_browser_pages: "webfetch", browser_subagent: "webfetch",
  define_subagent: "task", invoke_subagent: "task", swarm: "task",
  ask_question: "question",
};

// acpKinds are the kinds an ACP permission request gives a tool.
const acpKinds = { fetch: "webfetch", search: "grep" };

function kindOf(call, acpKind) {
  if (call.name === "Bash") return "bash";
  if (WRITE_TOOLS[call.name]) return "edit";
  if (call.name === "Read") return "read";
  return agyKinds[call.tool] || acpKinds[acpKind] || "";
}

// mcpGate is the rules' answer to a server's tool, under agy's names for it. In "mcp_<server>_<tool>" the two cannot be told apart, so each rule
// is tried against the whole name.
function mcpGate(call, rules) {
  const byRule = (rule) => {
    const [server, tool = "*"] = rule.split(/\/(.*)/s);
    if (call.tool === "call_mcp_tool") {
      return String(call.raw.ServerName || "").toLowerCase() === server.toLowerCase() && matches([tool], String(call.raw.ToolName || ""));
    }
    const rest = `${server}_${tool}`.toLowerCase();
    return matches([`mcp_${rest}`, `mcp__${server.toLowerCase()}__${tool.toLowerCase()}`], call.tool);
  };
  if (rules.mcpDeny.some(byRule)) return "deny";
  return rules.mcpAllow.some(byRule) ? "allow" : "";
}

const isMCP = (call) => call.tool === "call_mcp_tool" || call.tool.startsWith("mcp_");

// quietTools are agy's own tools that touch nothing a rule is about.
const quietTools = new Set(["update_steps", "send_message", "schedule", "manage_task", "manage_subagents"]);

// gate is the rules' answer to one call (asking.mjs callOf): "deny",
// "allow", "ask", or "" when they say nothing about it.
export function gate(call, rules, acpKind = "") {
  if (isMCP(call)) return mcpGate(call, rules);
  if (call.name === "Agent") return isolatedGate(rules);
  const kind = kindOf(call, acpKind);
  if (kind === "bash") return bashGate(call, rules);
  return kind ? toolValue(rules, kind) : "";
}

// isolatedGate is for a sub-agent in a workspace of its own (fence.mjs). It
// writes outside the folders the session was given, so an "allow" for
// sub-agents does not cover it.
function isolatedGate(rules) {
  const value = toolValue(rules, "task");
  return value === "allow" ? "" : value;
}

function bashGate(call, rules) {
  const said = call.inputs.map((i) => bashValue(i.command, rules));
  return ["deny", "ask", "allow"].find((v) => said.includes(v)) || "";
}

function refusal(call, rules) {
  if (call.name === "Bash" && toolValue(rules, "bash") !== "deny") {
    return "ccmux: this command is on the list this agent's base denies, or cannot be checked against it (a variable, a substitution or a redirect). Write it plainer, or do it another way.";
  }
  return `ccmux: this agent's base does not allow ${call.tool} here, so it is refused.`;
}

// denied is why the base refuses a call, or "".
export function denied(call, rules, acpKind = "") {
  return gate(call, rules, acpKind) === "deny" ? refusal(call, rules) : "";
}

// unplaced is why agy's hook refuses a tool this file does not know, or "".
// Where the base denies a kind of tool it may be that kind under a new name.
export function unplaced(call, rules) {
  const known = isMCP(call) || call.name === "Agent" || quietTools.has(call.tool) || kindOf(call, "") !== "";
  if (known || !Object.values(rules.tools).includes("deny")) return "";
  return `ccmux: this agent's base denies some tools, and ${call.tool} is not one ccmux can place, so it is refused.`;
}

// planKinds are the kinds of tool that change nothing themselves. A
// sub-agent's own calls are judged one by one when it makes them.
const planKinds = new Set(["read", "glob", "grep", "webfetch", "websearch", "task", "question"]);

// planGate is the answer in Plan to a call that is not denied: the base may
// let a read through, and everything else waits for a person, whatever the
// base allows. The bus is how an agent answers, so it stays open.
function planGate(call, rules, acpKind, s) {
  if (s.o.peersCommand && isPeersTool(call)) return "allow";
  // A sub-agent in a workspace of its own changes files there.
  if (isMCP(call) || call.name === "Agent") return "ask";
  const kind = kindOf(call, acpKind);
  if (kind === "bash") return onlyReads(call) ? "allow" : "ask";
  if (planKinds.has(kind)) return toolValue(rules, kind);
  return !kind && staysInside(call) ? "allow" : "ask";
}

// settle is what the base and the mode say together about a call that is not
// denied: "allow", "ask", or "" where the mode alone decides. s is the
// session as asking.mjs reads it.
export function settle(call, rules, acpKind, s) {
  if (s.mode === "plan") return planGate(call, rules, acpKind, s);
  const said = gate(call, rules, acpKind);
  if (said !== "ask") return said;
  if (answeredHere(call, s)) return "allow";
  return asksFirst(s.mode) ? "ask" : "";
}

// openCodeName is a server's or a tool's name inside OpenCode's.
const openCodeName = (s) => s.replace(/[^A-Za-z0-9_*-]/g, "_");
const openCodeTool = (rule) => {
  const [server, tool = "*"] = rule.split(/\/(.*)/s);
  return `${openCodeName(server)}_${openCodeName(tool)}`;
};

// openCodePermission is the rules as OpenCode's permission settings. Later
// entries win, so each is put last when it is set again: the servers ask,
// then what is allowed, then what is denied. free are the servers that never
// ask: the bus and the session's own browser. With plan it is for OpenCode's
// Plan agent: what changes something asks, whatever the base allows.
export function openCodePermission(rules, { servers = [], free = [], plan = false } = {}) {
  const out = {};
  const set = (key, value) => {
    delete out[key];
    out[key] = value;
  };
  for (const kind of ["read", "glob", "grep", "webfetch", "websearch", "task", "skill", "question"]) set(kind, toolValue(rules, kind));
  set("edit", plan ? asked(toolValue(rules, "edit")) : toolValue(rules, "edit"));
  set("list", toolValue(rules, "glob"));
  set("lsp", toolValue(rules, "read"));
  // Which folder a file is in is the walls' to hold, not a question per folder.
  set("external_directory", "allow");
  set("bash", openCodeBash(rules, plan));
  for (const name of servers) set(openCodeTool(name), free.includes(name) ? "allow" : "ask");
  for (const rule of plan ? [] : rules.mcpAllow) set(openCodeTool(rule), "allow");
  for (const rule of rules.mcpDeny) set(openCodeTool(rule), "deny");
  return out;
}

const asked = (value) => (value === "allow" ? "ask" : value);

function openCodeBash(rules, plan) {
  const value = toolValue(rules, "bash");
  if (value === "deny") return "deny";
  return { "*": plan ? "ask" : value, ...Object.fromEntries(rules.bashDeny.map((p) => [p, "deny"])) };
}
