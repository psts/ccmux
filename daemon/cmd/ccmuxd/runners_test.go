package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/peers"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
)

// A second daemon on this host keeps every file of its own under CCMUXD_ROOT,
// so it never writes into the folders the live daemon uses.
func TestAScratchDaemonKeepsItsFilesUnderItsRoot(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CCMUXD_ROOT", root)
	for name, dir := range map[string]string{"config": configDir(), "runtime": runtimeDir(), "session state": runnerStateDir()} {
		if !strings.HasPrefix(dir, root+string(os.PathSeparator)) {
			t.Errorf("%s folder %q is outside the root %q", name, dir, root)
		}
	}
	if defaultDBPath() != filepath.Join(root, "config", "ccmuxd.db") {
		t.Errorf("the registry follows the config folder: %s", defaultDBPath())
	}
	t.Setenv("CCMUXD_ROOT", "")
	if strings.HasPrefix(configDir(), root) || strings.HasPrefix(runtimeDir(), root) {
		t.Error("without it the user's own folders are used, as before")
	}
}

func TestTheShimBesideTheDaemonIsTheOneSessionsLoad(t *testing.T) {
	if got := peersShim("/opt/named/ccmux-peers"); got != "/opt/named/ccmux-peers" {
		t.Fatalf("a named shim wins: %q", got)
	}
	beside := filepath.Join(filepath.Dir(selfExecutable()), "ccmux-peers")
	if err := os.WriteFile(beside, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Skipf("cannot write beside the test binary: %v", err)
	}
	t.Cleanup(func() { os.Remove(beside) })
	if got := peersShim(""); got != beside {
		t.Fatalf("the shim built with this daemon: got %q, want %q", got, beside)
	}
}

// What the supervisor's change callback does: the pane follows the row, and
// a session that has not ended is on the bus, asleep included.
func TestASessionsChangeMovesItsPaneAndItsPeer(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tsrv := &tmux.Server{Socket: "ccmux-runners-wiring-test"}
	t.Cleanup(func() { _ = tsrv.KillServer() })
	if err := st.SaveWorkspace(&model.Workspace{ID: "ws", Name: "app", RepoPath: "/r/app", TmuxSession: "ccmux-app-wiring"}); err != nil {
		t.Fatal(err)
	}
	mgr := manager.New(context.Background(), tsrv, st)
	if err := mgr.Start(); err != nil {
		t.Skipf("no tmux to start a manager with: %v", err)
	}
	bus := peers.NewService(st, mgr, []byte("test-secret-test-secret-test-sec"))
	bus.RunnerPane = runnerPaneForBus(mgr)
	bus.RunnerInbox = func(string, string, string, string) error { return nil } // runners on: wireRunners and EnablePeers set both
	changed := sessionChanged(mgr, bus, nil, nil)
	sub, events := mgr.SubscribeEvents()
	defer mgr.UnsubscribeEvents(sub)

	sess := store.RunnerSession{ID: "0a1b2c3d-0000-0000-0000-000000000001", Cwd: "/r/app", Wanted: store.SessionAsleep, PaneID: "run1", WorkspaceID: "ws"}
	changed(sess)
	if ev := <-events; ev.Kind != "sessions-changed" || ev.WorkspaceID != "ws" {
		t.Fatalf("every lens is told the workspace's sessions changed, so a page listing them reads again: %+v", ev)
	}
	if bus.PeerForPane("run1") == "" {
		t.Fatal("an asleep session is on the bus: a message is what wakes it")
	}
	if info, ok := bus.RunnerPane("run1"); !ok || info.Name != "app-s-0a1b2c3d" || info.Repo != "/r/app" || !info.Asleep {
		t.Fatalf("the bus is told its name, its repo and that it sleeps by the manager: %+v %v", info, ok)
	}
	sess.Wanted = store.SessionRunning
	changed(sess)
	if info, _ := bus.RunnerPane("run1"); info.Asleep {
		t.Fatalf("and that it woke: %+v", info)
	}
	sess.Wanted = store.SessionDone
	changed(sess)
	if bus.PeerForPane("run1") != "" {
		t.Fatal("an ended session is not")
	}
	changed(store.RunnerSession{ID: "bare", Wanted: store.SessionRunning}) // no pane: nothing to do, nothing to break
	registerRunnerPeers(mgr, bus)
	loadRunnerPanes(mgr)
}

