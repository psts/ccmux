package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
	"ccmux.dev/ccmuxd/internal/walls"
)

// fakeSandbox is the daemon's side of the walls: a host it answers with,
// and what it was asked.
type fakeSandbox struct {
	host    walls.Host
	fresh   []bool
	applied []walls.Settings
	err     error
}

func (f *fakeSandbox) Host(fresh bool) walls.Host {
	f.fresh = append(f.fresh, fresh)
	return f.host
}

func (f *fakeSandbox) Apply(s walls.Settings) error {
	f.applied = append(f.applied, s)
	return f.err
}

func sandboxCall(t *testing.T, s *Server, method, path, body string) (int, sandboxView, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewBufferString(body)))
	var view sandboxView
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	return rec.Code, view, rec.Body.String()
}

func TestSandbox_ReadsTheDefaultsAndTheHost(t *testing.T) {
	s := settingsServer(t)
	sb := &fakeSandbox{host: walls.Host{Caps: true, Walls: false, WallsWhy: "systemd built no walls", Fix: []string{"sudo sysctl x=0"}}}
	s.SetSandbox(sb)
	code, view, body := sandboxCall(t, s, "GET", "/v1/sandbox", "")
	if code != http.StatusOK {
		t.Fatalf("GET: %d %s", code, body)
	}
	if view.Settings.On || view.Settings.MemoryPercent != 75 || view.Settings.JobHours != 6 || view.Settings.ExtraWrite == nil {
		t.Fatalf("a daemon that never saved any has the defaults, off: %+v", view.Settings)
	}
	if view.Host.Walls || view.Host.WallsWhy != "systemd built no walls" || len(view.Host.Fix) != 1 {
		t.Fatalf("the host as the daemon found it: %+v", view.Host)
	}
	if len(sb.fresh) != 1 || sb.fresh[0] {
		t.Fatalf("a read does not start a trial unit each time: %v", sb.fresh)
	}
}

func TestSandbox_SavesAppliesTheCapsAndAsksTheHostAfreshWhenSwitchedOn(t *testing.T) {
	s := settingsServer(t)
	sb := &fakeSandbox{host: walls.Host{Caps: true, Walls: true}}
	s.SetSandbox(sb)
	code, view, body := sandboxCall(t, s, "PUT", "/v1/sandbox", `{"on":true,"memoryPercent":60,"cpuCores":1,"tasksMax":4096,"jobHours":3,"extraWrite":["/opt/cache"]}`)
	if code != http.StatusOK {
		t.Fatalf("PUT: %d %s", code, body)
	}
	if !view.Settings.On || view.Settings.MemoryPercent != 60 || len(view.Settings.ExtraWrite) != 1 {
		t.Fatalf("the answer is what was saved: %+v", view.Settings)
	}
	if len(sb.applied) != 1 || sb.applied[0].MemoryPercent != 60 {
		t.Fatalf("the units' caps follow the save: %+v", sb.applied)
	}
	if len(sb.fresh) != 1 || !sb.fresh[0] {
		t.Fatalf("switching the walls on asks the host now, so the page says at once whether it can: %v", sb.fresh)
	}
	if got, _ := s.mgr.Sandbox(); !got.On || got.CPUCores != 1 {
		t.Fatalf("stored: %+v", got)
	}
	_, view, _ = sandboxCall(t, s, "GET", "/v1/sandbox", "")
	if !view.Settings.On || view.Settings.TasksMax != 4096 {
		t.Fatalf("and read back: %+v", view.Settings)
	}
}

func TestSandbox_RefusesWhatAUnitFileCannotHold(t *testing.T) {
	s := settingsServer(t)
	sb := &fakeSandbox{}
	s.SetSandbox(sb)
	for name, body := range map[string]string{
		"no memory":       `{"memoryPercent":0,"cpuCores":1,"tasksMax":4096,"jobHours":3}`,
		"a unit line":     `{"memoryPercent":60,"cpuCores":1,"tasksMax":4096,"jobHours":3,"extraWrite":["/a\nProtectHome=no"]}`,
		"a relative path": `{"memoryPercent":60,"cpuCores":1,"tasksMax":4096,"jobHours":3,"extraWrite":["cache"]}`,
	} {
		code, _, text := sandboxCall(t, s, "PUT", "/v1/sandbox", body)
		if code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, code, text)
		}
	}
	if len(sb.applied) != 0 {
		t.Fatalf("nothing refused reaches a unit file: %+v", sb.applied)
	}
	if got, _ := s.mgr.Sandbox(); got.MemoryPercent != 75 {
		t.Fatalf("and nothing was stored: %+v", got)
	}
}

