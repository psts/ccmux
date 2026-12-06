// Antigravity ACP session runner agent: implements the exact routes.mjs
// surface over `agy acp` (ACPClient + ACPTranscript + LoadoutBridge) so ccmux's
// supervisor, event relay, peer bus, and Threads UI work identically to Claude.
import { randomUUID, randomInt } from "node:crypto";
import { dirname, join } from "node:path";
import { RUNNER_PROTOCOL, EventLog, loadState, saveState } from "../claudeserve/runnerstate.mjs";
import { RunnerTurns } from "../claudeserve/runnerturns.mjs";
import { MediaStore, inMedia, mimeFor } from "../claudeserve/media.mjs";
import { parseLoadout, describeLoadout } from "../claudeserve/loadout.mjs";
import { wallVerdict } from "../claudeserve/walls.mjs";
import { readOnlyVerdict } from "../claudeserve/readonly.mjs";
import { shellRun, showHeld, withHeld } from "../claudeserve/shellmode.mjs";
import { refusal } from "../claudeserve/rewind.mjs";
import { MODES, EFFORTS } from "../claudeserve/sessionself.mjs";
import { questionCardText } from "../claudeserve/translate.mjs";
import { ACPClient } from "./acpclient.mjs";
import {
  ACPTranscript,
  infoFromSessionResult,
  permissionFromACP,
  questionFromACP,
  ccmuxToAcpMode,
  acpToCcmuxMode,
  splitModelSlug,
  toolNameOf,
} from "./acptranslate.mjs";
import { LiveTasks } from "./acptasks.mjs";
import { buildAcpMcpServers, materializeLoadoutDir, buildSystemPromptAppend } from "./loadoutbridge.mjs";

const askAlphabet = "abcdefghijkmnopqrstuvwxyz";
function askID() {
  let id = "";
  for (let i = 0; i < 5; i++) id += askAlphabet[randomInt(askAlphabet.length)];
  return id;
}

// mapToolForFence maps Antigravity tool names onto the Claude names that
// readonly.mjs and walls.mjs inspect so the exact same fences hold. A name
// not listed here falls back on the call's kind.
const fenceRun = new Set(["run_command", "bash"]);
const fenceEdit = new Set(["edit_file", "replace_file_content", "multi_replace_file_content"]);
const fenceWrite = new Set(["write_file", "create_file", "write_to_file"]);
const fenceRead = new Set(["read_file", "view_file"]);
function fenceName(name, kind) {
  const lower = String(name || "").toLowerCase();
  if (fenceRun.has(lower) || kind === "execute") return "Bash";
  if (fenceEdit.has(lower) || kind === "edit") return "Edit";
  if (fenceWrite.has(lower) || kind === "delete" || kind === "move") return "Write";
  if (fenceRead.has(lower) || kind === "read") return "Read";
  return name;
}

export function mapToolForFence(name, input, tc) {
  const raw = input && typeof input === "object" ? { ...input } : {};
  const locPath = Array.isArray(tc?.locations) && tc.locations[0] && tc.locations[0].path;
  if (!raw.file_path) raw.file_path = raw.TargetFile || raw.Path || raw.AbsolutePath || raw.path || locPath || "";
  if (raw.CommandLine && !raw.command) raw.command = raw.CommandLine;
  return { name: fenceName(name, tc?.kind), input: raw };
}

function isPeersTool(tool, tc) {
  const name = String(tool || "").toLowerCase();
  const title = String(tc?.title || "").toLowerCase();
  const srv = String(tc?.serverName || tc?.rawInput?.server_name || "").toLowerCase();
  return srv === "claude-peers" || name.startsWith("mcp__claude-peers") || name.startsWith("claude-peers") || title.startsWith("claude-peers");
}

