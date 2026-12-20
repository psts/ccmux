// node --test logins.test.mjs — the servers a runner adds for the saved
// logins its session holds, and which tools count as theirs.
import { test } from "node:test";
import assert from "node:assert/strict";
import { cleanLogins, doorURL, sdkServers, acpServers, isLoginTool, fetchLogins } from "./logins.mjs";

test("only a well-formed login becomes a server, once per name", () => {
  const { logins, bad } = cleanLogins([
    { name: "tree", id: "tree-1a2b" }, { name: "tree", id: "tree-ffff" }, { name: "Tree", id: "x" }, { name: "a/b", id: "x" },
    { name: "shop", id: "../../v1/sessions" }, { name: "x".repeat(25), id: "x" }, { name: "ok", id: "y".repeat(41) }, null, "tree", { name: "bank" },
  ]);
  assert.deepEqual(logins, [{ name: "tree", id: "tree-1a2b" }]);
  assert.equal(bad.length, 9);
  assert.deepEqual(cleanLogins(undefined), { logins: [], bad: [] });
  assert.deepEqual(cleanLogins({ name: "tree", id: "t" }), { logins: [], bad: [] });
});

test("a login's server is the daemon's own door on this pane, with the pane's token", () => {
  const at = { daemon: "http://127.0.0.1:7900/", pane: "p 1", token: "tok" };
  assert.equal(doorURL(at.daemon, at.pane, "tree-1a2b"), "http://127.0.0.1:7900/v1/panes/p%201/logins/tree-1a2b/mcp");
  const list = [{ name: "tree", id: "tree-1a2b" }];
  assert.deepEqual(sdkServers(list, at), { "login-tree": { type: "http", url: "http://127.0.0.1:7900/v1/panes/p%201/logins/tree-1a2b/mcp", headers: { Authorization: "Bearer tok" } } });
  assert.deepEqual(acpServers(list, at), [{ name: "login-tree", type: "http", url: "http://127.0.0.1:7900/v1/panes/p%201/logins/tree-1a2b/mcp", headers: [{ name: "Authorization", value: "Bearer tok" }] }]);
  assert.deepEqual(sdkServers([], at), {});
});

test("a tool is a login's only when its server is exactly a held login's", () => {
  const held = [{ name: "tree", id: "t" }];
  for (const [tool, want] of Object.entries({
    "mcp__login-tree__browser_click": true, "mcp__login-tree__x": true,
    "mcp__login-tree-2__browser_click": false, "mcp__login-shop__browser_click": false, "mcp__login-tree__": false,
    "mcp__chrome-pool__browser_click": false, "login-tree": false, "Bash": false, "": false,
  })) {
    assert.equal(isLoginTool(tool, held), want, tool);
  }
  assert.equal(isLoginTool("mcp__login-tree__browser_click", []), false);
});

test("a runner asks the daemon which logins it holds; no answer is not none", async () => {
  const calls = [];
  const said = [];
  const ask = (res) => fetchLogins({
    daemon: "http://d", pane: "p1", token: "tok", log: (w) => said.push(w),
    fetch: async (url, init) => { calls.push([url, init.method, init.headers.authorization, init.body]); if (res instanceof Error) throw res; return res; },
  });
  const ok = (body) => ({ ok: true, status: 200, json: async () => body });
  assert.deepEqual(await ask(ok({ logins: [{ name: "tree", id: "tree-1a2b" }, { name: "BAD", id: "x" }] })), [{ name: "tree", id: "tree-1a2b" }]);
  assert.deepEqual(calls[0], ["http://d/v1/panes/p1/logins", "POST", "Bearer tok", '{"action":"mine"}']);
  assert.equal(said.length, 1, "what was not a login is said");
  assert.deepEqual(await ask(ok({})), []);
  // A daemon that could not read them, or is away, leaves the question
  // open and says so: only a list is an answer, an empty one too.
  for (const [res, want] of [
    [{ ok: false, status: 503, json: async () => ({ error: "the keys could not be read: database is locked" }) }, /HTTP 503: the keys could not be read: database is locked/],
    [{ ok: false, status: 500, json: async () => ({ error: "boom" }) }, /HTTP 500: boom/],
    [{ ok: false, status: 404, json: async () => { throw new Error("not json"); } }, /HTTP 404$/],
    [new Error("connect ECONNREFUSED"), /connect ECONNREFUSED/],
  ]) {
    said.length = 0;
    assert.equal(await ask(res), null);
    assert.equal(said.length, 1);
    assert.match(said[0], want);
  }
  said.length = 0;
  assert.deepEqual(await ask(ok({ logins: [] })), [], "a daemon whose logins are off, or a session that holds none");
  assert.equal(said.length, 0);
  assert.equal(said.some((w) => w.includes("tok")), false, "the token is in no log line");
  // A pane with no token (an agent's terminal pane) holds none and asks nothing.
  const before = calls.length;
  assert.deepEqual(await fetchLogins({ daemon: "http://d", pane: "p1", token: "", fetch: async () => { throw new Error("called"); } }), []);
  assert.equal(calls.length, before);
});
