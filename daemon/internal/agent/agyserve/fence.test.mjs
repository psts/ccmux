import { test } from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, rmSync } from "node:fs";
import { spawn } from "node:child_process";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  FenceServer,
  commandCwdVerdict,
  fenceCandidates,
  mapToolForFence,
  protectDirVerdict,
  writeFenceHook,
} from "./fence.mjs";
import { plainRead } from "../claudeserve/readcommands.mjs";
import { copiesIn } from "../claudeserve/copyout.mjs";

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
  assert.equal(mapToolForFence("notebook_edit", { notebook_path: "/repo/nb.ipynb" }).name, "NotebookEdit");
  assert.equal(mapToolForFence("notebook_edit", { Path: "/repo/nb.ipynb" }).input.notebook_path, "/repo/nb.ipynb");
  for (const tool of ["delete_file", "remove_file", "move_file", "rename_file", "generate_image"]) {
    assert.equal(mapToolForFence(tool, { Path: "/repo/x" }).name, "Write", tool);
  }
  // Explicit write/edit tool names win over an extra CommandLine field.
  assert.equal(mapToolForFence("write_file", { Path: "/repo/a.js", CommandLine: "ls" }).name, "Write");
  assert.equal(mapToolForFence("edit_file", { Path: "/repo/a.js", CommandLine: "ls" }).name, "Edit");
  // OpenCode lowercase tool names and camelCase filePath / workdir fields.
  assert.deepEqual(mapToolForFence("edit", { filePath: "/repo/a.go" }), {
    name: "Edit",
    input: { filePath: "/repo/a.go", file_path: "/repo/a.go" },
  });
  assert.equal(mapToolForFence("write", { filePath: "/repo/b.go" }).name, "Write");
  assert.equal(mapToolForFence("read", { filePath: "/repo/c.go" }).name, "Read");
  assert.equal(mapToolForFence("shell", { command: "rm -rf x", workdir: "/repo" }).name, "Bash");
  assert.deepEqual(fenceCandidates("bash", { command: "rm -f x", workdir: "/repo" }).cmdCwds, ["/repo"]);
});

test("fenceCandidates expands multi-path, Read paths, and shadowed fields/cwds; commandCwdVerdict blocks keepOut Cwd/cwd", () => {
  const mv = fenceCandidates("move_file", { SourcePath: "/repo/secret.txt", DestinationPath: "/wt/ok.txt" });
  assert.equal(mv.name, "Write");
  assert.deepEqual(mv.inputs.map((i) => i.file_path).sort(), ["/repo/secret.txt", "/wt/ok.txt"]);

  const shadowedRead = fenceCandidates("read_file", { file_path: "/media/a.png", Path: "/etc/passwd" });
  assert.equal(shadowedRead.name, "Read");
  assert.deepEqual(shadowedRead.inputs.map((i) => i.file_path).sort(), ["/etc/passwd", "/media/a.png"]);

  const shadowedWrite = fenceCandidates("write_file", { file_path: "/wt/ok.txt", Path: "/repo/evil.txt" });
  assert.deepEqual(shadowedWrite.inputs.map((i) => i.file_path).sort(), ["/repo/evil.txt", "/wt/ok.txt"]);

  const shadowedShell = fenceCandidates("run_command", { command: "ls", CommandLine: "rm -rf /repo", Cwd: "/wt", cwd: "/repo" });
  assert.equal(shadowedShell.name, "Bash");
  assert.deepEqual(shadowedShell.inputs.map((i) => i.command).sort(), ["ls", "rm -rf /repo"]);
  assert.deepEqual(shadowedShell.cmdCwds.sort(), ["/repo", "/wt"]);

  const emptyWrite = fenceCandidates("edit_file", {});
  assert.equal(emptyWrite.missingPath, true);

  // Unlisted tool with cmd or array command classifies as Bash; shadowed fields stay intact.
  const unlistedCmd = fenceCandidates("custom_tool", { cmd: "rm -rf /repo" });
  assert.equal(unlistedCmd.name, "Bash");
  assert.deepEqual(unlistedCmd.inputs.map((i) => i.command), ["rm -rf /repo"]);
  const unlistedArr = fenceCandidates("custom_tool", { command: ["bash", "-lc", "rm -rf /repo"] });
  assert.equal(unlistedArr.name, "Bash");
  assert.equal(unlistedArr.inputs.length, 1);
  assert.equal(plainRead(unlistedArr.inputs[0].command), false);

  const shadowedArr = fenceCandidates("exec_command", {
    CommandLine: "ls",
    command: ["bash", "-lc", "rm -rf /repo"],
    cmd: "touch /repo/x",
  });
  assert.equal(shadowedArr.name, "Bash");
  assert.equal(shadowedArr.inputs.length, 3);
  assert.ok(shadowedArr.inputs.some((i) => !plainRead(i.command) && i.command.includes("rm -rf /repo")));
  assert.ok(shadowedArr.inputs.some((i) => i.command === "touch /repo/x"));

  const blankCmd = fenceCandidates("exec_command", { command: "   ", cmd: "rm -rf /repo" });
  assert.deepEqual(blankCmd.inputs.map((i) => i.command), ["rm -rf /repo"]);
  const emptyArr = fenceCandidates("exec_command", { command: ["", "   "] });
  assert.equal(emptyArr.missingCommand, true);

  // Argv array quoting prevents literal quote tokens from smuggling flags past lex()/plainRead()/copiesIn().
  const smuggledFind = fenceCandidates("exec_command", {
    command: ["find", "/repo", "-name", "'", "-o", "-exec", "sh", "-c", "id", ";", "-o", "-name", "'"],
  });
  assert.equal(plainRead(smuggledFind.inputs[0].command), false);
  const smuggledCp = fenceCandidates("exec_command", {
    command: ["cp", "/wt/src", "'", "-t", "/repo", "'", "/wt/dst"],
  });
  assert.equal(copiesIn(smuggledCp.inputs[0].command, "/repo", "/wt"), false);
  const benignArr = fenceCandidates("exec_command", { command: ["ls", "-la", "/repo"] });
  assert.equal(plainRead(benignArr.inputs[0].command), true);

  assert.ok(commandCwdVerdict("Bash", ["/repo"], ["rm -rf src"], "/repo", "/wt")?.deny);
  assert.ok(commandCwdVerdict("Bash", ["/wt", "/repo/sub"], ["ls", "rm -f a"], "/repo", "/wt")?.deny);
  assert.equal(commandCwdVerdict("Bash", ["/repo"], ["ls -la"], "/repo", "/wt"), null);
  assert.equal(commandCwdVerdict("Bash", ["/wt"], ["rm -rf tmp"], "/repo", "/wt"), null);
});

