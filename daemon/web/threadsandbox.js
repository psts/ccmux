// threadsandbox.js: pure view-model helpers for per-repo sandbox policy
// controls, badges, and restart bars on the thread page. No DOM or fetch;
// threadsandboxctl.js wires the dialog and actions, threadsandbox_test.js
// runs directly under node --test.
((root) => {
  "use strict";

  const MODES = [
    {
      id: "standard",
      label: "Standard (default)",
      summary: "Repo, .ccmux/docs, and window shared folder are writable (.git/hooks and .git/config stay read-only). Host secrets stay hidden; chrome-pool and listed ports or hosts are bridged. Task builders and helpers keep to their own worktree and get the listed ports and hosts, this window's dev servers and each other's test servers, never chrome-pool.",
    },
    {
      id: "strict",
      label: "Strict",
      summary: "Repo stays read-only (worktrees only for builders and helpers). Only ccmuxd and LLM proxy ports are bridged, for builders and helpers too; repo extra folders, ports, and hosts are ignored.",
    },
    {
      id: "off",
      label: "Off",
      summary: "No srt sandbox for this repo's sessions, co-workers, task builders and helpers (systemd caps still apply). They can all read this host's secrets, such as SSH keys.",
    },
  ];

  const VALID_MODES = new Set(MODES.map((m) => m.id));

  // WALLED_SESSION_MODES are the modes a running session reports
  // (sandboxMode) when it is behind the sandbox. "builder" is a task builder
  // or helper in a Standard repo: files and secrets as Strict, the repo's
  // ports and hosts as Standard. It is never a repo's saved mode, so it is
  // not in MODES.
  const WALLED_SESSION_MODES = new Set(["standard", "strict", "builder"]);

  const SSH_MODES = [
    {
      id: "",
      label: "Off (default)",
      summary: "All of ~/.ssh and host SSH agents stay hidden.",
    },
    {
      id: "agent",
      label: "SSH agent only (recommended)",
      summary: "Forwards SSH_AUTH_SOCK and exposes read-only ~/.ssh/config and known_hosts. Private keys stay hidden.",
    },
    {
      id: "readonly",
      label: "Read-only ~/.ssh",
      summary: "Exposes ~/.ssh read-only to Standard sessions (never writable).",
      warning: "Warning: Standard sessions in this repo can read your SSH private keys. Prefer SSH agent only or host-managed SSH tunnels when possible.",
    },
  ];

  const VALID_SSH_MODES = new Set(SSH_MODES.map((m) => m.id));

  function sshBadgeText(sshOptIn) {
    if (sshOptIn === "agent") return "SSH agent";
    if (sshOptIn === "readonly") return "SSH ~/.ssh (ro)";
    return "";
  }

  // menuLabel formats the repo right-click menu entry. Never guesses a mode
  // when the daemon answer is missing or failed.
  function menuLabel(data) {
    if (data === undefined) return "Sandbox: …";
    const mode = data && data.policy && typeof data.policy.mode === "string" ? data.policy.mode : "";
    if (!VALID_MODES.has(mode)) return "Sandbox: unknown";
    const ssh = mode === "standard" && data.policy ? sshBadgeText(data.policy.sshOptIn) : "";
    return ssh ? `Sandbox: ${mode} · ${ssh}` : `Sandbox: ${mode}`;
  }

  // draftFrom builds an editable dialog state from a GET /v1/workspaces/{id}/sandbox response.
  function draftFrom(data) {
    const p = (data && data.policy) || {};
    return {
      mode: VALID_MODES.has(p.mode) ? p.mode : "standard",
      denyRepoEnv: !!p.denyRepoEnv,
      sshOptIn: VALID_SSH_MODES.has(p.sshOptIn) ? p.sshOptIn : "",
      extraWrite: Array.isArray(p.extraWrite) ? [...p.extraWrite] : [],
      allowedPorts: Array.isArray(p.allowedPorts) ? [...p.allowedPorts] : [],
      allowedHosts: Array.isArray(p.allowedHosts) ? [...p.allowedHosts] : [],
    };
  }

  function validateFolder(raw) {
    const s = String(raw || "").trim();
    if (!s) return { error: "Enter a full folder path." };
    if (!s.startsWith("/")) return { error: "Folder path must start with /." };
    if (/[\r\n\0]/.test(s)) return { error: "Folder path cannot contain line breaks." };
    return { value: s };
  }

  function validatePort(raw) {
    const s = String(raw || "").trim();
    if (!/^[1-9][0-9]{0,4}$/.test(s)) return { error: "Port must be a number from 1 to 65535." };
    const n = Number(s);
    if (!Number.isInteger(n) || n < 1 || n > 65535) return { error: "Port must be a number from 1 to 65535." };
    return { value: n };
  }

  function validateHost(raw) {
    const s = String(raw || "").trim().toLowerCase();
    if (!s) return { error: "Enter a host or host:port." };
    if (s.length > 255 || s.includes("://") || /[\s\x00-\x1f\x7f/]/.test(s)) {
      return { error: "Use host or host:port without http:// or paths." };
    }
    if (s.startsWith("[")) {
      const close = s.indexOf("]");
      if (close < 2) return { error: "Bracketed IPv6 address is incomplete." };
      const rest = s.slice(close + 1);
      if (rest && (!rest.startsWith(":") || validatePort(rest.slice(1)).error)) {
        return { error: "Invalid port on IPv6 host." };
      }
      return { value: s };
    }
    const colon = s.lastIndexOf(":");
    if (colon !== -1 && s.indexOf(":") !== colon) return { error: "Wrap IPv6 hosts in brackets, like [::1]:8080." };
    const host = colon === -1 ? s : s.slice(0, colon);
    if (colon !== -1 && validatePort(s.slice(colon + 1)).error) return { error: "Port must be 1 to 65535." };
    if (host === "localhost" || /^(\d{1,3}\.){3}\d{1,3}$/.test(host)) return { value: s };
    const base = host.startsWith("*.") ? host.slice(2) : host;
    const parts = base.split(".");
    if (base.includes("*") || parts.length < 2 || parts.some((p) => !p)) {
      return { error: "Enter a domain like api.example.com, *.example.com, or IPv4[:port]." };
    }
    return { value: s };
  }

  function buildPayload(draft) {
    return {
      mode: draft.mode,
      denyRepoEnv: !!draft.denyRepoEnv,
      sshOptIn: VALID_SSH_MODES.has(draft.sshOptIn) ? draft.sshOptIn : "",
      extraWrite: [...(draft.extraWrite || [])],
      allowedPorts: [...(draft.allowedPorts || [])],
      allowedHosts: [...(draft.allowedHosts || [])],
    };
  }

  // globalNote explains when global Sandbox is off or the host lacks srt.
  function globalNote(data) {
    if (!data) return "";
    if (!data.globalOn) {
      return "Global Sandbox is off in Settings. These per-repo rules are saved and take effect once global Sandbox is turned on.";
    }
    if (!data.hostReady) {
      return "Global Sandbox is on, but this host is not ready for srt yet. Open Settings > Sandbox to see the fix.";
    }
    return "";
  }

  // staleSessions returns live sessions in workspaceId whose running sandbox
  // no longer matches the saved policy.
  function staleSessions(sessions, workspaceId) {
    if (!workspaceId) return [];
    return (sessions || []).filter((s) => s.workspaceId === workspaceId && s.state !== "done" && !!s.sandboxStale);
  }

  function staleBarText(count) {
    if (!count) return "";
    if (count === 1) return "Sandbox changed · 1 running session still uses the old sandbox.";
    return `Sandbox changed · ${count} running sessions still use the old sandbox.`;
  }

  function restartConfirm(count) {
    return `Restart ${count} session${count === 1 ? "" : "s"} now? Each stops what it is doing and starts again with the new sandbox settings.`;
  }

  // showOpenBadge reports whether the header should show "Open (unsandboxed)"
  // when global Sandbox is on and a non-agent repo session runs with mode off.
  function showOpenBadge(globalOn, sess, sessions, ws) {
    if (!globalOn) return false;
    if (sess) {
      return sess.kind !== "agent" && sess.state !== "done" && sess.sandboxMode === "off";
    }
    if (!ws || ws.agent) return false;
    return (sessions || []).some(
      (s) => s.workspaceId === ws.id && s.kind !== "agent" && s.state !== "done" && s.sandboxMode === "off",
    );
  }

  const WRITE_ERR_RE = /read-only file system|\bEROFS\b|\bEACCES\b/i;
  const NOISE_PATH_RE = /(?:^|\/)\.claude\.json(?:\.[^/]*)?$|(?:^|\/)\.claude(?:\/|$)|^\/(?:dev|proc|sys)(?:\/|$)/;

  function cleanAbsPath(raw) {
    let p = String(raw || "").trim();
    if (!p.startsWith("/")) return "";
    p = p.replace(/\/+$/, "") || "/";
    return p;
  }

  function isNoisePath(p) {
    const clean = cleanAbsPath(p);
    return !clean || clean === "/" || NOISE_PATH_RE.test(clean);
  }

  function insideRoots(p, roots) {
    const clean = cleanAbsPath(p);
    if (!clean) return false;
    for (const r of roots || []) {
      const cr = cleanAbsPath(r);
      if (cr && (clean === cr || clean.startsWith(cr + "/"))) return true;
    }
    return false;
  }

  function folderTargetOf(p) {
    const clean = cleanAbsPath(p);
    if (!clean || clean === "/") return "";
    const idx = clean.lastIndexOf("/");
    const parent = idx > 0 ? clean.slice(0, idx) : "/";
    if (parent === "/" || /^\/(?:home|Users)(?:\/[^/]+)?$/.test(parent)) return clean;
    return parent;
  }

  function writeReasonOf(text) {
    if (/read-only file system/i.test(text)) return "Read-only file system";
    if (/\bEROFS\b/.test(text)) return "EROFS (read-only file system)";
    if (/\bEACCES\b/.test(text)) return "EACCES (permission denied)";
    return "Write blocked by sandbox";
  }

  function findPathInLine(line) {
    for (const re of [/'(\/[^'\r\n]+)'/, /"(\/[^"\r\n]+)"/, /(?:^|[\s(:])(\/[^\s'":;,)\]}]+)/]) {
      const m = re.exec(line);
      if (m && m[1]) return cleanAbsPath(m[1]);
    }
    return "";
  }

  function extractWritePath(text, part) {
    for (const line of String(text || "").split("\n")) {
      if (!WRITE_ERR_RE.test(line)) continue;
      const found = findPathInLine(line);
      if (found) return found;
    }
    const input = part && part.state && part.state.input;
    const raw = input && (input.file_path || input.Path || input.TargetFile || input.AbsolutePath);
    return raw && String(raw).startsWith("/") ? cleanAbsPath(raw) : "";
  }

  // detectWriteBlocks scans recent tool-result outputs in turns (or a flat
  // parts array) for Read-only file system / EROFS / EACCES errors on paths
  // outside opts.roots, ignoring known noise like ~/.claude.json.
  function detectWriteBlocks(items, opts) {
    const roots = (opts && opts.roots) || [];
    const list = Array.isArray(items) ? items : [];
    const out = [];
    const slice = list.length > 40 ? list.slice(-40) : list;
    for (const entry of slice) {
      const parts = entry && Array.isArray(entry.parts) ? entry.parts : [entry];
      const at = (entry && entry.info && entry.info.time && entry.info.time.created)
        ? new Date(entry.info.time.created).toISOString() : "";
      for (const part of parts) {
        if (!part || part.type !== "tool" || !part.state) continue;
        const text = [part.state.error, part.state.output].filter(Boolean).join("\n");
        if (!text || !WRITE_ERR_RE.test(text)) continue;
        const fullPath = extractWritePath(text, part);
        if (!fullPath || isNoisePath(fullPath) || insideRoots(fullPath, roots)) continue;
        const target = folderTargetOf(fullPath);
        if (!target || isNoisePath(target)) continue;
        out.push({ kind: "write", blockType: "write", target, path: fullPath, reason: writeReasonOf(text), at });
      }
    }
    return out;
  }

  function parseNetworkTarget(raw) {
    let s = String(raw || "").trim();
    const httpMatch = /^[A-Z]+\s+https?:\/\/([^/\s]+)/i.exec(s);
    if (httpMatch) s = httpMatch[1];
    s = s.toLowerCase();
    if (s.startsWith("[")) {
      const close = s.indexOf("]");
      if (close > 1) {
        const host = s.slice(1, close);
        const rest = s.slice(close + 1);
        const port = rest.startsWith(":") ? Number(rest.slice(1)) : 0;
        return { host, port: Number.isInteger(port) && port >= 1 && port <= 65535 ? port : 0, target: s };
      }
    }
    const colon = s.lastIndexOf(":");
    if (colon > 0 && s.indexOf(":") === colon) {
      const port = Number(s.slice(colon + 1));
      if (Number.isInteger(port) && port >= 1 && port <= 65535) {
        return { host: s.slice(0, colon), port, target: s };
      }
    }
    return { host: s, port: 0, target: s };
  }

  function isLoopbackHost(host) {
    return host === "localhost" || host === "::1" || /^127\.\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(host);
  }

  function classifyViolation(v) {
    if (!v || !v.target) return null;
    if (v.kind === "write") {
      const target = cleanAbsPath(v.target) || String(v.target).trim();
      return {
        at: v.at || "",
        kind: "write",
        blockType: "write",
        target,
        path: v.path || target,
        reason: v.reason || "Read-only file system",
        sessionId: v.sessionId || "",
      };
    }
    const parsed = parseNetworkTarget(v.target);
    if (!parsed.target) return null;
    if (isLoopbackHost(parsed.host) && parsed.port > 0) {
      const hostLabel = parsed.host === "::1" ? "[::1]" : parsed.host;
      return {
        at: v.at || "",
        kind: "network",
        blockType: "port",
        target: `${hostLabel}:${parsed.port}`,
        port: parsed.port,
        reason: v.reason || "loopback port blocked",
        sessionId: v.sessionId || "",
      };
    }
    return {
      at: v.at || "",
      kind: "network",
      blockType: "host",
      target: parsed.target,
      host: parsed.target,
      domain: parsed.host,
      port: parsed.port,
      reason: v.reason || "blocked by proxy",
      sessionId: v.sessionId || "",
    };
  }

  function violationKey(item) {
    if (!item) return "";
    return `${item.blockType || item.kind}:${item.target}`;
  }

  // mergeViolations combines network violations and detected write blocks,
  // dedupes by (blockType, target), filters ignored keys, and orders newest first.
  function mergeViolations(netViolations, writeBlocks, ignored) {
    const skip = ignored instanceof Set ? ignored : new Set(ignored || []);
    const byKey = new Map();
    for (const raw of [...(netViolations || []), ...(writeBlocks || [])]) {
      const item = classifyViolation(raw);
      if (!item) continue;
      const key = violationKey(item);
      if (skip.has(key)) continue;
      byKey.delete(key);
      byKey.set(key, item);
    }
    return [...byKey.values()].reverse();
  }

  // allowPayload builds the POST /v1/sessions/{id}/sandbox-allow body for a
  // classified violation item.
  function allowPayload(item, opts) {
    if (!item) return null;
    const persist = !!(opts && opts.persist);
    if (item.blockType === "write") return { folder: item.target };
    if (item.blockType === "port") return { port: item.port, persist: true };
    const isIP = /^(\d{1,3}\.){3}\d{1,3}$/.test(item.domain || "") || (item.target || "").startsWith("[");
    const body = item.port > 0 || isIP ? { host: item.target } : { domain: item.domain || item.target };
    if (persist) body.persist = true;
    return body;
  }

  function shouldPollViolations(sess) {
    return !!(sess && sess.state !== "done" && WALLED_SESSION_MODES.has(sess.sandboxMode));
  }

  // canPersistForSession: only a repo's own session in a repo that is not
  // Strict may save an exception to the repo. A builder or helper never
  // does, so its card offers Allow once and Ignore only.
  function canPersistForSession(sess) {
    if (!sess || sess.kind === "agent" || sess.role || !sess.workspaceId) return false;
    return sess.sandboxMode !== "strict" && sess.sandboxMode !== "builder";
  }

  const api = {
    MODES,
    SSH_MODES,
    sshBadgeText,
    menuLabel,
    draftFrom,
    validateFolder,
    validatePort,
    validateHost,
    buildPayload,
    globalNote,
    staleSessions,
    staleBarText,
    restartConfirm,
    showOpenBadge,
    detectWriteBlocks,
    classifyViolation,
    violationKey,
    mergeViolations,
    allowPayload,
    shouldPollViolations,
    canPersistForSession,
  };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (root) root.ccmuxThreadSandbox = api;
})(typeof window !== "undefined" ? window : null);