export class AgyAgent {
  constructor(o, deps) {
    this.o = o;
    this.sdk = deps;
    this.out = deps.out;
    this.fetch = deps.fetch;
    this.cwd = deps.cwd;
    this.sid = o.session || o.sessionAuto || randomUUID();
    this.state = loadState(o.state, deps.readFile, (w) => this.log("! " + w));
    this.turns = o.socket ? new RunnerTurns(this.state) : null;
    this.events = new EventLog();
    this.boot = randomUUID();
    this.systemBrief = o.systemPromptFile ? deps.readFile(o.systemPromptFile, "utf8") : "";
    this.loadout = o.loadout ? parseLoadout(deps.readFile(o.loadout, "utf8")) : null;
    if (this.loadout) this.log("⚙ " + describeLoadout(this.loadout));
    this.media = o.socket && o.media ? new MediaStore(o.media, deps.mediaFS, (w) => this.log("! " + w)) : null;
    this.transcript = new ACPTranscript(this.sid, undefined, this.media);
    this.tasks = new LiveTasks();
    this.info = { runtime: "antigravity" };
    this.result = o.socket ? this.state.resultFor(this.sid) : null;
    this.suggestion = "";
    this.clients = new Set();
    this.permissions = new Map();
    this.questions = new Map();
    this.pending = "";
    this.queued = new Set();
    this.promptQueue = [];
    this.draining = false;
    this.busy = false;
    this.interrupting = false;
    this.rewound = false;
    this.shells = 0;
    this.autoApprove = o.permissionMode === "auto";
    this.acceptEditsMode = o.permissionMode === "acceptEdits";
    this.hasFence = !!(o.readOnly || o.keepOut || o.keepOutFiles || (o.writeRoots && o.writeRoots.length));
    this.daemon = deps.env.CCMUX_DAEMON_URL;
    this.pane = deps.env.CCMUX_PANE_ID;
    this.paneToken = deps.env.CCMUX_PANE_TOKEN || "";
    this.signalDown = false;
    this.askDown = false;
    this.acp = null;
    this.acpSessionId = this.state.acpSessionFor(this.sid);
    this.agyVersion = "";
    this.readyPromise = null;
    this.stopping = false;
    this.loadoutDir = "";
  }

  log(line) {
    this.out(line + "\n");
  }

  persist() {
    if (!this.o.state) return;
    try {
      saveState(this.o.state, this.state, { writeFile: this.sdk.writeFile, rename: this.sdk.rename });
    } catch (err) {
      this.log("! state file: " + (err && err.message ? err.message : String(err)));
    }
  }

  broadcast(ev) {
    const seq = this.events.push(ev);
    const idLine = this.o.socket ? "id: " + seq + "\n" : "";
    const line = idLine + "data: " + JSON.stringify(ev) + "\n\n";
    for (const res of this.clients) res.write(line);
  }

  emit(events) {
    for (const ev of events) this.broadcast(ev);
  }

  learn(patch) {
    if (!patch || !Object.keys(patch).length) return;
    const next = { ...this.info, ...patch, runtime: "antigravity" };
    if (JSON.stringify(next) === JSON.stringify(this.info)) return;
    this.info = next;
    this.broadcast({ type: "session.info", properties: { sessionID: this.sid, info: this.info } });
  }

  setBusy(v) {
    if (this.busy === v) return;
    this.busy = v;
    this.signal(v ? "busy" : "idle");
  }

  async post(route, body) {
    const headers = { "content-type": "application/json" };
    if (this.paneToken) headers.authorization = `Bearer ${this.paneToken}`;
    try {
      const r = await this.fetch(`${this.daemon}/v1/panes/${this.pane}/${route}`, {
        method: "POST", headers, body: JSON.stringify(body),
      });
      const data = (await r.json?.().catch(() => null)) || {};
      if (r.ok) return { failure: "", data };
      return { failure: `HTTP ${r.status}${data.error ? ": " + data.error : ""}`, data };
    } catch (err) {
      return { failure: err && err.message ? err.message : String(err), data: {} };
    }
  }

  async signal(state) {
    if (!this.daemon || !this.pane) return;
    const { failure } = await this.post("agent-signal", { state });
    if (!failure) {
      this.signalDown = false;
      return;
    }
    if (!this.signalDown) this.log(`! daemon signal ${state}: ${failure}`);
    this.signalDown = true;
  }

