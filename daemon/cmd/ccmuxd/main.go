// Command ccmuxd is the ccmux daemon: it owns a dedicated tmux server that holds
// persistent Claude Code sessions and serves a REST + WebSocket API that lenses
// (native app, web, phone) attach to. With -tsnet it comes up as its own tailnet
// node (own name, own :443 with a tailnet-issued cert, in-process WhoIs identity);
// it always keeps a loopback listener for on-host hooks and health.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
	"tailscale.com/client/local"
	"tailscale.com/tsnet"

	"ccmux.dev/ccmuxd/config"
	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/api"
	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/devserver"
	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/hooks"
	"ccmux.dev/ccmuxd/internal/hub"
	"ccmux.dev/ccmuxd/internal/jobs"
	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/llmserve"
	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/passkeys"
	"ccmux.dev/ccmuxd/internal/peers"
	"ccmux.dev/ccmuxd/internal/push"
	"ccmux.dev/ccmuxd/internal/repoowns"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tailnet"
	"ccmux.dev/ccmuxd/internal/tmux"
	"ccmux.dev/ccmuxd/internal/tunnels"
)

// main dispatches a leading non-flag arg (install/uninstall/upgrade/version)
// to the subcommand layer; otherwise it runs the daemon. The launchd/systemd
// invocation passes `-addr …` (starts with "-"), so it always lands on the
// daemon path — with one carve-out: `-version`/`--version` is what fingers
// type, and without the carve-out it would reach the daemon's flag parser and
// die with a usage dump instead of printing the version.
func main() {
	if len(os.Args) > 1 {
		if arg := os.Args[1]; arg == "-version" || arg == "--version" {
			runSubcommand("version", nil)
			return
		} else if !strings.HasPrefix(arg, "-") {
			runSubcommand(arg, os.Args[2:])
			return
		}
	}
	runDaemon()
}

