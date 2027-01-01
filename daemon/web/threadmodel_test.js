// node --test threadmodel_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const m = require("./threadmodel.js");

test("where a session is, as one word", () => {
  const rows = [
    [{ state: "running", attention: "running" }, "running"],
    [{ state: "running", attention: "needs_input" }, "waiting"],
    [{ state: "running", attention: "done" }, "done"],
    [{ state: "running", attention: "idle" }, "idle"],
    [{ state: "running" }, "idle"],
    [{ state: "asleep", attention: "done" }, "asleep"],
    [{ state: "asleep", stuck: true }, "stuck"],
    [{ state: "running", stuck: true }, "idle"], // woken again: the mark is the daemon's to clear
    [{ state: "done", attention: "running" }, "ended"],
    [{ state: "unknown", attention: "needs_input" }, "unknown"],
    [null, "asleep"],
  ];
  for (const [session, want] of rows) assert.equal(m.stateOf(session), want, JSON.stringify(session));
  assert.equal(m.stateLabel("waiting"), "Needs you");
  assert.equal(m.stateLabel("merging"), "Merging");
  assert.equal(m.stateLabel("stuck"), "Could not start");
  assert.equal(m.stateLabel("something-new"), "something-new");
});

test("git state reads: branch, dirty count, origin, and the default branch when off it", () => {
  const g = m.gitView({ isGitRepo: true, branch: "dev", trackingBranch: "origin/dev", ahead: 1, behind: 0, defaultBranch: "main", aheadOfDefault: 4, modifiedFiles: [{ path: "a" }], untrackedFiles: [{ path: "b" }] });
  assert.deepEqual(g, { branch: "dev", dirty: 2, origin: "↑1", ship: 4, shipBehind: 0, shipRef: "main", vs: "vs main ↑4", track: "dev → origin/dev ↑1", clean: "2 changed files" });
  const vsOrigin = m.gitView({ isGitRepo: true, branch: "dev", trackingBranch: "origin/dev", defaultBranch: "main", defaultRef: "origin/main", aheadOfDefault: 74, behindDefault: 2 });
  assert.equal(vsOrigin.shipBehind, 2, "behind origin/main shows folded too");
  assert.deepEqual([vsOrigin.ship, vsOrigin.shipRef, vsOrigin.vs, vsOrigin.origin], [74, "origin/main", "vs origin/main ↑74 ↓2", ""], "the daemon's ref names what is counted against");
  const mainAhead = m.gitView({ isGitRepo: true, branch: "main", trackingBranch: "origin/main", ahead: 3, behind: 1, defaultBranch: "main", defaultRef: "origin/main" });
  assert.deepEqual([mainAhead.ship, mainAhead.origin, mainAhead.track], [3, "↓1", "main → origin/main ↑3 ↓1"], "on main, what is not on origin/main is the number to ship, not a second arrow");
  const mainOther = m.gitView({ isGitRepo: true, branch: "main", trackingBranch: "fork/main", ahead: 3, defaultBranch: "main", defaultRef: "origin/main" });
  assert.deepEqual([mainOther.ship, mainOther.origin], [0, "↑3"], "tracking something else is no ship");
  const onMain = m.gitView({ isGitRepo: true, branch: "main", trackingBranch: "origin/main", defaultBranch: "main" });
  assert.deepEqual([onMain.vs, onMain.origin, onMain.track, onMain.clean], ["", "", "main → origin/main up to date", "Clean"]);
  assert.equal(m.gitView({ isGitRepo: true, branch: "dev", defaultBranch: "main" }).vs, "vs main even");
  assert.equal(m.gitView({ isGitRepo: true, branch: "x" }).track, "x (no upstream)");
  assert.equal(m.gitView({ isGitRepo: false }), null);
  assert.deepEqual(m.syncOf({ isGitRepo: true, branch: "dev", trackingBranch: "origin/dev", ahead: 1, defaultBranch: "main", defaultRef: "origin/main", aheadOfDefault: 74, behindDefault: 2 }), { ahead: 74, behind: 2, ref: "origin/main" }, "off the trunk: against the trunk, not its upstream");
  assert.deepEqual(m.syncOf({ isGitRepo: true, branch: "main", trackingBranch: "origin/main", ahead: 3, behind: 1, defaultBranch: "main", defaultRef: "origin/main" }), { ahead: 3, behind: 1, ref: "origin/main" }, "on the trunk: its own ahead and behind");
  assert.deepEqual(m.syncOf({ isGitRepo: true, branch: "master", trackingBranch: "origin/master", behind: 4, defaultBranch: "master", defaultRef: "origin/master" }), { ahead: 0, behind: 4, ref: "origin/master" });
  assert.equal(m.syncOf({ isGitRepo: true, branch: "main", trackingBranch: "fork/main", ahead: 3, defaultBranch: "main", defaultRef: "origin/main" }), null, "a trunk that tracks another remote says nothing against origin/main");
  assert.equal(m.syncOf({ isGitRepo: true, branch: "main", trackingBranch: "origin/main", defaultBranch: "main", defaultRef: "origin/main" }), null, "level: nothing");
  assert.equal(m.syncOf({ isGitRepo: false }), null);
  assert.equal(m.syncOf(undefined), null);
  assert.equal(m.gitView(undefined), null);
  assert.equal(m.ab(0, 3), "↓3");
  assert.equal(m.ab(2, 1), "↑2 ↓1");
});

