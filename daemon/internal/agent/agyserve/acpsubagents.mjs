// SubagentWatcher: detects when Antigravity sub-agents finish reporting back or
// are killed, since ACP completes `invoke_subagent` as soon as the sub-agent
// launches and emits no completion event when its report arrives.
//
// Antigravity writes two files under
// ~/.gemini/antigravity-cli/brain/<acpSessionId>/.system_generated/:
// - subagents/<convId>.json: maps { conversationId, subagentDescriptor: { role,
//   typeName }, state: "SUBAGENT_STATE_ALIVE" | "SUBAGENT_STATE_KILLED" }.
// - messages/<msgId>.json: written when a sub-agent reports back, carrying
//   { sender: "<convId>", timestamp: "<ISO>" } (subagents/<convId>.json stays
//   SUBAGENT_STATE_ALIVE even after the report).
//
// Active only while LiveTasks holds local_agent entries on Antigravity. When
// the folder is missing or unreadable (e.g. a future agy layout change), scan
// returns no completions and LiveTasks falls back to clearTurn().
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";

const SPAWN_SKEW_MS = 15000;

export function defaultSubagentFS() {
  return {
    readdir: (d) => readdirSync(d),
    stat: (p) => statSync(p),
    readFile: (p) => readFileSync(p, "utf8"),
  };
}

// brainDirOf returns agy's brain directory for acpSessionId, or "" if unsafe.
export function brainDirOf(home, acpSessionId) {
  const h = String(home || "");
  const id = String(acpSessionId || "");
  if (!h || !id || id === "." || id === ".." || /[/\\\x00]/.test(id)) return "";
  return join(h, ".gemini", "antigravity-cli", "brain", id);
}

function safeReaddir(fs, dir) {
  try {
    return fs.readdir(dir);
  } catch {
    return [];
  }
}

function safeStat(fs, path) {
  try {
    return fs.stat(path);
  } catch {
    return null;
  }
}

function safeReadJSON(fs, path) {
  try {
    return JSON.parse(fs.readFile(path));
  } catch {
    return null;
  }
}

function matchScore(meta, entry) {
  const roleOK = !!entry.role && meta.role === entry.role;
  const typeOK = !!entry.typeName && meta.typeName === entry.typeName;
  if (roleOK && (typeOK || !entry.typeName)) return 3;
  if (roleOK) return 2;
  if (!entry.role && typeOK) return 1;
  return 0;
}

function pickCandidate(candidates, entry, taken) {
  let best = null;
  let bestScore = 0;
  for (const meta of candidates) {
    if (taken.has(meta.conversationId)) continue;
    if (meta.mtimeMs < entry.since - SPAWN_SKEW_MS) continue;
    const score = matchScore(meta, entry);
    if (!score) continue;
    const better = score > bestScore
      || (score === bestScore && Math.abs(meta.mtimeMs - entry.since) < Math.abs(best.mtimeMs - entry.since));
    if (better) {
      best = meta;
      bestScore = score;
    }
  }
  return best;
}

export class SubagentWatcher {
  constructor(fs = null) {
    this.fs = fs || defaultSubagentFS();
    this.subFiles = new Map(); // filename -> { conversationId, role, typeName, state, mtimeMs }
    this.byConvId = new Map(); // conversationId -> meta
    this.seenMessages = new Set(); // message filenames already read or older than active tasks
    this.latestReport = new Map(); // sender conversationId -> latest report timestamp ms
    this.lastBrainDir = "";
  }

  reset() {
    this.subFiles.clear();
    this.byConvId.clear();
    this.seenMessages.clear();
    this.latestReport.clear();
    this.lastBrainDir = "";
  }

  // scan binds unbound active subagents to their conversationIds and returns
  // { bound: [{ callID, convId }], done: [callID] }.
  scan(brainDir, active) {
    if (!brainDir || !Array.isArray(active) || !active.length) return { bound: [], done: [] };
    if (this.lastBrainDir && this.lastBrainDir !== brainDir) this.reset();
    this.lastBrainDir = brainDir;
    const sysDir = join(brainDir, ".system_generated");
    this.refreshSubagents(join(sysDir, "subagents"));
    const minSince = active.reduce((m, e) => (e.since < m ? e.since : m), active[0].since);
    this.refreshMessages(join(sysDir, "messages"), minSince);
    const { bound, convOf } = this.bindActive(active);
    const done = [];
    for (const entry of active) {
      const convId = convOf.get(entry.callID) || "";
      if (convId && this.isFinished(convId, entry.since)) done.push(entry.callID);
    }
    return { bound, done };
  }

  refreshSubagents(dir) {
    for (const name of safeReaddir(this.fs, dir)) {
      if (!name.endsWith(".json")) continue;
      const path = join(dir, name);
      const st = safeStat(this.fs, path);
      if (!st) continue;
      const prev = this.subFiles.get(name);
      if (prev && prev.mtimeMs === st.mtimeMs) continue;
      const doc = safeReadJSON(this.fs, path);
      if (!doc || typeof doc !== "object" || !doc.conversationId) continue;
      const desc = doc.subagentDescriptor && typeof doc.subagentDescriptor === "object" ? doc.subagentDescriptor : {};
      const meta = {
        conversationId: String(doc.conversationId),
        role: String(desc.role || ""),
        typeName: String(desc.typeName || ""),
        state: String(doc.state || ""),
        mtimeMs: st.mtimeMs,
      };
      this.subFiles.set(name, meta);
      this.byConvId.set(meta.conversationId, meta);
    }
  }

  refreshMessages(dir, minSince) {
    for (const name of safeReaddir(this.fs, dir)) {
      if (!name.endsWith(".json") || name === "read.json" || this.seenMessages.has(name)) continue;
      const path = join(dir, name);
      const st = safeStat(this.fs, path);
      if (!st) continue;
      if (st.mtimeMs < minSince - SPAWN_SKEW_MS) {
        this.seenMessages.add(name);
        continue;
      }
      const doc = safeReadJSON(this.fs, path);
      if (!doc || typeof doc !== "object") continue; // may be mid-write; retry next poll
      this.seenMessages.add(name);
      const sender = String(doc.sender || "");
      if (!sender) continue;
      const parsed = doc.timestamp ? Date.parse(doc.timestamp) : NaN;
      const ts = Number.isFinite(parsed) ? parsed : st.mtimeMs;
      if (ts > (this.latestReport.get(sender) || 0)) this.latestReport.set(sender, ts);
    }
  }

  bindActive(active) {
    const taken = new Set();
    const convOf = new Map();
    for (const e of active) {
      if (e.convId) {
        taken.add(e.convId);
        convOf.set(e.callID, e.convId);
      }
    }
    const bound = [];
    const candidates = [...this.byConvId.values()].sort((a, b) => a.mtimeMs - b.mtimeMs);
    for (const e of active) {
      if (e.convId) continue;
      const hit = pickCandidate(candidates, e, taken);
      if (!hit) continue;
      taken.add(hit.conversationId);
      convOf.set(e.callID, hit.conversationId);
      bound.push({ callID: e.callID, convId: hit.conversationId });
    }
    return { bound, convOf };
  }

  isFinished(convId, since) {
    const meta = this.byConvId.get(convId);
    if (meta && meta.state && meta.state !== "SUBAGENT_STATE_ALIVE") return true;
    const reported = this.latestReport.get(convId) || 0;
    return reported >= since;
  }
}
