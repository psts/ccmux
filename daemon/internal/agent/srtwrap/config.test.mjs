import assert from "node:assert/strict";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import {
  buildDeniedResolvedAddresses,
  buildRuntimeConfig,
  createAskCallback,
  DEFAULT_DENIED_RESOLVED_ADDRESSES,
  isBlockedDirectHost,
  loadSpec,
  validateSpec,
} from "./config.mjs";

test("buildRuntimeConfig populates deniedResolvedAddresses, loopback ports, and fs lists", () => {
  const spec = validateSpec({
    allowedLoopbackPorts: [7900, 7901, 7900],
    loopbackPortMaps: [{ localPort: 8008, hostPort: 41234 }],
    allowedDomains: ["api.github.com", "127.0.0.1:7900"],
    allowedHosts: ["db.internal:5432", "api.github.com"],
    deniedDomains: ["evil.example"],
    allowUnixSockets: ["/tmp/some.sock"],
    devMuxSocket: "/run/user/1000/ccmuxd/s/s1.d/dev-mux.sock",
    allowWrite: ["/tmp/work", "/tmp/work"],
    denyRead: ["/home/user/.ssh"],
    denyWrite: ["/tmp/work/.git/hooks"],
    ignoreViolations: { "*": ["/.claude.json"] },
  });
  const cfg = buildRuntimeConfig(spec);

  for (const cidr of [...DEFAULT_DENIED_RESOLVED_ADDRESSES, "0.0.0.0/8", "::/128", "168.63.129.16/32", "192.0.0.192/32"]) {
    assert.ok(cfg.network.deniedResolvedAddresses.includes(cidr), `missing ${cidr}`);
  }
  assert.deepEqual(cfg.network.allowedDomains, ["127.0.0.1:7900", "127.0.0.1:7901", "127.0.0.1:41234", "api.github.com", "db.internal:5432"]);
  assert.equal(spec.devMuxSocket, "/run/user/1000/ccmuxd/s/s1.d/dev-mux.sock");
  assert.deepEqual(spec.loopbackPortMaps, [{ localPort: 8008, hostPort: 41234 }]);
  assert.deepEqual(cfg.network.deniedDomains, ["evil.example"]);
  assert.deepEqual(cfg.network.allowUnixSockets, ["/tmp/some.sock"]);
  assert.deepEqual(cfg.filesystem.allowWrite, ["/tmp/work"]);
  assert.deepEqual(cfg.filesystem.denyRead, ["/home/user/.ssh"]);
  assert.deepEqual(cfg.filesystem.denyWrite, ["/tmp/work/.git/hooks"]);
  assert.deepEqual(cfg.ignoreViolations, { "*": ["/.claude.json"] });

  const withRoCheck = buildRuntimeConfig(
    validateSpec({
      checkReadOnlyDir: "/home/user",
      ignoreViolations: { "*": ["/.claude.json"] },
    }),
  );
  assert.deepEqual(withRoCheck.ignoreViolations, { "*": ["/.claude.json", ".srtwrap-probe-"] });
});

test("validateSpec rejects relative paths, invalid ports, and controlSocket inside allowUnixSockets", () => {
  assert.throws(() => validateSpec({ allowWrite: ["relative/dir"] }), /absolute path/);
  assert.throws(() => validateSpec({ denyRead: ["~/.ssh"] }), /absolute path/);
  assert.throws(() => validateSpec({ allowedLoopbackPorts: [0] }), /1\.\.65535/);
  assert.throws(() => validateSpec({ allowedLoopbackPorts: [70000] }), /1\.\.65535/);
  assert.throws(() => validateSpec({ allowPublicInternet: "yes" }), /boolean/);
  assert.throws(() => validateSpec({ githubPush: "yes" }), /boolean/);
  assert.throws(
    () =>
      validateSpec({
        controlSocket: "/run/user/1000/ctl.sock",
        allowUnixSockets: ["/run/user/1000/ctl.sock"],
      }),
    /controlSocket/,
  );
  assert.throws(() => validateSpec({ devMuxSocket: "relative/dev-mux.sock" }), /absolute path/);
  assert.throws(
    () =>
      validateSpec({
        controlSocket: "/run/user/1000/same.sock",
        devMuxSocket: "/run/user/1000/same.sock",
      }),
    /devMuxSocket/,
  );
  assert.throws(
    () =>
      validateSpec({
        allowedLoopbackPorts: [8008],
        loopbackPortMaps: [{ localPort: 8008, hostPort: 41234 }],
      }),
    /collides/,
  );
  assert.throws(
    () =>
      validateSpec({
        loopbackPortMaps: [
          { localPort: 8008, hostPort: 41234 },
          { localPort: 8008, hostPort: 41235 },
        ],
      }),
    /duplicate/,
  );
});

