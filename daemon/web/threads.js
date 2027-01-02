// threads.js: the thread page's controller. It reads the daemon's lists
// (windows, repos, runner sessions), follows the picked session's stream,
// and wires the header, the composer and the cards to the session routes.
// What things mean lives in the pure modules beside it (threadmodel,
// threadstream, threadwork, threadmd, threadimage), what they look like in
// threadview.js; this file is the glue, and owns the page's state.
(() => {
  "use strict";
  const R = window.ccmuxRoute, Model = window.ccmuxThreadModel, Stream = window.ccmuxThreadStream, Gauge = window.ccmuxThreadGauge;
  const Work = window.ccmuxThreadWork, View = window.ccmuxThreadView, Img = window.ccmuxThreadImage, Attach = window.ccmuxThreadAttach, Team = window.ccmuxThreadTeam;
  const Pending = window.ccmuxThreadPending, Cmds = window.ccmuxThreadCmds, Advisor = window.ccmuxThreadAdvisor;
  const EarlierView = window.ccmuxThreadEarlier, Win = window.ccmuxThreadWindow, OlderView = window.ccmuxThreadOlder;
  const Tq = window.ccmuxTaskList, DashLogic = window.ccmuxThreadDash;
  const storage = () => { try { return window.localStorage; } catch (_) { return null; } }; // blocked: nothing kept
  const $ = (id) => document.getElementById(id);
  const show = (id, on) => $(id).classList.toggle("hidden", !on);

  const S = {
    windows: [], workspaces: [], sessions: [], threads: [], detail: null, listed: false,
    sel: R.parseThread(location.search), // what is on screen: a session, a draft, a repo still to be resolved (arrive), or nothing
    goto: "", // the repo a tap named while something else is on screen, until the lists are read (arrive)
    note: "", doing: "", waking: new Set(), // lines above the sidebar, and the agents being started (openAgent)
    stream: Stream.fresh(), sock: null, retry: window.ccmuxRetry.backoff(), feedRetry: window.ccmuxRetry.backoff(),
    drawn: new Map(), drawnFor: "", cardsSig: "", open: new Set(), dirty: false, jump: false,
    win: Win.fresh(), // how much of a long earlier conversation is drawn (threadwindow.js)
    drafts: new Map(), // unsent text and images by what is on screen (keepDraft)
    user: "anon", feed: null, acted: "", images: [], pending: [], pendingKey: 0, pumping: false, error: "", listError: "", menu: false,
    draftSDK: "claude", defaultSDK: "", draftSDKPicked: false, draftModel: "", draftAdvisor: "", draftAccount: "", sdks: [], accounts: [], accountModels: new Map(), picked: "", later: new Set(), awaitBoot: null, restarted: false,
    sandboxGlobalOn: false,
    cmds: Cmds.load(storage()), cmdsFrom: null, // each repo's last command list, for its drafts (threadcmds.js)
  };

  // The conversation stays at its newest words until the reader scrolls up
  // (threadfollow.js).
  const Follow = window.ccmuxThreadFollow.create({ box: $("stream"), contents: [$("blocks"), $("cards"), $("key-asks"), $("login-asks"), $("sandbox-blocks")] });

  // The Settings window (settingsmodal.js and the tab files index.html
  // loads) owns the Settings button. This page
  // adds its own tab to it, skills and plugins, and keeps the panel a
  // right-click on a repo or group opens (threadcapsctl.js).
  const Settings = window.ccmuxSettings;

  // Each person's own sidebar (threadsidectl.js): the groups in their
  // order, folded or not, kept by the daemon per login. Its group entries
  // (Move up/down, Open alone) lead the group's right-click menu.
  const Side = window.ccmuxThreadSideCtl.create({
    call, user: () => S.user, changed: () => { if (S.listed) schedule(); }, tree: () => $("tree"),
    taskAlerts: (g) => (g.id ? Tasks.sidebar.taskSum(g).alert || 0 : 0),
    taskActive: (g) => (g.id ? Tasks.sidebar.taskSum(g).active || 0 : 0),
    threadsPath: R.THREADS,
  });
  // The sidebar's "+" (threadnewrepo.js) adds a repo, in a group it picks
  // or makes; a repo's "Move to group ›" and a group's "Add a repo here…"
  // are threadgroupsctl.js's. Both end in the lists being read again.
  const NewRepo = window.ccmuxThreadNewRepo.create({
    call, windows: () => S.windows, changed: () => loadLists(), overlay: () => $("repo-overlay"), sheet: () => $("repo-sheet"),
    opened: (wsId) => select({ kind: "dash", ws: wsId }),
  });
  const Groups = window.ccmuxThreadGroupsCtl.create({
    call, windows: () => S.windows, changed: () => loadLists(), confirm: (q) => confirm(q), prompt: (q) => prompt(q),
    fail: (text) => { S.error = text; drawAll(); }, addRepo: (group) => NewRepo.open(group),
    openTasks: (win, r) => Tasks.sidebar.repoTasks({ id: win.id }, r).length,
  });
  // A repo's "Hostnames…" (threadhostnamesctl.js): its dev host names, and
  // each saved one opens from the menu.
  // A saved name can be public for a day (threadpublicctl.js).
  const Shares = window.ccmuxThreadPublicCtl.create({ call, changed: () => Hosts.drawShares(), here: location.origin, now: () => Date.now() });
  const Hosts = window.ccmuxThreadHostnamesCtl.create({
    call, shares: Shares, workspace: (id) => S.workspaces.find((w) => w.id === id) || null, changed: () => loadLists(),
    overlay: () => $("hosts-overlay"), sheet: () => $("hosts-sheet"), later: (fn, ms) => setTimeout(fn, ms),
  });
  // A repo's dev server (threaddevserverctl.js): ccmux runs one per repo.
  // Its line is on the repo's Dashboard, and Start / Stop in its menu.
  const DevServer = window.ccmuxThreadDevServerCtl.create({
    call, user: () => S.user, changed: () => { if (S.listed) schedule(); }, now: () => Date.now(), later: (fn, ms) => setTimeout(fn, ms),
    openHostnames: (ws) => Hosts.open({ id: ws.id, name: ws.name }),
    openSession: (id) => select({ kind: "session", id }),
    shown: (ws) => S.sel.kind === "dash" && S.sel.ws === ws.id,
    fail: (text) => { S.note = text; drawAll(); },
    overlay: () => $("devlog-overlay"), sheet: () => $("devlog-sheet"),
  });
  const devItems = (r) => { const ws = S.workspaces.find((w) => w.id === r.id); return ws && !ws.agent ? DevServer.menuItems(r, ws) : []; };
  const hostItems = (r) => [["Hostnames…", () => Hosts.open(r)],
    ...window.ccmuxThreadHostnames.links(S.workspaces.find((w) => w.id === r.id), (name) => Shares.isPublic(r.id, name)).map((l) => [l.label, () => window.open(l.url, "_blank")]),
    ...devItems(r)];
  // A repo's "What it owns…" and "Remove repo…" (threadrepoctl.js), a
  // group's "Role agents…" and an agent's "Schedules…" (threadagentsctl.js).
  const sessionsIn = (wsId) => S.sessions.filter((s) => s.workspaceId === wsId);
  const RepoCtl = window.ccmuxThreadRepoCtl.create({
    call, confirm: (q) => confirm(q), sessions: sessionsIn, removed: leaveRemoved,
    doing: (text) => { Object.assign(S, { doing: text, note: "" }); drawAll(); }, fail: (text) => { S.note = text; drawAll(); },
    overlay: () => $("owns-overlay"), sheet: () => $("owns-sheet"),
  });
  const Agents = window.ccmuxThreadAgentsCtl.create({
    call, confirm: (q) => confirm(q), user: () => S.user, changed: () => loadLists(), sessions: sessionsIn, removed: leaveRemoved,
    fail: (text) => { S.note = text; drawAll(); },
    overlay: () => $("agents-overlay"), sheet: () => $("agents-sheet"),
  });
  // The keys sessions may use (threadkeysctl.js): a repo's and a group's
  // "Keys…", and the Settings window's Keys tab for the ones everywhere.
  // Copy and Show there want a passkey (threadpasskeysctl.js).
  const Passkeys = window.ccmuxThreadPasskeysCtl.create({
    call, overlay: () => $("passkey-overlay"), sheet: () => $("passkey-sheet"), later: (fn, ms) => setTimeout(fn, ms),
  });
  // A session that wants a key marked "Ask me first" waits for a person
  // (threadkeyasksctl.js): its card, and its row in the sidebar.
  const KeyAsks = window.ccmuxThreadKeyAsksCtl.create({
    call, sessions: () => S.sessions, changed: () => { if (S.listed) schedule(); },
    clock: (ms) => new Date(ms).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }),
  });
  // A session that waits for a person at a saved site login: to log in on
  // the site, or to allow the use (threadloginasksctl.js).
  const LoginAsks = window.ccmuxThreadLoginAsksCtl.create({
    call, sessions: () => S.sessions, changed: () => { if (S.listed) schedule(); },
    clock: (ms) => new Date(ms).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }),
  });
  const Keys = window.ccmuxThreadKeysCtl.create({
    call, passkeys: Passkeys, asks: KeyAsks, windowName: (id) => (S.windows.find((w) => w.id === id) || {}).name || "", settings: Settings,
    overlay: () => $("keys-overlay"), sheet: () => $("keys-sheet"),
  });
  const Sandbox = window.ccmuxThreadSandboxCtl.create({
    call, lists: () => S, changed: () => loadLists(), confirm: (q) => confirm(q),
    redraw: () => { if (S.listed) schedule(); },
    activeStream: () => ({ sessionId: S.sel.kind === "session" && !Past.turns() ? S.sel.id : "", turns: S.stream.turns, roots: roots() }),
    openSettings: () => Settings.open("sandbox"),
    onGlobal: (on) => { S.sandboxGlobalOn = !!on; drawAll(); },
    overlay: () => $("sandbox-overlay"), sheet: () => $("sandbox-sheet"),
    fail: (text) => { S.error = text; drawAll(); },
  });
  const Caps = window.ccmuxThreadCapsCtl.create({
    call, lists: () => S, changed: () => loadLists(), confirm: (q) => confirm(q), settings: Settings,
    fail: (text) => { S.error = text; drawAll(); },
    sandboxItem: (r, data) => Sandbox.menuItem(r, data),
    groupItems: (g) => [...Keys.groupItems(g), ...Messages.groupItems(g), ...Side.menuItems(g), ...Groups.groupItems(g), ...Agents.groupItems(g)],
    repoItems: (r) => [...Keys.repoItems(r), ...hostItems(r), ...RepoCtl.ownsItems(r), ...Groups.repoItems(r), ...RepoCtl.removeItems(r)],
    threadItems: (sess) => threadItems(sess),
  });

  // "Edit" on a sent message (threadedit.js): back to just before it, its
  // words in the box again.
  const Edit = window.ccmuxThreadEdit.create({
    call, busy: () => !!S.stream.busy, confirm: (q) => confirm(q), wait: (ms) => new Promise((r) => setTimeout(r, ms)),
    fill: (text) => { const input = $("input"); input.value = text; input.focus(); },
    done: (text) => { S.said = text; S.error = ""; drawAll(); },
    fail: (text) => { S.error = text; drawAll(); },
  });

  // What a running session does besides talking (threadlive.js): its mode
  // and effort,
  // its background tasks, the usage limit; and "@" file mentions in its box
  // (threadmention.js).
  const Live = window.ccmuxThreadLive.create({
    call, session: () => session(), info: () => S.stream.info, running: () => { const s = session(); return !!s && s.state === "running"; },
    draft: () => S.sel.kind === "draft" && !!workspace(),
    fail: (text) => { S.error = text; drawAll(); },
    said: (text) => { S.said = text; S.error = ""; drawAll(); },
    clock: (ms) => new Date(ms).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }),
  });
  const Mention = window.ccmuxThreadMention.create({
    input: $("input"), box: $("mentions"), later: (fn, ms) => setTimeout(fn, ms),
    failed: (text) => { S.error = text; drawAll(); },
    files: async (q) => {
      const sess = session();
      if (!sess) return [];
      return (await call("GET", `/v1/sessions/${encodeURIComponent(sess.id)}/files?q=${encodeURIComponent(q)}`)).files || [];
    },
  });

  // An agent's earlier conversations (threadpast.js): one picked takes the
  // conversation's place, read only, until Back to now or another pick.
  const Past = window.ccmuxThreadPast.create({
    call, sessionId: () => (S.sel.kind === "session" ? S.sel.id : ""), changed: () => { Follow.pin(); drawAll(); },
    fail: (text) => { S.error = text; drawAll(); }, snapshot: (frame) => Stream.fromSnapshot(frame, Date.now()),
    menu: (items, ev) => openMenu(items, ev),
  });

  // The conversations a session's clean starts left (threadearlier.js),
  // shown above the one it runs now; and the question that offers a clean
  // start when the prompt cache is cold (threadclean.js).
  const Earlier = EarlierView.create({ call, snapshot: (frame) => Stream.fromSnapshot(frame, Date.now()), changed: () => schedule() });
  const Older = OlderView.create({ call, stream: () => S.stream, sid: () => S.sel.id, parts: Win.PARTS, prepend: prependOlder, redial, changed: () => schedule() });
  const Shell = window.ccmuxThreadShell.create({ call, failed: (text) => { S.error = text; drawAll(); } });
  const Clean = window.ccmuxThreadClean.create({ dialog: () => $("clean-ask"), say: (text) => { $("clean-text").textContent = text; } });

  // A group's task queue (threadtasks.js) shows in the main area in place
  // of a conversation: opening it leaves the one on screen, and picking
  // anything (select) closes it. A part's builder is a session, so its
  // conversation opens here, in place of the queue. A worker from before
  // builders were sessions ran in a terminal, which this page does not show.
  const Tasks = window.ccmuxThreadTasks.create({
    user: () => S.user, windows: () => S.windows, changed: () => schedule(),
    leave: () => makeRoom(Tasks),
    openSession: (_wsId, _paneId, sessionId) => {
      if (sessionId) { select({ kind: "session", id: sessionId }); return; }
      S.error = "This worker ran in a terminal, so there is no conversation to open here.";
      drawAll();
    },
  });

  // A repo's to-do list (threadtodoview.js) opens full-width in #repo-todo
  // when clicking the sidebar count pill or the Dashboard's To-dos card;
  // its ← Dashboard button returns to that repo's Dashboard.
  const Todo = window.ccmuxThreadTodoView.create({
    user: () => S.user, model: () => S.draftModel, sdk: () => plannerSDK(), call, changed: () => schedule(), confirm: (q) => confirm(q),
    leave: () => makeRoom(Todo),
    openTodo: (r) => Todo.open(r),
    backToDash: (wsId) => select({ kind: "dash", ws: wsId }),
    // An item in a planning line links to the repo's planner.
    sessions: () => S.sessions, sessionHref: (id) => R.threadHref({ kind: "session", id }), openSession: (id) => select({ kind: "session", id }),
  });

  // What a group's sessions say to each other (threadpeersctl.js), and the
  // board of everything that waits for the person (threadboardctl.js): two
  // more views that take the conversation's place.
  const inGroup = (s, g) => { const w = S.windows.find((x) => x.id === g); return !!w && (w.workspaceIds || []).includes(s.workspaceId); };
  const Messages = window.ccmuxThreadPeersCtl.create({
    box: () => $("messages"), show: () => makeRoom(Messages), changed: () => schedule(),
    names: (g) => window.ccmuxThreadPeers.names(S.sessions.filter((s) => inGroup(s, g.id)), S.workspaces, Model.placeName),
  });
  const tasksUnread = () => (Tasks.unread() ? `The task list could not be read: ${Tasks.unread()}` : "");
  const Board = window.ccmuxThreadBoardCtl.create({
    box: () => $("board"), show: () => makeRoom(Board), changed: () => schedule(), call,
    later: (fn, ms) => setTimeout(fn, ms), cancel: (t) => clearTimeout(t), now: () => Date.now(),
    sessions: () => (Side.alone ? S.sessions.filter((s) => inGroup(s, Side.alone)) : S.sessions),
    tasks: () => Tasks.all().filter((t) => !Side.alone || t.windowId === Side.alone),
    asks: [KeyAsks, LoginAsks],
    unread: () => (S.listed ? [S.listError, tasksUnread(), KeyAsks.unread(), LoginAsks.unread()].filter(Boolean) : ["Reading what waits…"]),
    names: (s) => Model.placeOf(s, workspaceOf(s)),
    cardCtx: boardCtx, blocks: (s, turns) => Work.blocks(turns, rootsOf(s, turns), ""), answer: answerCardOf,
    openSession: (id) => select({ kind: "session", id }), openTask: (t) => Tasks.sidebar.openTask(t),
  });
  // The views that take the whole main area: at most one is open, and
  // picking anything closes it.
  const Views = [Tasks, Todo, Messages, Board];
  const fullView = () => Views.find((v) => v.isOpen()) || null;
  const closeViews = (but) => { for (const v of Views) if (v !== but) v.close(); };
  const makeRoom = (view) => { closeViews(view); pick({ kind: "none" }, S.sel.kind !== "none"); };

  // On a phone (threadphone.js) the list and the view on screen are two
  // screens; "‹ Threads" and the phone's Back go from a view to the list.
  const Phone = window.ccmuxThreadPhone.create({
    doc: document, history, location, swipe: window.ccmuxDrawerSwipe || null,
    media: window.matchMedia ? window.matchMedia("(max-width: 900px)") : null,
    viewOpen: () => S.sel.kind !== "none" || !!fullView(),
    toList: () => select({ kind: "none" }), over: () => Reader.over(),
  });

  // The markdown files a session writes for the person: a card under the
  // turn that made one (threaddoccards.js), and the reader beside the
  // conversation that a card or a link opens (threaddocctl.js).
  const readDoc = (path) => call("GET", `/v1/sessions/${encodeURIComponent(S.sel.id)}/document?path=${encodeURIComponent(path)}`);
  const DocCards = window.ccmuxThreadDocCards.create({ read: readDoc, changed: () => hold(drawStream), now: () => Date.now() });
  const Reader = window.ccmuxThreadDocCtl.create({
    doc: document, page: $("page"), panel: $("doc"), main: $("main"), read: readDoc, hold, learn: DocCards.learn,
    session: () => (S.sel.kind === "session" ? S.sel.id : ""), changed: () => schedule(), ago: (ms) => Model.ago(ms, Date.now()),
    avail: () => (window.innerWidth || 1440) - ($("side").offsetWidth || 0), // a phone's list is as wide as the window
    history, entry: () => Phone.entry(true), storage, later: (fn, ms) => setTimeout(fn, ms),
  });

  // The Git tab (threadcommits.js): what the picked session's repo
  // has not shipped yet.
  const Commits = window.ccmuxThreadCommits.create({ call, changed: () => schedule(), now: () => Date.now() });

  // A repo's Notes (threadnotesctl.js), in a pop-up from the header's
  // notepad button.
  const Notes = window.ccmuxThreadNotesCtl.create({
    call, fetch: (url, init) => fetch(url, init), user: () => S.user, repo: () => notesRepo(), storage,
    overlay: () => $("notes-overlay"), sheet: () => $("notes-sheet"),
    later: (fn, ms) => setTimeout(fn, ms), cancel: (t) => clearTimeout(t), listen: (type, fn) => window.addEventListener(type, fn),
  });

  // The 2-column Repo Dashboard and "+ Co-worker" modal (threaddashctl.js).
  const Dash = window.ccmuxThreadDashCtl.create({
    box: () => $("repo-dash"), dev: DevServer,
    overlay: () => $("cw-overlay"),
    sheet: () => $("cw-sheet"),
    call, fetch: (url, init) => fetch(url, init), user: () => S.user, storage,
    later: (fn, ms) => setTimeout(fn, ms), cancel: (t) => clearTimeout(t), listen: (type, fn) => window.addEventListener(type, fn),
    sdks: () => S.sdks, accounts: () => S.accounts, sessions: () => S.sessions,
    groupOf: (ws) => windowObjOf(ws),
    repoRow: (ws) => repoRowOf(ws),
    repoTasks: (ws) => { const g = windowObjOf(ws); return g ? Tasks.sidebar.repoTasks(g, { id: ws.id, name: Model.repoName(ws), path: ws.repoPath || "" }) : []; },
    todo: Todo,
    openAllTodos: (ws) => Todo.open(repoRowOf(ws) || { id: ws.id, name: Model.repoName(ws), path: ws.repoPath || "" }),
    openAllTasks: (ws) => { const g = windowObjOf(ws); if (g) Tasks.sidebar.openGroup(g); },
    openTask: (ws, t) => { const g = windowObjOf(ws); if (g) Tasks.sidebar.pickTask(g, { id: ws.id, name: Model.repoName(ws), path: ws.repoPath || "" }, t); },
    openSession: (id) => select({ kind: "session", id }),
    openDoc: (doc, ws) => openRepoDoc(doc, ws),
    openDocName: () => Reader.repoDocName(),
    onCoworkerCreated: (made) => {
      if (made && made.id) {
        S.sessions = S.sessions.filter((s) => s.id !== made.id).concat(made);
        select({ kind: "session", id: made.id });
      }
      loadLists();
    },
    changed: () => schedule(),
  });

  // --- the daemon ---

  async function call(method, path, body) {
    const init = { method, headers: {} };
    if (body instanceof Blob) init.body = body;
    else if (body !== undefined) { init.headers["Content-Type"] = "application/json"; init.body = JSON.stringify(body); }
    const r = await fetch(path, init);
    const data = r.status === 204 ? {} : await r.json().catch(() => ({}));
    if (!r.ok) throw Object.assign(new Error(data.error || `HTTP ${r.status}`), { status: r.status, code: data.code });
    return data;
  }

  // loadLists reads what the sidebar shows. A list that cannot be read keeps
  // its last value and says so; the others still draw. The complaint is this
  // read's alone: the next read that works takes it down, so a daemon that
  // was away for a moment does not leave "failed to fetch" on screen.
  async function loadLists() {
    let failed = "";
    const read = (path, pick) => call("GET", path).then(pick, (e) => { failed = `${path}: ${e.message}`; return null; });
    const [windows, workspaces, sessRes] = await Promise.all([
      read("/v1/windows", (d) => d.windows || d || []), read("/v1/workspaces", (d) => d || []), read("/v1/sessions", (d) => d || {}),
    ]);
    if (windows) S.windows = windows;
    if (workspaces) S.workspaces = workspaces;
    if (sessRes) {
      S.sessions = sessRes.sessions || [];
      if (typeof sessRes.sandboxGlobalOn === "boolean") S.sandboxGlobalOn = sessRes.sandboxGlobalOn;
    }
    KeyAsks.mark();
    LoginAsks.mark();
    S.listError = failed;
    S.listed = true;
    rememberCommands();
    if (!failed) arrive(); // a list that was not read must not read as "no such repo"
    drawAll();
    Side.load();
    Caps.listsChanged();
    Sandbox.listsChanged();
    KeyAsks.load();
    LoginAsks.load();
    Shares.load();
    if (Tasks.unread()) Tasks.refresh(); // nothing else reads it again until a task changes
    Todo.sessionsChanged();
    maybeActed();
    loadTeam();
  }

  // loadTeam reads what only a thread with helpers has: the threads' own
  // rows (a merge shows there) and, for the thread on screen, each member's
  // changes. A daemon with no threads, or a read that fails, costs the page
  // those lines and nothing else: the sessions already say who is in which
  // thread.
  async function loadTeam() {
    const rows = await call("GET", "/v1/threads").then((d) => d.threads || [], () => null);
    if (rows) S.threads = rows;
    const sess = session();
    const id = Team.teamId(sess, S.threads);
    const detail = id ? await call("GET", `/v1/threads/${id}`).then((d) => d, () => null) : null;
    if (Team.teamId(session(), S.threads) !== id) return; // another session was picked meanwhile
    S.detail = detail && detail.thread ? detail : null;
    schedule();
    watchMerge();
  }

  // mergeNow is the merge job of the thread on screen (threads.MergeView),
  // null when it has none to show.
  function mergeNow() {
    const sess = session();
    return sess && S.detail && S.detail.thread.id === Team.teamId(sess, S.threads) ? S.detail.merge || null : null;
  }

  // watchMerge reads the thread again in a moment while its merge runs: the
  // merge is a job outside the daemon, and nothing on the feed says which
  // step it has reached. One read is ever waiting, however often this is
  // asked.
  function watchMerge() {
    const line = Team.mergeLine(mergeNow(), Date.now());
    if (!line || !line.running || S.mergeWatch) return;
    S.mergeWatch = true;
    setTimeout(() => { S.mergeWatch = false; loadTeam(); }, 3000);
  }

  // drawMerge is the bar about the thread's merge: running (with Stop), or
  // how the last one that did not land ended.
  function drawMerge() {
    const line = Team.mergeLine(mergeNow(), Date.now());
    $("merge-bar").className = "bar " + (line && !line.running ? "amber" : "blue") + (line ? "" : " hidden");
    show("merge-dot", !!line && line.running);
    $("merge-text").textContent = line ? line.text : "";
    show("stop-merge", !!line && line.running && !line.stopping);
  }

  const session = () => (S.sel.kind === "session" ? S.sessions.find((s) => s.id === S.sel.id) || null : null);
  // isCurrent says sess is the session on screen. The session actions below
  // also run from a sidebar row's menu on another one (target), and only the
  // one on screen has a stream, a restart bar and a notice to keep.
  const isCurrent = (sess) => !!sess && S.sel.kind === "session" && S.sel.id === sess.id;
  const workspace = () => {
    const sess = session();
    const id = sess ? sess.workspaceId : (S.sel.kind === "draft" || S.sel.kind === "dash") ? S.sel.ws : "";
    return S.workspaces.find((w) => w.id === id) || null;
  };
  const windowObjOf = (ws) => (ws && S.windows.find((x) => (x.workspaceIds || []).includes(ws.id))) || null;
  function repoRowOf(ws) {
    if (!ws || ws.agent) return null;
    const g = Model.tree(S.windows, [ws], S.sessions)[0];
    return g && g.repos[0] ? g.repos[0] : null;
  }
  const activeTabOf = () => (S.sel.kind === "dash" ? "dashboard" : S.sel.kind === "session" ? S.sel.id : S.sel.kind === "draft" && S.sel.as === "lead" ? "lead-draft" : "");
  function rememberTab(sel) {
    if (!sel) return;
    if (sel.kind === "dash" && sel.ws) { Model.saveLastTab(storage(), sel.ws, "dashboard"); return; }
    if (sel.kind === "session") {
      const s = S.sessions.find((x) => x.id === sel.id);
      if (s && (s.kind === "lead" || s.kind === "coworker" || s.role === "builder")) Model.saveLastTab(storage(), s.workspaceId, s.id);
    }
  }
  async function openRepoDoc(doc, ws) {
    const enc = encodeURIComponent;
    Reader.openRepoDoc({
      wsId: ws.id, name: doc.name, title: doc.title, path: doc.path, status: doc.status, author: doc.author, tracked: !!doc.tracked,
      read: () => call("GET", `/v1/workspaces/${enc(ws.id)}/docs/file?name=${enc(doc.name)}`),
      targets: () => DashLogic.reviewTargets(repoRowOf(ws), ws, S.defaultSDK),
      onReview: async (target, docView) => {
        let targetId = target.id;
        if (target.draft) {
          const made = await call("POST", "/v1/sessions", { cwd: ws.repoPath, workspaceId: ws.id, kind: "lead", ...(leadSDK() ? { sdk: leadSDK() } : {}), model: S.draftModel });
          S.sessions = S.sessions.filter((s) => s.id !== made.id).concat(made);
          targetId = made.id;
        }
        await call("POST", `/v1/sessions/${enc(targetId)}/prompt`, { text: DashLogic.reviewPrompt(docView, ws.repoPath), sender: S.user });
        Reader.close();
        select({ kind: "session", id: targetId });
        loadLists();
      },
      onMakeTask: async (docView) => {
        const created = await call("POST", "/v1/todos", { repo: ws.repoPath, text: DashLogic.taskTodoText(docView, ws.repoPath), urgency: "medium", by: S.user });
        const body = { workspaceId: ws.id, sender: S.user, model: S.draftModel };
        if (plannerSDK()) body.sdk = plannerSDK();
        const id = created && created.todo && created.todo.id;
        if (!id) throw new Error("the to-do was not made, so nothing went to the planner");
        await call("POST", `/v1/todos/${id}/task`, body);
        Todo.refresh();
        Tasks.refresh();
        loadLists();
        return `Added #${id} to planning line`;
      },
      onDelete: async (docView) => {
        if (!confirm(`Delete "${docView.title || docView.name}"? It is gone for good.`)) return;
        await call("DELETE", `/v1/workspaces/${enc(ws.id)}/docs/file?name=${enc(docView.name)}`);
        Reader.close();
        Dash.noteDeleted(ws.id, docView.name);
      },
    });
  }
  const workspaceOf = (sess) => S.workspaces.find((w) => w.id === sess.workspaceId) || null;
  const rootsOf = (sess, turns) => Work.threadRoots(sess, (workspaceOf(sess) || {}).repoPath || "", turns);
  // roots are the folders the picked session's paths are written without:
  // its repo's, and a thread member's worktree (threadwork.js).
  const roots = () => { const ws = workspace(); return Work.threadRoots(session(), ws ? ws.repoPath || "" : "", S.stream.turns); };
  // notesRepo is the repo whose Notes the header offers: the one on screen
  // when on a session tab (Dashboard shows Notes inline); none for the task
  // queue or a role agent.
  function notesRepo() {
    if (S.sel.kind === "dash" || (fullView() && !Todo.isOpen())) return null;
    const id = Todo.isOpen() ? Todo.repoId() : (workspace() || {}).id;
    const ws = id ? S.workspaces.find((w) => w.id === id) : null;
    return ws && !ws.agent ? { id: ws.id, name: Model.repoName(ws) } : null;
  }
  const groupOf = (ws) => { const w = ws && S.windows.find((x) => (x.workspaceIds || []).includes(ws.id)); return w ? w.name : "Other"; };

  // --- what is on screen ---

  function select(sel, push = true) {
    closeViews();
    pick(sel, push);
  }

  // setDraftSDK moves the draft to an SDK. Its model and account are that
  // SDK's own, so they go when the SDK changes: a GPT model never stays on a
  // draft that went back to Claude.
  function setDraftSDK(sdk) {
    const changed = Model.normalizeSDK(sdk) !== Model.normalizeSDK(S.draftSDK);
    S.draftSDK = sdk;
    if (changed) S.draftModel = "";
    if (changed || !Model.supportsLLMAccount(sdk)) S.draftAccount = "";
  }

  // plannerSDK is the SDK a planner is asked for: the draft's, when the
  // person chose it or a model of it. "" has the daemon follow the repo's
  // main session.
  function plannerSDK() {
    return S.draftSDKPicked || S.draftModel ? Model.normalizeSDK(S.draftSDK) : "";
  }

  // leadSDK is the SDK a new main session is asked for. "" while the host's
  // default could not be read and nobody chose: the daemon then uses the
  // default itself, or says it cannot read it. The page never guesses one.
  function leadSDK() {
    return S.draftSDKPicked || S.defaultSDK || S.draftModel || S.draftAccount ? Model.normalizeSDK(S.draftSDK || S.defaultSDK) : "";
  }

  // pick puts sel on screen: select, minus closing the full views.
  function pick(sel, push = true) {
    Reader.left(); // its file was the last session's
    DocCards.reset();
    Past.reset();
    const changed = R.threadHref(S.sel) !== R.threadHref(sel);
    keepDraft(S.sel, sel);
    S.sel = sel;
    if (sel.kind === "draft" && changed) {
      S.draftSDKPicked = false;
      setDraftSDK(S.defaultSDK || "claude");
    }
    rememberTab(sel);
    if (push) history.pushState(Phone.entry(sel.kind !== "none"), "", Side.keepAlone(R.threadHref(sel)));
    S.stream = Stream.fresh();
    S.drawn.clear();
    $("blocks").textContent = "";
    $("cards").textContent = ""; // drawCards draws nothing for a new conversation's no cards
    S.cardsSig = "";
    S.open.clear();
    S.win = Win.fresh();
    Object.assign(S, { error: "", restarted: false, awaitBoot: null, picked: "", menu: false, detail: null, said: "", goto: "", note: "" });
    closeSock();
    if (sel.kind === "session") openSock();
    drawAll();
    maybeActed();
    loadTeam();
  }

  // keepDraft puts what is typed and attached for from aside and brings back
  // what was left for to: a composer belongs to one conversation, in memory
  // only (a reload starts empty).
  function keepDraft(from, to) {
    const input = $("input"), at = R.threadHref(from), next = R.threadHref(to);
    if (at === next) return;
    if (input.value || S.images.length) S.drafts.set(at, { text: input.value, images: S.images });
    else S.drafts.delete(at);
    const back = S.drafts.get(next) || { text: "", images: [] };
    S.drafts.delete(next);
    input.value = back.text;
    S.images = back.images;
    markDrafts();
    Mention.close(); // an open "@" list was for the text that left
  }

  // markDrafts tells update.js that text waits for another conversation: a
  // reload onto a new build would lose it, like text in the box.
  const markDrafts = () => $("page").classList.toggle("has-drafts", S.drafts.size > 0);

  // --- "go to this repo": a bare ?ws=, in the address or a notification ---

  const agentSession = (wsId) => S.sessions.find((s) => s.workspaceId === wsId && s.kind === "agent" && s.state !== "done") || null;

  // repoTarget is where workspace id leads, from the lists just read: what
  // a click on its row opens, or a note saying why there is nothing. It
  // starts nothing: an agent with no session is started by a click only.
  function repoTarget(id) {
    const ws = S.workspaces.find((w) => w.id === id);
    if (!ws) return { note: "The repo that link or notification names is not on this host any more." };
    if (ws.agent) {
      const sess = agentSession(id);
      return sess ? { sel: { kind: "session", id: sess.id } } : { note: `${Model.repoName(ws)} has no conversation now. Click it below to start it.` };
    }
    for (const g of sideGroups()) {
      const r = g.repos.find((x) => x.id === id);
      if (r) return { sel: helperAsking(r) || rowTarget(r, g, false) };
    }
    return { sel: { kind: "dash", ws: id } };
  }

  // helperAsking is a helper in repo r that waits for a person, when none of
  // the repo's own sessions does: its alert names this repo, but the row,
  // which leaves helpers to their thread, would open the Dashboard.
  function helperAsking(r) {
    if (r.alert.state === "waiting") return null;
    const s = S.sessions.find((x) => x.workspaceId === r.id && x.role === "helper" && Model.stateOf(x) === "waiting");
    return s ? { kind: "session", id: s.id } : null;
  }

  // arrive ends a "go to this repo" once the lists are read. One the page
  // was opened at has its address replaced, in the same history entry; one
  // tapped while something else is on screen is an ordinary pick, and no
  // pick at all when its conversation is the one on screen.
  function arrive() {
    const opened = S.sel.kind === "repo";
    const id = S.goto || (opened ? S.sel.ws : "");
    if (!id) return;
    const to = repoTarget(id);
    const sel = to.sel || { kind: "none" };
    S.goto = "";
    if (opened) {
      history.replaceState(to.sel ? history.state : null, "", Side.keepAlone(R.threadHref(sel)));
      pick(sel, false);
    } else if (!onScreen(sel)) select(sel);
    S.note = to.note || "";
    drawAll();
  }

  const onScreen = (sel) => !fullView() && R.threadHref(sel) === R.threadHref(S.sel);

  // placeOf is what an address of this page names, whatever else it carries
  // (the w= and t= of a tap). openedAt is the one this page was loaded at.
  const placeOf = (query) => R.threadHref(R.parseThread(query)) + " " + (new URLSearchParams(query).get("settings") || "");
  const openedAt = placeOf(location.search);
  let setReady;
  const ready = new Promise((done) => { setReady = done; }); // boot has come far enough for a pick

  // follow goes where a notification tap points, without loading the page
  // again: push.js calls it, and forgets the tap once it is done. atBoot is a
  // tap found waiting when the page loaded, which is most often the very one
  // that loaded it.
  async function follow(url, atBoot) {
    await ready;
    const [path, query = ""] = String(url).split("?");
    if (path !== R.THREADS && path !== "/threads.html") { location.href = url; return; }
    if (atBoot && placeOf(query) === openedAt) return;
    const settingsPage = new URLSearchParams(query).get("settings");
    if (settingsPage) Settings.open(settingsPage);
    const sel = R.parseThread(query);
    if (sel.kind === "none") return; // it only asks for the page, which is here
    if (sel.kind === "repo") { S.goto = sel.ws; await Tasks.refresh(); } else if (!onScreen(sel)) select(sel);
    await loadLists(); // a page the phone had frozen has old ones
  }
  window.ccmuxTap = follow;

  // openAgent starts a role agent that has no session and opens the one it
  // gets, unless the person has gone elsewhere meanwhile. What goes wrong is
  // said above the sidebar, where the click was: on a phone nothing else is
  // on screen.
  async function openAgent(a, g) {
    if (S.waking.has(a.id)) return;
    if (!g.id) { S.note = `${a.name} is in no group, and an agent can only start in one.`; drawAll(); return; }
    const was = S.sel, ws = S.workspaces.find((w) => w.id === a.id) || {};
    S.waking.add(a.id);
    Object.assign(S, { note: "", doing: `Starting ${a.name}…` });
    drawAll();
    let why = `${a.name} runs in a terminal, which this page does not show.`, id = "";
    try {
      const pane = await call("POST", `/v1/windows/${encodeURIComponent(g.id)}/agents/${encodeURIComponent(ws.agent || a.name)}`, { prompt: "", createdBy: S.user });
      id = pane.sessionId || "";
    } catch (e) { why = `${a.name} did not start: ${e.message}`; }
    await loadLists();
    S.waking.delete(a.id);
    S.doing = "";
    id = id || (agentSession(a.id) || {}).id; // refused because something else had just started it
    if (!id) S.note = why;
    else if (S.sel === was) { select({ kind: "session", id }); return; }
    drawAll();
  }

  function closeSock() {
    const s = S.sock;
    S.sock = null;
    if (s) s.close();
  }

  // openSock dials the picked session's stream from where the page stands:
  // the runner process it was reading and the last event it has.
  function openSock() {
    const id = S.sel.id;
    const proto = location.protocol === "https:" ? "wss" : "ws";
    const sock = new WebSocket(`${proto}://${location.host}/v1/sessions/${encodeURIComponent(id)}/ws?${Stream.dialQuery(S.stream, Win.PARTS)}`);
    S.sock = sock;
    sock.onopen = () => S.retry.ok();
    sock.onmessage = (ev) => { if (S.sock === sock) onFrame(JSON.parse(ev.data)); };
    sock.onclose = () => {
      if (S.sock !== sock) return; // closed on purpose, or another session was picked
      S.sock = null;
      setTimeout(() => { if (!S.sock && S.sel.kind === "session" && S.sel.id === id) openSock(); }, S.retry.next());
    };
  }

  function onFrame(frame) {
    const out = Stream.apply(S.stream, frame, Date.now());
    S.stream = out.state;
    if (out.resync) {
      redial(); // something was missed
      return;
    }
    if (out.all) afterSnapshot();
    if (frame && frame.t === "event" && frame.data && frame.data.type === "session.idle") {
      Sandbox.refreshViolations(session());
    }
    rememberCommands();
    schedule();
  }

  // redial forgets the place and dials again for a snapshot.
  function redial() {
    S.stream.boot = "";
    S.stream.seq = 0;
    closeSock();
    if (S.sel.kind === "session") openSock();
  }

  // prependOlder puts a read of earlier turns (threadolder.js) in front of
  // the conversation and keeps the reader's place; one read from another
  // runner process than the stream follows is dropped for a fresh snapshot.
  function prependOlder(st, frame) {
    keepPlace(() => {
      if (Stream.prepend(st, frame, Date.now()).resync) redial();
    });
  }

  // rememberCommands keeps the command list the session on screen said, so
  // a draft of its repo can offer it before its own session starts. Called
  // on every frame and when the lists load (a snapshot can land before the
  // page knows whose session it is); it acts once per new info. It starts
  // from what storage holds now, so another tab's lists are not lost.
  function rememberCommands() {
    const sess = session();
    if (!sess || S.stream.info === S.cmdsFrom) return;
    S.cmdsFrom = S.stream.info;
    const next = Cmds.remember(cmdMemo(), sess.workspaceId, sess.kind === "lead", S.stream.info, Date.now());
    if (next === S.cmds) return;
    S.cmds = next;
    Cmds.save(storage(), next);
  }

  // cmdMemo is the remembered lists: storage's, which other tabs write too,
  // or this page's own when storage holds none (blocked, or nothing yet).
  const cmdMemo = () => { const kept = Cmds.load(storage()); return Object.keys(kept).length ? kept : S.cmds; };

  // cmdInfo is where the picked conversation's commands come from: its
  // session's own word, or for a draft what its repo's sessions said last.
  const cmdInfo = () => (S.sel.kind === "draft" ? Cmds.forDraft(cmdMemo(), S.sel.ws, S.sel.as === "lead") : S.stream.info || {});

  // afterSnapshot: a snapshot from another runner process than the one
  // "Restart now" was pressed on is that restart having happened.
  function afterSnapshot() {
    S.drawn.clear();
    $("blocks").textContent = "";
    S.cardsSig = "";
    S.jump = true; // a conversation just loaded opens at its end
    if (S.awaitBoot !== null && S.stream.boot && S.stream.boot !== S.awaitBoot) {
      S.awaitBoot = null;
      S.restarted = true;
      loadLists(); // the row now says what the new start loaded
    }
  }

  // --- drawing ---

  function schedule() {
    if (S.dirty) return;
    S.dirty = true;
    requestAnimationFrame(() => { S.dirty = false; drawAll(); });
  }

  function drawAll() {
    const ws = workspace();
    const isDash = S.sel.kind === "dash" && !!ws && !ws.agent && !fullView();
    $("page").classList.toggle("dash-mode", isDash);
    show("repo-dash", isDash);
    drawSide();
    drawHead();
    drawRepoTabs(ws);
    if (isDash) Dash.draw(ws); else Dash.leave();
    $("page").classList.toggle("view-mode", Messages.isOpen() || Board.isOpen());
    show("messages", Messages.isOpen());
    show("board", Board.isOpen());
    Messages.draw();
    Board.draw();
    drawLoadout();
    drawBars();
    drawStream();
    drawDetail();
    drawComposer();
    Live.draw();
    Reader.watch(S.stream.turns, !!S.stream.busy);
    Phone.sync(R.threadHref(S.sel));
  }

  // repoTaskInfo summarizes a repo's needing tasks and maps them onto any live
  // builder sessions in this repo so orange alerts light up and jump to the
  // builder tab directly (and only light Dashboard when no builder is live).
  function repoTaskInfo(g, r) {
    const tasks = g && g.id ? Tasks.sidebar.repoTasks(g, r) : [];
    const needy = tasks.filter((t) => Tq.repoNeedsPerson(t, r.path));
    if (!needy.length) return { taskNeeds: false, taskSession: null, dashTaskNeeds: false, needyBuilders: null };
    const byId = new Map((r.threads || []).map((t) => [t.session.id, t.session]));
    const builders = Tq.builderTasks(needy, r.path || "", new Set(byId.keys()));
    const byTask = new Map();
    for (const [sid, t] of builders.entries()) byTask.set(t.id, byId.get(sid));
    const needyBuilders = new Set(builders.keys());
    const firstBuilder = needy.map((t) => byTask.get(t.id)).find(Boolean) || null;
    const dashTaskNeeds = needy.some((t) => !byTask.has(t.id));
    return { taskNeeds: true, taskSession: firstBuilder, dashTaskNeeds, needyBuilders };
  }

  function drawRepoTabs(ws) {
    const on = !!ws && !ws.agent && !fullView();
    show("repo-tabs", on);
    if (!on) return;
    const r = repoRowOf(ws);
    if (!r) return;
    if (!Dash.hasLoaded(ws.id)) Dash.loadDocs(ws.id, false);
    const info = repoTaskInfo(windowObjOf(ws), r);
    const tabs = Model.repoTabs(r, {
      activeTab: activeTabOf(),
      activeSession: session(),
      docCount: Dash.docCount(ws.id),
      taskNeeds: info.dashTaskNeeds,
      needyBuilders: info.needyBuilders,
      defaultSdk: S.sel.kind === "draft" && S.sel.as === "lead" ? (S.draftSDK || S.defaultSDK) : S.defaultSDK,
      ws,
    });
    View.tabStrip($("repo-tabs"), tabs, {
      pickTab: (t) => {
        if (t.kind === "dash") select({ kind: "dash", ws: ws.id });
        else if (t.kind === "draft") select({ kind: "draft", ws: ws.id, as: t.as || "lead" });
        else select({ kind: "session", id: t.id });
      },
      closeTemp: () => select({ kind: "dash", ws: ws.id }),
      addCoworker: () => Dash.openCoworker(ws),
    });
  }

  // drawSide leaves the sidebar alone while a group is being dragged: a
  // redraw would take away the element the drag started on.
  function drawSide() {
    const sess = session();
    const ws = workspace();
    if (!Side.dragging()) drawTree(sess, ws);
    const info = S.stream.info || {};
    if (info.runtime === "antigravity") {
      const ver = info.agyVersion || S.stream.sdk;
      $("side-version").textContent = ver ? `Antigravity ${ver}` : "Antigravity";
    } else if (info.runtime === "opencode") {
      const ver = info.opencodeVersion || S.stream.sdk;
      $("side-version").textContent = ver ? `OpenCode ${ver}` : "OpenCode";
    } else if (info.runtime === "codex") {
      const ver = info.codexVersion || S.stream.sdk;
      $("side-version").textContent = ver ? `Codex ${ver}` : "Codex";
    } else {
      $("side-version").textContent = info.claudeCode || S.stream.sdk ? `Claude Code ${info.claudeCode || "?"} · SDK ${S.stream.sdk || "?"}` : "";
    }
  }

  // sideGroups is the sidebar's groups, each repo with what needs a person
  // rolled up into its row.
  function sideGroups() {
    const groups = Team.decorate(Model.tree(S.windows, S.workspaces, S.sessions), S.sessions, S.workspaces, S.threads);
    for (const g of groups) {
      for (const r of g.repos) {
        const info = repoTaskInfo(g, r);
        Model.rollupRepo(r, info.taskNeeds, info.taskSession);
      }
    }
    return groups;
  }

  function drawTree(sess, ws) {
    View.sidebar($("tree"), Side.arrange(sideGroups()), {
      isLead: (r) => !fullView() && !!ws && ws.id === r.id,
      isSession: (s) => !!sess && s.id === sess.id,
      inRepo: (r) => (!fullView() || Todo.isOpen()) && !!ws && ws.id === r.id,
      pickRepo,
      pickSession: (s) => select({ kind: "session", id: s.id }),
      openAgent,
      menu: (kind, item, e) => (kind === "agent" ? agentMenu(item, e) : Caps.menu(kind, item, e)),
      tasks: Tasks.sidebar,
      todos: Todo.sidebar,
      board: Board.sidebar,
      side: { ...Side.side, note: () => [S.note, Side.side.note()].filter(Boolean).join(" "), doing: () => S.doing },
    });
  }

  const repoClickAlert = (r, g) => (g && g.id
    ? repoTaskInfo(g, r)
    : { taskNeeds: !!(r.alert && r.alert.task), taskSession: r.alert ? r.alert.session : null });

  // rowTarget is where repo r's row leads, by the 1-row sidebar rule:
  // flashing -> flashing session (including a needing task's live builder);
  // quiet + same repo on session tab -> Dashboard;
  // quiet otherwise -> last open tab for this repo (or Dashboard).
  // sameRepo is a second click on the repo on screen; an alert is never one.
  function rowTarget(r, g, sameRepo) {
    const info = repoClickAlert(r, g);
    return Model.repoClickTarget(r, {
      taskNeeds: info.taskNeeds,
      taskSession: info.taskSession,
      sameRepo,
      activeTab: sameRepo ? activeTabOf() : "",
      lastTab: Model.readLastTab(storage(), r.id),
    });
  }

  function pickRepo(r, g) {
    const curWs = workspace();
    const target = rowTarget(r, g, !fullView() && !!curWs && curWs.id === r.id);
    if (!onScreen(target)) select(target);
  }

  // isMerging says the picked session's thread has a merge job running right
  // now: S.detail is freshest when loaded for this thread, else S.threads.
  function isMerging(sess) {
    const id = Team.teamId(sess, S.threads);
    if (!id) return false;
    if (S.detail && S.detail.thread.id === id) {
      const m = S.detail.merge;
      return (!!m && (m.state === "running" || m.state === "stopping")) || S.detail.thread.state === "merging";
    }
    return (S.threads || []).some((t) => t.id === id && t.state === "merging");
  }

  // liveState is where the picked session is right now: its row's word,
  // sharpened by what its stream just said.
  function liveState(sess) {
    if (S.stream.where === "starting" || S.stream.where === "updating") return S.stream.where;
    const state = Model.stateOf(sess);
    if (state === "ended" || state === "asleep" || state === "unknown" || state === "stuck") return state;
    if (S.stream.cards.length || sess.keyAsk || sess.loginAsk) return "waiting";
    if (S.stream.busy) return "running";
    if (isMerging(sess)) return "merging";
    return state === "running" ? "idle" : state;
  }

  function headText(sess, ws) {
    if (fullView()) return fullView().title();
    const repo = ws ? Model.repoName(ws) : "";
    const group = groupOf(ws);
    if (S.sel.kind === "dash" && ws) {
      const cws = S.sessions.filter((s) => s.workspaceId === ws.id && (s.kind === "lead" || s.kind === "coworker") && s.state !== "done").length;
      const docsWhere = Dash.trackedOf(ws.id) ? "docs in git" : ".ccmux/docs";
      return { title: repo, meta: `${group} · ${cws} co-worker${cws === 1 ? "" : "s"} · ${docsWhere}` };
    }
    if (sess && sess.threadId) return { title: Model.titleOf(sess, ws), meta: Team.metaLine(sess, S.sessions, S.workspaces, group, S.threads) };
    if (sess && sess.kind === "agent") return { title: Model.titleOf(sess, ws), meta: `${group} · role agent${sess.agentVersion ? " · base " + sess.agentVersion : ""} · a message starts it` };
    if (sess && sess.kind === "planner") return { title: Model.titleOf(sess, ws), meta: `${group} · ${repo}'s planner · plans to-do items and files them as tasks` };
    if (sess && sess.kind === "coworker") {
      return { title: repo || Model.titleOf(sess, ws), meta: `${group} · co-worker · ${Model.tabLabel(sess, ws)}` };
    }
    if (sess) {
      const lead = sess.kind === "lead";
      const cws = S.sessions.filter((s) => s.workspaceId === sess.workspaceId && s.kind === "coworker" && s.state !== "done").length;
      return { title: Model.titleOf(sess, ws), meta: lead ? `${group} · main session${sess.title ? " · " + sess.title : ""}${cws ? ` · ${cws} co-worker${cws === 1 ? "" : "s"}` : ""}` : `${group} · lead: ${repo}` };
    }
    if (S.sel.kind === "draft" && ws) {
      const lead = S.sel.as === "lead";
      return { title: lead ? repo : "New thread", meta: `${group} · ${lead ? "main session for " + repo : "a new thread under " + repo} · it starts with your first message` };
    }
    if (S.sel.kind === "none") return { title: "Repos", meta: "" };
    if (S.sel.kind === "repo") return { title: "…", meta: "" }; // arrive has yet to say what it means
    // Named in the address but not in the lists: not read yet, or gone.
    return S.listed ? { title: "Not found", meta: "This session or repo is not on this host any more." } : { title: "…", meta: "" };
  }

  function drawHead() {
    const sess = session();
    const ws = workspace();
    const isDash = S.sel.kind === "dash" && !!ws && !ws.agent && !fullView();
    const text = headText(sess, ws);
    $("title").textContent = text.title;
    $("meta").textContent = text.meta;
    document.title = text.title + " · ccmux";
    const state = sess ? liveState(sess) : "";
    const status = $("state");
    status.className = "status " + state + (sess ? "" : " hidden");
    status.textContent = { starting: "Starting", updating: "Updating" }[state] || Model.stateLabel(state);
    const openBadge = window.ccmuxThreadSandbox.showOpenBadge(S.sandboxGlobalOn, sess, S.sessions, ws);
    show("sandbox-badge", openBadge);
    if (openBadge) $("sandbox-badge").textContent = "Open (unsandboxed)";
    const live = !!sess && sess.state !== "done";
    const agent = !!sess && sess.kind === "agent"; // its base names its model, and its name
    const canPick = !isDash && ((live && !agent) || (S.sel.kind === "draft" && !!ws));
    show("model-box", canPick);
    const sv = Model.sdkView(sess || { sdk: S.draftSDK }, S.stream.info, S.sdks);
    show("sdk-box", canPick && (sv.multi || sv.wanted !== "claude"));
    show("past", agent);
    show("stop", !isDash && live && (S.stream.busy || S.stream.cards.length > 0));
    const bar = !isDash && (live || (S.sel.kind === "draft" && !!ws));
    show("more", bar);
    show("notes", !!notesRepo());
    $("more").classList.toggle("blank", !live);
    show("start-over", live && !agent);
    show("restart", live && !agent); // an agent restarts from its editor
    show("rename", !!sess && !agent);
    drawModel(sess, canPick);
    drawGauge(sess, bar);
  }

  // drawGauge is the header's context and cache gauge for the open session;
  // a tick redraws it so the cache counts down between messages.
  // Its place is kept whenever the bar is (bar), blank until a reply says
  // how full the context is.
  function drawGauge(sess, bar) {
    const box = $("gauge");
    const g = sess && sess.state !== "done" ? Gauge.gauge(S.stream.result, Date.now(), S.stream.busy) : null;
    show("gauge", bar || !!g);
    box.classList.toggle("blank", !g);
    box.textContent = "";
    if (!g) return;
    if (g.percent !== null) box.appendChild(ring(g.percent, g.ctx));
    g.parts.forEach((p, i) => {
      if (i) box.appendChild(document.createTextNode(p.cls === "cold" ? " " : " · "));
      box.appendChild(View.el("span", p.cls, p.cls === "cold" ? "\u2744" : p.text));
    });
    box.title = g.title;
  }

  // ring is the gauge's context share as a small ring, orange near full.
  function ring(percent, cls) {
    const r = View.el("span", "ring", "");
    const fill = cls === "warn" ? "var(--wait)" : "var(--muted)";
    r.style.background = `conic-gradient(${fill} ${Math.min(100, Math.max(0, percent))}%, var(--line3) 0)`;
    return r;
  }

  // fillSelect sets a header picker's options (only when they changed, so
  // an open list is not rebuilt under the person) and its value.
  function fillSelect(select, options, value) {
    const sig = JSON.stringify(options);
    if (select.dataset.sig !== sig) {
      select.dataset.sig = sig;
      select.textContent = "";
      for (const o of options) { const opt = View.el("option", "", o.label); opt.value = o.value; select.appendChild(opt); }
    }
    select.value = value;
  }

  const MODEL_PICK_PLACEHOLDER = "__ccmux_pick_model__";
  const ACCOUNT_MODELS_RETRY_MS = 15000;

  // fillModelSelect fills #model either flat (<= 12 options) or grouped by
  // provider prefix when filtered (> 12 options). Keeps wanted selected via a
  // disabled placeholder when filtered out so clicking any single match fires
  // onchange and the pill never displays an unsaved model.
  function fillModelSelect(select, options, query, wanted) {
    if (options.length <= Model.MODEL_FILTER_THRESHOLD) {
      fillSelect(select, options, wanted);
      return;
    }
    const groups = Model.filterModelGroups(options, query);
    const matched = groups.flatMap((g) => g.options);
    const hasWanted = matched.some((o) => o.value === wanted);
    const cur = hasWanted ? null : options.find((o) => o.value === wanted);
    const holdLabel = hasWanted ? "" : (cur ? `${cur.label} (current)` : "Select a match…");
    const sig = JSON.stringify([query, holdLabel, groups]);
    if (select.dataset.sig !== sig) {
      select.dataset.sig = sig;
      select.textContent = "";
      appendFilteredModelOptions(select, groups, matched, holdLabel, hasWanted);
    }
    select.value = hasWanted ? wanted : MODEL_PICK_PLACEHOLDER;
  }

  function appendFilteredModelOptions(select, groups, matched, holdLabel, hasWanted) {
    if (!matched.length) {
      const empty = View.el("option", "", "No matching models");
      empty.value = MODEL_PICK_PLACEHOLDER;
      empty.disabled = true;
      select.appendChild(empty);
      return;
    }
    if (!hasWanted) {
      const hold = View.el("option", "", holdLabel);
      hold.value = MODEL_PICK_PLACEHOLDER;
      hold.disabled = true;
      select.appendChild(hold);
    }
    for (const g of groups) {
      const target = g.provider ? select.appendChild(Object.assign(View.el("optgroup"), { label: g.provider })) : select;
      for (const o of g.options) { const opt = View.el("option", "", o.label); opt.value = o.value; target.appendChild(opt); }
    }
  }

  function ensureAccountModels(name) {
    if (!name) return;
    const cached = S.accountModels.get(name);
    if (cached && (cached.status === "loading" || cached.status === "ok" || Date.now() - cached.at < ACCOUNT_MODELS_RETRY_MS)) return;
    const pending = { status: "loading", models: [], at: Date.now() };
    S.accountModels.set(name, pending);
    call("GET", `/v1/llm/accounts/${encodeURIComponent(name)}/models`).then(
      (r) => { if (S.accountModels.get(name) !== pending) return; S.accountModels.set(name, { status: "ok", models: (r && r.models) || [], at: Date.now() }); schedule(); },
      (e) => { if (S.accountModels.get(name) !== pending) return; S.accountModels.set(name, { status: "err", error: (e && e.message) || "could not load models", models: [], at: Date.now() }); schedule(); },
    );
  }

  function accountModelView(target, acv) {
    ensureAccountModels(acv.wanted);
    const cached = S.accountModels.get(acv.wanted);
    const options = Model.accountModelOptions(cached ? cached.models : [], target.model || "");
    const wanted = target.model || "";
    const wantedOpt = options.find((o) => o.value === wanted) || options[0];
    const runningId = S.stream.info && S.stream.info.model ? S.stream.info.model : "";
    const strip = (id) => String(id || "").replace(/^ccmux\//, "");
    const pending = !!runningId && !!wanted && strip(runningId) !== strip(wanted);
    const wantedName = wanted ? wantedOpt.label : `${acv.wanted} (default)`;
    const loadError = cached && cached.status === "err" ? cached.error : "";
    return { options, wanted: wantedOpt.value, wantedName, runningName: runningId, pending, loadError };
  }

  // drawModel is the header's SDK, Account, Model and Advisor pickers and the
  // bar that says a pick applies on the next restart. All apply then; one bar
  // and one Restart now serve all of them.
  function drawModel(sess, canPick = !$("model-box").classList.contains("hidden")) {
    const target = sess || { sdk: S.draftSDK, model: S.draftModel, llmAccount: S.draftAccount };
    const sv = Model.sdkView(target, S.stream.info, S.sdks);
    const acv = Model.accountView(target, S.accounts);
    fillSelect($("sdk"), sv.options, sv.wanted);
    show("account-box", canPick && Model.supportsLLMAccount(sv.wanted) && acv.show);
    fillSelect($("account"), acv.options, acv.wanted);
    const mv = Model.supportsLLMAccount(sv.wanted) && acv.custom ? accountModelView(target, acv) : Model.modelView(target, S.stream.info, S.sdks);
    const filterKey = (sess ? sess.id : "draft") + ":" + sv.wanted + ":" + acv.wanted;
    const filterEl = $("model-filter");
    if (filterEl) {
      if (S.modelFilterFor !== filterKey) { S.modelFilterFor = filterKey; filterEl.value = ""; }
      show("model-filter", canPick && mv.options.length > Model.MODEL_FILTER_THRESHOLD);
    }
    fillModelSelect($("model"), mv.options, filterEl ? filterEl.value : "", mv.wanted);
    $("model").title = mv.loadError ? "Couldn't load models: " + mv.loadError : "";
    const live = !!sess && sess.state !== "done";
    const av = drawAdvisor(sess, live, mv, sv, acv);
    const advPending = live && sv.wanted === "claude" && !acv.custom && av.pending;
    const modPending = live && (mv.pending || S.picked === sess.id);
    drawRestartBar(sess, Advisor.restartBar(mv, av, modPending, advPending, live ? sv : null), mv);
    window.ccmuxThreadPill.sync($);
  }

  // drawAdvisor is the Advisor picker, beside the Model one: for a live Claude
  // session that is not a role agent's, and for a new Claude draft. Hidden on
  // non-Claude SDKs and third-party/manual accounts (advisorModel is Claude-only).
  function drawAdvisor(sess, live, mv, sv, acv) {
    const draft = !sess && S.sel.kind === "draft" && !!workspace();
    const isClaude = (!sv || sv.wanted === "claude") && !(acv && acv.custom);
    const av = Advisor.advisorView(sess || { advisor: S.draftAdvisor }, sess ? S.stream.info : null, mv.wanted || (S.stream.info && S.stream.info.model));
    show("advisor-box", isClaude && ((live && sess.kind !== "agent") || draft));
    fillSelect($("advisor"), av.options, av.wanted);
    return av;
  }

  // drawRestartBar is "applies on the next restart" with Restart now, or
  // its small button once the person said later, or "Restarted on".
  function drawRestartBar(sess, bar, mv) {
    const later = bar.pending && S.later.has(sess.id);
    show("model-bar", bar.pending && !later);
    show("restart-later", later);
    // Short, beside the state in the title row; the tip says what it applies.
    $("restart-later").textContent = "Restart";
    $("restart-later").title = `Restart to apply ${bar.what}: it applies on the next restart`;
    const text = $("model-bar-text");
    text.textContent = "";
    text.appendChild(View.el("strong", "", `${bar.what} applies on the next restart.`));
    text.appendChild(document.createTextNode(bar.sdkSwitch ? ` This session ${bar.keeps}.` : ` This session ${bar.keeps} until then.`));
    show("restarted-bar", S.restarted && !bar.pending);
    $("restarted-bar").textContent = `Restarted on ${mv.runningName || mv.wantedName}. The session picked up where it was.`;
  }

  // drawLoadout says a running session's skills and plugins moved on since
  // it started (the daemon's loadoutStale). Not while a restart is on its
  // way, and not beside the model's bar, whose Restart now does the same.
  function drawLoadout() {
    const sess = session();
    const ws = workspace();
    const waiting = S.awaitBoot !== null || !$("model-bar").classList.contains("hidden");
    show("loadout-bar", !!sess && !!sess.loadoutStale && sess.state !== "done" && !waiting);
    const stale = ws && !ws.agent ? window.ccmuxThreadSandbox.staleSessions(S.sessions, ws.id) : [];
    const showSb = stale.length > 0 && !waiting && !fullView();
    show("sandbox-bar", showSb);
    if (showSb) $("sandbox-bar-text").textContent = window.ccmuxThreadSandbox.staleBarText(stale.length);
  }

  function drawBars() {
    const sess = session();
    // What a thread action just answered, and the session's own notice: one
    // never hides the other.
    const note = [S.said, S.stream.note || (sess && sess.note) || ""].filter(Boolean).join(" ");
    show("notice-bar", !!note);
    $("notice-bar").textContent = note;
    drawMerge();
    show("past-bar", Past.on());
    $("past-text").textContent = Past.bar();
    const error = S.error || S.stream.error || S.listError || tasksUnread() || KeyAsks.unread() || LoginAsks.unread();
    show("error-bar", !!error);
    $("error-bar").textContent = error;
    // The goal line is only there when the session wrote one (a helper's
    // task); help text in its place said the same thing every time.
    const goal = (sess && sess.goal) || "";
    show("goal", !!goal);
    $("goal-text").textContent = goal;
  }

  // agentName is who answers in a session: "Claude" or "Antigravity". For
  // the session on screen its runner's own word wins (a switch waits for a
  // restart); another row, and a draft, go by what they ask for.
  function agentName(sess) {
    const target = sess || (S.sel.kind === "draft" ? { sdk: S.draftSDK } : null);
    const sv = Model.sdkView(target, isCurrent(sess) ? S.stream.info : null, S.sdks);
    return sv.runningName || sv.wantedName;
  }

  const viewCtx = () => {
    const sess = session();
    const ws = workspace();
    const repo = roots();
    const agent = agentName(sess);
    const isAgy = (sess && sess.sdk === "antigravity") || (S.stream.info && S.stream.info.runtime === "antigravity");
    return {
      sessionId: S.sel.kind === "session" ? S.sel.id : "", now: Date.now(), // from the address: the stream can be ahead of the lists
      who: ws ? `${agent} · ${Model.repoName(ws)}${sess && sess.kind === "lead" ? " lead" : ""}` : agent,
      agent,
      isOpen: (id) => S.open.has(id),
      toggle: (id) => { if (!S.open.delete(id)) S.open.add(id); schedule(); },
      rel: (path) => Work.rel(path, repo),
      diffFor: (req) => diffOfCall(S.stream.turns, req.tool && req.tool.callID),
      answer: answerCardOf(S.sel.id),
      retry: retryPending,
      drop: dropPending,
      edit: S.sel.kind === "session" && !Past.on() ? (b) => Edit.edit(S.sel.id, b, agent) : null,
      showEarlier, openDoc: S.sel.kind === "session" ? Reader.open : null,
      step: Past.on() ? "" : Work.liveStep(S.stream.todos, isAgy), // what an Antigravity turn says it is on
    };
  };

  // boardCtx is what a tile of the board draws its session's card and last
  // words with: the conversation's own drawing, read only but for the card.
  function boardCtx(sess, turns, info) {
    const sv = Model.sdkView(sess, info || null, S.sdks), agent = sv.runningName || sv.wantedName;
    const dirs = rootsOf(sess, turns);
    return {
      sessionId: sess.id, now: Date.now(), who: agent, agent, isOpen: () => false, toggle() {}, edit: null, openDoc: null, step: "",
      rel: (path) => Work.rel(path, dirs), diffFor: (req) => diffOfCall(turns, req.tool && req.tool.callID),
    };
  }

  // diffOfCall is the change a pending tool call would make, for its card.
  function diffOfCall(turns, callID) {
    if (!callID) return null;
    for (const t of turns) for (const p of t.parts) if (p.callID === callID && p.state && p.state.diff) return p.state.diff;
    return null;
  }

  // drawStream draws the blocks that changed, in place: a long conversation
  // is not rebuilt for every word that streams in.
  function drawStream() {
    const ctx = viewCtx();
    const follow = Follow.pinned() || S.jump;
    S.jump = false;
    // What every block is drawn with (whose words, which session's images,
    // which of its conversations, whether Edit is offered) changed: draw anew.
    const drawnKey = ctx.who + "|" + ctx.sessionId + "|" + Past.key() + "|" + (ctx.edit ? 1 : 0);
    const past = Past.turns(); // an earlier conversation read from disk, in place of this one
    const said = saidBlocks(past, drawnKey);
    const blocks = said.concat(liveBlock(past, said, ctx.step));
    const box = $("blocks");
    if (S.drawnFor !== drawnKey) {
      S.drawnFor = drawnKey;
      S.drawn.clear();
      box.textContent = "";
    }
    const seen = new Set();
    let at = box.firstChild;
    for (const b of blocks) {
      const key = b.kind + ":" + b.id;
      seen.add(key);
      const sig = View.sig(b, ctx);
      let rec = S.drawn.get(key);
      if (!rec || rec.sig !== sig) {
        const made = View.block(b, ctx);
        if (rec) rec.el.replaceWith(made);
        if (rec && at === rec.el) at = made;
        rec = { el: made, sig };
        S.drawn.set(key, rec);
      }
      if (rec.el !== at) box.insertBefore(rec.el, at);
      at = rec.el.nextSibling;
    }
    for (const [key, rec] of S.drawn) if (!seen.has(key)) { rec.el.remove(); S.drawn.delete(key); }
    drawCards(ctx, past ? [] : S.stream.cards);
    const shownIn = S.sel.kind === "session" && !past ? S.sel.id : "";
    const sbBlocks = Sandbox.drawBlocks($("sandbox-blocks"), shownIn ? session() : null, shownIn ? S.stream.turns : [], shownIn ? roots() : []);
    const asks = KeyAsks.draw($("key-asks"), shownIn) + LoginAsks.draw($("login-asks"), shownIn) + sbBlocks;
    const picked = S.sel.kind !== "none";
    show("empty", !said.length && !S.stream.cards.length && !asks);
    $("empty").textContent = S.sel.kind === "repo" ? "" : !picked ? "Pick a repo on the left to talk to its lead, or start a thread."
      : S.sel.kind === "draft" ? "Nothing here yet. Your first message starts the session." : "No messages yet.";
    if (follow) Follow.pin();
    Older.watch(past ? null : box.querySelector(".b-more"), $("stream"));
  }

  // saidBlocks is the conversation on screen as blocks. The session's own is
  // drawn as far as it was read (the stream sends its newest turns, and
  // threadolder.js reads the ones above as the reader scrolls up); an
  // earlier one read whole from disk only its newest turns, under a "Show
  // earlier" block (threadwindow.js). The conversations its clean starts
  // left come only once it is known to be read whole.
  function saidBlocks(past, drawnKey) {
    const ws = workspace();
    const dirs = roots();
    const withDocs = (live) => (turns) => DocCards.blocks(turns, { dirs, live, open: Reader.path(), toBlocks: (round) => Work.blocks(round, dirs, ws ? Model.repoName(ws) : "") });
    const toBlocks = withDocs(false);
    if (past) {
      const placed = Win.place(S.win, drawnKey, past);
      S.win = placed.win;
      const more = Win.more(placed.at);
      return (more ? [more] : []).concat(toBlocks(placed.at ? past.slice(placed.at) : past));
    }
    const more = OlderView.more(S.stream);
    const known = S.stream.turns.length || S.stream.boot; // before its snapshot a conversation's length is not known
    const head = more ? [more] : !known ? [] : earlierBlocks(toBlocks);
    return head.concat(withDocs(!!S.stream.busy)(S.stream.turns), Pending.blocks(settlePending(), R.threadHref(S.sel)));
  }

  // showEarlier draws more of a long conversation above what is on screen:
  // of an earlier one, more of what was read; of the session's own, a read
  // of the turns above (which the line at the top starts by itself when it
  // comes into view).
  function showEarlier() {
    if (!Past.turns()) { Older.load(); return; }
    keepPlace(() => {
      S.win = Win.grow(S.win, Past.turns());
      Follow.release();
    });
  }

  // keepPlace draws what change puts above what is on screen and keeps the
  // reader where they were (hold).
  function keepPlace(change) {
    hold(() => {
      change();
      S.jump = false;
      drawStream();
    });
  }

  // hold runs change, which moves things above or beside what is on screen,
  // and puts the reader back: the first block they see stays where it was.
  // The browser's own scroll anchoring moves things too while blocks off
  // screen are still guessed at (content-visibility), so the block is
  // measured, not the conversation's height; with no block to measure, the
  // end stays as far below. A reader at the end stays at the end.
  function hold(change) {
    const box = $("stream");
    const below = box.scrollHeight - box.scrollTop;
    const mark = topBlock(box);
    const was = mark && mark.getBoundingClientRect().top;
    change();
    if (Follow.pinned()) { Follow.pin(); return; }
    if (mark && mark.isConnected) box.scrollTop += mark.getBoundingClientRect().top - was;
    else box.scrollTop = box.scrollHeight - below;
    Follow.mark();
  }

  // topBlock is the first drawn block the reader sees in box, past the
  // "Show earlier" line (which is drawn anew); null when there is no
  // layout to ask (no browser) or nothing is in view.
  function topBlock(box) {
    if (!box.getBoundingClientRect) return null;
    const top = box.getBoundingClientRect().top;
    for (const el of $("blocks").children) {
      if (!el.classList.contains("b-more") && el.getBoundingClientRect().bottom > top) return el;
    }
    return null;
  }

  // liveBlock is the "Thinking…" or "Working…" line (or the step an
  // Antigravity session is on) at the end of a turn that runs, as a block of
  // its own; none while a card waits on the human or an earlier
  // conversation is on screen. While a run of tool calls says it itself the
  // block is an empty line of the same height: without it the end of the
  // conversation moved down and up again at every command.
  function liveBlock(past, said, step) {
    if (past || !S.stream.busy || S.stream.cards.length) return [];
    return [{ kind: "live", id: "now", text: Work.liveLine(S.stream.turns, said, step) }];
  }

  // settlePending drops the sent messages the stream now holds, and gives
  // their pictures back to the browser: the conversation draws them from
  // the daemon from here on. What is left is still on its way.
  function settlePending() {
    const { left, landed } = Pending.arrived(S.pending, S.stream.turns);
    landed.forEach((p) => p.urls.forEach((u) => URL.revokeObjectURL(u)));
    S.pending = left;
    return left;
  }

  // drawCards rebuilds the cards only when the set of them changed, so a
  // half-typed answer is not wiped by a word streaming in above it.
  function drawCards(ctx, cards) {
    const sig = cards.map((c) => c.id).join(",");
    if (sig === S.cardsSig) return;
    S.cardsSig = sig;
    const box = $("cards");
    box.textContent = "";
    for (const c of cards) box.appendChild(View.card(c, ctx));
  }

  // answerCardOf answers a card of session id. It resolves to "" or to why
  // the answer was not taken.
  function answerCardOf(id) {
    return (card, body) => call("POST", `/v1/sessions/${encodeURIComponent(id)}/cards/${encodeURIComponent(card.id)}`, body)
      .then(() => "", (e) => e.message);
  }

  function drawDetail() {
    const sess = session();
    const team = Team.teamId(sess, S.threads);
    Commits.draw($("tab-commits"), sess ? sess.id : "", S.stream.busy);
    View.helpersTab($("tab-team"), Team.helperRows(sess, S.sessions, S.workspaces, S.threads), {
      isPicked: (r) => !!sess && r.id === sess.id,
      pick: (r) => select({ kind: "session", id: r.id }),
      side: isSideTeam(team) || Team.leadsSide(sess),
      canStandDown: !!team && !!sess && (sess.role === "lead" || !sess.threadId),
      standDown: (r) => threadAct("stand-down", { repo: r.name }, standDownAsk(r.name, team)),
    });
    View.stepsTab($("tab-steps"), S.stream.todos, S.stream.result);
  }

  // isSideTeam says team (a thread id) is a main session's side thread.
  function isSideTeam(team) {
    return (S.threads || []).some((t) => t.id === team && t.kind === "side");
  }

  // standDownAsk is the question before a helper is stood down: a main
  // session's helper works in a scratch copy, which is deleted with it; a
  // thread's helper keeps what it has not committed.
  function standDownAsk(name, team) {
    return isSideTeam(team)
      ? `Stand the ${name} helper down? Its scratch copy is deleted; nothing in it is kept.`
      : `Stand the ${name} helper down? Work it has not committed stays in its worktree.`;
  }

  // threadAct runs one action on the thread of target, else of the picked
  // session (merge, end, stand a helper down) and shows what the daemon
  // said of it: what it did, or why it would not.
  async function threadAct(action, body, ask, target) {
    const sess = target || session();
    const team = Team.teamId(sess, S.threads);
    if (!team || (ask && !confirm(ask))) return;
    $("more").open = false;
    await act(async () => { S.said = (await call("POST", `/v1/threads/${team}/${action}`, body)).message || ""; });
    loadLists();
  }

  // --- the composer ---

  function drawComposer() {
    const sess = session();
    const usable = (sess && sess.state !== "done") || (S.sel.kind === "draft" && !!workspace());
    show("composer", usable && !Past.on()); // an earlier conversation is read only
    const lead = sess ? sess.kind === "lead" : S.sel.as === "lead";
    const whom = sess && sess.kind === "agent" ? "this agent" : lead ? "the lead" : "this thread";
    $("input").setAttribute("aria-label", `Message ${whom}`);
    drawSuggestion();
    const here = R.threadHref(S.sel);
    $("hint").textContent = S.pending.some((p) => p.where === here && p.state === "new") ? "Sending…" : sess && sess.state === "asleep" ? "Asleep. A message wakes it." : `Lands as the next turn if ${agentName(sess)} is busy`;
    const box = $("attached");
    box.textContent = "";
    S.images.forEach((img, i) => box.appendChild(attachedChip(img, i)));
    drawCommands();
  }

  // attachedChip is one picture or file waiting in the composer, with its
  // Remove button. A picture has a url to show; a file shows its name.
  function attachedChip(img, i) {
    const chip = View.el("div", img.url ? "chip" : "chip file-chip");
    if (img.url) {
      const pic = View.el("img");
      pic.src = img.url;
      pic.alt = "Image to send";
      chip.append(pic);
    } else chip.append(View.el("span", "", Attach.title(img.file.name)));
    const drop = View.el("button", "", "×");
    drop.type = "button";
    drop.title = "Remove";
    drop.onclick = () => { if (img.url) URL.revokeObjectURL(img.url); S.images.splice(i, 1); drawComposer(); };
    chip.append(drop);
    return chip;
  }

  // wireDrop takes files dragged onto the message box, as a paste or the
  // picker does. A file dropped anywhere else on the page is ignored, never
  // opened by the browser in place of the page (which would lose a draft).
  // Drags that carry no files (the sidebar's own) are left alone.
  function wireDrop() {
    const box = $("composer");
    const files = (e) => !!e.dataTransfer && [...(e.dataTransfer.types || [])].includes("Files");
    window.addEventListener("dragover", (e) => { if (files(e)) e.preventDefault(); });
    window.addEventListener("drop", (e) => { if (files(e)) e.preventDefault(); });
    box.addEventListener("dragover", (e) => { if (!files(e)) return; e.preventDefault(); e.dataTransfer.dropEffect = "copy"; box.classList.add("dropping"); });
    box.addEventListener("dragleave", (e) => { if (!box.contains(e.relatedTarget)) box.classList.remove("dropping"); });
    box.addEventListener("drop", (e) => {
      box.classList.remove("dropping");
      if (!files(e)) return;
      e.preventDefault();
      addImages(Attach.all(e.dataTransfer));
      $("input").focus();
    });
  }

  // addImages takes pictures and files alike: a picture goes to Claude as
  // a picture, any other file is stored and named in the prompt
  // (threadattach.js).
  function addImages(files) {
    for (const file of files) S.images.push({ file, url: Attach.isPicture(file) ? URL.createObjectURL(file) : "" });
    drawComposer();
  }

  // commandsFor is the session's slash commands that fit what is typed,
  // without the ones that only make sense in a terminal.
  function commandsFor(typed) {
    const info = cmdInfo();
    const hidden = new Set(info.terminalCommands || []);
    const want = typed.startsWith("/") ? typed.slice(1).toLowerCase() : "";
    const fits = (info.commands || []).filter((c) => !hidden.has(c.name) && c.name.toLowerCase().includes(want));
    const starts = (c) => (c.name.toLowerCase().startsWith(want) ? 0 : 1);
    return fits.sort((a, b) => starts(a) - starts(b)).slice(0, 200); // what was typed leads; the menu scrolls
  }

  function drawCommands() {
    const input = $("input");
    const typing = /^\/\S*$/.test(input.value);
    const box = $("commands");
    // With nothing to offer (no list yet, or nothing matches what is typed)
    // the menu stays shut: a note there would only cover the line being
    // typed, and a command not listed is still sent as typed.
    const list = S.menu || typing ? commandsFor(typing ? input.value : "") : [];
    show("commands", list.length > 0);
    if (!list.length) return;
    box.textContent = "";
    for (const c of list) {
      const row = View.el("button", "cmd");
      row.type = "button";
      row.append(View.el("span", "cmd-name", "/" + c.name + (c.hint ? " " + c.hint : "")), View.el("span", "cmd-desc", c.description));
      row.onclick = () => { input.value = "/" + c.name + " "; S.menu = false; input.focus(); drawCommands(); };
      box.appendChild(row);
    }
  }

  // makeSession makes what a draft stands for: a repo's own lead, or a
  // thread, whose lead may stand up helpers and whose work lands through
  // git. In a folder known not to be a git repo there is nothing to land,
  // so a thread there is a plain session, as it always was.
  async function makeSession(ws, lead) {
    const norm = Model.normalizeSDK(S.draftSDK || S.defaultSDK);
    const sdk = lead ? leadSDK() : (norm !== "claude" ? norm : "");
    const draftAcct = Model.supportsLLMAccount(norm) && S.draftAccount
      ? Model.accountsForSDK(norm, S.accounts).find((a) => a.name === S.draftAccount) || null
      : null;
    const advisor = norm !== "claude" || Model.isCustomAccount(draftAcct) ? "" : S.draftAdvisor;
    const extra = { ...(sdk ? { sdk } : {}), ...(Model.supportsLLMAccount(norm) && S.draftAccount ? { llmAccount: S.draftAccount } : {}) };
    const plain = { cwd: ws.repoPath, workspaceId: ws.id, ...extra, model: S.draftModel, advisor };
    if (lead) return call("POST", "/v1/sessions", { ...plain, kind: "lead" });
    if (ws.git && ws.git.isGitRepo === false) return call("POST", "/v1/sessions", plain);
    return (await call("POST", "/v1/threads", { workspaceId: ws.id, ...extra, model: S.draftModel, advisor })).session;
  }

  // ensureSession makes the lead or thread a draft stands for (a lead that
  // is there already is answered with, never made twice). Every message
  // still on its way from that draft goes to the new session, and the page
  // moves there if it still shows the draft.
  async function ensureSession(item) {
    if (item.sel.kind === "session") return item.sel.id;
    const ws = S.workspaces.find((w) => w.id === item.sel.ws);
    if (!ws) throw new Error("this repo is no longer listed");
    const sess = await makeSession(ws, item.sel.as === "lead");
    S.sessions = S.sessions.filter((s) => s.id !== sess.id).concat(sess);
    const to = { kind: "session", id: sess.id };
    const from = item.where; // rehome moves item.where to the session's address
    const shown = R.threadHref(S.sel) === from;
    Pending.rehome(S.pending, from, R.threadHref(to), to);
    if (shown) select(to);
    moveDraft(from, R.threadHref(to), shown);
    return sess.id;
  }

  // moveDraft hands what was typed for a draft while it was being made to
  // the session it became: into the box when the page moved there with it,
  // else kept for that session (pick filed it under the draft's address).
  function moveDraft(from, to, shown) {
    const kept = S.drafts.get(from);
    if (!kept) return;
    S.drafts.delete(from);
    if (!shown) { S.drafts.set(to, kept); return; }
    markDrafts();
    $("input").value = kept.text;
    S.images = kept.images;
    drawAll();
  }

  // uploadAll uploads what goes with a message: the pictures' names for
  // the prompt, and a note for each other file (threadattach.js).
  async function uploadAll(id, images) {
    const names = [], files = [];
    for (const img of images) {
      if (!img.url) {
        const out = await call("POST", `/v1/sessions/${id}/attachments?name=${encodeURIComponent(img.file.name || "")}`, img.file);
        files.push({ title: img.file.name, path: out.path });
        continue;
      }
      const blob = await Img.prepare(img.file);
      names.push((await call("POST", `/v1/sessions/${id}/images`, blob)).name);
    }
    return { names, files };
  }

  // earlierBlocks is what goes above the session's conversation: the ones
  // its clean starts left, each read once.
  function earlierBlocks(toBlocks) {
    const sess = S.sel.kind === "session" ? session() : null;
    if (!sess || !(sess.leftConversations || []).length) return [];
    Earlier.load(sess);
    return EarlierView.blocks(sess.leftConversations, Earlier.turnsFor(sess.id), toBlocks, Date.now());
  }

  // coldNow is what to ask before a message to the session on screen, when
  // its prompt cache has gone cold (threadgauge.js coldAsk); null when
  // nothing. An agent starts fresh by its own base's rule: never asked.
  function coldNow() {
    const sess = S.sel.kind === "session" ? session() : null;
    return sess && sess.kind !== "agent" ? Gauge.coldAsk(S.stream.result, Date.now(), S.stream.busy) : null;
  }

  // send sends the composer's message; on a cold cache it asks first
  // whether the message starts a clean conversation (threadclean.js), and
  // Cancel sends nothing.
  function send() {
    const input = $("input");
    if (!input.value.trim() && !S.images.length) return;
    if (shellTyped(input.value)) return;
    if (clearTyped(input.value)) { input.value = ""; clearInstead(); return; }
    const cold = coldNow();
    if (!cold) { sendNow(""); return; }
    Clean.ask(Gauge.coldText(cold)).then((pick) => {
      if (pick === null) { input.focus(); return; }
      sendNow(pick === "clean" ? "c" + Date.now().toString(36) + Math.random().toString(36).slice(2, 8) : "");
    });
  }

  // sendNow shows the message in the conversation at once, empties the
  // composer and leaves the sending to pump. clean is its clean-start key
  // ("" for none); a clean start keeps what is on screen of the
  // conversation it leaves (leaving), which stays above: as far as it was
  // read, so a long one's tail and not all of it read again.
  function sendNow(clean) {
    const input = $("input");
    const text = input.value.trim();
    if (!text && !S.images.length) return;
    const sess = session();
    const leaving = clean && sess ? { conv: sess.conversation || sess.id, turns: S.stream.turns } : null;
    const images = S.images;
    S.pending.push({ key: ++S.pendingKey, sel: S.sel, where: R.threadHref(S.sel), state: "new", id: "", error: "", text, urls: images.filter((img) => img.url).map((img) => img.url), attached: images.filter((img) => !img.url).map((img) => ({ title: Attach.title(img.file.name) })), images, clean, leaving });
    input.value = "";
    Mention.close();
    Object.assign(S, { images: [], menu: false, error: "", said: "", jump: true });
    drawAll();
    pump();
  }

  // pump sends the messages one at a time, oldest first, so they land in
  // the order sent and a draft is made into a session once. One that
  // failed holds the rest of its conversation (threadpending.js).
  async function pump() {
    if (S.pumping) return;
    S.pumping = true;
    try {
      for (let item = Pending.next(S.pending); item; item = Pending.next(S.pending)) await deliver(item);
    } finally {
      S.pumping = false;
    }
  }

  // deliver makes the session if this is its first message, uploads the
  // pictures, then queues the prompt. The prompt's id is what its turn in
  // the stream will be called, which is when the page stops drawing it
  // itself. One that fails stays where it was sent, saying why, for Retry
  // or Remove.
  async function deliver(item) {
    try {
      const id = await ensureSession(item);
      const { names, files } = await uploadAll(id, item.images);
      const out = await call("POST", `/v1/sessions/${id}/prompt`, { text: Attach.withNotes(item.text, files), sender: S.user, images: names, clean: item.clean || undefined });
      if (item.leaving) Earlier.seed(id, item.leaving.conv, item.leaving.turns);
      Object.assign(item, { state: "queued", id: out.id || "" });
    } catch (e) {
      Object.assign(item, { state: "failed", error: e.message });
    }
    schedule();
  }

  // retryPending sends a failed message again; dropPending removes it,
  // which lets the ones that waited behind it go.
  function retryPending(key) {
    const item = S.pending.find((p) => p.key === key);
    if (item) Object.assign(item, { state: "new", error: "" });
    schedule();
    pump();
  }

  function dropPending(key) {
    const item = S.pending.find((p) => p.key === key);
    if (item) item.urls.forEach((u) => URL.revokeObjectURL(u));
    S.pending = S.pending.filter((p) => p !== item);
    schedule();
    pump();
  }

  // --- the header's actions ---

  // act runs one session action and says why when it fails.
  async function act(work) {
    S.error = "";
    S.said = ""; // what the last action answered is about that action only
    try {
      await work(session());
    } catch (e) {
      S.error = e.message;
    }
    drawAll();
  }

  async function pickSDK(value) {
    const nextModel = Model.defaultModelForSDK(value, S.sdks);
    const sess = session();
    if (!sess) {
      S.draftSDKPicked = true;
      setDraftSDK(value);
      S.draftModel = nextModel;
      drawAll();
      return;
    }
    await act(async () => {
      const prevSDK = Model.normalizeSDK(sess.sdk);
      await call("POST", `/v1/sessions/${sess.id}/sdk`, { sdk: value, model: nextModel });
      sess.sdk = value;
      sess.model = nextModel;
      if (Model.normalizeSDK(value) !== prevSDK || !Model.supportsLLMAccount(value)) sess.llmAccount = "";
      const sv = Model.sdkView(sess, S.stream.info, S.sdks);
      const mv = Model.modelView(sess, S.stream.info, S.sdks);
      S.picked = sv.pending || mv.pending ? sess.id : "";
      S.later.delete(sess.id);
      S.restarted = false;
    });
  }

  async function pickAccount(value) {
    if (value && S.accountModels.get(value)?.status === "err") S.accountModels.delete(value);
    const sess = session();
    const targetSDK = Model.normalizeSDK(sess ? sess.sdk : S.draftSDK);
    const acct = Model.accountsForSDK(targetSDK, S.accounts).find((a) => a.name === value) || null;
    const nextModel = Model.accountUsesProviderModels(targetSDK, acct) ? "" : Model.defaultModelForSDK(targetSDK, S.sdks);
    if (!sess) {
      S.draftAccount = value;
      S.draftModel = nextModel;
      drawAll();
      return;
    }
    await act(async () => {
      await call("POST", `/v1/sessions/${sess.id}/account`, { account: value, model: nextModel });
      sess.llmAccount = value;
      sess.model = nextModel;
      S.picked = sess.id;
      S.later.delete(sess.id);
      S.restarted = false;
    });
  }

  async function pickModel(value) {
    if (value === MODEL_PICK_PLACEHOLDER) return;
    const sess = session();
    if (!sess) { S.draftModel = value; drawAll(); return; }
    await act(async () => {
      const out = await call("POST", `/v1/sessions/${sess.id}/model`, { model: value });
      sess.model = value;
      if (out && out.applies === "now") {
        if (isCurrent(sess) && S.stream.info && Object.keys(S.stream.info).length) S.stream.info = { ...S.stream.info, model: value };
        if (S.picked === sess.id) S.picked = "";
      } else {
        S.picked = sess.id;
        S.later.delete(sess.id);
      }
      S.restarted = false;
    });
  }

  function pickAdvisor(value) {
    if (!session()) { S.draftAdvisor = value; drawAll(); return; }
    saveAdvisor(value);
  }

  const saveAdvisor = (value) => act(async (sess) => {
    await call("POST", `/v1/sessions/${sess.id}/advisor`, { advisor: value });
    sess.advisor = value;
    S.later.delete(sess.id);
    S.restarted = false;
  });

  // restartNow restarts target, else the session on screen. Only the one on
  // screen waits for its new runner; another one's row is read again.
  const restartNow = (target) => act(async () => {
    const sess = target || session();
    await call("POST", `/v1/sessions/${sess.id}/restart`);
    S.later.delete(sess.id);
    if (!isCurrent(sess)) { loadLists(); return; }
    S.awaitBoot = S.stream.boot;
    S.picked = "";
  });

  // restartFromMenu is More > Restart, or Restart on a row's menu: a
  // restart that cuts a running turn asks first.
  function restartFromMenu(target) {
    const sess = target || session();
    if (!sess) return;
    $("more").open = false;
    const busy = isCurrent(sess) ? S.stream.busy : sess.keyAsk || sess.loginAsk || Model.stateOf(sess) === "running"; // a command that waits for a key or a login is mid-turn
    if (busy && !confirm(`${agentName(sess)} is still answering. Restarting cuts that answer off. Restart anyway?`)) return;
    restartNow(sess);
  }

  // startOver gives the session on screen a new conversation (POST
  // .../start-over): the one it leaves stays above a divider, and a main
  // session's helpers are stood down. The daemon keeps the new one across
  // restarts, which Claude Code's own /clear does not.
  // It is not a restart on the same conversation, so it says so itself
  // rather than through the restart bar ("picked up where it was").
  const startOver = (target) => act(async () => {
    const sess = target || session();
    $("more").open = false;
    await call("POST", `/v1/sessions/${sess.id}/start-over`);
    await loadLists();
    if (isCurrent(sess)) S.said = "Started a new conversation. The last one is kept above.";
  });

  // clearTyped says the composer holds /clear for a session on screen: it
  // never goes to Claude Code, whose /clear the next restart undoes. A
  // session starts over instead; an agent is told how it starts fresh. A
  // draft has no conversation yet, and sends it as typed.
  function clearTyped(text) {
    const sess = S.sel.kind === "session" ? session() : null;
    return text.trim() === "/clear" && !!sess && sess.state !== "done";
  }

  // shellTyped runs a typed "! command" in the session on screen
  // (threadshell.js) and says it did: it is never a prompt. A lone "!" does
  // nothing. A draft has no session to run it in, and sends it as typed.
  function shellTyped(text) {
    const sess = S.sel.kind === "session" ? session() : null;
    const command = Shell.commandOf(text);
    if (command === null || !sess || sess.state === "done") return false;
    if (!command) return true;
    $("input").value = "";
    Object.assign(S, { error: "", jump: true });
    shellCue();
    // One that did not run goes back in the box, unless something else was typed meanwhile.
    Shell.run(sess.id, command).then((ran) => {
      if (ran || $("input").value) return;
      $("input").value = text.trim();
      shellCue();
    });
    return true;
  }

  // shellCue marks the composer while what it holds is a "! command".
  function shellCue() {
    const input = $("input");
    input.classList.toggle("shell-mode", S.sel.kind === "session" && Shell.commandOf(input.value) !== null);
  }

  // clearInstead is what a typed /clear does: Start over, or for an agent
  // the word on how it starts fresh.
  function clearInstead() {
    const sess = session();
    if (sess && sess.kind === "agent") {
      S.error = "An agent starts a new conversation when it is put to sleep (unless its base says to continue). /clear was not sent: the agent's next start would bring the old conversation back.";
      drawAll();
      return;
    }
    startOver();
  }

  // setWanted puts target, else the session on screen, to sleep or ends
  // it. Ending the one on screen leaves it; ending another stays here.
  const setWanted = (wanted, target) => act(async () => {
    const sess = target || session();
    await call("POST", `/v1/sessions/${sess.id}/wanted`, { wanted });
    $("more").open = false;
    const ws = workspace();
    const here = isCurrent(sess);
    await loadLists();
    if (wanted === "done" && here) select(ws && !ws.agent ? { kind: "dash", ws: ws.id } : { kind: "none" });
  });

  function endSession(target) {
    if (confirm("End this session? Its conversation stays on disk, but it will not run again.")) setWanted("done", target);
  }

  const rename = (target) => act(async () => {
    const sess = target || session();
    $("more").open = false;
    const label = sess && sess.kind === "lead" ? "Name this main session:" : sess && sess.kind === "coworker" ? "Name this co-worker:" : "Name this session:";
    const title = prompt(label, sess.title || "");
    if (title === null) return;
    const named = (await call("POST", `/v1/sessions/${sess.id}/title`, { title })).title;
    for (const s of [sess, S.sessions.find((x) => x.id === sess.id)]) if (s) s.title = named;
  });

  function openMenu(items, ev) {
    const box = $("caps-menu");
    window.ccmuxThreadCapsView.menu(box, items, window.ccmuxThreadCapsCtl.pointOf(ev), () => box.classList.add("hidden"));
    box.classList.remove("hidden");
    window.ccmuxThreadCapsCtl.fitMenu(box);
  }

  // agentMenu is a role agent's row: its session's entries, when it has one,
  // and its schedules. What it loads is its base's (Settings, Agents).
  function agentMenu(a, ev) {
    const ws = S.workspaces.find((w) => w.id === a.id) || {};
    const own = a.session ? threadItems(a.session) : [], more = Agents.agentItems(ws.agent || a.name, a.group);
    openMenu([...own, ...(own.length && more.length ? [null] : []), ...more], ev);
  }

  // leaveRemoved takes a repo or an agent that was removed off the screen,
  // and reads the lists again. Words typed for it go with it. had are the
  // sessions it had before: the feed may have taken it from the lists by now.
  function leaveRemoved(wsId, had) {
    const on = S.sel.ws === wsId || had.some((s) => s.id === S.sel.id) || (Todo.isOpen() && Todo.repoId() === wsId);
    if (on) {
      $("input").value = "";
      S.images = [];
      select({ kind: "none" });
    }
    return loadLists();
  }

  // threadItems are a session's own entries when opened from a context menu.
  function threadItems(sess) {
    const live = !!sess && sess.state !== "done";
    const agent = !!sess && sess.kind === "agent";
    return [
      [live && !agent, "Restart", () => restartFromMenu(sess)],
      [live && !agent, "Start over", () => startOver(sess)],
      [!!sess && !agent, "Rename", () => rename(sess)],
      [live, "Put to sleep", () => setWanted("asleep", sess)],
      [live, "End this session", () => endSession(sess)],
    ].filter(([on]) => on).map(([, label, fn]) => [label, fn]);
  }

  // maybeActed tells the daemon a human has seen a finished turn: the picked
  // session's claim is retired everywhere once it has been on screen.
  function maybeActed() {
    const sess = session();
    if (!sess || document.visibilityState !== "visible" || Model.stateOf(sess) !== "done") return;
    const key = sess.id + ":" + (sess.attentionSince || 0);
    if (S.acted === key) return;
    S.acted = key;
    call("POST", `/v1/sessions/${sess.id}/acted`).catch((e) => console.warn("threads: acted not sent:", e.message));
  }

  // --- the firehose: attention for the dots, and a nudge to read the lists ---

  let reload = 0;
  const reloadSoon = () => { clearTimeout(reload); reload = setTimeout(loadLists, 250); };

  function noteAttention(e) {
    const sess = S.sessions.find((s) => s.paneId && s.paneId === e.pane);
    if (!sess) return false;
    sess.attention = e.state;
    sess.attentionReason = e.reason || "";
    Board.touched(sess.id);
    sess.attentionSince = e.since || 0;
    return true;
  }

  const feedHandlers = new Map([
    ["hello", (m) => { Tasks.refresh(); Todo.refresh(); KeyAsks.load(); LoginAsks.load(); Shares.load(); return (m.attention || []).map(noteAttention).some(Boolean); }], // and the queue and to-do changes missed while away
    ["tasks-changed", () => { Tasks.refresh(); }],
    ["todos-changed", () => { Todo.refresh(); }],
    ["key-asks-changed", () => { KeyAsks.load(); }],
    ["login-asks-changed", () => { LoginAsks.load(); }],
    ["public-shares-changed", () => { Shares.load(); }],
    ["attention", noteAttention],
    ["sessions-changed", reloadSoon], ["workspace-added", reloadSoon], ["workspace-removed", reloadSoon],
    ["workspace-status", reloadSoon], ["workspace-git", reloadSoon],
    ["workspace-scratchpad", (m) => { Notes.remote(m.workspace); Dash.remoteNotes(m.workspace); }], // someone saved a repo's notes
  ]);

  const reportPresence = () => {
    if (S.feed && S.feed.readyState === 1) S.feed.send(JSON.stringify({ t: "focus", present: document.visibilityState === "visible" }));
  };

  function connectFeed() {
    const proto = location.protocol === "https:" ? "wss" : "ws";
    const feed = new WebSocket(`${proto}://${location.host}/v1/events?user=${encodeURIComponent(S.user)}&device=web`);
    S.feed = feed;
    feed.onopen = () => { S.feedRetry.ok(); reportPresence(); };
    feed.onmessage = (ev) => {
      const m = JSON.parse(ev.data);
      const handle = feedHandlers.get(m.t);
      if (handle && handle(m) === true) { schedule(); maybeActed(); }
    };
    feed.onclose = () => { S.feed = null; setTimeout(connectFeed, S.feedRetry.next()); };
  }

  // identity is the name this page reports presence under and signs prompts
  // with: the one the daemon vouches for, else the one stored here.
  async function identity() {
    let stored = "";
    try { stored = localStorage.getItem("ccmux-user") || ""; } catch (_) { /* storage blocked: anon */ }
    try {
      const id = await call("GET", "/v1/whoami?user=" + encodeURIComponent(stored));
      if (id.vouched && id.login) return id.display || id.login;
    } catch (_) { /* an older daemon, or unreachable: the stored name stands */ }
    return stored || "anon";
  }

  // --- wiring ---

  const editable = (t) => !!t && (t.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(t.tagName));

  function onKey(e) {
    if (e.key === "Escape" && (Passkeys.escape() || Notes.escape() || Dash.escape() || Caps.escape() || NewRepo.escape() || Hosts.escape() || DevServer.escape() || RepoCtl.escape() || Agents.escape() || Sandbox.escape() || Keys.escape() || Settings.escape())) return;
    if (e.key === "Escape" && S.menu) { S.menu = false; drawCommands(); return; }
    if (e.key === "Escape") closeReader(e);
    if (Reader.covers()) return; // a digit would answer a card nobody sees
    if (e.metaKey || e.ctrlKey || e.altKey || editable(e.target)) return; // a digit typed into the composer is a digit
    if ("1234".includes(e.key) && View.pressKey($("cards"), e.key)) e.preventDefault();
  }

  // closeReader is Escape on an open document, after everything that lies
  // over the page or takes the key itself.
  function closeReader(e) {
    if (e.defaultPrevented || e.isComposing || $("clean-ask").open || Phone.sheetOpen() || (e.target && e.target.tagName === "SELECT")) return;
    const more = $("more");
    if (more.open && !Phone.inSheet()) more.open = false;
    else Reader.escape();
  }

  // offered is the next message Claude Code predicts for the session on
  // screen (threadstream.js offer), "" when there is none to show now.
  const offered = () => (S.sel.kind === "session" && !Past.on() ? Stream.offer(S.stream, $("input").value) : "");

  // drawSuggestion shows the prediction as the empty box's grey text, with
  // a button for screens that have no Tab key.
  function drawSuggestion() {
    const text = offered();
    $("input").placeholder = text;
    show("suggest", !!text);
  }

  // useSuggestion puts the prediction in the box to send or change.
  function useSuggestion() {
    const text = offered();
    if (!text) return false;
    const input = $("input");
    input.value = text;
    input.focus();
    drawSuggestion();
    return true;
  }

  function onComposerKey(e) {
    if (Mention.key(e)) return; // the open "@" list takes its keys first
    if (e.key === "Tab" && !e.shiftKey && useSuggestion()) { e.preventDefault(); return; }
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); send(); }
  }

  function wireComposer() {
    const input = $("input");
    $("composer").onsubmit = (e) => { e.preventDefault(); send(); };
    input.onkeydown = onComposerKey;
    input.oninput = () => { S.menu = false; drawCommands(); drawSuggestion(); Mention.changed(); shellCue(); };
    $("suggest").onclick = useSuggestion;
    input.onpaste = (e) => {
      const files = Attach.all(e.clipboardData);
      if (!files.length) return; // text pastes as text
      e.preventDefault();
      addImages(files);
    };
    wireDrop();
    $("attach").onclick = () => $("file").click();
    $("file").onchange = (e) => { addImages(Attach.all({ files: e.target.files })); e.target.value = ""; };
    $("slash").onclick = () => { S.menu = !S.menu; drawCommands(); };
  }

  function wireHead() {
    $("sdk").onchange = (e) => pickSDK(e.target.value);
    $("account").onchange = (e) => pickAccount(e.target.value);
    $("model").onchange = (e) => pickModel(e.target.value);
    if ($("model-filter")) $("model-filter").oninput = () => drawModel(session());
    $("advisor").onchange = (e) => pickAdvisor(e.target.value);
    $("restart-now").onclick = () => restartNow();
    $("restart-later").onclick = () => restartNow();
    $("loadout-restart").onclick = () => restartNow();
    $("sandbox-restart").onclick = () => { const ws = workspace(); if (ws) Sandbox.restartStale(ws.id); };
    $("later").onclick = () => { const sess = session(); if (sess) S.later.add(sess.id); drawAll(); };
    $("stop").onclick = () => act((sess) => call("POST", `/v1/sessions/${sess.id}/abort`));
    $("sleep").onclick = () => setWanted("asleep");
    $("end").onclick = () => endSession();
    $("rename").onclick = () => rename();
    $("start-over").onclick = () => startOver();
    $("restart").onclick = () => restartFromMenu();
    $("stop-merge").onclick = () => threadAct("stop-merge", undefined, "Stop this merge? Its checks are ended. A repo that already landed stays landed.");
    $("past").onclick = (e) => Past.open(e);
    $("notes").onclick = () => Notes.open();
    $("past-back").onclick = () => Past.back();
    $("side-toggle").onclick = Phone.back;
    $("add-repo").onclick = () => { // in the group of the repo on screen, if any
      const ws = workspace(), win = ws ? window.ccmuxThreadGroups.windowOf(S.windows, ws.id) : null;
      NewRepo.open(win ? win.name : "");
    };
    for (const tab of document.querySelectorAll(".tab")) {
      tab.onclick = () => {
        for (const t of document.querySelectorAll(".tab")) t.classList.toggle("on", t === tab);
        for (const name of ["commits", "team", "steps"]) show("tab-" + name, tab.dataset.tab === name);
        if (tab.dataset.tab === "commits") Commits.shown();
      };
    }
  }

  let accountsSeq = 0;

  async function loadAccounts() {
    const seq = ++accountsSeq;
    let r;
    try {
      r = await call("GET", "/v1/settings");
    } catch (e) {
      console.error("LLM accounts load failed", e);
      return;
    }
    if (seq !== accountsSeq) return;
    if (r && Array.isArray(r.llmAccounts)) S.accounts = Model.claudeAccounts(r.llmAccounts);
    if (r && typeof r.defaultSessionSdk === "string") {
      S.defaultSDK = r.defaultSessionSdk;
      if (!S.draftSDKPicked && S.defaultSDK) setDraftSDK(S.defaultSDK);
    }
    drawAll();
  }

  function onDefaultSDKChanged(ev) {
    const sdk = ev && ev.detail && typeof ev.detail.sdk === "string" ? ev.detail.sdk : "";
    if (!sdk) return;
    S.defaultSDK = sdk;
    if (!S.draftSDKPicked) setDraftSDK(sdk);
    drawAll();
  }

  function onAccountsChanged(ev) {
    accountsSeq++;
    S.accountModels.clear();
    if (ev && ev.detail && Array.isArray(ev.detail.accounts)) {
      S.accounts = Model.claudeAccounts(ev.detail.accounts);
      drawAll();
      return;
    }
    loadAccounts();
  }

  async function boot() {
    const settingsPage = new URLSearchParams(location.search).get("settings");
    wireComposer();
    wireHead();
    Follow.wire();
    document.addEventListener("keydown", onKey);
    document.addEventListener("ccmux-accounts-changed", onAccountsChanged);
    document.addEventListener("ccmux-default-sdk-changed", onDefaultSDKChanged);
    document.addEventListener("visibilitychange", () => { reportPresence(); maybeActed(); if (document.visibilityState === "hidden") Keys.hidden(); });
    window.addEventListener("popstate", () => {
      const sel = R.parseThread(location.search);
      if (!Reader.popped(history.state, R.threadHref(sel) === R.threadHref(S.sel))) select(sel, false);
      if (S.sel.kind === "repo") loadLists();
    });
    window.addEventListener("resize", Reader.resized);
    S.user = await identity();
    call("GET", "/v1/sdks").then((r) => { S.sdks = (r && r.sdks) || []; drawAll(); }).catch(() => {});
    loadAccounts();
    await Side.load(); // before the first draw, so the groups do not jump into place
    Phone.land(Side.keepAlone(R.THREADS));
    const tasks = Tasks.refresh();
    Todo.refresh();
    connectFeed();
    if (S.sel.kind === "session") openSock();
    setReady();
    if (S.sel.kind === "repo") await tasks; // a task that needs a person decides where it leads
    await loadLists();
    if (settingsPage) Settings.open(settingsPage); // a notification about a key leads to the Keys tab
    setInterval(loadLists, 20000);
    setInterval(() => drawGauge(session()), 15000);
    setInterval(drawMerge, 1000); // a running merge counts its seconds
    setInterval(Reader.tick, 15000); // "Updated 2 min ago"
    setInterval(Live.tick, 30000); // background tasks count their minutes
  }

  boot();
})();
