package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/api"
	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/jobs"
	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/peers"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/threads"
	"ccmux.dev/ccmuxd/internal/tunnels"
)

// runnerWiring is what wireRunners connects the session supervisor to.
type runnerWiring struct {
	st     *store.SQLite
	agents *agent.Store
	api    *api.Server
	mgr    *manager.Manager
	peers  *peers.Service    // nil when the bus is off
	llm    *llmproxy.Service // nil when the LLM proxy is off
	// prefix names the systemd unit template (-runner-unit-prefix): a scratch
	// daemon passes its own, so it never rewrites the one the live daemon's
	// sessions run under.
	prefix string
	// shim is the bus shim sessions load (-peers-shim); "" finds it.
	shim string
	// codexAcp is the codex-acp binary (-codex-acp); "" finds it.
	codexAcp string
	// worktrees is where a thread member's worktree goes (-worktrees-dir):
	// the task queue's own folder.
	worktrees string
	// jobPrefix names the systemd unit template jobs run under
	// (-job-unit-prefix); "" is the installed daemon's, and a scratch
	// daemon that names none runs no jobs (jobs.go).
	jobPrefix string
	// devPrefix names the systemd unit template the repos' dev servers run
	// under (-dev-unit-prefix); "" is the installed daemon's, and a scratch
	// daemon that names none runs none (devservers.go).
	devPrefix string
	// refreshHour is the local hour from which each night a session that
	// started before it is restarted at its first idle moment, to pick up
	// what was installed since (-session-refresh-hour; runner/refresh.go).
	refreshHour int
	// chromePoolURL is where chrome-pool listens on loopback, bridged into
	// Standard-mode co-workers when configured (never a builder or a helper).
	chromePoolURL string
	// tunnels supervises host-managed SSH port-forwarding tunnels whose local
	// ports are bridged into authorized sandboxed sessions.
	tunnels *tunnels.Manager
}

// wireRunners starts the session-runner supervisor (internal/runner): Claude
// sessions on the Agent SDK, each in its own systemd user service. Linux
// only, since it rides on systemd; anywhere else, or when systemd cannot be
// reached, the routes answer that runners are off and the daemon goes on.
//
// It returns what the job loop needs (jobs.go). The loop is started by
// main, later: a job's end is also the task queue's to act on, and the
// queue's runner is made after the bus.
// runnerPrefix is the unit template sessions run under, "" and why when
// this daemon must run none. A scratch daemon (CCMUXD_ROOT) needs a
// -runner-unit-prefix of its own, never the live one: starting the
// runners writes the template with this binary's path, so a scratch
// daemon on the live name points every session start at its own build,
// and once that build's folder is gone every start fails (2026-11-26).
// Jobs have the same rule (jobPrefix).
func runnerPrefix(flagValue string, given bool, scratch string) (string, string) {
	if scratch != "" && (!given || flagValue == runner.DefaultPrefix) {
		return "", "a scratch daemon (CCMUXD_ROOT) that named no -runner-unit-prefix of its own"
	}
	return flagValue, ""
}

// newRunnerSandbox is the sandbox of a daemon whose sessions run under
// paths: what each session's walls are made from, read at every start. Its
// sibling forwarder opens the host ports an earlier daemon chose again, here
// and so before any session's spec is built (siblingforwards.go), and is
// closed with ctx.
func newRunnerSandbox(ctx context.Context, w runnerWiring, paths runner.Paths) *sandbox {
	sb := newSandbox(w.mgr)
	sb.agents = w.agents
	sb.repoSandbox = w.st.RepoSandbox
	sb.chromePoolURL = w.chromePoolURL
	sb.tunnels = w.tunnels
	sb.team = taskTeam(w.st, w.mgr.TaskHostnames)
	sb.siblingBridge = devhost.NewForwarder(w.mgr.ResolveWorkspaceTarget)
	restoreSiblingForwards(sb.siblingBridge, w.st)
	go func() {
		<-ctx.Done()
		_ = sb.siblingBridge.Close()
	}()
	sb.host.SrtScript = w.agents.EnsureSrtWrap
	sb.srtWrap = w.agents.EnsureSrtWrap
	sb.sessions, sb.sockets = paths.State, paths.Runtime
	if err := sb.ensureHiddenDirs(); err != nil {
		log.Printf("sandbox: hidden folders: %v", err)
	}
	w.mgr.PaneSandbox = sb.paneSrtCommand
	w.mgr.CleanupPaneSandbox = sb.cleanupPaneSandbox
	return sb
}