func runDaemon() {
	agent.EnvExecPath = selfExecutable() // the launch line names this binary's env-exec verb
	socket := flag.String("socket", "ccmux", "tmux server socket name (-L)")
	addr := flag.String("addr", "127.0.0.1:7890", "HTTP listen address")
	dbPath := flag.String("db", defaultDBPath(), "registry SQLite path")
	hooksSock := flag.String("hooks-socket", filepath.Join(runtimeDir(), "hooks.sock"), "Claude Code hooks Unix socket (distinct from the native app's /tmp/ccmux-hooks.sock; injected into hosted panes as CCMUX_HOOKS_SOCK)")
	chromePoolURL := flag.String("chrome-pool-url", logins.PoolURL, "where chrome-pool listens, for saved site logins (a test daemon names a fake one); ccmux's key for it is sent there")
	vapidPath := flag.String("vapid", defaultVAPIDPath(), "VAPID keypair JSON path (web push)")
	pushSubject := flag.String("push-subject", "https://ccmux.dev", "VAPID subject: a real contact email or https: URL identifying this server (Apple rejects unroutable domains like .local)")
	tsnetEnabled := flag.Bool("tsnet", false, "serve as an own tailnet node (HTTPS on :443, in-process WhoIs identity); needs TS_AUTHKEY on first run")
	tsnetHostname := flag.String("tsnet-hostname", "ccmuxd", "tailnet node name (→ <name>.<tailnet>.ts.net)")
	tsnetDir := flag.String("tsnet-dir", defaultTsnetDir(), "tsnet node state directory")
	projectsRoot := flag.String("projects-root", defaultProjectsRoot(), "folder whose subdirectories are offered as hosted-workspace locations (GET /v1/projects)")
	agentsDir := flag.String("agents-dir", defaultAgentsDir(), "folder holding base agent definitions, one subfolder per agent (GET /v1/agents)")
	worktreesDir := flag.String("worktrees-dir", defaultWorktreesDir(), "folder the task queue builds each task's git worktree in")
	taskSlots := flag.Int("task-slots", 1, "queued tasks built at once in a ccmux window that has not picked its own number (the Tasks header sets one); 0 stops the task runner")
	agentsMax := flag.Int("agents-max", 6, "how many agent instances may run at once on this daemon (0 = no cap); asleep instances do not count")
	agentsModel := flag.String("agents-model", agent.DefaultModel, "model an agent instance runs on when its base pins none (opencode provider/model form; the anthropic provider rides the pane proxy)")
	runnerPrefix := flag.String("runner-unit-prefix", runner.DefaultPrefix, "name of the systemd user unit template session runners start under (<prefix>@.service); a scratch daemon passes its own so the live daemon's template is never rewritten")
	memoryTidyHour := flag.Int("memory-tidy-hour", 3, "the local hour from which each night's tidy-up of every repo's Claude Code memory runs: a headless Claude reads the day's conversations and merges, fixes and adds notes, checked and backed up before they land (-1 never; a scratch daemon tidies only when this is given)")
	memoryTidyModel := flag.String("memory-tidy-model", "sonnet", "the model the nightly memory tidy-up runs on")
	sdkUpdateEvery := flag.Duration("sdk-update-every", 24*time.Hour, "how often the daemon tries the newest Claude Agent SDK on npm: installed into a folder of its own, tried with a real Haiku session, and only then used for new session starts (0 never; a scratch daemon tries only when this is given)")
	refreshHour := flag.Int("session-refresh-hour", 0, "the local hour from which each night every person's session that started before it is started again, on the same conversation, at its first idle moment with a cold cache, so it picks up Claude Code, plugins and skills installed since (-1 never; an update to what a session runs restarts it either way)")
	flag.Duration("session-refresh-after", 0, "no longer used: sessions restart nightly (-session-refresh-hour); accepted so an old unit line still starts")
	jobPrefix := flag.String("job-unit-prefix", "", "name of the systemd user unit template jobs (a thread's merge, a queued task's merge and tidy-up) run under (<prefix>@.service; default "+jobs.DefaultPrefix+"); a second daemon on this host passes its own name, and a scratch daemon (CCMUXD_ROOT) that passes none runs no jobs")
	devUnitPrefix := flag.String("dev-unit-prefix", "", "name of the systemd user unit template the repos' dev servers run under (<prefix>@.service; default "+devserver.DefaultPrefix+"); a second daemon on this host passes its own name, and a scratch daemon (CCMUXD_ROOT) that passes none runs no dev servers")
	peersShimPath := flag.String("peers-shim", "", "ccmux-peers binary session runners load as their bus shim (default: the one beside this binary, else on the PATH)")
	codexAcpPath := flag.String("codex-acp", "", "codex-acp binary for Codex co-worker sessions (default: auto-detected from PATH and ~/.local/bin)")
	proxyUnit := flag.String("llm-proxy-unit", "", "name of the systemd user unit the LLM proxy runs under (default "+llmProxyUnitDefault+"; a second daemon on this host passes its own name, and \""+llmProxyInProcess+"\" keeps the proxy inside the daemon, where a daemon restart cuts replies being streamed)")
	proxyAddr := flag.String("llm-proxy-addr", "", "loopback address the LLM proxy's service listens on (default: the port after -addr's, on 127.0.0.1)")
	hubEnabled := flag.Bool("hub", false, "run hub-role services: aggregate every tag:ccmux host into one lens surface, own the peers bus + dev registrar + push (requires -tsnet)")
	flag.Parse()

	if *hubEnabled && !*tsnetEnabled {
		log.Fatal("--hub requires --tsnet (the hub discovers member hosts over the tailnet)")
	}

	if err := os.MkdirAll(runtimeDir(), 0o700); err != nil {
		log.Fatalf("mkdir runtime dir: %v", err)
	}
	cfgPath := filepath.Join(runtimeDir(), "tmux.conf")
	// The copy bindings pipe through a daemon-written helper (token + loopback
	// URL baked in). A minting failure disables the pipe, never the daemon:
	// the placeholder becomes `true` so the bindings still copy locally.
	clipScript, clipToken, clipErr := setupClipboardPipe(runtimeDir(), loopbackURL(*addr))
	if clipErr != nil {
		log.Printf("clipboard pipe disabled: %v", clipErr)
		clipScript = "true"
	}
	if err := os.WriteFile(cfgPath, []byte(renderTmuxConf(config.TmuxConf, clipScript)), 0o644); err != nil {
		log.Fatalf("write tmux config: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(*dbPath), 0o700); err != nil {
		log.Fatalf("mkdir db dir: %v", err)
	}
	st, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("open registry: %v", err)
	}
	defer st.Close()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	srv := &tmux.Server{Socket: *socket, ConfigPath: cfgPath}
	mgr := manager.New(ctx, srv, st)
	mgr.LocalURL = loopbackURL(*addr)
	// Where the LLM proxy runs (its own service on Linux, llmproxyunit.go),
	// decided before anything can make a pane: a pane's ANTHROPIC_BASE_URL is
	// stamped once and names it.
	proxy := planProxyFor(mgr, *proxyUnit, *proxyAddr, *addr, *dbPath)
	mgr.HooksSocket = *hooksSock // hosted panes hit THIS path, not the app's
	// Harness registry: named ways of working (claude built in, more via
	// settings). It is the single source of what a pane runs; the migration
	// folds the retired default-startup-command and raw-command folder rules
	// into it. Loud-not-fatal: a failed conversion leaves the legacy keys, so
	// the next start retries.
	mgr.Harnesses = harness.New(st)
	if err := mgr.Harnesses.MigrateLegacyStartupSettings(); err != nil {
		log.Printf("harness: migrating legacy startup settings failed (will retry next start): %v", err)
	}

	// Built-in peers bus: pane env gets the bearer token (must be wired before
	// any pane is created), pane-less sessions discover url+token via the info
	// file. Non-fatal — the daemon serves terminals even if the bus can't come up.
	var peersSvc *peers.Service
	if secret, err := peers.LoadOrCreateSecret(filepath.Join(configDir(), "peers-secret")); err != nil {
		log.Printf("peers bus disabled: %v", err)
	} else {
		peersSvc = peers.NewService(st, mgr, secret)
		mgr.ExtraPaneEnv = peersSvc.PaneEnv
		// Claude Code's session hooks are the bus's only proof that a pane holds
		// a session that will read a message, rather than a claude process with
		// the MCP server merely loaded.
		mgr.SessionSink = peersSvc.NoteSession
		mgr.SessionLiveFn = peersSvc.PaneHasLiveSession
		mgr.OpenTasksForPane = peersSvc.OpenTaskCountForPane // agents that owe a delegator work are never put to sleep
		peersSvc.RunnerPane = runnerPaneForBus(mgr)          // a runner session's peer is named and kept present by the daemon
		peersSvc.Start(ctx)
	}

	mgr.StartReconciler() // retries attach; a cooled workspace must not stay dark
	if err := mgr.Start(); err != nil {
		log.Fatalf("manager start: %v", err)
	}
	// One-shot v1→v2: retired per-login view rows become shared windows. A
	// failure is loud, not fatal — the daemon still serves; unmigrated rows
	// just stay invisible until the next start retries.
	if err := mgr.MigrateViewsToWindows(); err != nil {
		log.Printf("windows: migrating view rows failed (will retry next start): %v", err)
	}
	// Runner sessions' panes, before the hooks socket opens below: a hook
	// naming one must find it rather than fall back to the folder.
	loadRunnerPanes(mgr)
	// Daemon-side git dashboard (branch/ahead-behind/changed files) for every
	// live workspace — lenses render it; they can't read the daemon's repos.
	mgr.StartGitStatus(5 * time.Second)
	mgr.StartListenerScan(2 * time.Second)
	// Panes still on an older Claude Code than the one installed restart
	// after an hour idle (manager/autorestart.go).
	mgr.StartAutoRestart(time.Minute, claudeLauncherLink())
	removeComposeOverrides()

	// Built before the hooks listener: NewServer wires mgr.Watched, which
	// ApplyAttention reads on every hook, and a hook can land the moment the
	// socket is up.
	apiSrv := api.NewServer(mgr)

	// Claude Code hooks → attention fan-out. The daemon owns a DISTINCT socket
	// (default <runtimeDir>/hooks.sock) from the native app's /tmp/ccmux-hooks.sock,
	// and injects its path into hosted panes as CCMUX_HOOKS_SOCK — so hosted hooks
	// reach the daemon even when the app is running (no more last-binder-steals).
	// Still non-fatal if the socket is somehow taken; the daemon serves regardless.
	if hl, err := hooks.Listen(*hooksSock, mgr); err != nil {
		log.Printf("hooks listener disabled: %v", err)
	} else {
		defer hl.Close()
		// Panes created before this socket last moved still address the old path
		// (pane env is stamped once, tmux sessions outlive the daemon). The
		// pointer is how their hooks find the live one — see hooks.WritePointer.
		if err := hooks.WritePointer(filepath.Join(configDir(), "hooks-socket"), *hooksSock); err != nil {
			log.Printf("hooks socket pointer write failed (panes with a stale CCMUX_HOOKS_SOCK stay mute): %v", err)
		}
		log.Printf("hooks listening on %s", *hooksSock)
	}

	apiSrv.SetProjectsRoot(*projectsRoot)
	// LLM routing proxy: every pane's ANTHROPIC_BASE_URL points at
	// /llm/pane/<id> on the proxy (stamped in claudeEnv); accounts and the
	// route live in the settings table, resolved per request. The proxy is
	// its own service where it can be (proxy.wire); this daemon keeps the
	// settings side either way, and is the only one that writes them. The manager
	// holds the route setter too: harness starts that require a specific
	// account kind (codex) point their pane at it before the command types.
	llmSvc := llmproxy.New(st)
	apiSrv.SetLLMProxy(llmSvc)
	proxy.wire(ctx, llmSvc, apiSrv)
	mgr.PaneLLMRoute = llmSvc.SetPaneRoute
	mgr.ProxyHoldsAuth = func(paneID, harnessName string) bool {
		return proxyHoldsAuth(llmSvc, mgr.Harnesses, paneID, harnessName)
	}
	stopSidecars := wireSidecars(ctx, proxy, llmSvc, apiSrv, mgr)
	defer stopSidecars() // waits for the children: the unit's KillMode=process would not reap them
	agent.DefaultModel = *agentsModel
	agentStore := agent.NewStore(*agentsDir)
	agentStore.AskNPMForLatestSDK() // the lenses' "agents on X, latest Y"
	apiSrv.SetAgents(agentStore, *agentsMax)
	// Wired before wireRunners: the startup thread-to-coworker migration may
	// file to-dos for preserved worktrees before sessions start.
	apiSrv.SetTodos(st)
	apiSrv.SetRepoDocs(st)
	apiSrv.SetRepoSandbox(st)
	tunnelMgr := wireTunnels(ctx, st, apiSrv)
	defer tunnelMgr.StopAll()
	jobWires := wireRunners(ctx, runnerWiring{st: st, agents: agentStore, api: apiSrv, mgr: mgr, peers: peersSvc, llm: llmSvc, prefix: *runnerPrefix, shim: *peersShimPath, codexAcp: *codexAcpPath, worktrees: *worktreesDir, jobPrefix: *jobPrefix, devPrefix: *devUnitPrefix, refreshHour: *refreshHour, chromePoolURL: *chromePoolURL, tunnels: tunnelMgr})
	// Repo sessions write their own shared/<repo>/ folder without asking;
	// joins after this are granted as they happen (window notices).
	go apiSrv.GrantSharedFolders()
	mgr.StartAgentLifecycle(ctx, 30*time.Second)
	// Timed prompts: a run missed by more than six hours (daemon down, agent
	// busy the whole time) skips to its next slot rather than firing late.
	apiSrv.SetSchedules(st, 6*time.Hour)
	apiSrv.SetTasks(st)
	apiSrv.SetKeys(st)
	// Saved site logins: chrome-pool's key is a file of the daemon's own
	// config folder, which the walls hide. No file: logins are off and say
	// why. A scratch daemon has its own folder, so it has none.
	apiSrv.SetLogins(st, &logins.Pool{URL: *chromePoolURL, KeyFile: filepath.Join(configDir(), "chrome-pool.key")})
	apiSrv.StartLoginChecks(ctx)
	// Each repo's "owns" line for the bus: Haiku's summary of its
	// CLAUDE.md and README, on the subscription accounts.
	apiSrv.SetOwns(repoowns.New(st, llmSvc.Complete), st)
	// A repo or agent joining or leaving a window is told to the others there.
	mgr.OnMembershipChange = apiSrv.WindowNotice
	apiSrv.StartScheduler(ctx, 30*time.Second)
	startSDKUpdate(ctx, agentStore, *sdkUpdateEvery)
	startMemoryTidy(ctx, memoryTidyDeps{
		st:        st,
		mgr:       mgr,
		srv:       apiSrv,
		sb:        jobWires.sb,
		hour:      *memoryTidyHour,
		model:     *memoryTidyModel,
		proxyBase: proxyBaseURL(mgr.LLMProxyURL, mgr.LocalURL),
		holdsAuth: func() bool {
			return proxyHoldsAuth(llmSvc, nil, memoryTidyPaneID, "")
		},
	})
	apiSrv.SetClipboardToken(clipToken) // "" (mint failure) keeps the endpoint 503
	// The token a caller on this machine must show (apitoken.go). Fatal when
	// it cannot be made: without it the API is open to every local process,
	// and a daemon must not come up that way and say nothing.
	armAPIToken(apiSrv, loopbackURL(*addr))
	if peersSvc != nil {
		apiSrv.EnablePeers(peersSvc)
		registerRunnerPeers(mgr, peersSvc) // after the bus has its inbox hook, so what waits is handed over
		infoPath := filepath.Join(configDir(), "peers.json")
		if err := peers.WriteDaemonInfo(infoPath, loopbackURL(*addr), peersSvc.PanelessToken()); err != nil {
			log.Printf("peers daemon-info write failed (pane-less sessions won't connect): %v", err)
		} else {
			log.Printf("peers bus enabled (pane-less info %s)", infoPath)
		}
	}
	// The task queue's runner: starts filed tasks in their own worktrees.
	// After EnablePeers: it takes the bus when it starts, to tell a worker
	// its merge failed (taskHost.TellWorker).
	apiSrv.SetTaskLocksDir(jobLocksDir())
	apiSrv.StartTaskRunner(ctx, 15*time.Second, *taskSlots, *worktreesDir, jobWires.forQueue(), jobWires.off)
	startPluginPrune(ctx, *worktreesDir) // Claude Code's records of worktrees the tidy-ups removed
	// The job loop, last: its first look settles what ended while the daemon
	// was down. That stands helpers down and restarts a lead through the
	// supervisor, sends a failed task back to its worker over the bus, and
	// saves task rows through the runner made just above.
	startSweep(ctx, jobWires, apiSrv, mgr, *worktreesDir) // before wireJobs: it gives the sweep's jobs their handler
	wireJobs(ctx, jobWires, apiSrv.TaskJobHandlers())

	// Bring the tailnet node up FIRST (if enabled): hub mode must be set before
	// Handler() builds its routes (hub routes register conditionally) and before
	// push wires its notifier (the hub picks the federated variant).
	var ts *tsnet.Server
	var lc *local.Client
	ownsDNS := func() bool { return true }
	if *tsnetEnabled {
		var err error
		ts, lc, ownsDNS, err = setupTailnetNode(ctx, mgr, apiSrv, *tsnetHostname, *tsnetDir, *hubEnabled, peersSvc)
		if err != nil {
			log.Fatalf("tsnet: %v", err)
		}
		defer ts.Close()
	}
	apiSrv.SetPasskeys(st, httpsSite(ts))
	defer startPublicShares(ctx, st, mgr, apiSrv, ts)()

	// Web push: generate + persist a VAPID keypair on first run, then wire the
	// push endpoints + attention notifier. Non-fatal — the daemon still serves
	// terminals if push can't initialize.
	if keys, err := push.LoadOrCreateKeys(*vapidPath); err != nil {
		log.Printf("web push disabled: %v", err)
	} else {
		apiSrv.EnablePush(ctx, push.NewSender(keys, *pushSubject), st)
		log.Printf("web push enabled (vapid %s)", *vapidPath)
	}

	handler := apiSrv.Handler()

	// Serve the tailnet node's HTTPS :443 now that the handler is built. Dev
	// hostnames ride the same listener: the devhost server wraps the handler (Host
	// dispatch) and TLS config (SNI dispatch). The loopback listener below gets the
	// same dispatch (harmless, testable).
	if *tsnetEnabled {
		dh, err := serveTailnetHTTPS(ctx, ts, lc, mgr, apiSrv, handler, *tsnetHostname, ownsDNS)
		if err != nil {
			log.Fatalf("tsnet serve: %v", err)
		}
		handler = dh.Handler(handler)
	}

	httpSrv := &http.Server{Addr: *addr, Handler: handler}
	go func() {
		<-ctx.Done()
		shutCtx, c := context.WithTimeout(context.Background(), 3e9)
		defer c()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	log.Printf("ccmuxd loopback listening on http://%s (tmux -L %s, db %s)", *addr, *socket, *dbPath)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http: %v", err)
	}
	log.Print("ccmuxd stopped")
}

