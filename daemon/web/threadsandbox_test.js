// node --test threadsandbox_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const SB = require("./threadsandbox.js");

test("menuLabel shows fetched mode and never guesses on missing or failed reads", () => {
  assert.equal(SB.menuLabel(undefined), "Sandbox: …");
  assert.equal(SB.menuLabel(null), "Sandbox: unknown");
  assert.equal(SB.menuLabel({}), "Sandbox: unknown");
  assert.equal(SB.menuLabel({ policy: { mode: "bogus" } }), "Sandbox: unknown");
  assert.equal(SB.menuLabel({ policy: { mode: "standard" } }), "Sandbox: standard");
  assert.equal(SB.menuLabel({ policy: { mode: "standard", sshOptIn: "" } }), "Sandbox: standard");
  assert.equal(SB.menuLabel({ policy: { mode: "standard", sshOptIn: "agent" } }), "Sandbox: standard · SSH agent");
  assert.equal(SB.menuLabel({ policy: { mode: "standard", sshOptIn: "readonly" } }), "Sandbox: standard · SSH ~/.ssh (ro)");
  assert.equal(SB.menuLabel({ policy: { mode: "strict", sshOptIn: "agent" } }), "Sandbox: strict");
  assert.equal(SB.menuLabel({ policy: { mode: "off", sshOptIn: "readonly" } }), "Sandbox: off");
});

test("validators accept clean folders, ports, and hosts and reject bad inputs", () => {
  assert.deepEqual(SB.validateFolder(" /opt/cache "), { value: "/opt/cache" });
  assert.ok(SB.validateFolder("relative/dir").error);
  assert.ok(SB.validateFolder("").error);
  assert.ok(SB.validateFolder("/a\nb").error);

  assert.deepEqual(SB.validatePort("5432"), { value: 5432 });
  assert.ok(SB.validatePort("0").error);
  assert.ok(SB.validatePort("65536").error);
  assert.ok(SB.validatePort("abc").error);

  assert.deepEqual(SB.validateHost("API.Example.com:8443"), { value: "api.example.com:8443" });
  assert.deepEqual(SB.validateHost("*.corp.internal"), { value: "*.corp.internal" });
  assert.deepEqual(SB.validateHost("127.0.0.1:5432"), { value: "127.0.0.1:5432" });
  assert.deepEqual(SB.validateHost("[::1]:8080"), { value: "[::1]:8080" });
  assert.ok(SB.validateHost("http://example.com").error);
  assert.ok(SB.validateHost("example.com/path").error);
  assert.ok(SB.validateHost("singlelabel").error);
  assert.ok(SB.validateHost("foo.*.bar.com").error);
});

test("draftFrom, buildPayload, and globalNote preserve settings cleanly", () => {
  const draft = SB.draftFrom({
    policy: { mode: "strict", denyRepoEnv: true, sshOptIn: "agent", extraWrite: ["/opt/a"], allowedPorts: [3000], allowedHosts: ["api.test"] },
    globalOn: false,
    hostReady: true,
  });
  assert.deepEqual(SB.buildPayload(draft), {
    mode: "strict",
    denyRepoEnv: true,
    sshOptIn: "agent",
    extraWrite: ["/opt/a"],
    allowedPorts: [3000],
    allowedHosts: ["api.test"],
  });
  assert.equal(SB.draftFrom({ policy: { mode: "standard", sshOptIn: "bogus" } }).sshOptIn, "");
  assert.equal(SB.buildPayload({ mode: "standard", sshOptIn: "readonly" }).sshOptIn, "readonly");
  assert.match(SB.globalNote({ globalOn: false, hostReady: true }), /Global Sandbox is off/);
  assert.match(SB.globalNote({ globalOn: true, hostReady: false }), /not ready for srt/);
  assert.equal(SB.globalNote({ globalOn: true, hostReady: true }), "");
});

