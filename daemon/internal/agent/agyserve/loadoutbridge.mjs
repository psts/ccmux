// Bridges ccmux's capability loadout, plugin MCP servers, skills/agents,
// CLAUDE.md, and repo MEMORY.md into an Antigravity ACP session.
import { join, basename, dirname, resolve } from "node:path";
import { PEERS_SERVER, BUS_OWNER, expand } from "../claudeserve/mcp.mjs";

const defaultRef = /\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}/g;

// expandWithDefault expands ${VAR} and ${VAR:-fallback} using env plus extra.
export function expandEnv(str, env, extra = {}) {
  return String(str).replace(defaultRef, (whole, name, fallback) => {
    if (extra[name] !== undefined) return extra[name];
    if (env[name] !== undefined) return env[name];
    return fallback !== undefined ? fallback : whole;
  });
}

function readIfPresent(fs, path) {
  try {
    return fs.readFile(path, "utf8");
  } catch (err) {
    if (err && err.code === "ENOENT") return "";
    throw err;
  }
}

// claudeProjectSlug mirrors Claude Code's ~/.claude/projects/<slug> naming
// (every non-alphanumeric character replaced with "-").
export function claudeProjectSlug(cwd) {
  return resolve(cwd || "/").replace(/[^A-Za-z0-9]/g, "-");
}

function readGitFileIfPresent(fs, path) {
  try {
    return fs.readFile(path, "utf8");
  } catch (err) {
    if (err && (err.code === "ENOENT" || err.code === "EISDIR" || err.code === "ENOTDIR" || err.code === "EACCES" || err.code === "EPERM")) return "";
    throw err;
  }
}

// resolveMemoryRepoRoot returns the main repository root when cwd is a linked
// git worktree (whose .git is a file pointing into <repo>/.git/worktrees/<name>),
// or "" when cwd is a regular repo or not a worktree. Works even when the main
// repo's .git/commondir is unreadable inside a sandbox.
export function resolveMemoryRepoRoot(cwd, fs) {
  if (!cwd || !fs || typeof fs.readFile !== "function") return "";
  const dotGit = readGitFileIfPresent(fs, join(cwd, ".git"));
  const m = /^gitdir:\s*(.+)$/m.exec(dotGit);
  if (!m) return "";
  const gitDir = resolve(cwd, m[1].trim());
  const commonRaw = readGitFileIfPresent(fs, join(gitDir, "commondir")).trim();
  if (commonRaw) {
    const common = resolve(gitDir, commonRaw);
    if (basename(common) === ".git") return dirname(common);
  }
  const wt = /^(.+)[/\\]\.git[/\\]worktrees[/\\][^/\\]+[/\\]?$/.exec(gitDir);
  return wt ? resolve(wt[1]) : "";
}

function memoryDirFor(home, cwd, fs) {
  const repoRoot = resolveMemoryRepoRoot(cwd, fs);
  if (repoRoot && resolve(repoRoot) !== resolve(cwd)) {
    const shared = join(home, ".claude", "projects", claudeProjectSlug(repoRoot), "memory");
    if (readIfPresent(fs, join(shared, "MEMORY.md")).trim()) return shared;
  }
  return join(home, ".claude", "projects", claudeProjectSlug(cwd), "memory");
}

// toAcpServer converts a neutral or plugin .mcp.json entry into ACP's
// session/new mcpServers element shape.
function toAcpServer(name, entry, env, extra) {
  if (entry.url) {
    const out = {
      name,
      type: entry.type === "sse" ? "sse" : "http",
      url: expandEnv(entry.url, env, extra),
      headers: [],
    };
    for (const [k, v] of Object.entries(entry.headers || {})) {
      out.headers.push({ name: k, value: expandEnv(v, env, extra) });
    }
    return out;
  }
  const out = {
    name,
    command: expandEnv(entry.command, env, extra),
    args: (entry.args || []).map((a) => expandEnv(a, env, extra)),
    env: [],
  };
  for (const [k, v] of Object.entries(entry.env || {})) {
    out.env.push({ name: k, value: expandEnv(v, env, extra) });
  }
  return out;
}

