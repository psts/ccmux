// The browser of a walled builder: @playwright/mcp on stdio, started by the
// session's harness as its MCP server ccmux-browser, inside the session's
// sandbox (docs/sandbox.md, "A browser inside the sandbox").
//
//   node browser.mjs --install <package folder> --shell <browser> --dir <session's own folder>
import { mkdirSync, readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { join } from "node:path";
import { browserEnv, folders, parseBrowserArgs, proxyFrom, serverArgs } from "./browserconfig.mjs";

function savedProxy(dir) {
  try {
    return readFileSync(join(dir, "proxy"), "utf8");
  } catch (err) {
    if (err.code === "ENOENT") return "";
    throw err;
  }
}

async function main() {
  const o = parseBrowserArgs(process.argv.slice(2));
  const proxy = proxyFrom(process.env, savedProxy(o.dir));
  if (!proxy) console.error("ccmux-browser: no proxy in the environment, so only this sandbox's own servers answer");
  for (const d of Object.values(folders(o.dir))) mkdirSync(d, { recursive: true, mode: 0o700 });
  const env = browserEnv(process.env, o.dir);
  for (const k of Object.keys(process.env)) if (!(k in env)) delete process.env[k];
  Object.assign(process.env, env);
  // After the environment: the package reads it as it loads.
  const load = createRequire(join(o.install, "package.json"));
  const { tools } = load("playwright-core/lib/coreBundle");
  const { program } = load("playwright-core/lib/utilsBundle");
  const { version } = load("@playwright/mcp/package.json");
  tools.decorateMCPCommand(program.name("ccmux-browser").version(version), version);
  await program.parseAsync(["node", "ccmux-browser", ...serverArgs(o, proxy)]);
}

main().catch((err) => {
  console.error(`ccmux-browser: ${err.message}`);
  process.exit(1);
});
