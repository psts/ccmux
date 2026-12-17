// threadmd.js: the little of Markdown Claude's replies are written in, read
// into blocks the thread page draws with createElement and textContent.
// Nothing here ever becomes markup: a reply is text from a model that reads
// files and web pages, so the page builds its elements itself and the text
// goes in as text.
//
// Read: fenced code, headings, list items and task lists, tables (a header
// row when the second line is |---|, a column's alignment from its colons),
// quotes and GitHub's alerts (> [!NOTE]), --- rules, a front matter block at
// the top, paragraphs; and inside a line or a table cell `code`, **bold**,
// *italic*, ~~struck~~, [links](https://…) and bare web addresses
// (https://…), which become links too. A link to a file is a "doc" span:
// the page that can open markdown files gives render an opener; without one
// it is its text. An image is its description.
// Anything else stays as written.
(function (root) {
  "use strict";

  // A line longer than this is drawn as it is: no person wrote it, and the
  // patterns below look ahead.
  const LINE_MAX = 10000;
  const DEEP = 4; // how far bold in a link in a quote … is followed

  // The inline forms, the first that matches at a place wins, so an address
  // inside `code` or a [link](…) stays what it is there. body is what may
  // stand between two marks: code whole, else anything but the mark.
  const code = "`[^`\\n]+`|`(?![^`\\n]*`)";
  const target = "\\(([^()\\n]*(?:\\([^()\\n]*\\)[^()\\n]*)*)\\)";
  const inlineRE = new RegExp([
    "`([^`\\n]+)`", // 1 code
    `\\*\\*(?=\\S)((?:${code}|[^\\n\`*]|\\*(?!\\*)|\\*(?=\\*\\*(?!\\*)))+?)(?<=\\S)\\*\\*(?!\\*)`, // 2 bold
    `(?<![^\\s(\\["'>~*\u2013\u2014])\\*(?=[^\\s*])((?:${code}|[^\\n\`*]|\\*\\*[^*\\n]+\\*\\*)+?)(?<=\\S)\\*(?![\\w*])`, // 3 italic: never in 2*3*4 or src/*.js
    `~~(?=\\S)((?:${code}|[^\\n\`~]|~(?!~))+?)(?<=\\S)~~`, // 4 struck
    `!\\[([^\\]\\n]*)\\]${target}`, // 5 an image's description, 6 its address
    `\\[((?:!\\[[^\\]\\n]*\\]\\([^()\\n]*\\)|\`[^\`\\n]+\`|\\[[^[\\]\\n]*\\]|!(?!\\[)|[^[\\]\\n\`!])+)\\]${target}`, // 7 a link's text, 8 its target
    "(https?:\\/\\/[^\\s<>()[\\]`*]+)", // 9 a bare address
  ].join("|"), "g");

  // Punctuation that ends a sentence after a bare address is not part of it.
  const tailRE = /[.,;:!?'"]+$/;

  // bare is a bare address's spans: the link, then what was only punctuation.
  function bare(url) {
    const tail = (url.match(tailRE) || [""])[0];
    const href = url.slice(0, url.length - tail.length);
    const out = [{ t: "a", text: href, href }];
    if (tail) out.push({ t: "text", text: tail });
    return out;
  }

  const isMD = (path) => /[^/]\.(md|markdown)$/i.test(path);
  const decoded = (s) => { try { return decodeURIComponent(s); } catch (_) { return s; } };

  // fileRef reads a link's target as a file: {path, md}, or null for what
  // is none (another scheme, plain words). A place in it (#L12-L30, :12) is
  // left out: the page opens the file, not the line.
  function fileRef(raw) {
    const isURL = /^file:\/\//i.test(raw);
    let p = raw.replace(/^file:\/\/(localhost)?(?=\/)/i, "").replace(/(?<=.)#.*$/, "").replace(/:\d+(?:[-:]\d+)?$/, "");
    if (/^([a-z][a-z0-9+.-]*:|\/\/|#)/i.test(p)) return null;
    p = decoded(p);
    const md = isMD(p);
    if (!p || /[\u0000-\u001f]/.test(p) || (!md && !isURL && /\s/.test(p))) return null;
    return md || isURL || p.includes("/") || /\.[a-z0-9]{1,8}$/i.test(p) ? { path: p, md } : null;
  }

  // codeRef is the markdown file a `code` names, "" when it is something
  // else: a command that ends in a file's name, a pattern.
  function codeRef(text) {
    if (/[\s*?<>{}|$"'()]/.test(text) || text.startsWith("-")) return "";
    const ref = fileRef(text);
    return ref && ref.md ? ref.path : "";
  }

  // linkSpan is a [text](target) as a span, or null when the target is no
  // place to go: it then stays as it was written.
  function linkSpan(raw) {
    const to = raw.trim().replace(/\s+(?:"[^"]*"|'[^']*')$/, "").replace(/^<(.*)>$/, "$1");
    if (/^https?:\/\/\S+$/i.test(to)) return { t: "a", href: to };
    if (/^#\S+$/.test(to)) return { t: "doc", path: to, md: false }; // a place in this same text
    const ref = fileRef(to);
    return ref && { t: "doc", ...ref };
  }

  // plain is spans as the words a person reads.
  const plain = (list) => list.map((s) => s.text).join("");

  // around is a span with other spans in it: its words, and the spans
  // themselves (kids) when there is more to them than words.
  function around(span, text, depth, inLink) {
    const kids = read(text, depth + 1, inLink);
    const out = { t: span.t, text: plain(kids), ...span };
    if (kids.some((k) => k.t !== "text")) out.kids = kids;
    return out;
  }

  // One maker per form, by its group in inlineRE.
  const makers = [
    [1, (m) => { const path = codeRef(m[1]); return [path ? { t: "code", text: m[1], path } : { t: "code", text: m[1] }]; }],
    [2, (m, d, l) => [around({ t: "b" }, m[2], d, l)]],
    [3, (m, d, l) => [around({ t: "i" }, m[3], d, l)]],
    [4, (m, d, l) => [around({ t: "s" }, m[4], d, l)]],
    [5, (m) => [{ t: "text", text: m[5] }]],
    [7, (m, d, l) => { const s = linkSpan(m[8]); return s ? (l ? read(m[7], d + 1, true) : [around(s, m[7], d, true)]) : [{ t: "text", text: m[0] }]; }],
    [9, (m, d, l) => (l ? [{ t: "text", text: m[9] }] : bare(m[9]))],
  ];

  // join puts words that follow each other into one span.
  function join(list) {
    const out = [];
    for (const s of list) {
      const last = out[out.length - 1];
      if (s.t === "text" && last && last.t === "text") last.text += s.text;
      else if (s.t !== "text" || s.text) out.push(s);
    }
    return out;
  }

  function read(text, depth, inLink) {
    if (depth > DEEP || text.length > LINE_MAX) return text ? [{ t: "text", text }] : [];
    const out = [];
    let last = 0;
    for (const m of text.matchAll(inlineRE)) {
      out.push({ t: "text", text: text.slice(last, m.index) });
      out.push(...makers.find(([g]) => m[g] != null)[1](m, depth, inLink));
      last = m.index + m[0].length;
    }
    out.push({ t: "text", text: text.slice(last) });
    return join(out);
  }

  // spans splits one line of text into {t, text}: "text", "code", "b", "i",
  // "s", "a" (href) and "doc" (path, md: a file, markdown or not). text is
  // always the span's plain words; kids is there when it holds other spans.
  // A code span that names a markdown file carries its path.
  const spans = (text) => read(String(text), 0, false);

  // These run on whole lines of any length, so no two parts next to each
  // other may match the same characters: that costs the length squared.
  const fenceRE = /^(\s*)(`{3,}(?!`)|~{3,}(?!~))([^`]*)$/;
  const langRE = /^\s*([\w+-]*)/;
  const headRE = /^(#{1,6})\s+(.*)$/;
  const itemRE = /^(\s*)([-*+]|\d+[.)])\s+(.*)$/;
  const taskRE = /^\[([ xX])\]\s+(.*)$/;
  const tableRE = /^\s*\|.*\|\s*$/;
  const ruleRE = /^ {0,3}([-*_])(?:\s*\1){2,}\s*$/;
  const quoteRE = /^ {0,3}>\s?(.*)$/;
  const alertRE = /^\s*\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\]\s*$/i;

  const kinds = [["hr", ruleRE], ["quote", quoteRE], ["h", headRE], ["li", itemRE], ["table", tableRE]];

  // lineKind says what one line is outside a code fence.
  function lineKind(line) {
    if (fenceRE.test(line)) return "fence";
    if (!line.trim()) return "blank";
    const hit = kinds.find(([, re]) => re.test(line));
    return hit ? hit[0] : "p";
  }

  // headText is a heading's words without the #s that may close it.
  function headText(text) {
    const t = text.trimEnd();
    let end = t.length;
    while (t[end - 1] === "#") end--;
    return /\s/.test(t[end - 1] || "") ? t.slice(0, end).trimEnd() : t;
  }

  // goesOn adds line to prev when it is of the same type, else starts made.
  const goesOn = (type, line, prev) => (prev && prev.type === type ? (prev.raw.push(line), null) : { type, raw: [line] });

  // Each kind of line starts a block or goes on with the one before it.
  const starters = {
    hr: () => ({ type: "hr" }),
    h: (line) => { const m = headRE.exec(line); return { type: "h", level: m[1].length, spans: spans(headText(m[2])) }; },
    li: (line) => {
      const m = itemRE.exec(line), task = taskRE.exec(m[3]);
      const li = { type: "li", depth: Math.floor(m[1].length / 2), marker: /\d/.test(m[2]) ? m[2] : "•", raw: [task ? task[2] : m[3]] };
      return task ? { ...li, done: task[1] !== " " } : li;
    },
    quote: (line, prev) => goesOn("quote", quoteRE.exec(line)[1], prev),
    table: (line, prev) => goesOn("table", line, prev),
    // An indented line right under a list item is the item's next line.
    p: (line, prev) => (prev && prev.type === "li" && /^\s{2,}/.test(line) ? (prev.raw.push(line.trim()), null) : goesOn("p", line, prev)),
  };

  // cells splits one table row on its pipes (a \\| is a pipe in the text),
  // without the ones at its two ends.
  function cells(line) {
    const inner = line.trim().replace(/^\|/, "").replace(/(?<!\\)\|$/, "");
    return inner.split(/(?<!\\)\|/).map((c) => c.replace(/\\\|/g, "|").trim());
  }

  const sepRE = /^:?-+:?$/;

  // alignOf is a column's alignment from its separator cell.
  function alignOf(sep) {
    const l = sep.startsWith(":"), r = sep.endsWith(":");
    return l && r ? "center" : r ? "right" : l ? "left" : "";
  }

  // tableOf turns a table's lines into its rows of spans: a header when the
  // second line is the |---| row as wide as the first (a narrower one is
  // still being typed), every row as wide as the widest.
  function tableOf(lines) {
    let rows = lines.map(cells);
    const sep = rows.length > 1 && rows[1].length === rows[0].length && rows[1].every((c) => sepRE.test(c)) ? rows[1] : null;
    const head = sep ? rows[0] : null;
    rows = sep ? rows.slice(2) : rows;
    const width = Math.max(head ? head.length : 0, ...rows.map((r) => r.length));
    const fill = (r) => Array.from({ length: width }, (_, i) => spans(r[i] || ""));
    const align = Array.from({ length: width }, (_, i) => (sep && sep[i] ? alignOf(sep[i]) : ""));
    return { type: "table", align, head: head ? fill(head) : null, rows: rows.map(fill) };
  }

  // lead takes a front matter block off the top: "---", lines of "key: …",
  // "---". null when the text starts any other way.
  function lead(lines) {
    if (lines[0] !== "---" || !/^[\w-]+:/.test(lines[1] || "")) return null;
    const end = lines.slice(0, 100).indexOf("---", 1);
    return end > 0 ? { type: "front", text: lines.slice(1, end).join("\n"), size: end + 1 } : null;
  }

  // flow is a paragraph's lines as a file means them: one line that the
  // page wraps, broken only where a line ends in two spaces or a backslash.
  function flow(raw) {
    const out = [];
    let open = false;
    for (const line of raw) {
      const words = line.trim().replace(/\\$/, "");
      if (open) out[out.length - 1] += " " + words; else out.push(words);
      open = !/(  |\\)$/.test(line);
    }
    return out;
  }

  // finish turns a block's raw lines into what is drawn.
  const finish = {
    p: (b, o) => ({ type: "p", lines: (o.soft ? flow(b.raw) : b.raw).map(spans) }),
    li: ({ raw, ...b }) => ({ ...b, spans: spans(raw.join(" ")) }),
    table: (b) => tableOf(b.raw),
    quote: (b, o, depth) => {
      const alert = alertRE.exec(b.raw[0]);
      return { type: "quote", alert: alert ? alert[1].toLowerCase() : "", blocks: blocksOf(alert ? b.raw.slice(1) : b.raw, o, depth + 1) };
    },
  };

  // fenced takes one line of an open code block; it says whether that line
  // closed it: the same mark, as long as the one that opened it.
  function fenced(code, line) {
    const m = /^\s*(`{3,}|~{3,})\s*$/.exec(line);
    if (m && m[1][0] === code.mark[0] && m[1].length >= code.mark.length) return true;
    code.raw.push(line.startsWith(code.indent) ? line.slice(code.indent.length) : line.trimStart());
    return false;
  }

  function opened(line) {
    const m = fenceRE.exec(line);
    return { type: "code", lang: langRE.exec(m[3])[1], indent: m[1], mark: m[2], raw: [] };
  }

  const codeOf = (c) => ({ type: "code", lang: c.lang, text: c.raw.join("\n") });

  function blocksOf(lines, o, depth) {
    if (depth > DEEP) return [{ type: "p", lines: lines.map((l) => [{ t: "text", text: l }]) }];
    const out = [];
    let code = null;
    for (const line of lines) {
      if (code) {
        if (fenced(code, line)) { out.push(codeOf(code)); code = null; }
        continue;
      }
      const kind = lineKind(line);
      const prev = out[out.length - 1];
      if (kind === "fence") code = opened(line);
      else if (kind === "blank") { if (prev) prev.closed = true; } else {
        const made = starters[kind](line, prev && !prev.closed ? prev : null);
        if (made) out.push(made);
      }
    }
    if (code) out.push(codeOf(code));
    return out.map(({ closed, ...b }) => (finish[b.type] ? finish[b.type](b, o, depth) : b));
  }

  // parse reads a text into blocks:
  //   {type: "p", lines: [spans…]}   {type: "h", level, spans}
  //   {type: "li", depth, marker, spans, done: only on a task}
  //   {type: "code", lang, text}   {type: "hr"}   {type: "front", text}
  //   {type: "quote", alert: "" or "note"…, blocks}
  //   {type: "table", align: [""|"left"|"center"|"right"…], head: [spans…] or null, rows: [[spans…]…]}
  // A fence still open at the end (the reply is streaming) is a code block
  // so far. opts.soft reads it as a file: a line end in a paragraph is a
  // space, where in a reply it is a new line.
  function parse(text, opts) {
    const lines = String(text || "").replace(/\r\n?/g, "\n").split("\n");
    const front = lead(lines);
    const rest = blocksOf(front ? lines.slice(front.size) : lines, opts || {}, 0);
    return front ? [{ type: "front", text: front.text }, ...rest] : rest;
  }

  const copyIcon = '<svg aria-hidden="true" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="12" height="12" rx="2"></rect><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"></path></svg>';
  const doneIcon = '<svg aria-hidden="true" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><polyline points="5 12 10 17 19 7"></polyline></svg>';

  // copy puts text on the clipboard and answers whether it is there. The
  // clipboard API is missing on a plain-http lens (the tailnet name), so it
  // falls back to a hidden textarea and execCommand there.
  async function copy(doc, text) {
    let ok = false;
    try {
      if (root.navigator && root.navigator.clipboard && root.isSecureContext) { await root.navigator.clipboard.writeText(text); ok = true; }
    } catch (e) { ok = false; }
    if (!ok) {
      const t = doc.createElement("textarea");
      t.value = text; t.setAttribute("readonly", ""); t.style.position = "fixed"; t.style.opacity = "0";
      doc.body.appendChild(t); t.select();
      try { ok = doc.execCommand("copy"); } catch (e) { ok = false; }
      t.remove();
    }
    return ok;
  }

  // copyCode copies a code block's text and says so on its button.
  async function copyCode(doc, text, btn) {
    const ok = await copy(doc, text);
    btn.innerHTML = ok ? doneIcon : copyIcon;
    btn.title = ok ? "Copied" : "Couldn't copy; select the text by hand";
    btn.classList.toggle("copied", ok);
    btn.classList.toggle("failed", !ok);
    clearTimeout(btn._reset);
    btn._reset = setTimeout(() => { btn.innerHTML = copyIcon; btn.title = "Copy"; btn.classList.remove("copied", "failed"); }, 1500);
  }

  const tags = { code: "code", b: "strong", i: "em", s: "del" };
  const alerts = { note: "Note", tip: "Tip", important: "Important", warning: "Warning", caution: "Caution" };

  // render draws the blocks into parent with doc's createElement. opts:
  // open(path), which makes every markdown file named a button that opens
  // it; soft, to read the text as a file (parse).
  function render(doc, parent, text, opts) {
    const o = opts || {};
    const el = (tag, cls, t) => { const e = doc.createElement(tag); if (cls) e.className = cls; if (t != null) e.textContent = t; return e; };
    const opener = (path) => {
      const b = el("button", "md-doc"); b.type = "button"; b.title = path;
      b.onclick = () => o.open(path);
      return b;
    };
    const words = (e, s) => { if (s.kids) return inline(e, s.kids); e.textContent = s.text; return e; };
    const drawn = {
      text: (s) => doc.createTextNode(s.text),
      a: (s) => { const a = el("a"); a.href = s.href; a.target = "_blank"; a.rel = "noopener noreferrer"; return words(a, s); },
      doc: (s) => { if (s.md && o.open) return words(opener(s.path), s); const e = el("span", "md-path"); e.title = s.path; return words(e, s); },
      code: (s) => { const c = el("code", "", s.text); if (!s.path || !o.open) return c; const b = opener(s.path); b.appendChild(c); return b; },
    };
    const inline = (box, list) => {
      for (const s of list) box.appendChild(drawn[s.t] ? drawn[s.t](s) : words(el(tags[s.t]), s));
      return box;
    };
    const mark = (b) => {
      if (b.done === undefined) return el("span", "md-mark", b.marker);
      const box = el("span", "md-task" + (b.done ? " done" : ""), b.done ? "✓" : ""); // drawn, not a checkbox: nothing here edits the file
      box.setAttribute("role", "img"); box.setAttribute("aria-label", b.done ? "Done" : "Not done");
      return box;
    };
    const draw = {
      p: (b) => { const p = el("p", "md-p"); b.lines.forEach((l, i) => { if (i) p.appendChild(el("br")); inline(p, l); }); return p; },
      h: (b) => { const h = inline(el("div", "md-h md-h" + Math.min(b.level, 3)), b.spans); h.setAttribute("role", "heading"); h.setAttribute("aria-level", String(b.level)); return h; },
      li: (b) => { const li = el("div", "md-li"); li.style.marginLeft = b.depth * 16 + "px"; li.appendChild(mark(b)); li.appendChild(inline(el("span", "md-item"), b.spans)); return li; },
      hr: () => el("hr", "md-hr"),
      front: (b) => el("div", "md-front", b.text),
      quote: (b) => {
        const q = el("div", "md-quote" + (b.alert ? " md-alert " + b.alert : ""));
        if (b.alert) q.appendChild(el("div", "md-alert-name", alerts[b.alert]));
        return all(q, b.blocks);
      },
      code: (b) => {
        const pre = el("pre", "md-code"); if (b.lang) pre.dataset.lang = b.lang; pre.appendChild(el("code", "", b.text));
        const btn = el("button", "md-copy"); btn.type = "button"; btn.title = "Copy"; btn.setAttribute("aria-label", "Copy"); btn.innerHTML = copyIcon; // a fixed icon, no data in it
        btn.onclick = () => copyCode(doc, b.text, btn);
        const box = el("div", "md-code-box"); box.appendChild(pre); box.appendChild(btn);
        return box;
      },
      table: (b) => {
        const row = (tag, list) => { const tr = el("tr"); list.forEach((c, i) => { const td = inline(el(tag), c); if (b.align[i]) td.style.textAlign = b.align[i]; tr.appendChild(td); }); return tr; };
        const table = el("table", "md-table");
        if (b.head) table.appendChild(el("thead")).appendChild(row("th", b.head));
        const body = table.appendChild(el("tbody"));
        b.rows.forEach((r) => body.appendChild(row("td", r)));
        const wrap = el("div", "md-table-wrap"); // a wide table scrolls, the page does not
        wrap.appendChild(table);
        return wrap;
      },
    };
    const all = (box, blocks) => { for (const b of blocks) box.appendChild(draw[b.type](b)); return box; };
    return all(parent, parse(text, o));
  }

  const api = { spans, parse, render, plain, fileRef, isMD, copy };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadMD = api;
})(typeof window !== "undefined" ? window : this);