// The manager's mark on a repo's main session reaches the bus through this
// wiring: a message to the repo's plain name goes to the main session's
// inbox, and never to a thread of the same repo, which answers only to its
// own name.
func TestARepoPlainNameReachesItsMainSessionThroughTheWiring(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	tsrv := &tmux.Server{Socket: "ccmux-runners-main-test"}
	t.Cleanup(func() { _ = tsrv.KillServer() })
	if err := st.SaveWorkspace(&model.Workspace{ID: "ws", Name: "app", RepoPath: "/r/app", TmuxSession: "ccmux-app-main-wiring"}); err != nil {
		t.Fatal(err)
	}
	mgr := manager.New(context.Background(), tsrv, st)
	if err := mgr.Start(); err != nil {
		t.Skipf("no tmux to start a manager with: %v", err)
	}
	bus := peers.NewService(st, mgr, []byte("test-secret-test-secret-test-sec"))
	bus.RunnerPane = runnerPaneForBus(mgr)
	var mu sync.Mutex
	var got []string // "pane|sender" of each prompt handed to a session
	bus.RunnerInbox = func(paneID, _, _, sender string) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, paneID+"|"+sender)
		return nil
	}
	prompts := func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), got...) }
	changed := sessionChanged(mgr, bus, nil, nil)
	// A session outside ccmux in a sibling folder shares the repo's group.
	web := bus.Register(peers.RegisterReq{PID: os.Getpid(), CWD: "/r/web", GitRoot: "/r/web"}).PeerID

	changed(store.RunnerSession{ID: "0a1b2c3d-0000-0000-0000-000000000001", Cwd: "/r/app", Wanted: store.SessionRunning, PaneID: "thr1", WorkspaceID: "ws"})
	if resp := bus.Send(peers.SendReq{FromID: web, ToName: "app", Text: "anyone?"}); resp.OK || !strings.Contains(resp.Error, `Peer "app" not found`) {
		t.Fatalf("with only a thread in the repo, its plain name reaches nobody: %+v", resp)
	}
	changed(store.RunnerSession{ID: "11112222-0000-0000-0000-000000000002", Cwd: "/r/app", Wanted: store.SessionAsleep, PaneID: "main1", WorkspaceID: "ws", Kind: store.SessionLead})
	if info, ok := bus.RunnerPane("main1"); !ok || !info.Main || !info.Asleep || info.Name != "app-s-11112222" {
		t.Fatalf("the bus is told which pane is the repo's main session: %+v %v", info, ok)
	}
	if info, _ := bus.RunnerPane("thr1"); info.Main {
		t.Fatalf("a thread is no main session: %+v", info)
	}
	if resp := bus.Send(peers.SendReq{FromID: web, ToName: "app", Text: "what is the plan?"}); !resp.OK || resp.Spawning {
		t.Fatalf("the plain name reaches the asleep main session: %+v", resp)
	}
	for end := time.Now().Add(10 * time.Second); len(prompts()) == 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // a second hand-over would be on its way by now
	if p := prompts(); len(p) != 1 || p[0] != "main1|web" {
		t.Fatalf("prompts = %v, want the one message in the main session's inbox and none in the thread's", p)
	}
}

