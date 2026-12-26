import assert from "node:assert/strict";
import {
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  symlinkSync,
  unlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import {
  createViolationLogger,
  parseViolationEvent,
  shouldIgnoreEvent,
  trimLogFile,
} from "./violations.mjs";

test("parseViolationEvent classifies network and write violations", () => {
  const ts = new Date("2026-12-26T12:00:00.000Z");

  const net = parseViolationEvent({
    line: "deny network-outbound 127.0.0.1:5432 (private or local address blocked)",
    timestamp: ts,
  });
  assert.deepEqual(net, {
    at: "2026-12-26T12:00:00.000Z",
    kind: "network",
    target: "127.0.0.1:5432",
    reason: "private or local address blocked",
  });

  const write = parseViolationEvent({
    line: "deny openat /home/user/.bashrc",
    timestamp: ts,
  });
  assert.deepEqual(write, {
    at: "2026-12-26T12:00:00.000Z",
    kind: "write",
    target: "/home/user/.bashrc",
    reason: "write blocked (openat)",
  });

  const http = parseViolationEvent({
    line: "deny http-request GET https://example.com/secret (denied by policy)",
    timestamp: ts,
  });
  assert.deepEqual(http, {
    at: "2026-12-26T12:00:00.000Z",
    kind: "network",
    target: "GET https://example.com/secret",
    reason: "denied by policy",
  });
});

test("shouldIgnoreEvent filters wildcard and command-scoped ignoreViolations", () => {
  const rules = {
    "*": [".claude.json"],
    "npm test": ["/tmp/noise"],
  };
  const ev1 = parseViolationEvent({ line: "deny openat /home/u/.claude.json" });
  assert.equal(shouldIgnoreEvent(ev1, "deny openat /home/u/.claude.json", "claude", rules), true);

  const ev2 = parseViolationEvent({ line: "deny openat /tmp/noise/a" });
  assert.equal(shouldIgnoreEvent(ev2, "deny openat /tmp/noise/a", "npm test", rules), true);
  assert.equal(shouldIgnoreEvent(ev2, "deny openat /tmp/noise/a", "node app.js", rules), false);
});

test("createViolationLogger writes 0600 JSONL, respects ignoreViolations, caps size, and tracks store cursor", () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-viol-"));
  try {
    const logPath = join(dir, "sub", "violations.jsonl");
    const logger = createViolationLogger({
      logPath,
      ignoreViolations: { "*": [".claude.json"] },
      maxLines: 6,
    });
    assert.equal(statSync(logPath).mode & 0o777, 0o600);

    // Fake SandboxViolationStore with maxSize=4 to verify totalCount cursor works past ring wrap.
    const listeners = new Set();
    let list = [];
    let total = 0;
    const store = {
      getTotalCount: () => total,
      subscribe(fn) {
        listeners.add(fn);
        fn([...list]);
        return () => listeners.delete(fn);
      },
      push(v) {
        list.push(v);
        total++;
        if (list.length > 4) list = list.slice(-4);
        for (const fn of listeners) fn([...list]);
      },
    };

    const unsub = logger.attachToStore(store);
    store.push({ line: "deny openat /home/u/.claude.json", timestamp: new Date() }); // ignored
    for (let i = 1; i <= 8; i++) {
      store.push({ line: `deny network-outbound 127.0.0.1:${5400 + i} (blocked)`, timestamp: new Date() });
    }
    unsub();
    store.push({ line: "deny network-outbound 127.0.0.1:9999 (after unsub)", timestamp: new Date() });

    const lines = readFileSync(logPath, "utf8").trim().split("\n").map((l) => JSON.parse(l));
    assert.ok(lines.length <= 6, `expected trimmed <= 6 lines, got ${lines.length}`);
    assert.equal(lines[lines.length - 1].target, "127.0.0.1:5408");
    assert.ok(!lines.some((e) => e.target.includes(".claude.json")));
    assert.equal(statSync(logPath).mode & 0o777, 0o600);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("createViolationLogger refuses symlinks (O_NOFOLLOW) and trims by maxBytes", () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-viol-sec-"));
  try {
    const target = join(dir, "host-secret.txt");
    writeFileSync(target, "keep-me\n");
    const linkPath = join(dir, "violations.jsonl");
    symlinkSync(target, linkPath);
    assert.throws(() => createViolationLogger({ logPath: linkPath }), /ELOOP|symlink/i);
    assert.equal(readFileSync(target, "utf8"), "keep-me\n");

    const cappedPath = join(dir, "capped.jsonl");
    const logger = createViolationLogger({ logPath: cappedPath, maxLines: 500, maxBytes: 400 });
    for (let i = 0; i < 12; i++) {
      logger.record({ line: `deny network-outbound ${"a".repeat(60)}-${i}.example:443 (blocked)`, timestamp: new Date() });
    }
    const size = statSync(cappedPath).size;
    assert.ok(size <= 400, `expected trimmed bytes <= 400, got ${size}`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("createViolationLogger rejects runtime symlink swap without touching target", () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-viol-swap-"));
  try {
    const logPath = join(dir, "violations.jsonl");
    const secret = join(dir, "secret.txt");
    writeFileSync(secret, "untouched\n");

    const logger = createViolationLogger({ logPath });
    assert.equal(logger.record({ line: "deny network-outbound 127.0.0.1:5432 (blocked)", timestamp: new Date() }), true);

    // Swap logPath to a symlink after startup.
    unlinkSync(logPath);
    symlinkSync(secret, logPath);

    assert.equal(logger.record({ line: "deny network-outbound 127.0.0.1:6379 (blocked)", timestamp: new Date() }), false);
    assert.equal(readFileSync(secret, "utf8"), "untouched\n");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("createViolationLogger trims at maxBytes boundary and trimLogFile leaves no orphan tmp file on error", () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-viol-trim-"));
  try {
    const logPath = join(dir, "boundary.jsonl");
    const event = { line: `deny network-outbound ${"b".repeat(40)}.example:443 (blocked)`, timestamp: new Date("2026-12-26T00:00:00Z") };
    const oneSize = Buffer.byteLength(JSON.stringify(parseViolationEvent(event)) + "\n", "utf8");
    const maxBytes = oneSize * 3;
    const logger = createViolationLogger({ logPath, maxLines: 500, maxBytes });

    // Exactly at boundary (3 records == maxBytes): no trim yet.
    for (let i = 0; i < 3; i++) assert.equal(logger.record(event), true);
    assert.equal(readFileSync(logPath, "utf8").trim().split("\n").length, 3);

    // 4th record crosses maxBytes -> trimmed down to <= maxBytes/2 (at least 1 line kept).
    assert.equal(logger.record(event), true);
    const afterLines = readFileSync(logPath, "utf8").trim().split("\n");
    assert.ok(afterLines.length < 4, `expected trim after crossing maxBytes, got ${afterLines.length}`);
    assert.ok(statSync(logPath).size <= maxBytes);

    // Error during renameSync cleans up the random tmp file.
    assert.throws(
      () => trimLogFile(logPath, 1, 1024, { renameSync: () => { throw new Error("EXDEV"); } }),
      /EXDEV/,
    );
    const leftovers = readdirSync(dir).filter((f) => f.includes(".tmp."));
    assert.deepEqual(leftovers, [], `orphan tmp files left behind: ${leftovers}`);

    // Error during writeFileSync also cleans up the random tmp file.
    assert.throws(
      () => trimLogFile(logPath, 1, 1024, { writeFileSync: () => { throw new Error("ENOSPC"); } }),
      /ENOSPC/,
    );
    const leftovers2 = readdirSync(dir).filter((f) => f.includes(".tmp."));
    assert.deepEqual(leftovers2, [], `orphan tmp files left behind after write error: ${leftovers2}`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
