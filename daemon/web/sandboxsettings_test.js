// The Sandbox tab's own reading of what the daemon answers
// (settingssandbox.js): the host's lines, the form as it is sent, and the
// one line that says what happens to task and thread work.
const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");
const { hostLines, extraPaths, formSettings, verdict } = require("./settingssandbox.js");

const goodHost = { caps: true, walls: true, srt: true, bwrap: true, socat: true };
const baseSettings = { on: false, shellBox: false, memoryPercent: 60, cpuCores: 2, tasksMax: 4096, jobHours: 3, extraWrite: ["/a"] };

function deferred() {
  let resolve, reject;
  const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

function mountSandboxSettings(fetchImpl) {
  const els = {};
  const el = (id) => (els[id] ||= {
    innerHTML: "", textContent: "", value: "", checked: false, disabled: false,
    listeners: {},
    addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); },
    fire(type) {
      const fns = this.listeners[type] || [];
      return Promise.all(fns.map((fn) => fn()));
    },
  });
  let tab = null;
  const ctx = {
    $: el,
    ccmuxSettings: { addTab(def) { tab = def; } },
    fetch: (...args) => fetchImpl(...args),
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "settingssandbox.js"), "utf8"), ctx, { filename: "settingssandbox.js" });
  return { els, tab, open: () => tab.opened() };
}

test("a host that allows everything reads as five good lines", () => {
  const lines = hostLines(goodHost);
  assert.equal(lines.length, 5);
  assert.ok(lines.every((l) => l.ok));
  assert.match(lines[2].text, /srt sandbox wrapper is ready/);
});

test("what a host lacks is said with the daemon's own reason", () => {
  const lines = hostLines({ caps: true, walls: false, wallsWhy: "it runs in the daemon's own mount namespace", srt: false, srtWhy: "SandboxManager export missing", bwrap: false, bwrapWhy: "setting up uid map: Permission denied", socat: false });
  assert.deepEqual(lines.map((l) => l.ok), [true, false, false, false, false]);
  assert.match(lines[1].text, /Walls do not work here: it runs in the daemon's own mount namespace/);
  assert.match(lines[2].text, /srt sandbox wrapper is not ready: SandboxManager export missing/);
  assert.match(lines[3].text, /uid map/);
  assert.equal(lines[4].text, "socat is not installed.");
});

test("no host (a failed read) is no lines, never four guessed ones", () => {
  assert.deepEqual(hostLines(undefined), []);
  assert.deepEqual(hostLines(null), []);
});

test("the folders box is one folder per line, blanks dropped", () => {
  assert.deepEqual(extraPaths(" /home/u/.cargo \n\n/opt/cache\n"), ["/home/u/.cargo", "/opt/cache"]);
  assert.deepEqual(extraPaths(""), []);
  assert.deepEqual(extraPaths(undefined), []);
});

test("the form is sent whole, with numbers as numbers", () => {
  const got = formSettings({ on: true, shellBox: false, memoryPercent: "60", cpuCores: "2", tasksMax: "4096", jobHours: "3", extraWrite: "/a\n/b" });
  assert.deepEqual(got, { on: true, shellBox: false, memoryPercent: 60, cpuCores: 2, tasksMax: 4096, jobHours: 3, extraWrite: ["/a", "/b"] });
});

test("an empty number box is sent as 0, which the daemon refuses with its bounds", () => {
  const got = formSettings({ memoryPercent: "", cpuCores: "x", tasksMax: " ", jobHours: undefined });
  assert.deepEqual([got.memoryPercent, got.cpuCores, got.tasksMax, got.jobHours], [0, 0, 0, 0]);
  assert.equal(got.on, false);
});

test("the verdict says what happens to sessions and task builders as things stand", () => {
  assert.match(verdict({ on: false }, goodHost), /^Off:/);
  assert.match(verdict({ on: true }, goodHost), /^On: task builders and helpers run in Strict mode; repo sessions and co-workers run in Standard mode/);
  assert.match(verdict({ on: true }, { ...goodHost, walls: false }), /will not start until the host is fixed/);
  assert.match(verdict({ on: true }, { ...goodHost, srt: false }), /cannot run the srt sandbox/);
  assert.match(verdict({ on: true }, { ...goodHost, bwrap: false }), /cannot run the srt sandbox/);
  assert.match(verdict({ on: true }, { ...goodHost, socat: false }), /cannot run the srt sandbox/);
  assert.match(verdict({ on: true, shellBox: true }, { ...goodHost, socat: false }), /cannot run the srt sandbox/);
  assert.equal(verdict(undefined, goodHost), "", "nothing read, nothing claimed");
  assert.equal(verdict({ on: true }, undefined), "");
});

test("sandbox tab sticky footer keeps sandbox-state off the bordered .hint class", () => {
  const { tab } = mountSandboxSettings(async () => ({ ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) }));
  assert.match(tab.html, /class="sandbox-actions sandbox-sticky"/);
  assert.match(tab.html, /id="sandbox-state" class="sandbox-state"/);
  assert.doesNotMatch(tab.html, /id="sandbox-state"[^>]*\bhint\b/);
});