func wireRunners(ctx context.Context, w runnerWiring) jobWiring {
	if runtime.GOOS != "linux" {
		return jobWiring{off: "jobs are systemd services, and this is " + runtime.GOOS}
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		log.Printf("session runners off: no systemctl on this host")
		return jobWiring{off: "no systemctl on this host"}
	}
	prefix, why := runnerPrefix(w.prefix, flagGiven("runner-unit-prefix"), scratchRoot())
	if prefix == "" {
		log.Printf("session runners off: %s", why)
		return jobWiring{off: "the session runners are off (" + why + "), and the jobs with them"}
	}
	paths := runner.Paths{State: runnerStateDir(), Runtime: filepath.Join(runtimeDir(), "s"), Prefix: prefix, UnitDir: systemdUserDir()}
	units := runner.Systemctl{}
	sb := newRunnerSandbox(ctx, w, paths)
	if err := runner.EnsureTemplate(systemdUserDir(), selfExecutable(), paths, sb.caps(), units); err != nil {
		log.Printf("session runners off: unit template: %v", err)
		return jobWiring{off: "the session runners are off, and the jobs with them"}
	}
	claude, agy, opencode, codexAcp := findRunnerBinaries(w.codexAcp)
	cfg := runnerConfig(w, claude, agy, opencode, codexAcp)
	// Task builders, thread helpers, and Standard/Strict repo sessions run
	// behind srtwrap when the Sandbox setting is on (sandbox.go), keeping
	// systemd caps in the template.
	cfg.SrtWrap = w.agents.EnsureSrtWrap
	cfg.SrtSpec = sb.sessionSrtSpec
	cfg.AgentSrtSpec = sb.agentSrtSpec
	cfg.SandboxMeta = sb.sessionSandboxMeta
	cfg.SrtCode = agent.SrtWrapCodeHash()
	cfg.SrtEnv = sb.sessionSrtEnv
	browser := newBrowserInstaller(ctx, w.agents)
	cfg.Browser, cfg.BrowserBrief = browser.get, taskq.BrowserBrief
	sb.wantBrowser = browser.want
	go browser.start(sb.settings)
	cfg.SessionEnv = ownLogin{
		open:       sb.runsOpen,
		usable:     func() (bool, error) { return claudeLoginUsable(claudeLoginFile(sb.home), time.Now()) },
		thirdParty: cfg.IsThirdPartyAccount,
	}.wrap(cfg.SessionEnv)
	// A thread member starts with its thread's brief, and a task's builder
	// with its part's. The threads service needs the supervisor, which needs
	// this config: so the config asks it late, once both are there.
	var team *threads.Service
	cfg.Brief = func(sess store.RunnerSession) (string, error) {
		if team == nil {
			return "", nil
		}
		return team.SessionBrief(sess)
	}
	sup := runner.New(w.st, units, paths, cfg)
	w.mgr.WorkspaceDevMux = sup.WorkspaceDevMuxSockets
	// After the line above: the dev servers put their own socket first.
	w.api.SetDevServers(wireDevServers(ctx, devWiring{st: w.st, mgr: w.mgr, bus: w.peers, sb: sb, sup: sup, paths: paths, flag: w.devPrefix}))
	w.api.SetTaskServers(newTaskRelay(ctx, w.mgr, sup).set)
	sup.SandboxChanged = func(string) {
		w.mgr.NotifyDevhost()
		sb.pruneSiblingBridges()
	}
	jobMgr, jobPaths, jobsOff := newJobs(w.st, w.jobPrefix, sb)
	if jobPaths != nil {
		sb.jobs = jobPaths.State
	}
	sb.serve(w.api, paths, jobPaths)
	team = newThreads(w, sup, jobMgr, jobsOff)
	w.api.SetThreads(team)
	sup.Changed = sessionChanged(w.mgr, w.peers, team, w.llm)
	sup.CleanStarted = cleanStartStandsHelpersDown(team)
	syncRunnerLLMRoutes(w.st, w.llm, paths)
	// Only now: what Recover does reaches the sessions through the
	// supervisor, which has to tell the panes and the bus of it (Changed).
	team.Recover()
	team.MigrateThreadsToCoworkers(threads.MigrateHooks{
		AddTodoOnce: w.api.AddTodoOnce,
		SyncSession: func(sess store.RunnerSession) {
			w.mgr.SyncRunnerPane(sess)
			w.mgr.SessionsChanged(sess.WorkspaceID)
		},
		RepoNamed: func(name string) bool { return repoNamedOnHost(w.mgr, name) },
		WallsMayBeOn: func() bool {
			_, on, err := sb.srtOn()
			return on || err != nil
		},
	})
	wirePlanners(w, sup)
	go expireSideHelpers(ctx, team, w.api.PlannerPass)
	w.mgr.RunnerLiveness = sup.Liveness
	w.mgr.EndRunnerSession = func(id string) error { return sup.SetWanted(id, store.SessionDone) }
	w.api.SetRunners(sup, w.st)
	w.api.SetDocPlaces(docPlaces(paths))
	w.api.SetSDKCatalog(hostSDKCatalog{agents: w.agents, agy: agy, opencode: opencode, codexAcp: codexAcp})
	// After SetRunners: the door asks the supervisor.
	w.mgr.SleepAgentSession = w.api.SleepAgentSession
	w.api.SetRunnerDoors(runnerDoors(w.agents.Root, agy, opencode, codexAcp, paths, sup))
	go sup.Run(ctx)
	return jobWiring{mgr: jobMgr, off: jobsOff, team: team, sb: sb}
}

