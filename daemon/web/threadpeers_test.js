// node --test threadpeers_test.js
//
// What a group's sessions say to each other: the names, and the races of the
// history read and the live stream.
const { test } = require("node:test");
const assert = require("node:assert/strict");
const P = require("./threadpeers.js");
const Retry = require("./retry.js");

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

// One view against a fake bus: `replies` answers history reads in turn (a
// `gate` holds one open, `fail` refuses it), and the socket is driven by hand.
function rig() {
  const r = { sockets: [], timers: [], delays: [], replies: [], warns: [], drawn: 0 };
  const history = async () => {
    const a = r.replies.shift() || { msgs: [] };
    if (a.gate) await a.gate;
    if (a.unreachable) throw new TypeError("Failed to fetch");
    if (a.fail) return { ok: false, status: 503, json: async () => ({}) };
    return { ok: true, status: 200, json: async () => a.msgs };
  };
  const bus = P.create({
    fetch: async (url) => (url === "/v1/peers/viewer" ? { ok: true, status: 200, json: async () => ({ bus: "", token: "" }) } : history()),
    location: { protocol: "http:", host: "lens" },
    socket: (url) => { const s = { url, close() {} }; r.sockets.push(s); return s; },
    later: (f, ms) => { r.timers.push(f); r.delays.push(ms); return f; },
    cancel: (f) => { const i = r.timers.indexOf(f); if (i >= 0) r.timers.splice(i, 1); },
    retry: Retry.backoff(), changed: () => { r.drawn++; }, warn: (...a) => r.warns.push(a), again: "Open it again.",
  });
  const sock = () => r.sockets[r.sockets.length - 1];
  return Object.assign(r, {
    bus, st: bus.state, rows: () => bus.state.rows.map(P.seqOf),
    drop: () => sock().onclose(), connected: () => sock().onopen(),
    redial: () => r.timers.splice(0).forEach((f) => f()),
    hello: () => sock().onmessage({ data: '{"type":"hello"}' }),
    live: (seq) => sock().onmessage({ data: JSON.stringify({ type: "message", seq, text: "m" + seq }) }),
  });
}
const hist = (...ids) => ids.map((id) => ({ id, text: "m" + id }));
const held = () => { let release; const gate = new Promise((go) => { release = go; }); return { gate, release }; };
const settle = async () => { for (let i = 0; i < 6; i++) await new Promise((go) => setImmediate(go)); };

test("a read-back merges with what came in live while it was out, each message once", async () => {
  const p = rig();
  p.replies.push({ msgs: hist(1, 2) });
  await p.bus.open("g");
  assert.deepEqual(p.rows(), [1, 2]);
  const h = held();
  p.replies.push({ msgs: hist(1, 2, 3), gate: h.gate });
  p.hello();
  p.live(4);
  h.release();
  await settle();
  assert.deepEqual(p.rows(), [1, 2, 3, 4], "a live row that landed while the read was out is kept");
  p.live(3);
  assert.deepEqual(p.rows(), [1, 2, 3, 4], "a live copy of a row already read back is not shown twice");
});

test("a failed read-back keeps the list and says it may have a hole, until a good one", async () => {
  const p = rig();
  p.replies.push({ msgs: hist(1, 2) });
  await p.bus.open("g");
  p.drop();
  p.redial();
  p.replies.push({ fail: true });
  p.hello();
  await settle();
  assert.deepEqual(p.rows(), [1, 2]);
  assert.match(p.st.note, /may be missing/);
  // One that comes back full leaves no unmarked hole between it and the
  // older rows, yet keeps a live row that landed while it was out.
  const full = held();
  p.replies.push({ msgs: hist(...Array.from({ length: P.HISTORY_LIMIT }, (_, i) => 1001 + i)), gate: full.gate });
  p.hello();
  p.live(1201);
  full.release();
  await settle();
  assert.equal(p.st.note, "");
  const r = p.rows();
  assert.deepEqual([r[0], r[r.length - 1], r.length], [1001, 1201, 201]);
});

test("a read or a redial from before a close reaches nothing opened after it", async () => {
  const p = rig();
  const stale = held();
  p.replies.push({ msgs: hist(50), gate: stale.gate });
  p.bus.open("g");
  await settle();
  p.bus.close();
  p.replies.push({ msgs: hist(60) });
  await p.bus.open("g");
  stale.release();
  await settle();
  assert.deepEqual(p.rows(), [60]);
  p.drop();
  p.bus.close();
  await p.bus.open("g");
  assert.equal(p.timers.length, 0, "a close cancels the pending redial");
});

test("a first read that fails is the view's error, with no live rows to hide it", async () => {
  const f = rig();
  f.replies.push({ fail: true });
  await f.bus.open("g");
  assert.match(f.st.status, /can't reach the hub.*Open it again\.$/);
  assert.equal(f.st.note, "", "it is not called a gap");
  assert.equal(f.sockets.length, 0);
  const u = rig();
  u.replies.push({ unreachable: true });
  await u.bus.open("g");
  assert.match(u.st.status, /^Cannot reach ccmuxd/);
  assert.ok(u.warns.some((a) => a.some((x) => x && String(x.cause).includes("Failed to fetch"))), "the browser's own error is logged");
});

test("the stream waits longer after each failure, and a new opening starts over", async () => {
  const p = rig();
  await p.bus.open("Mixed");
  const fail = () => { p.drop(); const ms = p.delays[p.delays.length - 1]; p.redial(); return ms; };
  assert.deepEqual([fail(), fail(), fail(), fail()], [2000, 4000, 8000, 16000]);
  p.connected();
  assert.equal(fail(), 2000, "it connected in between");
  fail();
  await p.bus.open("ChartLabs");
  assert.equal(fail(), 2000, "another group counts its own");
});
