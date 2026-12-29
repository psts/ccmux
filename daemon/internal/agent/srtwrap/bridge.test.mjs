import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmodSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import {
  buildDevMuxCommand,
  buildSandboxPrelude,
  buildSelfCheckCommand,
  formatCommand,
  shellQuote,
} from "./bridge.mjs";

test("shellQuote escapes single quotes and preserves arbitrary arguments", () => {
  assert.equal(shellQuote("plain"), "'plain'");
  assert.equal(shellQuote("a'b"), "'a'\\''b'");
  assert.equal(shellQuote("$(rm -rf /)"), "'$(rm -rf /)'");
  assert.equal(formatCommand(["sh", "-c", "echo 'hi'"]), "'sh' '-c' 'echo '\\''hi'\\'''");
});

test("buildSandboxPrelude with no loopback ports execs target directly (with optional selfcheck)", () => {
  const bare = buildSandboxPrelude({ ports: [], targetArgv: ["echo", "hello"] });
  assert.equal(bare, "exec 'echo' 'hello'");

  const withCheck = buildSandboxPrelude({
    ports: [],
    targetArgv: ["echo", "hello"],
    selfCheckCmd: "'/usr/bin/node' '/app/selfcheck.mjs' '--write-dir' '/tmp/w'",
  });
  assert.equal(
    withCheck,
    "'/usr/bin/node' '/app/selfcheck.mjs' '--write-dir' '/tmp/w' || exit $?\nexec 'echo' 'hello'",
  );

  const withAskPass = buildSandboxPrelude({
    ports: [],
    targetArgv: ["echo", "hello"],
    gitAskPass: "/app/git-askpass.sh",
  });
  assert.equal(
    withAskPass,
    "export GIT_ASKPASS='/app/git-askpass.sh' GIT_TERMINAL_PROMPT=0\nexec 'echo' 'hello'",
  );
});

test("buildSandboxPrelude emits socat bridges, readiness wait, trap cleanup, and signal handling", () => {
  const script = buildSandboxPrelude({
    ports: [7900, 7901, 7900],
    targetArgv: ["node", "serve.mjs", "--flag", "a b"],
    selfCheckCmd: "'/usr/bin/node' '/app/selfcheck.mjs' '--ro-dir' '/home/u'",
    socatPath: "/usr/bin/socat",
  });

  assert.match(
    script,
    /'\/usr\/bin\/socat' TCP-LISTEN:7900,bind=127\.0\.0\.1,reuseaddr,fork "PROXY:127\.0\.0\.1:127\.0\.0\.1:7900,proxyport=3128\$\{_srt_auth\}"/,
  );
  assert.match(
    script,
    /'\/usr\/bin\/socat' TCP-LISTEN:7901,bind=127\.0\.0\.1,reuseaddr,fork "PROXY:127\.0\.0\.1:127\.0\.0\.1:7901,proxyport=3128\$\{_srt_auth\}"/,
  );
  // Deduplicated: port 7900 appears only once in TCP-LISTEN.
  assert.equal(script.match(/TCP-LISTEN:7900/g).length, 1);
  // Proxy auth uses CLOUDSDK_PROXY_USERNAME / CLOUDSDK_PROXY_PASSWORD when set.
  assert.match(script, /CLOUDSDK_PROXY_USERNAME/);
  assert.match(script, /CLOUDSDK_PROXY_PASSWORD/);
  // Waits for hex ports 7900 (1EDC) and 7901 (1EDD) on /proc/net/tcp.
  assert.match(script, /_srt_port_up 1EDC && _srt_port_up 1EDD/);
  // Cleans up background socat PIDs on exit.
  assert.match(script, /trap '_srt_rc=\$\?; _srt_cleanup; exit \$_srt_rc' EXIT/);
  // Runs selfcheck before target command.
  assert.ok(script.indexOf("selfcheck.mjs") < script.indexOf("'node' 'serve.mjs'"));
});