// docPlaces is where the thread page's reader finds what sessions write
// outside their repo (api/sessiondocroots.go). An open session keeps one
// state file per conversation, a walled one a single file in its own folder.
func docPlaces(paths runner.Paths) api.DocPlaces {
	home, _ := os.UserHomeDir()
	return api.DocPlaces{
		Home: home, ClaudeTmp: fmt.Sprintf("/tmp/claude-%d", os.Getuid()),
		States: func(sess store.RunnerSession) []string {
			files := []string{paths.WalledStateFile(sess.ID), paths.StateFile(sess.ConversationID()), paths.StateFile(sess.ID)}
			for _, left := range sess.Left {
				files = append(files, paths.StateFile(left.ID))
			}
			return files
		},
		Walled: func(sessionID string) bool {
			_, err := os.Stat(paths.WalledStateFile(sessionID))
			return err == nil
		},
	}
}

func findRunnerBinaries(codexAcpFlag string) (claude, agy, opencode, codexAcp string) {
	var err error
	if claude, err = harness.LookPath("claude"); err != nil {
		log.Printf("session runners: no claude on this host (%v); sessions use the SDK's bundled Claude Code", err)
	}
	if agy, err = harness.LookPath("agy"); err != nil {
		log.Printf("session runners: no agy on this host (%v); Antigravity SDK is unavailable", err)
	}
	if opencode, err = harness.LookPath("opencode"); err != nil {
		log.Printf("session runners: no opencode on this host (%v); OpenCode SDK is unavailable", err)
	}
	if codexAcpFlag != "" {
		codexAcp = codexAcpFlag
	} else if codexAcp, err = harness.LookPath("codex-acp"); err != nil {
		log.Printf("session runners: no codex-acp on this host (%v); Codex SDK is unavailable", err)
	}
	return claude, agy, opencode, codexAcp
}

