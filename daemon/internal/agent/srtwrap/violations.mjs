import { randomBytes } from "node:crypto";
import {
  closeSync,
  constants,
  fchmodSync,
  mkdirSync,
  openSync,
  readFileSync,
  renameSync,
  statSync,
  unlinkSync,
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

const NOFOLLOW = constants.O_NOFOLLOW ?? 0;

function ensurePrivateLogFile(logPath) {
  mkdirSync(dirname(logPath), { recursive: true });
  const fd = openSync(logPath, constants.O_CREAT | constants.O_APPEND | constants.O_WRONLY | NOFOLLOW, 0o600);
  try {
    fchmodSync(fd, 0o600);
  } finally {
    closeSync(fd);
  }
}

function readExistingStats(logPath) {
  try {
    const fd = openSync(logPath, constants.O_RDONLY | NOFOLLOW);
    let raw;
    try {
      raw = readFileSync(fd, "utf8");
    } finally {
      closeSync(fd);
    }
    const lines = raw ? raw.split("\n").filter(Boolean).length : 0;
    return { lines, bytes: Buffer.byteLength(raw, "utf8") };
  } catch (err) {
    if (err && err.code !== "ENOENT") {
      console.error(`srtwrap: failed to read violation log ${logPath}: ${err.message}`);
    }
    return { lines: 0, bytes: 0 };
  }
}

function selectKeptLines(lines, keepLines, keepBytes) {
  const kept = [];
  let bytes = 0;
  for (let i = lines.length - 1; i >= 0 && kept.length < keepLines; i--) {
    const lineBytes = Buffer.byteLength(lines[i], "utf8") + 1;
    if (kept.length > 0 && bytes + lineBytes > keepBytes) break;
    kept.push(lines[i]);
    bytes += lineBytes;
  }
  kept.reverse();
  return kept;
}

export function trimLogFile(logPath, keepLines, keepBytes, ops = {}) {
  const writeFn = ops.writeFileSync ?? writeFileSync;
  const fchmodFn = ops.fchmodSync ?? fchmodSync;
  const renameFn = ops.renameSync ?? renameSync;
  const unlinkFn = ops.unlinkSync ?? unlinkSync;
  const rfd = openSync(logPath, constants.O_RDONLY | NOFOLLOW);
  let raw;
  try {
    raw = readFileSync(rfd, "utf8");
  } finally {
    closeSync(rfd);
  }
  const kept = selectKeptLines(raw.split("\n").filter(Boolean), keepLines, keepBytes);
  const body = kept.length > 0 ? kept.join("\n") + "\n" : "";
  const tmp = `${logPath}.tmp.${process.pid}.${randomBytes(4).toString("hex")}`;
  const wfd = openSync(tmp, constants.O_CREAT | constants.O_EXCL | constants.O_WRONLY | NOFOLLOW, 0o600);
  try {
    try {
      writeFn(wfd, body, "utf8");
      fchmodFn(wfd, 0o600);
    } finally {
      closeSync(wfd);
    }
    renameFn(tmp, logPath);
  } catch (err) {
    try {
      unlinkFn(tmp);
    } catch {}
    throw err;
  }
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
  let warnedWriteErr = false;

  function record(violation) {
    const event = parseViolationEvent(violation);
    if (!event) return false;
    if (shouldIgnoreEvent(event, violation.line, violation.command, ignoreViolations)) {
      return false;
    }
    const payload = JSON.stringify(event) + "\n";
    try {
      const fd = openSync(logPath, constants.O_CREAT | constants.O_APPEND | constants.O_WRONLY | NOFOLLOW, 0o600);
      try {
        writeFileSync(fd, payload, "utf8");
      } finally {
        closeSync(fd);
      }
      stats.lines += 1;
      stats.bytes += Buffer.byteLength(payload, "utf8");
      if (stats.lines > maxLines || stats.bytes > maxBytes) {
        stats = trimLogFile(logPath, Math.max(1, Math.floor(maxLines / 2)), Math.max(1, Math.floor(maxBytes / 2)));
      }
      return true;
    } catch (err) {
      if (!warnedWriteErr) {
        warnedWriteErr = true;
        console.error(`srtwrap: failed to record violation to ${logPath}: ${err.message}`);
      }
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
