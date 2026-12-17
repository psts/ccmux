// node --test threadmd_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const md = require("./threadmd.js");

test("a line is text, code, bold and links, in the order written", () => {
  assert.deepEqual(md.spans("Run `go test` **now**, see [docs](https://x.dev/a?b=1)."), [
    { t: "text", text: "Run " }, { t: "code", text: "go test" }, { t: "text", text: " " }, { t: "b", text: "now" },
    { t: "text", text: ", see " }, { t: "a", text: "docs", href: "https://x.dev/a?b=1" }, { t: "text", text: "." },
  ]);
  assert.deepEqual(md.spans("plain"), [{ t: "text", text: "plain" }]);
  assert.deepEqual(md.spans(""), []);
});

test("only a web address becomes a link", () => {
  for (const bad of ["[x](javascript:alert(1))", "[x](data:text/html,hi)", "[x](//evil.example/x.md)", "[x](ftp://x.dev/a.md)", "arr[0](foo)", "f[a](b, c)"]) {
    assert.deepEqual(md.spans(bad), [{ t: "text", text: bad }], bad);
  }
});

test("a bare web address is a link, without the punctuation after it", () => {
  assert.deepEqual(md.spans("Open https://claude.ai/artifact/AGU9 now."), [
    { t: "text", text: "Open " }, { t: "a", text: "https://claude.ai/artifact/AGU9", href: "https://claude.ai/artifact/AGU9" }, { t: "text", text: " now." },
  ]);
  assert.deepEqual(md.spans("(see http://x.dev/a?b=1), then"), [
    { t: "text", text: "(see " }, { t: "a", text: "http://x.dev/a?b=1", href: "http://x.dev/a?b=1" }, { t: "text", text: "), then" },
  ]);
  assert.deepEqual(md.spans("`https://in.code` and [t](https://x.dev)"), [
    { t: "code", text: "https://in.code" }, { t: "text", text: " and " }, { t: "a", text: "t", href: "https://x.dev" },
  ]);
  for (const bad of ["javascript:alert(1)", "ftp://x.dev", "https://", "file:///etc/passwd"]) {
    assert.ok(md.spans(bad).every((s) => s.t === "text"), bad);
  }
});

test("markup inside a reply stays text", () => {
  const b = md.parse("<img src=x onerror=alert(1)> and **<b>bold</b>**");
  assert.deepEqual(b, [{ type: "p", lines: [[{ t: "text", text: "<img src=x onerror=alert(1)> and " }, { t: "b", text: "<b>bold</b>" }]] }]);
});

test("a reply is paragraphs, headings, list items, code and tables", () => {
  const b = md.parse(["## Plan", "", "Two steps", "on two lines.", "", "- first", "  - nested `x`", "1. numbered", "", "```go", "func main() {}", "", "// **not bold**", "```", "| a | b |", "|---|---|", "after"].join("\n"));
  assert.deepEqual(b.map((x) => x.type), ["h", "p", "li", "li", "li", "code", "table", "p"]);
  assert.deepEqual([b[0].level, b[0].spans[0].text], [2, "Plan"]);
  assert.equal(b[1].lines.length, 2);
  assert.deepEqual([b[2].marker, b[3].depth, b[3].spans[1].t, b[4].marker], ["•", 1, "code", "1."]);
  assert.deepEqual([b[5].lang, b[5].text], ["go", "func main() {}\n\n// **not bold**"]);
  assert.deepEqual([b[6].head.map((c) => c[0].text), b[6].rows], [["a", "b"], []]);
  assert.ok(b.every((x) => !("closed" in x)));
});

test("a blank line ends a paragraph; a code fence still open is the code so far", () => {
  assert.equal(md.parse("one\n\ntwo").length, 2);
  assert.deepEqual(md.parse("look:\n```js\nconst a = 1;"), [{ type: "p", lines: [[{ t: "text", text: "look:" }]] }, { type: "code", lang: "js", text: "const a = 1;" }]);
  assert.deepEqual(md.parse(""), []);
  assert.deepEqual(md.parse(undefined), []);
});

