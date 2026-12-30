// Antigravity ACP fence enforcement: maps Antigravity tool calls onto ccmux's
// shared read-only / keep-out / write-root rules, runs a local loopback HTTP
// endpoint inside agyserve, and materializes a fail-closed PreToolUse hook in
// the session's --add-dir (.agents/hooks.json). Because Antigravity runs
// PreToolUse hooks before user permission rules (including toolPermission:
// always-proceed and accept-edits mode) and inside subagents, every write,
// edit, mutating command, and rogue worktree is blocked before touching disk.
import { randomBytes } from "node:crypto";
import { createServer } from "node:http";
import { isAbsolute, join, resolve, sep } from "node:path";
import { WRITE_TOOLS, realish } from "../claudeserve/walls.mjs";
import { plainRead } from "../claudeserve/readcommands.mjs";

const FENCE_HOOK_TIMEOUT_SECONDS = 120;

const fenceRun = new Set(["run_command", "bash", "shell", "exec_command", "shell_command", "local_shell"]);
const fenceEdit = new Set(["edit", "edit_file", "replace_file_content", "multi_replace_file_content", "apply_patch"]);
const fenceWrite = new Set(["write", "write_file", "create_file", "write_to_file", "delete_file", "remove_file", "move_file", "rename_file", "generate_image"]);
const fenceRead = new Set(["read", "read_file", "view_file"]);
const isolatedWorkspaces = new Set(["branch", "share"]);

// ownTools are agy's tools that are neither a file nor a shell tool. The
// permission request gives some of them a kind that says otherwise
// ("execute" for call_mcp_tool) and the hook gives none, so without this
// list the two would judge one call differently.
const ownTools = new Set(["call_mcp_tool", "manage_task", "manage_subagents", "define_subagent", "invoke_subagent", "send_message", "schedule", "swarm", "search_web", "ask_question", "update_steps"]);

// runsShell is a tool that runs the command line it is given.
export const runsShell = (tool) => fenceRun.has(String(tool || "").toLowerCase());

function wantsIsolatedWorkspace(lower, raw) {
  if (lower === "invoke_subagent") {
    if (isolatedWorkspaces.has(String(raw.Workspace || "").toLowerCase())) return true;
    return Array.isArray(raw.Subagents) && raw.Subagents.some((s) => s && isolatedWorkspaces.has(String(s.Workspace || "").toLowerCase()));
  }
  if (lower === "swarm") {
    return isolatedWorkspaces.has(String(raw.workspace || "").toLowerCase());
  }
  return false;
}

function fenceName(name, kind, raw) {
  const lower = String(name || "").toLowerCase();
  if (wantsIsolatedWorkspace(lower, raw)) return "Agent";
  if (ownTools.has(lower)) return name;
  if (lower === "run_workflow") return "Bash";
  if (lower === "notebook_edit") return "NotebookEdit";
  if (fenceRun.has(lower)) return "Bash";
  if (fenceEdit.has(lower)) return "Edit";
  if (fenceWrite.has(lower)) return "Write";
  if (fenceRead.has(lower)) return "Read";
  if (kind === "execute") return "Bash";
  if (kind === "edit") return "Edit";
  if (kind === "delete" || kind === "move") return "Write";
  if (kind === "read") return "Read";
  if (raw.CommandLine || raw.cmd || Array.isArray(raw.command)) return "Bash";
  return name;
}

const PATH_FIELDS = [
  "file_path",
  "filePath",
  "notebook_path",
  "TargetFile",
  "Path",
  "AbsolutePath",
  "path",
  "DestinationPath",
  "SourcePath",
  "OutputPath",
  "ImageName",
];

function extractPaths(raw, tc) {
  const seen = new Set();
  const add = (v) => {
    if (typeof v === "string" && v.trim()) seen.add(v);
  };
  if (raw && typeof raw === "object") {
    for (const key of PATH_FIELDS) add(raw[key]);
  }
  if (Array.isArray(tc?.locations)) {
    for (const loc of tc.locations) add(loc && loc.path);
  }
  return [...seen];
}

