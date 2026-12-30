import { readFileSync } from "node:fs";
import { BlockList, isIP } from "node:net";
import { networkInterfaces } from "node:os";
import { isAbsolute } from "node:path";
import { GITHUB_INJECT_HOSTS } from "./github.mjs";

// Private, loopback, Tailscale CGNAT, link-local, and IPv6 ULA/link-local ranges
// always blocked for resolved hostnames (and for direct IP literals unless
// explicitly listed in allowedDomains / allowedLoopbackPorts).
export const DEFAULT_DENIED_RESOLVED_ADDRESSES = Object.freeze([
  "127.0.0.0/8",
  "10.0.0.0/8",
  "172.16.0.0/12",
  "192.168.0.0/16",
  "100.64.0.0/10",
  "169.254.0.0/16",
  "::1/128",
  "fc00::/7",
  "fe80::/10",
]);

const EXTRA_PRIVATE_LITERAL_RANGES = Object.freeze([
  "0.0.0.0/8",
  "::/128",
  "224.0.0.0/4",
  "ff00::/8",
  "255.255.255.255/32",
  "100.100.100.200/32",
  "168.63.129.16/32",
  "192.0.0.192/32",
]);

function assertStringList(val, field, opts = {}) {
  if (val === undefined) return [];
  if (!Array.isArray(val)) throw new Error(`${field} must be an array`);
  const out = [];
  for (const item of val) {
    if (typeof item !== "string" || item.length === 0 || item.includes("\0")) {
      throw new Error(`${field} entries must be non-empty strings without NUL bytes`);
    }
    if (opts.absolute && !isAbsolute(item)) {
      throw new Error(`${field} entry must be an absolute path: ${item}`);
    }
    if (!out.includes(item)) out.push(item);
  }
  return out;
}

function assertPortList(val, field) {
  if (val === undefined) return [];
  if (!Array.isArray(val)) throw new Error(`${field} must be an array`);
  const out = [];
  for (const p of val) {
    if (!Number.isInteger(p) || p < 1 || p > 65535) {
      throw new Error(`${field} entry must be an integer port 1..65535: ${p}`);
    }
    if (!out.includes(p)) out.push(p);
  }
  return out;
}

function assertPortMapList(val, field) {
  if (val === undefined) return [];
  if (!Array.isArray(val)) throw new Error(`${field} must be an array`);
  const out = [];
  const seenLocal = new Set();
  for (const item of val) {
    if (!item || typeof item !== "object" || Array.isArray(item)) {
      throw new Error(`${field} entries must be {localPort, hostPort} objects`);
    }
    const { localPort, hostPort } = item;
    if (!Number.isInteger(localPort) || localPort < 1 || localPort > 65535) {
      throw new Error(`${field} localPort must be an integer port 1..65535: ${localPort}`);
    }
    if (!Number.isInteger(hostPort) || hostPort < 1 || hostPort > 65535) {
      throw new Error(`${field} hostPort must be an integer port 1..65535: ${hostPort}`);
    }
    if (seenLocal.has(localPort)) {
      throw new Error(`${field} duplicate localPort: ${localPort}`);
    }
    seenLocal.add(localPort);
    out.push({ localPort, hostPort });
  }
  return out;
}

function assertOptionalAbsPath(val, field) {
  if (val === undefined || val === "") return undefined;
  if (typeof val !== "string" || val.includes("\0") || !isAbsolute(val)) {
    throw new Error(`${field} must be an absolute path`);
  }
  return val;
}

function assertIgnoreViolations(val) {
  if (val === undefined) return undefined;
  if (typeof val !== "object" || val === null || Array.isArray(val)) {
    throw new Error("ignoreViolations must be an object mapping command patterns to string arrays");
  }
  const out = {};
  for (const [k, v] of Object.entries(val)) {
    out[k] = assertStringList(v, `ignoreViolations[${k}]`);
  }
  return out;
}