// serveTailnet brings the daemon up as its own tailnet node, swaps the API's
// identity backend to the node's in-process WhoIs, wires the devhost server,
// and serves over HTTPS on the node's :443 (background). TLS certs dispatch by
// SNI — dev-domain names get the certmagic wildcard, the node's own name its
// ts.net cert — and requests dispatch by Host. The auth key comes from
// TS_AUTHKEY (or prior persisted state in dir); first unauthenticated run logs
// a login URL.
// setupTailnetNode brings the daemon up as its own tailnet node, swaps the API's
// identity backend to the node's in-process WhoIs, and enables the hub role (or
// host-side peers federation). This runs BEFORE the HTTP handler is built, so
// hub-conditional routes register and push picks the federated notifier. The auth
// key comes from TS_AUTHKEY (or prior persisted state in dir); a first
// unauthenticated run logs a login URL.
// The third return is the devhost DNS-ownership predicate — see devhost.NewServer.
func setupTailnetNode(ctx context.Context, mgr *manager.Manager, apiSrv *api.Server, hostname, dir string, hubEnabled bool, peersSvc *peers.Service) (*tsnet.Server, *local.Client, func() bool, error) {
	ts := &tsnet.Server{Hostname: hostname, Dir: dir, UserLogf: log.Printf}
	if _, err := ts.Up(ctx); err != nil {
		return nil, nil, nil, fmt.Errorf("node up: %w", err)
	}
	lc, err := ts.LocalClient()
	if err != nil {
		ts.Close()
		return nil, nil, nil, fmt.Errorf("local client: %w", err)
	}
	apiSrv.SetIdentityResolver(tailnet.NewLocalResolver(lc))

	// Hub role: aggregate every tag:ccmux member host. Non-fatal — if the node
	// status isn't ready we log and serve host-only.
	if hubEnabled {
		if err := enableHub(ctx, ts, lc, mgr, apiSrv, peersSvc); err != nil {
			log.Printf("hub mode disabled: %v", err)
		}
	} else {
		hubURL := startHubDiscovery(ctx, lc)
		apiSrv.SetHubURL(func() string { return *hubURL.Load() })
		enableHostFederation(ts, hubURL, apiSrv, mgr.LocalURL, peersSvc)
	}
	return ts, lc, dnsOwnership(ctx, lc, hubEnabled), nil
}