// A document that only records what was made of it.
function fakeDoc() {
  const node = (tag) => ({ tag, children: [], style: {}, dataset: {}, attrs: {}, appendChild(c) { this.children.push(c); return c; }, setAttribute(k, v) { this.attrs[k] = v; } });
  return { createElement: node, createTextNode: (text) => ({ tag: "#text", textContent: text, children: [] }) };
}

test("drawing sets text as text and gives a link its guards", () => {
  const box = md.render(fakeDoc(), { children: [], appendChild(c) { this.children.push(c); } }, "See [the docs](https://x.dev) for `<script>`.\n\n```\n<b>raw</b>\n```");
  const [p, codeBox] = box.children;
  const [pre, btn] = codeBox.children;
  assert.deepEqual(p.children.map((c) => c.tag), ["#text", "a", "#text", "code", "#text"]);
  const a = p.children[1];
  assert.deepEqual([a.href, a.target, a.rel, a.textContent], ["https://x.dev", "_blank", "noopener noreferrer", "the docs"]);
  assert.equal(p.children[3].textContent, "<script>");
  assert.equal(pre.children[0].textContent, "<b>raw</b>");
  assert.deepEqual([codeBox.className, pre.className, btn.tag, btn.className, btn.type], ["md-code-box", "md-code", "button", "md-copy", "button"]);
});

test("a code block's copy button copies its text, by execCommand where the clipboard API is missing", async () => {
  const doc = fakeDoc();
  let copied = null;
  doc.body = { appendChild(t) { t.remove = () => {}; t.select = () => { copied = t.value; }; } };
  doc.execCommand = (c) => c === "copy";
  const box = md.render(doc, { children: [], appendChild(c) { this.children.push(c); } }, "```sh\nscripts/run.sh 200\n```");
  const btn = box.children[0].children[1];
  const classes = new Set();
  btn.classList = { toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)), remove: () => {} };
  await btn.onclick();
  clearTimeout(btn._reset);
  assert.equal(copied, "scripts/run.sh 200");
  assert.ok(classes.has("copied"));
  assert.equal(btn.title, "Copied");
});

test("a table has its header, its columns' alignment and its cells' own markup", () => {
  const [t] = md.parse(["| Who pays | Affiliate gives 10% | none |", "|---|:---:|--:|", "| ChartLabs (`yours`) | they get **18** | 20 |", "| A \\| B | 10 |"].join("\n"));
  assert.equal(t.type, "table");
  assert.deepEqual(t.align, ["", "center", "right"]);
  assert.deepEqual(t.head.map((c) => c.map((s) => s.text).join("")), ["Who pays", "Affiliate gives 10%", "none"]);
  assert.deepEqual(t.rows[0].map((c) => c.map((s) => s.t)), [["text", "code", "text"], ["text", "b"], ["text"]]);
  assert.deepEqual(t.rows[1].map((c) => c.map((s) => s.text).join("")), ["A | B", "10", ""], "an escaped pipe is text, a short row is filled");
});

test("a table with no |---| row has no header; a line with one pipe is text", () => {
  const [t] = md.parse("| a | b |\n| c | d |");
  assert.equal(t.head, null);
  assert.equal(t.rows.length, 2);
  assert.deepEqual(md.parse("cost | value").map((b) => b.type), ["p"]);
  const streaming = md.parse("| a | b |\n|---|");
  assert.deepEqual([streaming[0].head, streaming[0].rows.length], [null, 2], "half a separator row is a row until it is whole");
});

test("a table is drawn as a table, its cells as text", () => {
  const box = md.render(fakeDoc(), { children: [], appendChild(c) { this.children.push(c); } }, "| x | y |\n|:--|--:|\n| <b>1</b> | `2` |");
  const wrap = box.children[0];
  const table = wrap.children[0];
  assert.deepEqual([wrap.className, table.tag, table.className], ["md-table-wrap", "table", "md-table"]);
  const [thead, tbody] = table.children;
  const th = thead.children[0].children;
  assert.deepEqual(th.map((c) => [c.tag, c.style.textAlign]), [["th", "left"], ["th", "right"]]);
  const td = tbody.children[0].children;
  assert.equal(td[0].children[0].textContent, "<b>1</b>");
  assert.equal(td[1].children[0].tag, "code");
});

