// node --test threadpublic_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const P = require("./threadpublic.js");
const S = require("./settingspublic.js");

test("a share belongs to one repo's one name", () => {
  const shares = [{ id: 1, workspaceId: "a", name: "app" }];
  assert.equal(P.of(shares, "a", "app").id, 1);
  assert.equal(P.of(shares, "b", "app"), null);
  assert.equal(P.of(null, "a", "app"), null);
});

test("states and time left are in plain words, and a failure says why", () => {
  assert.equal(P.left(86400000), "24 h 0 min left");
  assert.equal(P.left(59 * 60000), "59 min left");
  assert.equal(P.left(-5), "0 min left");
  assert.deepEqual(P.says({ state: "live" }), { text: "Public", bad: false });
  assert.match(P.says({ state: "waiting for DNS" }).text, /10 minutes/);
  assert.equal(P.says({ state: "starting" }).text, "Starting");
  assert.deepEqual(P.says({ state: "error: no tag" }), { text: "Not working: no tag. ccmux keeps trying.", bad: true });
});

test("only a row that is saved as it stands can be made public", () => {
  const ws = { hostnames: [{ name: "app", port: 3000 }] };
  assert.equal(P.offered(ws, { name: " app ", port: "3000" }), true);
  assert.equal(P.offered(ws, { name: "app", port: "3001" }), false);
  assert.equal(P.offered(ws, { name: "new", port: "3000" }), false);
  assert.equal(P.offered(null, { name: "", port: "" }), false);
});

test("on another address the button leads to the one where it works", () => {
  const both = ["https://ccmux.dev.example.com", "https://ccmux.t.ts.net"];
  assert.equal(P.elsewhere(both, "http://127.0.0.1:7900"), "https://ccmux.dev.example.com/threads.html");
  for (const here of both) assert.equal(P.elsewhere(both, here), "");
  assert.equal(P.elsewhere([], "https://a"), "");
  assert.match(P.failed({ code: "this-machine", message: "x" }), /another device/);
  assert.equal(P.failed({ message: "not set up" }), "not set up");
});

test("Settings lists the shares, escaped, each with Stop", () => {
  const html = S.listHTML([{ id: 7, name: "<app>", state: "live", createdBy: "pat", expiresAt: 3600000 }], 0);
  assert.match(html, /&lt;app&gt;/);
  assert.match(html, /data-stop="7"/);
  assert.match(html, /1 h 0 min left/);
  assert.match(S.listHTML([], 0), /Nothing is public/);
});
