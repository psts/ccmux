// threadowns.js: the one line every session in a group is told about a
// repo, so that work there is handed to its session (GET and PUT
// /v1/workspaces/{id}/owns). A small model writes it from the repo's
// CLAUDE.md and README; a typed line takes its place until "Use summary"
// hands it back. The rules of editing it are here, for the thread page's
// dialog (threadrepoctl.js) and the old page's (owns.js); neither draws here.
(() => {
  "use strict";
  const enc = encodeURIComponent;
  const UNREAD = "Could not read the current line, so it cannot be changed now.";
  const NO_SUMMARY = "No summary yet. It is written the next time a session in this group starts, if the repo has a CLAUDE.md or README.";

  // isLine says an answer is the route's own: another route's 200 must not
  // pass for an empty line.
  const isLine = (o) => !!o && typeof o.auto === "string" && typeof o.manual === "string";

  // editor edits one repo's line. d.call(method, path, body) answers the
  // parsed body or throws with the reason; d.draw(state) shows it, and
  // d.fail(why) a save that failed once its editor was closed. Saving is
  // off until the line was read (state.ready): until then the box is not the
  // line, and saving it would overwrite a typed one.
  function editor(d) {
    const st = { id: "", ready: false, busy: false, auto: "", manual: "", error: "" };
    const path = () => `/v1/workspaces/${enc(st.id)}/owns`;
    const set = (over) => { Object.assign(st, over); d.draw(st); };

    async function open(id) {
      set({ id, ready: false, busy: false, auto: "Reading…", manual: "", error: "" });
      const got = await d.call("GET", path()).catch((e) => ({ why: e.message }));
      if (st.id !== id) return; // another repo was opened meanwhile, or none
      if (!isLine(got)) { set({ auto: UNREAD, error: got.why || "The daemon answered something else." }); return; }
      set({ ready: true, auto: got.auto ? `Summary: ${got.auto}` : NO_SUMMARY, manual: got.manual });
    }

    // save sends a typed line, "" for the summary's; true once it is saved.
    // What was typed stays in the box when it is not.
    async function save(text) {
      if (!st.ready || st.busy) return false;
      const id = st.id, manual = String(text || "").trim();
      st.busy = true;
      const why = await d.call("PUT", path(), { manual }).then(() => "", (e) => e.message || "It was not saved.");
      if (st.id !== id) { if (why) d.fail(why); return false; }
      set({ busy: false, error: why, manual: why ? text : manual });
      return !why;
    }

    const close = () => { st.id = ""; st.ready = false; };
    return { open, save, close, state: st };
  }

  const api = { editor, UNREAD, NO_SUMMARY };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  if (typeof window !== "undefined") window.ccmuxThreadOwns = api;
})();