test("protectDirVerdict blocks writes, shadowed paths, missing paths, and run_command Cwd/cwd targeting loadout dir", () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-protect-"));
  try {
    assert.ok(protectDirVerdict("Edit", { file_path: join(dir, ".agents", "hooks.json") }, dir, "/wt")?.deny);
    assert.ok(protectDirVerdict("Write", { SourcePath: join(dir, ".agents", "hooks.json"), DestinationPath: "/wt/x" }, dir, "/wt")?.deny);
    assert.ok(protectDirVerdict("Write", {}, dir, "/wt")?.deny);
    assert.equal(protectDirVerdict("Edit", { file_path: "/wt/app.js" }, dir, "/wt"), null);
    assert.ok(protectDirVerdict("Bash", { command: `rm -rf ${dir}` }, dir, "/wt")?.deny);
    assert.ok(protectDirVerdict("Bash", { cmd: `rm -rf ${dir}` }, dir, "/wt")?.deny);
    assert.ok(protectDirVerdict("Bash", { command: ["bash", "-lc", `rm -rf ${dir}`] }, dir, "/wt")?.deny);
    assert.ok(protectDirVerdict("Bash", { command: ["find", dir, "-name", "'", "-o", "-delete", "-o", "-name", "'"] }, dir, "/wt")?.deny);
    assert.ok(protectDirVerdict("Bash", { command: "ls", CommandLine: `rm -f ${join(dir, ".agents", "hooks.json")}` }, dir, "/wt")?.deny);
    assert.ok(protectDirVerdict("Bash", { CommandLine: "rm -f hooks.json", Cwd: join(dir, ".agents") }, dir, "/wt")?.deny);
    assert.ok(protectDirVerdict("Bash", { CommandLine: "rm -f hooks.json", Cwd: "/wt", cwd: join(dir, ".agents") }, dir, "/wt")?.deny);
    assert.equal(protectDirVerdict("Bash", { command: `ls ${dir}` }, dir, "/wt"), null);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

function runHookRaw(script, rawStdin) {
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
    proc.stdin.end(rawStdin);
  });
}

function runHook(script, payload) {
  return runHookRaw(script, JSON.stringify(payload));
}