// dnsOwnership builds devhost's DNS-ownership predicate over the live tailnet
// status. hub.DevDNSOwner holds the rule; this wrapper supplies the status and
// logs what it decided.
//
// Read live on each call rather than cached at boot: the answer changes while
// the daemon runs, as a hub joins or leaves the tailnet. The read is a local
// socket round-trip, but it happens inside devhost's reconcile lock, hence the
// timeout — a wedged tailscaled must not hold that lock open.
func dnsOwnership(ctx context.Context, lc *local.Client, hubRole bool) func() bool {
	lastReason := ""
	return func() bool {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		st, err := lc.Status(ctx)
		if err != nil || st.Self == nil {
			// Can't tell who the hub is. The safe answer for a record shared by
			// the whole fleet is to leave it alone; the next reconcile retries.
			cause := "the status has no self node"
			if err != nil {
				cause = err.Error()
			}
			log.Printf("devhost: not claiming the dev DNS record this cycle — tailnet status unreadable: %s", cause)
			return false
		}
		owns, reason := hub.DevDNSOwner(st, firstLabel(st.Self.DNSName), hubRole)
		if reason != "" && reason != lastReason {
			log.Printf("devhost: dev DNS record: %s", reason)
		}
		lastReason = reason
		return owns
	}
}

// serveTailnetHTTPS serves the built handler over the node's :443 with a
// tailnet-issued cert, wiring the devhost server (SNI + Host dispatch for dev
// hostnames). Returns the devhost server so the loopback listener gets the same
// dispatch.
func serveTailnetHTTPS(ctx context.Context, ts *tsnet.Server, lc *local.Client, mgr *manager.Manager, apiSrv *api.Server, handler http.Handler, hostname string, ownsDNS func() bool) (*devhost.Server, error) {
	ip4, _ := ts.TailscaleIPs()
	dh := devhost.NewServer(ctx, mgr, devhostDir(), tsSuffix(ts, hostname), ip4, ownsDNS)
	mgr.OnDevhostChange = dh.Refresh
	apiSrv.SetDevhostStatus(dh.CertStatus)
	dh.Refresh()
	dh.StartProbe(5 * time.Second)
	dh.StartDNSHeal(devhost.DNSReassertInterval)

	rawLn, err := ts.Listen("tcp", ":443")
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	// lc.GetCertificate fails unless HTTPS certs are enabled in the tailnet
	// admin console — same requirement the old ListenTLS carried.
	ln := tls.NewListener(rawLn, dh.TLSConfig(lc.GetCertificate))
	log.Printf("tsnet node up: %s (ip %s), https on the tailnet, cert domains %v", hostname, ip4, ts.CertDomains())
	// In hub mode, WrapDevhost routes a dev-hostname owned by another host to it
	// before local devhost dispatch (no-op off the hub).
	served := apiSrv.WrapDevhost(dh.Handler(handler))
	go func() {
		if err := http.Serve(ln, served); err != nil && err != http.ErrServerClosed {
			log.Printf("tsnet serve stopped: %v", err)
		}
	}()
	return dh, nil
}

