#!/usr/bin/env node
// ccmux-agy-serve: runs an Antigravity session over `agy acp` and serves
// runner.Protocol = 2 on its unix socket so ccmux supervises and streams it
// identically to claudeserve.
import { readFileSync, writeFileSync, renameSync, rmSync, mkdirSync, existsSync, readdirSync, statSync } from "node:fs";
import { execFile, execFileSync } from "node:child_process";
import { promisify } from "node:util";
import { homedir } from "node:os";
import { dirname, join } from "node:path";

const execFileAsync = async (bin, args, opts) => (await promisify(execFile)(bin, args, opts)).stdout;
import { createAgentServer } from "../claudeserve/routes.mjs";
import { loadState } from "../claudeserve/runnerstate.mjs";
import { MediaStore } from "../claudeserve/media.mjs";
import { parseAgyArgs } from "./agyargs.mjs";
import { ACPClient } from "./acpclient.mjs";
import { ACPTranscript, parseCodexModelsCache, parseModelsCLI, parseOpenCodeModelsCLI } from "./acptranslate.mjs";
import { AgyAgent } from "./agyagent.mjs";

function acpBin(o) {
  if (o.runtime === "opencode") return o.opencode || "opencode";
  if (o.runtime === "codex") return o.codexAcp || "codex-acp";
  return o.agy || "agy";
}

function acpArgs(o) {
  return o.runtime === "codex" ? [] : ["acp"];
}

const mediaFS = {
  mkdir: (dir) => mkdirSync(dir, { recursive: true, mode: 0o700 }),
  exists: existsSync,
  write: (path, bytes) => writeFileSync(path, bytes, { mode: 0o600 }),
  read: (path) => readFileSync(path),
};

const bridgeFS = {
  readFile: (p, enc) => readFileSync(p, enc),
  readBytes: (p) => readFileSync(p),
  writeFile: (p, bytes) => writeFileSync(p, bytes),
  mkdir: (d) => mkdirSync(d, { recursive: true, mode: 0o700 }),
  exists: existsSync,
  readdir: (d) => readdirSync(d, { withFileTypes: true }),
  stat: statSync,
  rm: (p) => rmSync(p, { recursive: true, force: true }),
};

function listen(server, o, ready) {
  if (!o.socket) return server.listen(o.port, "127.0.0.1", ready);
  mkdirSync(dirname(o.socket), { recursive: true, mode: 0o700 });
  rmSync(o.socket, { force: true });
  return server.listen(o.socket, ready);
}

async function cmdServe(o) {
  if (!o.port && !o.socket) throw new Error("--port or --socket is required");
  const agent = new AgyAgent(o, {
    writeFile: (p, t) => writeFileSync(p, t, { mode: 0o600 }),
    rename: renameSync,
    exit: (code) => process.exit(code),
    cwd: process.cwd(),
    env: process.env,
    readFile: readFileSync,
    fetch: globalThis.fetch,
    execFile: execFileAsync,
    mediaFS,
    bridgeFS,
    out: (s) => process.stdout.write(s),
    err: (s) => process.stderr.write(s),
  });
  await agent.preload();
  agent.recover();
  const server = createAgentServer(agent);
  const where = o.socket ? `socket ${o.socket}` : `chat on port ${o.port}`;
  listen(server, o, () => agent.log(`⚙ ${o.agent || "session"} · ${o.runtime || "antigravity"} · ${where}`));
  let ending = false;
  const end = () => {
    if (ending) return;
    ending = true;
    agent.shutdown().finally(() => process.exit(0));
  };
  process.on("SIGTERM", end);
  process.on("SIGINT", end);
}

