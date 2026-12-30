import { test } from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { BYPASS, browserEnv, parseBrowserArgs, proxyFrom, proxyURL, serverArgs } from "./browserconfig.mjs";

const after = (args, flag) => (args.includes(flag) ? args[args.indexOf(flag) + 1] : undefined);

// asPlaywright takes a proxy address apart as the package does
// (proxySettingsFromString).
const asPlaywright = (s) => {
  const u = new URL(s);
  return { server: `${u.protocol}//${u.host}`, username: decodeURIComponent(u.username), password: decodeURIComponent(u.password) };
};

test("the proxy's login survives special characters, encoded or not", () => {
  const want = { server: "http://localhost:3128", username: "srt user", password: "p@s:s/%?#é" };
  const encoded = `http://${encodeURIComponent(want.username)}:${encodeURIComponent(want.password)}@localhost:3128`;
  assert.deepEqual(asPlaywright(proxyURL(encoded)), want);
  assert.deepEqual(asPlaywright(proxyURL("http://u:50%zz@localhost:3128")), { server: "http://localhost:3128", username: "u", password: "50%zz" });
});

test("a proxy with no login, and none at all", () => {
  assert.equal(proxyURL("http://localhost:3128/"), "http://localhost:3128");
  assert.equal(proxyURL(""), "");
  const args = serverArgs({ shell: "/s", dir: "/d" }, proxyFrom({}));
  assert.equal(after(args, "--proxy-server"), undefined);
  assert.equal(after(args, "--proxy-bypass"), undefined);
});

test("an address that cannot be read is refused without being repeated", () => {
  for (const bad of ["http://u:hunter2@", "socks5h://u:hunter2@localhost:1080", "u hunter2"]) {
    assert.throws(() => proxyURL(bad), (err) => !err.message.includes("hunter2"));
  }
});

test("the proxy comes from the environment first, then from the session's folder", () => {
  assert.equal(proxyFrom({ HTTPS_PROXY: "http://a:1", HTTP_PROXY: "http://b:2" }, "http://c:3"), "http://a:1");
  assert.equal(proxyFrom({ http_proxy: "http://b:2" }), "http://b:2");
  assert.equal(proxyFrom({}, "http://c:3\n"), "http://c:3");
});

test("the server runs the installed browser, headless, through the proxy but for loopback", () => {
  const args = serverArgs({ shell: "/b/shell", dir: "/own/browser" }, "http://u:p@localhost:3128");
  assert.equal(after(args, "--executable-path"), "/b/shell");
  assert.equal(after(args, "--output-dir"), "/own/browser/output");
  assert.equal(after(args, "--proxy-bypass"), BYPASS);
  for (const flag of ["--headless", "--isolated", "--no-sandbox"]) assert.ok(args.includes(flag), flag);
  assert.ok(!args.includes("--allow-unrestricted-file-access"));
});

test("its environment is the session's own folders and none of Playwright's settings", () => {
  const env = browserEnv({ PATH: "/bin", HOME: "/home/u", PLAYWRIGHT_MCP_EXTENSION: "1" }, "/own/browser");
  assert.equal(env.PATH, "/bin");
  assert.equal(env.HOME, "/own/browser/home");
  assert.equal(env.TMPDIR, "/own/browser/tmp");
  assert.ok(!("PLAYWRIGHT_MCP_EXTENSION" in env));
});

test("its flags are three absolute paths and nothing else", () => {
  assert.deepEqual(parseBrowserArgs(["--install", "/i", "--shell", "/s", "--dir", "/d"]), { install: "/i", shell: "/s", dir: "/d" });
  assert.throws(() => parseBrowserArgs(["--install", "/i", "--shell", "/s"]), /--dir is missing/);
  assert.throws(() => parseBrowserArgs(["--proxy", "http://u:p@h"]), /unknown flag/);
  assert.throws(() => parseBrowserArgs(["--dir", "rel"]), /absolute/);
});

// The launcher itself, on a stand-in package that says what it was given.
test("the launcher hands the package its options and shows the password nowhere", () => {
  const root = mkdtempSync(join(tmpdir(), "ccmux-browser-"));
  try {
    const write = (path, text) => {
      mkdirSync(join(root, path, ".."), { recursive: true });
      writeFileSync(join(root, path), text);
    };
    write("package.json", "{}");
    write("node_modules/@playwright/mcp/package.json", '{"version":"9.9.9"}');
    write("node_modules/playwright-core/lib/coreBundle.js", "exports.tools = { decorateMCPCommand: () => {} };");
    write("node_modules/playwright-core/lib/utilsBundle.js", `const program = { name: () => program, version: () => program, parseAsync: async (argv) => {
      const at = argv.indexOf("--proxy-server");
      console.log(JSON.stringify({ gotLogin: argv[at + 1] === "http://u:hunter2@localhost:3128", onCommandLine: process.argv.join(" ").includes("hunter2"), home: process.env.HOME }));
    } }; exports.program = program;`);
    const own = join(root, "own");
    const run = spawnSync(process.execPath, [fileURLToPath(new URL("./browser.mjs", import.meta.url)), "--install", root, "--shell", "/s", "--dir", own], {
      env: { PATH: process.env.PATH, HTTPS_PROXY: "http://u:hunter2@localhost:3128" }, encoding: "utf8",
    });
    assert.equal(run.status, 0, run.stderr);
    assert.deepEqual(JSON.parse(run.stdout), { gotLogin: true, onCommandLine: false, home: join(own, "home") });
    assert.ok(!(run.stdout + run.stderr).includes("hunter2"));
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
