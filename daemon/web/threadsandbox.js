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
      summary: "Repo, .ccmux/docs, and window shared folder are writable (.git/hooks and .git/config stay read-only). Host secrets stay hidden; chrome-pool and listed ports or hosts are bridged.",
    },
    {
      id: "strict",
      label: "Strict",
      summary: "Repo stays read-only (worktrees only for builders and helpers). Only ccmuxd and LLM proxy ports are bridged; repo extra folders, ports, and hosts are ignored.",
    },
    {
      id: "off",
      label: "Off",
      summary: "No srt sandbox for this repo's interactive sessions and co-workers (systemd caps still apply). Task builders and thread helpers still stay Strict when global Sandbox is on.",
    },
  ];

  const VALID_MODES = new Set(MODES.map((m) => m.id));

  // menuLabel formats the repo right-click menu entry. Never guesses a mode
  // when the daemon answer is missing or failed.
  function menuLabel(data) {
    if (data === undefined) return "Sandbox: …";
    const mode = data && data.policy && typeof data.policy.mode === "string" ? data.policy.mode : "";
    if (!VALID_MODES.has(mode)) return "Sandbox: unknown";
    return `Sandbox: ${mode}`;
  }

  // draftFrom builds an editable dialog state from a GET /v1/workspaces/{id}/sandbox response.
  function draftFrom(data) {
    const p = (data && data.policy) || {};
    return {
      mode: VALID_MODES.has(p.mode) ? p.mode : "standard",
      denyRepoEnv: !!p.denyRepoEnv,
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

  const api = {
    MODES,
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
  };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (root) root.ccmuxThreadSandbox = api;
})(typeof window !== "undefined" ? window : null);
