import { test } from "node:test";
import assert from "node:assert/strict";
import { existsSync, mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { acpBrowser, addBrowser, dropProxy, parseBrowser, saveProxy } from "./browsertools.mjs";
import { mcpFromFiles } from "./mcp.mjs";
import { parseArgs } from "./args.mjs";
import { parseAgyArgs } from "../agyserve/agyargs.mjs";

const paths = { script: "/a/browser.mjs", install: "/a/pkg", shell: "/a/shell", dir: "/own/browser" };
const flags = ["/a/browser.mjs", "--install", "/a/pkg", "--shell", "/a/shell", "--dir", "/own/browser"];

test("both runners read the same flag, and refuse one that is not whole", () => {
  const argv = ["--browser", JSON.stringify(paths)];
  assert.deepEqual(parseArgs(argv).browser, paths);
  assert.deepEqual(parseAgyArgs(argv).browser, paths);
  assert.throws(() => parseBrowser(JSON.stringify({ ...paths, shell: "rel" })), /shell must be an absolute path/);
  assert.throws(() => parseBrowser("null"), /absolute path/);
});

test("Claude gets the server and its tools without a card, beside the bus", () => {
  const mcp = addBrowser(mcpFromFiles([], {}, "/bin/peers", true), parseBrowser(JSON.stringify(paths)));
  assert.deepEqual(Object.keys(mcp.servers), ["claude-peers", "ccmux-browser"]);
  assert.deepEqual(mcp.servers["ccmux-browser"], { type: "stdio", command: process.execPath, args: flags });
  assert.ok(mcp.allow.includes("mcp__ccmux-browser"));
});

test("an ACP harness gets it as a list entry, and a session without one gets nothing", () => {
  assert.deepEqual(acpBrowser(paths), [{ name: "ccmux-browser", command: process.execPath, args: flags, env: [] }]);
  assert.deepEqual(acpBrowser(undefined), []);
  const plain = mcpFromFiles([], {}, "/bin/peers", true);
  assert.deepEqual(addBrowser(structuredClone(plain), undefined), plain);
});

test("the saved proxy is the user's alone and goes with the session", () => {
  const root = mkdtempSync(join(tmpdir(), "browsertools-"));
  try {
    const b = { ...paths, dir: join(root, "browser") };
    saveProxy(b, {});
    assert.ok(!existsSync(b.dir), "no proxy, no file");
    for (const url of ["http://u:one@localhost:3128", "http://u:two@localhost:3128"]) saveProxy(b, { HTTPS_PROXY: url });
    assert.equal(readFileSync(join(b.dir, "proxy"), "utf8"), "http://u:two@localhost:3128");
    assert.equal(statSync(join(b.dir, "proxy")).mode & 0o777, 0o600);
    dropProxy(b);
    assert.ok(!existsSync(join(b.dir, "proxy")));
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
});
