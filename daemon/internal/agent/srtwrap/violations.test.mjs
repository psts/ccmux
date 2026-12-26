import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import {
  createViolationLogger,
  parseViolationEvent,
  shouldIgnoreEvent,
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
