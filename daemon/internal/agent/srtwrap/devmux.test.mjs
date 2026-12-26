import assert from "node:assert/strict";
import { mkdtempSync, rmSync, statSync } from "node:fs";
import { createServer as createHttpServer } from "node:http";
import { createConnection, createServer as createTcpServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { parseDevMuxArgs, parsePortHeader, startDevMuxServer } from "./devmux.mjs";

function listenServer(server, port = 0, host = "127.0.0.1") {
  return new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(port, host, () => resolve(server.address().port));
  });
}

function closeServer(server) {
  return new Promise((resolve) => server.close(() => resolve()));
}

function sendAndReadAll(socketPath, payloads) {
  return new Promise((resolve, reject) => {
    const conn = createConnection(socketPath);
    const chunks = [];
    conn.on("data", (c) => chunks.push(c));
    conn.on("error", reject);
    conn.on("close", () => resolve(Buffer.concat(chunks)));
    conn.on("connect", async () => {
      for (const p of payloads) {
        conn.write(p);
        if (payloads.length > 1) {
          await new Promise((r) => setTimeout(r, 10));
        }
      }
    });
  });
}

test("parsePortHeader accepts valid 1..65535 ports and rejects malformed input", () => {
  assert.equal(parsePortHeader("1"), 1);
  assert.equal(parsePortHeader("80"), 80);
  assert.equal(parsePortHeader("3000"), 3000);
  assert.equal(parsePortHeader("65535"), 65535);
  for (const bad of ["", "0", "080", "-1", "65536", "99999", "3000 ", " 3000", "3000\r", "abc", "3000/foo"]) {
    assert.equal(parsePortHeader(bad), null, `expected ${JSON.stringify(bad)} to be rejected`);
  }
});

test("parseDevMuxArgs validates --socket flag", () => {
  assert.deepEqual(parseDevMuxArgs(["--socket", "/tmp/dev-mux.sock"]), { socketPath: "/tmp/dev-mux.sock" });
  assert.throws(() => parseDevMuxArgs([]), /usage/);
  assert.throws(() => parseDevMuxArgs(["--bad"]), /unknown/);
});

test("devmux relays HTTP requests (coalesced and split headers) and enforces mode 0600", async () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-devmux-"));
  const socketPath = join(dir, "dev-mux.sock");
  const httpSrv = createHttpServer((req, res) => {
    res.writeHead(200, { "Content-Type": "text/plain", Connection: "close" });
    res.end(`ok:${req.method}:${req.url}:${req.headers.host}`);
  });
  const port = await listenServer(httpSrv);
  const mux = await startDevMuxServer({ socketPath });

  try {
    assert.equal(statSync(socketPath).mode & 0o777, 0o600, "dev-mux.sock must be mode 0600");

    // Coalesced header + HTTP request in a single write.
    const coalesced = await sendAndReadAll(socketPath, [
      `${port}\nGET /coalesced HTTP/1.1\r\nHost: app.dev.test\r\nConnection: close\r\n\r\n`,
    ]);
    assert.match(coalesced.toString("utf8"), /200 OK/);
    assert.match(coalesced.toString("utf8"), /ok:GET:\/coalesced:app\.dev\.test/);

    // Header split across multiple chunks.
    const portStr = String(port);
    const split = await sendAndReadAll(socketPath, [
      portStr.slice(0, 2),
      `${portStr.slice(2)}\n`,
      "GET /split HTTP/1.1\r\nHost: split.dev.test\r\nConnection: close\r\n\r\n",
    ]);
    assert.match(split.toString("utf8"), /ok:GET:\/split:split\.dev\.test/);
  } finally {
    await mux.close();
    await closeServer(httpSrv);
    rmSync(dir, { recursive: true, force: true });
  }
});

test("devmux relays bidirectional binary / WebSocket-style frames cleanly", async () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-devmux-ws-"));
  const socketPath = join(dir, "dev-mux.sock");
  const echoSrv = createTcpServer((sock) => {
    sock.on("data", (d) => sock.write(Buffer.concat([Buffer.from("echo:"), d])));
  });
  const port = await listenServer(echoSrv);
  const mux = await startDevMuxServer({ socketPath });

  try {
    const reply = await new Promise((resolve, reject) => {
      const conn = createConnection(socketPath);
      conn.on("error", reject);
      conn.once("data", (d) => {
        conn.end();
        resolve(d);
      });
      conn.on("connect", () => {
        conn.write(Buffer.concat([Buffer.from(`${port}\n`), Buffer.from([0x00, 0xff, 0x41])]));
      });
    });
    assert.deepEqual(reply, Buffer.concat([Buffer.from("echo:"), Buffer.from([0x00, 0xff, 0x41])]));
  } finally {
    await mux.close();
    await closeServer(echoSrv);
    rmSync(dir, { recursive: true, force: true });
  }
});

test("devmux closes cleanly without error leak on bad headers, oversized headers, and closed ports", async () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-devmux-bad-"));
  const socketPath = join(dir, "dev-mux.sock");
  // Grab an unused port.
  const tmpSrv = createTcpServer();
  const closedPort = await listenServer(tmpSrv);
  await closeServer(tmpSrv);

  const mux = await startDevMuxServer({ socketPath, headerTimeoutMs: 150 });
  try {
    for (const bad of [
      "0\n",
      "65536\n",
      "notaport\n",
      "1234567890123456\n",
      "12345678901234567890",
      `${closedPort}\n`,
    ]) {
      const out = await sendAndReadAll(socketPath, [bad]);
      assert.equal(out.length, 0, `expected zero bytes leaked for ${JSON.stringify(bad)}, got ${out.toString()}`);
    }

    // Idle client that never sends a newline is closed after headerTimeoutMs.
    const idleOut = await sendAndReadAll(socketPath, ["30"]);
    assert.equal(idleOut.length, 0);
  } finally {
    await mux.close();
    rmSync(dir, { recursive: true, force: true });
  }
});