test("single-flight save serializes concurrent toggles and deduplicates blur-change plus Save click", async () => {
  const puts = [];
  const gates = [];
  const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    if (opts.method === "PUT") {
      const body = JSON.parse(opts.body);
      puts.push(body);
      const g = deferred();
      gates.push(g);
      return g.promise;
    }
    throw new Error("unexpected " + opts.method + " " + url);
  });
  await open();

  // Rapid checkbox toggle ON then OFF while first PUT is in flight: strictly serialized.
  els["sandbox-on"].checked = true;
  const firstRun = els["sandbox-on"].fire("change");
  assert.equal(puts.length, 1);
  assert.equal(puts[0].on, true);
  assert.equal(puts[0].shellBox, false);
  assert.equal(els["sandbox-state"].textContent, "Saving…");

  els["sandbox-on"].checked = false;
  await els["sandbox-on"].fire("change");
  assert.equal(puts.length, 1, "second PUT waits until first completes");

  gates[0].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, on: true }, host: goodHost }) });
  await new Promise((r) => setImmediate(r));
  assert.equal(els["sandbox-on"].checked, false, "in-flight first response does not clobber newer toggle");
  assert.equal(puts.length, 2, "queued toggle flushes as second PUT");
  assert.equal(puts[1].on, false);

  gates[1].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, on: false }, host: goodHost }) });
  await firstRun;
  assert.equal(els["sandbox-state"].textContent, "Saved.");

  // Editing mem and firing change (blur) immediately followed by Save click sends only one PUT.
  els["sandbox-mem"].value = "75";
  await els["sandbox-mem"].fire("input");
  const blurRun = els["sandbox-mem"].fire("change");
  await els["sandbox-save"].fire("click");
  assert.equal(puts.length, 3);
  gates[2].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, memoryPercent: 75 }, host: goodHost }) });
  await blurRun;
  assert.equal(puts.length, 3, "click right after blur-change does not send duplicate PUT");
  assert.equal(els["sandbox-state"].textContent, "Saved.");
});

test("in-flight auto-save does not clobber active typing in another field", async () => {
  const putGate = deferred();
  const puts = [];
  const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    if (opts.method === "PUT") {
      puts.push(JSON.parse(opts.body));
      return putGate.promise;
    }
    throw new Error("unexpected " + opts.method + " " + url);
  });
  await open();

  els["sandbox-mem"].value = "70";
  await els["sandbox-mem"].fire("input");
  const run = els["sandbox-mem"].fire("change");

  // User starts typing in CPU before PUT completes.
  els["sandbox-cpu"].value = "8";
  await els["sandbox-cpu"].fire("input");

  putGate.resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, memoryPercent: 70, cpuCores: 2 }, host: goodHost }) });
  await run;
  assert.equal(els["sandbox-cpu"].value, "8", "active typing in CPU is preserved");
  assert.notEqual(els["sandbox-state"].textContent, "Saved.", "does not falsely claim Saved while CPU edit is unsaved");
});

