import {
  chmodSync,
  closeSync,
  constants,
  mkdirSync,
  openSync,
  readFileSync,
  renameSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname } from "node:path";

const DEFAULT_MAX_LINES = 1000;
const DEFAULT_MAX_BYTES = 256 * 1024;

export function parseViolationEvent(violation) {
  if (!violation || typeof violation.line !== "string") return null;
  const line = violation.line.trim();
  if (!line) return null;
  const at = (violation.timestamp instanceof Date ? violation.timestamp : new Date()).toISOString();

  const netMatch = line.match(/^deny (network-outbound|socks-tunnel) (\S+)(?: \((.+)\))?$/);
  if (netMatch) {
    const fallback = netMatch[1] === "socks-tunnel" ? "socks tunnel blocked" : "blocked by proxy";
    return { at, kind: "network", target: netMatch[2], reason: netMatch[3] || fallback };
  }
  const httpMatch = line.match(/^deny http-request (\S+ \S+)(?: \((.+)\))?$/);
  if (httpMatch) {
    return { at, kind: "network", target: httpMatch[1], reason: httpMatch[2] || "http request blocked" };
  }
  const writeMatch = line.match(/^deny ([a-zA-Z0-9_.-]+) (.+)$/);
  if (writeMatch) {
    return { at, kind: "write", target: writeMatch[2], reason: `write blocked (${writeMatch[1]})` };
  }
  return { at, kind: "write", target: line, reason: "sandbox violation" };
}

export function shouldIgnoreEvent(event, rawLine, command, ignoreViolations) {
  if (!ignoreViolations) return false;
  const matchesAny = (patterns) =>
    Array.isArray(patterns) &&
    patterns.some((p) => rawLine.includes(p) || (event && event.target.includes(p)));

  if (matchesAny(ignoreViolations["*"])) return true;
  if (typeof command !== "string") return false;
  for (const [cmdPattern, patterns] of Object.entries(ignoreViolations)) {
    if (cmdPattern !== "*" && command.includes(cmdPattern) && matchesAny(patterns)) {
      return true;
    }
  }
  return false;
}

function ensurePrivateLogFile(logPath) {
  mkdirSync(dirname(logPath), { recursive: true });
  const fd = openSync(logPath, constants.O_CREAT | constants.O_APPEND | constants.O_WRONLY, 0o600);
  closeSync(fd);
  chmodSync(logPath, 0o600);
}

function readExistingStats(logPath) {
  try {
    const raw = readFileSync(logPath, "utf8");
    const lines = raw ? raw.split("\n").filter(Boolean).length : 0;
    return { lines, bytes: Buffer.byteLength(raw, "utf8") };
  } catch {
    return { lines: 0, bytes: 0 };
  }
}

function trimLogFile(logPath, keepLines) {
  const raw = readFileSync(logPath, "utf8");
  const kept = raw.split("\n").filter(Boolean).slice(-keepLines);
  const body = kept.length > 0 ? kept.join("\n") + "\n" : "";
  const tmp = `${logPath}.tmp.${process.pid}`;
  writeFileSync(tmp, body, { mode: 0o600 });
  chmodSync(tmp, 0o600);
  renameSync(tmp, logPath);
  return { lines: kept.length, bytes: Buffer.byteLength(body, "utf8") };
}

export function createViolationLogger({
  logPath,
  ignoreViolations,
  maxLines = DEFAULT_MAX_LINES,
  maxBytes = DEFAULT_MAX_BYTES,
}) {
  if (!logPath) {
    return { record: () => false, attachToStore: () => () => {} };
  }
  ensurePrivateLogFile(logPath);
  let stats = readExistingStats(logPath);

  function record(violation) {
    const event = parseViolationEvent(violation);
    if (!event) return false;
    if (shouldIgnoreEvent(event, violation.line, violation.command, ignoreViolations)) {
      return false;
    }
    const payload = JSON.stringify(event) + "\n";
    try {
      const fd = openSync(logPath, constants.O_CREAT | constants.O_APPEND | constants.O_WRONLY, 0o600);
      try {
        writeFileSync(fd, payload, "utf8");
      } finally {
        closeSync(fd);
      }
      stats.lines += 1;
      stats.bytes += Buffer.byteLength(payload, "utf8");
      if (stats.lines > maxLines || stats.bytes > maxBytes) {
        stats = trimLogFile(logPath, Math.max(1, Math.floor(maxLines / 2)));
      }
      return true;
    } catch {
      // Telemetry is diagnostic only; never fail or gate the sandboxed session.
      return false;
    }
  }

  function attachToStore(store) {
    let seenTotal = typeof store.getTotalCount === "function" ? store.getTotalCount() : 0;
    return store.subscribe((violations) => {
      const total = typeof store.getTotalCount === "function"
        ? store.getTotalCount()
        : violations.length;
      const added = total - seenTotal;
      if (added <= 0) return;
      seenTotal = total;
      const fresh = violations.slice(-Math.min(added, violations.length));
      for (const v of fresh) record(v);
    });
  }

  return { record, attachToStore, logPath, getMode: () => statSync(logPath).mode & 0o777 };
}