test("loadSpec reads and validates a JSON file from disk", () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-cfg-"));
  try {
    const p = join(dir, "spec.json");
    writeFileSync(p, JSON.stringify({ allowWrite: [dir], allowedLoopbackPorts: [7900] }));
    const spec = loadSpec(p);
    assert.equal(spec.allowPublicInternet, true);
    assert.deepEqual(spec.allowWrite, [dir]);
    assert.deepEqual(spec.allowedLoopbackPorts, [7900]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("isBlockedDirectHost blocks loopback, RFC1918, Tailscale, link-local, IPv6 private, shorthand, and local IPs", () => {
  const localAddrs = ["203.0.113.10"];
  const blocked = [
    "localhost",
    "sub.localhost",
    "localhost.",
    "127.0.0.1",
    "127.1",
    "2130706433",
    "0177.0.0.1",
    "10.0.0.1",
    "172.16.0.1",
    "192.168.1.5",
    "100.64.0.1",
    "100.127.255.254",
    "169.254.169.254",
    "168.63.129.16",
    "192.0.0.192",
    "224.0.0.1",
    "0.0.0.0",
    "::",
    "::1",
    "[::1]",
    "::ffff:127.0.0.1",
    "[::ffff:7f00:1]",
    "::127.0.0.1",
    "2002:7f00:1::1",
    "64:ff9b::127.0.0.1",
    "fc00::1",
    "fd12:3456::1",
    "fe80::1%eth0",
    "203.0.113.10",
    "bad host with spaces",
  ];
  for (const h of blocked) {
    assert.equal(isBlockedDirectHost(h, localAddrs), true, `expected ${h} to be blocked`);
  }
  assert.equal(isBlockedDirectHost("1.1.1.1", null), true, "null localAddresses must fail closed");
  const allowed = ["example.com", "api.anthropic.com", "1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"];
  for (const h of allowed) {
    assert.equal(isBlockedDirectHost(h, localAddrs), false, `expected ${h} to be allowed`);
  }
});

test("createAskCallback honors allowPublicInternet and blocks private direct hosts", async () => {
  const openAsk = createAskCallback(validateSpec({ allowPublicInternet: true }), {
    localAddresses: () => [],
  });
  assert.equal(await openAsk({ host: "api.github.com", port: 443 }), true);
  assert.equal(await openAsk({ host: "1.1.1.1", port: 443 }), true);

  const deniedLocal = await openAsk({ host: "127.0.0.1", port: 5432 });
  assert.equal(deniedLocal.allow, false);
  const deniedTailscale = await openAsk({ host: "100.64.10.2", port: 80 });
  assert.equal(deniedTailscale.allow, false);

  const closedAsk = createAskCallback(validateSpec({ allowPublicInternet: false }), {
    localAddresses: () => [],
  });
  const deniedPublic = await closedAsk({ host: "api.github.com", port: 443 });
  assert.equal(deniedPublic.allow, false);

  // Pre-seeded allowedHosts and allowedDomains allow explicit targets (including
  // private hosts/ports and wildcards) while keeping unlisted private IPs and
  // explicitly denied domains blocked.
  const seededAsk = createAskCallback(
    validateSpec({
      allowPublicInternet: false,
      allowedHosts: ["10.0.0.5:8080", "*.corp.internal"],
      allowedDomains: ["api.example.com"],
      deniedDomains: ["blocked.corp.internal"],
    }),
    { localAddresses: () => [] },
  );
  assert.equal(await seededAsk({ host: "10.0.0.5", port: 8080 }), true);
  assert.equal((await seededAsk({ host: "10.0.0.5", port: 9000 })).allow, false);
  assert.equal(await seededAsk({ host: "db.corp.internal", port: 5432 }), true);
  assert.equal((await seededAsk({ host: "blocked.corp.internal", port: 443 })).allow, false);
  assert.equal(await seededAsk({ host: "api.example.com", port: 443 }), true);
  assert.equal((await seededAsk({ host: "127.0.0.1", port: 5432 })).allow, false);
});

test("buildDeniedResolvedAddresses fails closed on null and blocks injected local interface IPs", () => {
  assert.throws(() => buildDeniedResolvedAddresses(null), /local network interfaces/i);

  const list = buildDeniedResolvedAddresses([
    "203.0.113.42",
    "203.0.113.42",
    "2001:db8::9%eth0",
    "not-an-ip",
  ]);
  assert.ok(list.includes("203.0.113.42/32"), `expected IPv4 /32 in ${list}`);
  assert.ok(list.includes("2001:db8::9/128"), `expected IPv6 /128 in ${list}`);
  assert.equal(list.filter((e) => e === "203.0.113.42/32").length, 1);
  assert.ok(!list.some((e) => e.includes("not-an-ip")));
});

test("buildRuntimeConfig configures masked GITHUB_TOKEN + tlsTerminate only when githubPush and token are active", () => {
  const strictCfg = buildRuntimeConfig(validateSpec({ githubPush: false }), {
    githubTokenAvailable: true,
  });
  assert.equal(strictCfg.network.tlsTerminate, undefined);
  assert.deepEqual(strictCfg.credentials.envVars, [
    { name: "GITHUB_TOKEN", mode: "deny" },
    { name: "GH_TOKEN", mode: "deny" },
    { name: "SSH_AUTH_SOCK", mode: "deny" },
  ]);

  const noTokenCfg = buildRuntimeConfig(validateSpec({ githubPush: true }), {
    githubTokenAvailable: false,
  });
  assert.equal(noTokenCfg.network.tlsTerminate, undefined);
  assert.deepEqual(noTokenCfg.credentials.envVars, [
    { name: "GITHUB_TOKEN", mode: "deny" },
    { name: "GH_TOKEN", mode: "deny" },
    { name: "SSH_AUTH_SOCK", mode: "deny" },
  ]);

  const filterFn = async () => ({ action: "allow" });
  const stdCfg = buildRuntimeConfig(validateSpec({ githubPush: true, allowSSHAgent: true }), {
    githubTokenAvailable: true,
    filterRequest: filterFn,
  });
  assert.deepEqual(stdCfg.network.tlsTerminate, { excludeDomains: ["127.0.0.1", "localhost"] });
  assert.equal(stdCfg.network.filterRequest, filterFn);
  assert.ok(stdCfg.network.allowedDomains.includes("github.com"));
  assert.ok(stdCfg.network.allowedDomains.includes("api.github.com"));
  assert.deepEqual(stdCfg.credentials.envVars, [
    {
      name: "GITHUB_TOKEN",
      mode: "mask",
      injectHosts: ["github.com", "api.github.com", "gist.github.com", "uploads.github.com"],
    },
    { name: "GH_TOKEN", mode: "deny" },
  ]);
});

test("a Claude login file turns TLS termination and the filter on without GitHub, and is checked", () => {
  const filterRequest = async () => ({ action: "allow" });
  const spec = validateSpec({ claudeLoginFile: "/home/u/.claude/.credentials.json" });
  const cfg = buildRuntimeConfig(spec, { filterRequest });
  assert.deepEqual(cfg.network.tlsTerminate, { excludeDomains: ["127.0.0.1", "localhost"] });
  assert.equal(cfg.network.filterRequest, filterRequest);
  assert.ok(!JSON.stringify(cfg).includes(".credentials.json"), "the path stays with the wrapper");
  const none = buildRuntimeConfig(validateSpec({}), { filterRequest });
  assert.equal(none.network.tlsTerminate, undefined);
  assert.equal(none.network.filterRequest, undefined);
  assert.throws(() => validateSpec({ claudeLoginFile: "relative" }), /absolute path/);
});
