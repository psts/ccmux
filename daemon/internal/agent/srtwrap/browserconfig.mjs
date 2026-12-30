// What the browser of a walled builder starts with (browser.mjs): its flags
// read, its environment, and the proxy it goes out through. Pure, so the
// tests need no npm package.
import { isAbsolute, join } from "node:path";

// BYPASS is what the browser asks for directly, not through srt's proxy:
// loopback, which in here is the sandbox's own. A server of this session,
// and the host ports srtwrap bridges, are there and nothing else is.
export const BYPASS = "localhost,127.0.0.1,[::1],*.localhost";

// OUTPUT_MAX bounds the snapshots and screenshots kept for a session.
const OUTPUT_MAX = 200 * 1024 * 1024;

const FLAGS = { "--install": "install", "--shell": "shell", "--dir": "dir" };

// parseBrowserArgs reads the launcher's own flags: where the package is
// installed, the browser it runs, and the session's folder for it. The
// proxy is not one of them: a command line can be read by every process.
export function parseBrowserArgs(argv) {
  const out = {};
  for (let i = 0; i < argv.length; i += 2) {
    const name = FLAGS[argv[i]];
    if (!name) throw new Error("unknown flag " + argv[i]);
    if (!argv[i + 1] || !isAbsolute(argv[i + 1])) throw new Error(argv[i] + " needs an absolute path");
    out[name] = argv[i + 1];
  }
  for (const [flag, name] of Object.entries(FLAGS)) {
    if (!out[name]) throw new Error(flag + " is missing");
  }
  return out;
}

function decoded(s) {
  try {
    return decodeURIComponent(s);
  } catch {
    return s;
  }
}

// proxyURL is a proxy's address with its login encoded the one way
// Playwright decodes it. An address Playwright cannot take apart would go
// to Chrome whole, as a flag, password and all; so one that is no address
// throws, in words that do not repeat it.
export function proxyURL(raw) {
  if (!raw) return "";
  let u;
  try {
    u = new URL(raw);
  } catch {
    throw new Error("the sandbox's proxy address could not be read");
  }
  if (!u.host || !/^https?:$/.test(u.protocol)) throw new Error("the sandbox's proxy is not an http one");
  if (!u.username && !u.password) return `${u.protocol}//${u.host}`;
  const login = [u.username, u.password].map((s) => encodeURIComponent(decoded(s))).join(":");
  return `${u.protocol}//${login}@${u.host}`;
}

// proxyFrom is the proxy srt names in the environment. A harness that
// starts its MCP servers with a bare environment (Codex) leaves it out: its
// runner then keeps it in the session's own folder, given here as saved.
export function proxyFrom(env, saved = "") {
  const raw = [env.HTTPS_PROXY, env.https_proxy, env.HTTP_PROXY, env.http_proxy, saved.trim()].find(Boolean);
  return proxyURL(raw);
}

// folders are the session's own: HOME, the browser's profile, and what the
// tools save.
export function folders(dir) {
  return { home: join(dir, "home"), tmp: join(dir, "tmp"), output: join(dir, "output") };
}

// browserEnv is the environment the server and its browser run in. A
// setting of Playwright's own is dropped: one in a repo's .env would change
// what this server is.
export function browserEnv(env, dir) {
  const { home, tmp } = folders(dir);
  const out = Object.fromEntries(Object.entries(env).filter(([k]) => !k.startsWith("PLAYWRIGHT_")));
  return { ...out, HOME: home, TMPDIR: tmp, XDG_CONFIG_HOME: join(home, ".config"), XDG_CACHE_HOME: join(home, ".cache") };
}

// serverArgs are the MCP server's options. They stay in this process: the
// launcher hands them to the package's own option reader, never to a new
// program, so the proxy's password is on no command line.
//
// Chrome's own sandbox cannot start inside bubblewrap ("No usable
// sandbox"); the walls around it are srt's.
export function serverArgs({ shell, dir }, proxy) {
  const args = [
    "--browser", "chromium", "--headless", "--isolated", "--no-sandbox", "--executable-path", shell,
    "--output-dir", folders(dir).output, "--output-max-size", String(OUTPUT_MAX), "--file-paths", "absolute",
  ];
  if (proxy) args.push("--proxy-server", proxy, "--proxy-bypass", BYPASS);
  return args;
}
