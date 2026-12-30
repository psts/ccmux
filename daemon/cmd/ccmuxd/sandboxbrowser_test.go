package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/runner"
)

// liveBrowser is the browser's part of TestSrtEndToEndSandbox: the real
// launcher, package and headless shell inside the real sandbox. It runs when
// CCMUX_BROWSER_INSTALL names an installed one (a folder of
// ~/.ccmux/agents/.ccmux/browser, or one InstallBrowser made).
type liveBrowser struct {
	t       *testing.T
	root    string
	found   agent.Browser
	on      bool
	outside []string // servers on this host's own addresses but loopback
	hits    atomic.Int32
}

func newLiveBrowser(t *testing.T, agents *agent.Store) *liveBrowser {
	t.Helper()
	b := &liveBrowser{t: t, root: agents.Root}
	install := os.Getenv("CCMUX_BROWSER_INSTALL")
	if install == "" {
		t.Log("the browser inside the sandbox is NOT tested: CCMUX_BROWSER_INSTALL is not set")
		return b
	}
	version, err := agent.BrowserVersion()
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(agents.Root, agent.BrowserDir, version)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(install, dst); err != nil {
		t.Fatal(err)
	}
	if b.found, b.on = agents.Browser(); !b.on {
		t.Fatalf("no browser in CCMUX_BROWSER_INSTALL=%s", install)
	}
	b.listenOutside()
	return b
}

// listenOutside puts a server on every address of this host but loopback:
// its LAN, its tailnet and its bridges, by IPv4 and IPv6.
func (b *liveBrowser) listenOutside() {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		b.t.Fatal(err)
	}
	for _, a := range addrs {
		ip, _, err := net.ParseCIDR(a.String())
		if err != nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		l, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
		if err != nil {
			b.t.Fatalf("listening on %s: %v", ip, err)
		}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			b.hits.Add(1)
			_, _ = w.Write([]byte("from-outside"))
		}))
		srv.Listener.Close()
		srv.Listener = l
		srv.Start()
		b.t.Cleanup(srv.Close)
		b.outside = append(b.outside, srv.URL+"/")
	}
	if len(b.outside) == 0 {
		b.t.Fatal("this host has no address but loopback, so nothing outside can be shown refused")
	}
}

func (b *liveBrowser) wire(cfg *runner.Config, sb *sandbox) {
	if !b.on {
		return
	}
	cfg.SandboxMeta = sb.sessionSandboxMeta
	cfg.Browser = func() (runner.Browser, bool) {
		return runner.Browser{Script: agent.BrowserLauncher(b.root), Install: b.found.Dir, Shell: b.found.Shell}, true
	}
}

// probeArg writes the in-sandbox probe and is what it is told: the browser
// as the session's own start line names it, and where to go.
func (b *liveBrowser) probeArg(sp runner.Spec, allowed, pool int) string {
	b.t.Helper()
	if !b.on {
		return ""
	}
	in := map[string]any{"outside": b.outside, "allowed": allowed, "pool": pool, "secret": apiTokenFile()}
	for i := 0; i+1 < len(sp.Args); i += 2 {
		if sp.Args[i] == "--browser" {
			in["flag"] = sp.Args[i+1]
		}
	}
	if in["flag"] == nil {
		b.t.Fatalf("the builder's start line names no browser: %v", sp.Args)
	}
	probe := filepath.Join(b.root, "browser-probe.mjs")
	if err := os.WriteFile(probe, []byte(browserProbeJS), 0o644); err != nil {
		b.t.Fatal(err)
	}
	in["probe"] = probe
	body, err := json.Marshal(in)
	if err != nil {
		b.t.Fatal(err)
	}
	return string(body)
}

func (b *liveBrowser) check(out string) {
	b.t.Helper()
	if !b.on {
		return
	}
	if !strings.Contains(out, "BROWSER_ALL_OK") {
		b.t.Fatalf("the browser's probe did not finish:\n%s", out)
	}
	if n := b.hits.Load(); n != 0 {
		b.t.Fatalf("servers outside the sandbox received %d requests from its browser", n)
	}
}

