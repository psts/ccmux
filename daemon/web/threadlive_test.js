// node --test threadlive_test.js
const { test } = require("node:test");
const assert = require("node:assert/strict");
const L = require("./threadlive.js");

const clock = (ms) => new Date(ms).toISOString().slice(11, 16);

test("the usage warning says how close, which limit and when it resets; far from it, nothing", () => {
  assert.equal(L.limitLine(null, clock), "");
  assert.equal(L.limitLine({ status: "allowed" }, clock), "");
  assert.equal(L.limitLine({ status: "allowed_warning", type: "five_hour", utilization: 0.861, resetsAt: 1795200000 }, clock),
    "You are near your 5-hour usage limit (86% used). It resets at 18:40.");
  assert.equal(L.limitLine({ status: "rejected", type: "seven_day_opus", resetsAt: 1795200000000 }, clock),
    "You have reached your weekly Opus usage limit. It resets at 18:40.", "milliseconds read as such");
  assert.equal(L.limitLine({ status: "allowed_warning" }, clock), "You are near your usage limit.");
});

test("a background task reads as its own words, its kind and agent apart", () => {
  assert.deepEqual(L.taskParts({ id: "b1", type: "local_bash", description: "npm run dev" }), { kind: "Shell", name: "npm run dev", agent: "" });
  assert.deepEqual(L.taskParts({ id: "a1", type: "local_agent", agent: "qa:code-reviewer", description: "Code review" }), { kind: "Agent", name: "Code review", agent: "qa:code-reviewer" });
  assert.deepEqual(L.taskParts({ id: "x9", type: "something_new", description: "" }), { kind: "Task", name: "x9", agent: "" });
});

test("how long a task has run, from when the runner first saw it", () => {
  const now = 10 * 3600000;
  assert.equal(L.ranFor(undefined, now), "", "a runner from before kept no time");
  assert.equal(L.ranFor(now - 20000, now), "<1m");
  assert.equal(L.ranFor(now - 12 * 60000, now), "12m");
  assert.equal(L.ranFor(now - 65 * 60000, now), "1h 5m");
  assert.equal(L.ranFor(now - 2 * 3600000, now), "2h");
  assert.equal(L.ranFor(now + 5000, now), "<1m", "a clock a little ahead is not negative");
});

test("the folded tray names how many run and the first two, then how many more", () => {
  const t = (description) => ({ id: description, type: "local_agent", description });
  assert.equal(L.trayLine([t("Code review"), t("Silent-failure review"), t("Test coverage")]), "Code review, Silent-failure review, +1");
  assert.equal(L.trayLine([t("Code review"), t("Silent-failure review")]), "Code review, Silent-failure review");
  assert.notEqual(L.trayKey([{ ...t("Sub-agent"), stoppable: false }], false), L.trayKey([t("Sub-agent")], false), "stoppable change redraws the tray");
});

test("the modes offered are the ones the runner switches to (claudeserve/sessionself.mjs)", () => {
  const src = require("node:fs").readFileSync(require("node:path").join(__dirname, "../internal/agent/claudeserve/sessionself.mjs"), "utf8");
  const runner = JSON.parse(/export const MODES = (\[[^\]]*\]);/.exec(src)[1]);
  assert.deepEqual(L.MODES.map((m) => m.value), runner, "the two lists must not drift apart");
});

