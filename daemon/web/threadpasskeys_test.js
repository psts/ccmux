// node --test threadpasskeys_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const P = require("./threadpasskeys.js");

const buf = (...b) => new Uint8Array(b).buffer;

test("bytes go from the daemon's base64url to a browser's buffers and back", () => {
  assert.deepEqual([...P.bytes("-_8")], [0xfb, 0xff]);
  for (const n of [0, 1, 2, 3, 32]) {
    const raw = Uint8Array.from({ length: n }, (_, i) => 255 - i);
    assert.equal(P.text(raw.buffer), Buffer.from(raw).toString("base64url"));
    assert.deepEqual(P.bytes(P.text(raw.buffer)), raw);
  }
});

test("options keep what the daemon asked, with ids and challenge as bytes", () => {
  const made = P.toCreate({ challenge: "AQ", rp: { id: "d" }, user: { id: "Ag", name: "pat" }, excludeCredentials: [{ id: "Aw", type: "public-key" }], authenticatorSelection: { userVerification: "required" } });
  assert.deepEqual([[...made.challenge], [...made.user.id], made.user.name, [...made.excludeCredentials[0].id], made.authenticatorSelection.userVerification], [[1], [2], "pat", [3], "required"]);
  const got = P.toGet({ challenge: "AQ", userVerification: "required" });
  assert.deepEqual([[...got.challenge], got.allowCredentials, got.userVerification], [[1], [], "required"]);
});

test("a browser's answers are sent as the daemon reads them", () => {
  const cred = (response) => ({ id: "AQ", rawId: buf(1), type: "public-key", response });
  assert.deepEqual(P.created(cred({ clientDataJSON: buf(2), attestationObject: buf(3), getTransports: () => ["internal"] })),
    { id: "AQ", rawId: "AQ", type: "public-key", response: { clientDataJSON: "Ag", attestationObject: "Aw", transports: ["internal"] } });
  assert.deepEqual(P.created(cred({ clientDataJSON: buf(2), attestationObject: buf(3) })).response.transports, []);
  const got = { clientDataJSON: buf(2), authenticatorData: buf(3), signature: buf(4) };
  assert.deepEqual(P.gotten(cred(got)).response, { clientDataJSON: "Ag", authenticatorData: "Aw", signature: "BA" });
  assert.equal(P.gotten(cred({ ...got, userHandle: buf(5) })).response.userHandle, "BQ");
});

test("why Copy and Show are not here", () => {
  const ok = { origin: "https://a", here: "https://a", able: true };
  assert.equal(P.off(ok), null);
  assert.match(P.off({ ...ok, error: { code: "this-machine" } }).text, /another device/);
  assert.match(P.off({ ...ok, error: { message: "boom" } }).text, /off: boom/);
  assert.equal(P.off({ ...ok, here: "https://b" }).link, "https://a/threads.html");
  assert.match(P.off({ ...ok, able: false }).text, /no passkeys/);
});

test("what a failed touch is called, and how time left reads", () => {
  assert.match(P.failed({ name: "InvalidStateError" }), /already/);
  assert.match(P.failed({ name: "NotAllowedError" }), /Nothing was confirmed/);
  assert.equal(P.failed({ name: "X", message: "odd" }), "odd");
  assert.deepEqual([300000, 245000, 999, 0, -5].map(P.clock), ["5:00", "4:05", "0:01", "0:00", "0:00"]);
});

test("a device says when it was added and used", () => {
  assert.deepEqual(P.devices([{ id: "1", label: "Mac", createdAt: 1, lastUsedAt: 2 }, { id: "2", label: "Phone", createdAt: 3 }], (t) => `t${t}`).map((d) => d.state), ["Added t1. Last used t2.", "Added t3. Never used."]);
  assert.deepEqual(P.devices(undefined), []);
});