  async relayAsk(body) {
    if (!this.daemon || !this.pane) return;
    const { failure, data } = await this.post("agent-ask", body);
    if (!failure) {
      this.askDown = false;
      const n = Number(data.relayed_to) || 0;
      this.log(n ? `↔ card ${body.id} relayed to ${n} peer(s)` : `↔ card ${body.id} reached no peer`);
      return;
    }
    if (!this.askDown) this.log(`! card relay to the bus: ${failure}`);
    this.askDown = true;
  }

  // --- ACP lifecycle ---

  buildClient() {
    const pluginDirs = this.loadout ? this.loadout.pluginDirs : [];
    const baseStateDir = this.o.state ? dirname(this.o.state) : "";
    if (baseStateDir && pluginDirs.length && this.sdk.bridgeFS) {
      this.loadoutDir = materializeLoadoutDir(
        join(baseStateDir, `${this.sid}.agy-loadout`),
        pluginDirs,
        this.sdk.bridgeFS,
        (w) => this.log(w),
      );
    }
    const args = ["acp"];
    for (const d of this.o.addDirs || []) args.push("--add-dir", d);
    if (this.loadoutDir) args.push("--add-dir", this.loadoutDir);
    if (this.o.sandbox) args.push("--sandbox");
    const factory = this.sdk.createACPClient || ((opts) => new ACPClient(opts));
    return factory({
      bin: this.o.agy || "agy",
      args,
      cwd: this.cwd,
      env: this.sdk.env,
      spawn: this.sdk.spawn,
      onUpdate: (params) => this.onAcpUpdate(params),
      onRequest: (method, params) => this.onAcpRequest(method, params),
      onStderr: (chunk) => this.sdk.err(chunk),
      onExit: (code, signal) => this.onAcpExit(code, signal),
    });
  }

  onAcpExit(code, signal) {
    if (this.stopping) return;
    this.log(`! agy acp stopped (code=${code}, signal=${signal || "none"}); ending runner to restart and resume`);
    this.sdk.exit(1);
  }

  ensureReady() {
    if (this.readyPromise) return this.readyPromise;
    this.readyPromise = this.connectAndOpen().catch((err) => {
      this.readyPromise = null;
      throw err;
    });
    return this.readyPromise;
  }

  async connectAndOpen() {
    if (!this.acp) this.acp = this.buildClient();
    const init = await this.acp.initialize();
    this.agyVersion = String(init?.agentInfo?.version || "");
    const pluginDirs = this.loadout ? this.loadout.pluginDirs : [];
    const mcpServers = buildAcpMcpServers({
      loadout: this.loadout,
      pluginDirs,
      peersCommand: this.o.peersCommand,
      owner: !!this.o.socket && !!this.sdk.env.CCMUX_PANE_ID,
      env: this.sdk.env,
      fs: this.sdk.bridgeFS || { readFile: this.sdk.readFile },
      log: (w) => this.log(w),
    });
    const appendText = buildSystemPromptAppend({
      brief: this.systemBrief,
      cwd: this.cwd,
      home: this.sdk.env.HOME || "",
      fs: this.sdk.bridgeFS || { readFile: this.sdk.readFile },
    });
    const addDirs = [...(this.o.addDirs || [])];
    if (this.loadoutDir) addDirs.push(this.loadoutDir);

    let sessionRes;
    if (this.acpSessionId) {
      try {
        sessionRes = await this.acp.loadSession({
          sessionId: this.acpSessionId,
          cwd: this.cwd,
          mcpServers,
          ...(addDirs.length ? { additionalDirectories: addDirs } : {}),
          ...(appendText ? { _meta: { antigravity: { systemPrompt: { append: appendText } } } } : {}),
        });
      } catch (err) {
        this.log(`! could not load previous Antigravity session ${this.acpSessionId.slice(0, 8)} (${err.message}); opening a new one`);
        this.transcript = new ACPTranscript(this.sid, undefined, this.media);
        this.acpSessionId = "";
      }
    }
    if (!sessionRes) {
      const params = {
        cwd: this.cwd,
        mcpServers,
        ...(addDirs.length ? { additionalDirectories: addDirs } : {}),
        ...(appendText ? { _meta: { antigravity: { systemPrompt: { append: appendText } } } } : {}),
      };
      sessionRes = await this.acp.newSession(params);
      this.acpSessionId = String(sessionRes?.sessionId || "");
      if (this.acpSessionId) {
        this.state.setAcpSession(this.sid, this.acpSessionId);
        this.persist();
      }
    }

    const learned = infoFromSessionResult(sessionRes, this.agyVersion);
    learned.mcp = mcpServers.map((s) => ({ name: s.name, status: "connected" }));
    this.learn(learned);
    await this.applyInitialOptions();
    this.log(`⚙ ${this.o.agent || "session"} on antigravity (${this.info.model || "default"}, agy ${this.agyVersion || "?"})`);
  }