func runnerDoors(root, agy, opencode, codexAcp string, paths runner.Paths, sup *runner.Supervisor) api.RunnerDoors {
	return api.RunnerDoors{
		Dial: func(sessionID string) api.SessionRunner { return sup.Runner(sessionID) },
		History: func(ctx context.Context, sess store.RunnerSession) (json.RawMessage, error) {
			return offlineMessagesForSDK(ctx, root, agy, opencode, codexAcp, paths, sess, sess.ConversationID(), sess.SDKName(), sup.MediaDir(sess.ID))
		},
		Conversations: func(ctx context.Context, sess store.RunnerSession) ([]agent.OpencodeSession, error) {
			switch sess.SDKName() {
			case store.SDKAntigravity:
				if agy == "" {
					return nil, nil
				}
				return agent.AgyOfflineSessions(ctx, root, agy, sess.Cwd)
			case store.SDKOpenCode:
				if opencode == "" {
					return nil, nil
				}
				return agent.OpenCodeOfflineSessions(ctx, root, opencode, sess.Cwd)
			case store.SDKCodex:
				if codexAcp == "" {
					return nil, nil
				}
				return agent.CodexOfflineSessions(ctx, root, codexAcp, sess.Cwd)
			}
			return agent.ClaudeOfflineSessions(ctx, root, sess.Cwd)
		},
		Past: func(ctx context.Context, sess store.RunnerSession, conv string) (json.RawMessage, error) {
			return offlineMessagesForSDK(ctx, root, agy, opencode, codexAcp, paths, sess, conv, sess.LeftSDK(conv), sup.MediaDir(sess.ID))
		},
	}
}

// runnerConfig is what every session's spec is built from.
func runnerConfig(w runnerWiring, claude, agy, opencode, codexAcp string) runner.Config {
	loadouts := wireLoadouts(w)
	nightly, hour := nightlyRefresh(w.refreshHour)
	return runner.Config{
		RefreshNightly: nightly, RefreshHour: hour,
		Sidecar: w.agents.EnsureClaudeServe, Claude: claude, Env: runnerEnv, Peers: peersShim(w.shim),
		AgySidecar: w.agents.EnsureAgyServe, Agy: agy, AgyRunnerCode: agent.AgyServeCodeHash(),
		AgyRunsNow: func() string {
			if agy == "" {
				return ""
			}
			return runner.AgyRunsMark(agy, agent.AgyServeScript(w.agents.Root), agent.AgyServeCodeHash())
		},
		OpenCode: opencode,
		OpenCodeRunsNow: func() string {
			if opencode == "" {
				return ""
			}
			return runner.OpenCodeRunsMark(opencode, agent.AgyServeScript(w.agents.Root), agent.AgyServeCodeHash())
		},
		CodexAcp: codexAcp,
		CodexRunsNow: func() string {
			if codexAcp == "" {
				return ""
			}
			return runner.CodexRunsMark(codexAcp, agent.AgyServeScript(w.agents.Root), agent.AgyServeCodeHash())
		},
		// A session's own identity: what a tmux pane's shell is given that
		// applies to Claude (its pane id and bus token, the daemon, its
		// hooks socket and its route through the LLM proxy). For Claude
		// sessions, evaluate ProxyOAuthPlaceholder against the target
		// LLMAccount so BuildSpec is accurate before syncPaneRoute runs.
		SessionEnv: func(sess store.RunnerSession) map[string]string {
			return runnerSessionEnv(w.mgr, w.llm, sess)
		},
		// What its group and repo chose from the catalog, and nothing else of
		// the user's Claude setup (loadouts.go). The day-one choices are
		// written here, before the supervisor starts a session.
		Loadout: sessionLoadout(loadouts.ForSession),
		// A session whose list moved on (the page's "Skills changed" bar)
		// is refreshed at its next quiet moment (runner/refresh.go).
		StaleLoadouts: staleLoadouts(loadouts),
		// So is one that started on another Claude Code, SDK or runner code
		// than a start now would run (the claude link moved, the daily SDK
		// update, a deploy that changed the runner's files).
		RunsNow: func() string {
			return runner.RunsMark(claude, w.agents.SidecarScriptNow(), agent.ClaudeServeCodeHash())
		},
		RunnerCode: agent.ClaudeServeCodeHash(),
		// A role agent's session starts on what its base says, read at
		// every start (api/agentsessions.go).
		Agent: w.api.AgentStart,
		// Redacted account metadata for Claude third-party compat env vars.
		AccountInfo: llmAccountInfo(w.llm),
		// Sync the pane's LLM route right before a runner starts/restarts so
		// account and SDK changes only take effect on restart.
		SyncPaneRoute: llmSyncPaneRoute(w.llm),
	}
}

