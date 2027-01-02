// node --test threadhostnames_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const H = require("./threadhostnames.js");

test("the dialog opens with the saved names, else the suggested ones, else one empty row", () => {
  const ws = { hostnames: [{ name: "app", port: 3000 }] };
  assert.deepEqual(H.startRows(ws, { suggestions: [{ name: "x", port: 1 }] }), [{ name: "app", port: "3000" }]);
  assert.deepEqual(H.startRows({}, { suggestions: [{ name: "web", port: 5173 }] }), [{ name: "web", port: "5173" }]);
  assert.deepEqual(H.startRows({}, null), [{ name: "", port: "" }]);
  assert.deepEqual(H.startRows({ name: "sanlabs-web" }, { listening: [{ port: 8090 }], suggestions: [{ name: "sanlabs-web", port: 80 }] }), [{ name: "sanlabs-web", port: "8090" }],
    "what runs comes before a Dockerfile's port, which is the container's");
  assert.deepEqual(H.startRows(ws, { listening: [{ port: 8090 }] }), [{ name: "app", port: "3000" }], "saved names still come first");
});

test("saving skips empty rows and refuses a bad port or a missing name", () => {
  assert.deepEqual(H.parseRows([{ name: " app ", port: " 80 " }, { name: "", port: "" }]), { hostnames: [{ name: "app", port: 80 }] });
  assert.match(H.parseRows([{ name: "app", port: "99999" }]).error, /1 to 65535/);
  assert.match(H.parseRows([{ name: "app", port: "abc" }]).error, /1 to 65535/);
  assert.match(H.parseRows([{ name: "", port: "80" }]).error, /name is missing/);
  assert.deepEqual(H.parseRows([]), { hostnames: [] }, "no rows clears the names");
});

test("a listening port is mapped when a row names it, and a failed read is not 'nothing'", () => {
  const rows = [{ name: "app", port: "3000" }];
  assert.deepEqual(H.liveRows([{ port: 3000, process: "node" }, { port: 5173 }], rows), [
    { port: 3000, process: "node", mapped: true }, { port: 5173, process: "", mapped: false },
  ]);
  assert.match(H.liveNote(null), /Could not read/);
  assert.match(H.liveNote([]), /Nothing yet/);
  assert.equal(H.liveNote([{ port: 1 }]), "");
});

test("map replaces a lone empty row and names the next ones after the repo", () => {
  assert.deepEqual(H.mapRow([{ name: "", port: "" }], "My App", 3000), [{ name: "my-app", port: "3000" }]);
  assert.deepEqual(H.mapRow([{ name: "my-app", port: "3000" }], "My App", 5173), [{ name: "my-app", port: "3000" }, { name: "my-app-2", port: "5173" }]);
  assert.equal(H.suggestLabel("", 0), "app");
  assert.equal(H.suggestLabel("--", 0), "app");
});

test("the menu links only names that have an address, saying where they route", () => {
  const ws = { hostnames: [
    { name: "a", port: 80, url: "https://a.x", listening: true },
    { name: "b", port: 81, url: "https://b.x", livePort: 82 },
    { name: "c", port: 83, url: "https://c.x", heldBy: "blog" },
    { name: "d", port: 84 },
  ] };
  assert.deepEqual(H.links(ws), [
    { label: "● a : 80", url: "https://a.x" }, { label: "○ b : 81 → 82", url: "https://b.x" }, { label: "○ c : 83 (held by blog)", url: "https://c.x" },
  ]);
  assert.deepEqual(H.links(null), []);
});

test("the dev command is sent only when it was changed here", () => {
  const ws = { devCommand: "make dev" };
  const cmd = H.commandField(ws, null);
  assert.deepEqual([cmd.saved, cmd.value], ["make dev", "make dev"]);
  assert.deepEqual(H.saveBody([{ name: "a", port: 1 }], cmd), { hostnames: [{ name: "a", port: 1 }] });
  assert.deepEqual(H.saveBody([], { ...cmd, value: " make dev " }), { hostnames: [] }, "the same command with spaces around it is no change");
  assert.deepEqual(H.saveBody([], { ...cmd, value: "pnpm dev" }), { hostnames: [], devCommand: "pnpm dev" });
  assert.deepEqual(H.saveBody([], { ...cmd, value: "" }), { hostnames: [], devCommand: "" });
  assert.deepEqual(H.saveBody([], null), { hostnames: [] });
  const none = H.commandField({}, { detectedCommand: "" });
  assert.match(none.hint, /None was found/);
  assert.equal(H.commandField({}, { detectedCommand: "npm run dev" }).placeholder, "npm run dev");
  const bad = H.commandField({}, { detectedCommand: "", devCommandError: ".ccmux/dev-command is a symlink" });
  assert.match(bad.hint, /Could not read the repo's dev command: \.ccmux\/dev-command is a symlink/);
  assert.doesNotMatch(bad.hint, /None was found/);
  const savedWithErr = H.commandField(ws, { detectedCommand: "", devCommandError: ".ccmux/dev-command is a symlink" });
  assert.match(savedWithErr.hint, /Repo detection failed: \.ccmux\/dev-command is a symlink/);
});
