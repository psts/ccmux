// Pure translation from ACP session/update notifications, session results,
// and permission/question requests into the RichTranscript & runner.Protocol=2
// wire shapes that ccmux's thread page renders (threadstream.js, threadview.js).
import { diffCap } from "../claudeserve/toolview.mjs";
import { splitHeld } from "../claudeserve/shellmode.mjs";
import { stripNotes } from "./acphandover.mjs";

const lineSplit = (text) => (text === "" ? [] : String(text).replace(/\n$/, "").split("\n"));
const marked = (mark, text) => lineSplit(text).map((l) => mark + l);

export function acpToCcmuxMode(mode) {
  if (mode === "accept-edits") return "acceptEdits";
  if (mode === "read-only") return "plan";
  if (mode === "workspace-write") return "default";
  if (mode === "agent" || mode === "agent-full-access" || mode === "external-sandbox") return "auto";
  if (mode === "plan" || mode === "default" || mode === "auto") return mode;
  return mode || "default";
}

export function ccmuxToAcpMode(mode, availableModes = []) {
  if (mode === "auto") return availableModes.includes("auto") ? "auto" : "accept-edits";
  if (mode === "acceptEdits") return "accept-edits";
  if (mode === "plan") return "plan";
  return "default";
}

export function ccmuxToCodexMode(mode, { autoApprove = false, externalSandbox = false, hasFence = false, availableModes = [] } = {}) {
  if (mode === "plan") return "read-only";
  if (hasFence || mode !== "auto") return "workspace-write";
  const has = (m) => !availableModes.length || availableModes.includes(m);
  const order = autoApprove || externalSandbox ? ["agent-full-access", "agent"] : ["agent", "agent-full-access"];
  return order.find(has) || "workspace-write";
}

// modesFromSessionResult returns the ACP mode IDs advertised by session/new,
// session/load, or config_option_update.
export function modesFromSessionResult(result) {
  const cfg = Array.isArray(result?.configOptions) ? result.configOptions : [];
  const modeOpt = cfg.find((c) => c.id === "mode" || c.category === "mode");
  if (modeOpt && Array.isArray(modeOpt.options) && modeOpt.options.length) {
    return modeOpt.options.map((o) => String(o.value || "")).filter(Boolean);
  }
  const avail = result?.modes?.availableModes;
  if (Array.isArray(avail) && avail.length) {
    return avail.map((m) => String(m.id || "")).filter(Boolean);
  }
  return [];
}

// diffFromACP builds a ccmux diff object from an ACP diff content block
// ({ type: "diff", path, oldText, newText }).
export function diffFromACP(block) {
  if (!block || !block.path) return null;
  const oldLines = block.oldText ? marked("-", block.oldText) : [];
  const newLines = block.newText ? marked("+", block.newText) : [];
  const all = [...oldLines, ...newLines];
  const hunk = { oldStart: oldLines.length ? 1 : 0, newStart: newLines.length ? 1 : 0, lines: all.slice(0, diffCap) };
  const diff = { path: String(block.path), added: newLines.length, removed: oldLines.length, hunks: [hunk] };
  if (all.length > diffCap) diff.truncated = true;
  return diff;
}

// mergeDiffsFromACP combines one or more ACP diff content blocks (agy 1.5.22+
// emits one diff block per edit hunk in edit_file) into a single ccmux diff.
export function mergeDiffsFromACP(blocks) {
  const valid = (blocks || []).filter((b) => b && b.path);
  if (!valid.length) return null;
  if (valid.length === 1) return diffFromACP(valid[0]);
  const hunks = [];
  let added = 0;
  let removed = 0;
  let remaining = diffCap;
  let truncated = false;
  for (const b of valid) {
    const oldLines = b.oldText ? marked("-", b.oldText) : [];
    const newLines = b.newText ? marked("+", b.newText) : [];
    added += newLines.length;
    removed += oldLines.length;
    const all = [...oldLines, ...newLines];
    if (remaining <= 0) {
      if (all.length) truncated = true;
      continue;
    }
    if (all.length > remaining) truncated = true;
    hunks.push({ oldStart: oldLines.length ? 1 : 0, newStart: newLines.length ? 1 : 0, lines: all.slice(0, remaining) });
    remaining -= Math.min(all.length, remaining);
  }
  const diff = { path: String(valid[0].path), added, removed, hunks };
  if (truncated) diff.truncated = true;
  return diff;
}