export function validateSpec(raw) {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
    throw new Error("sandbox spec must be a JSON object");
  }
  if (raw.allowPublicInternet !== undefined && typeof raw.allowPublicInternet !== "boolean") {
    throw new Error("allowPublicInternet must be a boolean");
  }
  if (raw.githubPush !== undefined && typeof raw.githubPush !== "boolean") {
    throw new Error("githubPush must be a boolean");
  }
  if (raw.allowSSHAgent !== undefined && typeof raw.allowSSHAgent !== "boolean") {
    throw new Error("allowSSHAgent must be a boolean");
  }
  const spec = {
    allowedLoopbackPorts: assertPortList(raw.allowedLoopbackPorts, "allowedLoopbackPorts"),
    loopbackPortMaps: assertPortMapList(raw.loopbackPortMaps, "loopbackPortMaps"),
    allowedHosts: assertStringList(raw.allowedHosts, "allowedHosts"),
    allowedDomains: assertStringList(raw.allowedDomains, "allowedDomains"),
    deniedDomains: assertStringList(raw.deniedDomains, "deniedDomains"),
    allowPublicInternet: raw.allowPublicInternet ?? true,
    githubPush: raw.githubPush === true,
    claudeLoginFile: assertOptionalAbsPath(raw.claudeLoginFile, "claudeLoginFile"),
    allowSSHAgent: raw.allowSSHAgent === true,
    allowUnixSockets: assertStringList(raw.allowUnixSockets, "allowUnixSockets", { absolute: true }),
    allowAllUnixSockets: raw.allowAllUnixSockets === true,
    allowWrite: assertStringList(raw.allowWrite, "allowWrite", { absolute: true }),
    denyRead: assertStringList(raw.denyRead, "denyRead", { absolute: true }),
    denyWrite: assertStringList(raw.denyWrite, "denyWrite", { absolute: true }),
    allowRead: assertStringList(raw.allowRead, "allowRead", { absolute: true }),
    allowGitConfig: raw.allowGitConfig === true ? true : undefined,
    allowNestedUserNamespaces: raw.allowNestedUserNamespaces === true ? true : undefined,
    ignoreViolations: assertIgnoreViolations(raw.ignoreViolations),
    violationLog: assertOptionalAbsPath(raw.violationLog, "violationLog"),
    controlSocket: assertOptionalAbsPath(raw.controlSocket, "controlSocket"),
    devMuxSocket: assertOptionalAbsPath(raw.devMuxSocket, "devMuxSocket"),
    checkWriteDir: assertOptionalAbsPath(raw.checkWriteDir, "checkWriteDir"),
    checkWriteDirs: assertStringList(raw.checkWriteDirs, "checkWriteDirs", { absolute: true }),
    checkReadOnlyDir: assertOptionalAbsPath(raw.checkReadOnlyDir, "checkReadOnlyDir"),
    checkHiddenPaths: assertStringList(raw.checkHiddenPaths, "checkHiddenPaths", { absolute: true }),
    bwrapPath: assertOptionalAbsPath(raw.bwrapPath, "bwrapPath"),
    socatPath: assertOptionalAbsPath(raw.socatPath, "socatPath"),
  };
  if (spec.controlSocket && spec.allowUnixSockets.includes(spec.controlSocket)) {
    throw new Error("controlSocket must stay host-side and must not appear in allowUnixSockets");
  }
  if (spec.controlSocket && spec.devMuxSocket && spec.controlSocket === spec.devMuxSocket) {
    throw new Error("devMuxSocket must not equal controlSocket");
  }
  for (const pm of spec.loopbackPortMaps) {
    if (spec.allowedLoopbackPorts.includes(pm.localPort)) {
      throw new Error(`loopbackPortMaps localPort collides with allowedLoopbackPorts: ${pm.localPort}`);
    }
  }
  return spec;
}

export function loadSpec(specPath) {
  const text = readFileSync(specPath, "utf8");
  let parsed;
  try {
    parsed = JSON.parse(text);
  } catch (err) {
    throw new Error(`failed to parse sandbox spec ${specPath}: ${err.message}`);
  }
  return validateSpec(parsed);
}

const SELFCHECK_PROBE_PREFIX = ".srtwrap-probe-";

function mergeIgnoreViolations(spec) {
  const base = spec.ignoreViolations
    ? Object.fromEntries(Object.entries(spec.ignoreViolations).map(([k, v]) => [k, [...v]]))
    : undefined;
  if (!spec.checkReadOnlyDir) return base;
  const out = base ?? {};
  const wild = out["*"] ?? [];
  if (!wild.includes(SELFCHECK_PROBE_PREFIX)) wild.push(SELFCHECK_PROBE_PREFIX);
  out["*"] = wild;
  return out;
}

export function buildDeniedResolvedAddresses(localAddresses = defaultLocalAddresses()) {
  if (localAddresses === null) {
    throw new Error("failed to enumerate local network interfaces; refusing to start sandbox");
  }
  const out = [...DEFAULT_DENIED_RESOLVED_ADDRESSES, ...EXTRA_PRIVATE_LITERAL_RANGES];
  for (const raw of localAddresses) {
    const clean = stripZone(raw);
    const fam = isIP(clean);
    if (!fam) continue;
    const entry = `${clean}/${fam === 4 ? 32 : 128}`;
    if (!out.includes(entry)) out.push(entry);
  }
  return out;
}

