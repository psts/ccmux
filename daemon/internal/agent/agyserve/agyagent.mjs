// Antigravity ACP session runner agent: implements the exact routes.mjs
// surface over `agy acp` (ACPClient + ACPTranscript + LoadoutBridge) so ccmux's
// supervisor, event relay, peer bus, and Threads UI work identically to Claude.
import { randomUUID, randomInt } from "node:crypto";
import { tmpdir } from "node:os";
import { basename, dirname, join } from "node:path";
import { RUNNER_PROTOCOL, EventLog, loadState, saveState } from "../claudeserve/runnerstate.mjs";
import { RunnerTurns } from "../claudeserve/runnerturns.mjs";
import { MediaStore, mimeFor } from "../claudeserve/media.mjs";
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
  effortConfigIdFromSessionResult,
  infoFromSessionResult,
  modesFromSessionResult,
  permissionFromACP,
  questionFromACP,
  ccmuxToAcpMode,
  ccmuxToCodexMode,
  acpToCcmuxMode,
  splitModelSlug,
  toolNameOf,
} from "./acptranslate.mjs";
import { LiveTasks, QUIET_MS, queuedBehind, saysSomething } from "./acptasks.mjs";
import { SubagentWatcher, brainDirOf } from "./acpsubagents.mjs";
import { OpenCalls, HANDOVER_QUIET_MS, HANDOVER_REPLY_MS, handover, handoverNote, stoppedNote, turnResult } from "./acphandover.mjs";
import { countCommands, findCommand, procFS } from "./acpcommands.mjs";
import { agyRewind } from "./acprewind.mjs";
import { fetchUsageLimit } from "./acpusage.mjs";
import { buildAcpMcpServers, materializeLoadoutDir, buildSystemPromptAppend, fetchBusContext } from "./loadoutbridge.mjs";
import { fetchLogins, acpServers } from "../claudeserve/logins.mjs";
import { PEERS_SERVER } from "../claudeserve/mcp.mjs";
import { BROWSER_SERVER, acpBrowser, dropProxy, saveProxy } from "../claudeserve/browsertools.mjs";
import { FORCED, answeredHere, asksFirst, callOf, forcesAsk, isBrowserTool } from "./asking.mjs";
import { denied, openCodePermission, parseRules, settle, unplaced } from "./gates.mjs";
import { FenceServer, commandCwdVerdict, fenceCandidates, mapToolForFence, protectDirVerdict, writeFenceHook } from "./fence.mjs";

export { mapToolForFence };

const askAlphabet = "abcdefghijkmnopqrstuvwxyz";
function askID() {
  let id = "";
  for (let i = 0; i < 5; i++) id += askAlphabet[randomInt(askAlphabet.length)];
  return id;
}

function supportsSessionCap(init, key) {
  const caps = init?.agentCapabilities;
  const sc = caps?.sessionCapabilities || caps?.session_capabilities;
  return !!(sc && sc[key] !== undefined && sc[key] !== null && sc[key] !== false);
}

// readSettingsDefaultMode checks Antigravity's own settings.json so ccmux's
// mode pill matches what agy actually does in its "default" mode ("always-proceed"
// runs edits and commands without asking, like Claude's defaultMode "auto").
function readSettingsDefaultMode({ home, readFile, log }) {
  if (!home || typeof readFile !== "function") return "";
  const path = join(home, ".gemini", "antigravity-cli", "settings.json");
  try {
    const parsed = JSON.parse(readFile(path, "utf8").replace(/^\uFEFF/, ""));
    return parsed && parsed.toolPermission === "always-proceed" ? "auto" : "";
  } catch (err) {
    if (!err || err.code !== "ENOENT") log(`! ${path}: ${err && err.message ? err.message : err}; the mode shown may be wrong`);
    return "";
  }
}

