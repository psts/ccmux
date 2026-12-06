import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, rmSync } from "node:fs";
import { spawn } from "node:child_process";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  FenceServer,
  mapToolForFence,
  protectDirVerdict,
  writeFenceHook,
} from "./fence.mjs";

const realFS = {
  mkdir: (d) => mkdirSync(d, { recursive: true, mode: 0o700 }),
  writeFile: (p, bytes) => writeFileSync(p, bytes),
};

test("mapToolForFence maps Antigravity file, shell, workflow, and isolated subagent tools", () => {
  assert.deepEqual(mapToolForFence("edit_file", { Path: "/repo/a.js" }), {
    name: "Edit",
    input: { Path: "/repo/a.js", file_path: "/repo/a.js" },
  });
  assert.deepEqual(mapToolForFence("write_file", { Path: "/repo/b.js" }), {
    name: "Write",
    input: { Path: "/repo/b.js", file_path: "/repo/b.js" },
  });
  assert.deepEqual(mapToolForFence("run_command", { CommandLine: "rm -rf x" }), {
    name: "Bash",
    input: { CommandLine: "rm -rf x", file_path: "", command: "rm -rf x" },
  });
  assert.equal(mapToolForFence("run_workflow", { Script: "print(1)", Cwd: "/repo" }).name, "Bash");
  assert.match(mapToolForFence("run_workflow", { Script: "print(1)", Cwd: "/repo" }).input.command, /\/repo/);
  assert.deepEqual(mapToolForFence("invoke_subagent", { Workspace: "branch", Role: "R" }), {
    name: "Agent",
    input: { Workspace: "branch", Role: "R", isolation: "worktree" },
  });
  assert.equal(mapToolForFence("invoke_subagent", { Subagents: [{ Workspace: "share" }] }).name, "Agent");
  assert.equal(mapToolForFence("invoke_subagent", { Workspace: "inherit", Role: "R" }).name, "invoke_subagent");
  assert.equal(mapToolForFence("swarm", { action: "add", workspace: "share" }).name, "Agent");
  assert.equal(mapToolForFence("swarm", { action: "add", workspace: "inherit" }).name, "swarm");
  assert.equal(mapToolForFence("read_file", { Path: "/repo/a.js" }).name, "Read");
});

test("protectDirVerdict blocks writes and mutating commands targeting the session loadout dir", () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-protect-"));
  try {
    assert.ok(protectDirVerdict("Edit", { file_path: join(dir, ".agents", "hooks.json") }, dir, "/wt")?.deny);
    assert.equal(protectDirVerdict("Edit", { file_path: "/wt/app.js" }, dir, "/wt"), null);
    assert.ok(protectDirVerdict("Bash", { command: `rm -rf ${dir}` }, dir, "/wt")?.deny);
    assert.equal(protectDirVerdict("Bash", { command: `ls ${dir}` }, dir, "/wt"), null);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

function runHook(script, payload) {
  return new Promise((resolve, reject) => {
    const proc = spawn(process.execPath, [script], { stdio: ["pipe", "pipe", "pipe"] });
    let out = "", err = "";
    proc.stdout.setEncoding("utf8");
    proc.stdout.on("data", (c) => { out += c; });
    proc.stderr.setEncoding("utf8");
    proc.stderr.on("data", (c) => { err += c; });
    proc.on("error", reject);
    proc.on("close", (code) => {
      if (code !== 0) reject(new Error(`hook exited ${code}: ${err}`));
      else resolve(JSON.parse(out));
    });
    proc.stdin.end(JSON.stringify(payload));
  });
}

test("FenceServer + materialized PreToolUse hook allow, deny, and fail closed when unreachable", async () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-hook-test-"));
  const seen = [];
  const srv = new FenceServer(async (name, args) => {
    seen.push({ name, args });
    if (name === "edit_file") return { decision: "deny", reason: "blocked by test" };
    return { decision: "allow" };
  });
  try {
    await srv.start();
    writeFenceHook(dir, { url: srv.url, token: srv.token, nodeBin: process.execPath }, realFS);
    const hooksJson = JSON.parse(readFileSync(join(dir, ".agents", "hooks.json"), "utf8"));
    assert.equal(hooksJson["ccmux-fence"].PreToolUse[0].matcher, "*");
    const hookScript = join(dir, ".agents", "ccmux-fence-hook.mjs");

    // Allowed tool call passes through with decision "allow".
    const okOut = await runHook(hookScript, { toolCall: { name: "read_file", args: { Path: "/repo/a.txt" } } });
    assert.deepEqual(okOut, { decision: "allow" });

    // Denied tool call returns decision "deny" with exact reason.
    const denyOut = await runHook(hookScript, { toolCall: { name: "edit_file", args: { Path: "/repo/a.txt" } } });
    assert.deepEqual(denyOut, { decision: "deny", reason: "blocked by test" });
    assert.equal(seen.length, 2);

    // Wrong token is rejected with 403 by the server.
    const badAuth = await fetch(srv.url, {
      method: "POST",
      headers: { "content-type": "application/json", authorization: "Bearer wrong" },
      body: "{}",
    });
    assert.equal(badAuth.status, 403);

    // When the server is closed, the hook script MUST fail closed (exit 0 + decision "deny").
    await srv.close();
    const parsed = await runHook(hookScript, { toolCall: { name: "edit_file", args: { Path: "/repo/a.txt" } } });
    assert.equal(parsed.decision, "deny");
    assert.match(parsed.reason, /fence check failed/);
  } finally {
    await srv.close();
    rmSync(dir, { recursive: true, force: true });
  }
});