// enableHub wires the hub-role services onto the API server: a member registry
// discovered from the tailnet (tag:ccmux peers + self), a workspace aggregator
// over a shared tailnet-dialing transport, and the periodic health probe. selfID
// is the hub node's MagicDNS label, read from its own tailnet status.
func enableHub(ctx context.Context, ts *tsnet.Server, lc *local.Client, mgr *manager.Manager, apiSrv *api.Server, peersSvc *peers.Service) error {
	st, err := lc.Status(ctx)
	if err != nil {
		return fmt.Errorf("node status: %w", err)
	}
	if st.Self == nil || st.Self.DNSName == "" {
		return fmt.Errorf("node has no MagicDNS name yet")
	}
	selfID := firstLabel(st.Self.DNSName)

	transport := &http.Transport{DialContext: ts.Dial}
	probeClient := &http.Client{Transport: transport}
	reg := hub.NewRegistry(selfID, hub.DefaultFloor,
		hub.TailnetDiscoverer(ctx, lc),
		hub.HTTPProber(probeClient, 3*time.Second),
		func() int64 { return time.Now().UnixMilli() },
	)
	client := hub.NewClient(transport)
	agg := hub.NewAggregator(selfID, reg, mgr, client.Workspaces)
	// The peers pane→group index follows the SHARED window membership (v2),
	// not the frozen legacy group the member fetch carries. One snapshot per
	// aggregation pass; the closure must not touch the store.
	agg.SetGroupResolver(func() func(hostID, wsID, legacy string) string {
		resolve := mgr.SharedGroupResolver()
		return func(_, wsID, legacy string) string {
			return resolve(wsID, legacy)
		}
	})
	reg.StartProbe(ctx, 5*time.Second)
	agg.StartRefresh(ctx, 5*time.Second) // keep the pane→group/host indexes fresh for peers

	// Peers federation (hub-side): resolve a remote pane's window group across all
	// hosts and stamp its owning-host label. Cached-map reads only — no I/O under
	// the bus lock. The remote-connection auth relaxation + host env redirect that
	// actually route cross-host panes here are the live-test-gated follow-up.
	if peersSvc != nil {
		peersSvc.EnableFederation(agg.GroupForPane, agg.Owner, reg.HostForIP)
	}

	// WebSocket dialer for the event firehose fan-in — same tailnet dial as the
	// REST transport so wss://<host>.ts.net/v1/events resolves and validates.
	wsDialer := &websocket.Dialer{NetDialContext: ts.Dial, HandshakeTimeout: 10 * time.Second}
	wsDial := func(dctx context.Context, urlStr string) (*websocket.Conn, error) {
		conn, _, err := wsDialer.DialContext(dctx, urlStr, nil)
		return conn, err
	}

	apiSrv.EnableHub(ctx, reg, agg, client, selfID, wsDial)
	log.Printf("hub mode: self=%s, discovering %s peers", selfID, hub.CcmuxTag)
	return nil
}

