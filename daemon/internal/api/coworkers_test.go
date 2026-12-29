package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
)

type allSDKs struct{}

func (allSDKs) List(context.Context) []SDKInfo { return nil }
func (allSDKs) Available(string) bool          { return true }

func (r *threadRows) RunnerSessions() ([]store.RunnerSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]store.RunnerSession, 0, len(r.sessions))
	for _, s := range r.sessions {
		if s.Wanted != store.SessionDone {
			out = append(out, *s)
		}
	}
	return out, nil
}

func TestCreateCoworkerSession_BusNamingWorkspaceAndNoteMain(t *testing.T) {
	root := t.TempDir()
	appDir := filepath.Join(root, "ccmux")
	subDir := filepath.Join(appDir, "daemon")
	clashDir := filepath.Join(root, "ccmux-custom")
	agentDir := filepath.Join(root, "radar")
	for _, d := range []string{subDir, clashDir, agentDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	s, f, st := sessionsServer(t, appDir)
	rows := &threadRows{sessions: map[string]*store.RunnerSession{}}
	// Use a threadSup that keeps Name, SDK, ReadOnly, ThreadID.
	sup := &coworkerSup{threadSup: &threadSup{fakeRunners: f, rows: rows}}
	s.SetRunners(sup, rows)
	s.SetSDKCatalog(allSDKs{})
	ft := &fakeThreads{}
	s.SetThreads(ft)
	// Add a sibling repo whose folder name matches "ccmux-custom" and an agent workspace.
	if err := st.SaveWorkspace(&model.Workspace{ID: "ws-clash", Name: "ccmux-custom", RepoPath: clashDir, Status: model.StatusCold}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveWorkspace(&model.Workspace{ID: "ws-agent", Name: "radar", RepoPath: agentDir, Agent: "radar", Status: model.StatusCold}); err != nil {
		t.Fatal(err)
	}
	if err := s.mgr.Start(); err != nil {
		t.Fatal(err)
	}

	// 1. Refuse agent workspace.
	w := callSessions(t, s, "POST", "/v1/sessions", `{"workspaceId":"ws-agent","kind":"coworker"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("agent workspace should be 400: %d %s", w.Code, w.Body)
	}

	// 2. First Antigravity coworker created via subdir cwd -> forces Cwd = appDir, assigns ccmux-agy, calls NoteMain.
	code, cw1 := made(t, s, `{"cwd":"`+subDir+`","kind":"coworker","sdk":"antigravity","title":"Design"}`)
	if code != http.StatusCreated {
		t.Fatalf("first coworker: %d %+v", code, cw1)
	}
	if cw1.Kind != store.SessionCoworker || cw1.Name != "ccmux-agy" || cw1.Cwd != appDir || cw1.ThreadID != 0 || cw1.ReadOnly {
		t.Fatalf("first coworker fields: %+v", cw1)
	}
	if len(ft.noted) != 1 || ft.noted[0] != cw1.ID {
		t.Fatalf("NoteMain not called on coworker create: %v", ft.noted)
	}

	// 3. Second Antigravity coworker via workspaceId only (no cwd) -> appends -2.
	code, cw2 := made(t, s, `{"workspaceId":"ws-app","kind":"coworker","sdk":"antigravity"}`)
	if code != http.StatusCreated || cw2.Name != "ccmux-agy-2" || cw2.Cwd != appDir {
		t.Fatalf("second coworker: %d %+v", code, cw2)
	}

	// 4. Third Antigravity coworker -> appends -3.
	code, cw3 := made(t, s, `{"workspaceId":"ws-app","kind":"coworker","sdk":"antigravity"}`)
	if code != http.StatusCreated || cw3.Name != "ccmux-agy-3" {
		t.Fatalf("third coworker: %d %+v", code, cw3)
	}

	// 5. Explicit hint colliding with another repo's plain folder name ("ccmux-custom") -> suffixed to ccmux-custom-2.
	code, cw4 := made(t, s, `{"workspaceId":"ws-app","kind":"coworker","name":"custom"}`)
	if code != http.StatusCreated || cw4.Name != "ccmux-custom-2" {
		t.Fatalf("repo-colliding hint: %d %+v", code, cw4)
	}
}

type coworkerSup struct {
	*threadSup
}

func (f *coworkerSup) Create(n runner.NewSession) (store.RunnerSession, error) {
	f.rows.mu.Lock()
	defer f.rows.mu.Unlock()
	id := "cw-" + n.Name
	if n.Kind == store.SessionLead {
		id = "lead-1"
	}
	sess := store.RunnerSession{
		ID: id, Name: n.Name, Cwd: n.Cwd, Wanted: store.SessionRunning, WorkspaceID: n.WorkspaceID,
		PaneID: "pane-" + id, Kind: n.Kind, Title: n.Title, ThreadID: n.ThreadID, ReadOnly: n.ReadOnly, SDK: n.SDK, LLMAccount: n.LLMAccount,
		CreatedAt: int64(len(f.rows.sessions) + 1),
	}
	f.rows.sessions[sess.ID] = &sess
	return sess, nil
}

func TestReaderOfPanePopulatesCoworkerAndPartners(t *testing.T) {
	root := t.TempDir()
	appDir := filepath.Join(root, "ccmux")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, f, _ := sessionsServer(t, appDir)
	rows := &threadRows{sessions: map[string]*store.RunnerSession{}}
	s.SetRunners(&coworkerSup{threadSup: &threadSup{fakeRunners: f, rows: rows}}, rows)

	lead := store.RunnerSession{ID: "11111111-aaaa", Cwd: appDir, Wanted: store.SessionRunning, WorkspaceID: "ws-app", PaneID: "p-lead", Kind: store.SessionLead, SDK: store.SDKClaude, CreatedAt: 1}
	cw := store.RunnerSession{ID: "22222222-bbbb", Name: "ccmux-agy", Cwd: appDir, Wanted: store.SessionRunning, WorkspaceID: "ws-app", PaneID: "p-cw", Kind: store.SessionCoworker, Title: "Design", SDK: store.SDKAntigravity, CreatedAt: 2}
	planner := store.RunnerSession{ID: "33333333-cccc", Cwd: appDir, Wanted: store.SessionRunning, WorkspaceID: "ws-app", PaneID: "p-plan", Kind: store.SessionPlanner, Title: "Planner", CreatedAt: 3}
	for _, row := range []store.RunnerSession{lead, cw, planner} {
		cp := row
		rows.sessions[cp.ID] = &cp
		s.mgr.SyncRunnerPane(cp)
	}

	rMain := s.readerOfPane("p-lead", "")
	if !rMain.Main || rMain.Coworker || len(rMain.Partners) != 1 {
		b, _ := json.Marshal(rMain)
		t.Fatalf("main reader: %s", b)
	}
	if p := rMain.Partners[0]; p.Name != "ccmux-agy" || p.Title != "Design" || p.SDK != store.SDKAntigravity {
		t.Fatalf("main partner: %+v", p)
	}

	rCW := s.readerOfPane("p-cw", "")
	if !rCW.Coworker || rCW.Main || len(rCW.Partners) != 1 {
		b, _ := json.Marshal(rCW)
		t.Fatalf("coworker reader: %s", b)
	}
	if p := rCW.Partners[0]; p.Name != "ccmux-s-11111111" || p.Title != "main session" || p.SDK != store.SDKClaude {
		t.Fatalf("coworker partner: %+v", p)
	}

	rPlan := s.readerOfPane("p-plan", "")
	if !rPlan.Planner || rPlan.Coworker || len(rPlan.Partners) != 0 {
		t.Fatalf("planner reader should not have partners: %+v", rPlan)
	}
}

type failingRunnerRows struct {
	*threadRows
	err error
}

func (f failingRunnerRows) RunnerSessions() ([]store.RunnerSession, error) {
	return nil, f.err
}

func TestCreateCoworkerSession_RefusesWhenRunnerSessionsFails(t *testing.T) {
	root := t.TempDir()
	appDir := filepath.Join(root, "ccmux")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, f, _ := sessionsServer(t, appDir)
	rows := &threadRows{sessions: map[string]*store.RunnerSession{}}
	sup := &coworkerSup{threadSup: &threadSup{fakeRunners: f, rows: rows}}
	s.SetRunners(sup, failingRunnerRows{threadRows: rows, err: errors.New("db busy")})
	s.SetSDKCatalog(allSDKs{})

	w := callSessions(t, s, "POST", "/v1/sessions", `{"workspaceId":"ws-app","kind":"coworker"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("RunnerSessions error should return 500, got %d: %s", w.Code, w.Body)
	}
	if len(rows.sessions) != 0 {
		t.Fatalf("no coworker session should be created on DB error, got %d", len(rows.sessions))
	}
}
