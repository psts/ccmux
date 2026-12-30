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
  const els = {}, errors = [];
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
    console: { error: (...a) => errors.push(a.join(" ")) },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, "settingssandbox.js"), "utf8"), ctx, { filename: "settingssandbox.js" });
  return { els, tab, errors, open: () => tab.opened() };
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
  const onText = verdict({ on: true }, goodHost);
  assert.match(onText, /^On: repo sessions and co-workers run in Standard mode\. Task builders and helpers keep to their own worktree/);
  assert.match(onText, /in a Standard repo they also reach its allowed ports and hosts and each other's test servers, never chrome-pool/);
  assert.match(onText, /in a Strict repo only ccmux itself/);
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

test("failing PUT retries a queued valid edit, breaks on an identical queued save, and clears error on revert or reopen", async () => {
  const puts = [];
  const gates = [];
  const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    if (opts.method === "PUT") {
      puts.push(JSON.parse(opts.body));
      const g = deferred();
      gates.push(g);
      return g.promise;
    }
    if (opts.method === "POST") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    throw new Error("unexpected");
  });
  await open();

  // 1) Queued changed edit while PUT #1 fails -> continues and saves PUT #2, clearing lastSaveErr.
  els["sandbox-mem"].value = "999";
  await els["sandbox-mem"].fire("input");
  const run1 = els["sandbox-mem"].fire("change");
  els["sandbox-mem"].value = "55";
  await els["sandbox-mem"].fire("input");
  await els["sandbox-mem"].fire("change");
  gates[0].resolve({ ok: false, status: 400, json: async () => ({ error: "too high" }) });
  await new Promise((r) => setImmediate(r));
  assert.equal(puts.length, 2, "changed edit queues and flushes after failed PUT");
  assert.equal(puts[1].memoryPercent, 55);
  gates[1].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, memoryPercent: 55 }, host: goodHost }) });
  await run1;
  assert.equal(els["sandbox-state"].textContent, "Saved.");

  // 2) Queued identical save (blur + Save click) while PUT #3 fails -> breaks without duplicate retry.
  els["sandbox-mem"].value = "999";
  await els["sandbox-mem"].fire("input");
  const run2 = els["sandbox-mem"].fire("change");
  await els["sandbox-save"].fire("click");
  gates[2].resolve({ ok: false, status: 400, json: async () => ({ error: "still too high" }) });
  await run2;
  assert.equal(puts.length, 3, "does not auto-retry identical failing payload");
  assert.match(els["sandbox-state"].textContent, /Couldn't save: still too high/);

  // 3) Reverting back to lastSavedJson (55) while lastSaveErr is set still sends PUT and clears error.
  els["sandbox-mem"].value = "55";
  await els["sandbox-mem"].fire("input");
  const run3 = els["sandbox-mem"].fire("change");
  assert.equal(puts.length, 4, "revert after save error is not skipped by dedup");
  gates[3].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, memoryPercent: 55 }, host: goodHost }) });
  await run3;
  assert.equal(els["sandbox-state"].textContent, "Saved.");

  // 4) Reopening the same tab instance clears lastSaveErr so Check resumes showing Checked.
  els["sandbox-mem"].value = "999";
  await els["sandbox-mem"].fire("input");
  const run4 = els["sandbox-mem"].fire("change");
  gates[4].resolve({ ok: false, status: 400, json: async () => ({ error: "bad" }) });
  await run4;
  await open();
  await els["sandbox-check"].fire("click");
  assert.equal(els["sandbox-state"].textContent, "Checked.");
});

test("200 PUT missing settings reports an error without locking the form", async () => {
  const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    if (opts.method === "PUT") return { ok: true, status: 200, json: async () => ({}) };
    throw new Error("unexpected");
  });
  await open();
  els["sandbox-hours"].value = "5";
  await els["sandbox-hours"].fire("input");
  await els["sandbox-hours"].fire("change");
  assert.equal(els["sandbox-save"].disabled, false, "form stays unlocked on incomplete PUT response");
  assert.match(els["sandbox-state"].textContent, /Couldn't save: unexpected response payload/);
});