const kinds = (text) => md.spans(text).map((x) => x.t + ":" + x.text);

test("a link to a file is a doc span: its path decoded, its line end left out", () => {
  const ref = (target) => { const [x] = md.spans(`[t](${target})`); return [x.t, x.path, x.md]; };
  assert.deepEqual(ref("file:///home/pat/.gemini/brain/1/publish-checklist.md"), ["doc", "/home/pat/.gemini/brain/1/publish-checklist.md", true]);
  assert.deepEqual(ref("file:///home/a%20b/x%C3%A5.md#L12-L30"), ["doc", "/home/a b/xå.md", true]);
  for (const end of ["", "#L12", "#L12-L30", ":12", ":12-30", ":12:5", ' "a title"']) assert.deepEqual(ref("docs/x.md" + end), ["doc", "docs/x.md", true], end);
  assert.deepEqual(ref("/a/my plan.md"), ["doc", "/a/my plan.md", true], "a space as it is");
  assert.deepEqual(ref("<a b.MD>"), ["doc", "a b.MD", true]);
  assert.deepEqual(ref("x(1).md"), ["doc", "x(1).md", true]);
  assert.deepEqual(ref("notes.markdown"), ["doc", "notes.markdown", true]);
  assert.deepEqual(ref("file:///etc/passwd"), ["doc", "/etc/passwd", false]);
  assert.deepEqual(ref("src/main.go:40"), ["doc", "src/main.go", false]);
  assert.deepEqual(ref("100%.md"), ["doc", "100%.md", true], "no escape: as it is");
});

test("code that is a markdown file's path carries it; a command that names one does not", () => {
  const path = (c) => md.spans("`" + c + "`")[0].path;
  assert.deepEqual(["README.md", "docs/a.md:12", "~/.claude/plans/p.md"].map(path), ["README.md", "docs/a.md", "~/.claude/plans/p.md"]);
  for (const c of ["cat README.md", "*.md", ".md", "$X/a.md", "https://x.dev/a.md", "main.go", "--out=a.md", "docs/{a,b}.md"]) assert.equal(path(c), undefined, c);
});

test("bold, italic and struck hold code and links; sums and patterns stay as written", () => {
  const [b] = md.spans("**run `x` or [y](https://y.dev)**");
  assert.deepEqual([b.t, b.text, b.kids.map((k) => k.t)], ["b", "run x or y", ["text", "code", "text", "a"]]);
  assert.deepEqual(kinds("*a* ~~b~~ ***c***"), ["i:a", "text: ", "s:b", "text: ", "b:c"]);
  for (const same of ["2*3*4", "src/*.js and lib/*.js", "*.md and *.js", "2 ** 3 ** 4", "~5 to ~10 min", "**half typ", "*half", "[half](file:///ho", "snake_case_name"]) assert.deepEqual(kinds(same), ["text:" + same]);
  assert.deepEqual(kinds("![a chart](x.png) and [![b](i.png)](https://x.dev)"), ["text:a chart and ", "a:b"], "a picture is its description");
});

test("quotes, alerts, rules, task lists and a front matter block", () => {
  const b = md.parse("---\ntitle: Plan\n---\n> [!IMPORTANT]\n> Read **this**\n>\n> - one\n\n> said\n\n- [ ] open\n  on two lines\n- [x] done\n\n---\n* * *");
  assert.deepEqual(b.map((x) => x.type), ["front", "quote", "quote", "li", "li", "hr", "hr"]);
  assert.equal(b[0].text, "title: Plan");
  assert.deepEqual([b[1].alert, b[1].blocks.map((x) => x.type), b[2].alert], ["important", ["p", "li"], ""]);
  assert.deepEqual([b[3].done, b[3].spans[0].text, b[4].done], [false, "open on two lines", true]);
  assert.deepEqual(md.parse("---\nnot a key\n---").map((x) => x.type), ["hr", "p", "hr"], "a rule at the top is a rule");
  assert.ok(!("done" in md.parse("- plain")[0]));
});