func TestSandbox_CheckAsksTheHostAgain(t *testing.T) {
	s := settingsServer(t)
	sb := &fakeSandbox{host: walls.Host{Walls: true}}
	s.SetSandbox(sb)
	code, view, _ := sandboxCall(t, s, "POST", "/v1/sandbox/check", "")
	if code != http.StatusOK || !view.Host.Walls || len(sb.fresh) != 1 || !sb.fresh[0] {
		t.Fatalf("check: %d %+v %v", code, view.Host, sb.fresh)
	}
}

func TestSandbox_ADaemonThatRunsNoUnitsSaysSo(t *testing.T) {
	s := settingsServer(t)
	for _, call := range [][2]string{{"GET", "/v1/sandbox"}, {"PUT", "/v1/sandbox"}, {"POST", "/v1/sandbox/check"}} {
		code, _, body := sandboxCall(t, s, call[0], call[1], `{}`)
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "nothing to cap or wall") {
			t.Errorf("%s %s: %d %s", call[0], call[1], code, body)
		}
	}
}

func TestSandbox_UnreadableSettingsAreAnErrorNeverTheDefaults(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	// A row another build wrote, which this one cannot read.
	if err := st.SetSetting("sandbox", "{not json"); err != nil {
		t.Fatal(err)
	}
	s := &Server{mgr: manager.New(context.Background(), &tmux.Server{Socket: "unused"}, st)}
	s.SetSandbox(&fakeSandbox{})
	if _, err := s.mgr.Sandbox(); err == nil {
		t.Fatal("a garbled row must not read as the defaults")
	}
	code, _, body := sandboxCall(t, s, "GET", "/v1/sandbox", "")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("a page that showed \"off\" and saved would switch the walls off: %d %s", code, body)
	}
}

func sandboxSessionServer(t *testing.T, violationsFile, controlSocket string) *Server {
	t.Helper()
	s := settingsServer(t)
	sup := &fakeRunners{violationsFile: violationsFile, controlSocket: controlSocket}
	s.SetRunners(sup, fakeRunnerRows{})
	return s
}

func TestSessionSandboxViolations_EmptyMissingAnd404(t *testing.T) {
	s := sandboxSessionServer(t, filepath.Join(t.TempDir(), "missing.jsonl"), "")

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/sessions/unknown/sandbox-violations", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session: want 404, got %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/sessions/s1/sandbox-violations", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("missing file: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Violations []sandboxViolation `json:"violations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Violations == nil || len(out.Violations) != 0 {
		t.Fatalf("want empty non-nil list, got %#v", out.Violations)
	}
}

func TestSessionSandboxViolations_ReadsTailAndCapsEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "violations.jsonl")
	var buf strings.Builder
	buf.WriteString("not-json-line\n")
	for i := 0; i < 120; i++ {
		fmt.Fprintf(&buf, `{"at":"2026-12-26T10:00:%02dZ","kind":"network","target":"127.0.0.1:%d","reason":"blocked"}`+"\n", i%60, 5000+i)
	}
	if err := os.WriteFile(path, []byte(buf.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	s := sandboxSessionServer(t, path, "")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/sessions/s1/sandbox-violations", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Violations []sandboxViolation `json:"violations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Violations) != maxViolationEntries {
		t.Fatalf("want %d violations, got %d", maxViolationEntries, len(out.Violations))
	}
	if out.Violations[0].Target != "127.0.0.1:5020" || out.Violations[len(out.Violations)-1].Target != "127.0.0.1:5119" {
		t.Fatalf("unexpected tail bounds: first=%+v last=%+v", out.Violations[0], out.Violations[len(out.Violations)-1])
	}
}

