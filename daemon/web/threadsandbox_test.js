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
  assert.equal(SB.menuLabel({ policy: { mode: "strict" } }), "Sandbox: strict");
  assert.equal(SB.menuLabel({ policy: { mode: "off" } }), "Sandbox: off");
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
    policy: { mode: "strict", denyRepoEnv: true, extraWrite: ["/opt/a"], allowedPorts: [3000], allowedHosts: ["api.test"] },
    globalOn: false,
    hostReady: true,
  });
  assert.deepEqual(SB.buildPayload(draft), {
    mode: "strict",
    denyRepoEnv: true,
    extraWrite: ["/opt/a"],
    allowedPorts: [3000],
    allowedHosts: ["api.test"],
  });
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