// The bus keeps its peers in memory, and an asleep session has no shim to
// register it again: after a daemon restart, rebuilding the panes from their
// rows and registering their peers is all that keeps such a session
// reachable by the message that would wake it.
func TestADaemonRestartPutsSessionsBackOnTheBus(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.SaveWorkspace(&model.Workspace{ID: "ws", Name: "app", RepoPath: "/r/app", TmuxSession: "ccmux-app-restart"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePane(&model.Pane{ID: "tmux1", WorkspaceID: "ws", CWD: "/r/app", Harness: "claude"}); err != nil {
		t.Fatal(err)
	}
	// What the last daemon left: one session asleep, one running, one ended.
	for id, wanted := range map[string]string{"asleep1": store.SessionAsleep, "running1": store.SessionRunning, "ended1": store.SessionDone} {
		row := store.RunnerSession{ID: id, Cwd: "/r/app", Wanted: wanted, PaneID: "pane-" + id, WorkspaceID: "ws", Name: id}
		if err := st.AddRunnerSession(row); err != nil {
			t.Fatal(err)
		}
	}

	// The daemon comes back: a new manager and a new, empty bus.
	tsrv := &tmux.Server{Socket: "ccmux-runners-restart-test"}
	t.Cleanup(func() { _ = tsrv.KillServer() })
	mgr := manager.New(context.Background(), tsrv, st)
	if err := mgr.Start(); err != nil {
		t.Skipf("no tmux to start a manager with: %v", err)
	}
	bus := peers.NewService(st, mgr, []byte("test-secret-test-secret-test-sec"))
	bus.RunnerPane = runnerPaneForBus(mgr)
	bus.RunnerInbox = func(string, string, string, string) error { return nil } // runners on: wireRunners and EnablePeers set both
	if bus.PeerForPane("pane-asleep1") != "" {
		t.Fatal("a bus that just started knows nobody")
	}
	loadRunnerPanes(mgr)
	registerRunnerPeers(mgr, bus)

	for _, id := range []string{"asleep1", "running1"} {
		if bus.PeerForPane("pane-"+id) == "" {
			t.Errorf("session %s is not back on the bus: a message could not reach it, or wake it", id)
		}
	}
	if info, ok := bus.RunnerPane("pane-asleep1"); !ok || info.Name != "asleep1" || !info.Asleep {
		t.Errorf("under the name its row gives it, and known to be asleep: %+v %v", info, ok)
	}
	// What must not get a peer from this: an ended session, and the repo's
	// tmux pane, whose own Claude registers itself or not at all.
	for _, paneID := range []string{"pane-ended1", "tmux1"} {
		if bus.PeerForPane(paneID) != "" {
			t.Errorf("pane %s was given a peer", paneID)
		}
	}
	if got := mgr.ResolvePane("pane-ended1", "/r/app"); got != "" {
		t.Errorf("an ended session's late hook lands on %q, want nowhere", got)
	}
}

// A scratch daemon (CCMUXD_ROOT) runs sessions only under a unit name of
// its own: with the live name it would rewrite the live session template
// with its own binary, and once that binary's folder is gone every new
// session start fails (2026-11-26, a task builder's smoke test). The
// person's daemon keeps the live name.
func TestAScratchDaemonNeverTakesTheLiveSessionTemplate(t *testing.T) {
	cases := []struct {
		flag    string
		given   bool
		scratch string
		want    string
	}{
		{runner.DefaultPrefix, false, "", runner.DefaultPrefix},
		{runner.DefaultPrefix, false, "/run/user/1000/t1", ""},
		{runner.DefaultPrefix, true, "/run/user/1000/t1", ""},
		{"ccmux-session-t1", true, "/run/user/1000/t1", "ccmux-session-t1"},
		{"ccmux-session-t1", true, "", "ccmux-session-t1"},
	}
	for i, c := range cases {
		got, why := runnerPrefix(c.flag, c.given, c.scratch)
		if got != c.want {
			t.Errorf("case %d: prefix %q, want %q (%s)", i, got, c.want, why)
		}
		if got == "" && !strings.Contains(why, "-runner-unit-prefix") {
			t.Errorf("case %d: refusal should name the flag: %q", i, why)
		}
	}
}

func TestSessionLLMRouteSyncAndAccountInfo(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	llm := llmproxy.New(st)
	accs := []llmproxy.Account{
		{Name: "openrouter", Kind: "openai", BaseURL: "https://openrouter.ai/api", APIKey: "sk-or-secret", ManualOnly: true},
		{Name: "sub", Kind: "claude", BaseURL: "https://api.anthropic.com", APIKey: "sk-ant-oat01-a"},
	}
	if err := llm.Apply(&accs, nil); err != nil {
		t.Fatal(err)
	}

	info := llmAccountInfo(llm)
	if meta, ok, err := info("openrouter"); err != nil || !ok || meta.Kind != "openai" || !meta.ManualOnly || !meta.APIKeySet {
		t.Fatalf("llmAccountInfo(openrouter) = %+v, %v, %v", meta, ok, err)
	}
	if _, ok, err := info("missing"); err != nil || ok {
		t.Fatalf("llmAccountInfo(missing) = ok:%v err:%v, want false nil", ok, err)
	}

	// Startup recovery syncs live Claude/OpenCode/Codex sessions (preferring active spec on disk), skips corrupt specs, and clears done ones.
	paths := runner.Paths{State: t.TempDir(), Runtime: t.TempDir()}
	live := store.RunnerSession{ID: "s-live", Cwd: "/tmp", Wanted: store.SessionRunning, PaneID: "p-live", SDK: store.SDKClaude, LLMAccount: "openrouter", CreatedAt: 1, UpdatedAt: 1}
	liveOC := store.RunnerSession{ID: "s-oc", Cwd: "/tmp", Wanted: store.SessionRunning, PaneID: "p-oc", SDK: store.SDKOpenCode, LLMAccount: "openrouter", CreatedAt: 1, UpdatedAt: 1}
	liveCX := store.RunnerSession{ID: "s-cx", Cwd: "/tmp", Wanted: store.SessionRunning, PaneID: "p-cx", SDK: store.SDKCodex, LLMAccount: "openrouter", CreatedAt: 1, UpdatedAt: 1}
	pending := store.RunnerSession{ID: "s-pending", Cwd: "/tmp", Wanted: store.SessionRunning, PaneID: "p-pending", SDK: store.SDKAntigravity, LLMAccount: "", CreatedAt: 2, UpdatedAt: 2}
	corrupt := store.RunnerSession{ID: "s-corrupt", Cwd: "/tmp", Wanted: store.SessionRunning, PaneID: "p-corrupt", SDK: store.SDKClaude, LLMAccount: "openrouter", CreatedAt: 3, UpdatedAt: 3}
	done := store.RunnerSession{ID: "s-done", Cwd: "/tmp", Wanted: store.SessionDone, PaneID: "p-done", SDK: store.SDKClaude, LLMAccount: "openrouter", CreatedAt: 4, UpdatedAt: 4}
	for _, r := range []store.RunnerSession{live, liveOC, liveCX, pending, corrupt, done} {
		if err := st.AddRunnerSession(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := runner.WriteSpec(paths.SpecFile("s-pending"), runner.Spec{Node: "/usr/bin/node", Script: "/bin/claude.mjs", SDK: store.SDKClaude, LLMAccount: "openrouter"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.SpecFile("s-corrupt"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	syncRunnerLLMRoutes(st, llm, paths)
	routes, err := llm.PaneRoutes()
	if err != nil {
		t.Fatal(err)
	}
	if routes["p-live"] != "openrouter" || routes["p-oc"] != "openrouter" || routes["p-cx"] != "openrouter" {
		t.Fatalf("startup sync missed live Claude/OpenCode/Codex session: %v", routes)
	}
	if routes["p-pending"] != "openrouter" {
		t.Fatalf("startup sync should prefer on-disk active spec over pending DB row: %v", routes)
	}
	if _, ok := routes["p-corrupt"]; ok {
		t.Fatalf("corrupt spec must not guess from DB row: %v", routes)
	}
	if _, ok := routes["p-done"]; ok {
		t.Fatalf("done session should not have a pane route: %v", routes)
	}

	// Deleted pinned account fails closed in llmSyncPaneRoute with ErrUnknownAccount without mutating routes.
	if err := llmSyncPaneRoute(llm)("p-live", "deleted-acct"); !errors.Is(err, llmproxy.ErrUnknownAccount) {
		t.Fatalf("llmSyncPaneRoute(deleted) = %v, want ErrUnknownAccount", err)
	}
	routes, _ = llm.PaneRoutes()
	if routes["p-live"] != "openrouter" {
		t.Fatalf("failed llmSyncPaneRoute mutated p-live route: %v", routes)
	}

	// proxyHoldsAuthForRoute with a real harness registry evaluates tier-2 rules without mutating llm_pane_routes.
	reg := harness.New(st)
	if !proxyHoldsAuthForRoute(llm, reg, "p-new", "claude", "openrouter") {
		t.Fatal("proxyHoldsAuthForRoute(openrouter) = false, want true")
	}
	// Harness tier-2 pool for "claude" contains keyed account "sub", so route="" is all-keyed.
	if !proxyHoldsAuthForRoute(llm, reg, "p-live", "claude", "") {
		t.Fatal("proxyHoldsAuthForRoute(tier-2 keyed claude pool) = false, want true")
	}
	// Unknown account fails closed to false.
	if proxyHoldsAuthForRoute(llm, reg, "p-new", "claude", "deleted-acct") {
		t.Fatal("proxyHoldsAuthForRoute(deleted-acct) = true, want false")
	}
	// Adding a keyless anthropic account makes the tier-2 pool mixed (not all keyed).
	accsWithKeyless := append(append([]llmproxy.Account(nil), accs...), llmproxy.Account{Name: "anth-pass", Kind: "anthropic", BaseURL: "https://api.anthropic.com"})
	if err := llm.Apply(&accsWithKeyless, nil); err != nil {
		t.Fatal(err)
	}
	if proxyHoldsAuthForRoute(llm, reg, "p-live", "claude", "") {
		t.Fatal("proxyHoldsAuthForRoute(mixed tier-2 pool) = true, want false")
	}

	// runnerSessionEnv updates CLAUDE_CODE_OAUTH_TOKEN for keyed <-> passthrough transitions,
	// skips non-Claude SDKs, and requires ANTHROPIC_BASE_URL to be present.
	mgr := manager.New(context.Background(), &tmux.Server{Socket: "ccmux-env-test"}, st)
	mgr.Harnesses = reg
	mgr.LocalURL = "http://127.0.0.1:7900"
	mgr.ProxyHoldsAuth = func(paneID, h string) bool { return proxyHoldsAuth(llm, mgr.Harnesses, paneID, h) }
	// Stored route on p-live is openrouter (keyed), target is "" (mixed/passthrough) -> placeholder must be deleted.
	envToPass := runnerSessionEnv(mgr, llm, store.RunnerSession{ID: "s-live", PaneID: "p-live", SDK: store.SDKClaude, LLMAccount: ""})
	if _, has := envToPass["CLAUDE_CODE_OAUTH_TOKEN"]; has {
		t.Fatalf("keyed->passthrough transition leaked CLAUDE_CODE_OAUTH_TOKEN: %v", envToPass)
	}
	// Stored route on p-new is empty (mixed/passthrough), target is openrouter (keyed) -> placeholder must be stamped.
	envToKeyed := runnerSessionEnv(mgr, llm, store.RunnerSession{ID: "s-new", PaneID: "p-new", SDK: store.SDKClaude, LLMAccount: "openrouter"})
	if envToKeyed["CLAUDE_CODE_OAUTH_TOKEN"] != llmproxy.ProxyOAuthPlaceholder {
		t.Fatalf("passthrough->keyed transition missing placeholder: %v", envToKeyed)
	}
	// Non-Claude SDK must not get placeholder stamped via runnerSessionEnv.
	envAgy := runnerSessionEnv(mgr, llm, store.RunnerSession{ID: "s-agy", PaneID: "p-new", SDK: store.SDKAntigravity, LLMAccount: "openrouter"})
	if _, has := envAgy["CLAUDE_CODE_OAUTH_TOKEN"]; has {
		t.Fatalf("non-Claude SDK should not stamp CLAUDE_CODE_OAUTH_TOKEN: %v", envAgy)
	}
	// Without ANTHROPIC_BASE_URL (LocalURL empty), runnerSessionEnv must not stamp CLAUDE_CODE_OAUTH_TOKEN.
	mgr.LocalURL = ""
	envNoProxy := runnerSessionEnv(mgr, llm, store.RunnerSession{ID: "s-noproxy", PaneID: "p-new", SDK: store.SDKClaude, LLMAccount: "openrouter"})
	if _, has := envNoProxy["CLAUDE_CODE_OAUTH_TOKEN"]; has {
		t.Fatalf("without ANTHROPIC_BASE_URL, runnerSessionEnv must not stamp placeholder: %v", envNoProxy)
	}
	routes, _ = llm.PaneRoutes()
	if _, leaked := routes["p-new"]; leaked {
		t.Fatalf("prospective auth checks mutated llm_pane_routes: %v", routes)
	}

	// runnerDoors.Conversations returns nil when agy/opencode/codex binary is absent rather than falling through to Claude.
	doors := runnerDoors(t.TempDir(), "", "", "", paths, nil)
	for _, sdk := range []string{store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex} {
		list, err := doors.Conversations(context.Background(), store.RunnerSession{Cwd: t.TempDir(), SDK: sdk})
		if err != nil || len(list) != 0 {
			t.Fatalf("Conversations(%s) with missing binary = %v, %v; want nil, nil", sdk, list, err)
		}
	}

	// Ending a live session clears its pane route.
	if err := llm.SetPaneRoute("p-live", "openrouter"); err != nil {
		t.Fatal(err)
	}
	live.Wanted = store.SessionDone
	clearEndedSessionLLMRoute(llm, live)
	routes, _ = llm.PaneRoutes()
	if _, ok := routes["p-live"]; ok {
		t.Fatalf("ending session should clear pane route: %v", routes)
	}
}

type errRegistry struct{ err error }

func (e errRegistry) Resolve(string) (harness.Harness, error) { return harness.Harness{}, e.err }

func TestProxyHoldsAuthFailsClosedOnRegistryErrorOrNil(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "auth-failclosed.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	llm := llmproxy.New(st)
	accs := []llmproxy.Account{{Name: "sub", Kind: "claude", APIKey: "sk-ant-oat01-real"}}
	route := "sub"
	if err := llm.Apply(&accs, &route); err != nil {
		t.Fatal(err)
	}

	// Non-empty harnessName with nil registry fails closed (never falls back to tier-3 default).
	if proxyHoldsAuth(llm, nil, "p1", "claude") {
		t.Fatal("proxyHoldsAuth with nil registry and harnessName=claude = true, want false")
	}
	if proxyHoldsAuthForRoute(llm, nil, "p1", "claude", "sub") {
		t.Fatal("proxyHoldsAuthForRoute with nil registry and harnessName=claude = true, want false")
	}

	// Non-unknown-harness store read error fails closed even when default route is keyed.
	readErrReg := errRegistry{err: errors.New("database is locked")}
	if proxyHoldsAuth(llm, readErrReg, "p1", "claude") {
		t.Fatal("proxyHoldsAuth on harness store read error = true, want false")
	}
	if proxyHoldsAuthForRoute(llm, readErrReg, "p1", "claude", "sub") {
		t.Fatal("proxyHoldsAuthForRoute on harness store read error = true, want false")
	}

	// Unknown harness error still falls back to tier-3 (keyed default "sub" -> true).
	unknownReg := errRegistry{err: errors.New(`unknown harness "removed"`)}
	if !proxyHoldsAuth(llm, unknownReg, "p1", "removed") {
		t.Fatal("proxyHoldsAuth on unknown harness with keyed default = false, want true")
	}
	if !proxyHoldsAuthForRoute(llm, unknownReg, "p1", "removed", "sub") {
		t.Fatal("proxyHoldsAuthForRoute on unknown harness with keyed route = false, want true")
	}
}
