// threadmodel.js: what the thread page's sidebar and header say, worked out
// from what the daemon serves: the windows, their repos (workspaces), the
// runner sessions filed under each repo, and where each session is.
//
// A repo's own session is its lead (kind "lead"); every other session of the
// repo is a thread under it. Plain functions over plain data, so
// threadmodel_test.js runs them without a browser; threads.js owns the DOM.
(function (root) {
  "use strict";

  // Flash is the rule for how long a green lasts (flash.js).
  const Flash = typeof module !== "undefined" && module.exports ? require("./flash.js") : root.ccmuxFlash;

  // stateOf is where a session is, as one word the page colours and labels:
  // running (a turn is going), waiting (it asked something), done (a turn
  // finished and nobody has looked), idle (up, nothing to say), asleep,
  // ended, unknown (the daemon could not say; never guessed), or stuck
  // (asleep because the daemon gave up starting it: store/stuck.go; its
  // note says why, and it tries again by itself while it has work). An open
  // ask for a key (threadkeyasks.js) or card of a saved login
  // (threadloginasks.js) is waiting whatever else it does: it stands still
  // until a person answers.
  function stateOf(session) {
    if (!session) return "asleep";
    if ((session.keyAsk || session.loginAsk) && session.state !== "done") return "waiting";
    if (session.state === "asleep" && session.stuck) return "stuck";
    const where = { done: "ended", asleep: "asleep", unknown: "unknown" }[session.state];
    if (where) return where;
    return { needs_input: "waiting", running: "running", done: "done" }[session.attention] || "idle";
  }

  const labels = { running: "Running", merging: "Merging", waiting: "Needs you", done: "Done", idle: "Idle", asleep: "Asleep", ended: "Ended", unknown: "Unknown", stuck: "Could not start" };
  const stateLabel = (state) => labels[state] || state;

  // ab is "↑2 ↓1" for a branch ahead and behind, "" when it is neither.
  function ab(ahead, behind) {
    return [ahead ? "↑" + ahead : "", behind ? "↓" + behind : ""].filter(Boolean).join(" ");
  }

  // shipOf is how many commits the branch has that its trunk ref (the
  // daemon's defaultRef: origin/main, or local main with no remote) has not,
  // which is what a ship would send. On the trunk itself that is its own
  // ahead count, when it tracks that ref.
  function shipOf(git, offDefault, ref) {
    if (offDefault) return git.aheadOfDefault || 0;
    return git.trackingBranch && git.trackingBranch === ref ? git.ahead || 0 : 0;
  }

  // gitView is a folder's git state as the Git tab writes it, or null when it
  // is not known (never read, or not a git repo).
  function gitView(git) {
    if (!git || !git.isGitRepo) return null;
    const dirty = ["stagedFiles", "modifiedFiles", "deletedFiles", "untrackedFiles"].reduce((n, k) => n + (git[k] || []).length, 0);
    const offDefault = !!git.defaultBranch && git.branch !== git.defaultBranch;
    const ref = git.defaultRef || git.defaultBranch || "";
    const ship = shipOf(git, offDefault, ref);
    const vs = offDefault ? "vs " + ref + " " + (ab(git.aheadOfDefault, git.behindDefault) || "even") : "";
    return {
      branch: git.branch || "",
      dirty,
      // On the trunk the ship number is its ahead count: not shown twice.
      origin: !offDefault && ship ? ab(0, git.behind) : ab(git.ahead, git.behind),
      ship,
      shipBehind: offDefault ? git.behindDefault || 0 : 0,
      shipRef: ref,
      vs,
      track: git.trackingBranch ? `${git.branch} → ${git.trackingBranch} ${ab(git.ahead, git.behind) || "up to date"}` : `${git.branch} (no upstream)`,
      clean: dirty ? `${dirty} changed file${dirty === 1 ? "" : "s"}` : "Clean",
    };
  }

  // syncOf is how a repo stands against its trunk ref (origin/main, or
  // origin/master): ahead, the commits a ship would send; behind, what the
  // trunk has that the repo has not. null when it is level, or not known.
  // On the trunk itself that is its own ahead and behind, when it tracks
  // that ref; off it, the daemon's counts against the ref.
  function syncOf(git) {
    if (!git || !git.isGitRepo) return null;
    const ref = git.defaultRef || git.defaultBranch || "";
    const off = !!git.defaultBranch && git.branch !== git.defaultBranch;
    const tracks = !!git.trackingBranch && git.trackingBranch === ref;
    const ahead = off ? git.aheadOfDefault || 0 : tracks ? git.ahead || 0 : 0;
    const behind = off ? git.behindDefault || 0 : tracks ? git.behind || 0 : 0;
    return ahead || behind ? { ahead, behind, ref } : null;
  }

  const repoName = (ws) => ws.name || String(ws.repoPath || "").split("/").filter(Boolean).pop() || "repo";

  const shortName = (busName, repo) => {
    const b = String(busName || "");
    if (repo && b.startsWith(repo + "-")) return b.slice(repo.length + 1);
    return b;
  };

  // titleOf is what a session's header shows: a lead is its repo, a
  // co-worker its title or short name, a repo's planner (the session Make
  // task sends to-do items to) is "Planner" and never its first prompt, a
  // legacy thread its title.
  function titleOf(session, ws) {
    if (session.kind === "agent") return ws ? repoName(ws) : session.title || session.name || "agent";
    if (session.kind === "lead") return ws ? repoName(ws) : session.title || "lead";
    if (session.kind === "coworker") return session.title || shortName(session.name, ws ? repoName(ws) : "") || sdkLabel(session.sdk);
    if (session.kind === "planner") return session.title || "Planner";
    return session.title || "New thread";
  }

  const COWORKER_TAB_FALLBACK = { antigravity: "agy", opencode: "opencode", codex: "codex", claude: "Claude" };

  // tabLabel is what a session's tab in the top repo tab strip shows.
  function tabLabel(session, ws) {
    if (!session) return "Main";
    if (session.kind === "lead") return session.title || "Main";
    if (session.kind === "coworker") return session.title || shortName(session.name, ws ? repoName(ws) : "") || COWORKER_TAB_FALLBACK[normalizeSDK(session.sdk)] || "Claude";
    if (session.kind === "planner") return session.title || "Planner";
    if (session.role === "builder") {
      const m = /task\s*#(\d+)/i.exec(session.title || "") || /-task-(\d+)$/i.exec(session.name || "");
      if (m) return "Task #" + m[1];
      return session.title || "Builder";
    }
    if (session.role === "helper") return session.title || shortName(session.name, ws ? repoName(ws) : "") || "Helper";
    return session.title || "Thread";
  }

  // placeOf is a session as the sidebar and its repo's tabs call it, in two
  // parts: the repo's (or the role agent's) name, and its tab's.
  function placeOf(session, ws) {
    const repo = ws ? repoName(ws) : "";
    if (session.kind === "agent") return { repo: titleOf(session, ws), session: "Role agent" };
    return { repo: repo || titleOf(session, ws), session: tabLabel(session, ws) };
  }

  // placeName is the same in one: a repo's main session and a role agent are
  // the name on their row, any other session says its tab too.
  function placeName(session, ws) {
    const p = placeOf(session, ws);
    return session.kind === "agent" || session.kind === "lead" ? p.repo : `${p.repo} · ${p.session}`;
  }

  const HARNESS_TAGS = { claude: "claude", antigravity: "agy", opencode: "opencode", codex: "codex" };
  const harnessTag = (sdk) => HARNESS_TAGS[normalizeSDK(sdk)] || "claude";

  function repoEntries(r) {
    const entries = [];
    if (r && r.lead) entries.push({ session: r.lead, state: r.leadState !== undefined ? r.leadState : stateOf(r.lead) });
    for (const t of (r && r.threads) || []) entries.push({ session: t.session, state: t.state !== undefined ? t.state : stateOf(t.session) });
    return entries;
  }

  const oldestSession = (list) => list.slice()
    .sort((a, b) => ((a.session.attentionSince || a.session.createdAt || 0) - (b.session.attentionSince || b.session.createdAt || 0)))[0].session;

  const ALERT_RANK = [
    { state: "done", match: ["done"], pick: oldestSession },
    { state: "running", match: ["running", "merging"], pick: (l) => l[0].session },
    { state: "stuck", match: ["stuck"], pick: (l) => l[0].session },
    { state: "idle", match: ["idle"], pick: () => null },
    { state: "unknown", match: ["unknown"], pick: () => null },
  ];

  // repoAlert rolls up state across all non-ended sessions of repo r AND any
  // unfinished task for that repo needing a person:
  // waiting (orange) > done (green) > running > stuck > idle > unknown > asleep.
  // Within waiting or done, the oldest waiting/done session wins. When a
  // needing task has a live builder session in this repo (taskSession), the
  // alert carries that session so clicking the repo opens it directly.
  function repoAlert(r, taskNeeds, taskSession) {
    const entries = repoEntries(r);
    const waiting = entries.filter((e) => e.state === "waiting");
    if (waiting.length) return { state: "waiting", session: oldestSession(waiting), task: false };
    if (taskNeeds) return { state: "waiting", session: taskSession || null, task: true };
    for (const step of ALERT_RANK) {
      const hit = entries.filter((e) => step.match.includes(e.state));
      if (hit.length) return { state: step.state, session: step.pick(hit), task: false };
    }
    return { state: "asleep", session: null, task: false };
  }

  // rollupRepo updates r.alert and r.state in place after team decoration
  // and task checks have run.
  function rollupRepo(r, taskNeeds, taskSession) {
    r.alert = repoAlert(r, !!taskNeeds, taskSession || null);
    r.state = r.alert.state;
    return r;
  }

  function lastLiveTab(r, lastTab) {
    if (!lastTab || lastTab === "dashboard") return null;
    const live = [r.lead, ...((r.threads || []).map((t) => t.session))].filter(Boolean);
    return live.some((s) => s.id === lastTab && s.state !== "done") ? { kind: "session", id: lastTab } : null;
  }

  function alertTarget(alert, o, dash) {
    if (alert.state !== "waiting" && alert.state !== "done") return null;
    if (!alert.session || (o.sameRepo && o.activeTab === alert.session.id)) return dash;
    return { kind: "session", id: alert.session.id };
  }

  // repoClickTarget picks where clicking a repo row in the sidebar lands:
  // 1. Flashing (waiting or done): jump straight to the flashing session
  //    (orange beats green, oldest first; a needing task jumps to its live
  //    builder session if one exists, else Dashboard). Clicking the same repo
  //    while already on that flashing session opens Dashboard.
  // 2. Quiet + clicking the already-selected repo while on a session tab:
  //    jump to Dashboard.
  // 3. Quiet otherwise: reopen the last open tab for this repo if still live,
  //    else Dashboard.
  function repoClickTarget(r, opts) {
    const o = opts || {};
    const dash = { kind: "dash", ws: r.id };
    const hit = alertTarget(repoAlert(r, !!o.taskNeeds, o.taskSession), o, dash);
    if (hit) return hit;
    if (o.sameRepo && o.activeTab && o.activeTab !== "dashboard") return dash;
    return lastLiveTab(r, o.lastTab) || dash;
  }

  function sessionTab(session, state, tag, active, ws, temp) {
    const tab = {
      id: session.id, kind: "session", session, label: tabLabel(session, ws),
      tag, state, on: active === session.id,
    };
    if (temp) tab.temp = true;
    return tab;
  }

  function leadTab(r, active, ws, defaultSdk) {
    if (r.lead) {
      const state = r.leadState !== undefined ? r.leadState : stateOf(r.lead);
      return sessionTab(r.lead, state, harnessTag(r.lead.sdk), active, ws, false);
    }
    return {
      id: "lead-draft", kind: "draft", ws: r.id, as: "lead", label: "Main",
      tag: harnessTag(defaultSdk), state: "asleep", on: active === "lead-draft",
    };
  }

  function builderTabs(threads, active, ws, needyBuilders) {
    return threads.filter((x) => x.session.role === "builder").map((t) => {
      const st = needyBuilders && needyBuilders.has(t.session.id) ? "waiting" : t.state;
      return sessionTab(t.session, st, "", active, ws, false);
    });
  }

  // repoTabs returns the slim top tab strip items for a repo workspace:
  // Dashboard, then lead (or Main draft), then coworkers oldest first,
  // then live task builders oldest first, plus a temporary closable tab
  // when viewing a planner or legacy thread.
  function repoTabs(r, opts) {
    const o = opts || {};
    const active = o.activeTab || "dashboard";
    const threads = r.threads || [];
    const tabs = [
      { id: "dashboard", kind: "dash", ws: r.id, label: "Dashboard", count: o.docCount || 0, alert: o.taskNeeds ? "waiting" : "", on: active === "dashboard" },
      leadTab(r, active, o.ws, o.defaultSdk),
      ...threads.filter((x) => x.session.kind === "coworker").map((t) => sessionTab(t.session, t.state, harnessTag(t.session.sdk), active, o.ws, false)),
      ...builderTabs(threads, active, o.ws, o.needyBuilders),
    ];
    const cur = o.activeSession;
    if (cur && cur.workspaceId === r.id && !tabs.some((x) => x.id === cur.id)) {
      tabs.push(sessionTab(cur, stateOf(cur), "", active, o.ws, true));
    }
    return tabs;
  }

  const TAB_KEY = "ccmux-repo-tab:";
  function readLastTab(st, wsId) {
    if (!st || !wsId || typeof st.getItem !== "function") return "";
    try { return st.getItem(TAB_KEY + wsId) || ""; } catch (_) { return ""; }
  }
  function saveLastTab(st, wsId, tab) {
    if (!st || !wsId || !tab || typeof st.setItem !== "function") return;
    try { st.setItem(TAB_KEY + wsId, String(tab)); } catch (_) {}
  }

  // repoRow is one repo with its lead, coworkers, and other non-ended
  // sessions, plus its rolled-up state across all of them.
  // A thread's helper in this repo is filed under its own team, never here.
  function repoRow(ws, sessions) {
    const mine = sessions.filter((s) => s.workspaceId === ws.id && s.state !== "done" && s.role !== "helper");
    const lead = mine.find((s) => s.kind === "lead") || null;
    const threads = mine.filter((s) => s !== lead).sort((a, b) => a.createdAt - b.createdAt)
      .map((s) => ({ session: s, title: titleOf(s, ws), state: stateOf(s) }));
    const leadState = stateOf(lead);
    const alert = repoAlert({ lead, leadState, threads }, false);
    return {
      id: ws.id, name: repoName(ws), path: ws.repoPath || "", sync: syncOf(ws.git),
      lead, leadState, state: alert.state, alert, threads,
      coworkers: threads.filter((t) => t.session.kind === "coworker"),
    };
  }

  // agentRow is a role agent's own workspace, listed after its group's
  // repos. An agent that runs as a session (kind "agent") carries it: its
  // row says where that session is, and opens its conversation here. One
  // that still runs in a terminal has none, and only says whether it is up.
  function agentRow(ws, sessions) {
    const session = sessions.find((s) => s.workspaceId === ws.id && s.kind === "agent" && s.state !== "done");
    if (session) return { id: ws.id, name: repoName(ws), state: agentState(session), session };
    return { id: ws.id, name: repoName(ws), state: ws.status === "live" ? "live" : "asleep" };
  }

  // agentState is an agent session's state, with the rule for its
  // green (flash.js): an agent finishes often and on its own, so its
  // done lasts a minute from when it finished and then reads idle. Orange
  // lasts until answered, as for anything.
  function agentState(session, now = Date.now()) {
    const state = stateOf(session);
    if (state !== "done" || !Flash) return state;
    return Flash.doneShows(true, session.attentionSince || 0, now) ? state : "idle";
  }

  const byName = (a, b) => a.name.localeCompare(b.name, undefined, { sensitivity: "base" });

  // groupOf is one sidebar group: its repos, then its agents, each by name.
  function groupOf(id, name, list, sessions) {
    return {
      id, name,
      repos: list.filter((ws) => !ws.agent).map((ws) => repoRow(ws, sessions)).sort(byName),
      agents: list.filter((ws) => ws.agent).map((ws) => agentRow(ws, sessions)).sort(byName),
    };
  }

  // tree is the sidebar: each window that holds a repo or an agent, in the
  // daemon's order, then the ones in no window under "Other".
  function tree(windows, workspaces, sessions) {
    const all = workspaces || [];
    const byId = new Map(all.map((ws) => [ws.id, ws]));
    const placed = new Set();
    const groups = [];
    for (const win of windows || []) {
      const mine = (win.workspaceIds || []).map((id) => byId.get(id)).filter(Boolean);
      mine.forEach((ws) => placed.add(ws.id));
      if (mine.length) groups.push(groupOf(win.id, win.name, mine, sessions || []));
    }
    const loose = all.filter((ws) => !placed.has(ws.id));
    if (loose.length) groups.push(groupOf("", "Other", loose, sessions || []));
    return groups;
  }

  // The four models the picker offers, by Claude Code's own aliases: the
  // list a session has before it says which it offers (before its first
  // start), and the ones kept from what it does offer. A login can run a
  // dozen older models too; the picker is for choosing among the current
  // ones, and a session already on another model still shows it.
  // The names here carry no version: an alias always runs the newest model
  // of its family, so a release must not leave this list naming the old
  // one. Once a session has started, the names are its own, versions and
  // all. The ids only match these to what a session offers.
  const fallbackModels = [
    { value: "opus", name: "Opus", model: "claude-opus-5-5" }, { value: "fable", name: "Fable", model: "claude-fable-5-2" },
    { value: "sonnet", name: "Sonnet", model: "claude-sonnet-5-5" }, { value: "haiku", name: "Haiku", model: "claude-haiku-5-5" },
  ];

  // bare is a model id without the context-window tag some logins add
  // ("claude-fable-5-2[1m]"), so two spellings of one model compare equal.
  const bare = (id) => String(id || "").replace(/\[.*\]$/, "");

  const SDKS = [
    { value: "claude", label: "Claude" },
    { value: "antigravity", label: "Antigravity" },
    { value: "opencode", label: "OpenCode" },
    { value: "codex", label: "Codex" },
  ];

  const OPENCODE_DEFAULT_MODEL = "opencode/deepseek-v4.1-flash-free";
  const CODEX_DEFAULT_MODEL = "gpt-6-astra";
  const MODEL_FILTER_THRESHOLD = 12;
  const CLAUDE_ACCOUNT_KINDS = new Set(["anthropic", "openai", "claude"]);

  function supportsLLMAccount(sdk) {
    const norm = normalizeSDK(sdk);
    return norm === "claude" || norm === "opencode" || norm === "codex";
  }

  function claudeAccounts(list) {
    if (!Array.isArray(list)) return [];
    return list.filter((a) => a && a.name && CLAUDE_ACCOUNT_KINDS.has(a.kind || "anthropic"));
  }

  function accountsForSDK(sdk, list) {
    const norm = normalizeSDK(sdk);
    if (!Array.isArray(list) || !supportsLLMAccount(norm)) return [];
    if (norm === "claude") return claudeAccounts(list);
    if (norm === "opencode") {
      return list.filter((a) => a && a.name && !!a.apiKeySet && CLAUDE_ACCOUNT_KINDS.has(a.kind || "anthropic"));
    }
    return list.filter((a) => a && a.name && !!a.apiKeySet && a.kind === "openai");
  }

  const isCustomAccount = (acct) => !!acct && (acct.kind === "openai" || !!acct.manualOnly);
  const hasCustomAccounts = (list) => claudeAccounts(list).some(isCustomAccount);

  function accountUsesProviderModels(sdk, acct) {
    const norm = normalizeSDK(sdk);
    if (!acct || !supportsLLMAccount(norm)) return false;
    return norm === "claude" ? isCustomAccount(acct) : true;
  }

  function accountLabel(a) {
    const tags = [a.kind || "anthropic", a.manualOnly ? "manual" : ""].filter(Boolean).join(", ");
    return `${a.name} (${tags})`;
  }

  function accountView(session, accounts) {
    const sdk = normalizeSDK(session && session.sdk);
    const wanted = (session && session.llmAccount) || "";
    if (!supportsLLMAccount(sdk)) {
      return { options: [{ value: "", label: "Default" }], wanted: "", selected: null, custom: false, show: false };
    }
    const list = accountsForSDK(sdk, accounts);
    const options = [{ value: "", label: "Default" }, ...list.map((a) => ({ value: a.name, label: accountLabel(a) }))];
    if (wanted && !options.some((o) => o.value === wanted)) options.push({ value: wanted, label: wanted });
    const selected = list.find((a) => a.name === wanted) || null;
    const custom = sdk === "claude" ? isCustomAccount(selected) : !!wanted;
    const show = !!wanted || (sdk === "claude" ? hasCustomAccounts(list) : list.length > 0);
    return { options, wanted, selected, custom, show };
  }

  function accountModelOptions(models, currentModel) {
    const options = [{ value: "", label: "Provider default", model: "" }];
    for (const m of models || []) options.push({ value: m, label: m, model: m });
    if (currentModel && !options.some((o) => o.value === currentModel)) {
      options.push({ value: currentModel, label: currentModel, model: currentModel });
    }
    return options;
  }

  // Fallback Antigravity models before the host catalog (/v1/sdks) or live
  // runner info arrives.
  const antigravityFallbackModels = [
    { value: "gemini-4-neon", name: "Gemini 4 Neon", model: "gemini-4-neon", efforts: ["low", "medium", "high", "xhigh"] },
    { value: "gemini-4-hydrogen", name: "Gemini 4 Hydrogen", model: "gemini-4-hydrogen", efforts: ["low", "medium", "high", "xhigh"] },
    { value: "gemini-4-carbon", name: "Gemini 4 Carbon", model: "gemini-4-carbon", efforts: ["low", "medium", "high"] },
    { value: "gemini-pro-orchestrator-neon", name: "Orchestrator (Neon)", model: "gemini-pro-orchestrator-neon" },
    { value: "gemini-pro-orchestrator", name: "Orchestrator (Carbon)", model: "gemini-pro-orchestrator" },
    { value: "gemini-pro-orchestrator-argon", name: "Orchestrator (Argon)", model: "gemini-pro-orchestrator-argon" },
  ];

  // Fallback OpenCode model before /v1/sdks or live runner info arrives.
  const opencodeFallbackModels = [
    { value: OPENCODE_DEFAULT_MODEL, name: "opencode/DeepSeek V4.1 Flash Free", model: OPENCODE_DEFAULT_MODEL },
  ];

  // Fallback Codex models before /v1/sdks or live runner info arrives.
  const codexFallbackModels = [
    { value: "gpt-6-astra", name: "gpt-6-astra", model: "gpt-6-astra", efforts: ["low", "medium", "high", "xhigh", "ultra"] },
    { value: "gpt-6-sol", name: "gpt-6-sol", model: "gpt-6-sol", efforts: ["low", "medium", "high", "xhigh", "ultra"] },
    { value: "gpt-6-luna", name: "gpt-6-luna", model: "gpt-6-luna", efforts: ["low", "medium", "high", "xhigh", "ultra"] },
    { value: "gpt-5.6-sol", name: "gpt-5.6-sol", model: "gpt-5.6-sol", efforts: ["low", "medium", "high", "xhigh"] },
    { value: "gpt-5.6-terra", name: "gpt-5.6-terra", model: "gpt-5.6-terra", efforts: ["low", "medium", "high", "xhigh"] },
    { value: "gpt-5.6-luna", name: "gpt-5.6-luna", model: "gpt-5.6-luna", efforts: ["low", "medium", "high", "xhigh"] },
    { value: "gpt-5.5", name: "gpt-5.5", model: "gpt-5.5", efforts: ["low", "medium", "high"] },
  ];

  const fallbackModelsBySDK = {
    claude: fallbackModels,
    antigravity: antigravityFallbackModels,
    opencode: opencodeFallbackModels,
    codex: codexFallbackModels,
  };

  const normalizeSDK = (v) => (SDKS.some((s) => s.value === v) ? v : "claude");
  const sdkLabel = (v) => (SDKS.find((s) => s.value === normalizeSDK(v)) || SDKS[0]).label;

  function pickOpenCodeDefault(list) {
    if (!Array.isArray(list) || !list.length) return null;
    return list.find((m) => m.value === OPENCODE_DEFAULT_MODEL)
      || list.find((m) => String(m.value || "").startsWith("opencode/"))
      || list[0];
  }

  function pickCodexDefault(list) {
    if (!Array.isArray(list) || !list.length) return null;
    return list.find((m) => m.value === CODEX_DEFAULT_MODEL) || list[0];
  }

  // sdkView is the header's SDK picker: available SDK options, what the row
  // asks for (wanted), what the live runner is running on (running, null when
  // unknown), and whether a restart is needed to switch SDK.
  function sdkView(session, info, sdks) {
    const wanted = normalizeSDK(session && session.sdk);
    const available = Array.isArray(sdks) && sdks.length
      ? sdks.filter((s) => s.available || s.id === wanted).map((s) => ({ value: s.id, label: s.name || sdkLabel(s.id) }))
      : [{ value: wanted, label: sdkLabel(wanted) }];
    const options = available.length ? available : [{ value: wanted, label: sdkLabel(wanted) }];
    const spoke = !!info && !!(info.runtime || info.model || info.claudeCode);
    const running = spoke ? normalizeSDK(info.runtime) : null;
    const pending = !!running && running !== wanted;
    return {
      options,
      wanted,
      wantedName: sdkLabel(wanted),
      running: running || "",
      runningName: running ? sdkLabel(running) : "",
      pending,
      multi: options.length > 1,
    };
  }

  // defaultModelForSDK returns the default model value to pair with sdk when
  // the person switches SDK in the header picker or + Co-worker modal.
  function defaultModelForSDK(sdk, sdks) {
    const norm = normalizeSDK(sdk);
    if (norm === "claude") return fallbackModels[0].value;
    const entry = Array.isArray(sdks) ? sdks.find((s) => s.id === norm) : null;
    const fallback = fallbackModelsBySDK[norm] || antigravityFallbackModels;
    const list = entry && Array.isArray(entry.models) && entry.models.length ? entry.models : fallback;
    if (norm === "opencode") return (pickOpenCodeDefault(list) || opencodeFallbackModels[0]).value;
    if (norm === "codex") return (pickCodexDefault(list) || codexFallbackModels[0]).value;
    return list[0].value;
  }

  function offeredModelsForSDK(targetSDK, sameSDK, info, sdks) {
    const fromInfo = sameSDK && info && info.models && info.models.length ? info.models : null;
    if (targetSDK === "claude") return fromInfo || fallbackModels;
    if (fromInfo) return fromInfo;
    const cat = Array.isArray(sdks) ? sdks.find((s) => s.id === targetSDK) : null;
    if (cat && Array.isArray(cat.models) && cat.models.length) return cat.models;
    return fallbackModelsBySDK[targetSDK] || antigravityFallbackModels;
  }

  // modelView is the header's model picker: the options, the one the row
  // asks for (wanted), the one the session is running on, and whether the
  // two differ, which is when "applies on the next restart" shows. The
  // running model is what the session's last turn said, not what it was
  // launched with: unknown before a turn, and then nothing is pending.
  function modelView(session, info, sdks) {
    const targetSDK = normalizeSDK(session && session.sdk);
    const runningSDK = info && (info.runtime || info.model || info.claudeCode) ? normalizeSDK(info.runtime) : targetSDK;
    const sameSDK = targetSDK === runningSDK;
    const offered = offeredModelsForSDK(targetSDK, sameSDK, info, sdks);
    const dflt = defaultOption(targetSDK, offered);
    const option = (m) => ({ value: m.value, label: m.name + (bare(m.model) === bare(dflt.model) ? " (default)" : ""), model: m.model });
    const all = offered.filter((m) => m.value !== "default").map(option);
    const options = targetSDK === "claude" ? currentOnly(all) : all.slice();
    const within = (list, value) => list.find((o) => o.value === value) || list.find((o) => bare(o.model) === bare(value) || bare(o.value) === bare(value));
    const find = (value) => within(options, value) || within(all, value);
    let wanted;
    if (session && session.model) {
      wanted = find(session.model) || { value: session.model, label: session.model, model: session.model };
    } else {
      wanted = options.find((o) => bare(o.model) === bare(dflt.model)) || options[0];
    }
    if (wanted && !options.includes(wanted)) options.push(wanted);
    const runningId = sameSDK && info && info.model ? info.model : "";
    const running = runningId ? find(runningId) || { value: runningId, label: runningId, model: runningId } : null;
    const pending = !!running && !!wanted && bare(running.model) !== bare(wanted.model);
    const name = (o) => (o ? o.label.replace(" (default)", "") : "");
    return { options, wanted: wanted ? wanted.value : "", wantedName: name(wanted), runningName: name(running), pending };
  }

  // defaultOption is which catalog entry ccmux marks as "(default)" and uses
  // when a session row has no explicit model pin. For Claude, ccmux defaults
  // to Opus even when Claude Code's built-in "default" alias resolves to Sonnet.
  function defaultOption(targetSDK, offered) {
    if (targetSDK === "claude") {
      const opus = offered.find((m) => m.value === "opus");
      if (opus) return opus;
    }
    if (targetSDK === "opencode") return pickOpenCodeDefault(offered) || offered[0];
    if (targetSDK === "codex") return pickCodexDefault(offered) || offered[0];
    return offered.find((m) => m.value === "default") || offered[0];
  }

  // filterModelGroups filters model options by case-insensitive substring match
  // across label, value, and model, and groups them by provider prefix (text
  // before "/" in value; "" when none), placing "opencode" first when present.
  function filterModelGroups(options, query) {
    const q = String(query || "").trim().toLowerCase();
    const matched = (options || []).filter((o) => {
      if (!q) return true;
      return [o.label, o.value, o.model].some((s) => String(s || "").toLowerCase().includes(q));
    });
    const byProv = new Map();
    for (const o of matched) {
      const val = String(o.value || "");
      const slash = val.indexOf("/");
      const prov = slash > 0 ? val.slice(0, slash) : "";
      if (!byProv.has(prov)) byProv.set(prov, []);
      byProv.get(prov).push(o);
    }
    const keys = [...byProv.keys()];
    if (byProv.has("opencode")) {
      keys.splice(keys.indexOf("opencode"), 1);
      keys.unshift("opencode");
    }
    return keys.map((provider) => ({ provider, options: byProv.get(provider) }));
  }

  // currentOnly keeps one option per current model, in the picker's order;
  // every option when none of them is a current model (a login this page
  // does not know the names of).
  function currentOnly(options) {
    const kept = fallbackModels.map((cur) => options.find((o) => o.value === cur.value) || options.find((o) => bare(o.model) === cur.model)).filter(Boolean);
    return kept.length ? kept : options;
  }

  // ago is "just now", "4 min ago", "2 h ago" or "3 d ago".
  function ago(since, now) {
    const s = Math.max(0, Math.round((now - since) / 1000));
    if (!since || s < 45) return "just now";
    if (s < 3600) return Math.round(s / 60) + " min ago";
    if (s < 86400) return Math.round(s / 3600) + " h ago";
    return Math.round(s / 86400) + " d ago";
  }

  const api = {
    SDKS, MODEL_FILTER_THRESHOLD, normalizeSDK, stateOf, stateLabel, ab, gitView, syncOf, repoName, titleOf, tabLabel, placeOf, placeName, harnessTag,
    repoAlert, rollupRepo, repoClickTarget, repoTabs, readLastTab, saveLastTab, TAB_KEY,
    tree, sdkView, defaultModelForSDK, modelView, filterModelGroups, ago,
    claudeAccounts, supportsLLMAccount, accountsForSDK, accountUsesProviderModels, isCustomAccount, hasCustomAccounts, accountLabel, accountView, accountModelOptions,
  };
  if (typeof module !== "undefined" && module.exports) module.exports = api;
  else root.ccmuxThreadModel = api;
})(typeof window !== "undefined" ? window : this);
