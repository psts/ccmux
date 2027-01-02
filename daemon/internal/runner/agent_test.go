package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// agentRig is a rig whose daemon starts role agents: every start asks the
// base (start), and the test changes what it answers.
type agentRig struct {
	*rig
	start AgentStart
	asked int
}

func newAgentRig(t *testing.T) *agentRig {
	t.Helper()
	a := &agentRig{rig: newRig(t), start: AgentStart{
		Args:    []string{"--plugin-dir", "/agents/radar", "--system-prompt-file", "/agents/radar/AGENTS.md", "--setting-sources", "project", "--write-root", "/w/agents/radar"},
		Env:     map[string]string{"KB_TOKEN": "s3cret", "HOME": "/h2"},
		Model:   "sonnet",
		Version: "1.2.0",
	}}
	a.sup.cfg.Peers = "/bin/ccmux-peers"
	a.sup.cfg.Agent = func(store.RunnerSession) (AgentStart, error) {
		a.asked++
		return a.start, nil
	}
	return a
}

// agent is a role agent's session as the daemon makes it.
func agentSession() NewSession {
	return NewSession{Cwd: "/w/agents/radar", Name: "radar", Model: "opus", WorkspaceID: "home", Kind: store.SessionAgent, PermissionMode: "default", PaneID: "pane-radar"}
}

func TestAnAgentsSpecIsItsRunnersFlagsThenItsBases(t *testing.T) {
	a := newAgentRig(t)
	sess, err := a.sup.Create(agentSession())
	if err != nil {
		t.Fatal(err)
	}
	if sess.PaneID != "pane-radar" {
		t.Fatalf("the session's pane takes the id its home had: %q", sess.PaneID)
	}
	sp, args := argsOf(t, a.rig, sess.ID)
	want := []string{
		"--socket", a.paths.Socket(sess.ID), "--state", a.paths.StateFile(sess.ID), "--session-auto", sess.ID,
		"--detached", "1", "--setting-sources", "user,project,local", "--agent", "radar", "--media", a.paths.MediaDir(sess.ID),
		"--model", "sonnet", "--peers-command", "/bin/ccmux-peers", "--permission-mode", "default",
		"--plugin-dir", "/agents/radar", "--system-prompt-file", "/agents/radar/AGENTS.md", "--setting-sources", "project", "--write-root", "/w/agents/radar",
	}
	if !slices.Equal(sp.Args, want) {
		t.Fatalf("an agent's start line\n got %q\nwant %q", sp.Args, want)
	}
	// The base's model, not the row's; the SDK's own Claude Code, as in its
	// pane; no loadout and no brief of the daemon's.
	for _, never := range []string{"--model opus", "--claude", "--loadout", a.paths.BriefFile(sess.ID)} {
		if strings.Contains(args, never) {
			t.Errorf("an agent's start line must not say %q: %s", never, args)
		}
	}
	// The sidecar keeps the last --setting-sources it reads: an isolated
	// base's must come after the runner's own.
	if strings.LastIndex(args, "--setting-sources project") < strings.Index(args, "--setting-sources user,project,local") {
		t.Errorf("the base's setting sources must come last: %s", args)
	}
	if !slices.Equal(sp.Env, []string{"HOME=/h2", "KB_TOKEN=s3cret"}) {
		t.Errorf("its .env files' variables are its environment's, each name once: %q", sp.Env)
	}
	row, _ := a.st.RunnerSession(sess.ID)
	if row.AgentVersion != "1.2.0" {
		t.Errorf("its row keeps the base version it started with: %q", row.AgentVersion)
	}
}

// Every other session's spec is what it was before agents were sessions.
func TestAPersonsSpecIsUnchangedByAgents(t *testing.T) {
	a := newAgentRig(t)
	sess, _ := a.sup.Create(NewSession{Cwd: "/r/app", Model: "opus", WorkspaceID: "ws"})
	sp, _ := argsOf(t, a.rig, sess.ID)
	want := []string{
		"--socket", a.paths.Socket(sess.ID), "--state", a.paths.State + "/" + sess.ID + ".state.json", "--session-auto", sess.ID,
		"--detached", "1", "--setting-sources", "user,project,local", "--agent", "app", "--media", a.paths.MediaDir(sess.ID),
		"--claude", "/bin/claude", "--model", "opus", "--peers-command", "/bin/ccmux-peers",
	}
	if !slices.Equal(sp.Args, want) || a.asked != 0 {
		t.Fatalf("a person's start line (base asked %d times)\n got %q\nwant %q", a.asked, sp.Args, want)
	}
}