  async applyInitialOptions() {
    if (!this.acpSessionId) return;
    if (this.o.model) {
      const { base, effort } = splitModelSlug(this.o.model);
      if (base && base !== this.info.model) {
        try {
          await this.acp.setConfigOption(this.acpSessionId, "model", base);
          this.learn({ model: base });
        } catch (err) {
          this.log(`! could not set model ${base}: ${err.message}`);
        }
      }
      const wantEffort = this.o.effort || effort;
      if (wantEffort && wantEffort !== this.info.effort) {
        try {
          await this.acp.setConfigOption(this.acpSessionId, "thought_level", wantEffort);
          this.learn({ effort: wantEffort });
        } catch (err) {
          this.log(`! could not set effort ${wantEffort}: ${err.message}`);
        }
      }
    } else if (this.o.effort && this.o.effort !== this.info.effort) {
      try {
        await this.acp.setConfigOption(this.acpSessionId, "thought_level", this.o.effort);
        this.learn({ effort: this.o.effort });
      } catch (err) {
        this.log(`! could not set effort ${this.o.effort}: ${err.message}`);
      }
    }
    if (this.o.permissionMode) {
      const targetMode = this.hasFence && (this.o.permissionMode === "acceptEdits" || this.o.permissionMode === "auto")
        ? "default"
        : ccmuxToAcpMode(this.o.permissionMode);
      try {
        await this.acp.setMode(this.acpSessionId, targetMode);
        this.learn({ permissionMode: this.o.permissionMode });
      } catch (err) {
        this.log(`! could not set mode ${targetMode}: ${err.message}`);
      }
    }
  }

  onAcpUpdate(params) {
    const update = params?.update;
    if (!update) return;
    const { events, infoPatch, context } = this.transcript.applyUpdate(update);
    if (events && events.length) this.emit(events);
    if (infoPatch) this.learn(infoPatch);
    if (this.tasks.observe(update, toolNameOf)) this.learn({ tasks: this.tasks.list() });
    if (context) {
      this.result = { ...(this.result || {}), context };
      this.state.keepResult(this.sid, this.result);
      this.persist();
      this.broadcast({ type: "session.context", properties: { sessionID: this.sid, context } });
    }
  }

  async onAcpRequest(method, params) {
    if (method === "session/request_permission") return this.handlePermissionRequest(params);
    if (method === "elicitation/create" || method === "session/elicit") return this.handleQuestionRequest(params);
    throw new Error("unsupported ACP client request: " + method);
  }

