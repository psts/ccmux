// JSON-RPC 2.0 client for `agy acp` over stdio.
// Injectable spawn so unit tests drive it without spawning a real CLI.
import { spawn as nodeSpawn } from "node:child_process";
import { createInterface } from "node:readline";

const DEFAULT_TIMEOUT_MS = 120000;

export class ACPClient {
  constructor(opts = {}) {
    this.bin = opts.bin || "agy";
    this.args = opts.args || ["acp"];
    this.cwd = opts.cwd || process.cwd();
    this.env = opts.env || process.env;
    this.spawn = opts.spawn || nodeSpawn;
    this.onUpdate = opts.onUpdate || (() => {});
    this.onRequest = opts.onRequest || null;
    this.onStderr = opts.onStderr || (() => {});
    this.onExit = opts.onExit || (() => {});
    this.proc = null;
    this.nextId = 1;
    this.pending = new Map();
    this.closed = false;
  }

  start() {
    if (this.proc) return;
    const proc = this.spawn(this.bin, this.args, {
      cwd: this.cwd,
      env: this.env,
      stdio: ["pipe", "pipe", "pipe"],
    });
    this.proc = proc;
    if (proc.stdin) proc.stdin.on("error", () => {});
    const rl = createInterface({ input: proc.stdout, crlfDelay: Infinity });
    rl.on("line", (line) => this.handleLine(line));
    if (proc.stderr) {
      proc.stderr.setEncoding("utf8");
      proc.stderr.on("data", (chunk) => this.onStderr(chunk));
    }
    proc.on("error", (err) => {
      this.proc = null;
      this.failAll(err);
    });
    proc.on("exit", (code, signal) => {
      const err = new Error(`agy acp exited (code=${code}, signal=${signal || "none"})`);
      this.proc = null;
      this.failAll(err);
      if (!this.closed) this.onExit(code, signal, err);
    });
  }

  // pid is the agy process, or 0 while none runs.
  pid() {
    return this.proc && this.proc.pid ? this.proc.pid : 0;
  }

  failAll(err) {
    for (const [, p] of this.pending) {
      if (p.timer) clearTimeout(p.timer);
      p.reject(err);
    }
    this.pending.clear();
  }

  sendRaw(obj) {
    if (!this.proc || !this.proc.stdin || this.proc.stdin.destroyed) {
      throw new Error("agy acp process is not running");
    }
    this.proc.stdin.write(JSON.stringify(obj) + "\n");
  }

  request(method, params, timeoutMs = DEFAULT_TIMEOUT_MS) {
    this.start();
    const id = this.nextId++;
    return new Promise((resolve, reject) => {
      const timer = timeoutMs > 0
        ? setTimeout(() => {
            this.pending.delete(id);
            reject(new Error(`ACP request ${method} timed out after ${timeoutMs}ms`));
          }, timeoutMs)
        : null;
      this.pending.set(id, { resolve, reject, timer });
      try {
        this.sendRaw({ jsonrpc: "2.0", id, method, params });
      } catch (err) {
        if (timer) clearTimeout(timer);
        this.pending.delete(id);
        reject(err);
      }
    });
  }

  notify(method, params) {
    this.start();
    this.sendRaw({ jsonrpc: "2.0", method, params });
  }

  handleLine(line) {
    const trimmed = String(line || "").trim();
    if (!trimmed) return;
    let msg;
    try {
      msg = JSON.parse(trimmed);
    } catch {
      this.onStderr(trimmed + "\n");
      return;
    }
    // Response to one of our outgoing requests.
    if (msg.id !== undefined && !msg.method) {
      const p = this.pending.get(msg.id);
      if (!p) return;
      this.pending.delete(msg.id);
      if (p.timer) clearTimeout(p.timer);
      if (msg.error) {
        const e = new Error(msg.error.message || JSON.stringify(msg.error));
        e.code = msg.error.code;
        e.data = msg.error.data;
        p.reject(e);
      } else {
        p.resolve(msg.result);
      }
      return;
    }
    // Incoming server->client request (e.g. session/request_permission).
    if (msg.id !== undefined && msg.method) {
      this.handleIncomingRequest(msg);
      return;
    }
    // Incoming server->client notification (e.g. session/update).
    if (msg.method === "session/update" && msg.params) {
      this.onUpdate(msg.params);
    }
  }

  async handleIncomingRequest(msg) {
    try {
      if (!this.onRequest) throw new Error("unhandled ACP request: " + msg.method);
      const result = await this.onRequest(msg.method, msg.params || {});
      this.sendRaw({ jsonrpc: "2.0", id: msg.id, result: result === undefined ? {} : result });
    } catch (err) {
      try {
        this.sendRaw({
          jsonrpc: "2.0",
          id: msg.id,
          error: { code: -32000, message: err && err.message ? err.message : String(err) },
        });
      } catch {
        // Process already gone.
      }
    }
  }

  // initialize declares form elicitation: without it agy's ask_question
  // falls back to a plain-text list of options (seen live, agy 1.5.25);
  // with it agy sends elicitation/create, which ccmux shows as a card.
  initialize() {
    return this.request("initialize", {
      protocolVersion: 1,
      clientCapabilities: { elicitation: { form: {} } },
      clientInfo: { name: "ccmux", version: "1.0" },
    }, 30000);
  }

  newSession(params) {
    return this.request("session/new", params, 60000);
  }

  loadSession(params) {
    return this.request("session/load", params, 60000);
  }

  resumeSession(params) {
    return this.request("session/resume", params, 60000);
  }

  forkSession(params) {
    return this.request("session/fork", params, 60000);
  }

  listSessions(params) {
    return this.request("session/list", params || {}, 30000);
  }

  closeSession(sessionId) {
    return this.request("session/close", { sessionId }, 10000);
  }

  // Prompts can run arbitrarily long while the agent thinks and runs tools.
  prompt(sessionId, promptBlocks) {
    return this.request("session/prompt", { sessionId, prompt: promptBlocks }, 0);
  }

  // ACP session/cancel is a JSON-RPC notification (no id, no response).
  cancel(sessionId) {
    this.notify("session/cancel", { sessionId });
    return Promise.resolve();
  }

  setConfigOption(sessionId, configId, value) {
    return this.request("session/set_config_option", { sessionId, configId, value }, 15000);
  }

  setMode(sessionId, modeId) {
    return this.request("session/set_mode", { sessionId, modeId }, 15000);
  }

  close() {
    this.closed = true;
    const p = this.proc;
    this.proc = null;
    if (p) {
      try { p.stdin.end(); } catch {}
      try { p.kill("SIGTERM"); } catch {}
    }
    this.failAll(new Error("ACP client closed"));
  }
}
