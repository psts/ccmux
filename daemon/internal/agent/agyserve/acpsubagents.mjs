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

export const SPAWN_SKEW_MS = 15000;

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
    if (meta.createdMs < entry.since - SPAWN_SKEW_MS) continue;
    const score = matchScore(meta, entry);
    if (!score) continue;
    const better = score > bestScore
      || (score === bestScore && Math.abs(meta.createdMs - entry.since) < Math.abs(best.createdMs - entry.since));
    if (better) {
      best = meta;
      bestScore = score;
    }
  }
  return best;
}

export class SubagentWatcher {
  constructor(fs = null, { log = null } = {}) {
    this.fs = fs || defaultSubagentFS();
    this.log = typeof log === "function" ? log : () => {};
    this.subFiles = new Map(); // filename -> { conversationId, role, typeName, state, createdMs, mtimeMs }
    this.byConvId = new Map(); // conversationId -> meta
    this.claimed = new Set(); // conversationIds already bound to an invoke_subagent call
    this.seenMessages = new Set(); // message filenames already read or older than active tasks
    this.latestReport = new Map(); // sender conversationId -> latest report timestamp ms
    this.badJSON = new Map(); // path -> { mtimeMs, tries } for one mid-write retry
    this.loggedErrors = new Set(); // deduped non-ENOENT error keys
    this.lastBrainDir = "";
  }

  reset() {
    this.subFiles.clear();
    this.byConvId.clear();
    this.claimed.clear();
    this.seenMessages.clear();
    this.latestReport.clear();
    this.badJSON.clear();
    this.loggedErrors.clear();
    this.lastBrainDir = "";
  }

  logOnce(key, msg) {
    if (this.loggedErrors.has(key)) return;
    this.loggedErrors.add(key);
    this.log(msg);
  }

  safeReaddir(dir) {
    try {
      return this.fs.readdir(dir);
    } catch (err) {
      if (err && err.code !== "ENOENT") this.logOnce(`readdir:${dir}:${err.code || err.message}`, `! agy subagents: cannot read ${dir}: ${err.message || err}`);
      return [];
    }
  }

  safeStat(path) {
    try {
      return this.fs.stat(path);
    } catch (err) {
      if (err && err.code !== "ENOENT") this.logOnce(`stat:${path}:${err.code || err.message}`, `! agy subagents: cannot stat ${path}: ${err.message || err}`);
      return null;
    }
  }

  // readJSON parses path, allowing one silent retry on SyntaxError (mid-write)
  // before logging once and skipping until mtimeMs changes.
  readJSON(path, mtimeMs) {
    const prev = this.badJSON.get(path);
    if (prev && prev.mtimeMs === mtimeMs && prev.tries >= 2) return { doc: null, skip: true };
    let text;
    try {
      text = this.fs.readFile(path);
    } catch (err) {
      if (err && err.code !== "ENOENT") this.logOnce(`read:${path}:${err.code || err.message}`, `! agy subagents: cannot read ${path}: ${err.message || err}`);
      return { doc: null, skip: false };
    }
    try {
      const doc = JSON.parse(text);
      this.badJSON.delete(path);
      return { doc, skip: false };
    } catch (err) {
      const tries = prev && prev.mtimeMs === mtimeMs ? prev.tries + 1 : 1;
      this.badJSON.set(path, { mtimeMs, tries });
      if (tries >= 2) this.logOnce(`json:${path}:${mtimeMs}`, `! agy subagents: invalid JSON in ${path}: ${err.message || err}`);
      return { doc: null, skip: tries >= 2 };
    }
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
    for (const name of this.safeReaddir(dir)) {
      if (!name.endsWith(".json")) continue;
      const path = join(dir, name);
      const st = this.safeStat(path);
      if (!st) continue;
      const prev = this.subFiles.get(name);
      if (prev && prev.mtimeMs === st.mtimeMs) continue;
      const { doc } = this.readJSON(path, st.mtimeMs);
      if (!doc || typeof doc !== "object" || !doc.conversationId) continue;
      const desc = doc.subagentDescriptor && typeof doc.subagentDescriptor === "object" ? doc.subagentDescriptor : {};
      const createdMs = prev ? prev.createdMs : st.mtimeMs;
      const meta = {
        conversationId: String(doc.conversationId),
        role: String(desc.role || ""),
        typeName: String(desc.typeName || ""),
        state: String(doc.state || ""),
        createdMs,
        mtimeMs: st.mtimeMs,
      };
      this.subFiles.set(name, meta);
      this.byConvId.set(meta.conversationId, meta);
    }
  }

  refreshMessages(dir, minSince) {
    for (const name of this.safeReaddir(dir)) {
      if (!name.endsWith(".json") || name === "read.json" || this.seenMessages.has(name)) continue;
      const path = join(dir, name);
      const st = this.safeStat(path);
      if (!st) continue;
      if (st.mtimeMs < minSince - SPAWN_SKEW_MS) {
        this.seenMessages.add(name);
        continue;
      }
      const { doc, skip } = this.readJSON(path, st.mtimeMs);
      if (!doc || typeof doc !== "object") {
        if (skip) this.seenMessages.add(name);
        continue;
      }
      this.seenMessages.add(name);
      const sender = String(doc.sender || "");
      if (!sender) continue;
      const parsed = doc.timestamp ? Date.parse(doc.timestamp) : NaN;
      const ts = Number.isFinite(parsed) ? parsed : st.mtimeMs;
      if (ts > (this.latestReport.get(sender) || 0)) this.latestReport.set(sender, ts);
    }
  }

  bindActive(active) {
    const taken = new Set(this.claimed);
    const convOf = new Map();
    for (const e of active) {
      if (e.convId) {
        taken.add(e.convId);
        this.claimed.add(e.convId);
        convOf.set(e.callID, e.convId);
      }
    }
    const bound = [];
    const candidates = [...this.byConvId.values()].sort((a, b) => a.createdMs - b.createdMs);
    for (const e of active) {
      if (e.convId) continue;
      const hit = pickCandidate(candidates, e, taken);
      if (!hit) continue;
      taken.add(hit.conversationId);
      this.claimed.add(hit.conversationId);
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
