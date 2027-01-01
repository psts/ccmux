// node --test threadpeers_test.js
//
// The races of the history read and the live stream are smoke_test.js's
// (peersMergeCases, peersFailureCases), through the old page's panel, which
// draws the same module.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const P = require("./threadpeers.js");

test("a bus name is shown as the sidebar calls that session, and one that is nobody's here as the bus has it", () => {
  const ws = [{ id: "w1", repoPath: "/p/app/" }];
  const nameOf = P.names([
    { id: "abcdefgh-1234", workspaceId: "w1", state: "running" },
    { id: "zz", workspaceId: "w1", name: "app-review", state: "running", title: "live" },
    { id: "yy", workspaceId: "w1", name: "app-review", state: "done", title: "ended" },
    { id: "qq", workspaceId: "elsewhere", name: "x", state: "running" },
  ], ws, (s) => s.title || "main");
  assert.deepEqual(["app-s-abcdefgh", "app-review", "x", undefined].map(nameOf), ["main", "live", "x", ""]);
});

test("a read that came back full drops the rows older than it; a live row with no number stays last", () => {
  const ids = (rows) => rows.map((m) => m.seq ?? m.id ?? "-");
  const rows = [{ id: 1 }, { text: "no number" }, { seq: 9 }];
  assert.deepEqual(ids(P.merge(rows, [{ id: 7 }, { id: 8 }], 3)), [1, 7, 8, 9, "-"]);
  assert.deepEqual(ids(P.merge(rows, [{ id: 7 }, { id: 8 }], 2)), [7, 8, 9, "-"]);
});