// startHubDiscovery watches the tailnet for the tag:ccmux-hub node and keeps
// its base URL in the returned pointer ("" until one is found). Runs for the
// lifetime of ctx; consumed by the peers-bus federation AND GET /v1/hub (lens
// retargeting), which is why it lives outside enableHostFederation.
func startHubDiscovery(ctx context.Context, lc *local.Client) *atomic.Pointer[string] {
	hubURL := &atomic.Pointer[string]{}
	empty := ""
	hubURL.Store(&empty)
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			if st, err := lc.Status(ctx); err == nil && st.Self != nil {
				if u := hub.DiscoverHub(ctx, lc, firstLabel(st.Self.DNSName)); u != "" && u != *hubURL.Load() {
					hubURL.Store(&u)
					log.Printf("federating to hub %s", u)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return hubURL
}

// enableHostFederation lets a non-hub host's Claude panes join the hub's peers
// bus (discovered via tag:ccmux-hub) so they can see and message peers on other
// hosts. It answers POST /v1/peers/bus — a question each thin client asks its
// OWN daemon on startup and on every reconnect — rather than writing the hub
// into pane environment.
//
// That used to be an ExtraPaneEnv override injecting CCMUX_PEERS_URL, and it
// was wrong in a way that took weeks to show: pane env is stamped once at
// session creation, tmux sessions deliberately outlive daemon restarts and
// upgrades, so every pane created before a hub existed stayed on its local bus
// for its entire life. The tag was already live; only its delivery was frozen.
// Resolving per request keeps CCMUX_DAEMON_URL local (on-host hooks must reach
// this host) and needs no new pane variable at all.
//
// No secret is distributed: the hub mints each pane's token on demand. Any
// failure returns the empty answer, which means "stay on your local bus" — so a
// single-host or no-hub node behaves exactly as before.
//
// The bus a pane is sent to is this daemon's own loopback relay, NOT the hub's
// tailnet address. A pane process does not share the daemon's tailnet identity —
// with tsnet they are two different nodes — and the hub admits a remote pane only
// from a member IP, so panes dialing the hub directly were rejected on every
// register. See internal/api/hubbus.go.
func enableHostFederation(ts *tsnet.Server, hubURL *atomic.Pointer[string], apiSrv *api.Server, localURL string, peersSvc *peers.Service) {
	// One tailnet transport, two users: the mint call (bounded, request/response)
	// and the relay (unbounded, holds a WebSocket open). The timeout belongs on
	// the client, never the transport — on the transport it would cut the bus
	// socket every 3 seconds.
	transport := &http.Transport{DialContext: ts.Dial}
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	relayURL := busRelayURL(localURL)
	if relayURL == "" {
		log.Printf("peers: no loopback base URL — panes will be sent to the hub directly, which only works where the pane process shares this daemon's tailnet identity")
	}
	hostCred := &hubHostCredential{client: client, hubURL: hubURL}
	localPaneless := ""
	if peersSvc != nil {
		localPaneless = peersSvc.PanelessToken()
	}
	resolver := &busResolve{
		client: client, hubURL: hubURL, cred: hostCred,
		relayURL: relayURL, localPaneless: localPaneless,
	}
	apiSrv.SetHubBus(hubURLReader(hubURL), transport, upstreamTranslator(localPaneless, hostCred))
	apiSrv.SetBusResolver(resolver.Resolve)
	apiSrv.SetLocalGroupsForwarder(
		newLocalGroupsForwarder(client, hubURLReader(hubURL), hostCred).Submit)
	log.Printf("peers: host federation armed (discovering %s, bus relay %s)", hub.HubTag, orNone(relayURL))
}

// hubHostCredential caches the hub's pane-less registration token. It is fetched
// rather than derived because the secret it comes from never leaves the hub, and
// re-fetched on a TTL so a hub whose secret was rotated recovers on its own
// instead of leaving every pane-less session 401ing until a daemon restart.
type hubHostCredential struct {
	client *http.Client
	hubURL *atomic.Pointer[string]

	mu      sync.Mutex
	token_  string
	source  string
	fetched time.Time
}

const hostCredentialTTL = 5 * time.Minute

func (c *hubHostCredential) fetch() (string, error) {
	u := *c.hubURL.Load()
	if u == "" {
		return "", fmt.Errorf("no hub discovered")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token_ != "" && c.source == u && time.Since(c.fetched) < hostCredentialTTL {
		return c.token_, nil
	}
	tok, err := fetchHubHostToken(c.client, u)
	if err != nil {
		// Keep serving a cached token from the SAME hub: a blip must not knock
		// every pane-less session off the bus when the credential still works.
		if c.token_ != "" && c.source == u {
			return c.token_, nil
		}
		return "", err
	}
	c.token_, c.source, c.fetched = tok, u, time.Now()
	return tok, nil
}

// fetchHubHostToken asks the hub for the credential its pane-less peers register
// with (POST /v1/peers/host-token).
func fetchHubHostToken(client *http.Client, hubURL string) (string, error) {
	req, err := http.NewRequest(http.MethodPost, hubURL+"/v1/peers/host-token", bytes.NewReader([]byte("{}")))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("host-token HTTP %d", resp.StatusCode)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", fmt.Errorf("hub returned an empty host token")
	}
	return out.Token, nil
}

// busRelayURL is the loopback bus base a pane is handed: this daemon's address
// plus the relay prefix. Empty when there is no dialable loopback base, which is
// the only case where handing out the hub directly is still the better answer —
// a relative URL would be no answer at all.
func busRelayURL(localURL string) string {
	if localURL == "" {
		return ""
	}
	return strings.TrimRight(localURL, "/") + api.HubBusPrefix
}

func orNone(s string) string {
	if s == "" {
		return "(none — direct)"
	}
	return s
}

// mintHubPaneToken asks the hub to mint a pane's bus token (POST /v1/peers/pane-token).
func mintHubPaneToken(client *http.Client, hubURL, paneID string) (string, error) {
	body, _ := json.Marshal(map[string]string{"pane_id": paneID})
	req, err := http.NewRequest(http.MethodPost, hubURL+"/v1/peers/pane-token", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("mint HTTP %d", resp.StatusCode)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", fmt.Errorf("hub returned empty token")
	}
	return out.Token, nil
}

// httpsSite is the address passkeys belong to: the node's own https name.
// The lens's name under the dev domain is another address, and not one
// passkeys take. Without a tailnet node, or https in its tailnet, there is
// none.
func httpsSite(ts *tsnet.Server) func() passkeys.Site {
	return func() passkeys.Site {
		if ts == nil {
			return passkeys.Site{}
		}
		return siteOf(ts.CertDomains())
	}
}

// siteOf is the site of the names a node may serve https under, its own
// first.
func siteOf(names []string) passkeys.Site {
	if len(names) == 0 {
		return passkeys.Site{}
	}
	return passkeys.HTTPS(strings.ToLower(strings.TrimSuffix(names[0], ".")))
}

// firstLabel returns the first DNS label of a MagicDNS FQDN (trailing-dot safe).
func firstLabel(dnsName string) string {
	name := strings.TrimSuffix(dnsName, ".")
	if i := strings.IndexByte(name, '.'); i >= 0 {
		return name[:i]
	}
	return name
}

// tsSuffix derives the tailnet's MagicDNS suffix (e.g. tailb9053d.ts.net) from
// the node's cert domain, for fallback-mode URLs.
func tsSuffix(ts *tsnet.Server, hostname string) string {
	for _, d := range ts.CertDomains() {
		if s, ok := strings.CutPrefix(d, hostname+"."); ok {
			return s
		}
	}
	return "ts.net" // unreachable in practice; keeps URLs recognizably wrong, not empty
}

// claudeLauncherLink is the native installer's launcher: an update lands
// under ~/.local/share/claude/versions and moves this link. "" without a home
// directory, which leaves the auto restart logging that it is off.
func claudeLauncherLink() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".local", "bin", "claude")
}

