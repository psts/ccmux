import assert from "node:assert/strict";
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { EXIT_REFUSED, parseSelfCheckArgs, runSelfCheck } from "./selfcheck.mjs";

test("parseSelfCheckArgs parses flags and rejects unknown args", () => {
  assert.deepEqual(
    parseSelfCheckArgs(["--write-dir", "/w", "--write-dir", "/w2", "--ro-dir", "/r", "--hidden", "/h1", "--hidden", "/h2"]),
    { writeDirs: ["/w", "/w2"], readOnlyDir: "/r", hiddenPaths: ["/h1", "/h2"] },
  );
  assert.throws(() => parseSelfCheckArgs(["--bogus"]), /unknown/);
  assert.equal(EXIT_REFUSED, 97);
});

test("runSelfCheck passes when writeDir is writable, roDir refuses write, and hidden paths are empty/missing", () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-sc-"));
  const writeDir = join(dir, "work");
  const roDir = join(dir, "ro");
  const emptyHiddenDir = join(dir, "empty-hidden");
  const emptyHiddenFile = join(dir, "empty-file");
  mkdirSync(writeDir);
  mkdirSync(roDir);
  mkdirSync(emptyHiddenDir);
  writeFileSync(emptyHiddenFile, "");
  chmodSync(roDir, 0o555);
  try {
    const res = runSelfCheck({
      writeDirs: [writeDir],
      readOnlyDir: roDir,
      hiddenPaths: [emptyHiddenDir, emptyHiddenFile, join(dir, "does-not-exist")],
    });
    assert.deepEqual(res, { ok: true });
  } finally {
    chmodSync(roDir, 0o755);
    rmSync(dir, { recursive: true, force: true });
  }
});

test("runSelfCheck fails if roDir is writable or hidden path has content", () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-sc-fail-"));
  const writeDir = join(dir, "work");
  const writableRoDir = join(dir, "not-ro");
  const exposedDir = join(dir, "exposed-dir");
  const exposedFile = join(dir, "exposed-file");
  mkdirSync(writeDir);
  mkdirSync(writableRoDir);
  mkdirSync(exposedDir);
  writeFileSync(join(exposedDir, "id_rsa"), "secret");
  writeFileSync(exposedFile, "token");
  try {
    const roFail = runSelfCheck({ writeDirs: [writeDir], readOnlyDir: writableRoDir });
    assert.equal(roFail.ok, false);
    assert.match(roFail.error, /accepted a write/);

    const dirFail = runSelfCheck({ writeDirs: [writeDir], hiddenPaths: [exposedDir] });
    assert.equal(dirFail.ok, false);
    assert.match(dirFail.error, /readable and contains 1 entries/);

    const fileFail = runSelfCheck({ writeDirs: [writeDir], hiddenPaths: [exposedFile] });
    assert.equal(fileFail.ok, false);
    assert.match(fileFail.error, /readable \(5 bytes\)/);

    const sockFail = runSelfCheck(
      { hiddenPaths: ["/run/user/1000/bus"] },
      { lstatSync: () => ({ isSymbolicLink: () => false, isCharacterDevice: () => false, isSocket: () => true, isDirectory: () => false }) },
    );
    assert.equal(sockFail.ok, false);
    assert.match(sockFail.error, /exposed socket/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("runSelfCheck refuses when any one of the write dirs is not writable", () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-selfcheck-"));
  try {
    const missing = join(dir, "dropped");
    const res = runSelfCheck({ writeDirs: [dir, missing] });
    assert.equal(res.ok, false);
    assert.match(res.error, /dropped/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