func runnerSessionEnv(mgr *manager.Manager, llm *llmproxy.Service, sess store.RunnerSession) map[string]string {
	env := sessionEnv(mgr, sess)
	if llm != nil && sess.PaneID != "" && sess.SDKName() == store.SDKClaude && env["ANTHROPIC_BASE_URL"] != "" {
		if proxyHoldsAuthForRoute(llm, mgr.Harnesses, sess.PaneID, "claude", sess.LLMAccount) {
			env["CLAUDE_CODE_OAUTH_TOKEN"] = llmproxy.ProxyOAuthPlaceholder
		} else {
			delete(env, "CLAUDE_CODE_OAUTH_TOKEN")
		}
	}
	return env
}

func llmAccountInfo(llm *llmproxy.Service) func(string) (runner.AccountMeta, bool, error) {
	if llm == nil {
		return nil
	}
	return func(name string) (runner.AccountMeta, bool, error) {
		acct, ok, err := llm.AccountByName(name)
		if err != nil {
			return runner.AccountMeta{}, false, err
		}
		if !ok {
			return runner.AccountMeta{}, false, nil
		}
		return runner.AccountMeta{Kind: acct.Kind, ManualOnly: acct.ManualOnly, APIKeySet: acct.APIKeySet}, true, nil
	}
}

func llmSyncPaneRoute(llm *llmproxy.Service) func(string, string) error {
	if llm == nil {
		return nil
	}
	return llm.SetPaneRoute
}

func clearEndedSessionLLMRoute(llm *llmproxy.Service, sess store.RunnerSession) {
	if llm == nil || sess.PaneID == "" || sess.Wanted != store.SessionDone {
		return
	}
	if err := llm.SetPaneRoute(sess.PaneID, ""); err != nil {
		log.Printf("llm: session %s: pane route not cleared: %v", sess.ID, err)
	}
}

func syncRunnerLLMRoutes(st *store.SQLite, llm *llmproxy.Service, paths runner.Paths) {
	if st == nil || llm == nil {
		return
	}
	rows, err := st.RunnerSessions()
	if err != nil {
		log.Printf("llm: runner sessions not read for route sync: %v", err)
		return
	}
	for _, sess := range rows {
		if sess.PaneID == "" {
			continue
		}
		if sess.Wanted == store.SessionDone {
			clearEndedSessionLLMRoute(llm, sess)
			continue
		}
		route := startupSessionRoute(sess, paths)
		if route != "" {
			if err := llm.SetPaneRoute(sess.PaneID, route); err != nil {
				log.Printf("llm: session %s: pane route %q not synced: %v", sess.ID, route, err)
			}
		}
	}
}

func startupSessionRoute(sess store.RunnerSession, paths runner.Paths) string {
	sp, err := runner.ReadSpec(paths.SpecFile(sess.ID))
	if err == nil {
		if store.SupportsLLMAccount(sp.SDK) {
			return sp.LLMAccount
		}
		return ""
	}
	if !errors.Is(err, os.ErrNotExist) {
		log.Printf("llm: session %s: spec unreadable on startup, leaving pane route unchanged: %v", sess.ID, err)
		return ""
	}
	if store.SupportsLLMAccount(sess.SDKName()) {
		return sess.LLMAccount
	}
	return ""
}

// newThreads makes the threads service (internal/threads): threads with
// helpers, over the session supervisor, landing through the task queue's own
// merge, run as a job by jobMgr (jobs.go; nil with jobsOff saying why this
// daemon runs none). The bus asks it where a thread member's message to a repo goes, and
// has it stand that repo's helper up.
func newThreads(w runnerWiring, sup *runner.Supervisor, jobMgr *jobs.Manager, jobsOff string) *threads.Service {
	git := taskq.ExecGit{}
	team := &threads.Service{
		St: w.st, Sessions: sup, Host: w.mgr, Root: w.worktrees, Now: time.Now, MoveAfter: time.Second,
		// The checks run in the merge's job (jobs.go), with a Lander of its
		// own; this one is the daemon's git: worktrees made and removed, and
		// whether a repo's folder can take a merge.
		Lander:  taskq.Lander{Git: git, MergeGit: git, Tag: "threads"},
		Changes: taskq.ReadBranchChanges,
		// The thread page reads its rows again when a merge starts or ends.
		Changed: func(lead store.RunnerSession) { w.mgr.SessionsChanged(lead.WorkspaceID) },
		JobsOff: jobsOff,
	}
	if jobMgr != nil { // a nil manager must stay a nil Jobs, not a Jobs that holds nil
		team.Jobs = jobMgr
	}
	// A main session's side helper ends once its cache is cold, unless it
	// still owes a delegator its result (threads/sideexpire.go).
	team.Cold = sup.Cold
	team.BusName = func(paneID string) string { info, _ := w.mgr.RunnerPane(paneID); return info.Name }
	if w.peers != nil {
		wireHelpers(team, w.peers)
	}
	return team
}

