// node --test threadclipboard_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const Clip = require("./threadclipboard.js");

// browser stands in for the parts press uses. A missing one is a browser
// without it.
function browser(t, clipboard, item = function (parts) { this.parts = parts; }) {
  const was = Object.getOwnPropertyDescriptor(globalThis, "navigator");
  Object.defineProperty(globalThis, "navigator", { value: { clipboard }, configurable: true });
  globalThis.ClipboardItem = item;
  t.after(() => { if (was) Object.defineProperty(globalThis, "navigator", was); else delete globalThis.navigator; delete globalThis.ClipboardItem; });
}
const no = async () => { throw new Error("not in a press"); };

test("the copy starts in the press, before the text is here", async (t) => {
  const got = [];
  let arrive;
  browser(t, { write: async ([item]) => { got.push("asked"); got.push(await (await item.parts["text/plain"]).text()); }, writeText: no });
  const done = Clip.press(new Promise((r) => { arrive = r; }));
  assert.deepEqual(got, ["asked"]);
  arrive("v");
  assert.deepEqual([await done, got], [{ copied: true, text: "v" }, ["asked", "v"]]);
});

test("a browser that takes no promise gets the text when it is here, and a refusal is told", async (t) => {
  const got = [];
  browser(t, { writeText: async (text) => { got.push(text); } }, undefined);
  assert.deepEqual([await Clip.press(Promise.resolve("v")), got], [{ copied: true, text: "v" }, ["v"]]);
  browser(t, { write: no, writeText: no });
  assert.deepEqual(await Clip.press(Promise.resolve("v")), { copied: false, text: "v" });
  assert.equal(await Clip.now("v"), false);
  browser(t, undefined, undefined);
  assert.deepEqual(await Clip.press(Promise.resolve("v")), { copied: false, text: "v" });
});

test("when the text never comes, press fails with the reason and says nothing was copied", async (t) => {
  browser(t, { write: async ([item]) => { await item.parts["text/plain"]; }, writeText: no });
  await assert.rejects(Clip.press(Promise.reject(new Error("locked"))), /locked/);
});
