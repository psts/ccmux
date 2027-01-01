// threadview.js: the thread page's drawing. Each function takes plain data
// (a block from threadwork.js, a card from threadstream.js, the sidebar's
// tree from threadmodel.js) and returns elements; nothing here fetches or
// keeps state. Text always goes in as text, never as markup.
(() => {
  "use strict";
  const MD = window.ccmuxThreadMD;
  const Model = window.ccmuxThreadModel;
  const Work = window.ccmuxThreadWork;
  const L = window.ccmuxTaskList;

  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text != null) e.textContent = text;
    return e;
  };
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };

  const mediaURL = (sessionId, name) => `/v1/sessions/${encodeURIComponent(sessionId)}/media/${encodeURIComponent(name)}`;

  // localThumb is a picture the browser still holds (a message on its way).
  function localThumb(url, caption) {
    const img = el("img");
    img.src = url;
    img.alt = caption;
    return add(el("figure", "thumb"), img, el("figcaption", "", caption));
  }

  // thumb is one stored image, opened full size by a click.
  function thumb(sessionId, file, caption) {
    const fig = el("figure", "thumb");
    const link = el("a");
    link.href = mediaURL(sessionId, file.name);
    link.target = "_blank";
    link.rel = "noopener";
    const img = el("img");
    img.src = link.href;
    img.alt = caption;
    img.loading = "lazy";
    add(link, img);
    return add(fig, link, el("figcaption", "", caption));
  }

  // diff draws one file's change: added lines green, removed red.
  function diff(d, path) {
    const box = el("div", "diff");
    add(box, el("div", "diff-path", path + (d.truncated ? " · the first lines of a longer change" : "")));
    const pre = el("pre");
    for (const h of d.hunks || []) {
      if (h.oldStart) add(pre, el("span", "hunk", `@@ -${h.oldStart} +${h.newStart} @@`)); // a place in the file, when the patch knows one
      for (const line of h.lines) add(pre, el("span", line[0] === "+" ? "add" : line[0] === "-" ? "del" : "", line || " "));
    }
    return add(box, pre);
  }

  function todoList(todos) {
    const box = el("div", "todos");
    for (const t of todos) add(box, add(el("div", "todo " + t.status), el("span", "box"), el("span", "todo-text", t.text)));
    return box;
  }

  // stepMore is what an opened step shows under its line: the diff it made,
  // the step list it set, the images it returned, its output or its error.
  function stepMore(s, ctx) {
    const st = s.part.state || {};
    const more = el("div", "step-more");
    if (st.diff) add(more, diff(st.diff, s.what));
    if ((s.kind === "TodoWrite" || s.kind === "todowrite") && st.input && st.input.todos) add(more, todoList(st.input.todos.map((t) => ({ text: t.content, status: t.status }))));
    const pics = el("div", "thumbs");
    (st.images || []).forEach((f, i) => add(pics, thumb(ctx.sessionId, f, `Image ${i + 1} of ${st.images.length}`)));
    if (pics.childElementCount) add(more, pics);
    const text = st.error || (st.diff ? "" : st.output);
    if (text) add(more, el("pre", "out" + (st.error ? " error" : ""), String(text).slice(0, 20000)));
    return more.childElementCount ? more : null;
  }

  const chevron = '<svg class="chev" aria-hidden="true" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 6 15 12 9 18"></polyline></svg>';

  // work is a run of tool calls: one line, opened to its steps by a click.
  function work(b, ctx) {
    const open = ctx.isOpen(b.id);
    const box = el("div", `b-work ${b.status}${open ? " open" : ""}`);
    const head = el("button", "work-head");
    head.type = "button";
    head.setAttribute("aria-expanded", String(open));
    head.innerHTML = chevron; // a fixed icon, no data in it
    add(head, el("span", "work-sum", b.summary), el("span", "work-out", Work.workOut(b, ctx.step)));
    head.onclick = () => ctx.toggle(b.id);
    add(box, head);
    if (!open) return box;
    const steps = el("div", "steps");
    for (const s of b.steps) {
      add(steps, add(el("div", "step " + s.status), el("span", "step-kind", s.kind), el("span", "step-what", s.what), el("span", "step-note", s.note)), stepMore(s, ctx));
    }
    return add(box, steps);
  }

  const pendingSays = { sending: "Sending…", queued: "Sent, waiting for Claude", held: "Waits for the message above" };

  // failedLine is what a message that could not be sent says, with what
  // can be done about it.
  function failedLine(b, ctx) {
    const line = el("div", "sending failed", "Not sent: " + b.error + " ");
    const button = (label, fn) => { const x = el("button", "link", label); x.type = "button"; x.onclick = () => fn(b.key); return x; };
    return add(line, button("Retry", ctx.retry), button("Remove", ctx.drop));
  }

  // user is the human's message. One still on its way (b.pending, drawn
  // by the page before the stream has it) shows its pictures from the
  // browser and says it is being sent.
  function user(b, ctx) {
    const box = el("div", "b-user" + (b.pending ? " pending" : ""));
    const pics = el("div", "thumbs");
    b.files.forEach((f, i) => add(pics, thumb(ctx.sessionId, f, `Pasted image · ${i + 1} of ${b.files.length}`)));
    (b.urls || []).forEach((u, i) => add(pics, localThumb(u, `Pasted image · ${i + 1} of ${b.urls.length}`)));
    if (pics.childElementCount) add(box, pics);
    const docs = el("div", "attached-files");
    (b.attached || []).forEach((f) => add(docs, el("span", "file-chip", f.title)));
    if (docs.childElementCount) add(box, docs);
    if (b.text) add(box, el("div", "bubble", b.text));
    // Edit goes back to this message (threadedit.js): one that has landed,
    // in a conversation that is not an earlier one read from disk.
    if (!b.pending && !b.old && ctx.edit) add(box, editButton(b, ctx)); // an old conversation's message: Claude is no longer in it
    if (b.pending === "failed") add(box, failedLine(b, ctx));
    else if (b.pending) add(box, el("div", "sending", pendingSays[b.pending]));
    return box;
  }

  function editButton(b, ctx) {
    const x = el("button", "b-edit", "Edit");
    x.type = "button";
    x.title = "Go back to this message and edit it";
    x.onclick = () => ctx.edit(b);
    return x;
  }

  // whenSaid is when a message was: its clock time beside who said it, the
  // whole date and time on hover. A message with no time shows none.
  function whenSaid(at) {
    if (!at) return null;
    const d = new Date(at);
    const x = el("time", "said-at", d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }));
    x.dateTime = d.toISOString();
    x.title = d.toLocaleString([], { dateStyle: "full", timeStyle: "medium" });
    return x;
  }

  function claude(b, ctx) {
    const head = add(el("div", "who"), el("span", "", ctx.who), whenSaid(b.at));
    const said = add(el("div", "said"), head, MD.render(document, el("div", "md"), b.text, { open: ctx.openDoc }));
    return add(el("div", "b-claude"), el("span", "avatar"), said);
  }

  // docCard is a document written for the person, under its turn
  // (threaddoccards.js): a press opens it beside the conversation. b.on is
  // the one open there now.
  const page = '<svg aria-hidden="true" width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M14 3H6v18h12V7z"/><path d="M14 3v4h4M9 12h6M9 16h6"/></svg>';
  const docLine = (b, ctx) => `Markdown · ${b.size} · ${Model.ago(b.at, ctx.now)}`;

  function docCard(b, ctx) {
    const box = el("button", "b-doc" + (b.on ? " on" : ""));
    box.type = "button";
    box.title = b.path;
    box.onclick = () => ctx.openDoc && ctx.openDoc(b.path);
    const icon = el("span", "doc-icon");
    icon.innerHTML = page; // a fixed icon, no data in it
    return add(box, icon, add(el("span", "doc-what"), el("span", "doc-name", b.title), el("span", "doc-when", docLine(b, ctx))), el("span", "doc-open", b.on ? "Open now" : "Open"));
  }

  // note is a line beside the conversation. One Claude Code wrote into the
  // conversation itself (a hook's feedback, a skill's text) can be long: it
  // folds to its first line.
  function note(b) {
    if (!b.own) return el("div", "b-note " + b.level, b.text);
    const box = el("details", "b-note");
    add(box, el("summary", "", "Claude Code: " + b.text.split("\n")[0].slice(0, 120)), el("div", "", b.text));
    return box;
  }

  // shell is a person's "! command" and what it printed (threadshell.js);
  // Claude reads it with the next message.
  function shell(b) {
    const box = el("div", "b-shell" + (b.running ? " running" : ""));
    add(box, el("div", "sh-cmd", "! " + b.command));
    const out = el("pre", "sh-out");
    if (b.stdout) add(out, el("span", "", b.stdout));
    if (b.stderr) add(out, el("span", "sh-err", b.stderr));
    if (out.childElementCount) add(box, out);
    const status = b.running ? "Running…" : b.code ? "Exit code " + b.code : "";
    if (status) add(box, el("div", "sh-status", status));
    return box;
  }

  const bus = (b) => add(el("div", "b-bus"), el("span", "dot"), add(el("span"), el("strong", "", b.from + " "), document.createTextNode(b.text)));

  // divider is the line where a clean start began a new conversation
  // (threadearlier.js).
  function divider(b) {
    const line = el("div", "b-divider", b.text);
    line.setAttribute("role", "separator");
    return line;
  }

  // live is the line at the end of a running turn ("Thinking…",
  // "Working…"; threadwork.js liveLine), a pulsing dot before it. With
  // nothing to say it is an empty line that keeps the place.
  function live(b) {
    if (!b.text) {
      const gap = el("div", "b-live-gap", "\u00a0");
      gap.setAttribute("aria-hidden", "true");
      return gap;
    }
    const line = add(el("div", "b-live"), el("span", "live-dot"), el("span", "", b.text));
    line.setAttribute("role", "status");
    return line;
  }

  // more is the line above a long conversation drawn in part
  // (threadolder.js, threadwindow.js): how much is not drawn, and a button
  // that draws more; while more is being read, only that it is.
  function more(b, ctx) {
    const line = add(el("div", "b-more"), el("span", "", b.text));
    line.dataset.state = b.state || "idle";
    if (b.state === "loading") return line;
    const button = el("button", "b-more-btn", "Show earlier");
    button.type = "button";
    button.onclick = () => ctx.showEarlier();
    return add(line, button);
  }

  const draw = { user, claude, work, note, shell, bus, divider, live, more, doc: docCard, error: (b) => el("div", "b-error", b.text) };

  // block draws one block; sig is all of it that the drawing depends on, so
  // the page redraws a block only when its sig changed.
  const block = (b, ctx) => { const e = draw[b.kind](b, ctx); e.dataset.block = b.id; return e; };

  function sig(b, ctx) {
    if (b.kind === "doc") return JSON.stringify([b, docLine(b, ctx)]);
    if (b.kind !== "work") return JSON.stringify(b);
    const open = ctx.isOpen(b.id);
    const steps = open ? b.steps.map((s) => [s.status, s.note, s.what, ((s.part.state || {}).output || "").length]) : b.steps.length;
    return JSON.stringify([b.summary, Work.workOut(b, ctx.step), b.status, open, steps]);
  }

  // --- cards: a question or an approval waiting on the human ---

  // keyed gives a card's first four choices the keys 1 to 4.
  function keyed(cardEl) {
    const asked = cardEl.querySelectorAll(".ac-q-opt");
    const buttons = [...(asked.length ? asked : cardEl.querySelectorAll(".ac-perm-btn"))].slice(0, 4);
    buttons.forEach((b, i) => { b.dataset.key = String(i + 1); b.prepend(el("span", "key", String(i + 1))); });
    return cardEl;
  }

  // tapAnswers makes a tap on an option the answer when the card asks one
  // question with one choice, as the mockup has it. The card is the agent
  // chat's, which keeps an Answer button whenever a free answer is allowed
  // (always, for Claude); here the typed answer and its button stay for
  // that, and a tap, or its key, is enough for the rest.
  function tapAnswers(cardEl, req, answer) {
    const qs = req.questions || [];
    if (qs.length !== 1 || qs[0].multiple) return;
    for (const b of cardEl.querySelectorAll(".ac-q-opt")) {
      const label = b.querySelector(".ac-q-label").textContent;
      b.onclick = () => answer({ t: "question", id: req.id, answers: [[label]] });
    }
  }

  // frameAnswer maps the card's answer frame (agentchat.js's, as the agent
  // chat sends it on its socket) onto the body of POST .../cards/{id}.
  function frameAnswer(frame) {
    if (frame.t === "permission") return { kind: "permission", reply: frame.reply };
    if (frame.t === "question-reject") return { kind: "question", reject: true };
    return { kind: "question", answers: frame.answers };
  }

  // card draws one waiting card. ctx.answer(card, body) sends the answer and
  // resolves to "" or to why it was not taken.
  function card(c, ctx) {
    const chat = window.ccmuxAgentChat;
    const box = el("section", "ask");
    box.dataset.card = c.id;
    const who = ctx.agent || "Claude";
    box.setAttribute("aria-label", c.kind === "question" ? "Question from " + who : who + " asks for approval");
    add(box, add(el("div", "ask-head"), el("span", "ask-label", "Needs you"), el("span", "ask-when", "asked " + Model.ago(c.at, ctx.now))));
    const err = el("div", "ask-error hidden");
    const answer = async (frame) => {
      for (const b of box.querySelectorAll("button")) b.disabled = true;
      const why = await ctx.answer(c, frameAnswer(frame));
      if (!why) return;
      err.textContent = "Not sent: " + why;
      err.classList.remove("hidden");
      for (const b of box.querySelectorAll("button")) b.disabled = false;
    };
    const inner = c.kind === "question" ? chat.questionCard(c.req, answer) : chat.permissionCard(c.req, who, answer);
    if (c.kind === "question") tapAnswers(inner, c.req, answer);
    add(box, keyed(inner));
    const change = c.kind === "permission" && ctx.diffFor(c.req);
    if (change) add(box, diff(change, ctx.rel(change.path)));
    return add(box, err);
  }

  // pressKey answers the first waiting card with its n-th choice; false when
  // there is no such choice.
  function pressKey(cards, n) {
    const b = cards.querySelector(`.ask [data-key="${n}"]`);
    if (!b || b.disabled) return false;
    b.click();
    return true;
  }

  // --- the sidebar ---

  // withMenu gives a sidebar item its right-click menu (ctx.menu), and a
  // "⋯" button that opens the same menu on a touch screen.
  function withMenu(target, kind, item, ctx) {
    target.oncontextmenu = (e) => { e.preventDefault(); ctx.menu(kind, item, e); };
    const more = el("button", "side-more", "⋯");
    more.type = "button";
    more.title = kind === "group" ? "Move, open alone, skills and plugins…" : kind === "agent" ? "Sleep, schedules…" : "Skills and plugins…";
    more.setAttribute("aria-label", `More for ${item.name}`);
    more.onclick = (e) => ctx.menu(kind, item, e);
    return more;
  }

  // spinEl is the green spinning ring shown while tasks are building or merging.
  function spinEl() {
    const s = el("span", "st-spin");
    s.setAttribute("aria-hidden", "true");
    return s;
  }

  // tasksRow is a group's Tasks entry, on one line: its queue's counts on
  // the right, the number that needs a person highlighted (ctx.tasks,
  // threadtasks.js). When tasks are actively building or merging, the static
  // icon becomes a green spinner and the active count is a green pill.
  function tasksRow(g, ctx) {
    const T = ctx.tasks;
    const s = T.taskSum(g);
    const working = s.active > 0;
    const row = el("button", "side-tasks" + (T.tasksOn(g) ? " on" : "") + (working ? " is-working" : "") + (s.alert ? " att-waiting" : ""));
    row.type = "button";
    row.title = "The group's task queue";
    row.onclick = () => T.openGroup(g);
    const icon = working ? spinEl() : el("span", "st-icon", "☰");
    if (!working) {
      return add(row, icon, el("span", "st-name", "Tasks"), el("span", "st-sub", s.text || (s.alert ? "needs you" : "nothing queued")),
        s.alert ? el("span", "st-alert", String(s.alert)) : null);
    }
    const liveText = s.running && s.merging ? `${s.active} working` : s.running ? `${s.running} running` : `${s.merging} merging`;
    const restText = s.waiting ? `+${s.waiting}` : s.done ? `${s.done} done` : "";
    return add(row, icon, el("span", "st-name", "Tasks"), el("span", "st-live", liveText),
      restText ? el("span", "st-sub", restText) : null, s.alert ? el("span", "st-alert", String(s.alert)) : null);
  }

  // repoTaskPill is a compact 1-line pill on a repo's row when the repo has
  // an active (running/merging) or needs-person task. Sits as a sibling of
  // .row in .repo's grid (like todoBadge) so HTML stays valid and clicking
  // the pill opens the task directly without firing the repo row click.
  function repoTaskPill(r, ctx, g) {
    const T = ctx.tasks;
    if (!T || !g || !L) return null;
    const info = L.activeRepoTask(T.repoTasks(g, r), r.path);
    if (!info) return null;
    const t = info.task;
    const b = el("button", "side-repo-task" + (info.needsPerson ? " needs" : ""));
    b.type = "button";
    const status = L.statusWord(t.status);
    b.title = `${status} #${t.id}: ${t.title || ""}`.trim();
    b.setAttribute("aria-label", `${r.name} task ${b.title}`);
    b.onclick = (e) => { if (e && e.stopPropagation) e.stopPropagation(); T.pickTask(g, r, t); };
    const label = `#${t.id}` + (info.extra > 0 ? ` +${info.extra}` : "");
    return { el: add(b, info.spinning ? spinEl() : null, el("span", "srt-id", label)), extra: info.extra };
  }

  // todoBadge is a repo's to-do list in the sidebar (ctx.todos,
  // threadtodoview.js): a pill on the repo's row, right of its sync arrows,
  // with how many items wait for someone, coloured by the most urgent of them;
  // clicking it opens the repo's Dashboard focused on the To-dos card.
  function todoBadge(r, ctx) {
    const D = ctx.todos;
    if (!D) return null;
    const s = D.sum(r);
    const on = D.on(r);
    if (!s.open && !s.planning && !s.tasked && !on && !ctx.inRepo(r)) return null;
    const b = el("button", "side-todo" + (on ? " on" : ""));
    b.type = "button";
    b.title = "To-do: " + (s.text || "nothing open");
    b.setAttribute("aria-label", `To-do list of ${r.name}: ${s.text || "nothing open"}`);
    b.onclick = () => D.open(r);
    return add(b, el("span", "sd-count" + (s.open ? " u-" + s.top : ""), String(s.open)));
  }

  // attClass makes a row pulse like the lens's session list: orange until it
  // is answered, green until someone looks. Other states are the dot alone.
  const attClass = (state) => (state === "waiting" || state === "done" ? " att-" + state : "");

  // syncMark is how a repo stands against its trunk, as arrows with no
  // numbers: ↑ it has commits the trunk has not (ready to ship), ↓ the
  // trunk has commits it has not. The counts are in its tip and the Git
  // tab. None when it is level.
  function syncMark(s) {
    if (!s) return null;
    const n = (k) => `${k} commit${k === 1 ? "" : "s"}`;
    const mark = add(el("span", "sync"), s.ahead ? el("span", "up", "↑") : null, s.behind ? el("span", "down", "↓") : null);
    mark.title = [s.ahead ? `${n(s.ahead)} not on ${s.ref} yet` : "", s.behind ? `${n(s.behind)} on ${s.ref} not here` : ""].filter(Boolean).join(". ");
    return mark;
  }

  // repoEl is strictly 1 row per repo: rolled-up state dot on the left,
  // repo name, optional active task pill, sync arrows, right-click menu
  // button (phone), and to-do pill.
  function repoEl(r, ctx, g) {
    const pill = repoTaskPill(r, ctx, g);
    const box = el("div", "repo" + (pill ? " has-task" + (pill.extra > 0 ? " has-task-more" : "") : ""));
    const row = el("button", "row" + (ctx.inRepo(r) ? " on" : "") + attClass(r.state));
    row.type = "button";
    const statusText = r.alert && r.alert.task ? "task needs you" : Model.stateLabel(r.state).toLowerCase();
    row.title = (r.path ? r.path + "\n" : "") + statusText;
    row.onclick = () => ctx.pickRepo(r, g);
    const top = add(el("span", "row-top cols"), el("span", "row-name", r.name), syncMark(r.sync));
    add(box, add(row, el("span", "dot " + r.state), add(el("span", "row-body"), top)), withMenu(row, "repo", r, ctx));
    if (pill) add(box, pill.el);
    const todo = todoBadge(r, ctx);
    if (todo) add(box, todo);
    return box;
  }

  // tabStrip draws the slim top repo tab strip under the repo header:
  // [ Dashboard (count) ] [ ● Claude (claude) ] [ ● agy (agy) ] [ + Co-worker ]
  function tabStrip(box, tabs, ctx) {
    box.textContent = "";
    for (const t of tabs) {
      const att = t.kind === "dash" ? (t.alert ? " att-" + t.alert : "") : attClass(t.state);
      const btn = el("button", "rtab" + (t.on ? " on" : "") + att + (t.temp ? " temp" : ""));
      btn.type = "button";
      btn.setAttribute("role", "tab");
      btn.setAttribute("aria-selected", String(!!t.on));
      btn.dataset.tab = t.id;
      if (t.kind !== "dash") add(btn, el("span", "dot " + t.state));
      add(btn, el("span", "rtab-label", t.label));
      if (t.kind === "dash" && t.count > 0) add(btn, el("span", "rtab-tag", String(t.count)));
      if (t.tag) add(btn, el("span", "rtab-tag", t.tag));
      btn.onclick = () => ctx.pickTab(t);
      if (t.temp) {
        const wrap = el("span", "rtab-wrap" + (t.on ? " on" : ""));
        const close = el("button", "rtab-x", "×");
        close.type = "button";
        close.title = "Close tab and return to Dashboard";
        close.setAttribute("aria-label", `Close ${t.label} tab`);
        close.onclick = () => ctx.closeTemp();
        add(box, add(wrap, btn, close));
      } else {
        add(box, btn);
      }
    }
    const addBtn = el("button", "rtab-add", "+ Co-worker");
    addBtn.type = "button";
    addBtn.id = "add-coworker";
    addBtn.title = "Add a co-worker session in this repo";
    addBtn.onclick = () => ctx.addCoworker();
    add(box, addBtn);
  }

  // groupHead is a group's name; a group that is a window (not "Other")
  // has the menu that sets its skills and plugins, and, from the person's
  // own sidebar (ctx.side, threadsidectl.js), a chevron that folds it, the
  // alert of what is inside while folded, and a drag handle.
  function groupHead(g, ctx) {
    const name = el("div", "group-name", g.name);
    if (!g.id) return name;
    const S = ctx.side;
    const headEl = el("div", "group-head");
    if (!S) return add(headEl, name, withMenu(headEl, "group", g, ctx));
    const fold = S.canFold(g) ? foldButton(g, S) : null;
    if (fold) { name.classList.add("foldable"); name.onclick = () => S.toggle(g); }
    const alert = S.folded(g) ? S.alert(g) : null;
    if (alert && alert.cls) headEl.classList.add("att-" + alert.cls);
    if (S.canDrag(g)) dragHandle(headEl, g, S);
    let count = null;
    if (alert && alert.count) {
      count = el("span", "group-count");
      if (alert.cls === "working") add(count, spinEl(), el("span", "", String(alert.count)));
      else count.textContent = String(alert.count);
      count.title = alert.text;
    }
    const sum = S.folded(g) ? el("span", "group-sum", groupSum(g)) : null;
    return add(headEl, fold, name, sum, count, withMenu(headEl, "group", g, ctx));
  }

  // groupSum is what a folded group holds, beside its name: "8 repos ·
  // 6 agents". An open group shows them itself.
  function groupSum(g) {
    const n = (k, word) => k + " " + word + (k === 1 ? "" : "s");
    const agents = (g.agents || []).length;
    return n(g.repos.length, "repo") + (agents ? " · " + n(agents, "agent") : "");
  }

  function foldButton(g, S) {
    const shut = S.folded(g);
    const b = el("button", "group-fold");
    b.innerHTML = chevron; // a fixed icon, no data in it; threads.css turns it down while open
    b.type = "button";
    b.title = shut ? "Show this group's repos" : "Fold this group into its name (its sessions keep running)";
    b.setAttribute("aria-expanded", String(!shut));
    b.setAttribute("aria-label", (shut ? "Show " : "Fold ") + g.name);
    b.onclick = () => S.toggle(g);
    return b;
  }

  // dragHandle lets a mouse move the group by its header.
  function dragHandle(headEl, g, S) {
    headEl.draggable = true;
    headEl.title = "Drag to move this group";
    headEl.ondragstart = (e) => S.dragStart(g, e);
    headEl.ondragend = () => S.dragEnd();
  }

  // groupEl is one group: its header, then (unless folded) its body,
  // indented under the name: its Tasks row, its repos, and its agents under
  // their own heading. Any part of a window's group is a place to drop a
  // dragged one.
  function groupEl(g, ctx) {
    const S = ctx.side;
    const box = el("div", "group");
    if (g.id) box.dataset.gid = g.id;
    if (S && g.id) {
      box.ondragover = (e) => S.dragOver(g, e, box);
      box.ondrop = (e) => S.drop(e);
    }
    add(box, groupHead(g, ctx));
    if (S && S.folded(g)) { box.classList.add("folded"); return box; }
    const tasks = g.id && ctx.tasks ? tasksRow(g, ctx) : null;
    const agents = (g.agents || []).map((a) => agentEl(a, ctx, g));
    const body = add(el("div", "group-body"), tasks, ...g.repos.map((r) => repoEl(r, ctx, g)), agents.length ? agentsHead() : null, ...agents);
    return add(box, body);
  }

  // agentsHead is the "Agents" heading, drawn like the Tasks row (an icon
  // and the word) so the two read as the same kind of thing. It is not a
  // button: nothing opens from it.
  function agentsHead() {
    return add(el("div", "side-sub"), el("span", "st-icon", "⚙"), el("span", "st-name", "Agents"));
  }

  // agentEl is a role agent's row, under its group's "Agents" heading: its
  // dot and its name. An agent that runs as a
  // session opens its conversation here, and its row pulses like a thread's;
  // one with none is started by the click (threads.js openAgent).
  function agentEl(a, ctx, g) {
    const here = !!a.session && ctx.isSession(a.session);
    const row = el("button", "row agent" + (here ? " on" : "") + (a.session ? attClass(a.state) : ""));
    row.type = "button";
    row.title = a.session ? `${Model.stateLabel(a.state)}. Opens its conversation.` : `${a.state === "live" ? "Running in a terminal" : "Asleep. A click starts it"}.`;
    row.onclick = () => (a.session ? ctx.pickSession(a.session) : ctx.openAgent(a, g));
    const top = add(el("span", "row-top"), el("span", "row-name", a.name));
    return add(el("div", "repo"), add(row, el("span", "dot " + a.state), add(el("span", "row-body"), top)), withMenu(row, "agent", { ...a, group: g }, ctx));
  }

  // waitRow opens the board of everything that waits for the person
  // (ctx.board, threadboardctl.js). It is there only while something does.
  function waitRow(W) {
    const n = W.count();
    if (!n) return null;
    const row = el("button", "side-wait" + (W.on() ? " on" : ""));
    row.type = "button";
    row.onclick = () => W.open();
    row.setAttribute("aria-label", `Waiting for you: ${n}`);
    return add(row, el("span", "st-name", "Waiting for you"), el("span", "st-alert", String(n)));
  }

  function sidebar(tree, groups, ctx) {
    tree.textContent = "";
    add(tree, ctx.board ? waitRow(ctx.board) : null);
    const note = ctx.side ? ctx.side.note() : "";
    if (note) add(tree, el("div", "side-note", note));
    const doing = ctx.side && ctx.side.doing ? ctx.side.doing() : "";
    if (doing) add(tree, el("div", "side-doing quiet", doing));
    if (ctx.side && ctx.side.allHref) {
      const all = el("a", "side-alone", "Only this group. Show every group");
      all.href = ctx.side.allHref;
      add(tree, all);
    }
    for (const g of groups) add(tree, groupEl(g, ctx));
    if (!groups.length) add(tree, el("div", "quiet", "No repos yet. Add one with + above."));
  }

  // --- the right-hand tabs ---

  // What the Helpers tab says of its team: a thread's lead stands its
  // helpers down; a main session's helpers end by themselves.
  const helpersSay = {
    thread: ["No helpers. A thread stands one up when it needs another repo.", "Helpers this thread stood up. The lead stands them down when it is done."],
    side: ["No helpers. This session gets one when it asks another repo something.",
      "Helpers this session asked. Each ends by itself an hour after its last answer, or sooner when this session starts a new conversation or files a task."],
  };

  // helpersTab lists a thread's team: each member with what it is doing and
  // where it works. A row opens that member's conversation; a helper's has
  // the button that stands it down. ctx.side is a main session's helpers.
  function helpersTab(box, rows, ctx) {
    box.textContent = "";
    const say = helpersSay[ctx.side ? "side" : "thread"];
    if (!rows.length) return add(box, el("div", "quiet", say[0]));
    add(box, el("div", "quiet", say[1]));
    for (const r of rows) {
      const row = el("div", "member" + (ctx.isPicked(r) ? " on" : ""));
      const open = el("button", "member-open");
      open.type = "button";
      open.title = r.bus ? "Open " + r.bus : "Open";
      open.onclick = () => ctx.pick(r);
      add(open, el("span", "dot " + r.state), add(el("span", "row-body"),
        add(el("span", "row-top"), el("span", "row-name", r.name), el("span", "role", r.role)),
        el("span", "member-doing", r.doing), el("span", "member-where", r.where)));
      add(row, open);
      if (r.role === "helper" && ctx.canStandDown) {
        const down = el("button", "plain small", "Stand down");
        down.type = "button";
        down.onclick = () => ctx.standDown(r);
        add(row, down);
      }
      add(box, row);
    }
    return box;
  }

  // stepsTab is the session's own step list (Claude's TodoWrite), and what
  // its last turn cost. The repo's to-do list is another thing
  // (threadtodoview.js): what sessions noticed and left, kept by the daemon.
  function stepsTab(box, todos, result) {
    box.textContent = "";
    add(box, todos.length ? todoList(todos) : el("div", "quiet", "No step list in this session."));
    // A result can be the context report alone (session.context before any
    // turn finished), and non-Claude runtimes omit dollar cost.
    if (result && typeof result.durationMs === "number") {
      const cost = typeof result.costUSD === "number" ? ` · session so far $${result.costUSD.toFixed(2)}` : "";
      add(box, el("div", "cost", `Last turn ${(result.durationMs / 1000).toFixed(1)} s${cost}`));
    }
  }

  window.ccmuxThreadView = { el, block, sig, card, pressKey, frameAnswer, sidebar, tabStrip, helpersTab, stepsTab, diff, mediaURL };
})();