test("the sidebar is windows, then repos with their lead, then the threads filed under each", () => {
  const windows = [{ id: "w1", name: "ChartLabs", workspaceIds: ["x-post", "app", "radar", "api", "gone"] }, { id: "w2", name: "Empty", workspaceIds: [] }];
  const workspaces = [
    { id: "app", name: "app", repoPath: "/p/app", git: { isGitRepo: true, branch: "dev" } },
    { id: "api", name: "", repoPath: "/p/backend" },
    { id: "radar", name: "radar", agent: "radar", status: "live" },
    { id: "x-post", name: "X-post", agent: "x-post", status: "cold" },
    { id: "solo", name: "solo", repoPath: "/p/solo" },
    { id: "lone", name: "lone", agent: "lone" },
  ];
  const sessions = [
    { id: "t2", workspaceId: "app", title: "Drawings lost on exit", createdAt: 30, state: "running", attention: "running" },
    { id: "lead", workspaceId: "app", kind: "lead", createdAt: 10, state: "asleep" },
    { id: "t1", workspaceId: "app", title: "", createdAt: 20, state: "running", attention: "needs_input" },
    { id: "old", workspaceId: "app", title: "ended", createdAt: 5, state: "done" },
    { id: "elsewhere", workspaceId: "nope", createdAt: 1, state: "running" },
  ];
  const groups = m.tree(windows, workspaces, sessions);
  assert.deepEqual(groups.map((g) => g.name), ["ChartLabs", "Other"], "a window with no repo is not listed");
  const [app, api] = groups[0].repos;
  assert.equal(app.lead.id, "lead");
  assert.equal(app.leadState, "asleep");
  assert.equal(app.state, "waiting", "rolled-up state across lead and non-ended sessions prioritizes waiting");
  assert.deepEqual(app.threads.map((t) => [t.session.id, t.title, t.state]), [["t1", "New thread", "waiting"], ["t2", "Drawings lost on exit", "running"]]);
  assert.deepEqual([api.name, api.lead, api.state, api.threads.length], ["backend", null, "asleep", 0]);
  assert.deepEqual(groups[0].repos.map((r) => r.name), ["app", "backend"], "repos by name, not the window's order");
  assert.deepEqual(groups[0].agents, [{ id: "radar", name: "radar", state: "live" }, { id: "x-post", name: "X-post", state: "asleep" }], "agents apart from the repos, by name, ignoring case");
  assert.deepEqual(groups[1].repos.map((r) => r.name), ["solo"], "an agent's own workspace is not a repo");
  assert.deepEqual(groups[1].agents.map((a) => a.name), ["lone"], "an agent in no window is under Other");
  assert.deepEqual(m.tree([], [{ id: "a", name: "a", agent: "a" }], []).map((g) => [g.name, g.repos.length, g.agents.length]), [["Other", 0, 1]], "a group of agents alone is listed");
  assert.deepEqual(m.tree(undefined, undefined, undefined), []);
});

test("a lead is titled after its repo, a thread after itself", () => {
  assert.equal(m.titleOf({ kind: "lead", title: "ignored" }, { name: "app" }), "app");
  assert.equal(m.titleOf({ title: "Trade CSV export" }, { name: "app" }), "Trade CSV export");
  assert.equal(m.titleOf({}, { name: "app" }), "New thread");
});

test("a repo's planner is titled Planner, and is a session of its repo, never its lead", () => {
  assert.equal(m.titleOf({ kind: "planner", title: "Planner" }, { name: "app" }), "Planner");
  assert.equal(m.titleOf({ kind: "planner" }, { name: "app" }), "Planner", "never New thread, and never its first prompt");
  const ws = { id: "ws1", name: "app", repoPath: "/p/app" };
  const [row] = m.tree([{ id: "w1", name: "ChartLabs", workspaceIds: ["ws1"] }], [ws], [
    { id: "lead1", workspaceId: "ws1", kind: "lead", state: "running", createdAt: 1 },
    { id: "plan1", workspaceId: "ws1", kind: "planner", title: "Planner", state: "running", createdAt: 2 },
  ])[0].repos;
  assert.equal(row.lead.id, "lead1");
  assert.deepEqual(row.threads.map((t) => [t.session.id, t.title]), [["plan1", "Planner"]]);
});

const offered = [
  { value: "default", name: "Default (recommended)", model: "claude-opus-5-5" }, { value: "opus", name: "Opus 5.5", model: "claude-opus-5-5" },
  { value: "claude-fable-5-2[1m]", name: "Fable 5.2", model: "claude-fable-5-2[1m]" }, { value: "haiku", name: "Haiku 5.5", model: "claude-haiku-5-5" },
];

