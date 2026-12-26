package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

func repoSandboxReq(t *testing.T, s *Server, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.RemoteAddr = "127.0.0.1:42424"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestRepoSandboxRoutes_RoundTripValidationAndGuards(t *testing.T) {
	repo := t.TempDir()
	s, _, st := sessionsServer(t, repo)

	// Unwired store answers 503.
	if w := repoSandboxReq(t, s, "GET", "/v1/workspaces/ws-app/sandbox", "", nil); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired GET: got %d %s", w.Code, w.Body.String())
	}

	s.SetRepoSandbox(st)
	s.SetSandbox(&fakeSandbox{host: walls.Host{Walls: true, Srt: true, Bwrap: true, Socat: true}})

	// Default view before any save.
	w := repoSandboxReq(t, s, "GET", "/v1/workspaces/ws-app/sandbox", "", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET default: %d %s", w.Code, w.Body.String())
	}
	var view repoSandboxView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Policy.Mode != walls.RepoModeStandard || view.Defaults.Mode != walls.RepoModeStandard || view.GlobalOn || !view.HostReady {
		t.Fatalf("unexpected default view: %+v", view)
	}

	// Enable global sandbox and save a per-repo policy.
	set := walls.Defaults()
	set.On = true
	if err := s.mgr.SetSandbox(set); err != nil {
		t.Fatal(err)
	}
	body := `{"mode":"strict","extraWrite":["/opt/extra"],"allowedPorts":[5432,3000],"allowedHosts":["api.internal.test"],"denyRepoEnv":true}`
	w = repoSandboxReq(t, s, "PUT", "/v1/workspaces/ws-app/sandbox", body, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT valid: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Policy.Mode != walls.RepoModeStrict || !view.Policy.DenyRepoEnv || !view.GlobalOn || !view.HostReady ||
		!slices.Equal(view.Policy.AllowedPorts, []int{3000, 5432}) ||
		!slices.Equal(view.Policy.ExtraWrite, []string{"/opt/extra"}) ||
		!slices.Equal(view.Policy.AllowedHosts, []string{"api.internal.test"}) {
		t.Fatalf("unexpected saved view: %+v", view)
	}

	// Invalid inputs rejected with 400.
	for name, bad := range map[string]string{
		"bad mode":     `{"mode":"nope"}`,
		"bad port":     `{"mode":"standard","allowedPorts":[70000]}`,
		"bad path":     `{"mode":"standard","extraWrite":["/"]}`,
		"bad host":     `{"mode":"standard","allowedHosts":["http://evil.example"]}`,
		"invalid json": `{bad`,
	} {
		w := repoSandboxReq(t, s, "PUT", "/v1/workspaces/ws-app/sandbox", bad, nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d %s", name, w.Code, w.Body.String())
		}
	}

	// Unknown workspace -> 404.
	if w := repoSandboxReq(t, s, "GET", "/v1/workspaces/missing/sandbox", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("missing ws: want 404, got %d", w.Code)
	}

	// Role agent workspace -> 400.
	agentWS := &model.Workspace{ID: "ws-agent", Name: "radar", RepoPath: filepath.Join(t.TempDir(), "radar"), Agent: "radar", Status: "running"}
	if err := st.SaveWorkspace(agentWS); err != nil {
		t.Fatal(err)
	}
	if err := s.mgr.Start(); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "PUT"} {
		w := repoSandboxReq(t, s, method, "/v1/workspaces/ws-agent/sandbox", `{"mode":"off"}`, nil)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s agent ws: want 400, got %d %s", method, w.Code, w.Body.String())
		}
	}
}

