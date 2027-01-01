// threadboardctl.js: "Waiting for you" on the thread page: a row at the top
// of the sidebar while anything waits for the person, and the grid it opens
// in the main area, a tile for each session that waits. A tile's cards are
// the conversation's own (threadview.js card, threadkeyasksctl.js,
// threadloginasksctl.js), answered in place through the same routes, and an
// answer names its request, so it cannot land on a card that changed. What
// gets a tile and what holds still is threadboard.js.
//
// It opens no socket. That something waits is in the lists the page has; a
// session's card is read once (GET .../messages) when its tile shows and
// again when that session's claim changes.
(() => {
  "use strict";
  const B = window.ccmuxThreadBoard, View = window.ccmuxThreadView, Stream = window.ccmuxThreadStream;
  const L = window.ccmuxTaskList;
  const el = (...a) => View.el(...a);
  const add = (parent, ...kids) => { for (const k of kids) if (k) parent.appendChild(k); return parent; };
  const button = (label, cls, onclick) => Object.assign(el("button", cls, label), { type: "button", onclick });

  const TAIL = 12; // parts of the conversation a tile reads: its last lines, and the call a card is about
  const MOVED = 4000; // ms after the mouse last moved over the grid that nothing moves in it
  const LEFT = 600; // and after it, or a finger, left: a double tap is over by then

  // newTile is a tile's elements and what it knows. read is its session's
  // last answer: {cards, turns, info, error}.
  function newTile(key) {
    const t = {
      key, entry: null, claim: "", // what it stands for now, and the claim it last stood for
      read: null, readFor: null, reads: 0, reading: false, cards: new Map(),
      answered: new Set(), doneFor: null, // the cards answered here, and the claim the last one was for
      el: el("article", "wb-tile"), name: el("button", "wb-open"), wait: el("span", "wb-wait"),
      tasks: el("div", "wb-tasks"), tasksSig: "", context: el("div", "wb-context"), contextSig: "",
      asks: el("div", "wb-asks"), runner: el("div", "wb-box"), keys: el("div", "wb-box"), logins: el("div", "wb-box"),
      say: el("div", "wb-say"), saySig: "",
    };
    t.el.dataset.tile = key;
    t.name.type = "button";
    t.say.setAttribute("role", "status");
    add(t.asks, t.runner, t.keys, t.logins);
    return Object.assign(t, { el: add(t.el, add(el("div", "wb-head"), t.name, t.wait), t.tasks, t.context, t.asks, t.say) });
  }

  // lock takes a card out of use in place: what it asked is over, and it
  // stays only so that nothing moves under the person.
  function lock(node) {
    node.classList.add("over");
    for (const tag of ["button", "input"]) for (const b of node.querySelectorAll(tag)) b.disabled = true;
  }

  // create takes the page:
  //   box()        the board's element; show() takes what else is on screen off
  //   sessions(), tasks()   the ones this page shows (one group's, opened alone)
  //   asks         [keyAsks, loginAsks], their controllers
  //   unread()     what of the lists could not be read, as lines
  //   names(s)     {repo, session} as the sidebar calls them
  //   cardCtx(s, turns, info)  what View.card and View.block are drawn with
  //   blocks(s, turns)         the conversation as blocks
  //   answer(id)               answers a card of session id (threads.js answerCardOf)
  //   openSession(id), openTask(t), changed(), call, later, cancel, now
  function create(d) {
    const st = { open: false, shown: [], hot: null, grid: null, lines: null };
    const tiles = new Map();
    // What became of the answers given here, by card: {session, why}, why ""
    // while one is on its way. One that was taken is forgotten. It is kept
    // here and not on a tile: tiles come and go, the board may be closed
    // before the daemon answers, and a No must still reach the person.
    const sent = new Map();
    const [keyAsks, loginAsks] = d.asks;

    const live = () => B.waiting({
      sessions: d.sessions(), asks: [...keyAsks.all(), ...loginAsks.all()],
      tasks: d.tasks().filter(L.needsPerson), partNeeds: L.repoNeedsPerson,
      unheard: d.sessions().map((s) => s.id).filter((id) => asked(id).length || [...sent.values()].some((x) => x.session === id)),
    });
    // asked are the asks the key and login controllers still show for a
    // session: they keep an answer of theirs that was not taken themselves.
    const asked = (id) => [...keyAsks.ids(id), ...loginAsks.ids(id)];
    // fates are the answers of an entry's session still in sent, as [card,
    // {session, why}]; a task's own tile has no session and so none.
    const fates = (e) => (e.session ? [...sent].filter(([, x]) => x.session === e.session.id) : []);
    const refusals = (e) => fates(e).filter(([, x]) => x.why);

    function open() {
      if (st.open) return;
      d.show();
      st.open = true;
      build();
      d.changed();
    }

    function close() {
      if (!st.open) return;
      d.cancel(st.hot);
      Object.assign(st, { open: false, shown: [], hot: null, lines: null, grid: null });
      tiles.clear();
      d.box().textContent = "";
      d.changed();
    }

    function build() {
      st.lines = el("div", "wb-lines");
      st.grid = el("div", "wb-grid");
      const box = d.box();
      box.textContent = "";
      add(box, st.lines, st.grid);
      for (const type of ["pointerenter", "pointermove", "pointerdown"]) st.grid.addEventListener(type, () => heat(MOVED));
      for (const type of ["pointerleave", "pointercancel"]) st.grid.addEventListener(type, () => heat(LEFT));
      st.grid.addEventListener("focusout", () => d.later(d.changed, 0));
    }

    // --- what holds still ---

    // heat keeps the grid as it is for ms more.
    function heat(ms) {
      d.cancel(st.hot);
      const mine = d.later(() => { if (st.hot === mine) { st.hot = null; d.changed(); } }, ms);
      st.hot = mine;
    }

    // typing says the keyboard is in something of the grid that can still be
    // used: an answer half typed, a button about to be pressed.
    function typing() {
      const at = document.activeElement;
      return !!at && at !== st.grid && !at.disabled && st.grid.contains(at);
    }
    const held = () => st.hot !== null || typing();

    // --- reading a tile's card ---

    async function read(t, e) {
      const mine = ++t.reads;
      t.readFor = B.claimSig(e);
      t.reading = true;
      const got = await d.call("GET", `/v1/sessions/${encodeURIComponent(e.session.id)}/messages?tail=${TAIL}`).catch((error) => ({ error }));
      if (mine !== t.reads || !tiles.has(t.key)) return;
      // One that failed keeps what was there: an answer half typed on a card
      // is not lost to a bad moment.
      t.reading = false;
      const now = got.error ? { error: got.error.message } : readOf(got, e);
      t.read = now.error ? { cards: [], ...t.read, ...now } : now;
      d.changed();
    }

    // readOf takes the answer apart. Only the session's own runner knows its
    // cards: an answer it did not give is the conversation from disk, which
    // holds none, and must not pass for "nothing to answer".
    function readOf(frame, e) {
      if (!frame || !frame.data) return { error: "the daemon's answer held no conversation" };
      const s = Stream.fromSnapshot(frame, e.session.attentionSince || 0);
      if (frame.state !== "running" && e.card) return { turns: s.turns, error: "the session is not answering now" };
      return { turns: s.turns, info: s.info, cards: s.cards, error: "" };
    }

    // --- drawing ---

    function draw() {
      if (!st.open) return;
      const hold = held();
      st.shown = B.arrange(st.shown, live(), hold);
      for (const [key, t] of tiles) if (!st.shown.some((e) => e.key === key)) { t.el.remove(); tiles.delete(key); }
      for (const e of st.shown) {
        if (!tiles.has(e.key)) tiles.set(e.key, newTile(e.key));
        drawTile(tiles.get(e.key), e, hold);
      }
      let at = st.grid.firstChild;
      for (const e of st.shown) {
        const node = tiles.get(e.key).el;
        if (node !== at) st.grid.insertBefore(node, at);
        at = node.nextSibling;
      }
      drawLines();
    }

    // drawLines is what the page could not read, and "Nothing waits" only
    // when it read everything.
    function drawLines() {
      const unread = d.unread();
      const text = unread.length ? unread : st.shown.length ? [] : ["Nothing waits for you."];
      if (st.lines.textContent === text.join("")) return;
      st.lines.textContent = "";
      for (const line of text) add(st.lines, el("p", unread.length ? "wb-unread" : "wb-none", line));
    }

    function drawTile(t, e, hold) {
      t.entry = e;
      if (!e.gone) t.claim = B.claimSig(e);
      if (e.session && !e.gone && t.readFor !== t.claim) read(t, e);
      t.el.classList.toggle("gone", !!e.gone);
      drawHead(t, e);
      drawTasks(t, e);
      if (e.session) {
        drawContext(t, e);
        drawCards(t, e, hold);
        drawAsks(t, t.keys, keyAsks, e, hold);
        drawAsks(t, t.logins, loginAsks, e, hold);
      }
      drawSay(t, e);
      // The newest words show, above whatever room the cards just took.
      if (t.toEnd) { t.toEnd = false; t.context.scrollTop = t.context.scrollHeight; }
    }

    function drawHead(t, e) {
      const n = e.session ? d.names(e.session) : { repo: (e.tasks[0].parts || []).map((p) => p.repo).join(", "), session: `Task #${e.tasks[0].id}` };
      if (t.nameSig !== n.repo + "\n" + n.session) {
        t.nameSig = n.repo + "\n" + n.session;
        t.name.textContent = "";
        add(t.name, el("span", "wb-repo", n.repo), el("span", "wb-session", n.session));
        t.name.title = e.session ? "Open the conversation" : "Open the task";
      }
      t.name.onclick = () => (e.session ? d.openSession(e.session.id) : d.openTask(e.tasks[0]));
      t.wait.textContent = B.waited(e.since, d.now());
    }

    // drawTasks is what the task queue asks of the person about this
    // session's work, or about the task the tile stands for.
    function drawTasks(t, e) {
      const sig = JSON.stringify(e.tasks.map((x) => [x.id, x.status, x.note, x.block]));
      if (t.tasksSig === sig) return;
      t.tasksSig = sig;
      t.tasks.textContent = "";
      for (const x of e.tasks) {
        const why = L.blockText(x, (ms) => new Date(ms).toLocaleString()) || x.note || "";
        add(t.tasks, add(el("div", "wb-task"), el("div", "wb-task-title", `#${x.id} ${x.title || ""}`.trim()),
          el("div", "wb-task-state", L.statusWord(x.status)), why ? el("div", "wb-task-note", why) : null,
          add(el("div", "wb-acts"), button("Open the task", "plain small", () => d.openTask(x)))));
      }
    }

    function drawContext(t, e) {
      const turns = (t.read && t.read.turns) || [];
      const ctx = d.cardCtx(e.session, turns, t.read && t.read.info);
      const blocks = B.context(d.blocks(e.session, turns));
      const sig = blocks.map((b) => View.sig(b, ctx)).join("\n");
      if (t.contextSig === sig) return;
      t.contextSig = sig;
      t.context.textContent = "";
      for (const b of blocks) add(t.context, View.block(b, ctx));
      t.toEnd = true;
    }

    // drawCards keeps a card that still waits as it stands, half-typed
    // answer and all. One that is over leaves, or while the grid is held is
    // locked where it is, and a new one then waits for its turn.
    function drawCards(t, e, hold) {
      const open = e.gone || !e.card || !t.read ? [] : t.read.cards.filter((c) => !t.answered.has(c.id));
      const ids = new Set(open.map((c) => c.id));
      for (const [id, node] of t.cards) {
        // One that was locked and is open after all is made anew.
        if (ids.has(id) && !node.classList.contains("over")) continue;
        if (hold && !ids.has(id)) lock(node);
        else { node.remove(); t.cards.delete(id); }
      }
      if (hold && t.cards.size) return;
      for (const c of open) if (!t.cards.has(c.id)) { const node = cardOf(t, e, c); t.cards.set(c.id, node); add(t.runner, node); t.toEnd = true; }
    }

    function cardOf(t, e, c) {
      const ctx = d.cardCtx(e.session, t.read.turns, t.read.info);
      const send = d.answer(e.session.id);
      return View.card(c, { ...ctx, answer: async (card, body) => {
        sent.set(card.id, { session: e.session.id, why: "" });
        const why = await send(card, body);
        if (why) sent.set(card.id, { session: e.session.id, why });
        else { sent.delete(card.id); t.answered.add(card.id); t.doneFor = t.claim; }
        if (tiles.get(t.key) === t) read(t, t.entry); // the card is over, or the next one is up
        d.changed();
        return why;
      } });
    }

    // drawAsks is the session's asks for a key, or its cards of a site
    // login, drawn and answered by their own controller. A held grid keeps
    // one that is over, locked, and shows no other in its place.
    function drawAsks(t, box, asks, e, hold) {
      const ids = asks.ids(e.session.id);
      const had = box.asked || [];
      if (hold && had.some((id) => !ids.includes(id))) { lock(box); return; }
      box.classList.remove("over");
      box.asked = ids;
      asks.draw(box, e.session.id);
    }

    // saysSo: a card that still stands says itself that its answer was not
    // taken (threadview.js card), above its buttons.
    const saysSo = (node) => !!node && !node.classList.contains("over") && !node.querySelector(".ask-error").classList.contains("hidden");

    // unsaid are the session's refused answers no card on the tile tells of.
    const unsaid = (t, e) => refusals(e).filter(([id]) => !saysSo(t.cards.get(id)));
    const refusalText = (no) => `${no.length > 1 ? `${no.length} answers were not sent` : "Not sent"}: ${[...new Set(no.map(([, x]) => x.why))].join("; ")}`;

    // sayOf is the line under a tile's cards: [text, button label, what it
    // does], null for none.
    function sayOf(t, e) {
      const again = ["Try again", () => { read(t, t.entry); d.changed(); }];
      const done = t.doneFor !== null && t.doneFor === t.claim;
      const no = unsaid(t, e);
      if (no.length) return [refusalText(no), "OK", () => { for (const [id] of unsaid(t, t.entry)) sent.delete(id); d.changed(); }];
      if (e.gone && fates(e).some(([, x]) => !x.why)) return ["Sending your answer…"];
      if (e.gone) return e.session && asked(e.session.id).length ? null : [done ? "Answered." : "No longer waiting."];
      if (!e.session) return null;
      if (!t.read || (t.reading && t.read.error)) return ["Reading…"];
      if (t.read.error) return [`Its ${e.card ? "card" : "last lines"} could not be read: ${t.read.error}.`, ...again];
      if (!e.card || t.read.cards.some((c) => !t.answered.has(c.id))) return null;
      if (done) return ["Answered."];
      return ["It says it waits for you, but it has no open card. Open the conversation to see.", ...again];
    }

    function drawSay(t, e) {
      const say = sayOf(t, e);
      const sig = say ? say[0] : "";
      if (t.saySig === sig) return;
      t.saySig = sig;
      t.say.textContent = "";
      if (!say) return;
      add(t.say, el("span", "", say[0]), say[1] ? button(say[1], "plain small", say[2]) : null);
    }

    // touched hears that a session raised its hand again on the same claim
    // (a second card beside the first): its card is read anew.
    function touched(sessionId) {
      const t = tiles.get("s" + sessionId);
      if (t) t.readFor = null;
    }

    // An answer still on its way is no reason for the row; one not taken is.
    const counts = (e) => !e.gone || asked(e.session.id).length || refusals(e).length;
    const sidebar = { count: () => live().filter(counts).length, on: () => st.open, open };
    const title = () => ({ title: "Waiting for you", meta: "what your sessions need from you, the longest wait first" });
    return { open, close, draw, touched, isOpen: () => st.open, title, sidebar };
  }

  window.ccmuxThreadBoardCtl = { create };
})();
