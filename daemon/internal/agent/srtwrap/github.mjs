import { execFileSync } from "node:child_process";

// Public GitHub hosts eligible for masked GITHUB_TOKEN injection.
export const GITHUB_INJECT_HOSTS = Object.freeze([
  "github.com",
  "api.github.com",
  "gist.github.com",
  "uploads.github.com",
]);

// GitHub HTTPS Git transport hosts that use HTTP Basic auth (base64 user:pass),
// where srt's verbatim sentinel header substitution cannot match inside base64.
export const GITHUB_BASIC_AUTH_HOSTS = new Set(["github.com", "gist.github.com"]);

// Read a host-side GitHub token in memory before entering the sandbox.
// Never prints, logs, or persists the token.
export function resolveHostGitHubToken({ env = process.env, execFile = execFileSync } = {}) {
  const fromEnv = (env?.GITHUB_TOKEN || env?.GH_TOKEN || "").trim();
  if (fromEnv) return fromEnv;
  try {
    const out = execFile("gh", ["auth", "token"], {
      encoding: "utf8",
      timeout: 5000,
      stdio: ["ignore", "pipe", "ignore"],
    });
    const tok = typeof out === "string" ? out.trim() : "";
    return tok || null;
  } catch {
    return null;
  }
}

// Create an srt network.filterRequest callback that substitutes a masked
// GITHUB_TOKEN sentinel inside HTTP Basic Authorization headers on verified
// HTTPS connections to github.com / gist.github.com. All other requests pass
// through untouched, and non-GitHub hosts never receive the real token.
export function createGitHubBasicAuthFilter({ lookupReal, expectedReal }) {
  return async (request, info) => {
    const host = typeof info?.target?.host === "string" ? info.target.host.toLowerCase() : "";
    if (info?.scheme !== "https" || !GITHUB_BASIC_AUTH_HOSTS.has(host)) {
      return { action: "allow" };
    }
    const auth = request.headers.get("authorization");
    if (!auth || !/^basic\s+/i.test(auth)) {
      return { action: "allow" };
    }
    const b64 = auth.replace(/^basic\s+/i, "").trim();
    if (!b64) return { action: "allow" };
    const decoded = Buffer.from(b64, "base64").toString("utf8");
    const colon = decoded.indexOf(":");
    if (colon === -1) return { action: "allow" };
    const user = decoded.slice(0, colon);
    const pass = decoded.slice(colon + 1);
    if (!pass || /[\r\n\0]/.test(user)) return { action: "allow" };
    const real = lookupReal(pass);
    if (real !== undefined && real === expectedReal) {
      const rewritten = "Basic " + Buffer.from(`${user}:${real}`).toString("base64");
      return { action: "allow", setHeaders: [["authorization", rewritten]] };
    }
    return { action: "allow" };
  };
}

// Return a copy of env with raw GitHub token variables stripped so bwrap's own
// parent environment never carries the real host token (bwrap --setenv sets the
// masked sentinel inside the sandbox child).
export function sanitizeChildEnv(env, opts = {}) {
  const out = { ...env };
  delete out.GITHUB_TOKEN;
  delete out.GH_TOKEN;
  if (!opts.allowSSHAgent) {
    delete out.SSH_AUTH_SOCK;
  }
  return out;
}