test("stale in-flight PUT settling after tab reopen is ignored and flushes post-reopen edits", async () => {
  const puts = [];
  const gates = [];
  let getSettings = { ...baseSettings, memoryPercent: 60 };
  const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: getSettings, host: goodHost }) };
    if (opts.method === "PUT") {
      puts.push(JSON.parse(opts.body));
      const g = deferred();
      gates.push(g);
      return g.promise;
    }
    throw new Error("unexpected");
  });
  await open();

  // Stale PUT resolves after reopen with no new edit -> ignored.
  els["sandbox-mem"].value = "70";
  await els["sandbox-mem"].fire("input");
  const staleRun1 = els["sandbox-mem"].fire("change");
  getSettings = { ...baseSettings, memoryPercent: 40 };
  await open();
  gates[0].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, memoryPercent: 70 }, host: goodHost }) });
  await staleRun1;
  assert.equal(els["sandbox-mem"].value, 40, "stale PUT resolve does not overwrite reloaded form");
  assert.equal(els["sandbox-state"].textContent, "");

  // Stale PUT rejects after reopen while a post-reopen edit is queued -> error ignored, new edit flushed.
  els["sandbox-mem"].value = "80";
  await els["sandbox-mem"].fire("input");
  const staleRun2 = els["sandbox-mem"].fire("change");
  getSettings = { ...baseSettings, memoryPercent: 45 };
  await open();
  els["sandbox-mem"].value = "50";
  await els["sandbox-mem"].fire("input");
  await els["sandbox-mem"].fire("change");
  gates[1].resolve({ ok: false, status: 500, json: async () => ({ error: "stale boom" }) });
  await new Promise((r) => setImmediate(r));
  assert.equal(puts.length, 3, "post-reopen edit flushes after stale PUT settles");
  assert.equal(puts[2].memoryPercent, 50);
  gates[2].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, memoryPercent: 50 }, host: goodHost }) });
  await staleRun2;
  assert.equal(els["sandbox-mem"].value, 50);
  assert.equal(els["sandbox-state"].textContent, "Saved.");
});

test("overlapping load calls ignore stale GET and 200 GET without settings locks the form", async () => {
  const getGates = [];
  const { els, open } = mountSandboxSettings(async () => {
    const g = deferred();
    getGates.push(g);
    return g.promise;
  });
  const first = open();
  const second = open();
  getGates[1].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, memoryPercent: 42 }, host: goodHost }) });
  await second;
  assert.equal(els["sandbox-mem"].value, 42);
  getGates[0].resolve({ ok: false, status: 500, json: async () => ({ error: "stale fail" }) });
  await first;
  assert.equal(els["sandbox-save"].disabled, false, "stale failing GET does not lock reloaded form");
  assert.equal(els["sandbox-mem"].value, 42);

  // 200 GET missing settings locks form with explicit error message.
  const third = open();
  getGates[2].resolve({ ok: true, status: 200, json: async () => ({}) });
  await third;
  assert.equal(els["sandbox-save"].disabled, true);
  assert.equal(els["sandbox-state"].textContent, "Couldn't read the sandbox settings.");
});

test("check handles errors, in-flight save concurrency, double-click guard, and unsaved verdict", async () => {
  const putGate = deferred();
  const checkGates = [];
  let posts = 0;
  let getOk = true;
  const { els, errors, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") {
      if (!getOk) return { ok: false, status: 500, json: async () => ({ error: "offline" }) };
      return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    }
    if (opts.method === "PUT") return putGate.promise;
    if (opts.method === "POST") {
      posts++;
      const g = deferred();
      checkGates.push(g);
      return g.promise;
    }
    throw new Error("unexpected");
  });
  await open();

  // 1) Check failure while idle shows error, logs to console.error, and re-enables button.
  const c1 = els["sandbox-check"].fire("click");
  await els["sandbox-check"].fire("click");
  assert.equal(posts, 1, "disabled Check button blocks concurrent double-click");
  checkGates[0].resolve({ ok: false, status: 503, json: async () => ({ error: "probe down" }) });
  await c1;
  assert.equal(els["sandbox-check"].disabled, false);
  assert.equal(els["sandbox-state"].textContent, "Couldn't check: probe down");
  assert.equal(errors.length, 1);

  // 2) Check failure during an in-flight PUT does not clobber Saving… and surfaces after PUT succeeds.
  els["sandbox-on"].checked = true;
  const saveRun = els["sandbox-on"].fire("change");
  assert.equal(els["sandbox-state"].textContent, "Saving…");
  const c2 = els["sandbox-check"].fire("click");
  assert.equal(els["sandbox-state"].textContent, "Saving…", "Check does not overwrite Saving…");
  checkGates[1].resolve({ ok: false, status: 502, json: async () => ({ error: "systemd busy" }) });
  await c2;
  assert.equal(els["sandbox-state"].textContent, "Saving…");
  putGate.resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, on: true }, host: goodHost }) });
  await saveRun;
  assert.equal(els["sandbox-state"].textContent, "Saved. Couldn't check: systemd busy");

  // 3) Check reflects unsaved checkbox state in verdict and clears lastCheckErr on success.
  els["sandbox-on"].checked = false;
  const c3 = els["sandbox-check"].fire("click");
  checkGates[2].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, on: true }, host: goodHost }) });
  await c3;
  assert.match(els["sandbox-verdict"].textContent, /^Off:/, "verdict uses current form state");
  assert.equal(els["sandbox-state"].textContent, "Checked.");

  // 4) Locked form after failed GET keeps verdict empty while still updating host list on Check.
  getOk = false;
  await open();
  assert.equal(els["sandbox-save"].disabled, true);
  const c4 = els["sandbox-check"].fire("click");
  checkGates[3].resolve({ ok: true, status: 200, json: async () => ({ settings: baseSettings, host: { ...goodHost, socat: false } }) });
  await c4;
  assert.equal(els["sandbox-verdict"].textContent, "");
  assert.match(els["sandbox-host"].innerHTML, /socat is not installed/);
});