// wireHelpers lets the bus route a thread member's or a main session's
// message to a repo to its own helper there, and stand that helper up: a
// main session's (Lead set) in its side thread, a thread's in its thread.
func wireHelpers(team *threads.Service, bus *peers.Service) {
	bus.ThreadRoute = func(senderPane, toName string) (peers.HelperRoute, bool) {
		r, ok := team.Route(senderPane, toName)
		return peers.HelperRoute{ThreadID: r.ThreadID, Repo: r.Repo, Name: r.Name, Lead: r.Lead, Pane: r.Pane}, ok
	}
	bus.StartHelper = func(r peers.HelperRoute) error {
		if r.Lead != "" {
			return team.StartSideHelper(r.Lead, r.Repo)
		}
		return team.StartHelper(r.ThreadID, r.Repo)
	}
	team.Owes = func(paneID string) bool { return bus.OpenTaskCountForPane(paneID) > 0 }
}

// sideExpiryEvery is how often side helpers are checked for a cold cache.
const sideExpiryEvery = time.Minute

// expireSideHelpers ends cold side helpers on a timer, for the daemon's
// life, and takes apart threads whose lead's end could not finish. On the
// same beat planners runs: the repo planners' own pass (planners.go).
func expireSideHelpers(ctx context.Context, team *threads.Service, planners func()) {
	t := time.NewTicker(sideExpiryEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			team.ExpireSide()
			team.SweepLeadless()
			planners()
		}
	}
}

// sessionChanged is what the supervisor calls when a session's row changes:
// the session's pane follows the row (made, renamed, gone with an ended
// session), and a session that is not done has its peer on the bus, which
// is what lets a message reach, and wake, one that is asleep. An ended
// session's peer leaves the bus at once, with its mailbox.
//
// A thread hears of a member that ended, off the supervisor's lock (it ends
// other sessions in turn): a lead takes its helpers with it.
func sessionChanged(mgr *manager.Manager, bus *peers.Service, team *threads.Service, llm *llmproxy.Service) func(store.RunnerSession) {
	return func(sess store.RunnerSession) {
		mgr.SyncRunnerPane(sess)
		clearEndedSessionLLMRoute(llm, sess)
		mgr.SessionsChanged(sess.WorkspaceID)
		if sess.WorkspaceID != "" {
			mgr.NotifyDevhost()
		}
		if team != nil {
			go teamHears(team, sess)
		}
		switch {
		case bus == nil || sess.PaneID == "":
		case sess.Wanted == store.SessionDone:
			bus.ForgetRunnerPeer(sess.PaneID)
		default:
			bus.EnsureRunnerPeer(sess.PaneID, sess.Cwd)
		}
	}
}

// cleanStartStandsHelpersDown is the runner's CleanStarted: a main session
// that was given a new conversation has its side helpers stood down. It
// runs off the session's lock, alongside the new conversation's first
// message; a question that reaches a helper as it ends is handed back to
// its sender (peers bounce).
func cleanStartStandsHelpersDown(team *threads.Service) func(store.RunnerSession) {
	return func(sess store.RunnerSession) { team.MainMovedOn(sess.ID, "started a new conversation") }
}

// teamHears tells the threads of a session's row: one that ended (a lead
// takes its helpers with it), and a main session, co-worker, or planner, which
// its first message to another repo needs in the member index.
func teamHears(team *threads.Service, sess store.RunnerSession) {
	switch {
	case sess.Wanted == store.SessionDone:
		team.SessionEnded(sess)
	case sess.ThreadID == 0 && (sess.Kind == store.SessionLead || sess.Kind == store.SessionPlanner || sess.Kind == store.SessionCoworker):
		team.NoteMain(sess)
	}
}