// baseModelAndEffort splits combined CLI slugs like "gemini-4-neon-high" into
// { base: "gemini-4-neon", effort: "high" }. Slugs without a trailing effort
// token keep effort "".
const effortSuffix = /-(low|medium|high|xhigh|max)$/;
export function splitModelSlug(slug) {
  const s = String(slug || "").trim();
  const m = effortSuffix.exec(s);
  if (!m) return { base: s, effort: "" };
  return { base: s.slice(0, -m[0].length), effort: m[1] };
}

// parseModelsCLI parses `agy models` stdout into deduplicated base models with
// their supported efforts (matching ACP configOptions).
export function parseModelsCLI(stdout) {
  const byBase = new Map();
  for (const raw of String(stdout || "").split("\n")) {
    const clean = raw.replace(/\r/g, "").trim();
    const m = /^([a-z0-9][a-z0-9._-]+)\s+(.+)$/i.exec(clean);
    if (!m) continue;
    const [, slug, label] = m;
    const { base, effort } = splitModelSlug(slug);
    const displayName = label.replace(/\s*\((Low|Medium|High|XHigh|Max)\)\s*$/i, "").trim() || base;
    let entry = byBase.get(base);
    if (!entry) {
      entry = { value: base, name: displayName, model: base, efforts: [] };
      byBase.set(base, entry);
    }
    if (effort && !entry.efforts.includes(effort)) entry.efforts.push(effort);
  }
  return [...byBase.values()];
}

const openCodeModelLine = /^[a-z0-9][a-z0-9._-]*\/[a-z0-9][a-z0-9._:/-]*$/i;
const PREFERRED_OPENCODE_MODEL = "opencode/deepseek-v4.1-flash-free";

function openCodeModelRank(id) {
  if (id === PREFERRED_OPENCODE_MODEL) return 0;
  if (id.startsWith("opencode/")) return 1;
  return 2;
}

// parseOpenCodeModelsCLI parses `opencode models` stdout (one provider/model
// per non-empty line), placing opencode/* models first (deepseek-v4.1-flash-free
// first if present, then the rest of opencode/* sorted, then other providers).
export function parseOpenCodeModelsCLI(stdout) {
  const seen = new Set();
  for (const raw of String(stdout || "").split("\n")) {
    const clean = raw.replace(/\r/g, "").trim();
    if (!openCodeModelLine.test(clean)) continue;
    seen.add(clean);
  }
  const sorted = [...seen].sort((a, b) => {
    const ra = openCodeModelRank(a);
    const rb = openCodeModelRank(b);
    if (ra !== rb) return ra - rb;
    return a < b ? -1 : a > b ? 1 : 0;
  });
  return sorted.map((id) => ({ value: id, name: id, model: id }));
}

const CODEX_DEFAULT_MODELS = [
  "gpt-6-astra",
  "gpt-6-sol",
  "gpt-6-luna",
  "gpt-5.6-sol",
  "gpt-5.6-terra",
  "gpt-5.6-luna",
  "gpt-5.5",
];

function parseCodexModelEntry(m, seen) {
  if (!m || m.visibility === "hide") return null;
  const slug = String(m.slug || "").trim();
  if (!slug || seen.has(slug)) return null;
  seen.add(slug);
  const efforts = [];
  const levels = Array.isArray(m.supported_reasoning_levels) ? m.supported_reasoning_levels : [];
  for (const lvl of levels) {
    const e = String(lvl?.effort || "").trim();
    if (e && !efforts.includes(e)) efforts.push(e);
  }
  const entry = { value: slug, name: String(m.display_name || slug), model: slug };
  if (efforts.length) entry.efforts = efforts;
  return entry;
}

