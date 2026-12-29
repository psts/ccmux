// threaddocctl.js: the reader. A markdown file the session wrote or linked
// opens beside the chat, in the right panel's place and wider; where the
// window has no room for both (a phone, a narrow window) it fills the
// screen, and Back closes it. It reads GET /v1/sessions/{id}/document,
// shows the file through threadmd.js, and reads it again when the session
// changed it, keeping the reader's place.
(function (root) {
  "use strict";
  const node = typeof module !== "undefined" && module.exports;
  const Doc = node ? require("./threaddoc.js") : root.ccmuxThreadDoc;
  const MD = node ? require("./threadmd.js") : root.ccmuxThreadMD;
  const Dash = node ? require("./threaddash.js") : root.ccmuxThreadDash;
  const KEY = "ccmux-doc-width";

  // create wires the panel. d: {doc, page, panel, main (elements), read(path),
  // session() → its id, hold(change) (runs change, keeps the chat's place),
  // changed() (draw the page), learn(path, view), ago(ms), avail() (the room
  // right of the sidebar, none on a phone), history, entry() (the history
  // state of a view, threadphone.js), storage(), later(fn, ms)}.
  function create(d) {
    const st = { path: "", view: null, error: "", back: [], asked: 0, reading: false, seen: null, last: "", busy: false, full: false, entry: false, repo: null, feedback: "", pickedTarget: "", barSig: "" };
    const el = (tag, cls, text) => { const e = d.doc.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; };
    const button = (cls, text, label, fn) => { const b = el("button", cls, text); b.type = "button"; b.title = label; b.setAttribute("aria-label", label); b.onclick = fn; return b; };
    const isOpen = () => !!st.path;

    const ui = build();
    function build() {
      const grip = el("div", "doc-grip");
      grip.title = "Drag to resize. Double-click for the usual width.";
      const back = button("doc-btn doc-back hidden", "‹", "Back to the last document", goBack);
      const name = el("div", "doc-name"), when = el("div", "doc-when");
      const copy = button("doc-btn doc-copy", "Copy", "Copy the markdown", copyAll);
      const close = button("doc-btn doc-close", "✕", "Close", closeIt);
      const head = el("div", "doc-head"), title = el("div", "doc-title");
      title.append(name, when);
      head.append(back, title, copy, close);
      const bar = el("div", "doc-bar hidden");
      const note = el("div", "doc-note hidden");
      note.setAttribute("role", "status");
      const body = el("div", "doc-body");
      body.tabIndex = 0;
      d.panel.append(grip, head, bar, note, body);
      dragBy(grip);
      return { back, name, when, copy, bar, note, body };
    }

    // --- reading ---

    async function load(place) {
      const asked = ++st.asked, path = st.path, repo = st.repo;
      st.reading = true;
      if (st.view) st.seen = st.last;
      const req = repo ? repo.read() : d.read(path);
      const got = await req.then((view) => ({ view }), (e) => ({ error: e.message || "no answer" }));
      if (asked !== st.asked) return; // closed, or another file was opened
      st.reading = false;
      if (got.view && typeof got.view.content !== "string") got.error = "The file could not be read";
      if (got.error) { st.error = got.error; draw(); return; }
      const same = st.view && st.view.content === got.view.content;
      Object.assign(st, { view: got.view, error: "" });
      if (!same) text(place);
      draw();
      if (!repo) d.learn(got.view.path, got.view);
      d.changed();
    }

    // text draws the file anew, with the reader where they were.
    function text(place) {
      const at = place === undefined ? ui.body.scrollTop : place;
      ui.body.textContent = "";
      const openLink = st.repo ? null : openFrom;
      ui.body.appendChild(MD.render(d.doc, el("div", "md doc-text"), st.view.content, { soft: true, open: openLink }));
      ui.body.scrollTop = at || 0;
    }

    function pickTarget(targets, author) {
      const picked = targets.find((t) => t.id === st.pickedTarget) || (Dash ? Dash.pickReviewer(targets, author) : targets[0]) || null;
      if (picked) st.pickedTarget = picked.id;
      return picked;
    }

    function barMeta(docView) {
      const meta = el("div", "doc-bar-meta");
      const badge = Dash && Dash.statusBadge(docView.status);
      if (badge) meta.append(el("span", "dash-badge" + (badge.cls ? " " + badge.cls : ""), badge.text));
      if (docView.tracked) meta.append(el("span", "dash-badge git", "git"));
      if (docView.author) meta.append(el("span", "doc-bar-author", docView.author));
      if (st.feedback) meta.append(el("span", "doc-bar-feedback", st.feedback));
      return meta;
    }

    function reviewControls(targets, picked, docView) {
      const out = [];
      const reviewBtn = button("doc-btn doc-review", `Ask ${picked.label} to review`, `Ask ${picked.label} to review`, async () => {
        const cur = targets.find((t) => t.id === st.pickedTarget) || picked;
        reviewBtn.disabled = true;
        try { await st.repo.onReview(cur, docView); } catch (e) { st.error = e.message || "Could not send"; draw(); }
        reviewBtn.disabled = false;
      });
      if (targets.length > 1) {
        const pick = el("select", "doc-pick");
        pick.setAttribute("aria-label", "Co-worker to ask for review");
        for (const t of targets) {
          const opt = el("option", "", t.label);
          opt.value = t.id;
          pick.appendChild(opt);
        }
        pick.value = picked.id;
        pick.onchange = () => {
          st.pickedTarget = pick.value;
          const cur = targets.find((t) => t.id === pick.value) || picked;
          reviewBtn.textContent = `Ask ${cur.label} to review`;
        };
        out.push(pick);
      }
      out.push(reviewBtn);
      return out;
    }

    function taskButton(docView) {
      const taskBtn = button("doc-btn doc-primary doc-maketask", "Make task", "Add a to-do and send to planner", async () => {
        taskBtn.disabled = true;
        try {
          const msg = await st.repo.onMakeTask(docView);
          st.feedback = msg || "Sent to planner";
          st.error = "";
          draw();
        } catch (e) {
          st.error = e.message || "Could not make task";
          draw();
        }
        taskBtn.disabled = false;
      });
      return taskBtn;
    }

    function deleteButton(docView) {
      const delBtn = button("doc-btn doc-danger doc-delete", "Delete", "Delete this document", async () => {
        delBtn.disabled = true;
        try { await st.repo.onDelete(docView); } catch (e) { st.error = e.message || "Could not delete"; draw(); }
        delBtn.disabled = false;
      });
      return delBtn;
    }

    function barActions(targets, picked, docView) {
      const acts = el("div", "doc-bar-acts");
      if (picked && st.repo.onReview) acts.append(...reviewControls(targets, picked, docView));
      if (st.repo.onMakeTask) acts.append(taskButton(docView));
      if (st.repo.onDelete) acts.append(deleteButton(docView));
      return acts;
    }

    // drawBar renders metadata and actions (Ask to review, Make task, Delete)
    // when viewing a Dashboard repo doc.
    function drawBar() {
      if (!st.repo || !st.view) {
        ui.bar.classList.add("hidden");
        st.barSig = "";
        return;
      }
      const docView = { ...st.repo, ...st.view };
      const targets = st.repo.targets ? st.repo.targets() : [];
      const picked = pickTarget(targets, docView.author);
      const sig = JSON.stringify([st.repo.wsId, st.repo.name, docView.status, docView.author, docView.tracked, targets.map((t) => [t.id, t.label]), st.pickedTarget, st.feedback]);
      ui.bar.classList.remove("hidden");
      if (sig === st.barSig) return;
      st.barSig = sig;
      ui.bar.textContent = "";
      ui.bar.append(barMeta(docView), barActions(targets, picked, docView));
    }

    // draw is everything but the text: the head, actions bar, and what went wrong.
    function draw() {
      const repoTitle = st.repo && ((st.view && st.view.title) || st.repo.title);
      ui.name.textContent = repoTitle || Doc.nameOf(st.path);
      ui.name.title = (st.view && st.view.path) || st.path;
      const ts = st.view && (st.view.updated || st.view.modifiedAt);
      ui.when.textContent = st.view ? `Updated ${d.ago(ts)}` : st.error ? "" : "Opening…";
      ui.back.classList.toggle("hidden", !st.back.length);
      ui.copy.classList.toggle("hidden", !st.view);
      drawBar();
      const stale = st.view ? `Not read again: ${st.error}. This is the text from before.` : st.error + ".";
      ui.note.textContent = st.error ? stale.replace(/\.\./g, ".") : "";
      ui.note.classList.toggle("hidden", !st.error);
    }

    // put has the reader show path from the start of it.
    function put(path, place) {
      Object.assign(st, { path, view: null, error: "", seen: null, last: "", barSig: "" });
      ui.body.textContent = "";
      draw();
      load(place || 0);
    }

    // open shows a file a link or a card in the chat names.
    function open(path) {
      if (!d.session()) return;
      const was = isOpen();
      st.back = [];
      if (was && !st.repo && (path === st.path || (st.view && path === st.view.path))) { load(); draw(); return; }
      Object.assign(st, { repo: null, feedback: "", pickedTarget: "", barSig: "" });
      put(path);
      if (!was) show();
      d.changed();
    }

    // openRepoDoc shows a shared Dashboard repo doc with review/task/delete actions.
    function openRepoDoc(spec) {
      if (!spec || !spec.name) return;
      const was = isOpen();
      if (was && st.repo && st.repo.wsId === spec.wsId && st.repo.name === spec.name) {
        st.repo = spec;
        load();
        draw();
        return;
      }
      st.back = [];
      Object.assign(st, { repo: spec, feedback: "", pickedTarget: "", barSig: "" });
      put(spec.path || spec.name);
      if (!was) show();
      d.changed();
    }

    // openFrom follows a link in the file on screen, from its own folder.
    function openFrom(path) {
      st.back.push({ path: st.path, at: ui.body.scrollTop });
      put(Doc.from(Doc.folderOf(st.view.path), path));
      d.changed();
    }

    function goBack() {
      const last = st.back.pop();
      if (!last) return;
      put(last.path, last.at);
      d.changed();
    }

    // watch hears every draw of the page: the file is read again when the
    // session changed it, and when a turn ends (a command can have).
    function watch(turns, busy) {
      const ended = st.busy && !busy;
      st.busy = busy;
      if (!isOpen() || st.repo) return;
      st.last = Doc.lastWrite(turns, st.view ? st.view.path : st.path);
      if (st.seen === null) st.seen = st.last;
      if (!st.reading && st.view && (ended || st.last !== st.seen)) load();
    }

    async function copyAll() {
      if (!st.view) return;
      const ok = await MD.copy(d.doc, st.view.content);
      ui.copy.textContent = ok ? "Copied" : "Not copied";
      d.later(() => { ui.copy.textContent = "Copy"; }, 1500);
    }

    // --- its place on the page ---

    // layout puts the panel beside the chat, or over the window where
    // there is no room for both.
    function layout() {
      if (!isOpen()) return;
      const width = Doc.widthFor(d.avail(), wanted()), was = st.full;
      st.full = !width;
      d.page.classList.toggle("doc-side", !st.full);
      d.page.classList.toggle("doc-full", st.full);
      d.panel.style.width = width ? width + "px" : "";
      d.main.inert = st.full; // under it: not for the Tab key
      if (st.full && !was) ui.body.focus({ preventScroll: true });
      if (!st.full || st.entry) return;
      // After a reload, or Forward, the page already stands at such an entry.
      if (!(d.history.state && d.history.state.doc)) d.history.pushState({ ...d.entry(), doc: true }, "");
      st.entry = true;
    }

    function show() {
      d.hold(() => { d.panel.classList.remove("hidden"); layout(); });
    }

    // hide closes the reader; the history is left as it is.
    function hide() {
      if (!isOpen()) return;
      st.asked++;
      Object.assign(st, { path: "", view: null, error: "", back: [], reading: false, full: false, repo: null, feedback: "", pickedTarget: "", barSig: "" });
      d.hold(() => {
        d.panel.classList.add("hidden");
        d.page.classList.remove("doc-side", "doc-full");
        d.main.inert = false;
        ui.bar.classList.add("hidden");
        ui.body.textContent = "";
      });
      d.changed();
    }

    // closeIt is the ×, Escape and the swipe: through the history where the
    // reader has an entry there, so that Back is not left with one that
    // does nothing.
    function closeIt() {
      if (st.entry && d.history.state && d.history.state.doc) d.history.back();
      else hide();
    }

    // popped hears the browser's Back and Forward; here says the address is
    // still the conversation on screen. True when the conversation stays as
    // it is: Back only closed the reader, or Forward came to where one was.
    function popped(state, here) {
      const on = !!(state && state.doc);
      const mine = here && (on || st.entry);
      st.entry = on && here;
      if (mine && !on) hide();
      return mine;
    }

    // left is another session on screen: what was open belonged to the last.
    function left() {
      hide();
      st.entry = false;
    }

    // over closes a reader that fills the screen; true when there was one.
    function over() {
      if (!isOpen() || !st.full) return false;
      closeIt();
      return true;
    }

    function escape() {
      if (!isOpen()) return false;
      closeIt();
      return true;
    }

    // --- its width, this browser's own ---

    function wanted() {
      return Doc.wantedOf(d.storage() && d.storage().getItem(KEY), d.avail());
    }

    function keep(width) {
      try { if (width) d.storage().setItem(KEY, Doc.shareOf(width, d.avail())); else d.storage().removeItem(KEY); } catch (_) { /* storage blocked: this visit only */ }
    }

    function dragBy(grip) {
      let edge = 0; // the panel's right edge, while it is dragged
      const to = (e) => Doc.widthFor(d.avail(), Math.max(1, edge - e.clientX));
      grip.addEventListener("pointerdown", (e) => {
        edge = d.panel.getBoundingClientRect().right;
        try { grip.setPointerCapture(e.pointerId); } catch (_) { /* no real pointer (a synthetic event) */ }
        d.page.classList.add("doc-resizing");
        e.preventDefault();
      });
      grip.addEventListener("pointermove", (e) => { if (edge) d.hold(() => { d.panel.style.width = to(e) + "px"; }); });
      const end = (e) => {
        if (!edge) return;
        if (e.type === "pointerup") keep(to(e));
        edge = 0;
        d.page.classList.remove("doc-resizing");
        d.hold(layout);
      };
      grip.addEventListener("pointerup", end);
      grip.addEventListener("pointercancel", end);
      grip.addEventListener("dblclick", () => { keep(0); d.hold(layout); });
    }

    return {
      open, openRepoDoc, close: closeIt, watch, popped, left, over, escape,
      covers: () => isOpen() && st.full, resized: () => { if (isOpen()) d.hold(layout); },
      tick: () => { if (isOpen()) draw(); },
      path: () => (st.view ? st.view.path : st.path),
      repoDocName: () => (st.repo ? st.repo.name : ""),
    };
  }

  const api = { create, KEY };
  if (node) module.exports = api;
  else root.ccmuxThreadDocCtl = api;
})(typeof window !== "undefined" ? window : this);