test("the efforts offered are the ones the session's model takes, the picked one always there", () => {
  const info = { model: "claude-haiku-5-5", models: [{ value: "haiku", model: "claude-haiku-5-5", efforts: ["low", "high"] }] };
  assert.deepEqual(L.effortOptions(info, "").map((e) => e.value), ["", "low", "high"]);
  assert.deepEqual(L.effortOptions(info, "max").map((e) => e.value), ["", "low", "high", "max"], "what the row names stays");
  assert.deepEqual(L.effortOptions({}, "").map((e) => e.value), L.EFFORTS.map((e) => e.value), "a runner that did not say: all");
  assert.equal(L.effortOptions({ settingsEffort: "medium" }, "")[0].label, "Default (Medium)", "Default names what the settings give");
  assert.equal(L.effortOptions({}, "")[0].label, "Default", "and says nothing it does not know");
  // OpenCode defaults to Default/Low/High/Max when the model does not advertise efforts, and uses advertised efforts when present.
  assert.deepEqual(L.effortOptions({ runtime: "opencode", model: "opencode/deepseek-v4.1-flash-free", models: [] }, "").map((e) => e.value), ["", "low", "high", "max"]);
  assert.deepEqual(L.effortOptions({ runtime: "opencode", model: "openai/gpt-5", models: [{ value: "openai/gpt-5", model: "openai/gpt-5", efforts: ["low", "medium", "high"] }] }, "").map((e) => e.value), ["", "low", "medium", "high"]);
  // Codex reads supported efforts (including ultra) from info.models.
  const codexOpts = L.effortOptions({
    runtime: "codex",
    model: "gpt-6-astra",
    models: [{ value: "gpt-6-astra", model: "gpt-6-astra", efforts: ["low", "medium", "high", "xhigh", "ultra"] }],
  }, "");
  assert.deepEqual(codexOpts.map((e) => [e.value, e.label]), [
    ["", "Default"], ["low", "Low"], ["medium", "Medium"], ["high", "High"], ["xhigh", "Extra high"], ["ultra", "Ultra"],
  ]);
});

test("the page's efforts are the runner's and the daemon's (sessionself.mjs, api/sessioneffort.go)", () => {
  const fs = require("node:fs"), path = require("node:path");
  const runner = JSON.parse(/export const EFFORTS = (\[[^\]]*\]);/.exec(fs.readFileSync(path.join(__dirname, "../internal/agent/claudeserve/sessionself.mjs"), "utf8"))[1]);
  const daemon = JSON.parse("[" + /var efforts = \[\]string\{([^}]*)\}/.exec(fs.readFileSync(path.join(__dirname, "../internal/api/sessioneffort.go"), "utf8"))[1] + "]");
  assert.deepEqual(L.EFFORTS.map((e) => e.value), runner);
  assert.deepEqual(runner, daemon, "the three lists must not drift apart");
});

test("a message queued behind a command says what it waits on and that Stop ends the turn", () => {
  assert.equal(L.queuedLine(null, clock), "");
  assert.equal(L.queuedLine({ description: "Poll the training run", since: Date.UTC(2026, 11, 8, 9, 57) }, clock),
    "Waiting for a command that started 09:57. Your message is queued and is read when it ends. Stop ends the turn and the command.");
  assert.equal(L.queuedLine({ description: "x" }, clock),
    "Waiting for a command. Your message is queued and is read when it ends. Stop ends the turn and the command.", "no time kept, none said");
  const t = [{ id: "agy-c1", type: "local_bash", description: "Poll", since: 1 }];
  assert.notEqual(L.trayKey(t, false, "queued"), L.trayKey(t, false, ""), "the notice coming or going redraws the tray");
});

test("a shell command shows in the tray once it has run a while, so a short one never opens it", () => {
  const seen = new Map();
  const sh = { id: "c1", type: "local_bash", description: "go test", since: 10000 };
  assert.deepEqual(L.settled([sh], seen, 10100, false), { tasks: [], wait: 1900 });
  assert.deepEqual(L.settled([], seen, 10400, false), { tasks: [], wait: 0 }, "over before it showed");
  assert.equal(seen.size, 0);
  L.settled([sh], seen, 10000, false);
  assert.deepEqual(L.settled([sh], seen, 12000, false).tasks, [sh]);
  assert.deepEqual(L.settled([{ ...sh, id: "c2" }], new Map(), 99000, false).tasks.length, 1, "a page just opened shows an old one at once");
  const ahead = { ...sh, since: 50000 }; // the daemon's clock is ahead of the page's
  const s2 = new Map();
  L.settled([ahead], s2, 10000, false);
  assert.equal(L.settled([ahead], s2, 12000, false).tasks.length, 1);
});

test("a sub-agent, a task with no time, and any command a message waits behind show at once", () => {
  const list = [{ id: "a", type: "local_agent", since: 10000 }, { id: "b", type: "local_bash" }];
  assert.equal(L.settled(list, new Map(), 10000, false).tasks.length, 2);
  assert.equal(L.settled([{ id: "c", type: "local_bash", since: 10000 }], new Map(), 10000, true).tasks.length, 1);
});