  async handlePermissionRequest(params) {
    const tc = params?.toolCall || {};
    const mapped = mapToolForFence(toolNameOf(tc), tc.rawInput, tc);
    const card = permissionFromACP(askID(), this.sid, params);

    // Attached media files are always readable without a card.
    if (mapped.name === "Read" && this.o.socket && inMedia(this.o.media, mapped.input.file_path, this.cwd)) {
      return card.resolveReply("once");
    }

    // Thread read-only / keep-out fences (same contract as claudeserve).
    if (this.o.readOnly || this.o.keepOut || this.o.keepOutFiles) {
      const verdict = readOnlyVerdict(mapped.name, mapped.input, this.o, this.cwd);
      if (verdict) {
        const reason = verdict.move ? await this.askForWorktree(mapped.name) : verdict.deny;
        this.log(`read only: ${mapped.name} refused: ${reason}`);
        this.emit(this.transcript.note(reason, "warning"));
        return card.resolveReply("reject");
      }
    }

    // Write-root wall check.
    const wall = wallVerdict(mapped.name, mapped.input, this.o, this.cwd);
    if (wall && wall.deny) {
      this.log(`walls: ${mapped.name} refused: ${wall.deny}`);
      return card.resolveReply("reject");
    }
    const isEdit = mapped.name === "Edit" || mapped.name === "Write";
    if (wall === "allow" || this.autoApprove || (this.acceptEditsMode && isEdit) || (this.o.peersCommand && isPeersTool(card.request.permission, tc))) {
      return card.resolveReply("once");
    }

    const id = card.request.id;
    this.log(`? ${card.request.permission}: ${card.request.patterns[0]}`);
    return new Promise((resolve) => {
      this.permissions.set(id, { request: card.request, resolve: (reply) => resolve(card.resolveReply(reply)) });
      this.broadcast({ type: "permission.asked", properties: card.request });
      this.signal("permission");
      this.relayAsk({
        kind: "permission",
        id,
        tool: card.request.permission,
        description: card.request.metadata.description || card.request.patterns[0],
        preview: card.request.patterns[0],
      });
    });
  }

  async askForWorktree(tool) {
    const { failure, data } = await this.post("first-edit", { tool });
    if (failure) {
      return `ccmux: this session only reads in ${this.cwd} until it has its own worktree, and the worktree could not be made (${failure}). Nothing was changed.`;
    }
    if (data.notice) {
      this.state.note = String(data.notice);
      this.persist();
    }
    return String(data.message || "ccmux: this session is being moved into its own worktree and restarts there in a moment. Make this change again after the restart.");
  }

  handleQuestionRequest(params) {
    const card = questionFromACP(askID(), this.sid, params);
    const id = card.request.id;
    this.log(`? ${card.request.questions.map((q) => q.question).join(" / ")}`);
    return new Promise((resolve) => {
      this.questions.set(id, {
        request: card.request,
        resolveAnswers: (answers) => resolve(card.resolveAnswers(answers)),
        reject: () => resolve(card.reject()),
      });
      this.broadcast({ type: "question.asked", properties: card.request });
      this.signal("question");
      this.relayAsk({ kind: "question", id, text: questionCardText(card.request) });
    });
  }

  // endTasks clears the background work: a turn of agy's does not end
  // while any of it still runs (acptasks.mjs).
  endTasks() {
    if (this.tasks.clear()) this.learn({ tasks: [] });
  }

  // --- routes.mjs surface ---

  hello() {
    return {
      protocol: RUNNER_PROTOCOL,
      runtime: "antigravity",
      boot: this.boot,
      session: this.sid,
      busy: this.busy || this.shells > 0,
      turnOpen: !!this.turns && this.turns.busy(),
      seq: this.events.seq,
      model: this.info.model || this.o.model || "",
      claudeCode: "",
      sdk: this.agyVersion || "",
    };
  }

  snapshot() {
    return {
      protocol: RUNNER_PROTOCOL,
      boot: this.boot,
      seq: this.events.seq,
      session: this.sid,
      busy: this.busy,
      messages: this.transcript.messages(),
      permissions: this.pendingPermissions(),
      questions: this.pendingQuestions(),
      info: this.info,
      result: this.result,
      todos: this.transcript.todos || [],
      sdk: this.agyVersion || "",
      suggestion: "",
    };
  }

  delivered(ids) {
    return (ids || []).filter((id) => this.state.isDelivered(id));
  }

  pendingPermissions() {
    return [...this.permissions.values()].map((p) => p.request);
  }

  pendingQuestions() {
    return [...this.questions.values()].map((q) => q.request);
  }

  replyPermission(id, reply) {
    const p = this.permissions.get(id);
    if (!p) return false;
    this.permissions.delete(id);
    p.resolve(reply);
    this.broadcast({ type: "permission.replied", properties: { sessionID: this.sid, requestID: id, reply } });
    this.signal("replied");
    return true;
  }