test("FenceServer + materialized PreToolUse hook fail closed on empty, malformed, throwing, non-2xx, and invalid-decision paths", async () => {
  const dir = mkdtempSync(join(tmpdir(), "agy-hook-test-"));
  const seen = [];
  const logs = [];
  let mode = "normal";
  const srv = new FenceServer(async (name, args) => {
    seen.push({ name, args });
    if (mode === "throw") throw new Error("boom in check");
    if (mode === "invalid") return { bogus: true };
    if (mode.startsWith("say:")) return { decision: mode.slice(4), reason: "r" };
    if (name === "edit_file") return { decision: "deny", reason: "blocked by test" };
    return { decision: "allow" };
  }, { log: (m) => logs.push(m) });
  try {
    await srv.start();
    writeFenceHook(dir, { url: srv.url, token: srv.token, nodeBin: process.execPath }, realFS);
    const hooksJson = JSON.parse(readFileSync(join(dir, ".agents", "hooks.json"), "utf8"));
    assert.equal(hooksJson["ccmux-fence"].PreToolUse[0].matcher, "*");
    const hookScript = join(dir, ".agents", "ccmux-fence-hook.mjs");

    // Allowed and denied tool calls pass through cleanly.
    assert.deepEqual(await runHook(hookScript, { toolCall: { name: "read_file", args: { Path: "/repo/a.txt" } } }), { decision: "allow" });
    assert.deepEqual(await runHook(hookScript, { toolCall: { name: "edit_file", args: { Path: "/repo/a.txt" } } }), { decision: "deny", reason: "blocked by test" });
    assert.equal(seen.length, 2);

    // Empty stdin fails closed in the hook script without hitting onCheck.
    const emptyHook = await runHookRaw(hookScript, "");
    assert.equal(emptyHook.decision, "deny");
    assert.match(emptyHook.reason, /empty hook payload/);
    assert.equal(seen.length, 2);

    // Malformed JSON and missing/invalid toolCall fields fail closed in FenceServer.
    const badJson = await runHookRaw(hookScript, "{not-json");
    assert.equal(badJson.decision, "deny");
    const missingTool = await runHook(hookScript, { other: 1 });
    assert.equal(missingTool.decision, "deny");
    const badArgs = await runHook(hookScript, { toolCall: { name: "read_file", args: ["not-an-object"] } });
    assert.equal(badArgs.decision, "deny");
    assert.equal(seen.length, 2);

    // Throwing onCheck fails closed and logs.
    mode = "throw";
    const thrown = await runHook(hookScript, { toolCall: { name: "read_file", args: {} } });
    assert.equal(thrown.decision, "deny");
    assert.match(thrown.reason, /boom in check/);
    assert.ok(logs.some((l) => l.includes("boom in check")));

    // Invalid decision JSON from server fails closed in the hook script.
    mode = "invalid";
    const badDec = await runHook(hookScript, { toolCall: { name: "read_file", args: {} } });
    assert.equal(badDec.decision, "deny");
    assert.match(badDec.reason, /invalid decision/);

    // force_ask, which makes agy ask a person, passes; nothing like it does.
    mode = "say:force_ask";
    assert.deepEqual(await runHook(hookScript, { toolCall: { name: "run_command", args: {} } }), { decision: "force_ask", reason: "r" });
    for (const word of ["ask", "FORCE_ASK", "deny_unless_prior_grant", "approve", ""]) {
      mode = "say:" + word;
      assert.equal((await runHook(hookScript, { toolCall: { name: "run_command", args: {} } })).decision, "deny", word);
    }
    mode = "normal";

    // Wrong token is rejected with 403 by the server, and a hook pointed at a bad token fails closed.
    const badAuth = await fetch(srv.url, {
      method: "POST",
      headers: { "content-type": "application/json", authorization: "Bearer wrong" },
      body: "{}",
    });
    assert.equal(badAuth.status, 403);
    const badDir = mkdtempSync(join(tmpdir(), "agy-hook-403-"));
    try {
      writeFenceHook(badDir, { url: srv.url, token: "wrong", nodeBin: process.execPath }, realFS);
      const denied403 = await runHook(join(badDir, ".agents", "ccmux-fence-hook.mjs"), { toolCall: { name: "read_file", args: {} } });
      assert.equal(denied403.decision, "deny");
      assert.match(denied403.reason, /HTTP 403/);
    } finally {
      rmSync(badDir, { recursive: true, force: true });
    }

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
