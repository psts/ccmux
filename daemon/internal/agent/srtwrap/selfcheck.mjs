import { randomBytes } from "node:crypto";
import {
  closeSync,
  lstatSync,
  openSync,
  readdirSync,
  readFileSync,
  statSync,
  unlinkSync,
  writeSync,
} from "node:fs";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

// Matches daemon/internal/walls/check.go (walls.ExitRefused).
export const EXIT_REFUSED = 97;

const realFs = {
  openSync,
  writeSync,
  closeSync,
  unlinkSync,
  lstatSync,
  statSync,
  readdirSync,
  readFileSync,
};

export function parseSelfCheckArgs(argv) {
  const out = { writeDirs: [], readOnlyDir: undefined, hiddenPaths: [] };
  for (let i = 0; i < argv.length; i++) {
    const flag = argv[i];
    const val = argv[i + 1];
    if (flag === "--write-dir" && val) {
      out.writeDirs.push(val);
      i++;
    } else if (flag === "--ro-dir" && val) {
      out.readOnlyDir = val;
      i++;
    } else if (flag === "--hidden" && val) {
      out.hiddenPaths.push(val);
      i++;
    } else {
      throw new Error(`unknown self-check argument: ${flag}`);
    }
  }
  return out;
}

function checkWritable(dir, fs) {
  const probe = join(dir, `.srtwrap-probe-${process.pid}-${randomBytes(4).toString("hex")}`);
  let fd;
  try {
    fd = fs.openSync(probe, "wx", 0o600);
    fs.writeSync(fd, "ok");
    fs.closeSync(fd);
    fd = undefined;
    fs.unlinkSync(probe);
    return null;
  } catch (err) {
    if (fd !== undefined) {
      try {
        fs.closeSync(fd);
      } catch {
        // ignore
      }
    }
    return `writable dir check failed on ${dir}: ${err.code || err.message}`;
  }
}

function checkReadOnly(dir, fs) {
  const probe = join(dir, `.srtwrap-probe-${process.pid}-${randomBytes(4).toString("hex")}`);
  try {
    const fd = fs.openSync(probe, "wx", 0o600);
    fs.closeSync(fd);
    try {
      fs.unlinkSync(probe);
    } catch {
      // ignore
    }
    return `read-only dir check failed: ${dir} accepted a write`;
  } catch (err) {
    if (err.code === "EROFS" || err.code === "EACCES" || err.code === "EPERM") {
      return null;
    }
    return `read-only dir check unexpected error on ${dir}: ${err.code || err.message}`;
  }
}

function isAccessDeniedOrMissing(err) {
  return err.code === "ENOENT" || err.code === "EACCES" || err.code === "EPERM" || err.code === "ENOTDIR";
}

function checkHiddenDir(p, fs) {
  try {
    const entries = fs.readdirSync(p);
    return entries.length === 0 ? null : `hidden dir ${p} is readable and contains ${entries.length} entries`;
  } catch (err) {
    return isAccessDeniedOrMissing(err) ? null : `hidden dir check error on ${p}: ${err.code || err.message}`;
  }
}

function checkHiddenFile(p, fs) {
  try {
    const body = fs.readFileSync(p);
    return body.length === 0 ? null : `hidden file ${p} is readable (${body.length} bytes)`;
  } catch (err) {
    return isAccessDeniedOrMissing(err) ? null : `hidden file check error on ${p}: ${err.code || err.message}`;
  }
}

function checkHiddenPath(p, fs) {
  let st;
  try {
    st = fs.lstatSync(p);
    if (st.isSymbolicLink()) st = fs.statSync(p);
  } catch (err) {
    return isAccessDeniedOrMissing(err) ? null : `hidden path check error on ${p}: ${err.code || err.message}`;
  }
  if (st.isCharacterDevice()) return null;
  if (st.isSocket()) return `hidden path ${p} is an exposed socket`;
  return st.isDirectory() ? checkHiddenDir(p, fs) : checkHiddenFile(p, fs);
}

export function runSelfCheck({ writeDirs = [], readOnlyDir, hiddenPaths = [] }, fs = realFs) {
  for (const dir of writeDirs) {
    const err = checkWritable(dir, fs);
    if (err) return { ok: false, error: err };
  }
  if (readOnlyDir) {
    const err = checkReadOnly(readOnlyDir, fs);
    if (err) return { ok: false, error: err };
  }
  for (const p of hiddenPaths) {
    const err = checkHiddenPath(p, fs);
    if (err) return { ok: false, error: err };
  }
  return { ok: true };
}

function isDirectRun() {
  return Boolean(process.argv[1]) && import.meta.url === pathToFileURL(process.argv[1]).href;
}

if (isDirectRun()) {
  try {
    const res = runSelfCheck(parseSelfCheckArgs(process.argv.slice(2)));
    if (!res.ok) {
      console.error(`srtwrap self-check refused: ${res.error}`);
      process.exit(EXIT_REFUSED);
    }
  } catch (err) {
    console.error(`srtwrap self-check error: ${err.message}`);
    process.exit(EXIT_REFUSED);
  }
}
