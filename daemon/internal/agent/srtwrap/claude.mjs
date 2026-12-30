import { readFileSync } from "node:fs";

// The stand-in login ccmux gives a Claude session whose model calls go through
// its LLM proxy (llmproxy.ProxyOAuthPlaceholder; a Go test keeps them equal).
export const CLAUDE_STAND_IN = "sk-ant-oat01-ccmux-proxy";

const HOST = "api.anthropic.com";

// What Claude Code asks Anthropic for past the LLM proxy when it uses
// Artifacts. Nothing else gets the person's login: not a model call, not their
// profile, not whatever a program in the sandbox thinks of.
const EXACT = new Set(["/api/claude_code/policy_limits", "/api/claude_code/settings"]);
const UNDER = "/api/frame/";

// readClaudeLogin is the person's access token as the host's file holds it now,
// {token}, or {why} it cannot be used. Read again for every request: an open
// session renews it every few hours, and this process lives for days. why never
// quotes the file, so not a JSON error's own words either.
export function readClaudeLogin(file, { readFile = readFileSync, now = Date.now } = {}) {
  let text;
  try {
    text = readFile(file, "utf8");
  } catch (err) {
    return { why: `the host's Claude login could not be read (${err.code || "no reason given"})` };
  }
  let login;
  try {
    login = JSON.parse(text)?.claudeAiOauth;
  } catch {
    return { why: "the host's Claude login file is not valid JSON" };
  }
  const token = login?.accessToken;
  if (typeof token !== "string" || !/^[\x21-\x7e]+$/.test(token)) {
    return { why: "the host's Claude login file holds no usable login" };
  }
  if (!(login.expiresAt > now())) return { why: "the host's Claude login has expired" };
  return { token };
}

function wantsLogin(request, info) {
  if (info?.scheme !== "https" || info.target?.host?.toLowerCase() !== HOST || Number(info.target.port) !== 443) {
    return false;
  }
  if (request.headers.get("authorization") !== `Bearer ${CLAUDE_STAND_IN}`) return false;
  const { pathname } = new URL(request.url);
  return EXACT.has(pathname) || pathname.startsWith(UNDER);
}

// createClaudeLoginFilter is an srt network.filterRequest callback. It runs in
// the wrapper, outside the sandbox: the session only ever holds the stand-in.
// A login that cannot be used is said once, and again when the reason changes.
export function createClaudeLoginFilter({ readLogin, log = console.error }) {
  let said = "";
  return async (request, info) => {
    if (!wantsLogin(request, info)) return { action: "allow" };
    const { token, why = "" } = readLogin();
    if (why && why !== said) log(`srtwrap: ${why}, so Artifacts are refused in this session`);
    said = why;
    if (!token) return { action: "allow" };
    return { action: "allow", setHeaders: [["authorization", `Bearer ${token}`]] };
  };
}

// chainFilters asks each filter in turn; the first that refuses or edits the
// request decides. undefined when there is none.
export function chainFilters(filters) {
  const active = filters.filter(Boolean);
  if (active.length === 0) return undefined;
  return async (request, info) => {
    for (const filter of active) {
      const verdict = await filter(request, info);
      if (verdict.action !== "allow" || verdict.setHeaders) return verdict;
    }
    return { action: "allow" };
  };
}
