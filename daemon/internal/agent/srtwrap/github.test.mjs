import assert from "node:assert/strict";
import test from "node:test";
import {
  createGitHubBasicAuthFilter,
  GITHUB_INJECT_HOSTS,
  resolveHostGitHubToken,
  sanitizeChildEnv,
} from "./github.mjs";

test("resolveHostGitHubToken prefers env and falls back cleanly to gh auth token", () => {
  let called = false;
  assert.equal(
    resolveHostGitHubToken({
      env: { GITHUB_TOKEN: " gho_env_tok \n" },
      execFile: () => {
        called = true;
        return "gho_cli_tok";
      },
    }),
    "gho_env_tok",
  );
  assert.equal(called, false);

  assert.equal(
    resolveHostGitHubToken({
      env: { GH_TOKEN: "gho_gh_env" },
      execFile: () => "ignored",
    }),
    "gho_gh_env",
  );

  assert.equal(
    resolveHostGitHubToken({
      env: {},
      execFile: (bin, args) => {
        assert.equal(bin, "gh");
        assert.deepEqual(args, ["auth", "token"]);
        return "gho_cli_tok\n";
      },
    }),
    "gho_cli_tok",
  );

  assert.equal(
    resolveHostGitHubToken({
      env: {},
      execFile: () => {
        throw new Error("gh not logged in");
      },
    }),
    null,
  );
});

test("createGitHubBasicAuthFilter rewrites Basic sentinel only on HTTPS GitHub hosts", async () => {
  const sentinel = "fake_value_11111111-2222-3333-4444-555555555555";
  const realToken = "gho_real_secret_token_value";
  const filter = createGitHubBasicAuthFilter({
    lookupReal: (s) => (s === sentinel ? realToken : undefined),
    expectedReal: realToken,
  });

  const makeReq = (user, pass) =>
    new Request("https://github.com/org/repo.git/info/refs", {
      headers: {
        authorization: "Basic " + Buffer.from(`${user}:${pass}`).toString("base64"),
      },
    });

  // HTTPS github.com with matching sentinel -> rewritten with real token.
  const ok = await filter(makeReq("x-access-token", sentinel), {
    scheme: "https",
    target: { host: "github.com", port: 443 },
  });
  assert.equal(ok.action, "allow");
  assert.equal(ok.setHeaders?.length, 1);
  assert.equal(ok.setHeaders[0][0], "authorization");
  assert.equal(
    ok.setHeaders[0][1],
    "Basic " + Buffer.from(`x-access-token:${realToken}`).toString("base64"),
  );

  // HTTPS gist.github.com also supported.
  const gist = await filter(makeReq("oauth2", sentinel), {
    scheme: "https",
    target: { host: "gist.github.com", port: 443 },
  });
  assert.equal(gist.setHeaders?.length, 1);

  // Non-GitHub host MUST NOT receive real token.
  const evil = await filter(makeReq("x-access-token", sentinel), {
    scheme: "https",
    target: { host: "evil.example.com", port: 443 },
  });
  assert.deepEqual(evil, { action: "allow" });

  // Plain HTTP to github.com MUST NOT receive real token.
  const plainHttp = await filter(makeReq("x-access-token", sentinel), {
    scheme: "http",
    target: { host: "github.com", port: 80 },
  });
  assert.deepEqual(plainHttp, { action: "allow" });

  // Unmatched password passes through without injection.
  const wrongPass = await filter(makeReq("x-access-token", "not-the-sentinel"), {
    scheme: "https",
    target: { host: "github.com", port: 443 },
  });
  assert.deepEqual(wrongPass, { action: "allow" });

  // Non-Basic Authorization header (e.g. Bearer) passes through for srt's own substitution.
  const bearer = await filter(
    new Request("https://github.com/org/repo", {
      headers: { authorization: `Bearer ${sentinel}` },
    }),
    { scheme: "https", target: { host: "github.com", port: 443 } },
  );
  assert.deepEqual(bearer, { action: "allow" });
});

test("sanitizeChildEnv strips raw GITHUB_TOKEN and GH_TOKEN without mutating input", () => {
  const input = { PATH: "/usr/bin", GITHUB_TOKEN: "gho_secret", GH_TOKEN: "gho_secret2" };
  const clean = sanitizeChildEnv(input);
  assert.equal(clean.PATH, "/usr/bin");
  assert.equal("GITHUB_TOKEN" in clean, false);
  assert.equal("GH_TOKEN" in clean, false);
  assert.equal(input.GITHUB_TOKEN, "gho_secret");
  assert.ok(GITHUB_INJECT_HOSTS.includes("github.com"));
  assert.ok(GITHUB_INJECT_HOSTS.includes("api.github.com"));
});
