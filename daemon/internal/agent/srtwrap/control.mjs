import { chmodSync, mkdirSync, rmSync } from "node:fs";
import { createServer, isIP } from "node:net";
import { dirname } from "node:path";

const MAX_LINE_BYTES = 16 * 1024;

function parseValidPort(portStr) {
  if (!/^[1-9][0-9]{0,4}$/.test(portStr)) return null;
  const n = Number(portStr);
  return n <= 65535 ? n : null;
}

function parseBracketedIpv6(s) {
  const close = s.indexOf("]");
  if (close === -1) return null;
  const ip = s.slice(1, close);
  if (isIP(ip) !== 6) return null;
  const rest = s.slice(close + 1);
  if (rest === "") return `[${ip}]`;
  if (!rest.startsWith(":")) return null;
  const port = parseValidPort(rest.slice(1));
  return port !== null ? `[${ip}]:${port}` : null;
}

function parseHostPort(raw) {
  if (typeof raw !== "string") return null;
  const s = raw.trim();
  if (!s || /[\s\x00-\x1f/]/.test(s) || s.includes("://")) return null;
  if (s.startsWith("[")) return parseBracketedIpv6(s);
  const colon = s.lastIndexOf(":");
  if (colon !== -1 && s.indexOf(":") !== colon) return null; // unbracketed IPv6
  const host = colon === -1 ? s : s.slice(0, colon);
  if (colon !== -1 && parseValidPort(s.slice(colon + 1)) === null) return null;
  return validHostToken(host) ? s : null;
}

function validHostToken(host) {
  if (!host) return false;
  if (host === "localhost" || isIP(host) === 4) return true;
  if (host.startsWith("*.")) {
    const rest = host.slice(2);
    const parts = rest.split(".");
    return parts.length >= 2 && parts.every((p) => p.length > 0 && !p.includes("*"));
  }
  if (host.includes("*")) return false;
  return host.includes(".") && !host.startsWith(".") && !host.endsWith(".");
}

function cloneConfig(cfg) {
  const { filterRequest, ruleCallbacks, ...restNet } = cfg.network;
  const next = structuredClone({ ...cfg, network: restNet });
  if (filterRequest !== undefined) next.network.filterRequest = filterRequest;
  if (ruleCallbacks !== undefined) next.network.ruleCallbacks = ruleCallbacks;
  return next;
}

function allowEntry(entry, state) {
  const current = state.getConfig();
  if (!current) return { ok: false, error: "sandbox manager not initialized" };
  const next = cloneConfig(current);
  if (!next.network.allowedDomains.includes(entry)) {
    next.network.allowedDomains.push(entry);
  }
  next.network.deniedDomains = next.network.deniedDomains.filter((d) => d !== entry);
  state.updateConfig(next);
  return { ok: true, allowed: entry };
}

function denyEntry(entry, state) {
  const current = state.getConfig();
  if (!current) return { ok: false, error: "sandbox manager not initialized" };
  const next = cloneConfig(current);
  if (!next.network.deniedDomains.includes(entry)) {
    next.network.deniedDomains.push(entry);
  }
  next.network.allowedDomains = next.network.allowedDomains.filter((d) => d !== entry);
  state.updateConfig(next);
  return { ok: true, denied: entry };
}

export function applyControlCommand(cmd, state) {
  if (!cmd || typeof cmd !== "object" || Array.isArray(cmd)) {
    return { ok: false, error: "command must be a JSON object" };
  }
  switch (cmd.action) {
    case "ping":
      return { ok: true };
    case "allowHost": {
      const raw = cmd.port !== undefined && typeof cmd.host === "string" && !cmd.host.includes(":")
        ? `${cmd.host}:${cmd.port}`
        : cmd.host;
      const entry = parseHostPort(raw);
      if (!entry) return { ok: false, error: `invalid host: ${JSON.stringify(cmd.host)}` };
      return allowEntry(entry, state);
    }
    case "allowDomain": {
      const entry = parseHostPort(cmd.domain);
      if (!entry) return { ok: false, error: `invalid domain: ${JSON.stringify(cmd.domain)}` };
      return allowEntry(entry, state);
    }
    case "denyDomain": {
      const entry = parseHostPort(cmd.domain);
      if (!entry) return { ok: false, error: `invalid domain: ${JSON.stringify(cmd.domain)}` };
      return denyEntry(entry, state);
    }
    default:
      return { ok: false, error: `unknown action: ${String(cmd.action ?? "")}` };
  }
}

function handleSocket(conn, state) {
  let buf = "";
  let rejected = false;
  conn.setEncoding("utf8");
  conn.on("data", (chunk) => {
    if (rejected) return;
    buf += chunk;
    if (Buffer.byteLength(buf, "utf8") > MAX_LINE_BYTES && !buf.includes("\n")) {
      rejected = true;
      conn.pause();
      conn.end(JSON.stringify({ ok: false, error: "command line too long" }) + "\n", () => conn.destroy());
      return;
    }
    let idx;
    while ((idx = buf.indexOf("\n")) !== -1) {
      const line = buf.slice(0, idx).trim();
      buf = buf.slice(idx + 1);
      if (!line) continue;
      let parsed;
      try {
        parsed = JSON.parse(line);
      } catch (err) {
        rejected = true;
        conn.pause();
        conn.end(JSON.stringify({ ok: false, error: `invalid JSON: ${err.message}` }) + "\n", () => conn.destroy());
        return;
      }
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
        rejected = true;
        conn.pause();
        conn.end(JSON.stringify({ ok: false, error: "command must be a JSON object" }) + "\n", () => conn.destroy());
        return;
      }
      let res;
      try {
        res = applyControlCommand(parsed, state);
      } catch (err) {
        console.error(`srtwrap control: command ${parsed?.action ?? ""} failed: ${err.message}`);
        res = { ok: false, error: `control command failed: ${err.message}` };
      }
      conn.write(JSON.stringify(res) + "\n");
    }
  });
  conn.on("error", (err) => {
    if (err && (err.code === "EPIPE" || err.code === "ECONNRESET")) return;
    console.error(`srtwrap control connection error: ${err?.message || err}`);
  });
}

export async function startControlServer({ socketPath, getConfig, updateConfig }) {
  mkdirSync(dirname(socketPath), { recursive: true, mode: 0o700 });
  rmSync(socketPath, { force: true });
  const sockets = new Set();
  const state = { getConfig, updateConfig };
  const server = createServer((conn) => {
    sockets.add(conn);
    conn.on("close", () => sockets.delete(conn));
    handleSocket(conn, state);
  });
  await new Promise((resolve, reject) => {
    const onListenErr = (err) => reject(err);
    server.once("error", onListenErr);
    server.listen(socketPath, () => {
      server.off("error", onListenErr);
      try {
        chmodSync(socketPath, 0o600);
      } catch (err) {
        server.close(() => rmSync(socketPath, { force: true }));
        reject(err);
        return;
      }
      server.on("error", (err) => {
        console.error(`srtwrap control server error on ${socketPath}: ${err.message}`);
      });
      resolve();
    });
  });
  return {
    server,
    socketPath,
    close: () =>
      new Promise((resolve) => {
        for (const s of sockets) s.destroy();
        server.close(() => {
          rmSync(socketPath, { force: true });
          resolve();
        });
      }),
  };
}
