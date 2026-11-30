// threadattach.js: files attached to a message that are not pictures (a
// PDF, a markdown file, a spreadsheet). A picture goes to Claude inside the
// prompt (threadimage.js); a file is uploaded to the session's media folder
// (api/sessionattach.go) and the prompt ends with one line per file saying
// its name and where it is, which Claude opens with its Read tool. The
// conversation keeps those lines as part of the person's words, so the page
// reads them back out (split) to draw a chip in their place, live and after
// a restart alike, and Edit leaves them out of the box. Plain functions
// (threadattach_test.js).
(function (root) {
  "use strict";

  // pictures are the kinds threadimage.js can draw and send as a picture;
  // any other file, an SVG or a HEIC included, is attached as a file.
  const pictures = new Set(["image/png", "image/jpeg", "image/gif", "image/webp", "image/bmp", "image/avif"]);
  const LINE = /^\[Attached file: (.+) \((\/[^()\n]*)\)\]$/;
  const MAX_TITLE = 120;

  function isPicture(file) {
    return pictures.has(file && file.type);
  }

  // all is every file in a paste, a drop or a picker, in order.
  function all(dt) {
    return [...((dt && dt.files) || [])];
  }

  // title is a file's name as the note says it: one line, no brackets, not
  // too long, so the note stays one line that split can read back.
  function title(name) {
    const t = String(name || "").replace(/[\u0000-\u001f\u007f[\]]/g, " ").replace(/\s+/g, " ").trim();
    return (t.length > MAX_TITLE ? t.slice(0, MAX_TITLE - 1) + "…" : t) || "file";
  }

  // line is the note for one stored file: {title, path}.
  function line(f) {
    return `[Attached file: ${title(f.title)} (${f.path})]`;
  }

  // withNotes is the prompt's text with a line for each attached file
  // after it.
  function withNotes(text, files) {
    if (!files || !files.length) return text;
    const notes = files.map(line).join("\n");
    return text ? text + "\n\n" + notes : notes;
  }

  // split takes the attached-file lines off the end of a message: the
  // person's own words, and the files as {title, path}.
  function split(text) {
    const lines = String(text || "").split("\n");
    const attached = [];
    while (lines.length) {
      const m = LINE.exec(lines[lines.length - 1]);
      if (!m) break;
      attached.unshift({ title: m[1], path: m[2] });
      lines.pop();
    }
    if (!attached.length) return { text: String(text || ""), attached };
    return { text: lines.join("\n").replace(/\s+$/, ""), attached };
  }

  const api = { isPicture, all, title, line, withNotes, split };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadAttach = api;
})(typeof window !== "undefined" ? window : this);