func TestAnAgentWhoseBaseCannotBeReadDoesNotStart(t *testing.T) {
	a := newAgentRig(t)
	a.sup.cfg.Agent = func(store.RunnerSession) (AgentStart, error) { return AgentStart{}, errors.New("no such agent") }
	sess, err := a.sup.Create(agentSession())
	if err != nil {
		t.Fatal(err)
	}
	if a.units.count("start ") != 0 || !strings.Contains(sess.Note, "no such agent") {
		t.Fatalf("no unit starts and the note says why: calls=%v note=%q", a.units.calls, sess.Note)
	}
	a.sup.cfg.Agent = nil
	if _, err := a.sup.cfg.BuildSpec(sess, a.paths); err == nil || !strings.Contains(err.Error(), "no role agents") {
		t.Fatalf("a daemon with no agents says so: %v", err)
	}
}

func TestEveryStartReadsTheBaseAgain(t *testing.T) {
	a := newAgentRig(t)
	var heard []string
	a.sup.Changed = func(s store.RunnerSession) { heard = append(heard, s.Wanted+" "+s.AgentVersion) }
	sess, _ := a.sup.Create(agentSession())
	if err := a.sup.Sleep(sess.ID, false); err != nil {
		t.Fatal(err)
	}
	a.start.Version, a.start.Model = "1.3.0", "haiku"
	if err := a.sup.SetWanted(sess.ID, store.SessionRunning); err != nil {
		t.Fatal(err)
	}
	a.reconcile()
	_, args := argsOf(t, a.rig, sess.ID)
	row, _ := a.st.RunnerSession(sess.ID)
	if !strings.Contains(args, "--model haiku") || row.AgentVersion != "1.3.0" {
		t.Fatalf("a wake starts on the base as it is now: %q, row version %q", args, row.AgentVersion)
	}
	// Whoever follows the row hears the new version: the pane carries it.
	if !slices.Contains(heard, "running 1.3.0") {
		t.Fatalf("the change of version was not passed on: %q", heard)
	}
}

// --- sleep, and the conversation an agent wakes in ---

func TestAFreshSleepWakesInANewConversation(t *testing.T) {
	a := newAgentRig(t)
	sess, _ := a.sup.Create(agentSession())
	unit := a.paths.Unit(sess.ID)
	if err := a.sup.Sleep(sess.ID, true); err != nil {
		t.Fatal(err)
	}
	row, _ := a.st.RunnerSession(sess.ID)
	if row.Wanted != store.SessionAsleep || !row.FreshNext || a.units.count("stop "+unit) != 1 {
		t.Fatalf("asleep, marked fresh, its unit stopped by the sleep itself: %+v %v", row, a.units.calls)
	}
	// A message wakes it, like any session; the start that follows opens
	// the new conversation, with a state file of its own.
	if _, err := a.sup.Send(sess.ID, "the morning run", "bus"); err != nil {
		t.Fatal(err)
	}
	a.reconcile()
	row, _ = a.st.RunnerSession(sess.ID)
	if row.Conversation == "" || row.Conversation == sess.ID || row.FreshNext {
		t.Fatalf("a new conversation, and the mark cleared: %+v", row)
	}
	_, args := argsOf(t, a.rig, sess.ID)
	for _, want := range []string{"--session-auto " + row.Conversation, "--state " + a.paths.StateFile(row.Conversation), "--socket " + a.paths.Socket(sess.ID)} {
		if !strings.Contains(args, want) {
			t.Errorf("the start line lacks %q: %s", want, args)
		}
	}
	// A crash is not a sleep: systemd, or the next pass, starts it again on
	// the same conversation.
	a.units.set(unit, false)
	a.reconcile()
	again, _ := a.st.RunnerSession(sess.ID)
	if again.Conversation != row.Conversation {
		t.Fatalf("a restart that was no sleep resumes: %q then %q", row.Conversation, again.Conversation)
	}
}