func TestSessionSandboxViolations_RejectsSymlinkAndNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.jsonl")
	if err := os.WriteFile(secret, []byte(`{"at":"2026-12-26T10:00:00Z","kind":"network","target":"secret.internal","reason":"blocked"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "violations.jsonl")
	if err := os.Symlink(secret, linkPath); err != nil {
		t.Fatal(err)
	}
	if _, err := readSandboxViolations(linkPath); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink ViolationsFile must be rejected via O_NOFOLLOW: %v", err)
	}
	sLink := sandboxSessionServer(t, linkPath, "")
	rec := httptest.NewRecorder()
	sLink.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/sessions/s1/sandbox-violations", nil))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "secret.internal") {
		t.Fatalf("GET symlink ViolationsFile: want 500 without leaking target, got %d %s", rec.Code, rec.Body.String())
	}

	// Non-regular file (directory) must also be rejected.
	dirPath := filepath.Join(dir, "as-dir.jsonl")
	if err := os.Mkdir(dirPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := readSandboxViolations(dirPath); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("directory ViolationsFile must be rejected: %v", err)
	}
	sDir := sandboxSessionServer(t, dirPath, "")
	rec = httptest.NewRecorder()
	sDir.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/v1/sessions/s1/sandbox-violations", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET directory ViolationsFile: want 500, got %d %s", rec.Code, rec.Body.String())
	}
}

func startFakeControlSocket(t *testing.T, replyFn func(cmd map[string]string) map[string]any) (string, <-chan map[string]string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "srt-ctl.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	gotCh := make(chan map[string]string, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, err := bufio.NewReader(c).ReadBytes('\n')
				if err != nil {
					return
				}
				var cmd map[string]string
				_ = json.Unmarshal(bytes.TrimSpace(line), &cmd)
				gotCh <- cmd
				b, _ := json.Marshal(replyFn(cmd))
				_, _ = c.Write(append(b, '\n'))
			}(conn)
		}
	}()
	return sock, gotCh
}

func TestSessionSandboxAllow_LiveSocketValidationAndErrors(t *testing.T) {
	sock, gotCh := startFakeControlSocket(t, func(cmd map[string]string) map[string]any {
		if cmd["action"] == "allowHost" {
			return map[string]any{"ok": true, "allowed": cmd["host"]}
		}
		if cmd["action"] == "allowDomain" {
			return map[string]any{"ok": true, "allowed": cmd["domain"]}
		}
		return map[string]any{"ok": false, "error": "unexpected action"}
	})
	s := sandboxSessionServer(t, "", sock)

	// Allow host
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/sessions/s1/sandbox-allow", strings.NewReader(`{"host":"127.0.0.1:5432"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("allowHost: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if cmd := <-gotCh; cmd["action"] != "allowHost" || cmd["host"] != "127.0.0.1:5432" {
		t.Fatalf("unexpected control cmd: %+v", cmd)
	}

	// Allow domain
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/sessions/s1/sandbox-allow", strings.NewReader(`{"domain":"example.com"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("allowDomain: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if cmd := <-gotCh; cmd["action"] != "allowDomain" || cmd["domain"] != "example.com" {
		t.Fatalf("unexpected control cmd: %+v", cmd)
	}

	// Validation errors -> 400
	for name, body := range map[string]string{
		"empty":         `{}`,
		"both":          `{"host":"127.0.0.1:5432","domain":"example.com"}`,
		"scheme":        `{"domain":"https://example.com"}`,
		"bad port":      `{"host":"127.0.0.1:99999"}`,
		"path":          `{"domain":"example.com/foo"}`,
		"bare wildcard": `{"domain":"*"}`,
	} {
		rec = httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/sessions/s1/sandbox-allow", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d %s", name, rec.Code, rec.Body.String())
		}
	}

	// Unknown session -> 404
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/sessions/nope/sandbox-allow", strings.NewReader(`{"domain":"example.com"}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session: want 404, got %d %s", rec.Code, rec.Body.String())
	}

	// Session not running behind srt (no control socket) -> 409
	sNoSrt := sandboxSessionServer(t, "", filepath.Join(t.TempDir(), "missing.sock"))
	rec = httptest.NewRecorder()
	sNoSrt.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/sessions/s1/sandbox-allow", strings.NewReader(`{"domain":"example.com"}`)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("no control socket: want 409, got %d %s", rec.Code, rec.Body.String())
	}

	// Socket exists but refuses connections -> 502
	staleSock := filepath.Join(t.TempDir(), "stale.sock")
	if err := os.WriteFile(staleSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sBadSock := sandboxSessionServer(t, "", staleSock)
	rec = httptest.NewRecorder()
	sBadSock.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/sessions/s1/sandbox-allow", strings.NewReader(`{"domain":"example.com"}`)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("stale socket: want 502, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSessionSandboxAllow_PersistHostPortFolderAndGuards(t *testing.T) {
	repo := t.TempDir()
	s, sup, st := sessionsServer(t, repo)
	sock, gotCh := startFakeControlSocket(t, func(cmd map[string]string) map[string]any {
		if cmd["action"] == "allowHost" {
			return map[string]any{"ok": true, "allowed": cmd["host"]}
		}
		return map[string]any{"ok": true, "allowed": cmd["domain"]}
	})
	sup.controlSocket = sock
	s.SetRunners(sup, st)
	s.SetRepoSandbox(st)
	s.SetSandbox(&fakeSandbox{host: walls.Host{Walls: true, Srt: true, Bwrap: true, Socat: true}})

	// Seed regular lead session, role agent session, no-workspace session, and strict builder session.
	agentWS := &model.Workspace{ID: "ws-agent", Name: "radar", RepoPath: filepath.Join(t.TempDir(), "radar"), Agent: "radar", Status: "running"}
	if err := st.SaveWorkspace(agentWS); err != nil {
		t.Fatal(err)
	}
	if err := s.mgr.Start(); err != nil {
		t.Fatal(err)
	}
	for _, row := range []store.RunnerSession{
		{ID: "lead1", WorkspaceID: "ws-app", Kind: store.SessionLead, Cwd: repo, Wanted: store.SessionRunning},
		{ID: "agent1", WorkspaceID: "ws-agent", Kind: store.SessionAgent, Cwd: agentWS.RepoPath, Wanted: store.SessionRunning},
		{ID: "nows1", WorkspaceID: "", Kind: store.SessionLead, Cwd: repo, Wanted: store.SessionRunning},
		{ID: "builder1", WorkspaceID: "ws-app", Kind: "", Role: "builder", Cwd: repo, Wanted: store.SessionRunning},
	} {
		if err := st.AddRunnerSession(row); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Live + persist host/domain
	rec := repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", `{"domain":"api.internal.test","persist":true}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("persist domain: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if cmd := <-gotCh; cmd["action"] != "allowDomain" || cmd["domain"] != "api.internal.test" {
		t.Fatalf("unexpected control cmd: %+v", cmd)
	}
	var hostResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &hostResp); err != nil || hostResp["persisted"] != true {
		t.Fatalf("expected persisted=true, got %s", rec.Body.String())
	}

	// 2. Persist local port
	rec = repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", `{"port":5432,"persist":true}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("persist port: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	var portResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &portResp); err != nil || portResp["persisted"] != true || portResp["restartRequired"] != true {
		t.Fatalf("expected persisted & restartRequired, got %s", rec.Body.String())
	}
	// Bad ports & non-persist port rejected
	for name, body := range map[string]string{
		"port zero":       `{"port":0,"persist":true}`,
		"port high":       `{"port":70000,"persist":true}`,
		"port no persist": `{"port":5432}`,
		"mixed targets":   `{"port":5432,"host":"example.com","persist":true}`,
	} {
		rec = repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", body, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d %s", name, rec.Code, rec.Body.String())
		}
	}

	// 3. Persist safe folder
	rec = repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", `{"folder":"/opt/shared-cache"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("allow folder: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	var folderResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &folderResp); err != nil || folderResp["persisted"] != true || folderResp["restartRequired"] != true {
		t.Fatalf("expected persisted & restartRequired, got %s", rec.Body.String())
	}

	// Forbidden folders rejected
	home, _ := os.UserHomeDir()
	for _, badFolder := range []string{
		"/",
		"relative/dir",
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".config", "ccmuxd"),
		filepath.Join(home, ".config", "ccmux"),
		filepath.Join(home, "go"),
		filepath.Join(home, ".claude"),
		filepath.Join(home, ".claude.json"),
	} {
		body, _ := json.Marshal(map[string]any{"folder": badFolder})
		rec = repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", string(body), nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("forbidden folder %q: want 400, got %d %s", badFolder, rec.Code, rec.Body.String())
		}
	}

	// Verify saved RepoPolicy contains all three persisted items.
	rec = repoSandboxReq(t, s, "GET", "/v1/workspaces/ws-app/sandbox", "", nil)
	var view repoSandboxView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Policy.AllowedHosts) != 1 || view.Policy.AllowedHosts[0] != "api.internal.test" ||
		len(view.Policy.AllowedPorts) != 1 || view.Policy.AllowedPorts[0] != 5432 ||
		len(view.Policy.ExtraWrite) != 1 || view.Policy.ExtraWrite[0] != "/opt/shared-cache" {
		t.Fatalf("unexpected persisted policy: %+v", view.Policy)
	}

	// 4. Guards: role agent, no-workspace session, and strict builder cannot persist or allow folders.
	for _, sid := range []string{"agent1", "nows1", "builder1"} {
		for _, body := range []string{
			`{"domain":"example.com","persist":true}`,
			`{"port":5432,"persist":true}`,
			`{"folder":"/opt/other"}`,
		} {
			rec = repoSandboxReq(t, s, "POST", "/v1/sessions/"+sid+"/sandbox-allow", body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s: want 400, got %d %s", sid, body, rec.Code, rec.Body.String())
			}
		}
	}

	// 4a. A builder is still allowed another machine live, and never a port
	// of this one: that would hand it the shared browser, which no member
	// gets. Refused before the control socket is touched.
	for len(gotCh) > 0 {
		<-gotCh
	}
	for _, body := range []string{
		`{"host":"127.0.0.1:8930"}`, `{"host":"localhost:8930"}`, `{"domain":"localhost"}`, `{"host":"[::1]:8930"}`, `{"host":"0.0.0.0:8930"}`,
		// Spellings the sandbox's proxy reads as 127.0.0.1 though Go does not.
		`{"host":"127.1:8930"}`, `{"host":"0177.0.0.1:8930"}`, `{"domain":"0x7f.0.0.1"}`,
	} {
		rec = repoSandboxReq(t, s, "POST", "/v1/sessions/builder1/sandbox-allow", body, nil)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "this machine") {
			t.Errorf("builder1 %s: want 400 naming this machine, got %d %s", body, rec.Code, rec.Body.String())
		}
	}
	select {
	case cmd := <-gotCh:
		t.Fatalf("a builder's allow of this machine reached its sandbox: %+v", cmd)
	default:
	}
	rec = repoSandboxReq(t, s, "POST", "/v1/sessions/builder1/sandbox-allow", `{"domain":"api.example.com"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("a builder's live allow of another machine: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if cmd := <-gotCh; cmd["domain"] != "api.example.com" {
		t.Fatalf("live allow sent %+v", cmd)
	}
	// The repo's own session may be given a port of this machine by host rule, as before.
	rec = repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", `{"host":"localhost:8930"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("the repo's own session, localhost live: want 200, got %d %s", rec.Code, rec.Body.String())
	}
	<-gotCh

	// 4b. Strict-mode repo rejects persist=true BEFORE touching srt-ctl.sock.
	strictPolicy := walls.RepoPolicy{Mode: walls.RepoModeStrict}
	if err := st.SetRepoSandbox(repo, strictPolicy); err != nil {
		t.Fatal(err)
	}
	rec = repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", `{"domain":"should-not-widen.example","persist":true}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("strict repo persist=true: want 400, got %d %s", rec.Code, rec.Body.String())
	}
	select {
	case cmd := <-gotCh:
		t.Fatalf("strict repo persist=true sent live control command before rejecting: %+v", cmd)
	default:
	}
	// Restore Standard mode for token gate check below.
	if err := st.SetRepoSandbox(repo, view.Policy); err != nil {
		t.Fatal(err)
	}

	// 5. API token gate: local caller without daemon API token is refused.
	s.SetAPIToken("daemon-secret-token")
	rec = repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", `{"folder":"/opt/a"}`, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("without token: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	rec = repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", `{"folder":"/opt/a"}`, map[string]string{"Authorization": "Bearer pane-token"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("with wrong token: want 401, got %d %s", rec.Code, rec.Body.String())
	}
	rec = repoSandboxReq(t, s, "POST", "/v1/sessions/lead1/sandbox-allow", `{"folder":"/opt/a"}`, map[string]string{"Authorization": "Bearer daemon-secret-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("with daemon token: want 200, got %d %s", rec.Code, rec.Body.String())
	}
}
