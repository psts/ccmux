import { test } from "node:test";
import assert from "node:assert/strict";
import { usageLimitFromJSON, fetchUsageLimit } from "./acpusage.mjs";

const sample = {
  status: "SUCCESS",
  command: {
    name: "usage",
    data: {
      groups: [
        {
          name: "Gemini Models",
          buckets: [
            { id: "gemini-weekly", window: "weekly", remaining_fraction: 0.46, reset_time: "2026-12-20T11:59:30Z" },
            { id: "gemini-5h", window: "5h", remaining_fraction: 0.92, reset_time: "2026-12-16T20:01:55Z" },
          ],
        },
        {
          name: "Claude and GPT models",
          buckets: [
            { id: "3p-weekly", window: "weekly", remaining_fraction: 0.07, reset_time: "2026-12-19T19:50:57Z" },
            { id: "3p-5h", window: "5h", remaining_fraction: 1 },
          ],
        },
      ],
    },
  },
};

test("usageLimitFromJSON returns null when active model group has plenty of quota", () => {
  assert.equal(usageLimitFromJSON(JSON.stringify(sample), "gemini-4-neon"), null);
});

test("usageLimitFromJSON warns when active model group reaches 80% used", () => {
  const limit = usageLimitFromJSON(JSON.stringify(sample), "claude-opus-5-5");
  assert.deepEqual(limit, {
    status: "allowed_warning",
    type: "seven_day",
    utilization: 0.93,
    resetsAt: Date.parse("2026-12-19T19:50:57Z"),
  });
});

test("usageLimitFromJSON marks rejected when remaining_fraction is 0 and prefers rejected over warning", () => {
  const exhausted = {
    command: {
      data: {
        groups: [{
          name: "Gemini Models",
          buckets: [
            { id: "gemini-weekly", window: "weekly", remaining_fraction: 0.1, reset_time: "2026-12-20T12:00:00Z" },
            { id: "gemini-5h", window: "5h", remaining_fraction: 0, reset_time: "2026-12-16T22:00:00Z" },
          ],
        }],
      },
    },
  };
  const limit = usageLimitFromJSON(exhausted, "gemini-4-neon");
  assert.equal(limit.status, "rejected");
  assert.equal(limit.type, "five_hour");
  assert.equal(limit.utilization, 1);
  assert.equal(limit.resetsAt, Date.parse("2026-12-16T22:00:00Z"));
});

test("usageLimitFromJSON ignores a bucket without remaining_fraction, and throws on an answer with no quota", () => {
  assert.throws(() => usageLimitFromJSON("not json", "gemini-4-neon"));
  assert.throws(() => usageLimitFromJSON({ status: "ERROR" }, "gemini-4-neon"), /no quota/);
  assert.equal(usageLimitFromJSON({ command: { data: { groups: [{ name: "Gemini Models", buckets: [{ window: "5h" }] }] } } }, "gemini-4-neon"), null);
});

test("fetchUsageLimit runs agy usage --json and returns undefined on failure", async () => {
  const seen = [];
  const ok = await fetchUsageLimit({
    agyBin: "/bin/agy",
    model: "claude-sonnet-5-5",
    execFile: async (bin, args) => { seen.push([bin, args]); return JSON.stringify(sample); },
  });
  assert.deepEqual(seen, [["/bin/agy", ["usage", "--json"]]]);
  assert.equal(ok.status, "allowed_warning");
  const fail = await fetchUsageLimit({
    agyBin: "/bin/agy",
    model: "gemini-4-neon",
    execFile: async () => { throw new Error("boom"); },
  });
  assert.equal(fail, undefined);
  const said = [];
  const unreadable = await fetchUsageLimit({ execFile: async () => "Not signed in.", log: (line) => said.push(line) });
  assert.equal(unreadable, undefined, "an unreadable answer must not read as plenty left");
  assert.equal(said.length, 1);
});