test("the picker offers what the session offers, and marks the default", () => {
  const v = m.modelView({ model: "" }, { models: offered, model: "claude-opus-5-5" });
  assert.deepEqual(v.options.map((o) => o.label), ["Opus 5.5 (default)", "Fable 5.2", "Haiku 5.5"]);
  assert.deepEqual([v.wanted, v.runningName, v.pending], ["opus", "Opus 5.5", false]);
});

test("Claude defaults to Opus even when Claude Code's catalog marks Sonnet as default", () => {
  const sonnetDefault = [
    { value: "default", name: "Default (recommended)", model: "claude-sonnet-5-6" },
    { value: "sonnet", name: "Sonnet", model: "claude-sonnet-5-6" },
    { value: "fable", name: "Fable", model: "claude-fable-5-2" },
    { value: "opus", name: "Opus", model: "claude-opus-5-6" },
    { value: "haiku", name: "Haiku", model: "claude-haiku-5-5" },
  ];
  const v = m.modelView({ model: "" }, { models: sonnetDefault, model: "claude-opus-5-6" });
  assert.deepEqual(v.options.map((o) => o.label), ["Opus (default)", "Fable", "Sonnet", "Haiku"]);
  assert.deepEqual([v.wanted, v.runningName, v.pending], ["opus", "Opus", false]);
});

test("of everything a login can run, the picker offers the four current models, and a session's own", () => {
  const many = [
    { value: "default", name: "Default (recommended)", model: "claude-opus-5-5" }, { value: "opus", name: "Opus 5.5", model: "claude-opus-5-5" },
    { value: "claude-fable-5-2[1m]", name: "Fable 5.2", model: "claude-fable-5-2[1m]" }, { value: "sonnet", name: "Sonnet 5.5", model: "claude-sonnet-5-5" },
    { value: "haiku", name: "Haiku 5.5", model: "claude-haiku-5-5" }, { value: "claude-opus-4-8", name: "Opus 4.8", model: "claude-opus-4-8" },
    { value: "claude-sonnet-5", name: "Sonnet 5", model: "claude-sonnet-5" },
  ];
  assert.deepEqual(m.modelView({ model: "" }, { models: many }).options.map((o) => o.label), ["Opus 5.5 (default)", "Fable 5.2", "Sonnet 5.5", "Haiku 5.5"]);
  const old = m.modelView({ model: "claude-opus-4-8" }, { models: many, model: "claude-opus-4-8" });
  assert.deepEqual(old.options.map((o) => o.label), ["Opus 5.5 (default)", "Fable 5.2", "Sonnet 5.5", "Haiku 5.5", "Opus 4.8"]);
  assert.deepEqual([old.wanted, old.runningName, old.pending], ["claude-opus-4-8", "Opus 4.8", false]);
  const unknown = [{ value: "a", name: "Model A", model: "vendor-a" }, { value: "b", name: "Model B", model: "vendor-b" }];
  assert.deepEqual(m.modelView({ model: "b" }, { models: unknown }).options.map((o) => o.value), ["a", "b"], "a login with none of them keeps its whole list");
});

test("a model picked and not yet running is pending, by name", () => {
  const v = m.modelView({ model: "haiku" }, { models: offered, model: "claude-opus-5-5" });
  assert.deepEqual([v.wanted, v.wantedName, v.runningName, v.pending], ["haiku", "Haiku 5.5", "Opus 5.5", true]);
  const same = m.modelView({ model: "claude-fable-5-2[1m]" }, { models: offered, model: "claude-fable-5-2" });
  assert.equal(same.pending, false, "one model under two spellings is not a change");
});

test("before a session's first turn nothing is known to be running, so nothing is pending", () => {
  const v = m.modelView({ model: "sonnet" }, {});
  assert.deepEqual(v.options.map((o) => o.value), ["opus", "fable", "sonnet", "haiku"]);
  assert.deepEqual([v.wanted, v.runningName, v.pending], ["sonnet", "", false]);
  assert.equal(m.modelView(null, null).wanted, "opus");
});

test("a model the list does not hold still shows what is running", () => {
  const v = m.modelView({ model: "haiku" }, { models: offered, model: "claude-mystery-9" });
  assert.deepEqual([v.runningName, v.pending], ["claude-mystery-9", true]);
});

test("how long ago, in the page's words", () => {
  const now = 10_000_000;
  assert.equal(m.ago(now - 20_000, now), "just now");
  assert.equal(m.ago(now - 125_000, now), "2 min ago");
  assert.equal(m.ago(now - 7_200_000, now), "2 h ago");
  assert.equal(m.ago(now - 3 * 86_400_000, now), "3 d ago");
  assert.equal(m.ago(0, now), "just now");
});

test("before a session says which models it offers, the picker names them without a version", () => {
  const v = m.modelView({ model: "" }, {});
  assert.deepEqual(v.options.map((o) => [o.value, o.label]), [["opus", "Opus (default)"], ["fable", "Fable"], ["sonnet", "Sonnet"], ["haiku", "Haiku"]]);
  assert.equal(m.modelView({ model: "sonnet" }, { models: [{ value: "sonnet", name: "Sonnet 6", model: "claude-sonnet-6" }] }).wantedName, "Sonnet 6", "once it says, its own names, with the version");
});

