// The browser of a walled builder or helper: the MCP server ccmux-browser,
// which runs inside the session's own sandbox (srtwrap/browser.mjs). The
// daemon names it with --browser, one JSON object of absolute paths:
//
//   script   the launcher       install  the package's folder
//   shell    the browser        dir      the session's own folder for it
//
// SDK-free: the ACP runner uses it too.
import * as nodeFS from "node:fs";
import { isAbsolute, join } from "node:path";

export const BROWSER_SERVER = "ccmux-browser";

const FIELDS = ["script", "install", "shell", "dir"];

// parseBrowser reads the flag's value. One the daemon and the runner
// disagree on fails the start, as an unknown flag does.
export function parseBrowser(text) {
  const raw = JSON.parse(text);
  const out = {};
  for (const f of FIELDS) {
    if (typeof raw?.[f] !== "string" || !isAbsolute(raw[f])) throw new Error(`--browser: ${f} must be an absolute path`);
    out[f] = raw[f];
  }
  return out;
}

const launch = (b) => ({ command: process.execPath, args: [b.script, "--install", b.install, "--shell", b.shell, "--dir", b.dir] });

// addBrowser puts the server beside a Claude session's others (mcp.mjs's
// result), its tools allowed without a card: nobody is there to answer one.
export function addBrowser(mcp, b) {
  if (!b) return mcp;
  mcp.servers[BROWSER_SERVER] = { type: "stdio", ...launch(b) };
  mcp.allow.push("mcp__" + BROWSER_SERVER);
  return mcp;
}

// acpBrowser is the same as ACP's session/new takes it.
export function acpBrowser(b) {
  return b ? [{ name: BROWSER_SERVER, ...launch(b), env: [] }] : [];
}

const proxyFile = (b) => join(b.dir, "proxy");

// saveProxy keeps the sandbox's proxy address, login and all, where the
// launcher finds it, for a harness that starts its MCP servers without the
// environment (Codex). The file is the user's alone, in a folder no other
// walled session sees.
export function saveProxy(b, env, fs = nodeFS) {
  const url = env.HTTPS_PROXY || env.HTTP_PROXY || "";
  if (!b || !url) return;
  fs.mkdirSync(b.dir, { recursive: true, mode: 0o700 });
  fs.rmSync(proxyFile(b), { force: true }); // an old file would keep its own mode
  fs.writeFileSync(proxyFile(b), url, { mode: 0o600, flag: "wx" });
}

export function dropProxy(b, fs = nodeFS) {
  if (b) fs.rmSync(proxyFile(b), { force: true });
}