// parsePluginMcp reads <pluginDir>/.mcp.json if present and returns a map of
// server name -> ACP server entry with ${CLAUDE_PLUGIN_ROOT} expanded.
export function parsePluginMcp(pluginDir, env, fs) {
  const raw = readIfPresent(fs, join(pluginDir, ".mcp.json"));
  if (!raw.trim()) return {};
  const parsed = JSON.parse(raw);
  const table = parsed && parsed.mcpServers && typeof parsed.mcpServers === "object" ? parsed.mcpServers : parsed;
  if (!table || typeof table !== "object" || Array.isArray(table)) return {};
  const extra = { CLAUDE_PLUGIN_ROOT: pluginDir };
  const out = {};
  for (const [name, entry] of Object.entries(table)) {
    if (!entry || typeof entry !== "object" || (!entry.command && !entry.url)) continue;
    out[name] = toAcpServer(name, entry, env, extra);
  }
  return out;
}

// buildAcpMcpServers builds the ACP session/new mcpServers array from the
// loadout (catalog MCP + enabled plugin .mcp.json servers) and ccmux-peers.
export function buildAcpMcpServers({ loadout, pluginDirs = [], peersCommand, owner, env = {}, fs, log = () => {} }) {
  const denied = new Set(loadout?.deniedServers || []);
  denied.delete(PEERS_SERVER);
  const byName = new Map();

  for (const dir of pluginDirs) {
    try {
      const servers = parsePluginMcp(dir, env, fs);
      for (const [name, srv] of Object.entries(servers)) {
        if (!denied.has(name) && name !== PEERS_SERVER) byName.set(name, srv);
      }
    } catch (err) {
      log(`! plugin mcp in ${dir}: ${err && err.message ? err.message : String(err)}`);
    }
  }

  for (const [name, entry] of Object.entries(loadout?.mcp || {})) {
    if (denied.has(name) || name === PEERS_SERVER) continue;
    if (!entry || (!entry.command && !entry.url)) continue;
    byName.set(name, toAcpServer(name, entry, env, {}));
  }

  if (peersCommand) {
    const peerEnv = [];
    if (owner) {
      for (const [k, v] of Object.entries(BUS_OWNER)) peerEnv.push({ name: k, value: v });
    }
    byName.set(PEERS_SERVER, { name: PEERS_SERVER, command: expand(peersCommand, env), args: [], env: peerEnv });
  }

  return [...byName.values()];
}

function entryKind(fs, parent, entry) {
  if (entry.isDirectory()) return "dir";
  if (entry.isFile()) return "file";
  if (entry.isSymbolicLink && entry.isSymbolicLink() && fs.stat) {
    try {
      const st = fs.stat(join(parent, entry.name));
      if (st.isDirectory()) return "dir";
      if (st.isFile()) return "file";
    } catch {}
  }
  return "";
}

// copyTree recursively copies a skill directory as real files/folders (not
// symlinks, because agy acp's --add-dir scanner skips symlinked skill folders).
function copyTree(fs, src, dst) {
  fs.mkdir(dst);
  for (const entry of fs.readdir(src)) {
    const s = join(src, entry.name);
    const d = join(dst, entry.name);
    const kind = entryKind(fs, src, entry);
    if (kind === "dir") copyTree(fs, s, d);
    else if (kind === "file") fs.writeFile(d, fs.readBytes(s));
  }
}