function mountGatedSandboxSettings({ putShouldFail = false } = {}) {
  const putGates = [];
  const checkGates = [];
  const mounted = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    if (opts.method === "PUT") {
      if (putShouldFail) return { ok: false, status: 400, json: async () => ({ error: "bad cap" }) };
      const g = deferred();
      putGates.push(g);
      return g.promise;
    }
    if (opts.method === "POST") {
      const g = deferred();
      checkGates.push(g);
      return g.promise;
    }
    throw new Error("unexpected");
  });
  return { ...mounted, putGates, checkGates };
}

test("check error after failed save keeps save error and clears on check retry", async () => {
  const { els, open, checkGates } = mountGatedSandboxSettings({ putShouldFail: true });
  await open();

  els["sandbox-mem"].value = "999";
  await els["sandbox-mem"].fire("input");
  await els["sandbox-mem"].fire("change");
  assert.equal(els["sandbox-state"].textContent, "Couldn't save: bad cap");

  const cf1 = els["sandbox-check"].fire("click");
  checkGates[0].resolve({ ok: false, status: 503, json: async () => ({ error: "probe down" }) });
  await cf1;
  assert.equal(els["sandbox-state"].textContent, "Couldn't save: bad cap Couldn't check: probe down");

  const cs1 = els["sandbox-check"].fire("click");
  checkGates[1].resolve({ ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) });
  await cs1;
  assert.equal(els["sandbox-state"].textContent, "Couldn't save: bad cap");
});

test("stale PUT in flight from prior tab open does not suppress check error on reopened tab", async () => {
  const { els, open, putGates, checkGates } = mountGatedSandboxSettings();
  await open();
  els["sandbox-mem"].value = "70";
  await els["sandbox-mem"].fire("input");
  const stalePut = els["sandbox-mem"].fire("change");
  await open();
  const cf = els["sandbox-check"].fire("click");
  assert.equal(els["sandbox-state"].textContent, "Checking…");
  checkGates[0].resolve({ ok: false, status: 503, json: async () => ({ error: "probe down" }) });
  await cf;
  assert.equal(els["sandbox-state"].textContent, "Couldn't check: probe down");
  putGates[0].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, memoryPercent: 70 }, host: goodHost }) });
  await stalePut;
  assert.equal(els["sandbox-state"].textContent, "Couldn't check: probe down");
});

test("unchanged save and active typing preserve pending check error until reopen", async () => {
  const { els, open, putGates, checkGates } = mountGatedSandboxSettings();
  await open();
  const cf = els["sandbox-check"].fire("click");
  checkGates[0].resolve({ ok: false, status: 503, json: async () => ({ error: "probe down" }) });
  await cf;

  await els["sandbox-save"].fire("click");
  assert.equal(els["sandbox-state"].textContent, "Saved. Couldn't check: probe down");
  els["sandbox-mem"].value = "72";
  await els["sandbox-mem"].fire("input");
  const typingSave = els["sandbox-mem"].fire("change");
  els["sandbox-cpu"].value = "6";
  await els["sandbox-cpu"].fire("input");
  putGates[0].resolve({ ok: true, status: 200, json: async () => ({ settings: { ...baseSettings, memoryPercent: 72 }, host: goodHost }) });
  await typingSave;
  assert.equal(els["sandbox-state"].textContent, "Couldn't check: probe down");
  await open();
  await els["sandbox-save"].fire("click");
  assert.equal(els["sandbox-state"].textContent, "Saved.");
});

test("stale failing check after tab reopen is ignored and re-enables button", async () => {
  const { els, open, checkGates } = mountGatedSandboxSettings();
  await open();
  const staleCheck = els["sandbox-check"].fire("click");
  await open();
  checkGates[0].resolve({ ok: false, status: 500, json: async () => ({ error: "stale err" }) });
  await staleCheck;
  assert.equal(els["sandbox-check"].disabled, false);
  assert.equal(els["sandbox-state"].textContent, "");
});

test("failing PUT while lastCheckErr is set preserves both errors via renderState", async () => {
  const { els, open } = mountSandboxSettings(async (url, opts = {}) => {
    if (opts.method === "GET") return { ok: true, status: 200, json: async () => ({ settings: baseSettings, host: goodHost }) };
    if (opts.method === "POST") return { ok: false, status: 503, json: async () => ({ error: "probe down" }) };
    if (opts.method === "PUT") return { ok: false, status: 400, json: async () => ({ error: "bad cap" }) };
    throw new Error("unexpected");
  });
  await open();

  await els["sandbox-check"].fire("click");
  assert.equal(els["sandbox-state"].textContent, "Couldn't check: probe down");

  els["sandbox-mem"].value = "999";
  await els["sandbox-mem"].fire("input");
  await els["sandbox-mem"].fire("change");
  assert.equal(els["sandbox-state"].textContent, "Couldn't save: bad cap Couldn't check: probe down");
});