// The rule of flash.js: an agent finishes often and on its
// own, so its green lasts a minute from when it finished; a repo's lasts
// until someone looks. Orange always lasts until answered.
test("an agent's done stops pulsing a minute after it finished; a repo's and a waiting one's do not", () => {
  const home = { id: "h", name: "radar", agent: "radar", status: "cold" };
  const repo = { id: "r", name: "app", repoPath: "/p/app" };
  const now = Date.now();
  const agentAt = (since, attention = "done") => ({ id: "a1", workspaceId: "h", kind: "agent", state: "running", attention, attentionSince: since });
  const lead = { id: "l1", workspaceId: "r", kind: "lead", state: "running", attention: "done", attentionSince: now - 3600000 };
  const stateAt = (agent) => m.tree([{ id: "w", name: "W", workspaceIds: ["h", "r"] }], [home, repo], [agent, lead])[0];
  assert.equal(stateAt(agentAt(now - 30000)).agents[0].state, "done", "half a minute in: still green");
  assert.equal(stateAt(agentAt(now - 61000)).agents[0].state, "idle", "past a minute: quiet");
  assert.equal(stateAt(agentAt(now - 61000, "needs_input")).agents[0].state, "waiting", "orange lasts until answered");
  assert.equal(stateAt(agentAt(0)).agents[0].state, "done", "no time known: as before");
  assert.equal(stateAt(agentAt(now - 61000)).repos[0].state, "done", "a repo's green waits for a look, however long");
});

test("an agent that runs as a session carries it: its row is the session's state", () => {
  const home = { id: "h", name: "radar", agent: "radar", status: "cold" };
  const still = { id: "t", name: "x-post", agent: "x-post", status: "live", panes: [{ id: "p" }] };
  const sess = { id: "a1", workspaceId: "h", kind: "agent", name: "radar", state: "running", attention: "needs_input" };
  const ended = { id: "a0", workspaceId: "h", kind: "agent", state: "done" };
  const [g] = m.tree([{ id: "w", name: "W", workspaceIds: ["h", "t"] }], [home, still], [ended, sess]);
  assert.deepEqual(g.agents, [{ id: "h", name: "radar", state: "waiting", session: sess }, { id: "t", name: "x-post", state: "live" }]);
  assert.equal(g.repos.length, 0, "its session is filed under no repo");
  assert.equal(m.tree([], [home], [{ ...sess, state: "asleep" }])[0].agents[0].state, "asleep");
  assert.equal(m.tree([], [home], [ended])[0].agents[0].session, undefined, "an ended session is not its session");
  assert.equal(m.titleOf(sess, home), "radar", "its header is the agent's name");
  assert.equal(m.titleOf({ kind: "agent", name: "radar" }, null), "radar");
});

test("sdkView and modelView switch catalogs cleanly between Claude and Antigravity", () => {
  const catalog = [
    { id: "claude", name: "Claude", available: true },
    { id: "antigravity", name: "Antigravity", available: true, models: [{ value: "gemini-4-neon", name: "Gemini 4 Neon", model: "gemini-4-neon" }, { value: "gemini-4-hydrogen", name: "Gemini 4 Hydrogen", model: "gemini-4-hydrogen" }] },
  ];
  const sv = m.sdkView({ sdk: "antigravity" }, { model: "claude-opus-5-5" }, catalog);
  assert.equal(sv.wanted, "antigravity");
  assert.equal(sv.running, "claude");
  assert.equal(sv.pending, true);
  assert.equal(sv.multi, true);

  // While switching from a live Claude session to Antigravity, modelView offers Antigravity models (not Claude's info.models).
  const mv = m.modelView({ sdk: "antigravity", model: "gemini-4-neon" }, { model: "claude-opus-5-5", models: [{ value: "opus", name: "Opus", model: "claude-opus-5-5" }] }, catalog);
  assert.deepEqual(mv.options.map((o) => o.value), ["gemini-4-neon", "gemini-4-hydrogen"]);
  assert.equal(mv.wanted, "gemini-4-neon");
  assert.equal(m.defaultModelForSDK("antigravity", catalog), "gemini-4-neon");
});

