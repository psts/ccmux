// node --test threaddoc_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const Doc = require("./threaddoc.js");
const Cards = require("./threaddoccards.js");

const BRAIN = "/home/pat/.gemini/antigravity-cli/brain/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa";
const PAD = "/tmp/claude-1000/-p-app/11111111-1111-4111-8111-111111111111/scratchpad";
const NEW = { added: 3, removed: 0, hunks: [{ oldStart: 0 }] };
const OLD = { added: 3, removed: 1, hunks: [{ oldStart: 4 }] };

let n = 0;
const user = (text, over) => ({ info: { id: "u" + ++n, role: "user", ...over }, parts: [{ id: "p" + n, type: "text", text }] });
const said = (text) => ({ type: "text", id: "s" + ++n, text });
const wrote = (path, over = {}) => ({ type: "tool", id: over.id || "w" + ++n, tool: over.tool || "Write", state: { status: over.status || "completed", input: over.input || { file_path: path }, diff: over.diff || NEW, output: over.output || "" } });
const claude = (...parts) => ({ info: { id: "a" + ++n, role: "assistant" }, parts });
const paths = (...parts) => Doc.documents([user("go"), claude(...parts)], ["/p/app"]).map((d) => d.path);

test("a markdown file in the session's own document folders gets a card, however it was written", () => {
  for (const path of [BRAIN + "/plan.md", PAD + "/notes.md", "/home/pat/.claude/plans/a.md", "/home/pat/.ccmux/windows/w-1/shared/app/2026-01-01-x.md"]) {
    assert.deepEqual(paths(wrote(path)), [path]);
    assert.deepEqual(paths(wrote(path, { tool: "Edit", diff: OLD })), [path], "an edit of it too");
  }
  assert.deepEqual(paths(wrote("", { tool: "write_to_file", input: { TargetFile: BRAIN + "/plan.md" } })), [BRAIN + "/plan.md"], "Antigravity's name for the path");
});

test("no card for what is not written for the person", () => {
  for (const path of [BRAIN + "/.system_generated/steps/1/output.md", BRAIN + "/scratch/x.md", "/home/pat/.claude/projects/-p-app/memory/a.md", "/home/pat/.claude/plans/SKILL.md", PAD + "/run.py", "/home/pat/other/x.md", "/tmp/x.md"]) {
    assert.deepEqual(paths(wrote(path), said(`[it](${path})`)), [], path);
  }
  assert.deepEqual(paths(wrote(PAD + "/a.md", { status: "error" }), wrote(PAD + "/b.md", { status: "running" }), wrote(PAD + "/c.md", { tool: "Read" })), [], "failed, unfinished, only read");
});

test("a repo's file gets a card when it is new and the same turn's reply links it", () => {
  const file = "/p/app/docs/new plan.md";
  const reply = said("Here: [the plan](docs/new%20plan.md#L3).");
  assert.deepEqual(paths(wrote(file), reply), [file]);
  assert.deepEqual(paths(wrote(file), said(`- **see** [it](file://${file.replace(" ", "%20")})`)), [file], "by its whole address, inside a list");
  assert.deepEqual(paths(wrote("/p/app/docs/x.md"), said("In `docs/x.md`.")), ["/p/app/docs/x.md"], "named in code");
  assert.deepEqual(paths(wrote(file), wrote(file, { tool: "Edit", diff: OLD }), reply), [file], "made, then changed, in one turn");
  assert.deepEqual(paths(wrote(file)), [], "not linked");
  assert.deepEqual(paths(wrote(file, { tool: "Edit", diff: OLD }), reply), [], "it was there before");
  assert.deepEqual(paths(wrote(file, { diff: OLD }), reply), [], "written over");
  assert.deepEqual(paths(wrote(file, { output: "The file has been updated successfully." }), reply), []);
  const [first, later] = Doc.rounds([user("a"), claude(wrote(file)), user("b"), claude(reply)]);
  assert.deepEqual([Doc.documents(first, ["/p/app"]), Doc.documents(later, ["/p/app"])], [[], []], "linked by a later turn's reply");
});

