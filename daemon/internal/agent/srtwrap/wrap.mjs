import { spawn } from "node:child_process";
import { chmodSync, rmSync } from "node:fs";
import { constants as osConstants } from "node:os";
import { fileURLToPath } from "node:url";
import { SandboxManager } from "@anthropic-ai/sandbox-runtime";
import { buildDevMuxCommand, buildSandboxPrelude, buildSelfCheckCommand } from "./bridge.mjs";
import { chainFilters, createClaudeLoginFilter, readClaudeLogin } from "./claude.mjs";
import { buildRuntimeConfig, createAskCallback, loadSpec } from "./config.mjs";
import { startControlServer } from "./control.mjs";
import {
  createGitHubBasicAuthFilter,
  resolveHostGitHubToken,
  sanitizeChildEnv,
} from "./github.mjs";
import { createViolationLogger } from "./violations.mjs";

const SIGNALS = ["SIGINT", "SIGTERM", "SIGHUP"];

function parseCliArgs(argv) {
  let specPath;
  let cmdStart = -1;
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === "--") {
      cmdStart = i + 1;
      break;
    }
    if (argv[i] === "--spec" && argv[i + 1]) {
      specPath = argv[++i];
    } else {
      throw new Error(`unknown flag: ${argv[i]}`);
    }
  }
  const targetArgv = cmdStart === -1 ? [] : argv.slice(cmdStart);
  if (!specPath || targetArgv.length === 0) {
    throw new Error("usage: wrap.mjs --spec <sandbox.json> -- <cmd> [args...]");
  }
  return { specPath, targetArgv };
}

function exitCodeFromWait(code, signal) {
  if (typeof code === "number") return code;
  if (signal && osConstants.signals[signal]) return 128 + osConstants.signals[signal];
  return 1;
}

function spawnSandboxedChild(argv, env) {
  return new Promise((resolve, reject) => {
    const child = spawn(argv[0], argv.slice(1), { stdio: "inherit", env });
    const handlers = SIGNALS.map((sig) => {
      const fn = () => {
        try {
          child.kill(sig);
        } catch {
          // child already gone
        }
      };
      process.on(sig, fn);
      return [sig, fn];
    });
    const cleanup = () => {
      for (const [sig, fn] of handlers) process.off(sig, fn);
    };
    child.once("error", (err) => {
      cleanup();
      reject(err);
    });
    child.once("exit", (code, signal) => {
      cleanup();
      resolve(exitCodeFromWait(code, signal));
    });
  });
}

function buildTargetPrelude(spec, targetArgv, gitAskPass = null) {
  const selfCheckPath = fileURLToPath(new URL("./selfcheck.mjs", import.meta.url));
  const selfCheckCmd = buildSelfCheckCommand(spec, {
    nodePath: process.execPath,
    selfCheckPath,
  });
  const devMuxPath = fileURLToPath(new URL("./devmux.mjs", import.meta.url));
  const devMuxCmd = buildDevMuxCommand(spec, {
    nodePath: process.execPath,
    devMuxPath,
  });
  return buildSandboxPrelude({
    ports: spec.allowedLoopbackPorts,
    portMaps: spec.loopbackPortMaps,
    targetArgv,
    selfCheckCmd,
    devMuxCmd,
    devMuxSocket: spec.devMuxSocket,
    gitAskPass,
    socatPath: spec.socatPath,
  });
}

// prepareLogins readies what the wrapper adds to requests on their way out:
// the GitHub token behind its mask, and the person's Claude login on the
// Artifact addresses. Both stay in this process, outside the sandbox.
function prepareLogins(spec) {
  const githubToken = spec.githubPush ? resolveHostGitHubToken() : null;
  const claude = spec.claudeLoginFile
    ? createClaudeLoginFilter({ readLogin: () => readClaudeLogin(spec.claudeLoginFile) })
    : null;
  if (!githubToken) return { githubToken, gitAskPass: null, filterRequest: chainFilters([claude]) };
  process.env.GITHUB_TOKEN = githubToken;
  const github = createGitHubBasicAuthFilter({
    lookupReal: (s) => SandboxManager.getSentinelRegistry().lookupReal(s),
    expectedReal: githubToken,
  });
  const gitAskPass = fileURLToPath(new URL("./git-askpass.sh", import.meta.url));
  try {
    chmodSync(gitAskPass, 0o755);
  } catch {
    // best effort if read-only; EnsureSrtWrap ships it 0755
  }
  return { githubToken, gitAskPass, filterRequest: chainFilters([claude, github]) };
}

async function main() {
  const { specPath, targetArgv } = parseCliArgs(process.argv.slice(2));
  const spec = loadSpec(specPath);
  const { githubToken, gitAskPass, filterRequest } = prepareLogins(spec);
  const runtimeConfig = buildRuntimeConfig(spec, {
    githubTokenAvailable: Boolean(githubToken),
    filterRequest,
  });
  const askCallback = createAskCallback(spec);
  const enableLogMonitor = Boolean(spec.violationLog);

  let unsubscribeViolations = () => {};
  let controlServer = null;
  let initialized = false;

  try {
    const logger = spec.violationLog
      ? createViolationLogger({
          logPath: spec.violationLog,
          ignoreViolations: runtimeConfig.ignoreViolations,
        })
      : null;

    await SandboxManager.initialize(runtimeConfig, askCallback, enableLogMonitor);
    initialized = true;

    if (logger) {
      unsubscribeViolations = logger.attachToStore(SandboxManager.getSandboxViolationStore());
      // Allow the async Linux observe socket server.listen() to finish before wrap.
      await new Promise((r) => setTimeout(r, 25));
    }

    if (spec.controlSocket) {
      controlServer = await startControlServer({
        socketPath: spec.controlSocket,
        getConfig: () => SandboxManager.getConfig(),
        updateConfig: (next) => SandboxManager.updateConfig(next),
      });
    }

    const prelude = buildTargetPrelude(spec, targetArgv, gitAskPass);
    const { argv, env } = await SandboxManager.wrapWithSandboxArgv(prelude);
    // Strip the raw host token from process.env and bwrap's own parent env now
    // that srt has registered the sentinel in memory and baked --setenv into argv.
    delete process.env.GITHUB_TOKEN;
    delete process.env.GH_TOKEN;
    process.exitCode = await spawnSandboxedChild(argv, sanitizeChildEnv(env, { allowSSHAgent: spec.allowSSHAgent }));
  } finally {
    delete process.env.GITHUB_TOKEN;
    delete process.env.GH_TOKEN;
    try {
      unsubscribeViolations();
    } catch (err) {
      console.error(`srtwrap: violation unsubscribe failed: ${err.message}`);
    }
    if (controlServer) {
      await controlServer.close().catch((err) => {
        console.error(`srtwrap: control server close failed: ${err.message}`);
      });
    }
    if (spec.devMuxSocket) {
      try {
        rmSync(spec.devMuxSocket, { force: true });
      } catch (err) {
        console.error(`srtwrap: dev-mux socket cleanup failed: ${err.message}`);
      }
    }
    if (initialized) {
      try {
        SandboxManager.cleanupAfterCommand();
      } catch (err) {
        console.error(`srtwrap: cleanupAfterCommand failed: ${err.message}`);
      }
      await SandboxManager.reset().catch((err) => {
        console.error(`srtwrap: SandboxManager.reset failed: ${err.message}`);
      });
    }
  }
}

main().catch((err) => {
  console.error(`srtwrap: ${err.message}`);
  process.exit(1);
});
