// threadmd.js: the little of Markdown Claude's replies are written in, read
// into blocks the thread page draws with createElement and textContent.
// Nothing here ever becomes markup: a reply is text from a model that reads
// files and web pages, so the page builds its elements itself and the text
// goes in as text.
//
// Read: fenced code, headings, list items, tables (a header row when the
// second line is |---|, a column's alignment from its colons), paragraphs;
// and inside a line or a table cell `code`, **bold**, [links](https://…)
// and bare web addresses (https://…), which become links too.
// Anything else stays as written.
(function (root) {
  "use strict";

  // One pattern for the four inline forms; the first that matches wins, so
  // an address inside `code` or a [link](…) stays what it is there.
  const inlineRE = /`([^`\n]+)`|\*\*([^*\n]+)\*\*|\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)|(https?:\/\/[^\s<>()[\]`*]+)/g;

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

  // spans splits one line of text into {t: "text"|"code"|"b"|"a", text, href}.
  function spans(text) {
    const out = [];
    let last = 0;
    for (const m of String(text).matchAll(inlineRE)) {
      if (m.index > last) out.push({ t: "text", text: text.slice(last, m.index) });
      if (m[1] != null) out.push({ t: "code", text: m[1] });
      else if (m[2] != null) out.push({ t: "b", text: m[2] });
      else if (m[5] != null) out.push(...bare(m[5]));
      else out.push({ t: "a", text: m[3], href: m[4] });
      last = m.index + m[0].length;
    }
    if (last < text.length) out.push({ t: "text", text: text.slice(last) });
    return out;
  }

  const fenceRE = /^\s*```\s*([\w+-]*)\s*$/;
  const headRE = /^(#{1,6})\s+(.*)$/;
  const itemRE = /^(\s*)([-*]|\d+[.)])\s+(.*)$/;
  const tableRE = /^\s*\|.*\|\s*$/;

  // lineKind says what one line is outside a code fence.
  function lineKind(line) {
    if (fenceRE.test(line)) return "fence";
    if (!line.trim()) return "blank";
    if (headRE.test(line)) return "h";
    if (itemRE.test(line)) return "li";
    return tableRE.test(line) ? "table" : "p";
  }

  // Each kind of line starts a block or goes on with the one before it.
  const starters = {
    h: (line) => { const m = headRE.exec(line); return { type: "h", level: m[1].length, spans: spans(m[2]) }; },
    li: (line) => { const m = itemRE.exec(line); return { type: "li", depth: Math.floor(m[1].length / 2), marker: /\d/.test(m[2]) ? m[2] : "•", spans: spans(m[3]) }; },
    table: (line, prev) => (prev && prev.type === "table" ? (prev.lines.push(line), null) : { type: "table", lines: [line] }),
    p: (line, prev) => (prev && prev.type === "p" && !prev.closed ? (prev.lines.push(spans(line)), null) : { type: "p", lines: [spans(line)] }),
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

  // parse reads a reply into blocks:
  //   {type: "p", lines: [spans…]}   {type: "h", level, spans}
  //   {type: "li", depth, marker, spans}   {type: "code", lang, text}
  //   {type: "table", align: [""|"left"|"center"|"right"…], head: [spans…] or null, rows: [[spans…]…]}
  // A fence still open at the end (the reply is streaming) is a code block
  // so far.
  function parse(text) {
    const out = [];
    let code = null;
    for (const line of String(text || "").split("\n")) {
      if (code) {
        if (fenceRE.test(line)) { out.push(code); code = null; } else code.text += (code.text ? "\n" : "") + line;
        continue;
      }
      const kind = lineKind(line);
      const prev = out[out.length - 1];
      if (kind === "fence") code = { type: "code", lang: fenceRE.exec(line)[1], text: "" };
      else if (kind === "blank") { if (prev) prev.closed = true; } else {
        const made = starters[kind](line, prev && !prev.closed ? prev : null);
        if (made) out.push(made);
      }
    }
    if (code) out.push(code);
    return out.map(({ closed, ...b }) => (b.type === "table" ? tableOf(b.lines) : b));
  }

  const copyIcon = '<svg aria-hidden="true" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="12" height="12" rx="2"></rect><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"></path></svg>';
  const doneIcon = '<svg aria-hidden="true" width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><polyline points="5 12 10 17 19 7"></polyline></svg>';

  // copyCode puts a code block's text on the clipboard and says so on its
  // button. The clipboard API is missing on a plain-http lens (the tailnet
  // name), so it falls back to a hidden textarea and execCommand there.
  async function copyCode(doc, text, btn) {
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
    btn.innerHTML = ok ? doneIcon : copyIcon;
    btn.title = ok ? "Copied" : "Couldn't copy; select the text by hand";
    btn.classList.toggle("copied", ok);
    btn.classList.toggle("failed", !ok);
    clearTimeout(btn._reset);
    btn._reset = setTimeout(() => { btn.innerHTML = copyIcon; btn.title = "Copy"; btn.classList.remove("copied", "failed"); }, 1500);
  }

  // render draws the blocks into parent with doc's createElement.
  function render(doc, parent, text) {
    const el = (tag, cls, t) => { const e = doc.createElement(tag); if (cls) e.className = cls; if (t != null) e.textContent = t; return e; };
    const inline = (box, list) => {
      for (const s of list) {
        if (s.t === "text") box.appendChild(doc.createTextNode(s.text));
        else if (s.t === "code") box.appendChild(el("code", "", s.text));
        else if (s.t === "b") box.appendChild(el("strong", "", s.text));
        else { const a = el("a", "", s.text); a.href = s.href; a.target = "_blank"; a.rel = "noopener noreferrer"; box.appendChild(a); }
      }
      return box;
    };
    const draw = {
      p: (b) => { const p = el("p", "md-p"); b.lines.forEach((l, i) => { if (i) p.appendChild(el("br")); inline(p, l); }); return p; },
      h: (b) => inline(el("div", "md-h md-h" + Math.min(b.level, 3)), b.spans),
      li: (b) => { const li = el("div", "md-li"); li.style.marginLeft = b.depth * 16 + "px"; li.appendChild(el("span", "md-mark", b.marker)); li.appendChild(inline(el("span", "md-item"), b.spans)); return li; },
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
    for (const b of parse(text)) parent.appendChild(draw[b.type](b));
    return parent;
  }

  const api = { spans, parse, render };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadMD = api;
})(typeof window !== "undefined" ? window : this);