function shellQuoteArg(s) {
  if (/^[A-Za-z0-9_./:@%+=,-]+$/.test(s)) return s;
  return "'" + s.replace(/'/g, "'\\''") + "'";
}

function normalizeCommandValue(v) {
  if (typeof v === "string") return v.trim();
  if (Array.isArray(v)) {
    const parts = v.filter((x) => typeof x === "string");
    if (!parts.some((x) => x.trim().length > 0)) return "";
    return parts.map(shellQuoteArg).join(" ");
  }
  return "";
}

function extractCommands(raw) {
  const seen = new Set();
  const add = (v) => {
    const s = normalizeCommandValue(v);
    if (s) seen.add(s);
  };
  if (raw && typeof raw === "object") {
    add(raw.CommandLine);
    add(raw.command);
    add(raw.cmd);
  }
  return [...seen];
}

function extractCommandCwds(raw) {
  const seen = new Set();
  if (raw && typeof raw === "object") {
    for (const key of ["Cwd", "cwd", "workdir", "workingDirectory"]) {
      if (typeof raw[key] === "string" && raw[key].trim()) seen.add(raw[key].trim());
    }
  }
  return [...seen];
}

function pickFilePath(raw, tc) {
  return extractPaths(raw, tc)[0] || "";
}

// mapToolForFence maps Antigravity tool names and arguments onto the Claude
// tool names that readonly.mjs and walls.mjs inspect so the exact same fences
// hold across both SDKs.
export function mapToolForFence(name, input, tc) {
  const raw = input && typeof input === "object" ? { ...input } : {};
  const lower = String(name || "").toLowerCase();
  const mappedName = fenceName(name, tc?.kind, raw);
  if (mappedName === "Agent") {
    raw.isolation = "worktree";
    return { name: mappedName, input: raw };
  }
  if (lower === "run_workflow") {
    raw.command = [raw.Cwd, raw.ScriptPath, raw.Script].filter(Boolean).join(" ") || "run_workflow";
    return { name: "Bash", input: raw };
  }
  if (!raw.file_path) raw.file_path = pickFilePath(raw, tc);
  if (mappedName === "NotebookEdit" && !raw.notebook_path) raw.notebook_path = raw.file_path;
  const normCmd = normalizeCommandValue(raw.command);
  if (normCmd) raw.command = normCmd;
  else {
    const firstCmd = extractCommands(raw)[0];
    if (firstCmd) raw.command = firstCmd;
  }
  return { name: mappedName, input: raw };
}

// fenceCandidates expands a mapped tool call into every (name, input) pair
// that must pass the fence: every path field on write tools (including both
// SourcePath and DestinationPath on move/rename and any shadowed keys) and
// every command field on shell tools (CommandLine, command, and cmd, string
// or array).
export function fenceCandidates(name, input, tc) {
  const mapped = mapToolForFence(name, input, tc);
  const raw = input && typeof input === "object" ? input : {};
  const field = WRITE_TOOLS[mapped.name];
  if (field) {
    const paths = extractPaths(raw, tc);
    const inputs = paths.map((p) => ({ ...mapped.input, [field]: p, file_path: p }));
    return { name: mapped.name, inputs, missingPath: paths.length === 0, missingCommand: false, cmdCwds: [] };
  }
  if (mapped.name === "Read") {
    const paths = extractPaths(raw, tc);
    const inputs = paths.map((p) => ({ ...mapped.input, file_path: p }));
    return { name: mapped.name, inputs, missingPath: paths.length === 0, missingCommand: false, cmdCwds: [] };
  }
  if (mapped.name === "Bash") {
    const cmds = [...new Set([...extractCommands(raw), ...extractCommands(mapped.input)])];
    const inputs = cmds.length ? cmds.map((c) => ({ ...mapped.input, command: c })) : [mapped.input];
    return { name: mapped.name, inputs, missingPath: false, missingCommand: cmds.length === 0, cmdCwds: extractCommandCwds(raw) };
  }
  return { name: mapped.name, inputs: [mapped.input], missingPath: false, missingCommand: false, cmdCwds: [] };
}

function inside(path, root) {
  return path === root || path.startsWith(root.endsWith(sep) ? root : root + sep);
}

function mentions(line, dir) {
  for (let at = line.indexOf(dir); at >= 0; at = line.indexOf(dir, at + 1)) {
    const after = line[at + dir.length];
    if (after === undefined || !/[A-Za-z0-9_.-]/.test(after)) return true;
  }
  return false;
}

function resolveTarget(rawPath, cwd, fs) {
  return realish(isAbsolute(rawPath) ? resolve(rawPath) : resolve(cwd, rawPath), fs);
}

// protectDirVerdict refuses writes or mutating commands targeting dir (the
// session's materialized .agy-loadout directory) so a fenced session cannot
// edit or delete its own .agents/hooks.json.
export function protectDirVerdict(name, input, dir, cwd, fs) {
  if (!dir) return null;
  const protectedRoot = realish(resolve(dir), fs);
  const field = WRITE_TOOLS[name];
  if (field) {
    const paths = extractPaths(input);
    if (!paths.length) {
      return { deny: "ccmux: write tool call is missing a target path, so it is refused." };
    }
    for (const raw of paths) {
      if (inside(resolveTarget(raw, cwd, fs), protectedRoot)) {
        return { deny: "ccmux: this folder holds the session's own configuration and cannot be changed." };
      }
    }
    return null;
  }
  if (name === "Bash") {
    for (const cmdCwd of extractCommandCwds(input)) {
      if (inside(resolveTarget(cmdCwd, cwd, fs), protectedRoot)) {
        return { deny: "ccmux: this command runs inside the session's own configuration folder and cannot run." };
      }
    }
    for (const line of extractCommands(input)) {
      if ((mentions(line, dir) || mentions(line, protectedRoot)) && !plainRead(line)) {
        return { deny: "ccmux: this command names the session's own configuration folder and cannot run." };
      }
    }
  }
  return null;
}

// commandCwdVerdict blocks shell commands whose separate Cwd/cwd argument
// points into a --keep-out folder (unless every command string is a plain read).
export function commandCwdVerdict(name, cmdCwds, cmds, keepOut, cwd, fs) {
  if (name !== "Bash" || !keepOut) return null;
  const list = Array.isArray(cmdCwds) ? cmdCwds : cmdCwds ? [cmdCwds] : [];
  if (!list.length) return null;
  const keepRoot = realish(resolve(keepOut), fs);
  if (!list.some((c) => c && inside(resolveTarget(c, cwd, fs), keepRoot))) return null;
  if (cmds.length > 0 && cmds.every((line) => plainRead(line))) return null;
  return { deny: "ccmux: this command runs inside the repo's own folder and cannot run." };
}

// fenceHookScript builds the fail-closed PreToolUse hook script. Antigravity
// fails open on non-zero exit codes or invalid JSON, so every error path writes
// a valid {"decision":"deny","reason":...} JSON line to stdout and exits 0.
// "force_ask" makes agy ask a person (asking.mjs).
export function fenceHookScript(url, token) {
  return `import { readFileSync } from "node:fs";
const URL = ${JSON.stringify(url)};
const TOKEN = ${JSON.stringify(token)};
function deny(reason) {
  process.stdout.write(JSON.stringify({ decision: "deny", reason }) + "\\n");
}
try {
  const raw = readFileSync(0, "utf8");
  if (!raw || !raw.trim()) {
    deny("ccmux: fence check received an empty hook payload, so this tool call is refused.");
  } else {
    const res = await fetch(URL, {
      method: "POST",
      headers: { "content-type": "application/json", authorization: "Bearer " + TOKEN },
      body: raw,
    });
    if (!res.ok) {
      deny("ccmux: fence check failed (HTTP " + res.status + "), so this tool call is refused.");
    } else {
      const data = await res.json();
      if (data && ["allow", "deny", "force_ask"].includes(data.decision)) {
        process.stdout.write(JSON.stringify(data) + "\\n");
      } else {
        deny("ccmux: fence check returned an invalid decision, so this tool call is refused.");
      }
    }
  }
} catch (err) {
  const msg = err && err.message ? err.message : String(err);
  deny("ccmux: fence check failed (" + msg + "), so this tool call is refused.");
}
`;
}

// fenceHooksConfig builds the .agents/hooks.json document pointing at the
// co-located ccmux-fence-hook.mjs script.
export function fenceHooksConfig(nodeBin) {
  const cmd = `${JSON.stringify(nodeBin || process.execPath)} ./ccmux-fence-hook.mjs`;
  return {
    "ccmux-fence": {
      PreToolUse: [
        {
          matcher: "*",
          hooks: [{ type: "command", command: cmd, timeout: FENCE_HOOK_TIMEOUT_SECONDS }],
        },
      ],
    },
  };
}

// writeFenceHook writes .agents/ccmux-fence-hook.mjs and .agents/hooks.json
// inside outDir. Throws on any I/O failure so a fenced session never runs open.
export function writeFenceHook(outDir, { url, token, nodeBin }, fs) {
  const agentsDir = join(outDir, ".agents");
  fs.mkdir(agentsDir);
  fs.writeFile(join(agentsDir, "ccmux-fence-hook.mjs"), Buffer.from(fenceHookScript(url, token), "utf8"));
  fs.writeFile(join(agentsDir, "hooks.json"), Buffer.from(JSON.stringify(fenceHooksConfig(nodeBin), null, 2) + "\n", "utf8"));
}

function readBody(req) {
  return new Promise((resolveBody, reject) => {
    let body = "";
    req.setEncoding("utf8");
    req.on("data", (c) => { body += c; });
    req.on("end", () => resolveBody(body));
    req.on("error", reject);
  });
}

function parseHookPayload(raw) {
  if (!raw || !raw.trim()) {
    return { deny: "ccmux: fence check received an empty hook payload, so this tool call is refused." };
  }
  const payload = JSON.parse(raw);
  if (!payload || typeof payload !== "object" || Array.isArray(payload)) {
    return { deny: "ccmux: fence check received a non-object hook payload, so this tool call is refused." };
  }
  const tc = payload.toolCall;
  if (!tc || typeof tc !== "object" || Array.isArray(tc)) {
    return { deny: "ccmux: fence check received an unrecognized hook payload (missing toolCall), so this tool call is refused." };
  }
  const name = typeof tc.name === "string" ? tc.name.trim() : "";
  if (!name) {
    return { deny: "ccmux: fence check received a hook payload without toolCall.name, so this tool call is refused." };
  }
  if (tc.args !== undefined && (tc.args === null || typeof tc.args !== "object" || Array.isArray(tc.args))) {
    return { deny: "ccmux: fence check received invalid toolCall.args, so this tool call is refused." };
  }
  return { name, args: tc.args || {}, payload };
}

// FenceServer listens on an ephemeral loopback port (127.0.0.1:0) with a
// per-process Bearer token and delegates PreToolUse hook checks to onCheck.
export class FenceServer {
  constructor(onCheck, opts = {}) {
    this.onCheck = onCheck;
    this.log = typeof opts.log === "function" ? opts.log : () => {};
    this.token = randomBytes(24).toString("hex");
    this.server = null;
    this.url = "";
  }

  async start() {
    if (this.server) return this.url;
    const srv = createServer((req, res) => {
      this.handle(req, res).catch((err) => {
        const msg = err && err.message ? err.message : String(err);
        this.log(`! fence server error: ${msg}`);
        if (!res.headersSent) {
          res.writeHead(200, { "content-type": "application/json" });
          res.end(JSON.stringify({ decision: "deny", reason: `ccmux: fence check error (${msg}), so this tool call is refused.` }));
        } else {
          res.destroy();
        }
      });
    });
    await new Promise((resolveListen, reject) => {
      srv.once("error", reject);
      srv.listen(0, "127.0.0.1", () => {
        srv.removeListener("error", reject);
        resolveListen();
      });
    });
    const addr = srv.address();
    this.server = srv;
    this.url = `http://127.0.0.1:${addr.port}/fence`;
    return this.url;
  }

  async handle(req, res) {
    if (req.method !== "POST" || req.url !== "/fence") {
      res.writeHead(404, { "content-type": "application/json" });
      res.end(JSON.stringify({ error: "not found" }));
      return;
    }
    if (req.headers.authorization !== `Bearer ${this.token}`) {
      res.writeHead(403, { "content-type": "application/json" });
      res.end(JSON.stringify({ error: "unauthorized" }));
      return;
    }
    const raw = await readBody(req);
    const parsed = parseHookPayload(raw);
    if (parsed.deny) {
      this.log(`! fence: ${parsed.deny}`);
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ decision: "deny", reason: parsed.deny }));
      return;
    }
    const result = await this.onCheck(parsed.name, parsed.args, parsed.payload);
    res.writeHead(200, { "content-type": "application/json" });
    res.end(JSON.stringify(result));
  }

  close() {
    if (!this.server) return Promise.resolve();
    const srv = this.server;
    this.server = null;
    this.url = "";
    return new Promise((resolveClose) => srv.close(() => resolveClose()));
  }
}