test("staleSessions, staleBarText, and showOpenBadge follow global and session state", () => {
  const sessions = [
    { id: "s1", workspaceId: "ws1", kind: "lead", state: "running", sandboxMode: "off", sandboxStale: true },
    { id: "s2", workspaceId: "ws1", kind: "coworker", state: "done", sandboxMode: "off", sandboxStale: true },
    { id: "s3", workspaceId: "ws2", kind: "lead", state: "running", sandboxMode: "standard", sandboxStale: false },
    { id: "ag1", workspaceId: "ws-ag", kind: "agent", state: "running", sandboxMode: "off", sandboxStale: false },
  ];
  assert.deepEqual(SB.staleSessions(sessions, "ws1").map((s) => s.id), ["s1"]);
  assert.equal(SB.staleBarText(0), "");
  assert.match(SB.staleBarText(1), /1 running session/);
  assert.match(SB.staleBarText(2), /2 running sessions/);

  // Open badge only shows when global Sandbox is on and a live non-agent repo session runs off.
  assert.equal(SB.showOpenBadge(false, sessions[0], sessions, { id: "ws1" }), false);
  assert.equal(SB.showOpenBadge(true, sessions[0], sessions, { id: "ws1" }), true);
  assert.equal(SB.showOpenBadge(true, sessions[1], sessions, { id: "ws1" }), false);
  assert.equal(SB.showOpenBadge(true, sessions[2], sessions, { id: "ws2" }), false);
  assert.equal(SB.showOpenBadge(true, sessions[3], sessions, { id: "ws-ag", agent: "radar" }), false);
  assert.equal(SB.showOpenBadge(true, null, sessions, { id: "ws1" }), true);
  assert.equal(SB.showOpenBadge(true, null, sessions, { id: "ws2" }), false);
  assert.equal(SB.showOpenBadge(true, null, sessions, { id: "ws-ag", agent: "radar" }), false);
});

test("detectWriteBlocks finds EROFS/EACCES outside repo and ignores noise", () => {
  const turns = [
    {
      info: { id: "t1", time: { created: 1700000000000 } },
      parts: [
        // Inside repo -> ignored
        { type: "tool", tool: "Bash", state: { status: "error", error: "open '/repo/app/file.txt': Read-only file system" } },
        // ~/.claude.json noise -> ignored
        { type: "tool", tool: "Bash", state: { status: "error", error: "EROFS: read-only file system, open '/home/u/.claude.json.tmp.123'" } },
        // Outside repo -> detected with parent folder as target
        { type: "tool", tool: "Bash", state: { status: "error", error: "mkdir: cannot create directory '/opt/data/builds/out': Read-only file system" } },
        // Tool input fallback when error omits path
        { type: "tool", tool: "Write", state: { status: "error", input: { file_path: "/var/cache/app/item.json" }, error: "EACCES: permission denied" } },
        // Home top-level child keeps itself rather than suggesting /home/u
        { type: "tool", tool: "Bash", state: { status: "error", output: "EROFS: read-only file system, mkdir '/home/u/.cargo'" } },
      ],
    },
  ];
  const got = SB.detectWriteBlocks(turns, { roots: ["/repo/app"] });
  assert.equal(got.length, 3);
  assert.deepEqual(
    got.map((x) => ({ kind: x.kind, target: x.target, path: x.path })),
    [
      { kind: "write", target: "/opt/data/builds", path: "/opt/data/builds/out" },
      { kind: "write", target: "/var/cache/app", path: "/var/cache/app/item.json" },
      { kind: "write", target: "/home/u/.cargo", path: "/home/u/.cargo" },
    ],
  );
  assert.match(got[0].reason, /Read-only file system/);
  assert.match(got[1].reason, /EACCES/);
});