// commandToSkill wraps a legacy Claude plugin commands/<name>.md file as an
// agentskills.io SKILL.md with valid frontmatter.
export function commandToSkill(name, body) {
  const trimmed = String(body || "").trimStart();
  if (trimmed.startsWith("---")) return trimmed;
  const firstHeading = trimmed.split("\n").find((l) => l.trim().length > 0) || name;
  const desc = firstHeading.replace(/^#+\s*/, "").replace(/"/g, "'").slice(0, 160);
  return `---\nname: ${name}\ndescription: "${desc}"\n---\n\n${trimmed}\n`;
}

// materializeLoadoutDir creates a per-session folder holding .agents/skills/
// and .agents/agents/ for every plugin in pluginDirs, passed to agy acp via
// --add-dir so Antigravity discovers all ccmux-catalog plugin skills/commands.
export function materializeLoadoutDir(outDir, pluginDirs, fs, log = () => {}) {
  if (!outDir || !pluginDirs || !pluginDirs.length) return "";
  try {
    fs.rm(outDir);
    const skillsDst = join(outDir, ".agents", "skills");
    const agentsDst = join(outDir, ".agents", "agents");
    let count = 0;

    for (const dir of pluginDirs) {
      const skillsSrc = join(dir, "skills");
      if (fs.exists(skillsSrc)) {
        fs.mkdir(skillsDst);
        for (const ent of fs.readdir(skillsSrc)) {
          if (entryKind(fs, skillsSrc, ent) !== "dir") continue;
          const srcSkill = join(skillsSrc, ent.name);
          if (!fs.exists(join(srcSkill, "SKILL.md"))) continue;
          copyTree(fs, srcSkill, join(skillsDst, ent.name));
          count++;
        }
      }
      const cmdsSrc = join(dir, "commands");
      if (fs.exists(cmdsSrc)) {
        fs.mkdir(skillsDst);
        for (const ent of fs.readdir(cmdsSrc)) {
          if (entryKind(fs, cmdsSrc, ent) !== "file" || !ent.name.endsWith(".md")) continue;
          const name = basename(ent.name, ".md");
          const dstDir = join(skillsDst, name);
          if (fs.exists(join(dstDir, "SKILL.md"))) continue;
          fs.mkdir(dstDir);
          fs.writeFile(join(dstDir, "SKILL.md"), Buffer.from(commandToSkill(name, fs.readFile(join(cmdsSrc, ent.name), "utf8")), "utf8"));
          count++;
        }
      }
      const agentsSrc = join(dir, "agents");
      if (fs.exists(agentsSrc)) {
        fs.mkdir(agentsDst);
        for (const ent of fs.readdir(agentsSrc)) {
          if (entryKind(fs, agentsSrc, ent) !== "file" || !ent.name.endsWith(".md")) continue;
          fs.writeFile(join(agentsDst, ent.name), fs.readBytes(join(agentsSrc, ent.name)));
          count++;
        }
      }
    }
    return count > 0 ? outDir : "";
  } catch (err) {
    log(`! loadout bridge: ${err && err.message ? err.message : String(err)}`);
    return "";
  }
}

// LONG_COMMAND_RULE is said to every Antigravity session, brief or not.
// agy keeps a turn open until every command it started has ended. A message
// that arrives then ends the turn and the commands keep running
// (acphandover.mjs), but only once the agent is quiet and nothing but
// commands is open; before task #312 it waited for hours behind a command
// that polled (seen live 2026-12-08). agy has no timer either: "I'll check
// back" never happens.
export const LONG_COMMAND_RULE = `## Long commands (ccmux)

- Never run a command that waits or polls for more than a couple of minutes (training runs, deploys, watch loops, \`sleep\` loops). A command holds your turn open. When the person writes while you only wait on commands, ccmux ends the turn to bring you the message, and the commands keep running in the background; you are told when they end.
- Start long work fully detached (\`setsid\` or \`nohup\` with its output in a log file, or on the remote machine), say how to check on it, and end your turn. Check it when the person asks or sends the next message.
- You have no timer. Never promise to "check back in N minutes"; say what the person can ask you instead.
- Give every ssh or network command a timeout (\`timeout 60 ssh ...\`, \`-o ConnectTimeout=10\`, \`-o ServerAliveInterval=15 -o ServerAliveCountMax=3\`).`;

// PROGRESS_RULE is said to every Antigravity session beside LONG_COMMAND_RULE.
// A Gemini turn thinks, calls tools and writes its message text only at the
// end, so the thread page showed tool cards and "Working…" and then one
// message, where Claude writes short lines as it goes. The person's
// CLAUDE.md ("No preamble", "Do not narrate which files you opened") was
// read by agy as "stay quiet mid-turn"; Claude reads it as about answers.
// Worded the way an agy session said it follows best (2026-12-08).
export const PROGRESS_RULE = `## Progress lines (ccmux)

- During multi-step work, write short visible progress lines in message text (not only in thoughts) alongside your tool calls: (1) with your first tool call, one short sentence saying what you are checking or doing; (2) whenever you find the cause or finish one phase and start the next, one short sentence stating the finding and the next step.
- Keep each line under 15 words, plain words, no file-by-file narration. 'No preamble' in CLAUDE.md applies to final answers, not to these brief in-progress lines.`;

// PROACTIVE_FIX_RULE is said to every Antigravity session beside
// PROGRESS_RULE. When a question turns up a real bug, gap or mismatch,
// Gemini reads CLAUDE.md's "no closing offer of help" literally and stops
// after describing the problem, where Claude proposes the fix and asks
// whether to do it (noted live 2026-12-16).
export const PROACTIVE_FIX_RULE = `## Propose fixes when you find a problem (ccmux)

- When answering a question uncovers a real bug, gap, or mismatch, do not stop at describing it: briefly state the concrete fix (what it changes, rough minutes, and any caveat) and ask clearly if the person wants you to make it.
- 'no closing offer of help' in CLAUDE.md forbids generic filler ("Let me know if you need anything else"), not proposing a specific fix for a problem you just found.`;

// STANDING_RULES is ccmux's own block at the end of every Antigravity
// session's prompt, brief or not: one block, so the rules stay together.
export const STANDING_RULES = `${LONG_COMMAND_RULE}\n\n${PROGRESS_RULE}\n\n${PROACTIVE_FIX_RULE}`;

// BUS_CONTEXT_TITLE heads the window paragraph in the prompt. agy keeps one
// instructions.md per MCP server name for the whole host, so the bus's file
// there is whichever session started last; the title says which one counts.
export const BUS_CONTEXT_TITLE = "## Your window in ccmux (this session's own; the claude-peers instructions.md under ~/.gemini may be another session's)";

// fetchBusContext reads the window paragraph ccmux keeps for this pane
// (GET /v1/panes/{id}/bus-context, the opencode carrier: its repo sessions,
// its keys by name and how to use them, its shared folder, its agents).
// agy does not put an MCP server's instructions in the prompt: it saves them
// to a file the model reads only if it chooses (seen 2026-12-18: two
// sessions never learned of a stored key). "" with no daemon or pane; a
// failure is logged and is "" too, so the session still starts.
export async function fetchBusContext({ daemon, pane, fetch, log = () => {}, timeoutMs = 3000 }) {
  if (!daemon || !pane || !fetch) return "";
  try {
    const r = await fetch(`${daemon}/v1/panes/${encodeURIComponent(pane)}/bus-context`, { signal: AbortSignal.timeout(timeoutMs) });
    if (!r.ok) {
      log(`! bus context: HTTP ${r.status}`);
      return "";
    }
    return String(await r.text()).trim();
  } catch (err) {
    log(`! bus context: ${err && err.message ? err.message : String(err)}`);
    return "";
  }
}

// buildSystemPromptAppend combines ccmux's session brief with CLAUDE.md and
// the repo's shared MEMORY.md so Antigravity follows the same repo rules and
// Claude-curated memory as Claude sessions, and ends with ccmux's standing
// rules (STANDING_RULES: long commands, progress lines, proactive fixes).
export function buildSystemPromptAppend({ brief = "", cwd, home, fs, busContext = "", ownAgentsMd = false }) {
  const parts = [];
  const agentsMd = cwd ? readIfPresent(fs, join(cwd, "AGENTS.md")).trim() : "";

  const addSection = (title, text) => {
    const clean = String(text || "").trim();
    if (clean) parts.push(`## ${title}\n\n${clean}`);
  };

  if (home) {
    const userClaude = readIfPresent(fs, join(home, ".claude", "CLAUDE.md")).trim();
    if (userClaude) addSection("User Instructions (~/.claude/CLAUDE.md)", userClaude);
  }
  if (cwd) {
    const repoClaude = readIfPresent(fs, join(cwd, "CLAUDE.md")).trim();
    if (repoClaude && repoClaude !== agentsMd) addSection("Project Instructions (CLAUDE.md)", repoClaude);
    const localClaude = readIfPresent(fs, join(cwd, ".claude", "CLAUDE.local.md")).trim();
    if (localClaude) addSection("Local Project Instructions (.claude/CLAUDE.local.md)", localClaude);
    // The harness reads AGENTS.md itself, unless its project settings are off.
    if (ownAgentsMd && agentsMd) addSection("Project Instructions (AGENTS.md)", agentsMd);
  }
  if (home && cwd) {
    const memDir = memoryDirFor(home, cwd, fs);
    const memPath = join(memDir, "MEMORY.md");
    const mem = readIfPresent(fs, memPath).trim();
    if (mem) addSection(`Project Memory (${memPath})`, `Memory folder: ${memDir}\n\n${mem}`);
  }
  if (brief && brief.trim()) parts.push(brief.trim());
  if (busContext && busContext.trim()) parts.push(`${BUS_CONTEXT_TITLE}\n\n${busContext.trim()}`);
  parts.push(STANDING_RULES);
  return parts.join("\n\n---\n\n");
}