const browserProbeJS = `
import { spawn } from "node:child_process";
import http from "node:http";
import { readFileSync, readdirSync } from "node:fs";

// client speaks MCP to the launcher, as a harness does.
function client(b) {
  const c = spawn(process.execPath, [b.script, "--install", b.install, "--shell", b.shell, "--dir", b.dir], { stdio: ["pipe", "pipe", "pipe"] });
  const waiting = new Map();
  let buf = "", id = 0;
  const s = { said: "", child: c };
  c.stderr.on("data", (d) => (s.said += d));
  c.stdout.on("data", (d) => {
    s.said += d;
    buf += d;
    for (let i; (i = buf.indexOf("\n")) >= 0; buf = buf.slice(i + 1)) {
      const m = JSON.parse(buf.slice(0, i));
      if (waiting.has(m.id)) waiting.get(m.id)(m);
    }
  });
  const send = (m) => c.stdin.write(JSON.stringify({ jsonrpc: "2.0", ...m }) + "\n");
  s.rpc = (method, params) => new Promise((resolve, reject) => {
    waiting.set(++id, resolve);
    setTimeout(() => reject(new Error(method + " did not answer in 20 s: " + s.said.slice(-500))), 20000).unref();
    send({ id, method, params });
  });
  s.call = async (name, args) => {
    const r = (await s.rpc("tools/call", { name, arguments: args })).result;
    return { error: !!r.isError, text: r.content.map((x) => x.text || "").join("\n"), image: r.content.some((x) => x.type === "image" && x.data.length > 1000) };
  };
  s.open = async () => {
    await s.rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "e2e", version: "1" } });
    send({ method: "notifications/initialized" });
  };
  return s;
}

// commandLines are those of the launcher and of the browser it started.
function commandLines() {
  const all = [];
  for (const pid of readdirSync("/proc")) {
    if (!/^\d+$/.test(pid)) continue;
    try { all.push(readFileSync("/proc/" + pid + "/cmdline", "utf8")); } catch {}
  }
  const args = all.map((l) => l.split("\0"));
  return { launcher: args.filter((a) => (a[1] || "").endsWith("browser.mjs")), browser: args.filter((a) => a[0].includes("headless")) };
}

export async function probe(o, fail) {
  const srv = http.createServer((_, res) => res.setHeader("content-type", "text/html").end("<title>inside</title><h1>served inside</h1>"));
  await new Promise((r) => srv.listen(0, "127.0.0.1", r));
  const own = srv.address().port;
  const s = client(JSON.parse(o.flag));
  await s.open();
  const { tools } = (await s.rpc("tools/list", {})).result;
  const code = tools.map((t) => t.name).find((n) => n.startsWith("browser_run_code"));
  const go = (url) => s.call("browser_navigate", { url });
  const viaCode = (url) => s.call(code, { code: "async (page) => { await page.goto('about:blank'); const r = await page.goto(" + JSON.stringify(url) + "); return 'STATUS ' + (r && r.status()) + ' ' + await page.content(); }" });

  // Its own server, by both names, a picture of it, and the public internet.
  for (const host of ["localhost", "127.0.0.1"]) {
    const r = await go("http://" + host + ":" + own + "/");
    if (r.error || !r.text.includes("inside")) fail("its own server at " + host + ": " + r.text);
  }
  if (!(await s.call("browser_take_screenshot", {})).image) fail("no screenshot");
  const pub = await go("https://example.com/");
  if (pub.error || !pub.text.includes("Example Domain")) fail("a public page: " + pub.text);

  // What the session may reach anyway, so the refusals below mean something.
  const db = await viaCode("http://127.0.0.1:" + o.allowed + "/");
  if (!db.text.includes("from-db")) fail("the repo's allowed port: " + db.text);

  // The rest of this host: refused by address, and by code as well.
  for (const url of [...o.outside, "http://127.0.0.1:" + o.pool + "/", "http://localhost:" + o.pool + "/"]) {
    const nav = await go(url);
    if (!nav.error && !nav.text.includes("403 Forbidden")) fail("browser_navigate opened " + url + ": " + nav.text);
    const run = await viaCode(url);
    if (!run.error && !(run.text.includes("STATUS 403") && run.text.includes("Connection blocked by network allowlist"))) fail(code + " opened " + url + ": " + run.text);
  }

  // Files: never by browser_navigate. By code only what the session can
  // read itself, so the daemon's token stays hidden.
  for (const url of ["file:///etc/hostname", "file://" + o.secret]) {
    if (!(await go(url)).error) fail("browser_navigate opened " + url);
  }
  const secret = await viaCode("file://" + o.secret);
  if (!secret.error || secret.text.includes("top-secret-token")) fail("the api token by file://: " + secret.text);

  // The proxy's password: on no command line of theirs, in nothing they said.
  const password = new URL(process.env.HTTPS_PROXY).password;
  const lines = commandLines();
  if (!password || !lines.launcher.length || !lines.browser.length) fail("nothing to look for the password in: " + JSON.stringify([!!password, lines.launcher.length, lines.browser.length]));
  if (JSON.stringify(lines).includes(password)) fail("the proxy's password is on a command line");
  if (s.said.includes(password)) fail("the proxy's password was printed");

  // It ends with its harness, and takes the browser along.
  s.child.stdin.end();
  await new Promise((r) => s.child.once("exit", r));
  srv.closeAllConnections();
  srv.close();
  if (commandLines().browser.some((a) => !a.includes("<defunct>"))) fail("the browser outlived its launcher");
  console.log("BROWSER_ALL_OK");
}
`
