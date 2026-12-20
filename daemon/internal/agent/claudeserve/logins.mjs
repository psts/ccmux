// Saved site logins a session holds (the daemon's api/logins_pane.go): for
// each one the runner adds an MCP server "login-<name>", whose address is
// the daemon's own door for that login on this pane. The session shows the
// door its pane token; the daemon adds the browser's key. So nothing here
// holds a password or that key, and the address is built from the runner's
// own pane, never one a caller names.
//
// SDK-free: the Antigravity runner uses it too.

const NAME = /^[a-z0-9][a-z0-9-]{0,23}$/;
const ID = /^[a-z0-9-]{1,40}$/;

// PREFIX is how a login's server is called, before its name.
export const PREFIX = "login-";

// cleanLogins is the logins of a list the daemon sent that are well formed,
// one per name, and what was wrong with the others.
export function cleanLogins(list) {
  const logins = [];
  const bad = [];
  const seen = new Set();
  for (const l of Array.isArray(list) ? list : []) {
    const name = l && typeof l.name === "string" ? l.name : "";
    const id = l && typeof l.id === "string" ? l.id : "";
    if (!NAME.test(name) || !ID.test(id)) bad.push(`not a login: ${JSON.stringify(l)}`.slice(0, 200));
    else if (seen.has(name)) bad.push(`two logins called ${name}`);
    else {
      seen.add(name);
      logins.push({ name, id });
    }
  }
  return { logins, bad };
}

// doorURL is the daemon's door for a login on this pane.
export function doorURL(daemon, pane, id) {
  return `${String(daemon).replace(/\/+$/, "")}/v1/panes/${encodeURIComponent(pane)}/logins/${encodeURIComponent(id)}/mcp`;
}

// sdkServers is the logins as the Agent SDK takes MCP servers
// (Query.setMcpServers): an object by server name.
export function sdkServers(logins, { daemon, pane, token }) {
  const out = {};
  for (const l of logins) {
    out[PREFIX + l.name] = { type: "http", url: doorURL(daemon, pane, l.id), headers: { Authorization: `Bearer ${token}` } };
  }
  return out;
}

// acpServers is the same as ACP's session/new takes them: a list, with
// headers as name and value pairs.
export function acpServers(logins, { daemon, pane, token }) {
  return logins.map((l) => ({
    name: PREFIX + l.name, type: "http", url: doorURL(daemon, pane, l.id),
    headers: [{ name: "Authorization", value: `Bearer ${token}` }],
  }));
}

// isLoginTool says whether a tool is one of a held login's browser tools:
// mcp__login-<name>__<tool>, for a name in logins. A tool of a server that
// merely starts the same way (login-tree-2 beside login-tree) is not.
export function isLoginTool(tool, logins) {
  const m = /^mcp__login-([a-z0-9-]+)__./.exec(String(tool || ""));
  return !!m && logins.some((l) => l.name === m[1]);
}

// fetchLogins asks the daemon which logins this pane's session holds
// (action "mine"), for a runner that starts. null when it could not be
// asked, whatever the reason: the caller then knows nothing, which is not
// "none". A daemon whose logins are off answers with an empty list.
export async function fetchLogins({ daemon, pane, token, fetch, log = () => {}, timeoutMs = 5000 }) {
  if (!daemon || !pane || !token) return [];
  try {
    const r = await fetch(`${String(daemon).replace(/\/+$/, "")}/v1/panes/${encodeURIComponent(pane)}/logins`, {
      method: "POST", headers: { "content-type": "application/json", authorization: `Bearer ${token}` },
      body: JSON.stringify({ action: "mine" }), signal: AbortSignal.timeout(timeoutMs),
    });
    const data = (await r.json().catch(() => null)) || {};
    if (!r.ok) {
      log(`! logins: the daemon did not say which logins this session holds: HTTP ${r.status}${data.error ? ": " + data.error : ""}`);
      return null;
    }
    const { logins, bad } = cleanLogins(data.logins);
    for (const b of bad) log(`! logins: ${b}`);
    return logins;
  } catch (err) {
    log(`! logins: the daemon did not say which logins this session holds: ${err && err.message ? err.message : String(err)}`);
    return null;
  }
}