test("rolled-up repo state priority: waiting > task waiting > done > running > stuck > idle > asleep", () => {
  const ws = { id: "r1", name: "ccmux", repoPath: "/p/ccmux" };
  const rowOf = (sessions) => m.tree([{ id: "w", name: "W", workspaceIds: ["r1"] }], [ws], sessions)[0].repos[0];

  const leadIdle = { id: "l", workspaceId: "r1", kind: "lead", state: "running", attention: "idle", createdAt: 1 };
  const cwRun = { id: "c1", workspaceId: "r1", kind: "coworker", title: "agy", state: "running", attention: "running", createdAt: 2 };
  const cwDone = { id: "c2", workspaceId: "r1", kind: "coworker", title: "rev", state: "running", attention: "done", attentionSince: 200, createdAt: 3 };
  const cwWaitNew = { id: "c3", workspaceId: "r1", kind: "coworker", title: "w2", state: "running", attention: "needs_input", attentionSince: 500, createdAt: 4 };
  const cwWaitOld = { id: "c4", workspaceId: "r1", kind: "coworker", title: "w1", state: "running", attention: "needs_input", attentionSince: 100, createdAt: 5 };

  assert.equal(rowOf([]).state, "asleep");
  assert.equal(rowOf([{ ...leadIdle, state: "asleep" }]).state, "asleep");
  assert.equal(rowOf([leadIdle]).state, "idle");
  assert.equal(rowOf([{ ...leadIdle, state: "asleep", stuck: true }]).state, "stuck");
  assert.equal(rowOf([leadIdle, cwRun]).state, "running");
  assert.equal(rowOf([leadIdle, cwRun, cwDone]).state, "done");
  assert.equal(rowOf([leadIdle, cwRun, cwDone, cwWaitNew, cwWaitOld]).state, "waiting");
  assert.equal(m.repoAlert(rowOf([leadIdle, cwWaitNew, cwWaitOld]), false).session.id, "c4", "oldest waiting session wins");

  // Waiting task beats done/running/idle, carries its live builder session when given, and waiting session still beats it.
  const doneRow = rowOf([leadIdle, cwDone]);
  const taskAlert = m.repoAlert(doneRow, true);
  assert.deepEqual([taskAlert.state, taskAlert.session, taskAlert.task], ["waiting", null, true]);
  const builderSess = { id: "b1", workspaceId: "r1", role: "builder", state: "running", attention: "idle", createdAt: 6 };
  const taskBuilderAlert = m.repoAlert(doneRow, true, builderSess);
  assert.deepEqual([taskBuilderAlert.state, taskBuilderAlert.session.id, taskBuilderAlert.task], ["waiting", "b1", true]);
  const waitRow = rowOf([leadIdle, cwWaitNew]);
  const sessBeatsTask = m.repoAlert(waitRow, true, builderSess);
  assert.deepEqual([sessBeatsTask.state, sessBeatsTask.session.id, sessBeatsTask.task], ["waiting", "c3", false]);
});

test("repoClickTarget jumps to flashing session or builder, active repo click opens Dashboard, quiet reopens last tab", () => {
  const ws = { id: "r1", name: "ccmux", repoPath: "/p/ccmux" };
  const lead = { id: "l", workspaceId: "r1", kind: "lead", state: "running", attention: "idle", createdAt: 1 };
  const agy = { id: "a", workspaceId: "r1", kind: "coworker", title: "agy", sdk: "antigravity", state: "running", attention: "idle", createdAt: 2 };
  const builder = { id: "b1", workspaceId: "r1", role: "builder", title: "Task #42: Fix", state: "running", attention: "idle", createdAt: 3 };
  const rowOf = (sessions) => m.tree([{ id: "w", name: "W", workspaceIds: ["r1"] }], [ws], sessions)[0].repos[0];

  // 1. Flashing orange -> flashing session; orange beats green.
  const flashing = rowOf([{ ...lead, attention: "done", attentionSince: 10 }, { ...agy, attention: "needs_input", attentionSince: 20 }]);
  assert.deepEqual(m.repoClickTarget(flashing, { sameRepo: false, lastTab: "dashboard" }), { kind: "session", id: "a" });
  // Clicking the same repo while already on that flashing session opens Dashboard.
  assert.deepEqual(m.repoClickTarget(flashing, { sameRepo: true, activeTab: "a" }), { kind: "dash", ws: "r1" });

  // 1b. Flashing green -> green session.
  const green = rowOf([{ ...lead, attention: "done", attentionSince: 10 }, agy]);
  assert.deepEqual(m.repoClickTarget(green, { sameRepo: true, activeTab: "a" }), { kind: "session", id: "l" });

  // 1c. Task needs a person -> live builder tab directly, else Dashboard.
  const quiet = rowOf([lead, agy, builder]);
  assert.deepEqual(m.repoClickTarget(quiet, { taskNeeds: true, taskSession: builder, lastTab: "a" }), { kind: "session", id: "b1" });
  assert.deepEqual(m.repoClickTarget(quiet, { taskNeeds: true, taskSession: builder, sameRepo: true, activeTab: "b1" }), { kind: "dash", ws: "r1" });
  assert.deepEqual(m.repoClickTarget(quiet, { taskNeeds: true, lastTab: "a" }), { kind: "dash", ws: "r1" });

  // 2. Quiet + clicking active repo while on session tab -> Dashboard.
  assert.deepEqual(m.repoClickTarget(quiet, { sameRepo: true, activeTab: "a", lastTab: "a" }), { kind: "dash", ws: "r1" });

  // 3. Quiet from another repo -> reopens last tab if still live, else Dashboard.
  assert.deepEqual(m.repoClickTarget(quiet, { sameRepo: false, lastTab: "a" }), { kind: "session", id: "a" });
  assert.deepEqual(m.repoClickTarget(quiet, { sameRepo: false, lastTab: "b1" }), { kind: "session", id: "b1" });
  assert.deepEqual(m.repoClickTarget(quiet, { sameRepo: false, lastTab: "ended-id" }), { kind: "dash", ws: "r1" });
  assert.deepEqual(m.repoClickTarget(quiet, { sameRepo: false, lastTab: "" }), { kind: "dash", ws: "r1" });
});