function buildNetworkConfig(spec, opts = {}) {
  const allowedDomains = [];
  for (const port of spec.allowedLoopbackPorts) {
    const entry = `127.0.0.1:${port}`;
    if (!allowedDomains.includes(entry)) allowedDomains.push(entry);
  }
  for (const { hostPort } of spec.loopbackPortMaps || []) {
    const entry = `127.0.0.1:${hostPort}`;
    if (!allowedDomains.includes(entry)) allowedDomains.push(entry);
  }
  for (const d of [...spec.allowedDomains, ...(spec.allowedHosts || [])]) {
    if (!allowedDomains.includes(d)) allowedDomains.push(d);
  }
  const maskGitHub = Boolean(spec.githubPush && opts.githubTokenAvailable);
  if (maskGitHub) {
    for (const host of GITHUB_INJECT_HOSTS) {
      if (!allowedDomains.includes(host)) allowedDomains.push(host);
    }
  }
  const network = {
    allowedDomains,
    deniedDomains: [...spec.deniedDomains],
    deniedResolvedAddresses: buildDeniedResolvedAddresses(),
  };
  if (spec.allowUnixSockets.length > 0) network.allowUnixSockets = [...spec.allowUnixSockets];
  if (spec.allowAllUnixSockets) network.allowAllUnixSockets = true;
  if (maskGitHub || spec.claudeLoginFile) {
    // Exclude loopback from TLS termination so socat bridges (plain HTTP and
    // server-speaks-first protocols like Postgres/Redis) pass straight through.
    network.tlsTerminate = { excludeDomains: ["127.0.0.1", "localhost"] };
    if (opts.filterRequest) network.filterRequest = opts.filterRequest;
  }
  return network;
}

function buildCredentialsConfig(spec, opts = {}) {
  const envVars = spec.githubPush && opts.githubTokenAvailable
    ? [
        { name: "GITHUB_TOKEN", mode: "mask", injectHosts: [...GITHUB_INJECT_HOSTS] },
        { name: "GH_TOKEN", mode: "deny" },
      ]
    : [
        // Defense in depth: never let a stray host GITHUB_TOKEN / GH_TOKEN leak
        // into Strict sessions (or Standard sessions without masked token).
        { name: "GITHUB_TOKEN", mode: "deny" },
        { name: "GH_TOKEN", mode: "deny" },
      ];
  if (!spec.allowSSHAgent) {
    envVars.push({ name: "SSH_AUTH_SOCK", mode: "deny" });
  }
  return { envVars };
}

function buildFilesystemConfig(spec) {
  const filesystem = {
    allowWrite: [...spec.allowWrite],
    denyRead: [...spec.denyRead],
    denyWrite: [...spec.denyWrite],
  };
  if (spec.allowRead.length > 0) filesystem.allowRead = [...spec.allowRead];
  if (spec.allowGitConfig !== undefined) filesystem.allowGitConfig = spec.allowGitConfig;
  return filesystem;
}

export function buildRuntimeConfig(spec, opts = {}) {
  const cfg = {
    network: buildNetworkConfig(spec, opts),
    filesystem: buildFilesystemConfig(spec),
    credentials: buildCredentialsConfig(spec, opts),
  };
  const ignoreViolations = mergeIgnoreViolations(spec);
  if (ignoreViolations) cfg.ignoreViolations = ignoreViolations;
  if (spec.allowNestedUserNamespaces !== undefined) {
    cfg.allowNestedUserNamespaces = spec.allowNestedUserNamespaces;
  }
  if (spec.bwrapPath) cfg.bwrapPath = spec.bwrapPath;
  if (spec.socatPath) cfg.socatPath = spec.socatPath;
  return cfg;
}

function addCidr(blockList, entry) {
  const slash = entry.indexOf("/");
  const addr = slash === -1 ? entry : entry.slice(0, slash);
  const fam = isIP(addr);
  if (!fam) return;
  const family = fam === 4 ? "ipv4" : "ipv6";
  const max = fam === 4 ? 32 : 128;
  const prefix = slash === -1 ? max : Number(entry.slice(slash + 1));
  if (Number.isInteger(prefix) && prefix >= 0 && prefix <= max) {
    blockList.addSubnet(addr, prefix, family);
  }
}

function buildPrivateBlockList(extraAddresses = []) {
  const list = new BlockList();
  for (const r of DEFAULT_DENIED_RESOLVED_ADDRESSES) addCidr(list, r);
  for (const r of EXTRA_PRIVATE_LITERAL_RANGES) addCidr(list, r);
  for (const a of extraAddresses) {
    const clean = stripZone(a);
    if (isIP(clean)) addCidr(list, clean);
  }
  return list;
}

function stripZone(addr) {
  const pct = addr.indexOf("%");
  return pct === -1 ? addr : addr.slice(0, pct);
}

function canonicalHost(raw) {
  if (typeof raw !== "string" || raw.length === 0) return "";
  let h = raw.trim().toLowerCase();
  if (h.startsWith("[") && h.endsWith("]")) h = h.slice(1, -1);
  h = stripZone(h).replace(/\.$/, "");
  if (isIP(h)) return h;
  try {
    const parsed = new URL(`http://${h.includes(":") ? `[${h}]` : h}/`).hostname;
    return parsed.startsWith("[") && parsed.endsWith("]") ? parsed.slice(1, -1) : parsed;
  } catch {
    return "";
  }
}