test("classifyViolation, mergeViolations, and allowPayload handle host, port, and write blocks", () => {
  const net = [
    { at: "2026-12-26T10:00:01Z", kind: "network", target: "api.internal.test:8443", reason: "blocked by proxy" },
    { at: "2026-12-26T10:00:02Z", kind: "network", target: "127.0.0.1:5432", reason: "loopback blocked" },
    { at: "2026-12-26T10:00:03Z", kind: "network", target: "GET https://example.org/data", reason: "http blocked" },
    // Duplicate target -> deduped keeping latest
    { at: "2026-12-26T10:00:04Z", kind: "network", target: "127.0.0.1:5432", reason: "still blocked" },
  ];
  const writes = [
    { at: "2026-12-26T10:00:05Z", kind: "write", target: "/opt/cache", path: "/opt/cache/a.bin", reason: "Read-only file system" },
  ];
  const merged = SB.mergeViolations(net, writes, new Set(["host:example.org"]));
  assert.deepEqual(
    merged.map((m) => [m.blockType, m.target]),
    [
      ["write", "/opt/cache"],
      ["port", "127.0.0.1:5432"],
      ["host", "api.internal.test:8443"],
    ],
  );
  assert.equal(merged[1].reason, "still blocked");

  // Button payloads
  assert.deepEqual(SB.allowPayload(merged[2], { persist: false }), { host: "api.internal.test:8443" });
  assert.deepEqual(SB.allowPayload(merged[2], { persist: true }), { host: "api.internal.test:8443", persist: true });
  assert.deepEqual(SB.allowPayload(SB.classifyViolation({ kind: "network", target: "example.com" }), { persist: false }), { domain: "example.com" });
  assert.deepEqual(SB.allowPayload(SB.classifyViolation({ kind: "network", target: "example.com" }), { persist: true }), { domain: "example.com", persist: true });
  assert.deepEqual(SB.allowPayload(merged[1]), { port: 5432, persist: true });
  assert.deepEqual(SB.allowPayload(merged[0]), { folder: "/opt/cache" });

  // Session eligibility helpers
  assert.equal(SB.shouldPollViolations({ state: "running", sandboxMode: "standard" }), true);
  assert.equal(SB.shouldPollViolations({ state: "running", sandboxMode: "strict" }), true);
  assert.equal(SB.shouldPollViolations({ state: "running", sandboxMode: "off" }), false);
  assert.equal(SB.shouldPollViolations({ state: "done", sandboxMode: "standard" }), false);
  // A builder or helper in a Standard repo runs as "builder": still walled,
  // so its blocks are still shown. A word this page does not know is not
  // taken as walled, and neither is no word at all.
  assert.equal(SB.shouldPollViolations({ state: "running", role: "builder", sandboxMode: "builder" }), true);
  assert.equal(SB.shouldPollViolations({ state: "done", role: "builder", sandboxMode: "builder" }), false);
  assert.equal(SB.shouldPollViolations({ state: "running", sandboxMode: "something-new" }), false);
  assert.equal(SB.shouldPollViolations({ state: "running" }), false);

  assert.equal(SB.canPersistForSession({ kind: "lead", workspaceId: "ws1" }), true);
  assert.equal(SB.canPersistForSession({ kind: "agent", workspaceId: "ws-ag" }), false);
  assert.equal(SB.canPersistForSession({ kind: "", role: "builder", workspaceId: "ws1" }), false);
  // A member never saves to the repo, whatever its mode: its card offers
  // only Allow once and Ignore.
  assert.equal(SB.canPersistForSession({ kind: "", role: "builder", workspaceId: "ws1", sandboxMode: "builder" }), false);
  assert.equal(SB.canPersistForSession({ kind: "", role: "helper", workspaceId: "ws1", sandboxMode: "builder" }), false);
  assert.equal(SB.canPersistForSession({ kind: "lead", workspaceId: "ws1", sandboxMode: "builder" }), false);
  assert.equal(SB.canPersistForSession({ kind: "lead", workspaceId: "ws1", sandboxMode: "standard" }), true);

  // "builder" is a running session's mode, never one a repo is saved with.
  assert.equal(SB.MODES.some((m) => m.id === "builder"), false);
  assert.equal(SB.menuLabel({ policy: { mode: "builder" } }), "Sandbox: unknown");
  assert.equal(SB.draftFrom({ policy: { mode: "builder" } }).mode, "standard");
  assert.match(SB.MODES.find((m) => m.id === "standard").summary, /builders and helpers/i);
  assert.match(SB.MODES.find((m) => m.id === "standard").summary, /never chrome-pool/i);
  assert.equal(SB.canPersistForSession({ kind: "lead", workspaceId: "" }), false);
});