// cmdExport returns a saved Antigravity conversation's messages, preferring the
// runner's cached .transcript.json before falling back to an offline ACP replay.
async function cmdExport(o) {
  const state = o.state ? loadState(o.state, readFileSync, () => {}) : null;
  const acpId = (state && state.acpSessionFor(o.session)) || o.session;
  if (!acpId) {
    process.stdout.write(JSON.stringify({ messages: [] }) + "\n");
    return;
  }
  const media = o.media ? new MediaStore(o.media, mediaFS, (w) => process.stderr.write(w + "\n")) : null;
  const transcript = new ACPTranscript(o.session, undefined, media);
  if (o.state) {
    try {
      const cached = JSON.parse(readFileSync(`${o.state}.transcript.json`, "utf8"));
      if (transcript.restore(cached, acpId)) {
        process.stdout.write(JSON.stringify({ messages: transcript.messages() }) + "\n");
        return;
      }
    } catch {
      // Cache missing or unreadable; fall back to ACP session/load below.
    }
  }
  const acp = new ACPClient({
    bin: acpBin(o),
    args: acpArgs(o),
    cwd: o.dir || process.cwd(),
    env: process.env,
    onUpdate: (params) => { if (params?.update) transcript.applyUpdate(params.update); },
    onStderr: () => {},
  });
  try {
    await acp.initialize();
    await acp.loadSession({ sessionId: acpId, cwd: o.dir || process.cwd(), mcpServers: [] });
    await acp.closeSession(acpId).catch(() => {});
  } catch (err) {
    // A brand-new conversation that never started an ACP session has no messages yet.
    if (!/not found|no such/i.test(String(err?.message || ""))) {
      throw err;
    }
  } finally {
    acp.close();
  }
  process.stdout.write(JSON.stringify({ messages: transcript.messages() }) + "\n");
}

async function cmdSessions(o) {
  const acp = new ACPClient({
    bin: acpBin(o),
    args: acpArgs(o),
    cwd: o.dir || process.cwd(),
    env: process.env,
    onStderr: () => {},
  });
  try {
    await acp.initialize();
    const res = await acp.listSessions({ cwd: o.dir || process.cwd() });
    const list = (res?.sessions || []).map((s) => ({
      id: s.sessionId,
      title: s.title || "",
      directory: s.cwd || o.dir || "",
      time: { created: Date.parse(s.updatedAt || "") || 0, updated: Date.parse(s.updatedAt || "") || 0 },
    }));
    process.stdout.write(JSON.stringify(list) + "\n");
  } finally {
    acp.close();
  }
}

function cmdModels(o) {
  if (o.runtime === "opencode") {
    const out = execFileSync(o.opencode || "opencode", ["models"], { encoding: "utf8", timeout: 15000 });
    process.stdout.write(JSON.stringify(parseOpenCodeModelsCLI(out)) + "\n");
    return;
  }
  if (o.runtime === "codex") {
    const cachePath = o.codexModelsCache || join(process.env.CODEX_HOME || join(homedir(), ".codex"), "models_cache.json");
    let raw = "";
    try {
      raw = readFileSync(cachePath, "utf8");
    } catch (err) {
      if (o.codexModelsCache || err?.code !== "ENOENT") {
        process.stderr.write(`codex models cache unreadable (${cachePath}): ${err?.message || err}\n`);
      }
    }
    const models = parseCodexModelsCache(raw, (w) => process.stderr.write(w + "\n"));
    process.stdout.write(JSON.stringify(models) + "\n");
    return;
  }
  const out = execFileSync(o.agy || "agy", ["models"], { encoding: "utf8", timeout: 15000 });
  process.stdout.write(JSON.stringify(parseModelsCLI(out)) + "\n");
}

async function main() {
  const [cmd, ...rest] = process.argv.slice(2);
  const o = parseAgyArgs(rest);
  switch (cmd) {
    case "serve": return cmdServe(o);
    case "sessions": return cmdSessions(o);
    case "export": return cmdExport(o);
    case "models": return cmdModels(o);
    default: throw new Error("usage: serve.mjs serve|sessions|export|models ...");
  }
}

main().catch((err) => {
  process.stderr.write((err && err.message ? err.message : String(err)) + "\n");
  process.exit(1);
});