test("failed GET locks the form so change and Save never PUT blank settings", async () => {
  let puts = 0;
  const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: false, status: 500, json: async () => ({ error: "db locked" }) };
    if (opts.method === "PUT") { puts++; return { ok: true, status: 200, json: async () => ({}) }; }
    throw new Error("unexpected " + opts.method + " " + url);
  });
  await open();
  assert.equal(els["sandbox-save"].disabled, true);
  assert.match(els["sandbox-state"].textContent, /Couldn't read the sandbox settings: db locked/);
  await els["sandbox-on"].fire("change");
  await els["sandbox-save"].fire("click");
  assert.equal(puts, 0);
});

test("ask surfaces malformed or non-object 2xx JSON as explicit errors", async () => {
  const badReplies = [
    { ok: true, status: 200, json: async () => { throw new SyntaxError("unexpected token"); } },
    { ok: true, status: 200, json: async () => null },
  ];
  for (const reply of badReplies) {
    const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
      if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
      return reply;
    });
    await open();
    els["sandbox-hours"].value = "4";
    await els["sandbox-hours"].fire("input");
    await els["sandbox-hours"].fire("change");
    assert.match(els["sandbox-state"].textContent, /Couldn't save: (invalid JSON response|unexpected response payload)/);
  }
});

test("check does not overwrite a pending save error and reopening tab ignores stale check", async () => {
  const checkGate = deferred();
  let getCount = 0;
  const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") {
      getCount++;
      return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    }
    if (opts.method === "PUT") return { ok: false, status: 400, json: async () => ({ error: "memoryPercent out of range" }) };
    if (opts.method === "POST") return checkGate.promise;
    throw new Error("unexpected " + opts.method + " " + url);
  });
  await open();

  els["sandbox-mem"].value = "999";
  await els["sandbox-mem"].fire("input");
  await els["sandbox-mem"].fire("change");
  assert.match(els["sandbox-state"].textContent, /Couldn't save: memoryPercent out of range/);

  const checkRun = els["sandbox-check"].fire("click");
  assert.equal(els["sandbox-check"].disabled, true);
  checkGate.resolve({ ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) });
  await checkRun;
  assert.equal(els["sandbox-check"].disabled, false);
  assert.match(els["sandbox-state"].textContent, /Couldn't save: memoryPercent out of range/, "check success preserves save error");

  // Reopen tab clears error and invalidates an in-flight check.
  const checkGate2 = deferred();
  const m2 = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    if (opts.method === "POST") return checkGate2.promise;
    throw new Error("unexpected");
  });
  await m2.open();
  const staleCheck = m2.els["sandbox-check"].fire("click");
  await m2.open();
  checkGate2.resolve({ ok: true, status: 200, json: async () => ({ settings: baseSettings, host: { ...goodHost, socat: false } }) });
  await staleCheck;
  assert.equal(m2.els["sandbox-state"].textContent, "", "stale check after reload does not write Checked.");
  assert.match(m2.els["sandbox-host"].innerHTML, /socat is installed/, "stale check does not overwrite reloaded host list");
  assert.equal(getCount, 1);
});

test("all five input fields auto-save on change with shellBox false", async () => {
  const puts = [];
  const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    if (opts.method === "PUT") {
      const body = JSON.parse(opts.body);
      puts.push(body);
      return { ok: true, status: 200, json: async () => ({ settings: body, host: goodHost }) };
    }
    throw new Error("unexpected");
  });
  await open();
  for (const [id, val, key, want] of [
    ["sandbox-mem", "70", "memoryPercent", 70],
    ["sandbox-cpu", "4", "cpuCores", 4],
    ["sandbox-tasks", "2048", "tasksMax", 2048],
    ["sandbox-hours", "6", "jobHours", 6],
    ["sandbox-extra", "/a\n/opt/b", "extraWrite", ["/a", "/opt/b"]],
  ]) {
    els[id].value = val;
    await els[id].fire("input");
    await els[id].fire("change");
    const last = puts[puts.length - 1];
    assert.deepEqual(last[key], want);
    assert.equal(last.shellBox, false);
  }
  assert.equal(puts.length, 5);
});