  replyQuestion(id, answers) {
    const q = this.questions.get(id);
    if (!q) return false;
    this.questions.delete(id);
    q.resolveAnswers(answers);
    this.broadcast({ type: "question.replied", properties: { sessionID: this.sid, requestID: id } });
    this.signal("replied");
    return true;
  }

  rejectQuestion(id) {
    const q = this.questions.get(id);
    if (!q) return false;
    this.questions.delete(id);
    q.reject();
    this.broadcast({ type: "question.rejected", properties: { sessionID: this.sid, requestID: id } });
    this.signal("replied");
    return true;
  }

  prompt(text, id = "", images = []) {
    if (this.rewound) return false;
    if (id && (this.state.isDelivered(id) || this.queued.has(id))) return false;
    const uuid = id || randomUUID();
    this.queued.add(uuid);
    const held = this.turns ? this.state.takeHeld(this.sid) : [];
    const { blocks, files } = this.promptBlocks(withHeld(held, text), images);
    this.emit(this.transcript.userTurn(text, uuid, files));
    this.log("> " + text + (files.length ? ` [+${files.length} image${files.length === 1 ? "" : "s"}]` : ""));
    if (this.turns) {
      this.turns.sent(uuid, text);
      this.persist();
    }
    this.promptQueue.push({ uuid, blocks });
    this.setBusy(true);
    this.drainQueue();
    return true;
  }

  promptBlocks(text, images) {
    const blocks = [];
    const files = [];
    for (const name of images) {
      try {
        if (!this.media) throw new Error("this session keeps no images");
        const b = this.media.block(name);
        blocks.push({ type: "image", data: b.source.data, mimeType: b.source.media_type });
        files.push({ mime: mimeFor(name), name });
      } catch (err) {
        this.log(`! image ${name} not attached: ${err && err.message ? err.message : String(err)}`);
      }
    }
    const lost = images.length - blocks.length;
    const said = lost
      ? `${text}\n[ccmux: ${lost} image${lost === 1 ? "" : "s"} attached to this message could not be read, so ${lost === 1 ? "it is" : "they are"} missing here.]`.trim()
      : text;
    if (said) blocks.push({ type: "text", text: said });
    return { blocks, files };
  }

  async drainQueue() {
    if (this.draining) return;
    this.draining = true;
    try {
      while (this.promptQueue.length) {
        const item = this.promptQueue.shift();
        await this.runOneTurn(item);
      }
    } finally {
      this.draining = false;
    }
  }

  async runOneTurn(item) {
    const started = Date.now();
    try {
      await this.ensureReady();
      if (this.stopping) return;
      if (this.state.markDelivered([item.uuid])) this.persist();
      this.queued.delete(item.uuid);
      const res = await this.acp.prompt(this.acpSessionId, item.blocks);
      if (this.stopping) return;
      this.transcript.endAssistantTurn();
      this.endTasks();
      if (this.turns) this.turns.completed(item.uuid);
      const usage = res?.usage || {};
      this.result = {
        ...(this.result || {}),
        costUSD: 0,
        durationMs: Date.now() - started,
        turns: ((this.result && this.result.turns) || 0) + 1,
        usage: {
          input: Number(usage.inputTokens || usage.input_tokens) || 0,
          output: Number(usage.outputTokens || usage.output_tokens) || 0,
          cacheRead: Number(usage.cachedReadTokens || usage.cache_read_tokens) || 0,
          cacheWrite: Number(usage.cachedWriteTokens || usage.cache_write_tokens) || 0,
        },
        endedAt: Date.now(),
        cacheTtlMs: 0,
      };
      this.state.keepResult(this.sid, this.result);
      this.persist();
      this.interrupting = false;
      this.broadcast({ type: "session.idle", properties: { sessionID: this.sid, result: this.result } });
      this.setBusy(this.promptQueue.length > 0);
    } catch (err) {
      if (this.stopping) return;
      const text = err && err.message ? err.message : String(err);
      const cancelled = this.interrupting;
      this.interrupting = false;
      this.endTasks();
      if (this.turns) {
        this.turns.completed(item.uuid);
        this.persist();
      }
      if (!cancelled) {
        this.log("! " + text);
        const mid = this.transcript.currentAssistant();
        this.emit(mid ? this.transcript.finishTurn(text) : this.transcript.errorTurn(text));
        this.broadcast({ type: "session.error", properties: { sessionID: this.sid, error: text } });
      } else {
        this.transcript.endAssistantTurn();
      }
      this.broadcast({ type: "session.idle", properties: { sessionID: this.sid, result: this.result } });
      this.setBusy(this.promptQueue.length > 0);
    }
  }