test("repoTabs orders Dashboard, lead (or Main draft), coworkers, live builders, and temporary planner tab", () => {
  const ws = { id: "r1", name: "ccmux", repoPath: "/p/ccmux" };
  const lead = { id: "l", workspaceId: "r1", kind: "lead", sdk: "claude", state: "running", attention: "idle", createdAt: 1 };
  const agy = { id: "c1", workspaceId: "r1", kind: "coworker", title: "agy", sdk: "antigravity", state: "running", attention: "running", createdAt: 2 };
  const rev = { id: "c2", workspaceId: "r1", kind: "coworker", title: "reviewer", sdk: "claude", state: "running", attention: "needs_input", createdAt: 3 };
  const planner = { id: "p1", workspaceId: "r1", kind: "planner", title: "Planner", state: "running", attention: "idle", createdAt: 4 };
  const builder = { id: "b1", workspaceId: "r1", role: "builder", title: "Task #42: Fix", state: "running", attention: "running", createdAt: 5 };
  const r = m.tree([{ id: "w", name: "W", workspaceIds: ["r1"] }], [ws], [rev, lead, agy, planner, builder])[0].repos[0];

  const tabs = m.repoTabs(r, { activeTab: "dashboard", docCount: 3, taskNeeds: false, needyBuilders: new Set(["b1"]), ws });
  assert.deepEqual(tabs.map((t) => [t.id, t.label, t.tag || "", t.state || "", t.on, !!t.temp]), [
    ["dashboard", "Dashboard", "", "", true, false],
    ["l", "Main", "claude", "idle", false, false],
    ["c1", "agy", "agy", "running", false, false],
    ["c2", "reviewer", "claude", "waiting", false, false],
    ["b1", "Task #42", "", "waiting", false, false],
  ]);
  assert.equal(tabs[0].count, 3);
  assert.equal(tabs[0].alert, "");

  assert.equal(m.tabLabel(null, ws), "Main");
  assert.equal(m.tabLabel({ kind: "lead", sdk: "antigravity" }, ws), "Main");
  assert.equal(m.tabLabel({ kind: "lead", sdk: "antigravity", title: "Architect" }, ws), "Architect");

  const withPlanner = m.repoTabs(r, { activeTab: "p1", activeSession: planner, taskNeeds: true, ws });
  assert.equal(withPlanner[0].alert, "waiting");
  assert.equal(withPlanner[withPlanner.length - 1].label, "Planner");
  assert.equal(withPlanner[withPlanner.length - 1].temp, true);

  const noLead = m.tree([{ id: "w", name: "W", workspaceIds: ["r1"] }], [ws], [])[0].repos[0];
  const draftTabs = m.repoTabs(noLead, { activeTab: "lead-draft", ws });
  assert.deepEqual(draftTabs.map((t) => [t.id, t.kind, t.label, t.tag, t.on]), [
    ["dashboard", "dash", "Dashboard", undefined, false],
    ["lead-draft", "draft", "Main", "claude", true],
  ]);
  const agyDraftTabs = m.repoTabs(noLead, { activeTab: "lead-draft", defaultSdk: "antigravity", ws });
  assert.deepEqual(agyDraftTabs.map((t) => [t.id, t.label, t.tag]), [
    ["dashboard", "Dashboard", undefined],
    ["lead-draft", "Main", "agy"],
  ]);
});

