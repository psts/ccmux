package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/store"
)

type stubSDKCatalog struct {
	agy      bool
	opencode bool
	codex    bool
}

func (c stubSDKCatalog) Available(sdk string) bool {
	switch store.NormalizeSDK(sdk) {
	case store.SDKClaude:
		return true
	case store.SDKAntigravity:
		return c.agy
	case store.SDKOpenCode:
		return c.opencode
	case store.SDKCodex:
		return c.codex
	default:
		return false
	}
}

func (c stubSDKCatalog) List(context.Context) []SDKInfo {
	return []SDKInfo{
		{ID: store.SDKClaude, Name: "Claude", Available: true},
		{
			ID: store.SDKAntigravity, Name: "Antigravity", Available: c.agy, Version: "1.5.25",
			Models: []agent.AgyModelInfo{{Value: "gemini-4-neon", Name: "Gemini 4 Neon", Model: "gemini-4-neon", Efforts: []string{"low", "medium", "high"}}},
		},
		{
			ID: store.SDKOpenCode, Name: "OpenCode", Available: c.opencode, Version: "opencode v2.2.5",
			Models: []agent.AgyModelInfo{{Value: "opencode/deepseek-v4.1-flash-free", Name: "opencode/deepseek-v4.1-flash-free", Model: "opencode/deepseek-v4.1-flash-free"}},
		},
		{
			ID: store.SDKCodex, Name: "Codex", Available: c.codex, Version: "@agentclientprotocol/codex-acp 2.18.0",
			Models: []agent.AgyModelInfo{{Value: "gpt-6-astra", Name: "GPT-6-Astra", Model: "gpt-6-astra", Efforts: []string{"low", "medium", "high", "ultra"}}},
		},
	}
}

func TestListSDKsAndSetRunnerSDK(t *testing.T) {
	srv, fr, _ := sessionsServer(t, t.TempDir())
	srv.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true, codex: true})

	// GET /v1/sdks returns all four SDKs with models.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/sdks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/sdks: %d %s", rec.Code, rec.Body.String())
	}
	var listOut struct {
		SDKs []SDKInfo `json:"sdks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listOut); err != nil || len(listOut.SDKs) != 4 || !listOut.SDKs[1].Available || !listOut.SDKs[2].Available || !listOut.SDKs[3].Available {
		t.Fatalf("unexpected /v1/sdks: %+v err=%v", listOut, err)
	}

	// POST /v1/sessions/s1/sdk accepts antigravity.
	req := httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"antigravity","model":"gemini-4-neon"}`))
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /sdk: %d %s", rec.Code, rec.Body.String())
	}
	if len(fr.models) != 1 || fr.models[0] != "antigravity:gemini-4-neon" {
		t.Fatalf("expected SetSDK call, got %v", fr.models)
	}

	// POST /v1/sessions/s1/sdk accepts opencode.
	req = httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"opencode","model":"opencode/deepseek-v4.1-flash-free"}`))
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /sdk opencode: %d %s", rec.Code, rec.Body.String())
	}
	if len(fr.models) != 2 || fr.models[1] != "opencode:opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("expected opencode SetSDK call, got %v", fr.models)
	}

	// POST /v1/sessions/s1/sdk accepts codex.
	req = httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"codex","model":"gpt-6-astra"}`))
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /sdk codex: %d %s", rec.Code, rec.Body.String())
	}
	if len(fr.models) != 3 || fr.models[2] != "codex:gpt-6-astra" {
		t.Fatalf("expected codex SetSDK call, got %v", fr.models)
	}

	// Unknown SDK -> 400.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"bogus"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown sdk: got %d, want 400", rec.Code)
	}

	// Unavailable Antigravity -> 409 with Antigravity message.
	srv.SetSDKCatalog(stubSDKCatalog{agy: false, opencode: false, codex: false})
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"antigravity"}`)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Antigravity") {
		t.Fatalf("unavailable antigravity: got %d %s", rec.Code, rec.Body.String())
	}

	// Unavailable OpenCode -> 409 with OpenCode-specific message.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"opencode"}`)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "OpenCode (opencode) is not installed on this host") {
		t.Fatalf("unavailable opencode: got %d %s", rec.Code, rec.Body.String())
	}

	// Unavailable Codex -> 409 with Codex-specific message.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"codex"}`)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Codex (codex-acp) is not installed on this host") {
		t.Fatalf("unavailable codex: got %d %s", rec.Code, rec.Body.String())
	}
}