  async interrupt() {
    if (!this.busy || !this.acp || !this.acpSessionId) return;
    this.interrupting = true;
    for (const [id] of this.permissions) this.replyPermission(id, "cancel");
    for (const [id] of this.questions) this.rejectQuestion(id);
    try {
      await this.acp.cancel(this.acpSessionId);
    } catch (err) {
      this.interrupting = false;
      throw err;
    }
  }

  async setMode(mode) {
    if (!this.turns) throw refusal("only a session runner switches its mode");
    if (!MODES.includes(mode)) throw refusal(`not a mode to switch to: ${mode}`);
    await this.ensureReady();
    this.autoApprove = mode === "auto";
    this.acceptEditsMode = mode === "acceptEdits";
    const acpMode = this.hasFence && (mode === "acceptEdits" || mode === "auto") ? "default" : ccmuxToAcpMode(mode);
    await this.acp.setMode(this.acpSessionId, acpMode);
    this.learn({ permissionMode: mode });
  }

  async setEffort(level) {
    if (!this.turns) throw refusal("only a session runner changes its effort");
    if (!EFFORTS.includes(level)) throw refusal(`not an effort to switch to: ${level}`);
    await this.ensureReady();
    const cur = (this.info.models || []).find((m) => m.value === this.info.model || m.model === this.info.model);
    const supported = cur && Array.isArray(cur.efforts) ? cur.efforts : [];
    const target = level || (supported.includes("high") ? "high" : supported[0] || "high");
    if (supported.length && !supported.includes(target)) {
      throw refusal(`this model does not support effort "${target}"`);
    }
    await this.acp.setConfigOption(this.acpSessionId, "thought_level", target);
    this.learn({ effort: level });
  }

  async stopTask() {
    throw refusal("stopping individual background tasks is not supported on Antigravity sessions");
  }

  rewind() {
    return Promise.reject(refusal("rewind is not supported on Antigravity sessions"));
  }

  runShell(command) {
    return shellRun(this, command);
  }

  async sessions() {
    await this.ensureReady();
    const res = await this.acp.listSessions({ cwd: this.cwd });
    const list = (res?.sessions || []).map((s) => ({
      id: s.sessionId,
      title: s.title || "",
      directory: s.cwd || this.cwd,
      time: { created: Date.parse(s.updatedAt || "") || 0, updated: Date.parse(s.updatedAt || "") || 0 },
    }));
    if (!list.some((s) => s.id === this.sid)) {
      list.unshift({ id: this.sid, title: "", directory: this.cwd, time: { created: Date.now(), updated: Date.now() } });
    }
    return list;
  }

  async messages(id) {
    if (id === this.sid) return this.transcript.messages();
    return [];
  }

  async preload() {
    await this.ensureReady();
  }

  recover() {
    if (!this.turns) return;
    showHeld(this);
    const notice = this.turns.notice();
    if (!notice) return;
    this.persist();
    this.prompt(notice);
  }

  async shutdown() {
    if (this.stopping) return;
    this.stopping = true;
    const wasBusy = this.busy;
    this.log("⚙ ending the Antigravity session");
    for (const [, p] of this.permissions) p.resolve("cancel");
    this.permissions.clear();
    for (const [, q] of this.questions) q.reject();
    this.questions.clear();
    if (this.acp) {
      if (this.acpSessionId) {
        try { await this.acp.closeSession(this.acpSessionId); } catch {}
      }
      this.acp.close();
    }
    if (this.loadoutDir && this.sdk.bridgeFS) {
      try { this.sdk.bridgeFS.rm(this.loadoutDir); } catch {}
    }
    for (const res of this.clients) res.end();
    if (wasBusy) await this.signal("stopped");
  }
}