// parseCodexModelsCache parses ~/.codex/models_cache.json into ccmux model
// descriptors, excluding models with visibility === "hide" and falling back
// to CODEX_DEFAULT_MODELS when the cache is missing, invalid, or empty.
export function parseCodexModelsCache(jsonText, warn = () => {}) {
  const fallback = () => CODEX_DEFAULT_MODELS.map((slug) => ({ value: slug, name: slug, model: slug }));
  if (!jsonText || !String(jsonText).trim()) return fallback();
  let parsed;
  try {
    parsed = JSON.parse(String(jsonText));
  } catch (err) {
    warn(`codex models_cache.json is not valid JSON (${err && err.message ? err.message : err}); using built-in defaults`);
    return fallback();
  }
  const raw = Array.isArray(parsed?.models) ? parsed.models : [];
  const seen = new Set();
  const out = raw.map((m) => parseCodexModelEntry(m, seen)).filter(Boolean);
  return out.length ? out : fallback();
}

function findEffortConfigOption(result) {
  const cfg = Array.isArray(result?.configOptions) ? result.configOptions : [];
  return cfg.find((c) => c.id === "thought_level" || c.id === "effort" || c.category === "thought_level") || null;
}

// effortConfigIdFromSessionResult returns the ACP configOption id used to
// switch reasoning effort (Antigravity uses "thought_level", OpenCode uses "effort").
export function effortConfigIdFromSessionResult(result, fallback = "thought_level") {
  const effortOpt = findEffortConfigOption(result);
  return effortOpt?.id ? String(effortOpt.id) : fallback;
}

function modelsFromAvailableModels(available, runtime) {
  if (runtime === "opencode" || runtime === "codex") {
    return available.map((a) => {
      const id = String(a.modelId || "");
      return { value: id, name: String(a.name || id), model: id };
    }).filter((m) => m.value);
  }
  const seen = new Map();
  for (const a of available) {
    const { base, effort } = splitModelSlug(a.modelId);
    let entry = seen.get(base);
    if (!entry) {
      const name = String(a.name || base).replace(/\s*\((Low|Medium|High|XHigh|Max)\)\s*$/i, "").trim();
      entry = { value: base, name, model: base, efforts: [] };
      seen.set(base, entry);
    }
    if (effort && !entry.efforts.includes(effort)) entry.efforts.push(effort);
  }
  return [...seen.values()];
}

// infoFromSessionResult extracts ccmux session.info fields from an ACP
// session/new or session/load result.
export function infoFromSessionResult(result, agentVersion = "", runtime = "antigravity") {
  const rt = runtime === "opencode" ? "opencode" : runtime === "codex" ? "codex" : "antigravity";
  const info = { runtime: rt };
  if (agentVersion) {
    if (rt === "opencode") info.opencodeVersion = agentVersion;
    else if (rt === "codex") info.codexVersion = agentVersion;
    else info.agyVersion = agentVersion;
  }
  const cfg = Array.isArray(result?.configOptions) ? result.configOptions : [];
  const effortOpt = findEffortConfigOption(result);
  const modelOpt = cfg.find((c) => c.id === "model" || c.category === "model");
  const modeOpt = cfg.find((c) => c.id === "mode" || c.category === "mode");
  const efforts = effortOpt && Array.isArray(effortOpt.options) ? effortOpt.options.map((o) => String(o.value)) : [];

  if (modelOpt && Array.isArray(modelOpt.options) && modelOpt.options.length) {
    info.models = modelOpt.options.map((o) => {
      const m = { value: String(o.value), name: String(o.name || o.value), model: String(o.value) };
      if (efforts.length) m.efforts = efforts;
      return m;
    });
    if (modelOpt.currentValue) info.model = String(modelOpt.currentValue);
  } else if (result?.models?.availableModels) {
    info.models = modelsFromAvailableModels(result.models.availableModels, rt);
    if (result.models.currentModelId) {
      info.model = (rt === "opencode" || rt === "codex") ? String(result.models.currentModelId) : splitModelSlug(result.models.currentModelId).base;
    }
  }

  if (effortOpt?.currentValue) info.effort = String(effortOpt.currentValue);
  const rawMode = modeOpt?.currentValue || result?.modes?.currentModeId || "";
  if (rawMode) info.permissionMode = acpToCcmuxMode(rawMode);
  return info;
}