test("4-SDK support: normalizeSDK, harnessTag, tabLabel, sdkView, modelView, and defaultModelForSDK for OpenCode and Codex", () => {
  assert.deepEqual(m.SDKS.map((s) => s.value), ["claude", "antigravity", "opencode", "codex"]);
  assert.equal(m.normalizeSDK("opencode"), "opencode");
  assert.equal(m.normalizeSDK("codex"), "codex");
  assert.equal(m.normalizeSDK("antigravity"), "antigravity");
  assert.equal(m.normalizeSDK("unknown"), "claude");
  assert.equal(m.normalizeSDK(""), "claude");
  assert.equal(m.harnessTag("claude"), "claude");
  assert.equal(m.harnessTag("antigravity"), "agy");
  assert.equal(m.harnessTag("opencode"), "opencode");
  assert.equal(m.harnessTag("codex"), "codex");

  const ws = { id: "r1", name: "app" };
  assert.equal(m.tabLabel({ kind: "coworker", sdk: "opencode" }, ws), "opencode");
  assert.equal(m.tabLabel({ kind: "coworker", sdk: "codex" }, ws), "codex");
  assert.equal(m.tabLabel({ kind: "coworker", sdk: "antigravity" }, ws), "agy");
  assert.equal(m.tabLabel({ kind: "coworker", sdk: "claude" }, ws), "Claude");

  const ocModels = [
    { value: "openai/gpt-5", name: "openai/gpt-5", model: "openai/gpt-5" },
    { value: "opencode/qwen-3-free", name: "opencode/qwen-3-free", model: "opencode/qwen-3-free" },
    { value: "opencode/deepseek-v4.1-flash-free", name: "opencode/deepseek-v4.1-flash-free", model: "opencode/deepseek-v4.1-flash-free" },
  ];
  const catalog = [
    { id: "claude", name: "Claude", available: true },
    { id: "antigravity", name: "Antigravity", available: true, models: [{ value: "gemini-4-neon", name: "Gemini 4 Neon", model: "gemini-4-neon" }] },
    { id: "opencode", name: "OpenCode", available: true, models: ocModels },
  ];

  // defaultModelForSDK prefers deepseek-v4.1-flash-free, then first opencode/*, then first entry, then fallback.
  assert.equal(m.defaultModelForSDK("opencode", catalog), "opencode/deepseek-v4.1-flash-free");
  assert.equal(m.defaultModelForSDK("opencode", [{ id: "opencode", available: true, models: [ocModels[0], ocModels[1]] }]), "opencode/qwen-3-free");
  assert.equal(m.defaultModelForSDK("opencode", [{ id: "opencode", available: true, models: [ocModels[0]] }]), "openai/gpt-5");
  assert.equal(m.defaultModelForSDK("opencode", []), "opencode/deepseek-v4.1-flash-free");

  // sdkView recognizes opencode wanted and running.
  const sv = m.sdkView({ sdk: "opencode" }, { runtime: "opencode", model: "opencode/deepseek-v4.1-flash-free" }, catalog);
  assert.equal(sv.wanted, "opencode");
  assert.equal(sv.wantedName, "OpenCode");
  assert.equal(sv.running, "opencode");

  // claudeAccounts excludes codex and meridian (matching backend KindAllowed).
  const accts = m.claudeAccounts([
    { name: "max", kind: "claude" },
    { name: "or", kind: "openai", manualOnly: true },
    { name: "cx", kind: "codex" },
    { name: "mer", kind: "meridian" },
  ]);
  assert.deepEqual(accts.map((a) => a.name), ["max", "or"]);
  assert.equal(sv.runningName, "OpenCode");
  assert.equal(sv.pending, false);
  assert.equal(sv.multi, true);
  assert.deepEqual(sv.options.map((o) => o.value), ["claude", "antigravity", "opencode"]);

  // modelView keeps all offered OpenCode models (no Claude currentOnly filter) and marks default.
  const mv = m.modelView({ sdk: "opencode", model: "" }, null, catalog);
  assert.equal(mv.options.length, 3);
  assert.equal(mv.wanted, "opencode/deepseek-v4.1-flash-free");
  assert.equal(mv.options.find((o) => o.value === "opencode/deepseek-v4.1-flash-free").label, "opencode/deepseek-v4.1-flash-free (default)");

  // Vanished pinned model is preserved gracefully in options instead of crashing or silently dropping.
  const vanished = m.modelView({ sdk: "opencode", model: "openrouter/retired-model" }, { runtime: "opencode", model: "openrouter/retired-model", models: ocModels }, catalog);
  assert.equal(vanished.wanted, "openrouter/retired-model");
  assert.equal(vanished.pending, false);
  assert.ok(vanished.options.some((o) => o.value === "openrouter/retired-model"));

  // Fallback when no catalog or info is present yet.
  const fallback = m.modelView({ sdk: "opencode", model: "" }, null, []);
  assert.equal(fallback.wanted, "opencode/deepseek-v4.1-flash-free");
  assert.equal(fallback.options.length, 1);

  // Codex catalog, default selection, sdkView, modelView, and fallback.
  const codexModels = [
    { value: "gpt-6-sol", name: "gpt-6-sol", model: "gpt-6-sol", efforts: ["low", "medium", "high", "xhigh", "ultra"] },
    { value: "gpt-6-astra", name: "gpt-6-astra", model: "gpt-6-astra", efforts: ["low", "medium", "high", "xhigh", "ultra"] },
    { value: "gpt-5.5", name: "gpt-5.5", model: "gpt-5.5", efforts: ["low", "medium", "high"] },
  ];
  const fourCatalog = [
    ...catalog,
    { id: "codex", name: "Codex", available: true, models: codexModels },
  ];
  assert.equal(m.defaultModelForSDK("codex", fourCatalog), "gpt-6-astra");
  assert.equal(m.defaultModelForSDK("codex", [{ id: "codex", available: true, models: [codexModels[0], codexModels[2]] }]), "gpt-6-sol");
  assert.equal(m.defaultModelForSDK("codex", []), "gpt-6-astra");

  const cxSv = m.sdkView({ sdk: "codex" }, { runtime: "codex", model: "gpt-6-astra" }, fourCatalog);
  assert.equal(cxSv.wanted, "codex");
  assert.equal(cxSv.wantedName, "Codex");
  assert.equal(cxSv.running, "codex");
  assert.equal(cxSv.runningName, "Codex");
  assert.equal(cxSv.pending, false);
  assert.deepEqual(cxSv.options.map((o) => o.value), ["claude", "antigravity", "opencode", "codex"]);

  const cxMv = m.modelView({ sdk: "codex", model: "" }, null, fourCatalog);
  assert.equal(cxMv.wanted, "gpt-6-astra");
  assert.equal(cxMv.options.find((o) => o.value === "gpt-6-astra").label, "gpt-6-astra (default)");

  // Switching from Claude to Codex never falls back to Claude or Antigravity model lists.
  const cxSwitch = m.modelView({ sdk: "codex", model: "" }, { model: "claude-opus-5-5", models: [{ value: "opus", name: "Opus", model: "claude-opus-5-5" }] }, []);
  assert.equal(cxSwitch.wanted, "gpt-6-astra");
  assert.ok(cxSwitch.options.some((o) => o.value === "gpt-5.5"));
  assert.ok(!cxSwitch.options.some((o) => o.value === "opus" || o.value === "gemini-4-neon"));
});