func repoNamedOnHost(mgr *manager.Manager, name string) bool {
	for _, ws := range mgr.List() {
		if ws.Agent == "" && (filepath.Base(ws.RepoPath) == name || ws.Name == name) {
			return true
		}
	}
	return false
}

// loadRunnerPanes rebuilds the runner sessions' panes from their rows, right
// after the manager has its workspaces and before the hooks socket opens.
func loadRunnerPanes(mgr *manager.Manager) {
	if err := mgr.LoadRunnerPanes(); err != nil {
		log.Printf("session runners: panes not rebuilt, sessions stay off the bus until the daemon restarts: %v", err)
	}
}

// runnerPaneForBus is the bus's question about a pane, answered by the
// manager from memory (the bus asks under its own lock).
func runnerPaneForBus(mgr *manager.Manager) func(paneID string) (peers.RunnerInfo, bool) {
	return func(paneID string) (peers.RunnerInfo, bool) {
		info, ok := mgr.RunnerPane(paneID)
		return peers.RunnerInfo{Name: info.Name, Repo: info.Repo, Asleep: info.Asleep, Main: info.Main, Planner: info.Planner}, ok
	}
}

// registerRunnerPeers puts every runner session that has not ended on the
// bus at daemon start: the bus keeps its peers in memory, and an asleep
// session has no shim to register it again.
func registerRunnerPeers(mgr *manager.Manager, bus *peers.Service) {
	for _, p := range mgr.RunnerPanes() {
		bus.EnsureRunnerPeer(p.ID, p.CWD)
	}
}

// peersShim is the bus shim a session loads as its claude-peers server: the
// one named, else the ccmux-peers beside this binary (the pair one build
// installs together), else the one on the PATH. With none, a session falls
// back to what the user's Claude config names, which joins the bus only
// from a terminal: the session runs, off the bus, and the log says so.
func peersShim(named string) string {
	if named != "" {
		return named
	}
	beside := filepath.Join(filepath.Dir(selfExecutable()), "ccmux-peers")
	if fi, err := os.Stat(beside); err == nil && !fi.IsDir() {
		return beside
	}
	if found, err := harness.LookPath("ccmux-peers"); err == nil {
		return found
	}
	log.Printf("session runners: no ccmux-peers beside %s or on the PATH; sessions will not join the peers bus", selfExecutable())
	return ""
}

// runnerStateDir holds each session's spec and state file. It must outlive
// a reboot, so it is not under the runtime folder.
func runnerStateDir() string {
	if root := scratchRoot(); root != "" {
		return filepath.Join(root, "state", "sessions")
	}
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "ccmux", "sessions")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "ccmux", "sessions")
}

func systemdUserDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user")
}

// runnerEnv is the environment a session starts with: the daemon's own,
// with the user's ~/.local/bin first on PATH. The daemon's service PATH is
// a bare system one (service_linux.go), and Claude's tools (claude itself,
// ccmuxd, ccmux-peers) live in ~/.local/bin.
func runnerEnv() []string {
	home, _ := os.UserHomeDir()
	local := filepath.Join(home, ".local", "bin")
	env := os.Environ()
	for i, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			env[i] = "PATH=" + local + string(os.PathListSeparator) + strings.TrimPrefix(kv, "PATH=")
			return env
		}
	}
	return append(env, "PATH="+local+":/usr/local/bin:/usr/bin:/bin")
}

// cmdRunnerExec is the unit template's ExecStart: become the runner a
// session's spec file describes.
func cmdRunnerExec(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: ccmuxd runner-exec SPEC.json")
	}
	return runner.Exec(args[0])
}

// nightlyRefresh reads -session-refresh-hour: on at an hour 0-23, off
// otherwise (-1 is "never"). -session-refresh-after, the 20 hours it
// replaced, is still accepted and only said to be ignored.
func nightlyRefresh(hour int) (bool, int) {
	if flagGiven("session-refresh-after") {
		log.Printf("runner: -session-refresh-after is no longer used; sessions restart nightly from -session-refresh-hour")
	}
	if hour < 0 || hour > 23 {
		log.Printf("runner: nightly session restart off (-session-refresh-hour %d); updates still restart a session", hour)
		return false, 0
	}
	log.Printf("runner: sessions restart nightly from %02d:00 at their first idle moment", hour)
	return true, hour
}
