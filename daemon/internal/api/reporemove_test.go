package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/tmux"
)

// stubbornSup is rowSup with sessions whose unit will not stop.
type stubbornSup struct {
	*rowSup
	stuck map[string]bool
	// onEnd runs as a session ends.
	onEnd func(id string)
}

func (s *stubbornSup) SetWanted(id, wanted string) error {
	if s.stuck[id] {
		return errors.New("the unit would not stop")
	}
	if s.onEnd != nil {
		s.onEnd(id)
	}
	return s.rowSup.SetWanted(id, wanted)
}

// removeRig is the keys rig (ws-app and ws-blog in group Shop, and the
// agent radar) with its sessions in the store, a task queue, schedules and
// threads.
type removeRig struct {
	*keysRig
	sup     *stubbornSup
	threads *fakeThreads
}

func newRemoveRig(t *testing.T, rows ...store.RunnerSession) *removeRig {
	t.Helper()
	k := newShareRig(t)
	r := &removeRig{keysRig: k, threads: &fakeThreads{}}
	r.sup = &stubbornSup{rowSup: &rowSup{fakeRunners: &fakeRunners{}, st: k.st, mgr: k.mgr}, stuck: map[string]bool{}}
	for _, row := range rows {
		r.add(t, row)
	}
	k.SetRunners(r.sup, k.st)
	k.SetTasks(k.st)
	k.SetSchedules(k.st, 6*time.Hour)
	k.SetThreads(r.threads)
	return r
}

func (r *removeRig) add(t *testing.T, row store.RunnerSession) {
	t.Helper()
	row.Wanted = store.SessionRunning
	if row.PaneID == "" {
		row.PaneID = "pane-" + row.ID
	}
	if err := r.st.AddRunnerSession(row); err != nil {
		t.Fatal(err)
	}
	r.sup.sync(row.ID)
}