function embeddedIPv4Of(ipv6) {
  const m = ipv6.match(/^::ffff:(\d+\.\d+\.\d+\.\d+)$/i);
  if (m && isIP(m[1]) === 4) return m[1];
  let expanded;
  try {
    expanded = new URL(`http://[${ipv6}]/`).hostname.slice(1, -1);
  } catch {
    return undefined;
  }
  const [head = "", tail] = expanded.split("::");
  const lead = head ? head.split(":") : [];
  const rest = tail ? tail.split(":") : [];
  const fill = tail === undefined ? 0 : 8 - lead.length - rest.length;
  if (fill < 0 || lead.length + fill + rest.length !== 8) return undefined;
  const g = [...lead, ...Array(fill).fill("0"), ...rest].map((x) => parseInt(x, 16));
  const quad = (hi, lo) => `${hi >> 8}.${hi & 255}.${lo >> 8}.${lo & 255}`;
  if (g[0] === 0x2002) return quad(g[1], g[2]);
  if (g[0] === 0x64 && g[1] === 0xff9b && g.slice(2, 6).every((x) => x === 0)) {
    return quad(g[6], g[7]);
  }
  if (g.slice(0, 5).every((x) => x === 0) && (g[5] === 0 || g[5] === 0xffff)) {
    return quad(g[6], g[7]);
  }
  return undefined;
}

function defaultLocalAddresses() {
  try {
    return Object.values(networkInterfaces())
      .flat()
      .flatMap((i) => (i && i.address ? [i.address] : []));
  } catch (err) {
    console.error(`srtwrap: failed to enumerate local network interfaces: ${err.message}`);
    return null;
  }
}

export function isBlockedDirectHost(host, localAddresses = defaultLocalAddresses()) {
  if (localAddresses === null) return true;
  const h = canonicalHost(host);
  if (!h) return true;
  if (h === "localhost" || h.endsWith(".localhost")) return true;
  const fam = isIP(h);
  if (!fam) return false;
  const blockList = buildPrivateBlockList(localAddresses);
  const family = fam === 4 ? "ipv4" : "ipv6";
  if (blockList.check(h, family)) return true;
  if (fam === 6) {
    const v4 = embeddedIPv4Of(h);
    if (v4 && blockList.check(v4, "ipv4")) return true;
  }
  return false;
}

function splitRuleHostPort(rule) {
  const s = typeof rule === "string" ? rule.trim().toLowerCase() : "";
  if (!s) return null;
  if (s.startsWith("[")) {
    const close = s.indexOf("]");
    if (close < 2) return null;
    const host = canonicalHost(s.slice(1, close));
    const rest = s.slice(close + 1);
    if (!host) return null;
    if (!rest) return { host, port: undefined };
    if (!rest.startsWith(":")) return null;
    const port = Number(rest.slice(1));
    return Number.isInteger(port) && port >= 1 && port <= 65535 ? { host, port } : null;
  }
  const colon = s.lastIndexOf(":");
  if (colon !== -1 && s.indexOf(":") === colon) {
    const port = Number(s.slice(colon + 1));
    if (!Number.isInteger(port) || port < 1 || port > 65535) return null;
    return { host: s.slice(0, colon), port };
  }
  return { host: s, port: undefined };
}

function matchesHostRule(host, port, rule) {
  const parsed = splitRuleHostPort(rule);
  if (!parsed) return false;
  if (parsed.port !== undefined && (port === undefined || Number(port) !== parsed.port)) {
    return false;
  }
  if (parsed.host.startsWith("*.")) {
    const suffix = parsed.host.slice(1); // ".example.com"
    return host.endsWith(suffix) && host.length > suffix.length;
  }
  return canonicalHost(parsed.host) === host;
}

export function createAskCallback(spec, opts = {}) {
  const getLocal = opts.localAddresses ?? defaultLocalAddresses;
  const preseeded = [...(spec.allowedDomains || []), ...(spec.allowedHosts || [])];
  const denied = spec.deniedDomains || [];
  return async ({ host, port }) => {
    const canon = canonicalHost(host);
    if (canon && denied.some((r) => matchesHostRule(canon, port, r))) {
      return { allow: false, reason: "domain explicitly denied" };
    }
    if (canon && preseeded.some((r) => matchesHostRule(canon, port, r))) {
      return true;
    }
    if (!spec.allowPublicInternet) {
      return { allow: false, reason: "public internet disabled" };
    }
    if (isBlockedDirectHost(host, getLocal())) {
      return { allow: false, reason: "private or local address blocked" };
    }
    return true;
  };
}