// A fresh conversation starts with no state: the old conversation's file
// (which prompts it had, and a turn it was stopped in) stays where it is,
// under the old conversation's name. Carried across, it would tell the new
// conversation to carry on with work a person had just stopped.
func TestAFreshConversationDoesNotInheritTheOldOnesState(t *testing.T) {
	a := newAgentRig(t)
	sess, _ := a.sup.Create(agentSession())
	old := a.paths.StateFile(sess.ID)
	held := `{"open":[{"id":"p1","text":"the long job"}],"delivered":["p1"]}`
	if err := os.WriteFile(old, []byte(held), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.sup.Sleep(sess.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.sup.Send(sess.ID, "the morning run", "bus"); err != nil {
		t.Fatal(err)
	}
	a.reconcile()
	row, _ := a.st.RunnerSession(sess.ID)
	if row.Conversation == "" || row.Conversation == sess.ID {
		t.Fatalf("a new conversation: %+v", row)
	}
	if _, err := os.Stat(a.paths.StateFile(row.Conversation)); !os.IsNotExist(err) {
		t.Fatalf("the new conversation has no state file until its runner writes one: %v", err)
	}
	if b, _ := os.ReadFile(old); string(b) != held {
		t.Fatalf("the old conversation's file is left as it was: %q", b)
	}
	// A plain restart keeps reading the file of the conversation it is in.
	if err := os.WriteFile(a.paths.StateFile(row.Conversation), []byte(`{"delivered":["p2"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a.units.set(a.paths.Unit(sess.ID), false)
	a.reconcile()
	if b, _ := os.ReadFile(a.paths.StateFile(row.Conversation)); string(b) != `{"delivered":["p2"]}` {
		t.Fatalf("a restart moves nothing: %q", b)
	}
}

func TestASleepThatContinuesKeepsItsConversation(t *testing.T) {
	a := newAgentRig(t)
	n := agentSession()
	n.Conversation = "11111111-2222-3333-4444-555555555555" // the one it had in its pane
	sess, _ := a.sup.Create(n)
	_, args := argsOf(t, a.rig, sess.ID)
	if !strings.Contains(args, "--session-auto "+n.Conversation) {
		t.Fatalf("it picks up the conversation it was given: %s", args)
	}
	if err := a.sup.Sleep(sess.ID, false); err != nil {
		t.Fatal(err)
	}
	a.sup.SetWanted(sess.ID, store.SessionRunning)
	a.reconcile()
	if row, _ := a.st.RunnerSession(sess.ID); row.Conversation != n.Conversation || row.FreshNext {
		t.Fatalf("continue means the same conversation: %+v", row)
	}
}

func TestASleepIsRefusedWhileAMessageWaits(t *testing.T) {
	a := newAgentRig(t)
	sess, _ := a.sup.Create(agentSession())
	if _, err := a.sup.Send(sess.ID, "one more thing", "bus"); err != nil {
		t.Fatal(err)
	}
	// Queued while it ran, so it woke nothing; asleep now, it would wait for
	// whatever woke the session next.
	if err := a.sup.Sleep(sess.ID, true); !errors.Is(err, ErrPromptWaiting) {
		t.Fatalf("a sleep over an unread message: %v", err)
	}
	if row, _ := a.st.RunnerSession(sess.ID); row.Wanted != store.SessionRunning || row.FreshNext || a.units.count("stop ") != 0 {
		t.Fatalf("nothing changed: %+v %v", row, a.units.calls)
	}
}

func TestAStartCanSayWhichConversationItWants(t *testing.T) {
	a := newAgentRig(t)
	sess, _ := a.sup.Create(agentSession())
	// A running session keeps its conversation whatever is asked.
	a.sup.SetFresh(sess.ID, true)
	if row, _ := a.st.RunnerSession(sess.ID); row.FreshNext {
		t.Fatal("a running session is not marked")
	}
	a.sup.Sleep(sess.ID, true)
	a.sup.SetFresh(sess.ID, false) // "continue" on the wake
	a.sup.SetWanted(sess.ID, store.SessionRunning)
	a.reconcile()
	if row, _ := a.st.RunnerSession(sess.ID); row.Conversation != "" {
		t.Fatalf("asked to continue, it resumes: %+v", row)
	}
	// Asleep already: a second sleep only changes the mark.
	a.sup.Sleep(sess.ID, false)
	stops := a.units.count("stop ")
	if err := a.sup.Sleep(sess.ID, true); err != nil {
		t.Fatal(err)
	}
	if row, _ := a.st.RunnerSession(sess.ID); !row.FreshNext || a.units.count("stop ") != stops {
		t.Fatalf("the mark alone: %+v", row)
	}
	a.sup.SetWanted(sess.ID, store.SessionDone)
	if err := a.sup.Sleep(sess.ID, true); !errors.Is(err, ErrSessionDone) {
		t.Fatalf("an ended session does not sleep: %v", err)
	}
}

func TestAnAgentPinnedRouteReachesSessionEnvAndSyncPaneRoute(t *testing.T) {
	a := newAgentRig(t)
	a.start.Route = "zai"
	a.sup.cfg.AccountInfo = func(name string) (AccountMeta, bool, error) {
		if name == "zai" {
			return AccountMeta{Kind: "anthropic", ManualOnly: true, APIKeySet: true}, true, nil
		}
		return AccountMeta{}, false, nil
	}
	var seenEnvAccount string
	a.sup.cfg.SessionEnv = func(sess store.RunnerSession) map[string]string {
		seenEnvAccount = sess.LLMAccount
		return map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-ccmux-proxy"}
	}
	var syncedPane, syncedRoute string
	a.sup.cfg.SyncPaneRoute = func(paneID, route string) error {
		syncedPane, syncedRoute = paneID, route
		return nil
	}

	sess, err := a.sup.Create(agentSession())
	if err != nil {
		t.Fatal(err)
	}
	sp, _ := argsOf(t, a.rig, sess.ID)
	if seenEnvAccount != "zai" {
		t.Fatalf("SessionEnv saw LLMAccount = %q, want zai", seenEnvAccount)
	}
	if sp.LLMAccount != "zai" {
		t.Fatalf("spec.LLMAccount = %q, want zai", sp.LLMAccount)
	}
	if syncedPane != "pane-radar" || syncedRoute != "zai" {
		t.Fatalf("SyncPaneRoute got (%q, %q), want (pane-radar, zai)", syncedPane, syncedRoute)
	}
	envMap := map[string]string{}
	for _, kv := range sp.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	if envMap["CLAUDE_CODE_OAUTH_TOKEN"] != "sk-ant-oat01-ccmux-proxy" {
		t.Fatalf("missing proxy oauth placeholder in agent spec env: %v", envMap)
	}
	if envMap["CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS"] != "1" || envMap["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "sonnet" {
		t.Fatalf("missing third-party compat env for pinned agent route: %v", envMap)
	}
}

func envSliceToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func TestAnAgentClearedModelOnThirdPartyRouteOmitsStaleModelEnv(t *testing.T) {
	a := newAgentRig(t)
	a.start.Model = ""
	a.start.Route = "zai"
	a.sup.cfg.AccountInfo = func(name string) (AccountMeta, bool, error) {
		if name == "zai" {
			return AccountMeta{Kind: "anthropic", ManualOnly: true, APIKeySet: true}, true, nil
		}
		return AccountMeta{}, false, nil
	}

	sess, err := a.sup.Create(agentSession()) // sess.Model is "opus"
	if err != nil {
		t.Fatal(err)
	}
	sp, _ := argsOf(t, a.rig, sess.ID)
	envMap := envSliceToMap(sp.Env)
	if envMap["CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS"] != "1" {
		t.Fatalf("CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS = %q, want 1", envMap["CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS"])
	}
	for _, k := range []string{
		"ANTHROPIC_MODEL",
		"ANTHROPIC_DEFAULT_OPUS_MODEL",
		"ANTHROPIC_DEFAULT_SONNET_MODEL",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL",
		"CLAUDE_CODE_SUBAGENT_MODEL",
	} {
		if v, ok := envMap[k]; ok {
			t.Errorf("stale %s = %q injected when base cleared model", k, v)
		}
	}
}

func TestAnAgentSpecFailsWhenAccountInfoErrorsOrDeleted(t *testing.T) {
	cases := []struct {
		name    string
		info    func(string) (AccountMeta, bool, error)
		wantErr string
	}{
		{
			name:    "read error",
			info:    func(string) (AccountMeta, bool, error) { return AccountMeta{}, false, errors.New("db locked") },
			wantErr: "db locked",
		},
		{
			name:    "deleted account",
			info:    func(string) (AccountMeta, bool, error) { return AccountMeta{}, false, nil },
			wantErr: "no longer exists",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newAgentRig(t)
			a.start.Route = "zai"
			a.sup.cfg.AccountInfo = tc.info
			syncCalls := 0
			a.sup.cfg.SyncPaneRoute = func(string, string) error {
				syncCalls++
				return nil
			}
			sess, err := a.sup.Create(agentSession())
			if err != nil {
				t.Fatal(err)
			}
			if a.units.count("start ") != 0 || syncCalls != 0 {
				t.Fatalf("unit started (%d) or SyncPaneRoute called (%d) on AccountInfo failure", a.units.count("start "), syncCalls)
			}
			if !strings.Contains(sess.Note, tc.wantErr) {
				t.Fatalf("sess.Note = %q, want substring %q", sess.Note, tc.wantErr)
			}
		})
	}
}

func TestAnAgentWakeAfterClearingRouteClearsCompatEnv(t *testing.T) {
	a := newAgentRig(t)
	a.start.Route = "zai"
	a.sup.cfg.AccountInfo = func(name string) (AccountMeta, bool, error) {
		if name == "zai" {
			return AccountMeta{Kind: "anthropic", ManualOnly: true, APIKeySet: true}, true, nil
		}
		return AccountMeta{}, false, nil
	}
	var synced []string
	a.sup.cfg.SyncPaneRoute = func(paneID, route string) error {
		synced = append(synced, paneID+"="+route)
		return nil
	}

	sess, err := a.sup.Create(agentSession())
	if err != nil {
		t.Fatal(err)
	}
	sp1, _ := argsOf(t, a.rig, sess.ID)
	if envSliceToMap(sp1.Env)["CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS"] != "1" {
		t.Fatalf("expected third-party compat env on first start: %v", sp1.Env)
	}

	if err := a.sup.Sleep(sess.ID, false); err != nil {
		t.Fatal(err)
	}
	a.start.Route = ""
	if err := a.sup.SetWanted(sess.ID, store.SessionRunning); err != nil {
		t.Fatal(err)
	}
	a.reconcile()

	sp2, _ := argsOf(t, a.rig, sess.ID)
	if sp2.LLMAccount != "" {
		t.Fatalf("spec.LLMAccount after clear = %q, want empty", sp2.LLMAccount)
	}
	env2 := envSliceToMap(sp2.Env)
	for _, k := range []string{"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS", "ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL"} {
		if v, ok := env2[k]; ok {
			t.Errorf("third-party compat env %s = %q remained after clearing route", k, v)
		}
	}
	if !slices.Equal(synced, []string{"pane-radar=zai", "pane-radar="}) {
		t.Fatalf("SyncPaneRoute calls = %v, want [pane-radar=zai pane-radar=]", synced)
	}
}

func TestAgentBuildSpecAllFourSDKs(t *testing.T) {
	a := newAgentRig(t)
	a.sup.cfg.AgySidecar = func() (string, string, error) { return "/bin/agy-serve.mjs", "/usr/bin/node", nil }
	a.sup.cfg.Agy = "/usr/local/bin/agy"
	a.sup.cfg.OpenCode = "/usr/local/bin/opencode"
	a.sup.cfg.CodexAcp = "/usr/local/bin/codex-acp"
	a.sup.cfg.AgyRunnerCode = "agyhash"
	a.sup.cfg.AccountInfo = func(name string) (AccountMeta, bool, error) {
		if name == "or" {
			return AccountMeta{Kind: "openai", APIKeySet: true}, true, nil
		}
		return AccountMeta{}, false, nil
	}
	a.sup.cfg.SessionEnv = func(store.RunnerSession) map[string]string {
		return map[string]string{
			"CCMUX_PANE_ID":           "pane-radar",
			"ANTHROPIC_BASE_URL":      "http://127.0.0.1:7901/llm/pane/pane-radar",
			"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-ccmux-proxy",
		}
	}

	loadoutJSON := []byte(`{"pluginDirs":["/agents/radar"],"enabledPlugins":{},"skills":[],"deniedServers":[],"connectors":false,"mcp":{}}`)
	cases := []struct {
		name     string
		sdk      string
		route    string
		model    string
		wantFlag string
		wantEnv  map[string]string
	}{
		{
			name:     "antigravity",
			sdk:      store.SDKAntigravity,
			route:    "or", // ignored for antigravity
			model:    "gemini-4-neon",
			wantFlag: "--agy /usr/local/bin/agy",
		},
		{
			name:     "opencode pinned",
			sdk:      store.SDKOpenCode,
			route:    "or",
			model:    "openai/gpt-5",
			wantFlag: "--runtime opencode --opencode /usr/local/bin/opencode",
			wantEnv: map[string]string{
				"CCMUX_OPENCODE_PROXY_URL":     "http://127.0.0.1:7901/llm/pane/pane-radar",
				"CCMUX_OPENCODE_PROXY_KIND":    "openai",
				"CCMUX_OPENCODE_PROXY_ACCOUNT": "or",
			},
		},
		{
			name:     "codex pinned",
			sdk:      store.SDKCodex,
			route:    "or",
			model:    "gpt-5.3-codex",
			wantFlag: "--runtime codex --codex-acp /usr/local/bin/codex-acp",
			wantEnv: map[string]string{
				"CCMUX_CODEX_PROXY_URL":     "http://127.0.0.1:7901/llm/pane/pane-radar",
				"CCMUX_CODEX_PROXY_ACCOUNT": "or",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a.start = AgentStart{
				SDK:     tc.sdk,
				Env:     map[string]string{"KB_TOKEN": "tok1"},
				Model:   tc.model,
				Version: "2.0.0",
				Route:   tc.route,
				Brief:   "# Role\nDo the work.\n",
				Loadout: loadoutJSON,
				Rules:   []byte(`{"tools":{"webfetch":"deny"}}`),
				AddDirs: []string{"/repo/app", "/w/shared"},
			}
			// Row SDK deliberately left empty (claude) to prove Config.Agent is the source of truth.
			sess := store.RunnerSession{ID: "ag-" + tc.sdk, Name: "radar", Cwd: "/w/agents/radar", Kind: store.SessionAgent, PaneID: "pane-radar", PermissionMode: "default"}
			sp, err := a.sup.cfg.BuildSpec(sess, a.paths)
			if err != nil {
				t.Fatalf("BuildSpec(%s): %v", tc.sdk, err)
			}
			if sp.SDK != tc.sdk || sp.Script != "/bin/agy-serve.mjs" || sp.AgentVersion != "2.0.0" {
				t.Fatalf("spec = %+v", sp)
			}
			args := strings.Join(sp.Args, " ")
			for _, want := range []string{
				tc.wantFlag,
				"--model " + tc.model,
				"--peers-command /bin/ccmux-peers",
				"--add-dir /repo/app",
				"--add-dir /w/shared",
				"--system-prompt-file " + a.paths.BriefFile(sess.ID),
				"--loadout " + a.paths.LoadoutFile(sess.ID),
				`--rules {"tools":{"webfetch":"deny"}}`,
			} {
				if !strings.Contains(args, want) {
					t.Errorf("missing %q in args: %s", want, args)
				}
			}
			env := envSliceToMap(sp.Env)
			if env["KB_TOKEN"] != "tok1" {
				t.Errorf("missing agent .env var: %v", env)
			}
			if _, hasAnthropic := env["ANTHROPIC_BASE_URL"]; hasAnthropic {
				t.Errorf("non-Claude agent spec must strip ANTHROPIC_BASE_URL: %v", env)
			}
			for k, v := range tc.wantEnv {
				if env[k] != v {
					t.Errorf("env[%s] = %q, want %q", k, env[k], v)
				}
			}
			if tc.sdk == store.SDKAntigravity && sp.LLMAccount != "" {
				t.Errorf("antigravity must clear LLMAccount, got %q", sp.LLMAccount)
			}
		})
	}
}

func TestAgentBuildSpecWalledNonClaudeUsesAgentSrtSpecAndFailsClosed(t *testing.T) {
	a := newAgentRig(t)
	a.sup.cfg.AgySidecar = func() (string, string, error) { return "/bin/agy-serve.mjs", "/usr/bin/node", nil }
	a.sup.cfg.CodexAcp = "/usr/local/bin/codex-acp"
	a.sup.cfg.SrtWrap = func() (string, string, error) { return "/bin/srtwrap.mjs", "/usr/bin/node", nil }
	a.sup.cfg.SrtCode = "srthash"
	a.sup.cfg.SrtEnv = func(sess store.RunnerSession, paths Paths) map[string]string {
		return map[string]string{"CODEX_HOME": paths.OwnDir(sess.ID) + "/codex", "CODEX_ACP_EXTERNAL_SANDBOX": "true"}
	}
	a.start = AgentStart{
		SDK:        store.SDKCodex,
		Model:      "gpt-5.3-codex",
		Version:    "1.5.0",
		Brief:      "# Role\n",
		Loadout:    []byte(`{"pluginDirs":[],"enabledPlugins":{},"skills":[],"deniedServers":[],"connectors":false,"mcp":{}}`),
		Rules:      []byte(`{"tools":{"bash":"ask"}}`),
		Walls:      true,
		WriteRoots: []string{"/w/agents/radar", "/w/shared/radar"},
		EnvExec:    []string{"/ccmuxd", "env-exec", "-f", "/w/agents/radar/.env", "--"},
	}

	// Without AgentSrtSpec wired: fail closed.
	sess := store.RunnerSession{ID: "ag-wall", Name: "radar", Cwd: "/w/agents/radar", Kind: store.SessionAgent, PaneID: "pane-radar", PermissionMode: "default"}
	if _, err := a.sup.cfg.BuildSpec(sess, a.paths); err == nil || !strings.Contains(err.Error(), "srt sandbox") {
		t.Fatalf("walled agent without AgentSrtSpec must fail closed, got %v", err)
	}

	// When AgentSrtSpec returns an error: fail closed.
	a.sup.cfg.AgentSrtSpec = func(store.RunnerSession, Paths, []string) (*walls.SrtSpec, error) {
		return nil, errors.New("bwrap not ready")
	}
	if _, err := a.sup.cfg.BuildSpec(sess, a.paths); err == nil || !strings.Contains(err.Error(), "bwrap not ready") {
		t.Fatalf("walled agent with failing AgentSrtSpec must fail closed, got %v", err)
	}

	// With healthy AgentSrtSpec: wraps in srt, allows reading Brief/Loadout, redirects state/socket, omits --permission-mode on Codex.
	var gotRoots []string
	a.sup.cfg.AgentSrtSpec = func(s store.RunnerSession, paths Paths, roots []string) (*walls.SrtSpec, error) {
		gotRoots = append([]string(nil), roots...)
		return &walls.SrtSpec{
			AllowWrite:           append([]string{"/tmp"}, roots...),
			AllowedLoopbackPorts: []int{7900},
			AllowPublicInternet:  true,
		}, nil
	}
	sp, err := a.sup.cfg.BuildSpec(sess, a.paths)
	if err != nil {
		t.Fatalf("walled BuildSpec: %v", err)
	}
	if !slices.Equal(gotRoots, []string{"/w/agents/radar", "/w/shared/radar"}) {
		t.Fatalf("AgentSrtSpec roots = %v", gotRoots)
	}
	if sp.Srt == nil || sp.SrtSpec == nil || sp.SandboxMode != string(walls.RepoModeStrict) {
		t.Fatalf("expected srt spec and strict mode: srt=%+v mode=%q", sp.Srt, sp.SandboxMode)
	}
	if !slices.Contains(sp.SrtSpec.AllowRead, a.paths.BriefFile(sess.ID)) || !slices.Contains(sp.SrtSpec.AllowRead, a.paths.LoadoutFile(sess.ID)) {
		t.Errorf("AllowRead missing BriefFile/LoadoutFile: %v", sp.SrtSpec.AllowRead)
	}
	args := strings.Join(sp.Args, " ")
	if !strings.Contains(args, "--state "+a.paths.WalledStateFile(sess.ID)) || !strings.Contains(args, "--socket "+a.paths.WalledSocket(sess.ID)) {
		t.Errorf("walled paths not applied: %s", args)
	}
	if !strings.Contains(args, `--rules {"tools":{"bash":"ask"}}`) {
		t.Errorf("a walled agent starts without its base's rules: %s", args)
	}
	if strings.Contains(args, "--permission-mode") {
		t.Errorf("walled Codex must omit --permission-mode default so external sandbox works: %s", args)
	}
	if env := envSliceToMap(sp.Env); env["CODEX_ACP_EXTERNAL_SANDBOX"] != "true" {
		t.Errorf("SrtEnv not merged: %v", env)
	}
	if !slices.Equal(sp.EnvExec, a.start.EnvExec) {
		t.Errorf("its .env files are not loaded inside the walls: %v", sp.EnvExec)
	}
}

func TestAgentSwitchSDKWhileAsleepRotatesConversation(t *testing.T) {
	a := newAgentRig(t)
	a.sup.cfg.AgySidecar = func() (string, string, error) { return "/bin/agy-serve.mjs", "/usr/bin/node", nil }
	a.sup.cfg.Agy = "/usr/local/bin/agy"
	var synced []string
	a.sup.cfg.SyncPaneRoute = func(paneID, route string) error {
		synced = append(synced, paneID+"="+route)
		return nil
	}
	a.start.Route = "zai"
	sess, err := a.sup.Create(agentSession())
	if err != nil {
		t.Fatal(err)
	}
	origConv := sess.ConversationID()
	if err := a.sup.Sleep(sess.ID, false); err != nil {
		t.Fatal(err)
	}

	// Base switches from claude to antigravity while asleep, and a bus message wakes it directly.
	a.start = AgentStart{
		SDK:     store.SDKAntigravity,
		Model:   "gemini-4-neon",
		Version: "2.0.0",
		Brief:   "# Agy\n",
	}
	if _, err := a.sup.Send(sess.ID, "bus wake", "hq"); err != nil {
		t.Fatal(err)
	}
	a.reconcile()

	row, _ := a.st.RunnerSession(sess.ID)
	if row.SDK != store.SDKAntigravity {
		t.Fatalf("row.SDK = %q, want antigravity", row.SDK)
	}
	if row.Conversation == "" || row.Conversation == origConv {
		t.Fatalf("expected rotated conversation on SDK switch: orig=%q now=%q", origConv, row.Conversation)
	}
	if len(row.Left) != 1 || row.Left[0].ID != origConv || row.Left[0].SDK != store.SDKClaude {
		t.Fatalf("expected old claude conversation in Left: %+v", row.Left)
	}
	sp, _ := argsOf(t, a.rig, sess.ID)
	if sp.SDK != store.SDKAntigravity || sp.Script != "/bin/agy-serve.mjs" {
		t.Fatalf("new spec = %+v", sp)
	}
	if len(synced) < 2 || synced[len(synced)-1] != "pane-radar=" {
		t.Fatalf("switching to antigravity must clear old pane LLM route: %v", synced)
	}
}

// srtwrap runs outside the walls with Spec.Env, so a walled agent's .env
// files are loaded by a command inside them.
func TestExecCommandLoadsAWalledAgentsEnvInsideTheSandbox(t *testing.T) {
	specFile := filepath.Join(t.TempDir(), "sandbox.json")
	if err := os.WriteFile(specFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	sp := Spec{
		Node: "/n", Script: "/s.mjs", Args: []string{"--x", "1"},
		EnvExec: []string{"/ccmuxd", "env-exec", "-f", "/h/.env", "--"},
		Srt:     &SrtExec{Node: "/wn", Script: "/wrap.mjs", SpecFile: specFile},
	}
	_, argv, err := execCommand(sp)
	if err != nil {
		t.Fatal(err)
	}
	want := "/wn /wrap.mjs --spec " + specFile + " -- /ccmuxd env-exec -f /h/.env -- /n /s.mjs serve --x 1"
	if got := strings.Join(argv, " "); got != want {
		t.Fatalf("argv = %s\nwant   %s", got, want)
	}
}
