// threadrepoctl.js: two entries of a repo's right-click menu on the thread
// page. "What it owns…" is a small dialog over threadowns.js; "Remove
// repo…" asks (threadmanage.js) and removes.
(() => {
  "use strict";
  const M = window.ccmuxThreadManage;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };

  function button(label, cls, onclick) {
    const b = el("button", cls, label);
    b.type = "button";
    b.onclick = onclick;
    return b;
  }

  // create wires it to the page: d.call is its fetch, d.confirm asks the
  // person, d.sessions(id) are a repo's sessions, d.removed(id, had)
  // leaves what is gone, with the sessions it had, and reads the lists again, d.doing(text) and d.fail(text) are
  // the lines above the sidebar, d.overlay() and d.sheet() its elements.
  function create(d) {
    const ui = { parts: null }; // the open dialog's elements
    const editor = window.ccmuxThreadOwns.editor({ call: d.call, draw, fail: (why) => d.fail(`What the repo owns was not saved: ${why}`) });
    const removing = new Set();

    const isOpen = () => !d.overlay().classList.contains("hidden");
    const close = () => { editor.close(); d.overlay().classList.add("hidden"); };
    const escape = () => { if (!isOpen()) return false; close(); return true; };

    function openOwns(r) {
      build(r.name);
      d.overlay().classList.remove("hidden");
      return editor.open(r.id);
    }

    // build makes the dialog once per opening, so that an answer only fills
    // it in and never takes the box from under someone typing.
    function build(name) {
      const box = Object.assign(el("input", "nr-input own-line"), { maxLength: 200, spellcheck: false, placeholder: "e.g. API, auth, billing" });
      box.setAttribute("aria-label", `What ${name} owns`);
      const send = async (text) => { if (await editor.save(text)) close(); };
      box.onkeydown = (e) => { if (e.key === "Enter" && !e.isComposing) { e.preventDefault(); send(box.value); } };
      const p = { box, auto: el("p", "hn-crumb own-auto"), error: el("p", "hn-error hidden"),
        clear: button("Use summary", "plain", () => send("")), save: button("Save", "primary", () => send(box.value)) };
      ui.parts = p;
      const sheet = d.sheet();
      sheet.textContent = "";
      add(sheet, add(el("div", "sheet-head"), el("h2", "sheet-title", `${name} · what it owns`), button("✕", "sheet-close", close)),
        add(el("div", "sheet-body"),
          el("p", "hn-crumb", "Every session in this group is told this line, so that work in this repo is handed to its session."),
          box, p.auto, p.error, add(el("div", "hn-actions own-actions"), p.clear, p.save)));
    }

    function draw(st) {
      const p = ui.parts;
      if (!p || !st.id) return;
      p.auto.textContent = st.auto;
      p.box.value = st.manual;
      p.box.disabled = !st.ready;
      p.save.disabled = p.clear.disabled = !st.ready;
      p.error.textContent = st.error;
      p.error.classList.toggle("hidden", !st.error);
    }

    async function remove(r) {
      const had = d.sessions(r.id);
      if (removing.has(r.id) || !d.confirm(M.removeRepoQuestion(r, had))) return;
      removing.add(r.id);
      d.doing(`Removing ${r.name}…`);
      let why = "";
      const gone = await M.removeWorkspace(d, r.id, r.name).catch((e) => { why = e.message; return null; });
      removing.delete(r.id);
      d.doing("");
      if (gone) await d.removed(r.id, had);
      if (gone ? gone.warning : why) d.fail(gone ? gone.warning : `${r.name} was not removed. ${why}`);
    }

    d.overlay().onclick = (e) => { if (e.target === d.overlay()) close(); };
    const ownsItems = (r) => [["What it owns…", () => openOwns(r)]];
    const removeItems = (r) => [null, ["Remove repo…", () => remove(r), null, "danger"]];
    return { ownsItems, removeItems, escape, close };
  }

  window.ccmuxThreadRepoCtl = { create };
})();