// loopbackURL turns a listen address into a base URL an on-host hook can reach.
// A wildcard/empty host (0.0.0.0, ::, "") isn't dialable as a client, so it maps
// to 127.0.0.1; a concrete host is kept as-is.
func loopbackURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// defaultDBPath returns ~/Library/Application Support/ccmuxd/ccmuxd.db (or the
// XDG/OS equivalent on the future Linux host).
func defaultDBPath() string { return filepath.Join(configDir(), "ccmuxd.db") }

// defaultVAPIDPath returns the VAPID keypair path beside the registry.
func defaultVAPIDPath() string { return filepath.Join(configDir(), "vapid.json") }

// defaultTsnetDir returns the tsnet node's state directory beside the registry.
func defaultTsnetDir() string { return filepath.Join(configDir(), "tsnet") }

// devhostDir is the devhost server's state dir (certmagic storage, fallback
// tsnet node state).
func devhostDir() string { return filepath.Join(configDir(), "devhost") }

// removeComposeOverrides deletes the compose port-override files the
// allocation model wrote under devhost/compose. Nothing writes or reads them
// any more, but a pane opened before the upgrade still carries COMPOSE_FILE
// pointing at one, and a survivor would keep remapping that pane's compose
// ports onto 21xxx while the hostname routes to the app's real port.
// Deletable once no such pane can exist.
func removeComposeOverrides() {
	dir := filepath.Join(devhostDir(), "compose")
	if _, err := os.Stat(dir); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("compose overrides at %s not checked (%v) — panes opened before this upgrade may keep old port mappings until restarted", dir, err)
		}
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		log.Printf("compose overrides at %s not removed (%v) — panes opened before this upgrade may keep old port mappings until restarted", dir, err)
		return
	}
	log.Printf("removed retired compose port overrides at %s — panes opened before this upgrade carry a COMPOSE_FILE that no longer exists; restart them before `docker compose up`", dir)
}