test("a fence closes on its own mark; an indented one loses its indent", () => {
  assert.deepEqual(md.parse("````md\n```js\nx\n```\n````\nafter").map((x) => [x.type, x.text]), [["code", "```js\nx\n```"], ["p", undefined]]);
  assert.equal(md.parse("- a\n  ```\n  x\n    y\n  ```")[1].text, "x\n  y");
});

test("a file's wrapped lines are one paragraph; a reply's stay lines", () => {
  const text = "one\ntwo  \nthree\\\nfour";
  assert.deepEqual(md.parse(text, { soft: true })[0].lines.map(md.plain), ["one two", "three", "four"]);
  assert.equal(md.parse(text)[0].lines.length, 4);
});

test("hostile text costs no time and no depth", () => {
  const t = Date.now();
  for (const h of ["**a", "[a", "*a ", "`a", "[![a](b)", "~~a", "[[a]", "**a `", "!["]) for (const n of [9000, 400000]) md.parse(h.repeat(n / h.length));
  md.parse("> ".repeat(20000) + "x");
  const gap = " ".repeat(400000);
  for (const line of ["# a" + gap + "b", "# a" + " #".repeat(200000) + "b", "# " + "#".repeat(400000) + "b", "```" + "a".repeat(400000) + "`", "```" + gap + "`", "- [ ]" + gap + "b", "---" + gap + "b", "|" + gap + "b", "| ".repeat(200000) + "b"]) md.parse(line);
  assert.ok(Date.now() - t < 3000, `${Date.now() - t} ms`);
});

const drawInto = (text, opts) => md.render(fakeDoc(), { children: [], appendChild(c) { this.children.push(c); return c; } }, text, opts);
const flat = (n) => [n, ...(n.children || []).flatMap(flat)];

test("a markdown file opens by the opener alone, never by an address", () => {
  const opened = [];
  const text = "See [the plan](file:///p/plan.md), `docs/a.md` and [code](src/x.go).";
  const all = flat(drawInto(text, { open: (p) => opened.push(p) }));
  const buttons = all.filter((n) => n.tag === "button");
  assert.deepEqual(buttons.map((b) => [b.type, b.title]), [["button", "/p/plan.md"], ["button", "docs/a.md"]]);
  buttons.forEach((b) => b.onclick());
  assert.deepEqual(opened, ["/p/plan.md", "docs/a.md"]);
  const other = all.find((n) => n.tag === "span");
  assert.deepEqual([other.textContent, other.title, other.onclick], ["code", "src/x.go", undefined]);
  const closed = flat(drawInto(text));
  assert.ok(closed.every((n) => n.tag !== "button" && n.tag !== "a" && !n.href), "no opener: text");
  assert.ok(closed.some((n) => n.textContent === "the plan"));
});

test("nothing in a file becomes markup or an address of another kind", () => {
  const all = flat(drawInto("> <img src=x onerror=alert(1)>\n\n- [x] [a](javascript:alert(1)) ![p](javascript:x)\n\n**[b](data:text/html,x)** <https://x.dev/a>", { open() {} }));
  assert.deepEqual(all.filter((n) => n.href).map((n) => n.href), ["https://x.dev/a"]);
  assert.ok(!all.some((n) => n.tag === "img" || n.tag === "button"));
  assert.ok(all.some((n) => n.textContent === "<img src=x onerror=alert(1)>"));
});

test("a heading's closing #s go, others stay; a fence says its language", () => {
  const head = (t) => md.plain(md.parse(t)[0].spans);
  assert.deepEqual(["# A ##", "# A #  ", "## C#", "# A #1", "# A # B"].map(head), ["A", "A", "C#", "A #1", "A # B"]);
  const lang = (t) => md.parse(t)[0].lang;
  assert.deepEqual(["```js\nx", "``` c++ title\nx", "~~~~py\nx", "```\nx"].map(lang), ["js", "c++", "py", ""]);
});
