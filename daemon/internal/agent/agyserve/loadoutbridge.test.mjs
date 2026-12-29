import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, existsSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  buildAcpMcpServers,
  materializeLoadoutDir,
  buildSystemPromptAppend,
  LONG_COMMAND_RULE,
  PROGRESS_RULE,
  PROACTIVE_FIX_RULE,
  STANDING_RULES,
  BUS_CONTEXT_TITLE,
  fetchBusContext,
  claudeProjectSlug,
  resolveMemoryRepoRoot,
  commandToSkill,
} from "./loadoutbridge.mjs";

const realFS = {
  readFile: (p, enc) => readFileSync(p, enc),
  readBytes: (p) => readFileSync(p),
  writeFile: (p, bytes) => writeFileSync(p, bytes),
  mkdir: (d) => mkdirSync(d, { recursive: true }),
  exists: existsSync,
  readdir: (d) => readdirSync(d, { withFileTypes: true }),
  rm: (p) => rmSync(p, { recursive: true, force: true }),
};

test("buildAcpMcpServers merges plugin .mcp.json, catalog MCP, and ccmux-peers with denied filter", () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-mcp-test-"));
  try {
    const plug = join(dir, "kb");
    mkdirSync(plug, { recursive: true });
    writeFileSync(join(plug, ".mcp.json"), JSON.stringify({
      mcpServers: {
        "kb-api": { command: "uv", args: ["run", "${CLAUDE_PLUGIN_ROOT}/srv.py"], env: { KEY: "${API_KEY:-fallback}" } },
        "blocked": { command: "echo", args: [] },
      },
    }));
    const list = buildAcpMcpServers({
      loadout: { deniedServers: ["blocked", "claude-peers"], mcp: { extra: { type: "http", url: "https://example.com/mcp", headers: { Authorization: "Bearer ${TOK}" } } } },
      pluginDirs: [plug],
      peersCommand: "/usr/local/bin/ccmux-peers",
      owner: true,
      env: { TOK: "secret123" },
      fs: realFS,
    });
    const names = list.map((s) => s.name);
    assert.ok(names.includes("kb-api"));
    assert.ok(names.includes("extra"));
    assert.ok(names.includes("claude-peers"));
    assert.ok(!names.includes("blocked"));
    const kb = list.find((s) => s.name === "kb-api");
    assert.equal(kb.args[1], join(plug, "srv.py"));
    assert.deepEqual(kb.env, [{ name: "KEY", value: "fallback" }]);
    const peers = list.find((s) => s.name === "claude-peers");
    assert.deepEqual(peers.env, [{ name: "CCMUX_BUS_OWNER", value: "1" }]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("materializeLoadoutDir copies plugin skills, wraps commands as SKILL.md, and copies agents", () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-lo-test-"));
  try {
    const plug = join(dir, "plug");
    mkdirSync(join(plug, "skills", "commit"), { recursive: true });
    mkdirSync(join(plug, "commands"), { recursive: true });
    mkdirSync(join(plug, "agents"), { recursive: true });
    writeFileSync(join(plug, "skills", "commit", "SKILL.md"), "---\nname: commit\ndescription: Commit\n---\nBody\n");
    writeFileSync(join(plug, "commands", "kb-browse.md"), "# Browse KB\nDo stuff.\n");
    writeFileSync(join(plug, "agents", "reviewer.md"), "# Reviewer\n");

    const out = materializeLoadoutDir(join(dir, "out"), [plug], realFS);
    assert.equal(out, join(dir, "out"));
    assert.ok(existsSync(join(out, ".agents", "skills", "commit", "SKILL.md")));
    assert.ok(existsSync(join(out, ".agents", "skills", "kb-browse", "SKILL.md")));
    assert.ok(existsSync(join(out, ".agents", "agents", "reviewer.md")));
    assert.match(commandToSkill("foo", "# Hello\nworld"), /^---\nname: foo/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("buildSystemPromptAppend includes CLAUDE.md, MEMORY.md, and brief without duplicating AGENTS.md", () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-prompt-test-"));
  try {
    const home = join(dir, "home");
    const repo = join(dir, "repo");
    const memDir = join(home, ".claude", "projects", claudeProjectSlug(repo), "memory");
    mkdirSync(memDir, { recursive: true });
    mkdirSync(repo, { recursive: true });
    writeFileSync(join(repo, "CLAUDE.md"), "Repo rules");
    writeFileSync(join(memDir, "MEMORY.md"), "Remember X");

    const text = buildSystemPromptAppend({ brief: "Thread brief", cwd: repo, home, fs: realFS });
    assert.match(text, /Repo rules/);
    assert.match(text, /Remember X/);
    assert.match(text, /Thread brief/);
    assert.ok(text.includes(`Memory folder: ${memDir}`), "names the memory folder so linked topic files can be opened");
    assert.ok(text.includes(`Project Memory (${join(memDir, "MEMORY.md")})`));

    // If AGENTS.md matches CLAUDE.md, do not duplicate it.
    writeFileSync(join(repo, "AGENTS.md"), "Repo rules");
    const dedup = buildSystemPromptAppend({ brief: "", cwd: repo, home, fs: realFS });
    assert.ok(!dedup.includes("Repo rules"));
    assert.match(dedup, /Remember X/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("buildSystemPromptAppend resolves linked git worktrees to the main repo's shared MEMORY.md", () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-wt-mem-test-"));
  try {
    const home = join(dir, "home");
    const repo = join(dir, "repo");
    const wt = join(dir, "wt-task-1");
    const wtGitDir = join(repo, ".git", "worktrees", "task-1");
    const memDir = join(home, ".claude", "projects", claudeProjectSlug(repo), "memory");
    mkdirSync(wtGitDir, { recursive: true });
    mkdirSync(wt, { recursive: true });
    mkdirSync(memDir, { recursive: true });
    writeFileSync(join(wt, ".git"), `gitdir: ${wtGitDir}\n`);
    writeFileSync(join(wtGitDir, "commondir"), "../..\n");
    writeFileSync(join(memDir, "MEMORY.md"), "- [lesson](lesson.md) — shared repo memory");

    assert.equal(resolveMemoryRepoRoot(wt, realFS), repo);
    assert.equal(resolveMemoryRepoRoot(repo, realFS), "", "regular repo .git directory returns empty");

    const text = buildSystemPromptAppend({ brief: "", cwd: wt, home, fs: realFS });
    assert.ok(text.includes("shared repo memory"), "worktree loads main repo MEMORY.md");
    assert.ok(text.includes(`Memory folder: ${memDir}`), "points worktree to main repo memory folder");

    // Also works when commondir is absent or permission-denied (e.g. inside a walled sandbox).
    rmSync(join(wtGitDir, "commondir"));
    assert.equal(resolveMemoryRepoRoot(wt, realFS), repo);
    const walledFS = {
      readFile: (p, enc) => {
        if (p.endsWith("commondir")) { const e = new Error("denied"); e.code = "EACCES"; throw e; }
        return realFS.readFile(p, enc);
      },
    };
    assert.equal(resolveMemoryRepoRoot(wt, walledFS), repo);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("every Antigravity session is told never to hold a turn open on a long command, brief or not", () => {
  const none = { readFile: () => { const e = new Error("enoent"); e.code = "ENOENT"; throw e; } };
  for (const brief of ["", "Thread brief"]) {
    const text = buildSystemPromptAppend({ brief, cwd: "/nowhere", home: "/nohome", fs: none });
    assert.ok(text.includes(LONG_COMMAND_RULE), `the rule is there with brief ${JSON.stringify(brief)}`);
    assert.ok(text.endsWith(STANDING_RULES), "last, after the brief");
  }
  assert.match(LONG_COMMAND_RULE, /ccmux ends the turn to bring you the message, and the commands keep running/);
  assert.doesNotMatch(LONG_COMMAND_RULE, /cannot read new messages/, "no longer so (acphandover.mjs)");
  assert.match(LONG_COMMAND_RULE, /no timer/);
  assert.match(LONG_COMMAND_RULE, /timeout 60 ssh/);
  assert.equal(buildSystemPromptAppend({ fs: none }), STANDING_RULES, "with nothing else at all");
});

test("every Antigravity session is told to write short progress lines as it works, brief or not", () => {
  const none = { readFile: () => { const e = new Error("enoent"); e.code = "ENOENT"; throw e; } };
  for (const brief of ["", "Thread brief"]) {
    const text = buildSystemPromptAppend({ brief, cwd: "/nowhere", home: "/nohome", fs: none });
    assert.ok(text.includes(PROGRESS_RULE), `the rule is there with brief ${JSON.stringify(brief)}`);
    const tail = text.split("\n\n---\n\n").pop();
    assert.ok(tail.includes(LONG_COMMAND_RULE) && tail.includes(PROGRESS_RULE), "one block with the long-command rule");
  }
  assert.match(PROGRESS_RULE, /with your first tool call, one short sentence/);
  assert.match(PROGRESS_RULE, /find the cause or finish one phase/);
  assert.match(PROGRESS_RULE, /under 15 words/);
  assert.match(PROGRESS_RULE, /'No preamble' in CLAUDE\.md applies to final answers/);
});

test("every Antigravity session is told to propose concrete fixes when it finds a problem, brief or not", () => {
  const none = { readFile: () => { const e = new Error("enoent"); e.code = "ENOENT"; throw e; } };
  for (const brief of ["", "Thread brief"]) {
    const text = buildSystemPromptAppend({ brief, cwd: "/nowhere", home: "/nohome", fs: none });
    assert.ok(text.includes(PROACTIVE_FIX_RULE), `the rule is there with brief ${JSON.stringify(brief)}`);
    const tail = text.split("\n\n---\n\n").pop();
    assert.ok(tail.includes(LONG_COMMAND_RULE) && tail.includes(PROGRESS_RULE) && tail.includes(PROACTIVE_FIX_RULE), "one standing-rules block");
  }
  assert.match(PROACTIVE_FIX_RULE, /briefly state the concrete fix/);
  assert.match(PROACTIVE_FIX_RULE, /'no closing offer of help' in CLAUDE\.md forbids generic filler/);
});

test("the session's own window paragraph goes in the prompt, after the brief and before the standing rules", () => {
  const none = { readFile: () => { const e = new Error("enoent"); e.code = "ENOENT"; throw e; } };
  const text = buildSystemPromptAppend({ brief: "Thread brief", cwd: "/nowhere", home: "/nohome", fs: none, busContext: "KEYS: ...\n- HERITAGE_API_KEY\n" });
  const parts = text.split("\n\n---\n\n");
  assert.deepEqual(parts, ["Thread brief", `${BUS_CONTEXT_TITLE}\n\nKEYS: ...\n- HERITAGE_API_KEY`, STANDING_RULES]);
  assert.equal(buildSystemPromptAppend({ fs: none, busContext: "  " }), STANDING_RULES, "blank adds nothing");
});

test("fetchBusContext asks the daemon for this pane's paragraph and starts without it on any failure", async () => {
  const asked = [];
  const ok = async (url, req) => { asked.push([url, req.method]); return { ok: true, text: async () => "  WINDOW\n" }; };
  assert.equal(await fetchBusContext({ daemon: "http://127.0.0.1:7900", pane: "p/1", fetch: ok }), "WINDOW");
  assert.deepEqual(asked, [["http://127.0.0.1:7900/v1/panes/p%2F1/bus-context", undefined]]);

  assert.equal(await fetchBusContext({ daemon: "", pane: "p", fetch: ok }), "", "no daemon");
  assert.equal(await fetchBusContext({ daemon: "http://d", pane: "", fetch: ok }), "", "no pane");
  assert.equal(asked.length, 1, "neither asked");

  const logs = [];
  const log = (w) => logs.push(w);
  assert.equal(await fetchBusContext({ daemon: "http://d", pane: "p", fetch: async () => ({ ok: false, status: 500 }), log }), "");
  assert.equal(await fetchBusContext({ daemon: "http://d", pane: "p", fetch: async () => { throw new Error("refused"); }, log }), "");
  assert.deepEqual(logs, ["! bus context: HTTP 500", "! bus context: refused"]);
});