test("filterModelGroups filters case-insensitively and groups by provider with opencode first", () => {
  const opts = [
    { value: "openai/gpt-5", label: "openai/gpt-5", model: "openai/gpt-5" },
    { value: "openrouter/claude-sonnet", label: "openrouter/claude-sonnet", model: "openrouter/claude-sonnet" },
    { value: "opencode/deepseek-v4.1-flash-free", label: "opencode/DeepSeek V4.1 Flash Free (default)", model: "opencode/deepseek-v4.1-flash-free" },
    { value: "opencode/qwen-3-free", label: "opencode/qwen-3-free", model: "opencode/qwen-3-free" },
    { value: "plain-model", label: "Plain Model", model: "plain-model" },
  ];

  const all = m.filterModelGroups(opts, "");
  assert.deepEqual(all.map((g) => g.provider), ["opencode", "openai", "openrouter", ""]);
  assert.deepEqual(all[0].options.map((o) => o.value), ["opencode/deepseek-v4.1-flash-free", "opencode/qwen-3-free"]);

  const free = m.filterModelGroups(opts, "FREE");
  assert.deepEqual(free.map((g) => g.provider), ["opencode"]);
  assert.equal(free[0].options.length, 2);

  const gpt = m.filterModelGroups(opts, "gpt");
  assert.deepEqual(gpt.map((g) => g.provider), ["openai"]);
  assert.deepEqual(gpt[0].options.map((o) => o.value), ["openai/gpt-5"]);

  assert.deepEqual(m.filterModelGroups(opts, "nonexistent-xyz"), []);
});

test("accountsForSDK and accountView filter keyed accounts per SDK and hide Antigravity", () => {
  const all = [
    { name: "max", kind: "claude", apiKeySet: true, manualOnly: false },
    { name: "openrouter", kind: "openai", apiKeySet: true, manualOnly: true },
    { name: "zai", kind: "anthropic", apiKeySet: true, manualOnly: true },
    { name: "ollama-keyless", kind: "openai", apiKeySet: false, manualOnly: true },
    { name: "cx", kind: "codex", apiKeySet: false, manualOnly: false },
    { name: "mer", kind: "meridian", apiKeySet: true, manualOnly: false },
  ];

  assert.equal(m.supportsLLMAccount("claude"), true);
  assert.equal(m.supportsLLMAccount("opencode"), true);
  assert.equal(m.supportsLLMAccount("codex"), true);
  assert.equal(m.supportsLLMAccount("antigravity"), false);

  assert.deepEqual(m.accountsForSDK("claude", all).map((a) => a.name), ["max", "openrouter", "zai", "ollama-keyless"]);
  assert.deepEqual(m.accountsForSDK("opencode", all).map((a) => a.name), ["max", "openrouter", "zai"]);
  assert.deepEqual(m.accountsForSDK("codex", all).map((a) => a.name), ["openrouter"]);
  assert.deepEqual(m.accountsForSDK("antigravity", all), []);

  const ocView = m.accountView({ sdk: "opencode", llmAccount: "zai" }, all);
  assert.equal(ocView.show, true);
  assert.equal(ocView.custom, true);
  assert.deepEqual(ocView.options.map((o) => o.value), ["", "max", "openrouter", "zai"]);

  const cxView = m.accountView({ sdk: "codex", llmAccount: "openrouter" }, all);
  assert.equal(cxView.show, true);
  assert.equal(cxView.custom, true);
  assert.deepEqual(cxView.options.map((o) => o.value), ["", "openrouter"]);

  const cxNoKeyed = m.accountView({ sdk: "codex", llmAccount: "" }, [{ name: "ollama-keyless", kind: "openai", apiKeySet: false }]);
  assert.equal(cxNoKeyed.show, false);

  const agyView = m.accountView({ sdk: "antigravity", llmAccount: "openrouter" }, all);
  assert.equal(agyView.show, false);
  assert.equal(agyView.custom, false);
});