test("the shapes both runners really send: Antigravity's write_file, Claude's Write of a new file", () => {
  const agy = (input, diff) => ({ type: "tool", id: "g" + ++n, tool: "write_file", state: { status: "completed", input: { Content: "x", Path: "/p/app/reports/a.md", ...input }, output: "{}", title: "a.md", diff } });
  const made = agy({ Overwrite: true }, { path: "/p/app/reports/a.md", added: 88, removed: 0, hunks: [{ oldStart: 0, newStart: 1, lines: ["+x"] }] });
  const more = agy({ Append: true }, { path: "/p/app/reports/a.md", added: 90, removed: 88, hunks: [{ oldStart: 1, newStart: 1, lines: ["-x", "+x"] }] });
  const reply = said("See [a](file:///p/app/reports/a.md).");
  assert.deepEqual(paths(made, reply), ["/p/app/reports/a.md"]);
  assert.deepEqual(paths(more, reply), [], "added to a file that was there");
  const claudeNew = { path: "/p/app/reports/a.md", added: 2, removed: 0, hunks: [{ oldStart: 0, newStart: 1, lines: ["+one", "+two"] }] };
  assert.deepEqual(paths(wrote("/p/app/reports/a.md", { diff: claudeNew, output: "File created successfully at: /p/app/reports/a.md" }), reply), ["/p/app/reports/a.md"]);
});

test("one card per file and turn, with every change it was read after", () => {
  const docs = Doc.documents([user("go"), claude(wrote(PAD + "/a.md", { id: "1" }), wrote(PAD + "/b.md", { id: "2" })), claude(wrote(PAD + "/a.md", { id: "3", tool: "Edit", diff: OLD }))], []);
  assert.deepEqual(docs, [{ id: "1", path: PAD + "/a.md", writes: ["1", "3"] }, { id: "2", path: PAD + "/b.md", writes: ["2"] }]);
});

test("a prompt starts a round; a turn Claude Code wrote itself does not", () => {
  const turns = [claude(), user("a"), claude(), user("hook", { synthetic: true }), claude(), user("b")];
  assert.deepEqual(Doc.rounds(turns).map((r) => r.length), [1, 4, 1]);
  assert.deepEqual(Doc.rounds([]), []);
});

test("paths: a link in a document is from that document's folder", () => {
  assert.equal(Doc.from("/a/b", "../c/./x.md"), "/a/c/x.md");
  assert.equal(Doc.from("/a/b", "/x.md"), "/x.md");
  assert.equal(Doc.from("/a/b", "~/x.md"), "~/x.md", "the daemon knows whose home");
  assert.equal(Doc.tidy("/../../x"), "/x");
  assert.equal(Doc.folderOf("/a/b/x.md"), "/a/b");
  assert.equal(Doc.folderOf("/x.md"), "/");
  assert.equal(Doc.nameOf("/a/b/x.md"), "x.md");
});

test("what a card says: the first heading, the size; nothing for a file not for the person", () => {
  const view = { path: "/a/x.md", name: "x.md", content: "---\nt: 1\n---\nIntro\n\n## The **plan**\n", size: 5300, modifiedAt: 7 };
  assert.deepEqual(Doc.cardOf(view), { title: "The plan", size: "5 KB", at: 7 });
  assert.equal(Doc.cardOf({ ...view, content: "no heading" }).title, "x.md");
  assert.ok(Doc.cardOf({ ...view, userFacing: true }));
  assert.equal(Doc.cardOf({ ...view, userFacing: false }), null);
  assert.equal(Doc.cardOf({}), null, "an answer that is no document");
  assert.deepEqual([12, 1024, 2.5 * 1024 * 1024].map(Doc.sizeText), ["12 B", "1 KB", "2.5 MB"]);
});

test("the reader takes half, keeps both minimums, and gives up beside when there is no room", () => {
  assert.equal(Doc.widthFor(1140, 0), 570);
  assert.equal(Doc.widthFor(1140, 2000), 720);
  assert.equal(Doc.widthFor(1140, 10), 380);
  assert.equal(Doc.widthFor(800, 600), 380);
  assert.equal(Doc.widthFor(799, 600), 0);
});