type accountRows struct {
	sessions map[string]*store.RunnerSession
}

func (r *accountRows) RunnerSessions() ([]store.RunnerSession, error) {
	out := make([]store.RunnerSession, 0, len(r.sessions))
	for _, s := range r.sessions {
		out = append(out, *s)
	}
	return out, nil
}
func (r *accountRows) RunnerSession(id string) (*store.RunnerSession, error) {
	return r.sessions[id], nil
}
func (r *accountRows) UndeliveredPrompts(string) ([]store.InboxPrompt, error)  { return nil, nil }
func (r *accountRows) OpenSessionCards(string) ([]store.SessionCard, error)    { return nil, nil }
func (r *accountRows) SetSessionCardState(string, string, string, int64) error { return nil }
func (r *accountRows) RunnerLead(string) (*store.RunnerSession, error)         { return nil, nil }
func (r *accountRows) AgentSession(string) (*store.RunnerSession, error)       { return nil, nil }
func (r *accountRows) SetRunnerSessionTitle(string, string, int64) error       { return nil }
func (r *accountRows) SetRunnerSessionGoal(string, string, int64) error        { return nil }
func (r *accountRows) RunnerPlanners() ([]store.RunnerSession, error)          { return nil, nil }
func (r *accountRows) LastPlannerRun(string) (string, string, error)           { return "", "", nil }

