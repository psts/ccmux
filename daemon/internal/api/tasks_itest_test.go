package api

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/tmux"
)

// itestServer is a Server over a live tmux manager and a task store.
func itestServer(t *testing.T, socket string) (*Server, *manager.Manager, *store.SQLite) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	tsrv := &tmux.Server{Socket: socket, ConfigPath: "../../config/tmux.conf"}
	_ = tsrv.KillServer()
	t.Cleanup(func() { _ = tsrv.KillServer() })
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mgr := manager.New(ctx, tsrv, st)
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}
	s := &Server{mgr: mgr}
	s.SetTasks(st)
	return s, mgr, st
}

// A worker pulls only repos from its own ccmux window into its feature: a
// repo session in another window is refused and nothing is added, while one
// in the same window joins.
func TestTasks_WorkerAddsPartsOnlyInItsWindow(t *testing.T) {
	s, mgr, st := itestServer(t, "ccmux-api-tasks-window-itest")
	repoIn := func(window, name string) string {
		dir := filepath.Join(t.TempDir(), name)
		os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
		ws, err := mgr.CreateWorkspace(name, dir, dir, "", "tester", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := mgr.SeedWindowMembership(ws.ID, window); err != nil {
			t.Fatal(err)
		}
		return ws.ID
	}
	appWS := repoIn("ChartLabs", "app")
	repoIn("ChartLabs", "backend")
	repoIn("Personal", "blog")
	app := mgr.Workspace(appWS)
	worker, err := mgr.StartTaskPane(appWS, app.RepoPath, "true")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddTaskWithParts(store.Task{Title: "t", Status: taskq.Running},
		[]store.Part{{RepoPath: app.RepoPath, Plan: "p", Status: taskq.Running}}); err != nil {
		t.Fatal(err)
	}
	parts, _ := st.Parts()
	parts[0].PaneID = worker
	st.SavePart(parts[0])

	rec := do(t, s, "POST", "/v1/panes/"+worker+"/tasks", `{"action":"add_part","repo":"blog","plan":"a setting"}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "own ccmux window") {
		t.Fatalf("a repo in another window = %d %s", rec.Code, rec.Body)
	}
	if got, _ := st.Parts(); len(got) != 1 {
		t.Fatalf("a refused part was added: %d parts", len(got))
	}
	rec = do(t, s, "POST", "/v1/panes/"+worker+"/tasks", `{"action":"add_part","repo":"backend","plan":"the endpoint"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "backend-task-1") {
		t.Fatalf("a repo in the same window = %d %s", rec.Code, rec.Body)
	}
	got, _ := st.Parts()
	if len(got) != 2 {
		t.Fatalf("parts after a same-window add = %d, want 2", len(got))
	}
	if taskq.RunOf(got[1]) != taskq.NormalRun || got[1].Model == "" {
		t.Fatalf("a worker's added part = %+v, want a normal part saved with its model", got[1])
	}
	if got[1].FilerSDK != store.SDKClaude || got[1].SDK != "" {
		t.Fatalf("a tmux worker's added part = %+v, want filed by claude with no pick", got[1])
	}
}

// Marking a built feature merged by hand closes its finished workers'
// Claudes, which stay open after their report: once the task is removed,
// nothing would ever find them again. Their worktrees stay. A worker of
// another task in the same session is left alone.
func TestTasks_MarkMergedClosesIdleWorkers(t *testing.T) {
	s, mgr, st := itestServer(t, "ccmux-api-tasks-itest")
	s.taskSettler = &taskq.Runner{} // no merge jobs here: marking merged by hand is the way out
	repo, wt, other := t.TempDir(), t.TempDir(), t.TempDir()
	ws, err := mgr.CreateWorkspace("app", repo, repo, "", "tester", "")
	if err != nil {
		t.Fatal(err)
	}
	idle, _ := mgr.StartTaskPane(ws.ID, wt, "true")
	elsewhere, _ := mgr.StartTaskPane(ws.ID, other, "true")
	_, err = st.AddTaskWithParts(store.Task{Title: "t", Status: taskq.ReadyToMerge},
		[]store.Part{{RepoPath: repo, Plan: "p", Status: taskq.Ready}})
	if err != nil {
		t.Fatal(err)
	}
	parts, _ := st.Parts()
	parts[0].PaneID, parts[0].Worktree = idle, wt
	st.SavePart(parts[0])

	if rec := do(t, s, "PATCH", "/v1/tasks/1", `{"status":"done"}`); rec.Code != 200 {
		t.Fatalf("mark merged = %d %s", rec.Code, rec.Body)
	}
	if mgr.WorkspaceForPane(idle) != "" {
		t.Fatal("the idle worker of a task marked merged is still open")
	}
	if mgr.WorkspaceForPane(elsewhere) == "" {
		t.Fatal("another task's worker was closed")
	}
	if got, _ := st.Parts(); got[0].Status != taskq.Ready {
		t.Fatalf("a built part changed status: %s", got[0].Status)
	}
}

// The session a feature was planned in files it whole: its own part and the
// parts of other repos in its window, in one call, waiting at once. A repo
// in another window is refused and nothing is filed.
func TestTasks_LeadFilesEveryPart(t *testing.T) {
	s, mgr, st := itestServer(t, "ccmux-api-tasks-lead-itest")
	repoIn := func(window, name string) string {
		dir := filepath.Join(t.TempDir(), name)
		os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
		ws, err := mgr.CreateWorkspace(name, dir, dir, "", "tester", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := mgr.SeedWindowMembership(ws.ID, window); err != nil {
			t.Fatal(err)
		}
		return ws.ID
	}
	app := mgr.Workspace(repoIn("ChartLabs", "app"))
	repoIn("ChartLabs", "backend")
	repoIn("Personal", "blog")
	lead := app.Panes[0].ID
	plan := "a plan long enough to say what to build"

	rec := do(t, s, "POST", "/v1/panes/"+lead+"/tasks",
		`{"action":"file","title":"Export","plan":"`+plan+`","parts":[{"repo":"backend","plan":"`+plan+`"},{"repo":"blog","plan":"`+plan+`"}]}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "blog") {
		t.Fatalf("a part in another window's repo = %d %s", rec.Code, rec.Body)
	}
	if got, _ := st.Tasks(); len(got) != 0 {
		t.Fatalf("a refused filing left %d tasks", len(got))
	}

	rec = do(t, s, "POST", "/v1/panes/"+lead+"/tasks",
		`{"action":"file","title":"Export","plan":"`+plan+`","parts":[{"repo":"backend","plan":"the endpoint, `+plan+`","hard":true}]}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "parts for app, backend") {
		t.Fatalf("filing a two-repo feature = %d %s", rec.Code, rec.Body)
	}
	tasks, _ := st.Tasks()
	parts, _ := st.Parts()
	if len(tasks) != 1 || tasks[0].Status != taskq.Waiting || tasks[0].WindowID == "" || len(parts) != 2 ||
		filepath.Base(parts[1].RepoPath) != "backend" || !strings.HasPrefix(parts[1].Plan, "the endpoint") || parts[1].FiledBy != "app" {
		t.Fatalf("filed = %+v, parts %+v", tasks, parts)
	}
	if taskq.RunOf(parts[0]) != taskq.NormalRun || taskq.RunOf(parts[1]) != taskq.HardRun {
		t.Fatalf("runs = %+v / %+v, want only the part filed as hard on the stronger model", parts[0], parts[1])
	}
}

// A main session that files a task is done planning: its side helpers are
// stood down. A tmux session that files one has none, and nothing is asked.
// A planner keeps its helpers.
func TestTasks_AMainSessionFilingStandsItsHelpersDown(t *testing.T) {
	s, mgr, st := itestServer(t, "ccmux-api-tasks-main-itest")
	f := &fakeThreads{}
	s.SetThreads(f)
	dir := filepath.Join(t.TempDir(), "app")
	os.MkdirAll(filepath.Join(dir, ".git"), 0o755)
	ws, err := mgr.CreateWorkspace("app", dir, dir, "", "tester", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SeedWindowMembership(ws.ID, "ChartLabs"); err != nil {
		t.Fatal(err)
	}
	main := store.RunnerSession{ID: "m1", Cwd: dir, Wanted: store.SessionRunning, Kind: store.SessionLead, PaneID: "run-m1", WorkspaceID: ws.ID}
	if err := st.AddRunnerSession(main); err != nil {
		t.Fatal(err)
	}
	mgr.SyncRunnerPane(main)
	plan := "a plan long enough to say what to build"
	if rec := do(t, s, "POST", "/v1/panes/"+ws.Panes[0].ID+"/tasks", `{"action":"file","title":"From tmux","plan":"`+plan+`"}`); rec.Code != 200 {
		t.Fatalf("filing from the tmux pane = %d %s", rec.Code, rec.Body)
	}
	// The repo's planner files all day, and the next item in its line asks
	// the same repos again: filing never stands its helpers down.
	planner := store.RunnerSession{ID: "pl1", Cwd: dir, Wanted: store.SessionRunning, Kind: store.SessionPlanner, PaneID: "run-pl1", WorkspaceID: ws.ID}
	if err := st.AddRunnerSession(planner); err != nil {
		t.Fatal(err)
	}
	mgr.SyncRunnerPane(planner)
	if rec := do(t, s, "POST", "/v1/panes/run-pl1/tasks", `{"action":"file","title":"From the planner","plan":"`+plan+`"}`); rec.Code != 200 {
		t.Fatalf("filing from the planner = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, "POST", "/v1/panes/run-m1/tasks", `{"action":"file","title":"From the main session","plan":"`+plan+`"}`); rec.Code != 200 {
		t.Fatalf("filing from the main session = %d %s", rec.Code, rec.Body)
	}
	for end := time.Now().Add(5 * time.Second); len(f.movedOnNow()) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	time.Sleep(50 * time.Millisecond) // a stand-down the planner's filing asked for would have come by now
	if got := f.movedOnNow(); len(got) != 1 || got[0] != "m1 filed task #3" {
		t.Fatalf("moved on = %v, want only the main session, for its task", got)
	}
}

// Where the daemon merges, filing for a repo that lists no checks is refused
// with HTTP 400 so it does not build in full only to stop at merge time.
// Hand-merge mode and repos with .claude/qa-gates on trunk are allowed.
func TestTasks_FilingRefusesRepoWithNoChecks(t *testing.T) {
	s, mgr, _ := itestServer(t, "ccmux-api-tasks-nochecks-itest")
	s.taskSettler = &taskq.Runner{Jobs: mergingJobs{}}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := filepath.Join(t.TempDir(), "app")
	git := func(args ...string) {
		t.Helper()
		full := append([]string{"-C", dir, "-c", "user.email=t@t", "-c", "user.name=t"}, args...)
		if out, err := exec.Command("git", full...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	os.MkdirAll(dir, 0o755)
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "init")
	ws, err := mgr.CreateWorkspace("app", dir, dir, "", "tester", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SeedWindowMembership(ws.ID, "ChartLabs"); err != nil {
		t.Fatal(err)
	}
	file := func(title string) (int, string) {
		t.Helper()
		rec := do(t, s, "POST", "/v1/panes/"+ws.Panes[0].ID+"/tasks",
			`{"action":"file","title":"`+title+`","plan":"a plan long enough to say what to build"}`)
		return rec.Code, rec.Body.String()
	}

	// 1. Auto-merge with no .claude/qa-gates -> 400 refusal, no task created.
	code, body := file("MissingGates")
	if code != 400 || !strings.Contains(body, "app (no .claude/qa-gates on main)") {
		t.Fatalf("expected 400 naming missing qa-gates, got %d: %s", code, body)
	}
	if tasks, _ := s.tasks.Tasks(); len(tasks) != 0 {
		t.Fatalf("refused filing must not create a task, got %d", len(tasks))
	}

	// 2. Hand-merge mode (no merge jobs) -> allowed even without .claude/qa-gates.
	s.taskSettler = &taskq.Runner{}
	if code, body := file("HandMerge"); code != 200 {
		t.Fatalf("hand-merge filing = %d %s, want 200", code, body)
	}

	// 3. Auto-merge once .claude/qa-gates is committed on trunk -> allowed.
	s.taskSettler = &taskq.Runner{Jobs: mergingJobs{}}
	os.MkdirAll(filepath.Join(dir, ".claude"), 0o755)
	os.WriteFile(filepath.Join(dir, ".claude", "qa-gates"), []byte("go test ./...\n"), 0o644)
	git("add", ".claude/qa-gates")
	git("commit", "-q", "-m", "gates")
	if code, body := file("WithGates"); code != 200 || strings.Contains(body, "no .claude/qa-gates") {
		t.Fatalf("filing with qa-gates = %d %s, want 200", code, body)
	}
}
