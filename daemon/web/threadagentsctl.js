// threadagentsctl.js: the role agents of a group on the thread page. A
// group's "Role agents…" lists every base with where it is in this group,
// and adds or removes one; an agent's "Schedules…", from there or from its
// own row's menu, lists its timed runs and pauses, resumes or removes them.
// What the answers mean and the questions are threadmanage.js's.
(() => {
  "use strict";
  const M = window.ccmuxThreadManage;
  const enc = encodeURIComponent;
  const el = (tag, cls, text) => window.ccmuxThreadView.el(tag, cls, text);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };

  function button(label, cls, onclick, off) {
    const b = el("button", cls, label);
    b.type = "button";
    b.onclick = onclick;
    b.disabled = !!off;
    return b;
  }

  // create wires it to the page: d.call is its fetch, d.confirm asks the
  // person, d.user() is who adds an agent, d.changed() reads the lists
  // again, d.sessions(id) are a home's sessions, d.removed(id, had) leaves
  // what is gone and reads the lists again, d.fail(text) is the line above
  // the sidebar, d.overlay() and d.sheet()
  // are its elements.
  function create(d) {
    // view is what is open: a group's agents, or the schedules of one agent
    // (view.agent). rows is null until they were read, and after a failure.
    const st = { view: null, rows: null, error: "", busy: "" };

    const isOpen = () => !d.overlay().classList.contains("hidden");
    const close = () => { st.view = null; d.overlay().classList.add("hidden"); };
    const escape = () => { if (!isOpen()) return false; close(); return true; };

    const agentsPath = (v) => `/v1/windows/${enc(v.group.id)}/agents`;
    const schedulesPath = (v) => `${agentsPath(v)}/${enc(v.agent)}/schedules`;

    async function open(view) {
      Object.assign(st, { view, rows: null, error: "", busy: "" });
      d.overlay().classList.remove("hidden");
      await read(view);
    }

    // read fills the list. One that cannot be read says why, with no list:
    // the daemon names the one broken base that fails them all.
    async function read(view, error = "") {
      draw();
      const got = await (view.agent ? d.call("GET", schedulesPath(view)).then(M.scheduleRows) : d.call("GET", agentsPath(view)).then(M.agentRows))
        .catch((e) => e);
      if (st.view !== view) { if (error) d.fail(error); return; }
      const failed = got instanceof Error || !Array.isArray(got);
      Object.assign(st, { busy: "", rows: failed ? null : got, error: failed ? `Could not read the ${view.agent ? "schedules" : "role agents"}: ${got.message}` : error });
      draw();
    }

    // act does one thing with the buttons off, then reads the list again.
    // What went wrong is said above the sidebar when the dialog was closed,
    // or shows something else, by then.
    async function act(busy, work) {
      const view = st.view;
      if (st.busy) return;
      Object.assign(st, { busy, error: "" });
      draw();
      const error = await work(view).then(() => "", (e) => e.message);
      if (st.view === view) await read(view, error);
      else if (error) d.fail(error);
    }

    const start = (a) => act(`Starting ${a.name}…`, async (view) => {
      await d.call("POST", `${agentsPath(view)}/${enc(a.name)}`, { prompt: "", createdBy: d.user() })
        .catch((e) => { throw new Error(`${a.name} was not added: ${e.message}`); });
      d.changed();
    });

    function remove(a) {
      const had = d.sessions(a.workspace);
      if (!d.confirm(M.removeAgentQuestion(a.name, st.view.group.name))) return;
      act(`Removing ${a.name}…`, async () => {
        const gone = await M.removeWorkspace(d, a.workspace, a.name).catch((e) => { throw new Error(`${a.name} was not removed. ${e.message}`); });
        if (gone) await d.removed(a.workspace, had);
        if (gone && gone.warning) throw new Error(gone.warning);
      });
    }

    const change = (action, s) => act("Saving…", (view) => d.call("POST", schedulesPath(view), { action, id: s.id })
      .catch((e) => { throw new Error(`Schedule #${s.id} was not changed: ${e.message}`); }));
    const drop = (s) => { if (d.confirm(`Remove schedule #${s.id} (${s.cron})?`)) change("remove", s); };

    // --- drawing ---

    function agentRow(a) {
      const schedules = () => open({ group: st.view.group, agent: a.name, back: true });
      const acts = a.here
        ? [button("Schedules…", "plain small", schedules, st.busy), button("Remove", "plain small mg-danger", () => remove(a), st.busy)]
        : [button("Add", "plain small", () => start(a), st.busy)];
      return row(a.title, a.state, a.about, acts);
    }

    const scheduleRow = (s) => row(s.cron, s.next, s.prompt, [
      button(s.paused ? "Resume" : "Pause", "plain small", () => change(s.paused ? "resume" : "pause", s), st.busy),
      button("Remove", "plain small mg-danger", () => drop(s), st.busy)], "mono");

    function row(title, state, text, acts, cls = "") {
      return add(el("li", "mg-row"),
        add(el("div", "mg-text"), add(el("div", "mg-top"), el("span", "mg-title " + cls, title), el("span", "mg-state", state)), text ? el("div", "mg-about", text) : null),
        add(el("div", "mg-acts"), ...acts));
    }

    function draw() {
      const v = st.view, sheet = d.sheet();
      if (!v) return;
      sheet.textContent = "";
      const back = v.back ? button("‹ Role agents", "plain small mg-back", () => open({ group: v.group })) : null;
      const list = add(el("ul", "mg-list"), ...(st.rows || []).map(v.agent ? scheduleRow : agentRow));
      const empty = v.agent ? M.noSchedules(v.agent) : M.NO_AGENTS;
      const line = st.busy || (!st.rows && !st.error ? "Reading…" : st.rows && !st.rows.length ? empty : "");
      add(sheet, add(el("div", "sheet-head"), el("h2", "sheet-title", v.agent ? `${v.agent} · schedules` : `${v.group.name} · role agents`), button("✕", "sheet-close", close)),
        add(el("div", "sheet-body"), back, (st.rows || []).length ? list : null, line ? el("p", "hn-crumb mg-line", line) : null, st.error ? el("p", "hn-error", st.error) : null));
    }

    d.overlay().onclick = (e) => { if (e.target === d.overlay()) close(); };
    const groupItems = (g) => (g && g.id ? [["Role agents…", () => open({ group: { id: g.id, name: g.name } })]] : []);
    // agentItems is an agent row's own entry; name is its base's, which the
    // routes know it by. One in no group has no schedules.
    const agentItems = (name, g) => (g && g.id ? [["Schedules…", () => open({ group: { id: g.id, name: g.name }, agent: name })]] : []);
    return { groupItems, agentItems, escape, close };
  }

  window.ccmuxThreadAgentsCtl = { create };
})();