func TestRepoSandboxRoutes_RequireDaemonAPIToken(t *testing.T) {
	repo := t.TempDir()
	s, _, st := sessionsServer(t, repo)
	s.SetRepoSandbox(st)
	s.SetSandbox(&fakeSandbox{host: walls.Host{Walls: true, Srt: true, Bwrap: true, Socat: true}})
	s.SetAPIToken("secret-daemon-token")

	// Local requests without the daemon API token must be refused (401).
	for _, method := range []string{"GET", "PUT"} {
		w := repoSandboxReq(t, s, method, "/v1/workspaces/ws-app/sandbox", `{"mode":"off"}`, nil)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s without token: want 401, got %d %s", method, w.Code, w.Body.String())
		}
		// Wrong token / pane token must also be refused.
		w = repoSandboxReq(t, s, method, "/v1/workspaces/ws-app/sandbox", `{"mode":"off"}`, map[string]string{"Authorization": "Bearer wrong-token"})
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s with wrong token: want 401, got %d %s", method, w.Code, w.Body.String())
		}
	}

	// Valid daemon API token succeeds.
	hdr := map[string]string{"Authorization": "Bearer secret-daemon-token"}
	if w := repoSandboxReq(t, s, "GET", "/v1/workspaces/ws-app/sandbox", "", hdr); w.Code != http.StatusOK {
		t.Fatalf("GET with daemon token: want 200, got %d %s", w.Code, w.Body.String())
	}
	if w := repoSandboxReq(t, s, "PUT", "/v1/workspaces/ws-app/sandbox", `{"mode":"off"}`, hdr); w.Code != http.StatusOK {
		t.Fatalf("PUT with daemon token: want 200, got %d %s", w.Code, w.Body.String())
	}
}

type fakeSandboxWithMeta struct {
	fakeSandbox
	mode, sig string
	globalOn  bool
	metaErr   error
}

func (f *fakeSandboxWithMeta) SessionSandboxMeta(store.RunnerSession) (string, string, bool, error) {
	return f.mode, f.sig, f.globalOn, f.metaErr
}

func TestListSessions_ExposesSandboxModeStaleAndGlobalOn(t *testing.T) {
	repo := t.TempDir()
	s, sup, st := sessionsServer(t, repo)
	s.SetRunners(sup, st)
	if err := st.AddRunnerSession(store.RunnerSession{
		ID: "s1", WorkspaceID: "ws-app", Kind: store.SessionLead, Cwd: repo, Wanted: store.SessionRunning,
	}); err != nil {
		t.Fatal(err)
	}
	set := walls.Defaults()
	set.On = true
	if err := s.mgr.SetSandbox(set); err != nil {
		t.Fatal(err)
	}
	sb := &fakeSandboxWithMeta{
		fakeSandbox: fakeSandbox{host: walls.Host{Walls: true, Srt: true, Bwrap: true, Socat: true}},
		mode:        "standard",
		sig:         "sig-new",
		globalOn:    true,
	}
	s.SetSandbox(sb)
	sup.sandboxApplied = map[string][2]string{"s1": {"off", "sig-old"}}

	w := callSessions(t, s, "GET", "/v1/sessions", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/sessions: %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Sessions        []sessionView `json:"sessions"`
		SandboxGlobalOn bool          `json:"sandboxGlobalOn"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.SandboxGlobalOn || len(out.Sessions) != 1 {
		t.Fatalf("unexpected response: %+v", out)
	}
	if out.Sessions[0].SandboxMode != "off" || !out.Sessions[0].SandboxStale {
		t.Fatalf("want sandboxMode=off sandboxStale=true, got %+v", out.Sessions[0])
	}

	// Matching signature clears sandboxStale.
	sup.sandboxApplied["s1"] = [2]string{"standard", "sig-new"}
	w = callSessions(t, s, "GET", "/v1/sessions", "")
	out = struct {
		Sessions        []sessionView `json:"sessions"`
		SandboxGlobalOn bool          `json:"sandboxGlobalOn"`
	}{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Sessions[0].SandboxMode != "standard" || out.Sessions[0].SandboxStale {
		t.Fatalf("want sandboxMode=standard sandboxStale=false, got %+v", out.Sessions[0])
	}
}