// WOULD_NOT_ASK refuses the asking modes where agy would go on without
// asking: its settings say always-proceed and the hook that makes it ask
// (asking.mjs) could not be put in place.
const WOULD_NOT_ASK = "Antigravity's own settings say always-proceed and ccmux could not add the hook that makes it ask, so it would not ask. To be asked, change toolPermission in ~/.gemini/antigravity-cli/settings.json on the server and restart this session. Plan works as it is.";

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
    this.rules = o.rules ? parseRules(o.rules) : null; // a role agent's base (gates.mjs)
    this.media = o.socket && o.media ? new MediaStore(o.media, deps.mediaFS, (w) => this.log("! " + w)) : null;
    this.transcript = new ACPTranscript(this.sid, undefined, this.media);
    this.now = deps.now || (() => Date.now());
    this.runtime = o.runtime === "opencode" ? "opencode" : o.runtime === "codex" ? "codex" : "antigravity";
    this.isOpenCode = this.runtime === "opencode";
    this.isCodex = this.runtime === "codex";
    this.isNonAgy = this.isOpenCode || this.isCodex;
    this.effortConfigId = this.isOpenCode ? "effort" : "thought_level";
    this.opencodeInstrFile = "";
    this.tasks = new LiveTasks(this.now, { stoppable: (deps.platform || process.platform) === "linux" });
    this.home = deps.env.HOME || "";
    this.subagents = new SubagentWatcher(deps.subagentFS, { log: (w) => this.log(w) });
    this.subPollMs = deps.subPollMs ?? 1000;
    this.subTimer = null;
    this.lastSubScan = 0;
    this.info = { runtime: this.runtime };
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
    this.rewinding = false;
    this.shells = 0;
    this.availableModes = [];
    this.defaultEffort = "";
    this.canFork = false;
    this.limitCheckedAt = 0;
    this.limitFailure = "";
    this.savedTranscript = "";
    this.limitMinIntervalMs = deps.limitMinIntervalMs ?? 120000;
    if (this.isNonAgy) {
      this.settingsDefaultMode = "";
      this.hookAsks = false;
      this.hasHook = false;
      this.choose(o.permissionMode || "auto");
    } else {
      this.settingsDefaultMode = readSettingsDefaultMode({ home: deps.env.HOME || "", readFile: deps.readFile, log: (w) => this.log(w) });
      // The PreToolUse hook carries the fence, and under always-proceed the
      // questions too. hookAsks is in every session of such a host, whatever
      // its mode: agy reads its hooks at its start, and a person can switch to
      // an asking mode later.
      // A role agent's rules are held by it on every host.
      if (this.rules && !deps.bridgeFS) throw new Error("the base's rules need the hook folder, and there is none");
      this.hookAsks = (this.settingsDefaultMode === "auto" || !!this.rules) && !!deps.bridgeFS;
      this.hasHook = !!deps.bridgeFS && (this.hasFence || this.hookAsks);
      this.choose(o.permissionMode || this.settingsDefaultMode || "");
    }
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
    this.serverNames = []; // the MCP servers the session opens with
    this.fenceServer = null;
    this.quietMs = deps.quietMs ?? QUIET_MS;
    this.inTurn = false; // a session/prompt is open
    this.quietSince = 0; // when the agent last said or started something
    this.queuedTimer = null;
    // Handing a turn that only waits on commands over to the next queued
    // prompt (acphandover.mjs).
    this.calls = new OpenCalls();
    this.handoverMs = deps.handoverMs ?? HANDOVER_QUIET_MS;
    this.handoverReplyMs = deps.handoverReplyMs ?? HANDOVER_REPLY_MS;
    this.handOver = null; // ends the wait on the open session/prompt; set while one is open
    this.spoke = false; // the agent has said or started something in the open turn
    this.handedOver = false; // the next prompt follows a turn that was handed over
    this.handoverOff = false; // agy did not end a turn handed over: queue again
    this.handoverTimer = null;
    this.bgPollMs = deps.bgPollMs ?? 3000;
    this.bgTimer = null;
    this.agentNotes = []; // what ccmux tells the agent on top of its next prompt
  }

  get hasFence() {
    return !!(this.o.readOnly || this.o.keepOut || this.o.keepOutFiles || (this.o.writeRoots && this.o.writeRoots.length));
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

  // choose sets the mode in force, and with it whether the runner answers
  // permission requests itself. A builder has nobody to ask, and a fenced
  // session runs agy in its "default" mode, which asks about everything: in
  // auto both are answered here, after the fence. In any other mode a person
  // is asked (but for what asking.mjs answers).
  choose(mode) {
    this.chosenMode = mode;
    this.autoApprove = mode === "auto" && (!!this.o.autoApprove || this.hasFence || this.isNonAgy || !!this.rules);
  }

  // canAsk is whether an asking mode really asks on this host.
  canAsk() {
    if (this.isNonAgy) return true;
    return this.settingsDefaultMode !== "auto" || this.hookAsks;
  }

  // acpTargetMode maps a ccmux mode to the ACP mode sent to the agent.
  acpTargetMode(mode) {
    if (this.isOpenCode) return mode === "plan" ? "plan" : "build";
    if (this.isCodex) {
      return ccmuxToCodexMode(mode, {
        autoApprove: !!this.o.autoApprove,
        externalSandbox: this.sdk.env?.CODEX_ACP_EXTERNAL_SANDBOX === "true",
        hasFence: this.hasFence,
        availableModes: this.availableModes,
      });
    }
    if (this.hasFence && (mode === "acceptEdits" || mode === "auto")) return "default";
    if (mode === "auto" && this.settingsDefaultMode === "auto" && !this.availableModes.includes("auto")) return "default";
    return ccmuxToAcpMode(mode, this.availableModes);
  }

  applyAcpMode(targetMode) {
    if (this.isNonAgy) return this.acp.setConfigOption(this.acpSessionId, "mode", targetMode);
    return this.acp.setMode(this.acpSessionId, targetMode);
  }

  // effectiveMode is the ccmux pill value for a mode the agent reports.
  effectiveMode(reported) {
    if (reported === "plan") return reported;
    if (this.isNonAgy) return this.chosenMode && this.chosenMode !== "plan" ? this.chosenMode : "auto";
    if (this.settingsDefaultMode === "auto") return asksFirst(this.chosenMode) && !this.hookAsks ? "auto" : this.chosenMode;
    if (reported === "default" && this.hasFence && (this.chosenMode === "auto" || this.chosenMode === "acceptEdits")) return this.chosenMode;
    return reported;
  }

  // reportedMode takes a mode the agent says it is in.
  reportedMode(reported) {
    if (this.isNonAgy) {
      if (reported === "plan") return "plan";
      if (this.chosenMode === "plan") this.choose("auto");
      return this.chosenMode || "auto";
    }
    if (this.chosenMode === "plan" && reported !== "plan") this.choose(this.canAsk() ? reported : "auto");
    return this.effectiveMode(reported);
  }

  transcriptPath() {
    return this.o.state ? `${this.o.state}.transcript.json` : "";
  }

  persistTranscript() {
    const path = this.transcriptPath();
    if (!path || !this.acpSessionId || !this.transcript.turns.length) return;
    try {
      const text = JSON.stringify(this.transcript.serialize(this.acpSessionId));
      // Nothing said since: the nightly memory tidy-up takes a newer file
      // for a conversation that went on, so a restart must not touch it.
      if (text === this.savedTranscript) return;
      const tmp = path + ".tmp";
      this.sdk.writeFile(tmp, text);
      this.sdk.rename(tmp, path);
      this.savedTranscript = text;
    } catch (err) {
      this.log("! transcript cache: " + (err && err.message ? err.message : String(err)));
    }
  }

  loadCachedTranscript(acpSessionId) {
    const path = this.transcriptPath();
    if (!path || !acpSessionId) return false;
    let text;
    try {
      text = this.sdk.readFile(path, "utf8");
    } catch (err) {
      if (!err || err.code !== "ENOENT") {
        this.log(`! transcript cache ${path}: ${err && err.message ? err.message : err}`);
      }
      return false;
    }
    try {
      const restored = this.transcript.restore(JSON.parse(text), acpSessionId);
      if (restored) this.savedTranscript = text;
      return restored;
    } catch (err) {
      this.log(`! transcript cache ${path} is not valid JSON: ${err.message}`);
      return false;
    }
  }

  syncAcpCwd() {
    if (this.state.acpCwdFor(this.sid) !== this.cwd) {
      this.state.setAcpSession(this.sid, this.acpSessionId, this.cwd);
      this.persist();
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
    const next = { ...this.info, ...patch, runtime: this.runtime };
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

  async ensureFenceServer() {
    if (!this.hasHook || this.fenceServer) return;
    const srv = new FenceServer((name, input) => this.judgeCall(name, input), { log: (m) => this.log(m) });
    await srv.start();
    this.fenceServer = srv;
  }

  pruneStaleLoadoutDirs(baseStateDir) {
    if (!baseStateDir || !basename(baseStateDir).endsWith(".own")) return;
    if (typeof this.sdk.bridgeFS?.readdir !== "function" || typeof this.sdk.bridgeFS?.rm !== "function") return;
    let entries;
    try {
      entries = this.sdk.bridgeFS.readdir(baseStateDir);
    } catch (err) {
      if (!err || err.code !== "ENOENT") {
        this.log(`! could not scan ${baseStateDir} for stale loadout dirs: ${err && err.message ? err.message : err}`);
      }
      return;
    }
    const keep = `${this.sid}.agy-loadout`;
    for (const entry of entries || []) {
      const name = typeof entry === "string" ? entry : entry?.name;
      if (!name || name === keep || !name.endsWith(".agy-loadout")) continue;
      try {
        this.sdk.bridgeFS.rm(join(baseStateDir, name));
      } catch (err) {
        this.log(`! could not remove stale loadout dir ${name}: ${err && err.message ? err.message : err}`);
      }
    }
  }

  prepareLoadoutDir() {
    if (!this.sdk.bridgeFS) return "";
    const baseStateDir = this.o.state ? dirname(this.o.state) : "";
    this.pruneStaleLoadoutDirs(baseStateDir);
    const pluginDirs = this.loadout ? this.loadout.pluginDirs : [];
    if (!pluginDirs.length && !this.hasHook) return "";
    const targetDir = baseStateDir
      ? join(baseStateDir, `${this.sid}.agy-loadout`)
      : join(tmpdir(), `ccmux-agy-fence-${this.sid}`);
    let dir = pluginDirs.length
      ? materializeLoadoutDir(targetDir, pluginDirs, this.sdk.bridgeFS, (w) => this.log(w))
      : "";
    if (this.hasHook) {
      if (!dir) this.sdk.bridgeFS.rm(targetDir);
      writeFenceHook(
        targetDir,
        { url: this.fenceServer.url, token: this.fenceServer.token, nodeBin: this.sdk.nodeBin || process.execPath },
        this.sdk.bridgeFS,
      );
      dir = targetDir;
    }
    return dir;
  }

  // openCodeSkillDirs are the loadout's skills and, for a role agent, its
  // home's own: OpenCode reads no project settings there (openCodeEnv).
  openCodeSkillDirs() {
    const own = this.rules ? [join(this.cwd, ".claude", "skills")] : [];
    return [...this.loadoutSkillDirs(), ...own];
  }

  // openCodeEnv: a role agent writes its own home, and OpenCode settings or
  // agents it leaves there would loosen its base's rules at the next start.
  openCodeEnv(appendText) {
    const env = { ...(this.sdk.env || {}), OPENCODE_CONFIG_CONTENT: this.buildOpenCodeConfig(appendText) };
    if (this.rules) env.OPENCODE_DISABLE_PROJECT_CONFIG = "1";
    return env;
  }

  loadoutSkillDirs() {
    if (!this.loadoutDir) return [];
    const skillsDir = join(this.loadoutDir, ".agents", "skills");
    if (this.sdk.bridgeFS && !this.sdk.bridgeFS.exists(skillsDir)) return [];
    return [skillsDir];
  }

  writeOpenCodeInstructions(appendText) {
    if (!appendText || !String(appendText).trim()) return "";
    const baseDir = this.o.state ? dirname(this.o.state) : tmpdir();
    const instrPath = this.o.state
      ? join(baseDir, `${this.sid}.opencode-instructions.md`)
      : join(baseDir, `ccmux-${this.sid}.opencode-instructions.md`);
    try {
      if (this.sdk.bridgeFS && typeof this.sdk.bridgeFS.mkdir === "function") {
        this.sdk.bridgeFS.mkdir(dirname(instrPath));
      }
      if (typeof this.sdk.writeFile === "function") {
        this.sdk.writeFile(instrPath, appendText);
      } else if (this.sdk.bridgeFS && typeof this.sdk.bridgeFS.writeFile === "function") {
        this.sdk.bridgeFS.writeFile(instrPath, Buffer.from(appendText, "utf8"));
      } else {
        return "";
      }
      this.opencodeInstrFile = instrPath;
      return instrPath;
    } catch (err) {
      this.log(`! opencode instructions file: ${err && err.message ? err.message : String(err)}`);
      return "";
    }
  }

  openCodeProxySettings() {
    const env = this.sdk.env || {};
    const url = String(env.CCMUX_OPENCODE_PROXY_URL || "").trim().replace(/\/+$/, "");
    if (!url) return null;
    const kind = String(env.CCMUX_OPENCODE_PROXY_KIND || "openai").trim();
    const account = String(env.CCMUX_OPENCODE_PROXY_ACCOUNT || "").trim();
    return { url, kind, account };
  }

  codexProxySettings() {
    const env = this.sdk.env || {};
    const url = String(env.CCMUX_CODEX_PROXY_URL || "").trim().replace(/\/+$/, "");
    if (!url) return null;
    const account = String(env.CCMUX_CODEX_PROXY_ACCOUNT || "").trim();
    return { url, account };
  }

  acpModelSlug(model) {
    const raw = String(model || "").trim();
    if (this.isOpenCode && this.openCodeProxySettings()) {
      if (!raw) return "ccmux/default";
      return raw.startsWith("ccmux/") ? raw : `ccmux/${raw}`;
    }
    return raw;
  }

  buildOpenCodeConfig(appendText) {
    let base = {};
    const existing = this.sdk.env && this.sdk.env.OPENCODE_CONFIG_CONTENT;
    if (existing) {
      try {
        const parsed = JSON.parse(existing);
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) base = parsed;
      } catch (err) {
        this.log(`! OPENCODE_CONFIG_CONTENT could not be parsed (${err && err.message ? err.message : err}); using defaults`);
      }
    }
    const prevPerm = base.permission && typeof base.permission === "object" && !Array.isArray(base.permission) ? base.permission : {};
    const servers = { servers: this.serverNames, free: [PEERS_SERVER, BROWSER_SERVER] };
    const cfg = {
      ...base,
      snapshot: false,
      permission: this.rules
        ? openCodePermission(this.rules, servers)
        : { ...prevPerm, read: "allow", edit: "ask", bash: { "*": "ask" } },
    };
    // OpenCode puts its own Plan agent's rules before ours, so "allow" would
    // open Plan too: that agent gets its own.
    if (this.rules) cfg.agent = { ...base.agent, plan: { ...base.agent?.plan, permission: openCodePermission(this.rules, { ...servers, plan: true }) } };
    if (this.rules?.plugins.length) cfg.plugin = [...(Array.isArray(base.plugin) ? base.plugin : []), ...this.rules.plugins];
    const proxy = this.openCodeProxySettings();
    if (proxy) {
      const prevProvider = base.provider && typeof base.provider === "object" && !Array.isArray(base.provider) ? base.provider : {};
      const prevCcmux = prevProvider.ccmux && typeof prevProvider.ccmux === "object" && !Array.isArray(prevProvider.ccmux) ? prevProvider.ccmux : {};
      const prevOpts = prevCcmux.options && typeof prevCcmux.options === "object" && !Array.isArray(prevCcmux.options) ? prevCcmux.options : {};
      const prevModels = prevCcmux.models && typeof prevCcmux.models === "object" && !Array.isArray(prevCcmux.models) ? prevCcmux.models : {};
      const rawModel = this.o.model ? String(this.o.model).trim().replace(/^ccmux\//, "") : "default";
      cfg.provider = {
        ...prevProvider,
        ccmux: {
          ...prevCcmux,
          npm: proxy.kind === "openai" ? "@ai-sdk/openai-compatible" : "@ai-sdk/anthropic",
          name: proxy.account || "ccmux",
          options: { ...prevOpts, baseURL: `${proxy.url}/v1`, apiKey: "ccmux-proxy" },
          models: { ...prevModels, [rawModel]: { name: rawModel } },
        },
      };
    }
    const instrPath = this.writeOpenCodeInstructions(appendText);
    if (instrPath) {
      const prevInstr = Array.isArray(base.instructions) ? base.instructions : [];
      cfg.instructions = [...new Set([...prevInstr, instrPath])];
    }
    const skillDirs = this.openCodeSkillDirs();
    if (skillDirs.length) {
      const prevSkills = base.skills && typeof base.skills === "object" && !Array.isArray(base.skills) ? base.skills : {};
      const prevPaths = Array.isArray(prevSkills.paths) ? prevSkills.paths : [];
      cfg.skills = { ...prevSkills, paths: [...new Set([...prevPaths, ...skillDirs])] };
    }
    return JSON.stringify(cfg);
  }

  buildCodexEnv() {
    const proxy = this.codexProxySettings();
    if (!proxy) return this.sdk.env;
    let base = {};
    const existing = this.sdk.env && this.sdk.env.CODEX_CONFIG;
    if (existing) {
      try {
        const parsed = JSON.parse(existing);
        if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) base = parsed;
      } catch (err) {
        this.log(`! CODEX_CONFIG could not be parsed (${err && err.message ? err.message : err}); using defaults`);
      }
    }
    const prevProviders = base.model_providers && typeof base.model_providers === "object" && !Array.isArray(base.model_providers)
      ? base.model_providers
      : {};
    const prevCcmux = prevProviders.ccmux && typeof prevProviders.ccmux === "object" && !Array.isArray(prevProviders.ccmux)
      ? prevProviders.ccmux
      : {};
    const cfg = {
      ...base,
      ...(this.o.model ? { model: this.o.model } : {}),
      model_providers: {
        ...prevProviders,
        ccmux: {
          ...prevCcmux,
          name: proxy.account || "ccmux",
          base_url: `${proxy.url}/v1`,
          env_key: "CODEX_API_KEY",
          wire_api: prevCcmux.wire_api || "responses",
        },
      },
    };
    return {
      ...(this.sdk.env || {}),
      MODEL_PROVIDER: "ccmux",
      CODEX_API_KEY: "ccmux-proxy",
      CODEX_CONFIG: JSON.stringify(cfg),
    };
  }

  runtimeBinLabel() {
    if (this.isOpenCode) return "opencode";
    if (this.isCodex) return "codex-acp";
    return "agy";
  }

  runtimeTitle() {
    if (this.isOpenCode) return "OpenCode";
    if (this.isCodex) return "Codex";
    return "Antigravity";
  }

  isCodexAuthError(err) {
    if (!this.isCodex || !err) return false;
    const msg = typeof err.message === "string" ? err.message : (typeof err === "string" ? err : "");
    if (/authentication required|unauthenticated|invalid_api_key|refresh_token_expired|not signed in/i.test(msg)) return true;
    return err.code === -32000 && (!msg.trim() || /\bauth/i.test(msg));
  }

  wrapCodexAuthError(err) {
    if (!this.isCodexAuthError(err)) return err;
    const raw = (err && typeof err.message === "string" && err.message)
      ? err.message
      : (err && err.code !== undefined ? `code ${err.code}` : String(err));
    const proxy = this.codexProxySettings();
    const msg = proxy
      ? `Codex authentication failed on pinned LLM account ${proxy.account || "ccmux"}: check its API key in Settings -> Accounts and restart the session (${raw}).`
      : `Codex is not signed in (or its login expired): run 'codex login --device-auth' on this host and restart the session (${raw}).`;
    this.log("! " + msg);
    return new Error(msg, { cause: err });
  }

  buildClient(appendText = "") {
    this.loadoutDir = this.prepareLoadoutDir();
    const factory = this.sdk.createACPClient || ((opts) => new ACPClient(opts));
    const common = {
      cwd: this.cwd,
      spawn: this.sdk.spawn,
      onUpdate: (params) => this.onAcpUpdate(params),
      onRequest: (method, params) => this.onAcpRequest(method, params),
      onStderr: (chunk) => this.sdk.err(chunk),
      onExit: (code, signal) => this.onAcpExit(code, signal),
    };
    if (this.isOpenCode) {
      return factory({ ...common, bin: this.o.opencode || "opencode", args: ["acp"], env: this.openCodeEnv(appendText) });
    }
    if (this.isCodex) {
      return factory({ ...common, bin: this.o.codexAcp || "codex-acp", args: [], env: this.buildCodexEnv() });
    }
    const args = ["acp"];
    for (const d of this.o.addDirs || []) args.push("--add-dir", d);
    if (this.loadoutDir) args.push("--add-dir", this.loadoutDir);
    if (this.o.sandbox) args.push("--sandbox");
    return factory({ ...common, bin: this.o.agy || "agy", args, env: this.sdk.env });
  }

  onAcpExit(code, signal) {
    if (this.stopping) return;
    const what = this.isCodex ? "codex-acp" : `${this.runtimeBinLabel()} acp`;
    this.log(`! ${what} stopped (code=${code}, signal=${signal || "none"}); ending runner to restart and resume`);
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

  async loadWithReplay(params) {
    this.replaying = true;
    try {
      return await this.acp.loadSession(params);
    } finally {
      this.replaying = false;
      this.endTasks();
    }
  }

  async forkRelocated(baseParams) {
    const prevId = this.acpSessionId;
    const forked = await this.acp.forkSession({ sessionId: prevId, ...baseParams });
    const nextId = String(forked?.sessionId || "");
    if (!nextId) {
      this.log(`! session/fork for ${prevId.slice(0, 8)} returned no sessionId; falling back to resume/load`);
      return null;
    }
    this.acpSessionId = nextId;
    this.state.setAcpSession(this.sid, nextId, this.cwd);
    this.persist();
    try {
      const loaded = await this.loadWithReplay({ sessionId: nextId, ...baseParams });
      this.persistTranscript();
      return loaded;
    } catch (err) {
      this.log(`! could not load forked Antigravity session ${nextId.slice(0, 8)} (${err && err.message ? err.message : err}); keeping forked handle without replayed history`);
      this.transcript = new ACPTranscript(this.sid, undefined, this.media);
      return forked;
    }
  }

  async tryResumeOrLoad(baseParams, caps) {
    const prevCwd = this.state.acpCwdFor(this.sid);
    const relocated = prevCwd && prevCwd !== this.cwd;
    if (relocated && caps.canFork && typeof this.acp.forkSession === "function") {
      try {
        const forked = await this.forkRelocated(baseParams);
        if (forked) return forked;
      } catch (err) {
        this.log(`! could not fork Antigravity session ${this.acpSessionId.slice(0, 8)} (${err && err.message ? err.message : err}); falling back to resume/load`);
      }
    }
    if (caps.canResume && typeof this.acp.resumeSession === "function" && this.loadCachedTranscript(this.acpSessionId)) {
      try {
        const resumed = await this.acp.resumeSession({ sessionId: this.acpSessionId, ...baseParams });
        this.syncAcpCwd();
        return resumed;
      } catch (err) {
        this.log(`! could not resume Antigravity session ${this.acpSessionId.slice(0, 8)} (${err.message}); falling back to session/load`);
        this.transcript = new ACPTranscript(this.sid, undefined, this.media);
      }
    }
    const loaded = await this.loadWithReplay({ sessionId: this.acpSessionId, ...baseParams });
    this.syncAcpCwd();
    this.persistTranscript();
    return loaded;
  }

  // adoptConversation: a role agent that starts with "continue" names a
  // conversation by the harness's own id, which this runner has no mapping
  // for yet. Any other new id is not in the harness's list. A list that
  // cannot be read fails the start: a new conversation opened instead would
  // be saved as this session's, and the old one never tried again.
  async adoptConversation() {
    if (!this.rules || this.acpSessionId) return;
    let res;
    try {
      res = await this.acp.listSessions({ cwd: this.cwd });
    } catch (err) {
      if (this.isCodexAuthError(err)) throw this.wrapCodexAuthError(err);
      throw new Error(`could not look for a conversation to continue: ${err && err.message ? err.message : err}`, { cause: err });
    }
    if (!(res?.sessions || []).some((s) => s.sessionId === this.sid)) return;
    this.acpSessionId = this.sid;
    this.state.setAcpSession(this.sid, this.sid, this.cwd);
    this.persist();
  }

  async openSession(baseParams, caps = { canResume: false, canFork: false }) {
    if (this.acpSessionId) {
      try {
        return await this.tryResumeOrLoad(baseParams, caps);
      } catch (err) {
        if (this.isCodexAuthError(err)) throw this.wrapCodexAuthError(err);
        this.log(`! could not load previous ${this.runtimeTitle()} session ${this.acpSessionId.slice(0, 8)} (${err.message}); opening a new one`);
        this.transcript = new ACPTranscript(this.sid, undefined, this.media);
        this.acpSessionId = "";
      }
    }
    let created;
    try {
      created = await this.acp.newSession(baseParams);
    } catch (err) {
      throw this.wrapCodexAuthError(err);
    }
    this.acpSessionId = String(created?.sessionId || "");
    if (this.acpSessionId) {
      this.state.setAcpSession(this.sid, this.acpSessionId, this.cwd);
      this.persist();
    }
    return created;
  }

  buildSessionParams(mcpServers, appendText) {
    const addDirs = [...(this.o.addDirs || [])];
    if (this.isOpenCode) {
      return {
        cwd: this.cwd,
        mcpServers,
        ...(addDirs.length ? { additionalDirectories: addDirs } : {}),
      };
    }
    if (this.isCodex) {
      return {
        cwd: this.cwd,
        mcpServers,
        ...(addDirs.length ? { additionalDirectories: addDirs } : {}),
        ...(appendText ? { systemPrompt: { mode: "append", content: [{ type: "text", text: appendText }] } } : {}),
      };
    }
    if (this.loadoutDir) addDirs.push(this.loadoutDir);
    const agyMeta = {};
    if (appendText) agyMeta.systemPrompt = { append: appendText };
    if (this.o.peersCommand) agyMeta.eagerMcpServers = [PEERS_SERVER];
    return {
      cwd: this.cwd,
      mcpServers,
      ...(addDirs.length ? { additionalDirectories: addDirs } : {}),
      ...(Object.keys(agyMeta).length ? { _meta: { antigravity: agyMeta } } : {}),
    };
  }

  async connectAndOpen() {
    await this.ensureFenceServer();
    const busContext = await fetchBusContext({ daemon: this.daemon, pane: this.pane, fetch: this.fetch, log: (w) => this.log(w) });
    const appendText = buildSystemPromptAppend({
      brief: this.systemBrief,
      busContext,
      cwd: this.cwd,
      home: this.sdk.env.HOME || "",
      fs: this.sdk.bridgeFS || { readFile: this.sdk.readFile },
      ownAgentsMd: this.isOpenCode && !!this.rules,
    });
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
    // The saved site logins this session holds (../claudeserve/logins.mjs):
    // each is a server at the daemon's own door for it, on the pane's
    // token. ACP takes servers when a session opens and not after, so the
    // daemon restarts this session when what it holds changes.
    const at = { daemon: this.daemon, pane: this.pane, token: this.paneToken };
    const held = this.o.socket ? await fetchLogins({ ...at, fetch: this.fetch, log: (w) => this.log(w) }) : [];
    mcpServers.push(...acpServers(held || [], at), ...acpBrowser(this.o.browser));
    this.serverNames = mcpServers.map((m) => m.name);
    if (!this.acp) this.acp = this.buildClient(appendText);
    const init = await this.acp.initialize();
    this.agyVersion = String(init?.agentInfo?.version || "");
    // Codex starts its MCP servers with a bare environment, so the browser's
    // launcher would not know the sandbox's proxy.
    if (this.isCodex) saveProxy(this.o.browser, this.sdk.env);
    const baseParams = this.buildSessionParams(mcpServers, appendText);
    this.canFork = supportsSessionCap(init, "fork");
    await this.adoptConversation();
    const sessionRes = await this.openSession(baseParams, {
      canResume: supportsSessionCap(init, "resume"),
      canFork: this.canFork,
    });
    const modes = modesFromSessionResult(sessionRes);
    if (modes.length) this.availableModes = modes;
    this.effortConfigId = effortConfigIdFromSessionResult(sessionRes, this.isOpenCode ? "effort" : "thought_level");
    const learned = infoFromSessionResult(sessionRes, this.agyVersion, this.runtime);
    if (learned.effort) this.defaultEffort = learned.effort;
    if (learned.permissionMode) learned.permissionMode = this.effectiveMode(learned.permissionMode);
    else if (this.isNonAgy) learned.permissionMode = this.chosenMode;
    learned.mcp = mcpServers.map((s) => ({ name: s.name, status: "connected" }));
    this.learn(learned);
    await this.applyInitialOptions();
    if (!this.isNonAgy) this.refreshLimit();
    this.log(`⚙ ${this.o.agent || "session"} on ${this.runtime} (${this.info.model || "default"}, ${this.runtimeBinLabel()} ${this.agyVersion || "?"})`);
  }

  async applyInitialOptions() {
    if (!this.acpSessionId) return;
    const wantModel = this.o.model || (this.isOpenCode && this.openCodeProxySettings() ? "default" : "");
    if (wantModel) {
      const { base, effort } = this.isNonAgy ? { base: this.acpModelSlug(wantModel), effort: "" } : splitModelSlug(wantModel);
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
          await this.acp.setConfigOption(this.acpSessionId, this.effortConfigId, wantEffort);
          this.learn({ effort: wantEffort });
        } catch (err) {
          this.log(`! could not set effort ${wantEffort}: ${err.message}`);
        }
      }
    } else if (this.o.effort && this.o.effort !== this.info.effort) {
      try {
        await this.acp.setConfigOption(this.acpSessionId, this.effortConfigId, this.o.effort);
        this.learn({ effort: this.o.effort });
      } catch (err) {
        this.log(`! could not set effort ${this.o.effort}: ${err.message}`);
      }
    }
    await this.applyInitialMode();
  }

  async applyInitialMode() {
    if (!this.o.permissionMode && !this.hasFence && !this.isCodex) return;
    const want = this.o.permissionMode || (this.isNonAgy ? "auto" : this.settingsDefaultMode || "default");
    const targetMode = this.acpTargetMode(want);
    try {
      await this.applyAcpMode(targetMode);
      this.choose(want);
      const inForce = this.effectiveMode(want);
      if (inForce !== want) this.log(`! mode ${want} is shown as ${inForce}: ${WOULD_NOT_ASK}`);
      this.learn({ permissionMode: inForce });
    } catch (err) {
      this.log(`! could not set mode ${targetMode}: ${err.message}`);
      if (this.isCodex && this.hasFence) {
        throw new Error(`Codex failed to apply fenced mode ${targetMode}: ${err.message}`, { cause: err });
      }
      if (want !== "plan") {
        if (this.info.permissionMode === "plan") this.choose("plan");
        return;
      }
      // agent is still in its default mode, so it is not planning: ask.
      this.choose(this.canAsk() ? (this.isNonAgy ? "auto" : "default") : "auto");
      this.learn({ permissionMode: this.chosenMode });
    }
  }

  onAcpUpdate(params) {
    const update = params?.update;
    if (!update) return;
    if (update.sessionUpdate === "config_option_update") {
      const modes = modesFromSessionResult({ configOptions: update.configOptions });
      if (modes.length) this.availableModes = modes;
      const effortId = effortConfigIdFromSessionResult({ configOptions: update.configOptions }, "");
      if (effortId) this.effortConfigId = effortId;
    }
    const { events, infoPatch, context } = this.transcript.applyUpdate(update);
    if (events && events.length) this.emit(events);
    if (infoPatch) {
      if (update.sessionUpdate === "config_option_update" && infoPatch.effort && !this.defaultEffort) {
        this.defaultEffort = infoPatch.effort;
      }
      if (infoPatch.permissionMode) infoPatch.permissionMode = this.reportedMode(infoPatch.permissionMode);
      this.learn(infoPatch);
    }
    if (!this.replaying) this.calls.observe(update, toolNameOf);
    if (!this.replaying && this.tasks.observe(update, toolNameOf)) {
      this.learn({ tasks: this.tasks.list() });
      this.watchDetached();
      this.watchSubagents();
    } else if (!this.replaying && this.tasks.hasSubagents() && saysSomething(update)) {
      const gap = Math.min(250, this.subPollMs);
      if (this.now() - this.lastSubScan >= gap) this.pruneSubagents();
    }
    this.noteWork(update);
    if (context) {
      this.result = { ...(this.result || {}), context };
      this.state.keepResult(this.sid, this.result);
      this.persist();
      this.broadcast({ type: "session.context", properties: { sessionID: this.sid, context } });
    }
  }

  refreshLimit() {
    if (this.isNonAgy || !this.turns || this.stopping || typeof this.sdk.execFile !== "function") return;
    const now = this.now();
    if (this.limitCheckedAt && now - this.limitCheckedAt < this.limitMinIntervalMs) return;
    this.limitCheckedAt = now;
    fetchUsageLimit({ agyBin: this.o.agy || "agy", model: this.info.model || this.o.model || "", execFile: this.sdk.execFile, log: (line) => this.sayLimitFailure(line) })
      .then((limit) => {
        if (this.stopping || limit === undefined) return;
        this.limitFailure = "";
        this.learn({ limit });
      })
      .catch((err) => this.sayLimitFailure(err.message));
  }

  // sayLimitFailure logs why the quota is unknown, once while the reason
  // stays the same: it is asked again after every turn.
  sayLimitFailure(why) {
    if (this.stopping || this.limitFailure === why) return;
    this.limitFailure = why;
    this.log(`! agy usage: ${why}; the limit shown stays as it was`);
  }

  async onAcpRequest(method, params) {
    if (method === "session/request_permission") return this.handlePermissionRequest(params);
    if (method === "elicitation/create" || method === "session/elicit") return this.handleQuestionRequest(params);
    throw new Error("unsupported ACP client request: " + method);
  }

  // decide is the one answer to a tool call, for agy's hook (no tc) and for
  // a permission request alike: "deny" with its reason, "allow", "ask", or ""
  // where the mode alone decides. The fence and what the base denies come
  // first and are never made a question; then Plan, then what the base
  // allows (gates.mjs settle). The mode is read after the fence, so it is the
  // one in force now.
  async decide(name, input, tc = null) {
    const call = callOf(name, input, tc || {});
    if (this.hasFence || this.rules) {
      const fenced = await this.checkFence(name, input, tc || {});
      if (fenced.decision === "deny") return fenced;
    }
    if (!this.rules) return { decision: "", call };
    const kind = tc?.kind || "";
    const reason = denied(call, this.rules, kind) || (tc ? "" : unplaced(call, this.rules));
    if (reason) {
      this.log(`base: ${name} refused: ${reason}`);
      this.emit(this.transcript.note(reason, "warning"));
      return { decision: "deny", reason };
    }
    return { decision: settle(call, this.rules, kind, this.asking()), call };
  }

  // judgeCall is the PreToolUse hook's answer to one tool call. With no
  // fence and no rules nothing is refused.
  async judgeCall(name, input) {
    const said = await this.decide(name, input);
    if (said.decision === "deny") return said;
    const ask = said.decision === "ask" || (!said.decision && forcesAsk(said.call, this.asking()));
    return ask && this.hookAsks ? FORCED : { decision: "allow" };
  }

  // asking is the session as asking.mjs reads it.
  asking() {
    return { mode: this.chosenMode, o: this.o, cwd: this.cwd, ownDir: this.loadoutDir };
  }

  // checkFence evaluates a tool call against ccmux's read-only, keep-out,
  // write-root, and hook-dir protection rules. Shared between the PreToolUse
  // hook (primary enforcement) and handlePermissionRequest (defense in depth).
  // Fail-closed: any unexpected error or missing write path refuses the call.
  async checkFence(name, input, tc = {}) {
    try {
      const { name: mappedName, inputs, missingPath, missingCommand, cmdCwds } = fenceCandidates(name, input, tc);
      if (missingPath && mappedName !== "Read" && this.hasFence) {
        const reason = "ccmux: write tool call is missing a target path, so it is refused.";
        this.log(`read only: ${mappedName} refused: ${reason}`);
        this.emit(this.transcript.note(reason, "warning"));
        return { decision: "deny", reason };
      }
      if (missingCommand && this.hasFence) {
        const reason = "ccmux: shell command tool call is missing a command line, so it is refused.";
        this.log(`read only: ${mappedName} refused: ${reason}`);
        this.emit(this.transcript.note(reason, "warning"));
        return { decision: "deny", reason };
      }
      const cwdDeny = commandCwdVerdict(mappedName, cmdCwds, inputs.map((i) => i.command || "").filter(Boolean), this.o.keepOut, this.cwd);
      if (cwdDeny && cwdDeny.deny) {
        this.log(`read only: ${mappedName} refused: ${cwdDeny.deny}`);
        this.emit(this.transcript.note(cwdDeny.deny, "warning"));
        return { decision: "deny", reason: cwdDeny.deny };
      }
      for (const cand of inputs) {
        const deny = await this.checkFenceCandidate(mappedName, cand);
        if (deny) return deny;
      }
      return { decision: "allow" };
    } catch (err) {
      const msg = err && err.message ? err.message : String(err);
      const reason = `ccmux: this call could not be checked against the session's fence (${msg}), so it is refused.`;
      this.log(`read only: ${name} refused: ${reason}`);
      return { decision: "deny", reason };
    }
  }

  async checkFenceCandidate(mappedName, cand) {
    const locked = protectDirVerdict(mappedName, cand, this.loadoutDir, this.cwd);
    if (locked && locked.deny) {
      this.log(`read only: ${mappedName} refused: ${locked.deny}`);
      this.emit(this.transcript.note(locked.deny, "warning"));
      return { decision: "deny", reason: locked.deny };
    }
    if (this.o.readOnly || this.o.keepOut || this.o.keepOutFiles) {
      const verdict = readOnlyVerdict(mappedName, cand, this.o, this.cwd);
      if (verdict) {
        const reason = verdict.move ? await this.askForWorktree(mappedName) : verdict.deny;
        this.log(`read only: ${mappedName} refused: ${reason}`);
        this.emit(this.transcript.note(reason, "warning"));
        return { decision: "deny", reason };
      }
    }
    const wall = wallVerdict(mappedName, cand, this.o, this.cwd);
    if (wall && wall.deny) {
      this.log(`walls: ${mappedName} refused: ${wall.deny}`);
      return { decision: "deny", reason: wall.deny };
    }
    return null;
  }

  resolvePermissionReply(tool, card, reply) {
    const effective = card.effectiveReply ? card.effectiveReply(reply) : reply;
    if ((reply === "once" || reply === "always") && (effective === "reject" || effective === "cancel")) {
      this.log(`! permission ${tool}: no single-use allow option offered; falling back to ${effective}`);
    }
    return { response: card.resolveReply(reply), effective };
  }

  // modeAllows is whether the mode alone says yes to a permission request.
  modeAllows(call, tc) {
    if (!this.isNonAgy) return this.autoApprove || answeredHere(call, this.asking());
    if (this.chosenMode === "auto" || this.o.autoApprove) return true;
    return (!!this.o.browser && isBrowserTool(call)) || (this.chosenMode === "acceptEdits" && tc.kind === "edit");
  }

  // answerWithoutCard is the answer to a permission request that needs no
  // person, or null.
  async answerWithoutCard(tool, tc, card) {
    const said = await this.decide(tool, tc.rawInput, tc);
    if (said.decision === "deny") return card.resolveReply("reject");
    const yes = said.decision === "allow" || (!said.decision && this.modeAllows(said.call, tc));
    return yes ? this.resolvePermissionReply(tool, card, "once").response : null;
  }

  async handlePermissionRequest(params) {
    const tc = params?.toolCall || {};
    const tool = toolNameOf(tc);
    const card = permissionFromACP(askID(), this.sid, params, { noAlways: this.isNonAgy && this.hasFence });
    const answer = await this.answerWithoutCard(tool, tc, card);
    if (answer) return answer;

    const id = card.request.id;
    this.log(`? ${card.request.permission}: ${card.request.patterns[0]}`);
    return new Promise((resolve) => {
      this.permissions.set(id, {
        request: card.request,
        resolve: (reply) => {
          const { response, effective } = this.resolvePermissionReply(card.request.permission, card, reply);
          resolve(response);
          return effective;
        },
      });
      this.checkHandover();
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
      this.checkHandover();
      this.broadcast({ type: "question.asked", properties: card.request });
      this.signal("question");
      this.relayAsk({ kind: "question", id, text: questionCardText(card.request) });
    });
  }

  // noteWork keeps when the agent last did something of its own, and looks
  // again at what a queued prompt waits on.
  noteWork(update) {
    if (saysSomething(update)) {
      this.quietSince = this.now();
      this.spoke = true;
    }
    if (!this.promptQueue.length && !this.info.queuedBehind) return;
    this.checkQueued();
    this.checkHandover();
  }

  // checkHandover ends the wait on the open turn when it is in a safe state
  // and a prompt is queued behind it, so that prompt is sent right away
  // (acphandover.mjs says when, and what agy does then). It looks again
  // when the short quiet debounce would make it so.
  checkHandover() {
    if (this.handoverTimer) clearTimeout(this.handoverTimer);
    this.handoverTimer = null;
    if (!this.handOver || !this.promptQueue.length || this.stopping) return;
    const { go, wait } = handover({
      calls: this.calls.names(),
      tasks: this.tasks.turnList(),
      cards: this.permissions.size + this.questions.size,
      spoke: this.spoke,
      interrupting: this.interrupting,
      off: this.handoverOff,
      quietSince: this.quietSince,
      now: this.now(),
      quietMs: this.handoverMs,
    });
    if (go) return this.handOver();
    if (wait < 0) return;
    this.handoverTimer = setTimeout(() => this.checkHandover(), wait);
    if (this.handoverTimer.unref) this.handoverTimer.unref();
  }

  // replyOrHandover waits for the open session/prompt to return, or for
  // checkHandover to hand the turn over. The turn's books are then closed
  // before the next prompt is written, not when agy's reply to this one is
  // read: that reply and the next turn's first words can arrive together.
  replyOrHandover(reply) {
    return new Promise((resolve, reject) => {
      this.handOver = () => {
        this.handOver = null;
        const cmds = this.tasks.turnList().filter((t) => t.type === "local_bash").length;
        const why = cmds ? `while the turn waited on ${cmds} command(s)` : "mid-turn";
        this.log(`⚙ a message came in ${why}: handing the turn over without cancelling work`);
        this.watchHandedOver(reply);
        resolve({ handedOver: true });
      };
      reply.then(resolve, reject);
      this.checkHandover();
    }).finally(() => {
      this.handOver = null;
    });
  }

  // watchHandedOver checks that agy ends the turn that was handed over, as
  // it did live (stopReason "end_turn" the moment the next prompt is sent).
  // If it does not, this session falls back to queueing.
  watchHandedOver(reply) {
    let returned = false;
    const failed = (why) => {
      if (this.stopping || this.handoverOff) return;
      this.handoverOff = true;
      this.log(`! agy did not end the turn ccmux handed over (${why}); falling back to queueing`);
    };
    reply.then(
      (res) => {
        returned = true;
        if (res?.stopReason !== "end_turn") failed(`it returned ${res?.stopReason || "no stop reason"}`);
      },
      (err) => {
        returned = true;
        const msg = err && err.message ? err.message : String(err);
        if (this.stopping) return;
        if (this.handoverOff) this.log(`! handed-over turn failed: ${msg}`);
        else failed(msg);
        if (!this.interrupting) this.broadcast({ type: "session.error", properties: { sessionID: this.sid, error: msg } });
      },
    );
    const timer = setTimeout(() => {
      if (!returned) failed(`no reply after ${this.handoverReplyMs} ms`);
    }, this.handoverReplyMs);
    if (timer.unref) timer.unref();
  }

  // withNotes puts what ccmux has to tell the agent on top of a prompt: a
  // command the person stopped, and that its last turn was handed over to
  // bring it this message (listing any running turn commands).
  withNotes(blocks) {
    const notes = this.agentNotes.splice(0);
    if (this.handedOver) notes.push(handoverNote(this.tasks.turnList(), this.now()));
    this.handedOver = false;
    return notes.length ? [{ type: "text", text: notes.join("\n") }, ...blocks] : blocks;
  }

  // checkQueued says in session.info what a prompt queued behind the open
  // turn waits on (queuedBehind: {description, since} of a command, or
  // null; acptasks.mjs), and looks again when the agent's quiet would make
  // it so. agy holds a turn open until its commands end, so without this
  // the page only says "Working" for as long as the command runs.
  checkQueued() {
    if (this.queuedTimer) clearTimeout(this.queuedTimer);
    this.queuedTimer = null;
    if (this.stopping) return; // its clients are ended: say nothing more
    const waiting = this.inTurn && this.promptQueue.length > 0;
    const { behind, wait } = waiting
      ? queuedBehind(this.tasks.turnList(), this.quietSince, this.now(), this.quietMs)
      : { behind: null, wait: -1 };
    if (wait >= 0) {
      this.queuedTimer = setTimeout(() => this.checkQueued(), wait);
      if (this.queuedTimer.unref) this.queuedTimer.unref();
    }
    if (behind || this.info.queuedBehind) this.learn({ queuedBehind: behind });
  }

  // countCommandProcs counts live child processes of agy running line.
  countCommandProcs(line) {
    if (!this.tasks.stoppable) return 0;
    const agyPid = this.acp && typeof this.acp.pid === "function" ? this.acp.pid() : 0;
    if (!agyPid) return 0;
    return countCommands({ agyPid, line, fs: this.sdk.procFS || procFS() });
  }

  // watchDetached polls /proc while commands that outlived a turn (e.g.
  // IsDaemon: true) remain in the tray, dropping them once their process exits.
  watchDetached(delayMs = this.bgPollMs) {
    if (this.bgTimer) clearTimeout(this.bgTimer);
    this.bgTimer = null;
    if (this.stopping || !this.tasks.hasDetached()) return;
    this.bgTimer = setTimeout(() => {
      this.bgTimer = null;
      if (this.stopping) return;
      if (this.tasks.pruneDetached((line) => this.countCommandProcs(line))) {
        this.learn({ tasks: this.tasks.list() });
      }
      this.watchDetached();
    }, delayMs);
    if (this.bgTimer.unref) this.bgTimer.unref();
  }

  // pruneSubagents checks agy's brain dir for sub-agents that have reported
  // back or been killed, removing finished ones from the tray right away.
  pruneSubagents() {
    if (this.isNonAgy || this.stopping || !this.tasks.hasSubagents()) return false;
    const dir = brainDirOf(this.home, this.acpSessionId);
    if (!dir) return false;
    this.lastSubScan = this.now();
    const { bound, done } = this.subagents.scan(dir, this.tasks.subagentEntries());
    for (const { callID, convId } of bound) this.tasks.bindSubagent(callID, convId);
    if (this.tasks.completeSubagents(done)) {
      this.learn({ tasks: this.tasks.list() });
      return true;
    }
    return false;
  }

  // watchSubagents polls agy's brain dir while sub-agents are active so
  // finished ones drop out of the tray before the whole turn ends.
  watchSubagents(delayMs = this.subPollMs) {
    if (this.subTimer) clearTimeout(this.subTimer);
    this.subTimer = null;
    if (this.isNonAgy || this.stopping || !this.tasks.hasSubagents() || !brainDirOf(this.home, this.acpSessionId)) return;
    this.subTimer = setTimeout(() => {
      this.subTimer = null;
      if (this.stopping) return;
      this.pruneSubagents();
      this.watchSubagents();
    }, delayMs);
    if (this.subTimer.unref) this.subTimer.unref();
  }

  // endTurnTasks clears the turn's tool calls and finished tasks, while
  // keeping commands whose child process is still running in /proc.
  endTurnTasks() {
    if (this.subTimer) clearTimeout(this.subTimer);
    this.subTimer = null;
    this.calls.clear();
    if (this.tasks.clearTurn((line) => this.countCommandProcs(line))) {
      this.learn({ tasks: this.tasks.list() });
    }
    this.watchDetached();
  }

  // endTasks clears all background work (cancel, replay, or shutdown).
  endTasks() {
    if (this.bgTimer) clearTimeout(this.bgTimer);
    this.bgTimer = null;
    if (this.subTimer) clearTimeout(this.subTimer);
    this.subTimer = null;
    this.subagents.reset();
    this.calls.clear();
    if (this.tasks.clear()) this.learn({ tasks: [] });
  }

  // --- routes.mjs surface ---

  hello() {
    return {
      protocol: RUNNER_PROTOCOL,
      runtime: this.runtime,
      boot: this.boot,
      session: this.sid,
      busy: this.busy || this.rewinding || this.shells > 0,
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
    const effective = p.resolve(reply) || reply;
    this.broadcast({ type: "permission.replied", properties: { sessionID: this.sid, requestID: id, reply: effective } });
    this.signal("replied");
    this.quietSince = this.now();
    this.checkHandover();
    return true;
  }

  replyQuestion(id, answers) {
    const q = this.questions.get(id);
    if (!q) return false;
    this.questions.delete(id);
    q.resolveAnswers(answers);
    this.broadcast({ type: "question.replied", properties: { sessionID: this.sid, requestID: id } });
    this.signal("replied");
    this.quietSince = this.now();
    this.checkHandover();
    return true;
  }

  rejectQuestion(id) {
    const q = this.questions.get(id);
    if (!q) return false;
    this.questions.delete(id);
    q.reject();
    this.broadcast({ type: "question.rejected", properties: { sessionID: this.sid, requestID: id } });
    this.signal("replied");
    this.quietSince = this.now();
    this.checkHandover();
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
    this.checkQueued();
    this.checkHandover();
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
      this.openTurn(true);
      const res = await this.replyOrHandover(this.acp.prompt(this.acpSessionId, this.withNotes(item.blocks)));
      this.openTurn(false);
      if (this.stopping) return;
      this.turnEnded(item, started, res);
    } catch (err) {
      this.openTurn(false);
      if (this.stopping) return;
      this.turnFailed(item, err);
    }
  }

  // turnEnded closes a turn's books: it returned, or it was handed over to
  // the next queued prompt (res.handedOver). A turn handed over still has
  // its commands running, so they stay in the tray and keep holding a
  // restart; agy ends them under their old ids in a later turn. And the
  // session is not idle then: the page is not told it is.
  turnEnded(item, started, res) {
    const over = !!(res && res.handedOver);
    this.transcript.endAssistantTurn();
    if (over) this.handedOver = true;
    else this.endTurnTasks();
    if (this.turns) this.turns.completed(item.uuid);
    this.result = turnResult(this.result, started, Date.now(), res);
    this.state.keepResult(this.sid, this.result);
    this.persist();
    this.persistTranscript();
    this.interrupting = false;
    if (!over) this.broadcast({ type: "session.idle", properties: { sessionID: this.sid, result: this.result } });
    this.setBusy(this.promptQueue.length > 0);
    if (!over) this.refreshLimit();
  }

  turnFailed(item, err) {
    const text = err && err.message ? err.message : String(err);
    const cancelled = this.interrupting;
    this.interrupting = false;
    if (cancelled) this.endTasks();
    else this.endTurnTasks();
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
    this.persistTranscript();
    this.broadcast({ type: "session.idle", properties: { sessionID: this.sid, result: this.result } });
    this.setBusy(this.promptQueue.length > 0);
  }

  // openTurn marks a session/prompt open or ended; either way what a queued
  // prompt waits on is said anew (none, until the agent has been quiet).
  openTurn(open) {
    this.inTurn = open;
    this.spoke = false;
    if (open) this.quietSince = this.now();
    this.checkQueued();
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
    if (asksFirst(mode) && !this.canAsk()) throw refusal(WOULD_NOT_ASK);
    await this.ensureReady();
    const acpMode = this.acpTargetMode(mode);
    await this.applyAcpMode(acpMode);
    this.choose(mode);
    this.learn({ permissionMode: mode });
  }

  async setEffort(level) {
    if (!this.turns) throw refusal("only a session runner changes its effort");
    if (!EFFORTS.includes(level) && !(this.isOpenCode && level === "default")) throw refusal(`not an effort to switch to: ${level}`);
    await this.ensureReady();
    const cur = (this.info.models || []).find((m) => m.value === this.info.model || m.model === this.info.model);
    const supported = cur && Array.isArray(cur.efforts) ? cur.efforts : [];
    const fallback = (this.defaultEffort && (!supported.length || supported.includes(this.defaultEffort)))
      ? this.defaultEffort
      : (supported.includes("default") ? "default" : (supported.includes("high") ? "high" : supported[0] || "high"));
    const target = level || fallback;
    if (supported.length && !supported.includes(target)) {
      throw refusal(`this model does not support effort "${target}"`);
    }
    await this.acp.setConfigOption(this.acpSessionId, this.effortConfigId, target);
    this.o.effort = level;
    this.learn({ effort: level });
  }

  async setModel(model) {
    if (!this.turns) throw refusal("only a session runner switches its model");
    const next = String(model || "").trim();
    if (!next) throw refusal("no model named");
    await this.ensureReady();
    const { base, effort } = this.isNonAgy ? { base: this.acpModelSlug(next), effort: "" } : splitModelSlug(next);
    if (!base) throw refusal("no model named");
    let res;
    try {
      res = await this.acp.setConfigOption(this.acpSessionId, "model", base);
    } catch (err) {
      if (typeof err?.code === "number") throw refusal(err.message || String(err));
      throw err;
    }
    this.o.model = next;
    const patch = this.modelPatchFromAcp(base, res);
    try {
      await this.reapplyModelEffort(this.o.effort || effort, patch);
    } finally {
      // Also when the effort call crashed: ACP already confirmed the model.
      this.learn(patch);
    }
  }

  async reapplyModelEffort(wantEffort, patch) {
    if (!wantEffort || wantEffort === patch.effort) return;
    try {
      await this.acp.setConfigOption(this.acpSessionId, this.effortConfigId, wantEffort);
      patch.effort = wantEffort;
    } catch (err) {
      // Only agy's own "no" (a JSON-RPC code) leaves the switch standing.
      if (typeof err?.code !== "number") throw err;
      this.log(`! could not set effort ${wantEffort}: ${err && err.message ? err.message : err}`);
    }
  }

  modelPatchFromAcp(base, res) {
    const patch = { model: base };
    if (!res || !Array.isArray(res.configOptions)) return patch;
    const learned = infoFromSessionResult(res, this.agyVersion, this.runtime);
    if (learned.models && learned.models.length) patch.models = learned.models;
    if (learned.model) patch.model = learned.model;
    this.defaultEffort = learned.effort || "";
    patch.effort = learned.effort || "";
    this.effortConfigId = effortConfigIdFromSessionResult(res, this.effortConfigId);
    return patch;
  }

  // stopTask ends one running command (acpcommands.mjs). agy then says the
  // command failed, which takes it out of the tray; the agent is told with
  // its next prompt that the person stopped it. A sub-agent has no process
  // of its own to end.
  async stopTask(id) {
    const task = this.tasks.list().find((t) => t.id === String(id));
    if (!task) throw refusal("that task is not running any more");
    const command = this.tasks.commandOf(task.id);
    if (!command || !task.stoppable) throw refusal("only a command can be stopped by itself on an Antigravity session; Stop ends the whole turn");
    const agyPid = this.acp && typeof this.acp.pid === "function" ? this.acp.pid() : 0;
    const found = findCommand({ agyPid, ...command, fs: this.sdk.procFS || procFS() });
    if (found.refuse) throw refusal(found.refuse);
    try {
      (this.sdk.kill || process.kill)(-found.pid, "SIGTERM");
    } catch (err) {
      throw refusal(`the command could not be stopped (${err && err.message ? err.message : err}): it may have just ended`);
    }
    this.log(`⚙ stopped the command "${task.description}" (process group ${found.pid})`);
    this.agentNotes.push(stoppedNote(task.description));
    if (this.tasks.hasDetached()) this.watchDetached(Math.min(250, this.bgPollMs));
  }

  async rewind(to, dry) {
    if (this.isOpenCode) throw refusal("rewind is not supported on OpenCode sessions yet");
    if (this.isCodex) throw refusal("rewind is not supported on Codex sessions yet");
    return agyRewind(this, to, dry);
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
    if (this.queuedTimer) clearTimeout(this.queuedTimer);
    this.queuedTimer = null;
    if (this.handoverTimer) clearTimeout(this.handoverTimer);
    this.handoverTimer = null;
    if (this.bgTimer) clearTimeout(this.bgTimer);
    this.bgTimer = null;
    if (this.subTimer) clearTimeout(this.subTimer);
    this.subTimer = null;
    const wasBusy = this.busy;
    this.log(`⚙ ending the ${this.runtimeTitle()} session`);
    if (this.isCodex) dropProxy(this.o.browser);
    this.persistTranscript();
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
    if (this.fenceServer) {
      await this.fenceServer.close();
      this.fenceServer = null;
    }
    if (this.loadoutDir && this.sdk.bridgeFS) {
      try { this.sdk.bridgeFS.rm(this.loadoutDir); } catch {}
    }
    if (this.opencodeInstrFile && this.sdk.bridgeFS) {
      try { this.sdk.bridgeFS.rm(this.opencodeInstrFile); } catch {}
    }
    for (const res of this.clients) res.end();
    if (wasBusy) await this.signal("stopped");
  }
}
