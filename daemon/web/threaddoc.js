// threaddoc.js: which of a conversation's files are documents: markdown a
// session wrote for the person to read. Such a file gets one card under the
// turn that made it, however often that turn changed it; the links in a
// reply open any markdown file, card or not (threadmd.js).
//
// A card is for:
//   - a file in the session's own document folders: an Antigravity brain
//     folder, a Claude scratchpad, ~/.claude/plans, the window's shared
//     folder. A brain file its metadata calls not for the person has none
//     (cardOf: the daemon says so when it reads the file);
//   - a new file in the repo that the same turn's reply links.
// Not for a change to a file the repo had, Claude's memory, a skill, or
// what Antigravity keeps for itself.
//
// Plain functions (threaddoc_test.js); threaddoccards.js reads the files,
// threaddocctl.js shows them.
(function (root) {
  "use strict";
  const node = typeof module !== "undefined" && module.exports;
  const Work = node ? require("./threadwork.js") : root.ccmuxThreadWork;
  const MD = node ? require("./threadmd.js") : root.ccmuxThreadMD;

  // tidy is an absolute path without its "." and ".." steps.
  function tidy(path) {
    const out = [];
    for (const step of path.split("/")) {
      if (step === "..") out.pop();
      else if (step && step !== ".") out.push(step);
    }
    return "/" + out.join("/");
  }

  // from is path as a link in a text that stands in the folder dir means it.
  const from = (dir, path) => (/^(\/|~\/)/.test(path) ? path : tidy(dir + "/" + path));
  const folderOf = (path) => path.slice(0, path.lastIndexOf("/")) || "/";
  const nameOf = (path) => path.slice(path.lastIndexOf("/") + 1);

  // Never a document for the person, wherever it is.
  const inner = [
    /\/\.system_generated\//, /\/antigravity-cli\/brain\/[^/]+\/scratch\//, /\/\.claude\/projects\//, /\/SKILL\.md$/i,
  ];
  // The folders a session writes documents in.
  const own = [
    /\/\.gemini\/antigravity-cli\/brain\/[^/]+\//, /^\/tmp\/claude-\d+\/[^/]+\/[^/]+\/scratchpad\//,
    /\/\.claude\/plans\//, /\/\.ccmux\/windows\/[^/]+\/shared\//,
  ];
  const hits = (list, path) => list.some((re) => re.test(path));

  // createdBy says a finished call made a new file: what it wrote took
  // nothing out and started from nothing, and the tool does not say it
  // updated one.
  function createdBy(part) {
    const st = part.state || {}, d = st.diff;
    if (!d || d.removed || (d.hunks && d.hunks[0] && d.hunks[0].oldStart)) return false;
    return /^(Write|write_file|create_file|write_to_file)$/.test(part.tool) && !/\bupdated\b/.test(String(st.output || ""));
  }

  // writes is every finished change to a markdown file in turns, in order.
  function writes(turns) {
    const out = [];
    for (const t of turns || []) for (const p of t.parts || []) {
      if (p.type !== "tool" || Work.family(p.tool) !== "edit" || !p.state || p.state.status !== "completed") continue;
      const path = Work.pathOf(p.state.input).replace(/^file:\/\//, "");
      if (path.startsWith("/") && MD.isMD(path)) out.push({ id: p.id, path: tidy(path), made: createdBy(p) });
    }
    return out;
  }

  // lastWrite is the id of the last change to path in turns, "" for none.
  const lastWrite = (turns, path) => writes(turns).filter((w) => w.path === path).map((w) => w.id).pop() || "";

  // linked is every markdown file a reply in turns names, as a link or in
  // `code`, by each folder it could be relative to.
  function linked(turns, dirs) {
    const out = new Set();
    const spans = (list) => list.forEach((s) => {
      if (s.path && s.md !== false) dirs.forEach((d) => out.add(from(d, s.path)));
      if (s.kids) spans(s.kids);
    });
    const blocks = (list) => list.forEach((b) => {
      (b.lines || []).forEach(spans);
      if (b.spans) spans(b.spans);
      if (b.head) b.head.forEach(spans);
      (b.rows || []).forEach((r) => r.forEach(spans));
      if (b.blocks) blocks(b.blocks);
    });
    for (const t of turns) {
      if (t.info.role !== "assistant") continue;
      for (const p of t.parts || []) if (p.type === "text" && p.text) blocks(MD.parse(p.text));
    }
    return out;
  }

  // rounds cuts turns where a prompt starts a new one. A turn Claude Code
  // wrote itself (a hook, a skill's text) is inside one.
  function rounds(turns) {
    const out = [];
    for (const t of turns || []) {
      if (!out.length || (t.info.role === "user" && !t.info.synthetic)) out.push([]);
      out[out.length - 1].push(t);
    }
    return out;
  }

  // documents is the files one round gets a card for, in the order they
  // were first written: {id, path, writes: the ids of its changes}. dirs is
  // the session's folders (its worktree, its repo).
  function documents(round, dirs) {
    const byPath = new Map();
    for (const w of writes(round)) {
      if (hits(inner, w.path)) continue;
      const had = byPath.get(w.path);
      if (had) had.writes.push(w.id); else byPath.set(w.path, { id: w.id, path: w.path, made: w.made, writes: [w.id] });
    }
    const all = [...byPath.values()];
    const names = all.some((d) => d.made && !hits(own, d.path)) ? linked(round, dirs) : null;
    return all.filter((d) => hits(own, d.path) || (d.made && names.has(d.path) && dirs.some((dir) => d.path.startsWith(dir + "/"))))
      .map(({ made, ...d }) => d);
  }

  // titleOf is a document's first heading, else its name.
  function titleOf(content, name) {
    const h = MD.parse(String(content).slice(0, 20000)).find((b) => b.type === "h");
    return (h && MD.plain(h.spans).trim()) || name;
  }

  const sizeText = (n) => (n < 1024 ? `${n} B` : n < 1024 * 1024 ? `${Math.round(n / 1024)} KB` : `${(n / 1024 / 1024).toFixed(1)} MB`);

  // cardOf is what a card says of a document the daemon read; null for one
  // that is not for the person, or an answer that is no document.
  function cardOf(view) {
    if (!view || typeof view.content !== "string" || view.userFacing === false) return null;
    return { title: titleOf(view.content, view.name), size: sizeText(view.size || 0), at: view.modifiedAt || 0 };
  }

  // The reader's width beside the chat: both keep what they need to be
  // read. avail is the room right of the sidebar. 0 means there is no room
  // for both, and the file takes the whole window.
  const CHAT_MIN = 420, READER_MIN = 380;
  function widthFor(avail, wanted) {
    if (avail < CHAT_MIN + READER_MIN) return 0;
    return Math.round(Math.min(avail - CHAT_MIN, Math.max(READER_MIN, wanted || avail / 2)));
  }

  // The width a person dragged to is kept as a share of the room, so the
  // reader grows and shrinks with the window. shareOf makes what is saved;
  // wantedOf reads it back as pixels for this room (0: the usual half). A
  // saved value over 1 is a pixel width from before shares.
  function shareOf(width, avail) {
    return width > 0 && avail > 0 ? String(Math.round((width / avail) * 10000) / 10000) : "";
  }
  function wantedOf(saved, avail) {
    const n = Number.parseFloat(saved || "");
    if (!Number.isFinite(n) || n <= 0) return 0;
    return n <= 1 ? n * avail : n;
  }

  const api = { tidy, from, folderOf, nameOf, writes, lastWrite, linked, rounds, documents, titleOf, sizeText, cardOf, widthFor, shareOf, wantedOf, CHAT_MIN, READER_MIN };
  if (node) module.exports = api;
  else root.ccmuxThreadDoc = api;
})(typeof window !== "undefined" ? window : this);
