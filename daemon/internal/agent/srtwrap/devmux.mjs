import { chmodSync, mkdirSync, rmSync } from "node:fs";
import { createConnection, createServer } from "node:net";
import { dirname } from "node:path";
import { pathToFileURL } from "node:url";

// Maximum header line length in bytes including the trailing '\n'.
// Valid ports are at most 5 ASCII digits ("65535\n" = 6 bytes).
export const MAX_HEADER_BYTES = 16;

const DEFAULT_HEADER_TIMEOUT_MS = 5000;
const NEWLINE_BYTE = 0x0a;

export function parseDevMuxArgs(argv) {
  let socketPath;
  for (let i = 0; i < argv.length; i++) {
    if (argv[i] === "--socket" && argv[i + 1]) {
      socketPath = argv[++i];
    } else {
      throw new Error(`unknown devmux argument: ${argv[i]}`);
    }
  }
  if (!socketPath) {
    throw new Error("usage: devmux.mjs --socket <path>");
  }
  return { socketPath };
}

export function parsePortHeader(raw) {
  if (typeof raw !== "string" || !/^[1-9][0-9]{0,4}$/.test(raw)) {
    return null;
  }
  const port = Number(raw);
  return port >= 1 && port <= 65535 ? port : null;
}

function relayConnection(client, { targetHost, headerTimeoutMs, sockets }) {
  let headerBuf = Buffer.alloc(0);
  let settled = false;
  let upstream = null;

  const timer = setTimeout(() => {
    if (!settled) {
      settled = true;
      client.destroy();
    }
  }, headerTimeoutMs);
  timer.unref?.();

  const clearTimer = () => clearTimeout(timer);

  const fail = () => {
    settled = true;
    clearTimer();
    client.off("data", onData);
    client.destroy();
    if (upstream && !upstream.destroyed) upstream.destroy();
  };

  const connectUpstream = (port, remainder) => {
    settled = true;
    clearTimer();
    client.off("data", onData);
    client.pause();

    upstream = createConnection({ host: targetHost, port });
    sockets.add(upstream);
    upstream.on("close", () => sockets.delete(upstream));
    upstream.on("error", () => {
      if (!client.destroyed) client.destroy();
    });
    upstream.once("connect", () => {
      if (client.destroyed) {
        upstream.destroy();
        return;
      }
      if (remainder.length > 0) {
        upstream.write(remainder);
      }
      client.pipe(upstream);
      upstream.pipe(client);
      client.resume();
    });
  };

  const onData = (chunk) => {
    if (settled) return;
    headerBuf = headerBuf.length === 0 ? chunk : Buffer.concat([headerBuf, chunk]);
    const nl = headerBuf.indexOf(NEWLINE_BYTE);
    if (nl === -1) {
      if (headerBuf.length >= MAX_HEADER_BYTES) fail();
      return;
    }
    if (nl >= MAX_HEADER_BYTES) {
      fail();
      return;
    }
    const port = parsePortHeader(headerBuf.subarray(0, nl).toString("ascii"));
    if (port === null) {
      fail();
      return;
    }
    connectUpstream(port, headerBuf.subarray(nl + 1));
  };

  client.on("data", onData);
  client.on("error", () => {
    clearTimer();
    if (upstream && !upstream.destroyed) upstream.destroy();
  });
  client.on("close", () => {
    clearTimer();
    if (upstream && !upstream.destroyed && upstream.connecting) {
      upstream.destroy();
    }
  });
}

export async function startDevMuxServer({
  socketPath,
  targetHost = "127.0.0.1",
  headerTimeoutMs = DEFAULT_HEADER_TIMEOUT_MS,
}) {
  mkdirSync(dirname(socketPath), { recursive: true, mode: 0o700 });
  rmSync(socketPath, { force: true });
  const sockets = new Set();
  const server = createServer((client) => {
    sockets.add(client);
    client.on("close", () => sockets.delete(client));
    relayConnection(client, { targetHost, headerTimeoutMs, sockets });
  });
  await new Promise((resolve, reject) => {
    const onListenErr = (err) => reject(err);
    server.once("error", onListenErr);
    server.listen(socketPath, () => {
      server.off("error", onListenErr);
      try {
        chmodSync(socketPath, 0o600);
      } catch (err) {
        server.close(() => rmSync(socketPath, { force: true }));
        reject(err);
        return;
      }
      server.on("error", (err) => {
        console.error(`srtwrap devmux server error on ${socketPath}: ${err.message}`);
      });
      resolve();
    });
  });
  return {
    server,
    socketPath,
    close: () =>
      new Promise((resolve) => {
        for (const s of sockets) s.destroy();
        server.close(() => {
          rmSync(socketPath, { force: true });
          resolve();
        });
      }),
  };
}

function isDirectRun() {
  return Boolean(process.argv[1]) && import.meta.url === pathToFileURL(process.argv[1]).href;
}

if (isDirectRun()) {
  const { socketPath } = parseDevMuxArgs(process.argv.slice(2));
  const srv = await startDevMuxServer({ socketPath });
  let closing = false;
  const shutdown = () => {
    if (closing) return;
    closing = true;
    srv.close().finally(() => process.exit(0));
  };
  for (const sig of ["SIGINT", "SIGTERM", "SIGHUP"]) {
    process.on(sig, shutdown);
  }
}
