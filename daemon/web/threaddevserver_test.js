// node --test threaddevserver_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const D = require("./threaddevserver.js");

const NOW = 1_800_000_000_000;
const ws = {
  id: "w1", name: "app",
  hostnames: [{ name: "app", port: 3000, url: "https://app.dev.example.com", listening: true }, { name: "docs", port: 4000, url: "" }],
};
// The daemon's answers, as GET /v1/workspaces/{id}/dev-server gives them
// (devserver.Status).
const running = { state: "running", command: "npm run dev", source: "package.json dev script", ports: [3000, 9229], wanted: true, since: NOW - 60000, last: { action: "start", by: "Pat", kind: "person", at: NOW - 5 * 60000 } };
const stopped = { state: "stopped", command: "npm run dev", source: "package.json dev script", wanted: false };
const failed = { state: "failed", command: "npm run dev", exitCode: 1, result: "exit-code", tail: ["> next dev", "Error: boom"], wanted: true, last: { action: "restart", by: "app-agy", kind: "session", at: NOW - 3 * 3600000 } };
const external = { state: "external", command: "npm run dev", wanted: false, held: { by: "session", name: "app-codex", port: 3000 } };

test("a running server shows its ports, as the hostname where one leads there", () => {
  const v = D.view(running, ws, NOW);
  assert.equal(v.dot, "running");
  assert.equal(v.label, "Running");
  assert.equal(v.command, "npm run dev");
  assert.deepEqual(v.places, [{ text: "app : 3000", url: "https://app.dev.example.com" }, { text: "port 9229", url: "" }]);
  assert.equal(v.who, "Started by Pat · 5 min ago");
  assert.deepEqual(v.buttons, ["restart", "stop"]);
  assert.equal(v.log, true);
  assert.deepEqual(v.tail, []);
});

test("a stopped server offers Start even when there is no command yet", () => {
  assert.deepEqual(D.view(stopped, ws, NOW).buttons, ["start"]);
  const none = D.view({ state: "stopped", wanted: false, why: "No dev command: none is saved and none was found in the repo's files." }, ws, NOW);
  assert.deepEqual(none.buttons, ["start"]);
  assert.equal(none.noCommand, true);
  assert.match(none.note, /No dev command set yet.*Start/);
});

test("a crash shows its exit code and last lines, and who did what last", () => {
  const v = D.view(failed, ws, NOW);
  assert.equal(v.dot, "failed");
  assert.equal(v.label, "Failed (exit 1)");
  assert.deepEqual(v.tail, ["> next dev", "Error: boom"]);
  assert.equal(v.who, "Restarted by session app-agy · 3 h ago");
  assert.deepEqual(v.buttons, ["start"]);
  assert.equal(D.buttonLabel("start", failed), "Start again");
  assert.equal(D.buttonLabel("start", stopped), "Start");
});

test("a server a session runs by hand offers nothing, and says where it is", () => {
  const v = D.view(external, ws, NOW);
  assert.equal(v.label, "Running in app-codex");
  assert.deepEqual(v.buttons, []);
  assert.deepEqual(v.places, [{ text: "app : 3000", url: "https://app.dev.example.com" }]);
  assert.match(v.note, /Stop it there/);
  assert.equal(v.noCommand, false);
});

test("a port another repo holds is named", () => {
  const v = D.view({ state: "stopped", command: "npm run dev", held: { by: "repo", name: "backend", port: 3000 } }, ws, NOW);
  assert.equal(v.note, "Port 3000 is held by backend.");
});

test("unknown is never stopped, and neither is a read that failed or has not come", () => {
  const unknown = D.view({ state: "unknown", command: "npm run dev", why: "systemd did not say whether it runs: exit status 1" }, ws, NOW);
  assert.equal(unknown.label, "State unknown");
  assert.deepEqual(unknown.buttons, []);
  assert.match(unknown.note, /systemd did not say/);
  const failedRead = D.view({ error: "HTTP 500" }, ws, NOW);
  assert.equal(failedRead.label, "Could not be read");
  assert.deepEqual(failedRead.buttons, []);
  assert.equal(D.view(null, ws, NOW).label, "Reading…");
});

test("a stale sandbox and a server that ended by itself are said", () => {
  assert.match(D.view({ ...running, walls: "standard", stale: true }, ws, NOW).note, /Restart to apply/);
  assert.equal(D.view({ ...stopped, wanted: true }, ws, NOW).note, "It ended by itself.");
  assert.equal(D.view({ ...running, walls: "standard" }, ws, NOW).walls, "standard");
});

test("the repo's menu offers Stop while one is on, else Start", () => {
  assert.deepEqual(D.menuActions({ id: "w1" }), [{ action: "start", label: "Start dev server" }]);
  assert.deepEqual(D.menuActions({ id: "w1", devServer: { state: "failed", wanted: true } }), [{ action: "start", label: "Start dev server" }]);
  for (const state of ["running", "starting", "stopping"]) {
    assert.deepEqual(D.menuActions({ id: "w1", devServer: { state, wanted: true } }), [{ action: "stop", label: "Stop dev server" }]);
  }
});

test("the stamp changes when the lists say the server, its command or its ports changed", () => {
  const base = D.stamp(ws);
  assert.equal(D.stamp({ ...ws }), base);
  assert.notEqual(D.stamp({ ...ws, devServer: { state: "running" } }), base);
  assert.notEqual(D.stamp({ ...ws, devCommand: "make dev" }), base);
  assert.notEqual(D.stamp({ ...ws, hostnames: [{ ...ws.hostnames[0], listening: false }, ws.hostnames[1]] }), base);
  assert.notEqual(D.stamp({ ...ws, name: "renamed" }), D.stamp({ ...ws, devServer: { state: "running" } }));
});

test("ages", () => {
  assert.equal(D.ago(NOW - 20000, NOW), "just now");
  assert.equal(D.ago(NOW - 59 * 60000, NOW), "59 min ago");
  assert.equal(D.ago(NOW - 47 * 3600000, NOW), "47 h ago");
  assert.equal(D.ago(NOW - 72 * 3600000, NOW), "3 days ago");
  assert.equal(D.lastText(null, NOW), "");
  assert.equal(D.lastText({ action: "stop", by: "ccmux (the repo's sandbox was switched on; start it again)", kind: "ccmux", at: NOW }, NOW), "Stopped by ccmux (the repo's sandbox was switched on; start it again) · just now");
});