test("buildSelfCheckCommand builds flags or returns null when no checks configured", () => {
  assert.equal(buildSelfCheckCommand({}, { nodePath: "/usr/bin/node", selfCheckPath: "/s.mjs" }), null);

  const cmd = buildSelfCheckCommand(
    {
      checkWriteDir: "/tmp/w",
      checkWriteDirs: ["/state/own", "/tmp/w"],
      checkReadOnlyDir: "/home/u",
      checkHiddenPaths: ["/home/u/.ssh", "/home/u/.config/ccmuxd"],
    },
    { nodePath: "/usr/bin/node", selfCheckPath: "/opt/selfcheck.mjs" },
  );
  assert.equal(
    cmd,
    "'/usr/bin/node' '/opt/selfcheck.mjs' '--write-dir' '/tmp/w' '--write-dir' '/state/own' '--ro-dir' '/home/u' '--hidden' '/home/u/.ssh' '--hidden' '/home/u/.config/ccmuxd'",
  );
});

async function unusedLoopbackPort() {
  return await new Promise((resolve, reject) => {
    const srv = createServer();
    srv.on("error", reject);
    srv.listen(0, "127.0.0.1", () => {
      const { port } = srv.address();
      srv.close((err) => (err ? reject(err) : resolve(port)));
    });
  });
}

test("buildSandboxPrelude fails fast and preserves stderr when socat child exits immediately", async () => {
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-bridge-"));
  try {
    const fakeSocat = join(dir, "fake-socat.sh");
    writeFileSync(fakeSocat, "#!/bin/sh\necho 'socat: bind failed: permission denied' >&2\nexit 1\n");
    chmodSync(fakeSocat, 0o755);

    const port = await unusedLoopbackPort();
    const script = buildSandboxPrelude({
      ports: [port],
      targetArgv: ["/bin/sh", "-c", "echo TARGET_RAN"],
      socatPath: fakeSocat,
    });
    const res = spawnSync("/bin/sh", ["-c", script], { encoding: "utf8", timeout: 5000 });
    assert.equal(res.status, 1);
    assert.ok(!res.stdout.includes("TARGET_RAN"), `target must not run when bridge fails: ${res.stdout}`);
    assert.match(res.stderr, /socat: bind failed: permission denied/);
    assert.match(res.stderr, new RegExp(`loopback bridge failed to listen on port\\(s\\): ${port}`));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("buildSandboxPrelude supports loopbackPortMaps and in-sandbox devMuxCmd", async () => {
  assert.equal(buildDevMuxCommand({}, { nodePath: "/usr/bin/node", devMuxPath: "/app/devmux.mjs" }), null);
  const dmCmd = buildDevMuxCommand(
    { devMuxSocket: "/run/s/1.d/dev-mux.sock" },
    { nodePath: "/usr/bin/node", devMuxPath: "/app/devmux.mjs" },
  );
  assert.equal(dmCmd, "'/usr/bin/node' '/app/devmux.mjs' '--socket' '/run/s/1.d/dev-mux.sock'");

  const script = buildSandboxPrelude({
    ports: [7900],
    portMaps: [{ localPort: 8008, hostPort: 41234 }],
    targetArgv: ["node", "serve.mjs"],
    devMuxCmd: dmCmd,
    devMuxSocket: "/run/s/1.d/dev-mux.sock",
    socatPath: "/usr/bin/socat",
  });
  assert.match(
    script,
    /'\/usr\/bin\/socat' TCP-LISTEN:8008,bind=127\.0\.0\.1,reuseaddr,fork "PROXY:127\.0\.0\.1:127\.0\.0\.1:41234,proxyport=3128\$\{_srt_auth\}"/,
  );
  assert.match(script, /_srt_port_up 1EDC && _srt_port_up 1F48/);
  assert.match(script, /devmux\.mjs/);
  assert.match(script, /\[ ! -S '\/run\/s\/1\.d\/dev-mux\.sock' \]/);

  // Live prelude test with devmux.mjs running in background (no socat ports).
  const dir = mkdtempSync(join(tmpdir(), "srtwrap-prelude-dmux-"));
  try {
    const sock = join(dir, "dev-mux.sock");
    const devMuxPath = new URL("./devmux.mjs", import.meta.url).pathname;
    const liveCmd = buildDevMuxCommand({ devMuxSocket: sock }, { nodePath: process.execPath, devMuxPath });
    const liveScript = buildSandboxPrelude({
      ports: [],
      targetArgv: ["/bin/sh", "-c", `test -S '${sock}' && echo SOCKET_READY`],
      devMuxCmd: liveCmd,
      devMuxSocket: sock,
    });
    const res = spawnSync("/bin/sh", ["-c", liveScript], { encoding: "utf8", timeout: 5000 });
    assert.equal(res.status, 0, `stderr: ${res.stderr}`);
    assert.match(res.stdout, /SOCKET_READY/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
