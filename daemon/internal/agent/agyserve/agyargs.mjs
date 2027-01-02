// Command-line flag parser for agyserve: mirrors claudeserve/args.mjs so
// runner.Config.BuildSpec and offline reads speak one consistent flag shape.
// Pure: no I/O.
import { parseBrowser } from "../claudeserve/browsertools.mjs";

const list = (s) => s.split(",").filter(Boolean);
const VALID_RUNTIMES = new Set(["antigravity", "opencode", "codex"]);

const flags = {
  "--port": (o, v) => { o.port = Number(v); },
  "--agent": (o, v) => { o.agent = v; },
  "--system-prompt-file": (o, v) => { o.systemPromptFile = v; },
  "--mcp-file": (o, v) => { o.mcpFiles.push(v); },
  "--add-dir": (o, v) => { o.addDirs.push(v); },
  "--model": (o, v) => { o.model = v; },
  "--write-root": (o, v) => { o.writeRoots.push(v); },
  "--write-inside": (o, v) => { o.writeInside = v; },
  "--peers-command": (o, v) => { o.peersCommand = v; },
  "--session": (o, v) => { o.session = v; },
  "--dir": (o, v) => { o.dir = v; },
  "--socket": (o, v) => { o.socket = v; },
  "--state": (o, v) => { o.state = v; },
  "--session-auto": (o, v) => { o.sessionAuto = v; },
  "--runtime": (o, v) => {
    if (!VALID_RUNTIMES.has(v)) throw new Error("unknown runtime " + v);
    o.runtime = v;
  },
  "--agy": (o, v) => { o.agy = v; },
  "--opencode": (o, v) => { o.opencode = v; },
  "--codex-acp": (o, v) => { o.codexAcp = v; },
  "--codex-models-cache": (o, v) => { o.codexModelsCache = v; },
  "--detached": (o, v) => { o.detached = v === "1"; },
  "--media": (o, v) => { o.media = v; },
  "--read-only": (o, v) => { o.readOnly = v === "1"; },
  "--keep-out": (o, v) => { o.keepOut = v; },
  "--keep-out-files": (o, v) => { o.keepOutFiles = v; },
  "--effort": (o, v) => { o.effort = v; },
  "--permission-mode": (o, v) => { o.permissionMode = v; },
  "--loadout": (o, v) => { o.loadout = v; },
  "--rules": (o, v) => { o.rules = v; },
  "--browser": (o, v) => { o.browser = parseBrowser(v); },
  "--sandbox": (o, v) => { o.sandbox = v === "1"; },
  "--auto-approve": (o, v) => { o.autoApprove = v === "1"; },
  "--allowed-tools": (o, v) => { o.allowed = list(v); },
  "--disallowed-tools": (o, v) => { o.disallowed = list(v); },
};

export function parseAgyArgs(argv) {
  const o = { runtime: "antigravity", opencode: "opencode", codexAcp: "codex-acp", codexModelsCache: "", addDirs: [], allowed: [], disallowed: [], writeRoots: [], mcpFiles: [] };
  for (let i = 0; i < argv.length; i += 2) {
    const set = flags[argv[i]];
    if (!set) throw new Error("unknown flag " + argv[i]);
    if (i + 1 >= argv.length) throw new Error(argv[i] + " needs a value");
    set(o, argv[i + 1]);
  }
  return o;
}
