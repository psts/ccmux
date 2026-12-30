import assert from "node:assert/strict";
import test from "node:test";
import { CLAUDE_STAND_IN, chainFilters, createClaudeLoginFilter, readClaudeLogin } from "./claude.mjs";

const NOW = 1_800_000_000_000;
const login = (over = {}) => JSON.stringify({ claudeAiOauth: { accessToken: "real-token", expiresAt: NOW + 60_000, ...over } });

function ask(filter, url, { auth = `Bearer ${CLAUDE_STAND_IN}`, scheme, port } = {}) {
  const u = new URL(url);
  return filter(new Request(url, { headers: auth ? { authorization: auth } : {} }), {
    scheme: scheme ?? u.protocol.slice(0, -1),
    target: { host: u.hostname, port: port ?? (Number(u.port) || 443) },
  });
}

test("the login is read fresh, and an expired, missing or broken one is none", () => {
  const read = (readFile) => readClaudeLogin("/c", { readFile, now: () => NOW });
  assert.deepEqual(read(() => login()), { token: "real-token" });
  for (const [why, readFile] of [
    [/expired/, () => login({ expiresAt: NOW - 1 })],
    [/expired/, () => login({ expiresAt: undefined })],
    [/no usable login/, () => login({ accessToken: "a\r\nx: y" })],
    [/no usable login/, () => "null"],
    [/not valid JSON/, () => '{"claudeAiOauth":{"accessToken":"secret-part'],
    [/EACCES/, () => { throw Object.assign(new Error("denied"), { code: "EACCES" }); }],
  ]) {
    const got = read(readFile);
    assert.equal(got.token, undefined);
    assert.match(got.why, why);
    assert.doesNotMatch(got.why, /secret-part|real-token/);
  }
});

test("the stand-in is swapped on the artifact addresses and nowhere else", async () => {
  const filter = createClaudeLoginFilter({ readLogin: () => ({ token: "real-token" }), log: assert.fail });
  const swapped = { action: "allow", setHeaders: [["authorization", "Bearer real-token"]] };
  for (const url of [
    "https://api.anthropic.com/api/claude_code/policy_limits",
    "https://api.anthropic.com/api/claude_code/settings?x=1",
    "https://api.anthropic.com/api/frame/artifacts?page=1",
    "https://api.anthropic.com/api/frame/deploy/direct",
  ]) assert.deepEqual(await ask(filter, url), swapped, url);
  for (const [url, opts] of [
    ["https://api.anthropic.com/v1/messages"],
    ["https://api.anthropic.com/api/oauth/profile"],
    ["https://api.anthropic.com/api/frames"],
    ["https://api.anthropic.com/api/claude_code/policy_limits/more"],
    ["https://api.anthropic.com/api/frame/../oauth/profile"],
    ["https://api.anthropic.com.evil.test/api/frame/artifacts"],
    ["https://evil.test/api/frame/artifacts"],
    ["http://api.anthropic.com/api/frame/artifacts"],
    ["https://api.anthropic.com/api/frame/artifacts", { port: 8443 }],
    ["https://api.anthropic.com/api/frame/artifacts", { auth: "Bearer something-else" }],
    ["https://api.anthropic.com/api/frame/artifacts", { auth: null }],
  ]) assert.deepEqual(await ask(filter, url, opts), { action: "allow" }, url);
});

test("no login leaves the request as it is, and the next request asks again", async () => {
  let state = { why: "it expired" };
  const said = [];
  const filter = createClaudeLoginFilter({ readLogin: () => state, log: (line) => said.push(line) });
  const url = "https://api.anthropic.com/api/frame/artifacts";
  assert.deepEqual(await ask(filter, url), { action: "allow" });
  await ask(filter, url);
  await ask(filter, "https://api.anthropic.com/v1/messages");
  assert.equal(said.length, 1, "said once, and not for a request that wants no login");
  assert.match(said[0], /it expired/);
  state = { why: "it is unreadable" };
  await ask(filter, url);
  state = { token: "renewed" };
  assert.deepEqual((await ask(filter, url)).setHeaders, [["authorization", "Bearer renewed"]]);
  state = { why: "it is unreadable" };
  await ask(filter, url);
  assert.equal(said.length, 3, "a new reason is said, and one that came back");
  assert.doesNotMatch(said.join(), /renewed/);
});

test("chained filters: the first that edits or refuses decides", async () => {
  const plain = async () => ({ action: "allow" });
  const edit = async () => ({ action: "allow", setHeaders: [["a", "b"]] });
  const deny = async () => ({ action: "deny" });
  assert.equal(chainFilters([null, undefined]), undefined);
  assert.deepEqual(await chainFilters([plain, null, edit])(), { action: "allow", setHeaders: [["a", "b"]] });
  assert.deepEqual(await chainFilters([deny, edit])(), { action: "deny" });
  assert.deepEqual(await chainFilters([plain, plain])(), { action: "allow" });
});