// runtimeDir is the per-user home of the daemon's runtime artifacts (tmux
// config, hooks socket). Fixed names in the shared /tmp made the daemon
// single-user per MACHINE: /tmp's sticky bit stops user B replacing user A's
// leftover file, so a second user's daemon crash-looped on "permission
// denied" — seen live migrating a host between accounts. XDG_RUNTIME_DIR is
// the per-user answer where systemd provides it; macOS's TempDir is already
// per-user, and the uid suffix keeps the invariant explicit either way.
func runtimeDir() string {
	if root := scratchRoot(); root != "" {
		return filepath.Join(root, "run")
	}
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "ccmuxd")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("ccmuxd-%d", os.Getuid()))
}

// scratchRoot is CCMUXD_ROOT: one folder a second daemon on this host (a
// test's, a scratch one) keeps ALL of its own files under: its config
// folder (the registry, peers.json, the peers secret), its runtime folder
// (tmux.conf, the clipboard helper, the hooks and session sockets) and its
// sessions' state. Without it those are the user's own folders, which the
// live daemon is using: a second daemon there rewrites the live one's
// tmux.conf, clipboard token and peers.json. The XDG variables could move
// them too, but a session inherits those, and Claude Code reads them.
func scratchRoot() string { return os.Getenv("CCMUXD_ROOT") }

// defaultProjectsRoot is the daemon user's home — a server deployment narrows it
// with -projects-root (e.g. /srv/projects).
func defaultProjectsRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

// defaultAgentsDir is ~/.ccmux/agents: user content like projects, not
// daemon state like configDir — a base agent is files a human edits.
func defaultAgentsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "ccmux-agents")
	}
	return filepath.Join(home, ".ccmux", "agents")
}

// defaultWorktreesDir is ~/.ccmux/worktrees: the task queue's worktrees are
// work a human reads and merges, so they sit with the other user content.
func defaultWorktreesDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "ccmux-worktrees")
	}
	return filepath.Join(home, ".ccmux", "worktrees")
}

func resolveHarnessRules(reg llmserve.Registry, paneID, harnessName string) (kinds, order []string, known, ok bool) {
	if harnessName == "" {
		return nil, nil, false, true
	}
	if reg == nil {
		log.Printf("llm: pane %s: harness registry unavailable for %q auth check; failing closed", paneID, harnessName)
		return nil, nil, false, false
	}
	h, err := reg.Resolve(harnessName)
	if err != nil {
		if strings.Contains(err.Error(), "unknown harness") {
			return nil, nil, false, true
		}
		log.Printf("llm: pane %s: harness %q unreadable for auth check: %v", paneID, harnessName, err)
		return nil, nil, false, false
	}
	return h.AccountKinds, h.AccountOrder, true, true
}

// proxyHoldsAuth reports whether every account in paneID's resolved LLM pool
// holds its own key, so the proxy always replaces Authorization upstream.
// harnessName is passed directly because new tmux panes stamp their env
// before the pane row is saved. Returns false on pass-through pools, mixed
// pools, or read errors so a placeholder token is never handed to a pane
// that could hit a keyless upstream.
func proxyHoldsAuth(svc *llmproxy.Service, reg llmserve.Registry, paneID, harnessName string) bool {
	kinds, order, known, ok := resolveHarnessRules(reg, paneID, harnessName)
	if !ok {
		return false
	}
	allKeyed, err := svc.PoolAllKeyed(paneID, kinds, order, known)
	if err != nil {
		log.Printf("llm: could not resolve pool for pane %s auth check: %v", paneID, err)
		return false
	}
	return allKeyed
}

// proxyHoldsAuthForRoute evaluates proxyHoldsAuth against a prospective target
// pane route without mutating llm_pane_routes, so BuildSpec stamps or strips
// ProxyOAuthPlaceholder accurately before syncPaneRoute commits the route.
func proxyHoldsAuthForRoute(svc *llmproxy.Service, reg llmserve.Registry, paneID, harnessName, route string) bool {
	kinds, order, known, ok := resolveHarnessRules(reg, paneID, harnessName)
	if !ok {
		return false
	}
	allKeyed, err := svc.PoolAllKeyedForRoute(paneID, route, kinds, order, known)
	if err != nil {
		log.Printf("llm: could not resolve pool for pane %s route %q auth check: %v", paneID, route, err)
		return false
	}
	return allKeyed
}

func wireTunnels(ctx context.Context, st *store.SQLite, apiSrv *api.Server) *tunnels.Manager {
	tm := tunnels.New(st)
	apiSrv.SetTunnels(tm)
	if err := tm.StartAuto(ctx); err != nil {
		log.Printf("tunnels: auto-start failed: %v", err)
	}
	return tm
}

func configDir() string {
	if root := scratchRoot(); root != "" {
		return filepath.Join(root, "config")
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "ccmuxd")
}

// selfExecutable is this binary's path, for launch lines that must call it
// back (env-exec); the bare name when the OS cannot say, leaving PATH to
// find it.
func selfExecutable() string {
	if self, err := os.Executable(); err == nil {
		return self
	}
	return "ccmuxd"
}