// remove asks for the removal as the page does, and answers the status, the
// reason and its code.
func (r *removeRig) remove(t *testing.T, id, query string) (int, string, string) {
	t.Helper()
	rec := gateCall(r.Server, "DELETE", "/v1/workspaces/"+id+query, fromHere, withBearer(gateToken))
	var body struct{ Error, Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return rec.Code, body.Error, body.Code
}

// live are the sessions of wsID that have not ended.
func (r *removeRig) live(t *testing.T, wsID string) []string {
	t.Helper()
	rows, err := r.liveSessionsOf(wsID)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, row := range rows {
		out = append(out, row.ID)
	}
	return out
}

func TestRemoveRepo_LeavesNoLiveSessionAndTheFolder(t *testing.T) {
	r := newRemoveRig(t,
		store.RunnerSession{ID: "main", WorkspaceID: "ws-app", Kind: store.SessionLead},
		store.RunnerSession{ID: "co", WorkspaceID: "ws-app", Kind: store.SessionCoworker, Name: "app-review"},
		store.RunnerSession{ID: "plan", WorkspaceID: "ws-app", Kind: store.SessionPlanner},
		store.RunnerSession{ID: "help", WorkspaceID: "ws-app", Role: store.RoleHelper, ThreadID: 7, Repo: "/r/app", Name: "app-for-blog"},
		store.RunnerSession{ID: "other", WorkspaceID: "ws-blog", Kind: store.SessionLead},
	)
	if err := r.st.SetRunnerSessionWanted("co", store.SessionAsleep, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.publicShares.Start("ws-app", "app", "pat@example.com"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(r.app, "work.txt")
	if err := os.WriteFile(file, []byte("not committed"), 0o644); err != nil {
		t.Fatal(err)
	}
	// One that starts while the others are being ended goes too.
	r.sup.onEnd = func(id string) {
		if id == "main" {
			r.add(t, store.RunnerSession{ID: "late", WorkspaceID: "ws-app", Kind: store.SessionCoworker, Name: "app-late"})
		}
	}
	if code, msg, _ := r.remove(t, "ws-app", ""); code != http.StatusNoContent {
		t.Fatalf("remove = %d %s", code, msg)
	}
	if left := r.live(t, "ws-app"); len(left) != 0 {
		t.Fatalf("sessions left running with no repo: %v", left)
	}
	if left := r.live(t, "ws-blog"); !slices.Equal(left, []string{"other"}) {
		t.Fatalf("another repo's sessions are not touched: %v", left)
	}
	if !slices.Equal(r.threads.acts, []string{"stand-down app-for-blog by person"}) {
		t.Fatalf("a helper goes through its thread's door, which takes its worktree: %v", r.threads.acts)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "not committed" {
		t.Fatalf("the folder on disk is untouched: %q, %v", got, err)
	}
	if r.mgr.Workspace("ws-app") != nil {
		t.Fatal("the repo is still listed")
	}
	if shares, err := r.publicShares.List(); err != nil || len(shares) != 0 {
		t.Fatalf("its public link still answers: %+v, %v", shares, err)
	}
	if code, _, _ := r.remove(t, "ws-app", ""); code != http.StatusNotFound {
		t.Fatalf("removed twice = %d", code)
	}
}

func TestRemoveRepo_IsRefusedWhileItsTasksAreOpenEvenForced(t *testing.T) {
	r := newRemoveRig(t, store.RunnerSession{ID: "main", WorkspaceID: "ws-app", Kind: store.SessionLead})
	id, err := r.st.AddTaskWithParts(store.Task{Title: "Export", Status: taskq.Running, WindowID: r.window}, []store.Part{{RepoPath: r.app, Plan: "x", Status: taskq.Running}})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "?force=1"} {
		code, msg, kind := r.remove(t, "ws-app", query)
		if code != http.StatusConflict || kind != codeRepoInUse || !strings.Contains(msg, `"Export" (running)`) {
			t.Fatalf("%q = %d %q %q", query, code, kind, msg)
		}
	}
	if left := r.live(t, "ws-app"); len(left) != 1 || r.mgr.Workspace("ws-app") == nil {
		t.Fatalf("a refusal changes nothing: %v", left)
	}
	// A repo the task has no part in is free to go.
	if code, msg, _ := r.remove(t, "ws-blog", ""); code != http.StatusNoContent {
		t.Fatalf("another repo = %d %s", code, msg)
	}
	task, _ := r.st.Task(id)
	task.Status = taskq.Done
	if _, err := r.st.SaveTask(*task); err != nil {
		t.Fatal(err)
	}
	if code, msg, _ := r.remove(t, "ws-app", ""); code != http.StatusNoContent {
		t.Fatalf("once its task is merged = %d %s", code, msg)
	}
}

// mergingThreadsList is a threads service with thread 7 being merged.
type mergingThreadsList struct{ *fakeThreads }

func (mergingThreadsList) List() ([]store.Thread, error) {
	return []store.Thread{{ID: 7, State: store.ThreadMerging}}, nil
}

func TestRemoveRepo_IsRefusedUnderABuilderOrAMerge(t *testing.T) {
	r := newRemoveRig(t,
		store.RunnerSession{ID: "build", WorkspaceID: "ws-app", Role: store.RoleBuilder, ThreadID: 3, Repo: "/r/app", Name: "app-task-3"},
		store.RunnerSession{ID: "help", WorkspaceID: "ws-blog", Role: store.RoleHelper, ThreadID: 7, Repo: "/r/blog", Name: "blog-thread-7"},
	)
	r.SetThreads(mergingThreadsList{r.threads})
	for ws, want := range map[string]string{"ws-app": "app-task-3", "ws-blog": "Thread #7 is being merged"} {
		if code, msg, kind := r.remove(t, ws, "?force=1"); code != http.StatusConflict || kind != codeRepoInUse || !strings.Contains(msg, want) {
			t.Fatalf("%s = %d %q %q", ws, code, kind, msg)
		}
		if len(r.live(t, ws)) != 1 {
			t.Fatalf("%s: a refusal ends nothing", ws)
		}
	}
}

func TestRemoveRepo_ASessionThatWillNotStopKeepsTheRepo(t *testing.T) {
	r := newRemoveRig(t, store.RunnerSession{ID: "main", WorkspaceID: "ws-app", Kind: store.SessionLead})
	r.sup.stuck["main"] = true
	code, msg, _ := r.remove(t, "ws-app", "")
	if code != http.StatusInternalServerError || !strings.Contains(msg, "was not removed: session lead (main) did not stop") {
		t.Fatalf("remove = %d %q", code, msg)
	}
	if r.mgr.Workspace("ws-app") == nil {
		t.Fatal("its session runs, so its repo must stay listed")
	}
	r.sup.stuck["main"] = false
	if code, msg, _ := r.remove(t, "ws-app", ""); code != http.StatusNoContent {
		t.Fatalf("tried again = %d %s", code, msg)
	}
}

// A session that came up during the removal and will not stop is told as a
// warning: the repo is gone, and an error would say it is not.
func TestRemoveRepo_ALeftoverSessionIsAWarningNotAFailure(t *testing.T) {
	r := newRemoveRig(t,
		store.RunnerSession{ID: "main", WorkspaceID: "ws-app", Kind: store.SessionLead},
		store.RunnerSession{ID: "other", WorkspaceID: "ws-blog", Kind: store.SessionLead},
	)
	r.sup.stuck["late"] = true
	r.sup.onEnd = func(string) {
		r.add(t, store.RunnerSession{ID: "late", WorkspaceID: "ws-app", Kind: store.SessionCoworker, Name: "app-late"})
	}
	rec := gateCall(r.Server, "DELETE", "/v1/workspaces/ws-app", fromHere, withBearer(gateToken))
	var body struct{ Warning string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusOK || !strings.Contains(body.Warning, "app was removed") || !strings.Contains(body.Warning, "app-late (late) did not stop") {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body)
	}
	if r.mgr.Workspace("ws-app") != nil || r.mgr.Workspace("ws-blog") == nil || len(r.live(t, "ws-blog")) != 1 {
		t.Fatal("only that repo is gone")
	}
}

// stuckRows is a registry that cannot delete the row of one workspace.
type stuckRows struct {
	*store.SQLite
	id string
}

func (s stuckRows) DeleteWorkspace(id string) error {
	if id == s.id {
		return errors.New("disk full")
	}
	return s.SQLite.DeleteWorkspace(id)
}

// The manager lets go of a repo before its row is deleted: a row that stays
// is a warning, and the rest of the removal still runs.
func TestRemoveRepo_ARowThatStaysIsAWarningAndTheRestStillRuns(t *testing.T) {
	r := newRemoveRig(t, store.RunnerSession{ID: "main", WorkspaceID: "ws-app", Kind: store.SessionLead})
	mgr := manager.New(t.Context(), &tmux.Server{Socket: "ccmux-api-keys-none"}, stuckRows{r.st, "ws-app"})
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}
	r.Server.mgr, r.sup.mgr = mgr, mgr
	r.sup.onEnd = func(id string) {
		if id == "main" {
			r.add(t, store.RunnerSession{ID: "late", WorkspaceID: "ws-app", Kind: store.SessionCoworker, Name: "app-late"})
		}
	}
	for id, want := range map[string]int{"ws-app": http.StatusOK, "ws-blog": http.StatusNoContent} {
		rec := gateCall(r.Server, "DELETE", "/v1/workspaces/"+id, fromHere, withBearer(gateToken))
		if rec.Code != want || strings.Contains(rec.Body.String(), "disk full") != (id == "ws-app") {
			t.Fatalf("%s = %d %s", id, rec.Code, rec.Body)
		}
		if mgr.Workspace(id) != nil || len(r.live(t, id)) != 0 {
			t.Fatalf("%s: still listed, or a session still runs: %v", id, r.live(t, id))
		}
	}
}

// unreadableTasks is a task queue that cannot be read.
type unreadableTasks struct{ *store.SQLite }

func (unreadableTasks) Tasks() ([]store.Task, error) { return nil, errors.New("database is locked") }

func TestRemoveRepo_AQueueThatCannotBeReadIsNotAnEmptyOne(t *testing.T) {
	r := newRemoveRig(t)
	r.SetTasks(unreadableTasks{r.st})
	if code, msg, _ := r.remove(t, "ws-app", "?force=1"); code != http.StatusServiceUnavailable || !strings.Contains(msg, "nothing was removed") {
		t.Fatalf("remove = %d %q", code, msg)
	}
	if r.mgr.Workspace("ws-app") == nil {
		t.Fatal("it must still be there")
	}
}

func TestRemoveAgent_PausesItsSchedulesAndKeepsItsFolder(t *testing.T) {
	r := newRemoveRig(t, store.RunnerSession{ID: "radar1", WorkspaceID: "ws-radar", Kind: store.SessionAgent, Name: "radar"})
	home := r.mgr.Workspace("ws-radar").RepoPath
	if err := os.WriteFile(filepath.Join(home, "AGENTS.md"), []byte("# Role"), 0o644); err != nil {
		t.Fatal(err)
	}
	add := func(window, agent string) int64 {
		id, err := r.st.AddAgentSchedule(store.AgentSchedule{WindowID: window, Agent: agent, Cron: "@hourly", Prompt: "x", NextRunAt: 5})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	mine, elsewhere, other := add(r.window, "radar"), add("another-window", "radar"), add(r.window, "scout")
	if code, msg, _ := r.remove(t, "ws-radar", ""); code != http.StatusNoContent {
		t.Fatalf("remove = %d %s", code, msg)
	}
	for id, want := range map[int64]bool{mine: true, elsewhere: false, other: false} {
		if sc, err := r.st.AgentSchedule(id); err != nil || sc == nil || sc.Paused != want {
			t.Fatalf("schedule #%d: %+v, %v, want paused=%v", id, sc, err, want)
		}
	}
	if left := r.live(t, "ws-radar"); len(left) != 0 {
		t.Fatalf("its session still runs: %v", left)
	}
	if _, err := os.Stat(filepath.Join(home, "AGENTS.md")); err != nil {
		t.Fatalf("its folder stays: %v", err)
	}
	if win, _, _ := r.windowByID(r.window); r.agentWorkspace(win, "radar") != nil {
		t.Fatal("it is still in the group")
	}
}

func TestSchedules_APersonPausesResumesAndRemovesThroughTheWindow(t *testing.T) {
	s, st, winID := scheduleServer(t)
	id, err := st.AddAgentSchedule(store.AgentSchedule{WindowID: winID, Agent: "scout", Cron: "0 7 * * 1", Prompt: "Sweep.", NextRunAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	post := func(agent, body string) (int, string, []scheduleView) {
		rec := do(t, s, "POST", "/v1/windows/"+winID+"/agents/"+agent+"/schedules", body)
		var out struct {
			Message   string         `json:"message"`
			Schedules []scheduleView `json:"schedules"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Message, out.Schedules
	}
	if code, msg, list := post("scout", `{"action":"pause","id":`+itoa(id)+`}`); code != 200 || msg == "" || len(list) != 1 || !list[0].Paused {
		t.Fatalf("pause = %d %q %+v", code, msg, list)
	}
	if code, _, list := post("scout", `{"action":"resume","id":`+itoa(id)+`}`); code != 200 || list[0].Paused || list[0].NextRun == "" {
		t.Fatalf("resume = %d %+v", code, list)
	}
	if code, _, _ := post("writer", `{"action":"remove","id":`+itoa(id)+`}`); code != 404 {
		t.Fatalf("another agent's = %d", code)
	}
	for _, no := range []string{`{"action":"add","cron":"@hourly","prompt":"x"}`, `{"action":"list"}`, `{}`} {
		if code, _, _ := post("scout", no); code != 400 {
			t.Fatalf("%s = %d, want 400", no, code)
		}
	}
	if code, _, list := post("scout", `{"action":"remove","id":`+itoa(id)+`}`); code != 200 || list == nil || len(list) != 0 {
		t.Fatalf("remove = %d %+v", code, list)
	}
}