// commandListFromACP converts ACP availableCommands to ccmux's commandList shape.
export function commandListFromACP(commands) {
  const seen = new Set();
  const out = [];
  for (const c of commands || []) {
    const name = String(c?.name || "").replace(/^\//, "");
    if (!name || seen.has(name)) continue;
    seen.add(name);
    out.push({ name, description: String(c.description || ""), hint: String(c.input?.hint || "") });
  }
  return out;
}

// toolNameOf maps an ACP toolCall onto a readable tool name: the name agy
// gives it (every tool_call carries one, seen live on agy 1.5.25: run_command,
// invoke_subagent, ask_question, read_file, write_file), else one from its
// kind, else its title.
const plainName = /^[A-Za-z0-9_.:-]+$/;
const kindNames = { execute: "run_command", edit: "edit_file", read: "read_file", search: "search", fetch: "fetch" };
export function toolNameOf(tc) {
  if (!tc) return "tool";
  if (tc.name && plainName.test(tc.name)) return String(tc.name);
  if (kindNames[tc.kind]) return kindNames[tc.kind];
  if (tc.title && plainName.test(tc.title)) return tc.title;
  const raw = tc.rawInput && typeof tc.rawInput === "object" ? tc.rawInput : {};
  if (raw.CommandLine || raw.command || raw.cmd) return "run_command";
  return tc.title || tc.kind || "tool";
}

function commandLineOf(input) {
  for (const v of [input.CommandLine, input.command, input.cmd]) {
    if (typeof v === "string" && v.trim()) return v;
    if (Array.isArray(v)) {
      const s = v.filter((x) => typeof x === "string" && x.length > 0).join(" ");
      if (s.trim()) return s;
    }
  }
  return "";
}

function firstLine(s) {
  return String(s || "").split("\n")[0].slice(0, 120);
}

const CARD_CHARS = 2000;
function capped(s) {
  return s.length > CARD_CHARS ? `${s.slice(0, CARD_CHARS)}… (${s.length - CARD_CHARS} more characters)` : s;
}

// askedAbout is what a permission card says the tool would do: the whole
// command, since a card that shows only its first line would get a yes for
// the rest; an MCP tool's server, name and arguments; else agy's title.
function askedAbout(tc, input, tool) {
  const line = commandLineOf(input);
  if (line) return capped(line);
  if (tool === "call_mcp_tool") return capped(`${input.ServerName}: ${input.ToolName} ${JSON.stringify(input.Arguments ?? {})}`);
  if (tool.startsWith("mcp_")) return capped(`${tool} ${JSON.stringify(input)}`);
  return firstLine(tc.title || input.Path || input.TargetFile || tool);
}

// permissionFromACP turns an ACP session/request_permission payload into a
// ccmux permission card + option-id lookup for the reply. When opts.noAlways
// is set (e.g. a fenced OpenCode session without a PreToolUse hook), "Always"
// is suppressed so the runtime keeps asking on every call for fence checks.
export function permissionFromACP(id, sessionID, params, opts = {}) {
  const tc = params?.toolCall || {};
  const input = tc.rawInput && typeof tc.rawInput === "object" ? tc.rawInput : {};
  const tool = toolNameOf(tc);
  const options = Array.isArray(params?.options) ? params.options : [];
  const isAlwaysOption = (o) => o.kind === "allow_always"
    || /always/i.test(`${o.kind || ""} ${o.optionId || ""} ${o.name || ""}`);
  const allowOnce = options.find((o) => o.kind === "allow_once")
    || options.find((o) => /allow/i.test(`${o.kind || ""} ${o.optionId || ""}`) && !isAlwaysOption(o));
  const allowAlways = opts.noAlways ? null : options.find((o) => o.kind === "allow_always");
  const rejectOnce = options.find((o) => o.kind === "reject_once") || options.find((o) => /reject|deny/i.test(o.kind || o.optionId || ""));
  const request = {
    id,
    sessionID,
    permission: tool,
    patterns: [askedAbout(tc, input, tool)],
    always: allowAlways ? ["*"] : [],
    metadata: { input, title: tc.title || "", description: tc.title || "" },
    tool: { messageID: "", callID: tc.toolCallId || "" },
  };
  return {
    request,
    effectiveReply(reply) {
      if (reply === "cancel") return "cancel";
      if (reply === "always" && allowAlways) return "always";
      if ((reply === "once" || reply === "always") && allowOnce) return "once";
      if (rejectOnce) return "reject";
      return "cancel";
    },
    resolveReply(reply) {
      if (reply === "cancel") return { outcome: { outcome: "cancelled" } };
      if (reply === "always" && allowAlways) return { outcome: { outcome: "selected", optionId: allowAlways.optionId } };
      if ((reply === "once" || reply === "always") && allowOnce) return { outcome: { outcome: "selected", optionId: allowOnce.optionId } };
      if (rejectOnce) return { outcome: { outcome: "selected", optionId: rejectOnce.optionId } };
      return { outcome: { outcome: "cancelled" } };
    },
  };
}

// questionFromACP lives in acpquestion.mjs; it is said here too, where the
// other cards are.
export { questionFromACP } from "./acpquestion.mjs";

const msgEvent = (turn) => ({ type: "message.updated", properties: { sessionID: turn.info.sessionID, info: turn.info } });
const partEvent = (part) => ({ type: "message.part.updated", properties: { sessionID: part.sessionID, part } });

const toolStatusMap = { pending: "running", in_progress: "running", running: "running", completed: "completed", failed: "error", error: "error" };
const todoStatusMap = { pending: "pending", in_progress: "in_progress", completed: "completed", done: "completed" };
const TRANSCRIPT_CACHE_VERSION = 1;

function validCachedTurn(t) {
  return !!(t && typeof t === "object" && t.info && typeof t.info.id === "string" && typeof t.info.role === "string" && Array.isArray(t.parts));
}

function validCachedTodo(t) {
  return !!(t && typeof t === "object" && typeof t.text === "string");
}

// ACPTranscript maintains the RichTranscript-compatible conversation list for
// an Antigravity ACP session and produces SSE events on every incremental update.
export class ACPTranscript {
  constructor(sessionID, now = () => Date.now(), media = null) {
    this.sessionID = sessionID;
    this.now = now;
    this.media = media;
    this.turns = [];
    this.byID = new Map();
    this.byCall = new Map();
    this.todos = [];
    this.seq = 0;
    this.activeAssistant = null;
    this.activeUser = null;
  }

  messages() {
    return this.turns.map((t) => ({ info: t.info, parts: t.parts.map((p) => ({ ...p })) }));
  }

  serialize(acpSessionId = "") {
    return {
      version: TRANSCRIPT_CACHE_VERSION,
      acpSessionId: String(acpSessionId || ""),
      seq: this.seq,
      turns: JSON.parse(JSON.stringify(this.turns)),
      todos: JSON.parse(JSON.stringify(this.todos)),
    };
  }

  restore(saved, expectedAcpSessionId = "") {
    if (!saved || typeof saved !== "object" || saved.version !== TRANSCRIPT_CACHE_VERSION) return false;
    if (expectedAcpSessionId && saved.acpSessionId !== expectedAcpSessionId) return false;
    if (!Array.isArray(saved.turns) || !saved.turns.every(validCachedTurn)) return false;
    const turns = JSON.parse(JSON.stringify(saved.turns));
    const byID = new Map();
    const byCall = new Map();
    for (const turn of turns) {
      turn.info.sessionID = this.sessionID;
      byID.set(turn.info.id, turn);
      for (const part of turn.parts) {
        if (!part || typeof part !== "object") continue;
        part.sessionID = this.sessionID;
        if (part.type === "tool" && part.callID) byCall.set(part.callID, part);
      }
    }
    const todos = Array.isArray(saved.todos) ? JSON.parse(JSON.stringify(saved.todos.filter(validCachedTodo))) : [];
    this.turns = turns;
    this.byID = byID;
    this.byCall = byCall;
    this.todos = todos;
    this.seq = Number.isInteger(saved.seq) && saved.seq >= 0 ? saved.seq : turns.length;
    this.activeAssistant = null;
    this.activeUser = null;
    return true;
  }

  nextID() {
    return String(++this.seq) + "-" + this.now().toString(36);
  }

  ensureTurn(id, role) {
    let turn = this.byID.get(id);
    if (turn) return turn;
    turn = { info: { id, sessionID: this.sessionID, role, time: { created: this.now() } }, parts: [] };
    this.turns.push(turn);
    this.byID.set(id, turn);
    return turn;
  }

  currentAssistant() {
    for (let i = this.turns.length - 1; i >= 0; i--) {
      const t = this.turns[i];
      if (t.info.role !== "note") return t.info.role === "assistant" ? t : null;
    }
    return null;
  }

  startAssistantTurn() {
    this.activeUser = null;
    if (this.activeAssistant) return { turn: this.activeAssistant, events: [] };
    const turn = this.ensureTurn("asst_" + this.nextID(), "assistant");
    this.activeAssistant = turn;
    return { turn, events: [msgEvent(turn)] };
  }

  endAssistantTurn() {
    this.activeAssistant = null;
  }

  userTurn(text, id, files = []) {
    this.activeAssistant = null;
    this.activeUser = null;
    const turn = this.ensureTurn(id || "usr_" + this.nextID(), "user");
    const part = { id: turn.info.id + ".0", messageID: turn.info.id, sessionID: this.sessionID, type: "text", text: String(text || "") };
    turn.parts.push(part);
    const events = [msgEvent(turn), partEvent(part)];
    for (const f of files) {
      const file = { id: turn.info.id + "." + turn.parts.length, messageID: turn.info.id, sessionID: this.sessionID, type: "file", mime: f.mime, name: f.name };
      turn.parts.push(file);
      events.push(partEvent(file));
    }
    return events;
  }

  shellTurn(id, shell) {
    const turn = this.ensureTurn(id, "note");
    const part = {
      id: id + ".0", messageID: id, sessionID: this.sessionID, type: "shell",
      command: shell.command || "", stdout: shell.stdout || "", stderr: shell.stderr || "", code: shell.code || 0,
    };
    if (shell.running) part.running = true;
    turn.parts = [part];
    return [msgEvent(turn), partEvent(part)];
  }

  note(text, level = "notice") {
    if (!text) return [];
    const turn = this.ensureTurn("note_" + this.nextID(), "note");
    turn.info.level = level;
    const part = { id: turn.info.id + ".0", messageID: turn.info.id, sessionID: this.sessionID, type: "text", text: String(text) };
    turn.parts = [part];
    return [msgEvent(turn), partEvent(part)];
  }

  finishTurn(error) {
    const turn = this.currentAssistant();
    this.activeAssistant = null;
    if (!error || !turn || turn.info.error) return [];
    turn.info.error = { name: "error", data: { message: error } };
    return [msgEvent(turn)];
  }

  errorTurn(error) {
    this.activeAssistant = null;
    const turn = this.ensureTurn("err_" + this.nextID(), "assistant");
    turn.info.error = { name: "error", data: { message: error } };
    return [msgEvent(turn)];
  }

  // appendChunk appends text or reasoning onto the current assistant turn's
  // last part if its kind matches, else creates a new part.
  appendChunk(kind, text, messageId = "") {
    if (!text) return [];
    const { turn, events } = this.startAssistantTurn();
    if (messageId) turn.info.acpMessageId = String(messageId);
    const last = turn.parts[turn.parts.length - 1];
    if (last && last.type === kind) {
      last.text += text;
      return [...events, { type: "message.part.delta", properties: { sessionID: this.sessionID, messageID: turn.info.id, partID: last.id, field: "text", delta: text } }];
    }
    const part = { id: turn.info.id + "." + turn.parts.length, messageID: turn.info.id, sessionID: this.sessionID, type: kind, text };
    if (kind === "text") part.at = this.now();
    turn.parts.push(part);
    return [...events, partEvent(part)];
  }

  // applyUserChunk handles replayed user messages during ACP session/load.
  applyUserChunk(content) {
    this.activeAssistant = null;
    // ccmux's own notes on top of a prompt (acphandover.mjs) are not the person's.
    const text = content?.type === "text" ? stripNotes(content.text) : "";
    if (!text && content?.type !== "image") return [];
    if (!this.activeUser) {
      if (text) {
        const { shells, rest } = splitHeld(text);
        if (shells.length) {
          const base = "usr_" + this.nextID();
          const evs = shells.flatMap((sh, i) => this.shellTurn(`${base}.sh${i}`, sh));
          if (rest) {
            const turn = this.ensureTurn(base, "user");
            this.activeUser = turn;
            const part = { id: base + ".0", messageID: base, sessionID: this.sessionID, type: "text", text: rest };
            turn.parts.push(part);
            evs.push(msgEvent(turn), partEvent(part));
          }
          return evs;
        }
      }
      const turn = this.ensureTurn("usr_" + this.nextID(), "user");
      this.activeUser = turn;
      const evs = [msgEvent(turn)];
      if (text) {
        const part = { id: turn.info.id + ".0", messageID: turn.info.id, sessionID: this.sessionID, type: "text", text };
        turn.parts.push(part);
        evs.push(partEvent(part));
      } else if (content?.type === "image" && this.media && content.data) {
        const mime = content.mimeType || "image/png";
        const name = this.media.put(content.data, mime);
        if (name) {
          const part = { id: turn.info.id + ".0", messageID: turn.info.id, sessionID: this.sessionID, type: "file", mime, name };
          turn.parts.push(part);
          evs.push(partEvent(part));
        }
      }
      return evs;
    }
    const turn = this.activeUser;
    if (text) {
      const last = turn.parts[turn.parts.length - 1];
      if (last && last.type === "text") {
        last.text += text;
        return [{ type: "message.part.delta", properties: { sessionID: this.sessionID, messageID: turn.info.id, partID: last.id, field: "text", delta: text } }];
      }
      const part = { id: turn.info.id + "." + turn.parts.length, messageID: turn.info.id, sessionID: this.sessionID, type: "text", text };
      turn.parts.push(part);
      return [partEvent(part)];
    }
    if (content?.type === "image" && this.media && content.data) {
      const mime = content.mimeType || "image/png";
      const name = this.media.put(content.data, mime);
      if (name) {
        const part = { id: turn.info.id + "." + turn.parts.length, messageID: turn.info.id, sessionID: this.sessionID, type: "file", mime, name };
        turn.parts.push(part);
        return [partEvent(part)];
      }
    }
    return [];
  }

  applyToolCall(update) {
    const { turn, events } = this.startAssistantTurn();
    const callID = String(update.toolCallId || "call_" + this.nextID());
    let part = this.byCall.get(callID);
    if (!part) {
      const tool = toolNameOf(update);
      part = {
        id: turn.info.id + "." + turn.parts.length,
        messageID: turn.info.id,
        sessionID: this.sessionID,
        type: "tool",
        tool,
        callID,
        state: {
          status: toolStatusMap[update.status] || "running",
          input: update.rawInput && typeof update.rawInput === "object" ? update.rawInput : {},
          output: "",
          title: firstLine(update.title || tool),
        },
      };
      turn.parts.push(part);
      this.byCall.set(callID, part);
    }
    this.mergeToolUpdate(part, update);
    return [...events, partEvent(part)];
  }

  mergeToolUpdate(part, update) {
    if (update.status && toolStatusMap[update.status]) part.state.status = toolStatusMap[update.status];
    if (update.title) part.state.title = firstLine(update.title);
    if (update.rawInput && typeof update.rawInput === "object" && Object.keys(update.rawInput).length) {
      part.state.input = update.rawInput;
    }
    const texts = [];
    const images = [];
    const diffs = [];
    for (const item of Array.isArray(update.content) ? update.content : []) {
      if (!item) continue;
      if (item.type === "diff") {
        diffs.push(item);
      } else if (item.type === "content" && item.content) {
        if (item.content.type === "text" && item.content.text) texts.push(item.content.text);
        if (item.content.type === "image" && item.content.data && this.media) {
          const mime = item.content.mimeType || "image/png";
          const name = this.media.put(item.content.data, mime);
          if (name) images.push({ mime, name });
        }
      } else if (item.type === "text" && item.text) {
        texts.push(item.text);
      }
    }
    if (diffs.length) {
      const merged = mergeDiffsFromACP(diffs);
      if (merged) part.state.diff = merged;
    }
    if (texts.length) {
      const joined = texts.join("\n");
      if (part.state.status === "error") part.state.error = joined;
      else part.state.output = joined;
    } else if (update.rawOutput !== undefined && update.rawOutput !== null && (part.state.status === "error" || !part.state.output)) {
      const s = typeof update.rawOutput === "string" ? update.rawOutput : JSON.stringify(update.rawOutput);
      if (part.state.status === "error") part.state.error = s;
      else part.state.output = s;
    }
    if (images.length) part.state.images = images;
  }

  // applyUpdate folds one ACP session/update payload and returns
  // { events, infoPatch?, context? }.
  applyUpdate(update) {
    if (!update || typeof update !== "object") return { events: [] };
    switch (update.sessionUpdate) {
      case "user_message_chunk":
        return { events: this.applyUserChunk(update.content) };
      case "agent_thought_chunk":
        return { events: this.appendChunk("reasoning", update.content?.text || "", update.messageId || "") };
      case "agent_message_chunk":
        return { events: this.appendChunk("text", update.content?.text || "", update.messageId || "") };
      case "session_info_update":
        return update.title ? { events: [], infoPatch: { title: String(update.title) } } : { events: [] };
      case "tool_call":
      case "tool_call_update":
        return { events: this.applyToolCall(update) };
      case "plan": {
        this.todos = (update.entries || []).map((e, i) => ({
          id: String(i + 1),
          text: String(e.content || ""),
          status: todoStatusMap[e.status] || "pending",
        }));
        return { events: [{ type: "session.todos", properties: { sessionID: this.sessionID, todos: this.todos } }] };
      }
      case "available_commands_update":
        return { events: [], infoPatch: { commands: commandListFromACP(update.availableCommands) } };
      case "current_mode_update":
        return { events: [], infoPatch: { permissionMode: acpToCcmuxMode(update.currentModeId) } };
      case "config_option_update": {
        const infoPatch = infoFromSessionResult({ configOptions: update.configOptions });
        delete infoPatch.runtime;
        return { events: [], infoPatch };
      }
      case "usage_update": {
        const used = Number(update.used) || 0;
        const max = Number(update.size) || 0;
        const percent = max > 0 ? Math.round((used / max) * 100) : 0;
        return { events: [], context: { used, max, percent } };
      }
      default:
        return { events: [] };
    }
  }
}