func TestCreateSessionWithLLMAccountAndSetRunnerAccount(t *testing.T) {
	repo := t.TempDir()
	srv, fr, st := sessionsServer(t, repo)
	srv.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true, codex: true})
	llm := llmproxy.New(st)
	accs := []llmproxy.Account{
		{Name: "openrouter", Kind: "openai", BaseURL: "https://openrouter.ai/api", APIKey: "sk-or-secret", ManualOnly: true},
		{Name: "zai", Kind: "anthropic", BaseURL: "https://api.z.ai/api/anthropic", APIKey: "sk-zai-secret", ManualOnly: true},
		{Name: "sub", Kind: "claude", BaseURL: "https://api.anthropic.com", APIKey: "sk-ant-oat01-sub"},
		{Name: "ollama-keyless", Kind: "openai", BaseURL: "http://127.0.0.1:11434/v1"},
		{Name: "cx", Kind: "codex"},
		{Name: "mer", Kind: "meridian", APIKey: "sk-ant-oat01-mer"},
	}
	if err := llm.Apply(&accs, nil); err != nil {
		t.Fatal(err)
	}
	srv.SetLLMProxy(llm)

	rows := &accountRows{sessions: map[string]*store.RunnerSession{
		"s-claude": {ID: "s-claude", Cwd: repo, PaneID: "pane-claude", WorkspaceID: "ws-app", SDK: store.SDKClaude, LLMAccount: "openrouter"},
		"s-oc":     {ID: "s-oc", Cwd: repo, PaneID: "pane-oc", WorkspaceID: "ws-app", SDK: store.SDKOpenCode},
		"s-codex":  {ID: "s-codex", Cwd: repo, PaneID: "pane-codex", WorkspaceID: "ws-app", SDK: store.SDKCodex},
		"s-agy":    {ID: "s-agy", Cwd: repo, PaneID: "pane-agy", WorkspaceID: "ws-app", SDK: store.SDKAntigravity},
		"s-agent":  {ID: "s-agent", Cwd: repo, PaneID: "pane-agent", WorkspaceID: "ws-app", Kind: store.SessionAgent, SDK: store.SDKClaude},
	}}
	srv.SetRunners(fr, rows)

	// 1. POST /v1/sessions with llmAccount on Antigravity -> 400.
	w := callSessions(t, srv, http.MethodPost, "/v1/sessions", `{"cwd":"`+repo+`","sdk":"antigravity","llmAccount":"openrouter"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Antigravity") {
		t.Fatalf("Antigravity with llmAccount: got %d %s, want 400", w.Code, w.Body.String())
	}

	// 2. POST /v1/sessions with unknown llmAccount -> 400.
	w = callSessions(t, srv, http.MethodPost, "/v1/sessions", `{"cwd":"`+repo+`","llmAccount":"does-not-exist"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown llmAccount: got %d %s, want 400", w.Code, w.Body.String())
	}

	// 3. POST /v1/sessions with codex or meridian account on Claude -> 400.
	for _, bad := range []string{"cx", "mer"} {
		w = callSessions(t, srv, http.MethodPost, "/v1/sessions", `{"cwd":"`+repo+`","llmAccount":"`+bad+`"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s llmAccount on Claude: got %d %s, want 400", bad, w.Code, w.Body.String())
		}
	}

	// 3b. OpenCode accepts keyed openai/anthropic/claude, refuses keyless/codex/meridian.
	for _, good := range []string{"openrouter", "zai", "sub"} {
		w = callSessions(t, srv, http.MethodPost, "/v1/sessions", `{"workspaceId":"ws-app","kind":"coworker","sdk":"opencode","llmAccount":"`+good+`","model":"m1"}`)
		if w.Code != http.StatusCreated {
			t.Fatalf("OpenCode coworker with %s: got %d %s, want 201", good, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("OpenCode session create leaked API key")
		}
	}
	for _, bad := range []string{"ollama-keyless", "cx", "mer"} {
		w = callSessions(t, srv, http.MethodPost, "/v1/sessions", `{"workspaceId":"ws-app","kind":"coworker","sdk":"opencode","llmAccount":"`+bad+`"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("OpenCode coworker with %s: got %d %s, want 400", bad, w.Code, w.Body.String())
		}
	}

	// 3c. Codex accepts keyed openai, refuses anthropic/claude/keyless/codex/meridian.
	w = callSessions(t, srv, http.MethodPost, "/v1/sessions", `{"workspaceId":"ws-app","kind":"coworker","sdk":"codex","llmAccount":"openrouter","model":"deepseek/deepseek-chat"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("Codex coworker with openrouter: got %d %s, want 201", w.Code, w.Body.String())
	}
	for _, bad := range []string{"zai", "sub", "ollama-keyless", "cx", "mer"} {
		w = callSessions(t, srv, http.MethodPost, "/v1/sessions", `{"workspaceId":"ws-app","kind":"coworker","sdk":"codex","llmAccount":"`+bad+`"}`)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("Codex coworker with %s: got %d %s, want 400", bad, w.Code, w.Body.String())
		}
	}

	// 3d. POST /v1/sessions/{id}/account works on OpenCode and Codex sessions.
	if w := callSessions(t, srv, http.MethodPost, "/v1/sessions/s-oc/account", `{"account":"zai","model":"glm-4.7"}`); w.Code != http.StatusOK {
		t.Fatalf("POST /v1/sessions/s-oc/account zai: got %d %s, want 200", w.Code, w.Body.String())
	}
	if w := callSessions(t, srv, http.MethodPost, "/v1/sessions/s-oc/account", `{"account":"ollama-keyless"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("POST /v1/sessions/s-oc/account keyless: got %d %s, want 400", w.Code, w.Body.String())
	}
	if w := callSessions(t, srv, http.MethodPost, "/v1/sessions/s-codex/account", `{"account":"openrouter","model":"deepseek/deepseek-chat"}`); w.Code != http.StatusOK {
		t.Fatalf("POST /v1/sessions/s-codex/account openrouter: got %d %s, want 200", w.Code, w.Body.String())
	}
	if w := callSessions(t, srv, http.MethodPost, "/v1/sessions/s-codex/account", `{"account":"zai"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("POST /v1/sessions/s-codex/account anthropic: got %d %s, want 400", w.Code, w.Body.String())
	}
	fr.accounts = nil

	// 4. POST /v1/sessions (coworker) with valid llmAccount -> 201, sets pane route, never leaks API key.
	w = callSessions(t, srv, http.MethodPost, "/v1/sessions", `{"workspaceId":"ws-app","kind":"coworker","llmAccount":"openrouter","model":"deepseek/deepseek-chat"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create coworker with llmAccount: got %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "sk-or-secret") {
		t.Fatal("session create response leaked API key")
	}
	var created struct {
		LLMAccount string `json:"llmAccount"`
		PaneID     string `json:"paneId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.LLMAccount != "openrouter" {
		t.Fatalf("created view = %s, want llmAccount=openrouter", w.Body.String())
	}
	routes, _ := llm.PaneRoutes()
	if routes[created.PaneID] != "openrouter" {
		t.Fatalf("pane route after create = %q, want openrouter", routes[created.PaneID])
	}

	// 5. GET /v1/sessions includes llmAccount in the session view.
	w = callSessions(t, srv, http.MethodGet, "/v1/sessions", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"llmAccount":"openrouter"`) {
		t.Fatalf("GET /v1/sessions missing llmAccount: %d %s", w.Code, w.Body.String())
	}

	// 6. POST /v1/sessions/{id}/account validations: role agent -> 409, non-Claude with non-empty -> 400, unknown account -> 400, missing session -> 404.
	if w := callSessions(t, srv, http.MethodPost, "/v1/sessions/s-agent/account", `{"account":"zai"}`); w.Code != http.StatusConflict {
		t.Fatalf("role agent /account: got %d %s, want 409", w.Code, w.Body.String())
	}
	if w := callSessions(t, srv, http.MethodPost, "/v1/sessions/s-agy/account", `{"account":"zai"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("non-Claude non-empty /account: got %d %s, want 400", w.Code, w.Body.String())
	}
	if w := callSessions(t, srv, http.MethodPost, "/v1/sessions/s-claude/account", `{"account":"ghost"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown account /account: got %d %s, want 400", w.Code, w.Body.String())
	}
	if w := callSessions(t, srv, http.MethodPost, "/v1/sessions/missing/account", `{"account":"zai"}`); w.Code != http.StatusNotFound {
		t.Fatalf("missing session /account: got %d %s, want 404", w.Code, w.Body.String())
	}

	// 7. POST /v1/sessions/s-claude/account pins account + model, returns restart hint, and leaves live pane route untouched until restart.
	if err := llm.SetPaneRoute("pane-claude", "openrouter"); err != nil {
		t.Fatal(err)
	}
	w = callSessions(t, srv, http.MethodPost, "/v1/sessions/s-claude/account", `{"account":"zai","model":"glm-4.7"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /account zai: got %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"restart":"/v1/sessions/s-claude/restart"`) || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
		t.Fatalf("unexpected /account response: %s", w.Body.String())
	}
	if len(fr.accounts) != 1 || fr.accounts[0] != "zai:glm-4.7" {
		t.Fatalf("expected SetAccount(zai:glm-4.7), got %v", fr.accounts)
	}
	routes, _ = llm.PaneRoutes()
	if routes["pane-claude"] != "openrouter" {
		t.Fatalf("pane-claude route changed before restart: got %q, want openrouter", routes["pane-claude"])
	}

	// 8. POST /v1/sessions/s-claude/sdk switching away from Claude leaves live pane route untouched until restart.
	w = callSessions(t, srv, http.MethodPost, "/v1/sessions/s-claude/sdk", `{"sdk":"antigravity","model":"gemini-4-neon"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /sdk antigravity: got %d %s", w.Code, w.Body.String())
	}
	routes, _ = llm.PaneRoutes()
	if routes["pane-claude"] != "openrouter" {
		t.Fatalf("switching SDK should not mutate live pane-claude route before restart, got %v", routes)
	}

	// 9. Clearing account (account: "") on non-Claude session is accepted.
	w = callSessions(t, srv, http.MethodPost, "/v1/sessions/s-agy/account", `{"account":""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("clearing /account on non-Claude: got %d %s, want 200", w.Code, w.Body.String())
	}
}

func TestDefaultSessionSDK_SettingsLeadCreateEnsureLeadAndRename(t *testing.T) {
	repo := t.TempDir()
	srv, fr, st := sessionsServer(t, repo)

	// 1. GET /v1/settings defaults to "claude".
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/settings: %d %s", rec.Code, rec.Body.String())
	}
	var gotSettings struct {
		DefaultSessionSDK string `json:"defaultSessionSdk"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &gotSettings); err != nil || gotSettings.DefaultSessionSDK != store.SDKClaude {
		t.Fatalf("defaultSessionSdk = %q (err=%v), want claude", gotSettings.DefaultSessionSDK, err)
	}

	// 2. PUT /v1/settings rejects unknown (400) and unavailable (409) SDKs.
	w := callSessions(t, srv, http.MethodPut, "/v1/settings", `{"defaultSessionSdk":"bogus"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PUT unknown defaultSessionSdk = %d %s, want 400", w.Code, w.Body.String())
	}
	w = callSessions(t, srv, http.MethodPut, "/v1/settings", `{"defaultSessionSdk":"antigravity"}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("PUT unavailable defaultSessionSdk = %d %s, want 409", w.Code, w.Body.String())
	}

	// 3. With Antigravity available, PUT saves and returns it.
	srv.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true, codex: true})
	w = callSessions(t, srv, http.MethodPut, "/v1/settings", `{"defaultSessionSdk":"antigravity"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT available defaultSessionSdk = %d %s, want 200", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &gotSettings); err != nil || gotSettings.DefaultSessionSDK != store.SDKAntigravity {
		t.Fatalf("saved defaultSessionSdk = %q (err=%v), want antigravity", gotSettings.DefaultSessionSDK, err)
	}

	// 4. POST /v1/sessions with kind "lead" and empty sdk uses defaultSessionSdk ("antigravity").
	w = callSessions(t, srv, http.MethodPost, "/v1/sessions", `{"cwd":"`+repo+`","workspaceId":"ws-app","kind":"lead"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST lead with empty sdk = %d %s, want 201", w.Code, w.Body.String())
	}
	var created struct {
		ID  string `json:"id"`
		SDK string `json:"sdk"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.SDK != store.SDKAntigravity {
		t.Fatalf("created lead sdk = %q (err=%v), want antigravity", created.SDK, err)
	}

	// 5. POST /v1/sessions/{id}/title renames the lead and persists its title.
	srv.SetRunners(fr, st)
	if err := st.AddRunnerSession(store.RunnerSession{
		ID: created.ID, Cwd: repo, WorkspaceID: "ws-app", Kind: store.SessionLead, SDK: created.SDK, Wanted: store.SessionRunning,
	}); err != nil {
		t.Fatal(err)
	}
	w = callSessions(t, srv, http.MethodPost, "/v1/sessions/"+created.ID+"/title", `{"title":"Architect"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("POST lead /title = %d %s, want 200", w.Code, w.Body.String())
	}
	sess, err := st.RunnerSession(created.ID)
	if err != nil || sess == nil || sess.Title != "Architect" {
		t.Fatalf("lead title after rename = %+v (err=%v), want Architect", sess, err)
	}

	// 6. Explicit sdk "claude" overrides non-Claude defaultSessionSdk on a fresh repo.
	repo2 := t.TempDir()
	srv2, _, _ := sessionsServer(t, repo2)
	srv2.SetSDKCatalog(stubSDKCatalog{agy: true})
	if err := srv2.mgr.SetDefaultSessionSDK(store.SDKAntigravity); err != nil {
		t.Fatal(err)
	}
	w = callSessions(t, srv2, http.MethodPost, "/v1/sessions", `{"cwd":"`+repo2+`","workspaceId":"ws-app","kind":"lead","sdk":"claude"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST lead with explicit claude = %d %s, want 201", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.SDK != store.SDKClaude {
		t.Fatalf("explicit claude override got sdk = %q (err=%v), want claude", created.SDK, err)
	}

	// 7. ensureLead uses defaultSessionSdk and fails explicitly when unavailable.
	repo3 := t.TempDir()
	srv3, _, _ := sessionsServer(t, repo3)
	srv3.SetSDKCatalog(stubSDKCatalog{agy: false})
	if err := srv3.mgr.SetDefaultSessionSDK(store.SDKAntigravity); err != nil {
		t.Fatal(err)
	}
	ws3 := srv3.mgr.Workspace("ws-app")
	if _, err := srv3.ensureLead(ws3, ""); err == nil || !strings.Contains(err.Error(), "Antigravity") {
		t.Fatalf("ensureLead with unavailable default sdk = %v, want Antigravity error", err)
	}
	srv3.SetSDKCatalog(stubSDKCatalog{agy: true})
	lead3, err := srv3.ensureLead(ws3, "")
	if err != nil || lead3.SDK != store.SDKAntigravity {
		t.Fatalf("ensureLead with available antigravity = %+v (err=%v), want sdk=antigravity", lead3, err)
	}
}