test("a dragged width is kept as a share, so it grows with the window too", () => {
  const saved = Doc.shareOf(600, 1200);
  assert.equal(saved, "0.5");
  assert.equal(Doc.wantedOf(saved, 1200), 600);
  assert.equal(Doc.wantedOf(saved, 1600), 800, "a wider window, a wider reader");
  assert.equal(Doc.wantedOf(saved, 1000), 500);
  assert.equal(Doc.wantedOf("640", 1600), 640, "a pixel width from before shares still reads");
  assert.equal(Doc.wantedOf(null, 1200), 0);
  assert.equal(Doc.wantedOf("junk", 1200), 0);
  assert.equal(Doc.shareOf(0, 1200), "");
});

// --- the cards' own reads ---

const tick = () => new Promise((r) => setImmediate(r));
function cards(read) {
  const book = { reads: [], changed: 0, at: 1000 };
  const c = Cards.create({ read: (p) => { book.reads.push(p); return read(p, book); }, changed: () => { book.changed++; }, now: () => book.at });
  const draw = (turns, over) => c.blocks(turns, { dirs: [], live: false, open: "", toBlocks: (r) => r.map((t) => ({ kind: "turn", id: t.info.id })), ...over });
  return { c, book, draw, kinds: (...a) => draw(...a).map((b) => b.kind).join(" ") };
}
const view = (path) => ({ path, name: "a.md", content: "# A", size: 3, modifiedAt: 1 });

test("a card comes under its own turn once the file is read, and a second draw reads nothing", async () => {
  const turns = [user("a"), claude(wrote(PAD + "/a.md")), user("b"), claude()];
  const k = cards(async (p) => view(p));
  assert.equal(k.kinds(turns), "turn turn turn turn");
  await tick();
  assert.equal(k.book.changed, 1);
  assert.equal(k.kinds(turns), "turn turn doc turn turn");
  assert.equal(k.draw(turns, { open: PAD + "/a.md" }).find((b) => b.kind === "doc").on, true);
  await tick();
  assert.deepEqual(k.book.reads, [PAD + "/a.md"]);
});

test("a file changed in two turns is read once for both, and again after a new change", async () => {
  const turns = [user("a"), claude(wrote(PAD + "/a.md")), user("b"), claude(wrote(PAD + "/a.md"))];
  const k = cards(async (p) => view(p));
  k.draw(turns); k.draw(turns);
  await tick();
  assert.equal(k.kinds(turns), "turn turn doc turn turn doc");
  assert.equal(k.book.reads.length, 1);
  k.draw(turns.concat(user("c"), claude(wrote(PAD + "/a.md"))));
  await tick();
  assert.equal(k.book.reads.length, 2);
});

test("a turn still running has no card yet", async () => {
  const turns = [user("a"), claude(wrote(PAD + "/a.md"))];
  const k = cards(async (p) => view(p));
  k.draw(turns, { live: true });
  await tick();
  assert.equal(k.book.reads.length, 0);
});

test("a refused file has no card and is not asked again; no answer is tried later", async () => {
  const turns = [user("a"), claude(wrote(PAD + "/a.md"), wrote(PAD + "/b.md"))];
  let away = true;
  const k = cards(async (p) => {
    if (p.endsWith("a.md")) throw Object.assign(new Error("gone"), { status: 404 });
    if (away) throw new Error("failed to fetch");
    return view(p);
  });
  k.draw(turns);
  await tick();
  away = false;
  assert.equal(k.kinds(turns), "turn turn");
  await tick();
  assert.equal(k.book.reads.length, 2, "too soon");
  k.book.at += Cards.AGAIN_MS;
  k.draw(turns);
  await tick();
  assert.equal(k.kinds(turns), "turn turn doc");
  assert.deepEqual(k.book.reads.map((p) => p.slice(-4)), ["a.md", "b.md", "b.md"]);
});

test("a read that lands after another session was picked is dropped", async () => {
  let land;
  const k = cards((p) => new Promise((r) => { land = () => r(view(p)); }));
  const turns = [user("a"), claude(wrote(PAD + "/a.md"))];
  k.draw(turns);
  await tick();
  k.c.reset();
  land();
  await tick();
  assert.equal(k.book.changed, 0);
  assert.equal(k.kinds(turns), "turn turn");
});
