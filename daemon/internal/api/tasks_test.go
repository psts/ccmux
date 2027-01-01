package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/jobs"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/peers"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/tmux"
)

func taskServer(t *testing.T) *Server {
	t.Helper()
	s := agentsServer(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s.SetTasks(st)
	return s
}

func afterp(ids ...int64) *afterList { l := afterList(ids); return &l }
func boolp(b bool) *bool             { return &b }

var (
	appRepo     = taskFiler{repo: "/p/app", session: "app", window: "w1"}
	backendRepo = taskFiler{repo: "/p/backend", session: "backend", window: "w1"}
	adminRepo   = taskFiler{repo: "/p/admin", session: "admin", window: "w1"}
)

func call(t *testing.T, s *Server, who taskFiler, req paneTaskReq) string {
	t.Helper()
	msg, status, err := s.applyPaneTask(who, req)
	if err != nil {
		t.Fatalf("%s %+v = %d %v", req.Action, req, status, err)
	}
	return msg
}

type taskList struct {
	Tasks  []taskView                `json:"tasks"`
	Counts map[string]map[string]int `json:"counts"`
}

func tasksOf(t *testing.T, s *Server) taskList {
	t.Helper()
	rec := do(t, s, "GET", "/v1/tasks", "")
	if rec.Code != 200 {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var out taskList
	json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

// twoParts files task #1 in window w1 with parts in app and backend, the
// way a lead's one filing does (multi-repo filing itself needs live sessions
// to find the repos by: tasks_itest_test.go).
func twoParts(t *testing.T, s *Server) {
	t.Helper()
	_, err := s.tasks.AddTaskWithParts(store.Task{Title: "t", Status: taskq.Waiting, WindowID: "w1", FiledBy: "app"},
		[]store.Part{{RepoPath: "/p/app", Plan: "p", Status: taskq.Pending}, {RepoPath: "/p/backend", Plan: "p", Status: taskq.Pending}})
	if err != nil {
		t.Fatal(err)
	}
}

// One repo files its feature in one step: it waits at once, in the
// session's window, with the session's part.
func TestTasks_FileOneRepo(t *testing.T) {
	s := taskServer(t)
	msg := call(t, s, appRepo, paneTaskReq{Action: "file", Title: "Export", Plan: "app side"})
	if !strings.Contains(msg, "#1 with parts for app") {
		t.Fatalf("message = %q", msg)
	}
	got := tasksOf(t, s)
	if len(got.Tasks) != 1 || got.Tasks[0].Status != taskq.Waiting || got.Counts["w1"][taskq.Waiting] != 1 {
		t.Fatalf("tasks = %+v", got)
	}
	if parts := got.Tasks[0].Parts; len(parts) != 1 || parts[0].Repo != "app" || parts[0].FiledBy != "app" {
		t.Fatalf("parts = %+v", parts)
	}
}

func TestTasks_FileRefusals(t *testing.T) {
	s := taskServer(t)
	cases := []paneTaskReq{
		{Action: "file", Title: "", Plan: "p"},
		{Action: "file", Title: "t", Plan: " "},
		{Action: "file", Title: "t", Plan: "p", After: afterp(9)},
		{Action: "file", Title: "t", Plan: "p", Parts: []partReq{{Repo: "elsewhere", Plan: "p"}}}, // not in this window
		{Action: "file", Title: "t", Parts: []partReq{{Repo: "", Plan: "p"}}},
		{Action: "file", Title: "t", Parts: []partReq{{Repo: "backend", Plan: "p"}}}, // no part of its own
		{Action: "file", Title: "t", Plan: "p", Draft: boolp(true)},                  // the old tool's draft
		{Action: "edit", ID: 1, Draft: boolp(false)},
		{Action: "nope"},
	}
	for _, req := range cases {
		if _, status, err := s.applyPaneTask(appRepo, req); err == nil || status != 400 {
			t.Errorf("%+v = %d %v, want a 400", req, status, err)
		}
	}
}

// A session reaches only the tasks its repo has a part in, and never adds
// parts by number: it files a feature with all of them.
func TestTasks_SessionsStayInTheirTasks(t *testing.T) {
	s := taskServer(t)
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "t", Plan: "p"})
	if _, status, _ := s.applyPaneTask(adminRepo, paneTaskReq{Action: "cancel", ID: 1}); status != 404 {
		t.Fatalf("a repo with no part cancelled it: %d", status)
	}
	if _, status, _ := s.applyPaneTask(adminRepo, paneTaskReq{Action: "edit", ID: 1, Title: "x"}); status != 404 {
		t.Fatalf("a repo with no part edited it: %d", status)
	}
	if _, status, err := s.applyPaneTask(backendRepo, paneTaskReq{Action: "add_part", ID: 1, Plan: "p"}); status != 409 || !strings.Contains(err.Error(), "file with parts") {
		t.Fatalf("a part added by number from a session = %d %v", status, err)
	}
	if parts, _ := s.tasks.Parts(); len(parts) != 1 {
		t.Fatalf("a refused add_part added a part: %+v", parts)
	}
}

// A worker reports on its own part, and pulls another repo into its running
// feature with a part that starts without waiting for a slot.
func TestTasks_Worker(t *testing.T) {
	s := taskServer(t)
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "t", Plan: "p"})
	task, _ := s.tasks.Task(1)
	task.Status = taskq.Running
	s.tasks.SaveTask(*task)
	parts, _ := s.tasks.Parts()
	mine := parts[0]
	mine.Status, mine.PaneID = taskq.Running, "worker-pane"
	s.tasks.SavePart(mine)
	worker := appRepo
	worker.pane = "worker-pane"

	if _, status, _ := s.applyPaneTask(appRepo, paneTaskReq{Action: "report", Status: "done"}); status != 404 {
		t.Fatalf("a session not building it reported: %d", status)
	}
	msg, _, err := s.joinPart(worker, mine, "/p/admin", "a setting for it")
	if err != nil || !strings.Contains(msg, "admin-task-1") {
		t.Fatalf("join = %q, %v", msg, err)
	}
	if _, status, _ := s.joinPart(worker, mine, "/p/admin", "again"); status != 409 {
		t.Fatalf("a second part for admin = %d, want 409", status)
	}
	call(t, s, worker, paneTaskReq{Action: "report", Status: "done", Note: " built it "})
	got := tasksOf(t, s).Tasks[0].Parts
	if got[0].Status != taskq.Ready || got[0].Note != "built it" || got[1].Status != taskq.Pending || got[1].FiledBy != "app-task-1" {
		t.Fatalf("parts after = %+v", got)
	}
}

// A worker that reports done is told to stop and run nothing more where it
// stands: the merge is about to check that folder, and a worker that ran
// the repo's checks again beside it failed its own merge. One that reports
// stuck is not about to be merged, so it is only told it can stop. Each
// reply names the worker's own task.
func TestTasks_ReportReplySaysWhatComesNext(t *testing.T) {
	s := taskServer(t)
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "one", Plan: "p"})
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "two", Plan: "p"})
	parts, _ := s.tasks.Parts()
	for i, pane := range []string{"pane-done", "pane-stuck"} {
		task, _ := s.tasks.Task(parts[i].TaskID)
		task.Status = taskq.Running
		s.tasks.SaveTask(*task)
		parts[i].Status, parts[i].PaneID = taskq.Running, pane
		s.tasks.SavePart(parts[i])
	}
	report := func(pane, status string) string {
		t.Helper()
		who := appRepo
		who.pane = pane
		msg, _, err := s.applyPaneTask(who, paneTaskReq{Action: "report", Status: status, Note: "a note"})
		if err != nil {
			t.Fatalf("%s report from %s: %v", status, pane, err)
		}
		return msg
	}
	const order = "run nothing more in this folder"
	if msg := report("pane-done", "done"); !strings.Contains(msg, order) || !strings.Contains(msg, "task #1 as ready") {
		t.Fatalf("done reply = %q, want its task named and the order to run nothing more", msg)
	}
	if msg := report("pane-stuck", "stuck"); strings.Contains(msg, order) || !strings.Contains(msg, "task #2 as needs_you") || !strings.Contains(msg, "You can stop now") {
		t.Fatalf("stuck reply = %q, want its task named and no order about a merge that is not coming", msg)
	}
}

func TestRepoNamed(t *testing.T) {
	app := t.TempDir()
	os.Mkdir(filepath.Join(app, ".git"), 0o755)
	notGit := filepath.Join(t.TempDir(), "admin")
	os.Mkdir(notGit, 0o755)
	list := []*model.Workspace{
		{RepoPath: notGit},
		{RepoPath: app, Agent: "scout"},
		{RepoPath: app},
	}
	if got, err := repoNamed(list, filepath.Base(app)); err != nil || got != app {
		t.Fatalf("by name = %q, %v", got, err)
	}
	if _, err := repoNamed(list, "admin"); err == nil {
		t.Fatal("a folder that is no git repo was taken")
	}
	if _, err := repoNamed(list[1:2], filepath.Base(app)); err == nil {
		t.Fatal("an agent's session was taken as a repo")
	}
}

func TestTasks_UnknownPaneIsRefused(t *testing.T) {
	s := taskServer(t)
	rec := do(t, s, "POST", "/v1/panes/nope/tasks", `{"action":"list"}`)
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "hosted on this daemon") {
		t.Fatalf("unknown pane = %d %s", rec.Code, rec.Body)
	}
}

func TestTasks_LensRoutes(t *testing.T) {
	s := taskServer(t)
	for _, title := range []string{"one", "two", "three"} {
		call(t, s, appRepo, paneTaskReq{Action: "file", Title: title, Plan: "p"})
	}
	if rec := do(t, s, "POST", "/v1/tasks/3/move", `{"dir":"up"}`); rec.Code != 200 {
		t.Fatalf("move = %d %s", rec.Code, rec.Body)
	}
	if order := tasksOf(t, s).Tasks; order[1].ID != 3 {
		t.Fatalf("after move up = %d,%d,%d", order[0].ID, order[1].ID, order[2].ID)
	}
	if rec := do(t, s, "PATCH", "/v1/tasks/1/parts/1", `{"plan":"edited"}`); rec.Code != 200 {
		t.Fatalf("plan edit = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, "PATCH", "/v1/tasks/2/parts/1", `{"plan":"x"}`); rec.Code != 404 {
		t.Fatalf("another task's part = %d, want 404", rec.Code)
	}
	if rec := do(t, s, "PATCH", "/v1/tasks/2", `{"afterIds":[3,1]}`); rec.Code != 200 {
		t.Fatalf("set after = %d %s", rec.Code, rec.Body)
	}
	do(t, s, "PATCH", "/v1/tasks/1", `{"status":"cancelled"}`)
	if rec := do(t, s, "DELETE", "/v1/tasks/1", ""); rec.Code != 409 || !strings.Contains(rec.Body.String(), "#2") {
		t.Fatalf("delete with a waiter = %d %s", rec.Code, rec.Body)
	}
	// "Stop waiting on #1" sends the list without it: #2 still waits on #3.
	do(t, s, "PATCH", "/v1/tasks/2", `{"afterIds":[3]}`)
	if rec := do(t, s, "DELETE", "/v1/tasks/1", ""); rec.Code != 204 {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if left := tasksOf(t, s).Tasks[1]; left.ID != 2 || fmt.Sprint(left.AfterIDs) != "[3]" || left.Ahead != 1 {
		t.Fatalf("#2 after the edit = #%d after %v, %d ahead; want it to wait on #3 alone", left.ID, left.AfterIDs, left.Ahead)
	}
	if rec := do(t, s, "PATCH", "/v1/tasks/2", `{"afterIds":[]}`); rec.Code != 200 || tasksOf(t, s).Tasks[1].AfterIDs != nil {
		t.Fatalf("clear after = %d %s", rec.Code, rec.Body)
	}
}

// A planner's look is a hint for the builder: the task waits, builds and
// merges like any other, and the hint alone puts no mark on it (the
// builder's For-you lines do, TestTasks_ForYouMark). The planner can set
// or drop the hint, and a lens can still clear it.
func TestTasks_LookMark(t *testing.T) {
	s := taskServer(t)
	msg := call(t, s, appRepo, paneTaskReq{Action: "file", Title: "migration", Plan: "p", Look: boolp(true)})
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "plain", Plan: "p"})
	if !strings.Contains(msg, "the mark shows only if the builder lists something") {
		t.Fatalf("file message = %q, want it to say the builder decides", msg)
	}
	looks := func() string {
		t.Helper()
		got := tasksOf(t, s).Tasks
		return fmt.Sprintf("%v %v %s", got[0].Look, got[1].Look, got[0].Status)
	}
	if looks() != "true false waiting" {
		t.Fatalf("filed = %s, want the first marked, the second not, and the first waiting like any task", looks())
	}
	tasks, parts, _ := s.board()
	if listed := toolAnswerOf(tasks, parts, toolShows{}, nil).Tasks; !listed[0].Look || listed[1].Look || listed[0].ForYou != nil {
		t.Fatalf("the tool lists look = %v, %v, for you %q", listed[0].Look, listed[1].Look, listed[0].ForYou)
	}
	if v := tasksOf(t, s).Tasks[0]; v.Marked {
		t.Fatal("the planner's hint alone marked the task on the lens")
	}

	done, _ := s.tasks.Task(1)
	done.Status = taskq.Done
	s.tasks.SaveTask(*done)
	if rec := do(t, s, "PATCH", "/v1/tasks/1", `{"look":false}`); rec.Code != 200 || looks() != "false false done" {
		t.Fatalf("a person clearing the mark on a merged task = %d %s, now %s", rec.Code, rec.Body, looks())
	}
	call(t, s, appRepo, paneTaskReq{Action: "edit", ID: 2, Look: boolp(true)})
	call(t, s, appRepo, paneTaskReq{Action: "edit", ID: 2, Title: "renamed"}) // no look: left alone
	if looks() != "false true done" {
		t.Fatalf("after the planner marked #2 = %s", looks())
	}
	call(t, s, appRepo, paneTaskReq{Action: "edit", ID: 2, Look: boolp(false)})
	if looks() != "false false done" {
		t.Fatalf("after the planner dropped the mark = %s", looks())
	}
	if _, status, _ := s.applyPaneTask(adminRepo, paneTaskReq{Action: "edit", ID: 2, Look: boolp(true)}); status != 404 || looks() != "false false done" {
		t.Fatalf("a repo with no part marked it: %d, now %s", status, looks())
	}
	if rec := do(t, s, "PATCH", "/v1/tasks/9", `{"look":true}`); rec.Code != 404 {
		t.Fatalf("marking a task that is not there = %d, want 404", rec.Code)
	}
}

// The tool's after is a list of task numbers, and still takes the one
// number (0 for none) that a session's older tool sends until it restarts.
// The task starts after all of them, and the answer names them.
func TestTasks_AfterSeveral(t *testing.T) {
	s := taskServer(t)
	send := func(body string) (string, error) {
		t.Helper()
		var req paneTaskReq
		if err := json.Unmarshal([]byte(body), &req); err != nil {
			return "", err
		}
		msg, _, err := s.applyPaneTask(appRepo, req)
		return msg, err
	}
	after := func(id int64) string {
		t.Helper()
		task, _ := s.tasks.Task(id)
		return fmt.Sprint(task.AfterIDs)
	}
	for _, title := range []string{"one", "two"} {
		call(t, s, appRepo, paneTaskReq{Action: "file", Title: title, Plan: "p"})
	}
	msg, err := send(`{"action":"file","title":"three","plan":"p","after":[2,1,2]}`)
	if err != nil || !strings.Contains(msg, "will not start before tasks #2 and #1 are done and merged") || after(3) != "[2 1]" {
		t.Fatalf("file after two = %q, %v, saved %s", msg, err, after(3))
	}
	if msg, err := send(`{"action":"file","title":"four","plan":"p","after":3}`); err != nil ||
		!strings.Contains(msg, "before task #3 is done and merged") || after(4) != "[3]" {
		t.Fatalf("file after one number = %q, %v, saved %s", msg, err, after(4))
	}
	for _, c := range []struct{ body, want string }{
		{`{"action":"edit","id":3,"title":"renamed"}`, "[2 1]"}, // no after: left alone
		{`{"action":"edit","id":3,"after":[1]}`, "[1]"},
		{`{"action":"edit","id":3,"after":2}`, "[2]"},
		{`{"action":"edit","id":3,"after":0}`, "[]"},
		{`{"action":"edit","id":3,"after":[1,2]}`, "[1 2]"},
		{`{"action":"edit","id":3,"after":[]}`, "[]"},
	} {
		if _, err := send(c.body); err != nil || after(3) != c.want {
			t.Errorf("%s: after = %s, %v; want %s", c.body, after(3), err, c.want)
		}
	}
	if _, err := send(`{"action":"edit","id":3,"after":[1,4]}`); err == nil || !strings.Contains(err.Error(), "loop") {
		t.Errorf("#3 after #4, which waits on #3 = %v, want a loop refused", err)
	}
	if _, err := send(`{"action":"edit","id":3,"after":"2"}`); err == nil || !strings.Contains(err.Error(), "list of task numbers") {
		t.Errorf("after as text = %v, want it refused", err)
	}
}

// Queued again after a cancel, a feature's unbuilt parts start again and a
// built one stays built; a failed part of a running feature can be retried.
func TestTasks_RequeueAndRetry(t *testing.T) {
	s := taskServer(t)
	twoParts(t, s)
	parts, _ := s.tasks.Parts()
	parts[0].Status, parts[1].Status = taskq.Ready, taskq.NeedsYou
	s.tasks.SavePart(parts[0])
	s.tasks.SavePart(parts[1])
	task, _ := s.tasks.Task(1)
	task.Status = taskq.Cancelled
	s.tasks.SaveTask(*task)
	if rec := do(t, s, "PATCH", "/v1/tasks/1", `{"status":"waiting"}`); rec.Code != 200 {
		t.Fatalf("requeue = %d %s", rec.Code, rec.Body)
	}
	got := tasksOf(t, s).Tasks[0].Parts
	if got[0].Status != taskq.Ready || got[1].Status != taskq.Pending {
		t.Fatalf("after requeue = %s, %s", got[0].Status, got[1].Status)
	}
	task.Status = taskq.NeedsYou
	s.tasks.SaveTask(*task)
	parts, _ = s.tasks.Parts()
	parts[1].Status = taskq.Failed
	s.tasks.SavePart(parts[1])
	if v := tasksOf(t, s).Tasks[0].Parts[1]; !v.Retryable {
		t.Fatal("a failed part of a waiting-on-you task is not offered for retry")
	}
	if rec := do(t, s, "PATCH", "/v1/tasks/1/parts/2", `{"retry":true}`); rec.Code != 200 {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, s, "PATCH", "/v1/tasks/1/parts/1", `{"retry":true}`); rec.Code != 409 {
		t.Fatalf("retry of a built part = %d, want 409", rec.Code)
	}
}

// A cancel stops a feature's working parts at once, not on the runner's
// next pass, so a quick Remove leaves nothing running untracked. A built
// part stays built.
func TestTasks_CancelStopsWorkersAtOnce(t *testing.T) {
	s := taskServer(t)
	twoParts(t, s)
	task, _ := s.tasks.Task(1)
	task.Status = taskq.Running
	s.tasks.SaveTask(*task)
	parts, _ := s.tasks.Parts()
	parts[0].Status, parts[0].PaneID, parts[0].Worktree = taskq.Running, "pane-a", t.TempDir()
	parts[1].Status = taskq.Ready
	s.tasks.SavePart(parts[0])
	s.tasks.SavePart(parts[1])
	call(t, s, appRepo, paneTaskReq{Action: "cancel", ID: 1})
	got := tasksOf(t, s).Tasks[0]
	if got.Status != taskq.Cancelled || got.Parts[0].Status != taskq.Pending || got.Parts[0].PaneID != "" ||
		!strings.Contains(got.Parts[0].Note, "cancelled") || got.Parts[1].Status != taskq.Ready {
		t.Fatalf("after cancel = %+v", got)
	}
	if rec := do(t, s, "DELETE", "/v1/tasks/1", ""); rec.Code != 204 {
		t.Fatalf("remove right after cancel = %d %s", rec.Code, rec.Body)
	}
}

// An edit is checked whole before anything is saved, and a plan goes only
// to a part the task already has: the caller's own, or the one it names.
func TestTasks_EditIsAllOrNothing(t *testing.T) {
	s := taskServer(t)
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "t", Plan: "first"})
	long := strings.Repeat("x", taskq.MaxTitle+1)
	if _, status, _ := s.applyPaneTask(appRepo, paneTaskReq{Action: "edit", ID: 1, Plan: "second", Title: long}); status != 409 {
		t.Fatalf("an edit with a bad title = %d, want 409", status)
	}
	if got := tasksOf(t, s).Tasks[0].Parts[0].Plan; got != "first" {
		t.Fatalf("a refused edit saved the plan: %q", got)
	}
	if _, status, _ := s.applyPaneTask(backendRepo, paneTaskReq{Action: "edit", ID: 1, Plan: "mine"}); status != 404 {
		t.Fatalf("a plan edit from a repo with no part = %d, want 404", status)
	}
	if n := len(tasksOf(t, s).Tasks[0].Parts); n != 1 {
		t.Fatalf("an edit added a part: %d parts", n)
	}
	call(t, s, appRepo, paneTaskReq{Action: "edit", ID: 1, Plan: "second"})
	if got := tasksOf(t, s).Tasks[0].Parts[0].Plan; got != "second" {
		t.Fatalf("plan edit = %q", got)
	}

	// The lead wrote every part, so it can fix another repo's plan by name.
	twoParts(t, s) // #2: app and backend
	call(t, s, appRepo, paneTaskReq{Action: "edit", ID: 2, Repo: "backend", Plan: "backend, better"})
	parts := tasksOf(t, s).Tasks[1].Parts
	if parts[0].Plan != "p" || parts[1].Plan != "backend, better" {
		t.Fatalf("named-part edit = %q / %q, want only backend changed", parts[0].Plan, parts[1].Plan)
	}
	if _, status, _ := s.applyPaneTask(appRepo, paneTaskReq{Action: "edit", ID: 2, Repo: "admin", Plan: "x"}); status != 404 {
		t.Fatalf("an edit naming a repo with no part = %d, want 404", status)
	}
}

// A part is filed to start with the normal model unless its planner calls
// it hard. An edit changes that for one part and leaves its plan alone,
// and, like a plan, only before the task starts.
func TestTasks_HardPartsStartOnTheStrongerModel(t *testing.T) {
	s := taskServer(t)
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "plain", Plan: "p"})
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "tricky", Plan: "p", Hard: boolp(true)})
	runOf := func(task, part int) taskq.Run { return taskq.RunOf(tasksOf(t, s).Tasks[task].Parts[part].Part) }
	if runOf(0, 0) != taskq.NormalRun || runOf(1, 0) != taskq.HardRun {
		t.Fatalf("filed runs = %+v %+v, want normal then hard", runOf(0, 0), runOf(1, 0))
	}
	if p := tasksOf(t, s).Tasks[0].Parts[0]; p.Model != taskq.NormalRun.Model || p.Effort != taskq.NormalRun.Effort {
		t.Fatalf("a normal part is saved without its model: %+v", p.Part)
	}

	call(t, s, appRepo, paneTaskReq{Action: "edit", ID: 1, Hard: boolp(true)})
	if p := tasksOf(t, s).Tasks[0].Parts[0]; taskq.RunOf(p.Part) != taskq.HardRun || p.Plan != "p" {
		t.Fatalf("an edit to hard = %+v", p.Part)
	}
	call(t, s, appRepo, paneTaskReq{Action: "edit", ID: 1, Title: "renamed"})
	if runOf(0, 0) != taskq.HardRun {
		t.Fatalf("an edit that says nothing about hard changed it: %+v", runOf(0, 0))
	}
	call(t, s, appRepo, paneTaskReq{Action: "edit", ID: 1, Hard: boolp(false)})
	if runOf(0, 0) != taskq.NormalRun {
		t.Fatalf("an edit back to normal = %+v", runOf(0, 0))
	}

	twoParts(t, s) // #3: app and backend, filed before parts had a model
	call(t, s, appRepo, paneTaskReq{Action: "edit", ID: 3, Repo: "backend", Hard: boolp(true)})
	if parts := tasksOf(t, s).Tasks[2].Parts; parts[0].Model != "" || taskq.RunOf(parts[1].Part) != taskq.HardRun {
		t.Fatalf("a named part's edit = %+v / %+v, want only backend changed", parts[0].Part, parts[1].Part)
	}

	task, _ := s.tasks.Task(1)
	task.Status = taskq.Running
	s.tasks.SaveTask(*task)
	if _, status, _ := s.applyPaneTask(appRepo, paneTaskReq{Action: "edit", ID: 1, Hard: boolp(true)}); status != 409 {
		t.Fatalf("a started task's part was made hard: %d, want 409", status)
	}
	if runOf(0, 0) != taskq.NormalRun {
		t.Fatalf("a refused edit changed the part: %+v", runOf(0, 0))
	}
}

// Each ccmux window has its own queue: a session in no window cannot file,
// counts come per window, "starts after" stays inside the window, and a
// move trades places only with a task of the same window.
func TestTasks_EachWindowHasItsOwnQueue(t *testing.T) {
	s := taskServer(t)
	plan := "a plan long enough to say what to build"
	if _, status, err := s.applyPaneTask(taskFiler{repo: "/p/loose", session: "loose"}, paneTaskReq{Action: "file", Title: "Loose", Plan: plan}); err == nil || status != 409 || !strings.Contains(err.Error(), "no ccmux window") {
		t.Fatalf("filing from no window = %d %v", status, err)
	}
	other := taskFiler{repo: "/p/site", session: "site", window: "w2"}
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "One", Plan: plan})   // #1 in w1
	call(t, s, other, paneTaskReq{Action: "file", Title: "Two", Plan: plan})     // #2 in w2
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "Three", Plan: plan}) // #3 in w1

	got := tasksOf(t, s)
	if got.Counts["w1"][taskq.Waiting] != 2 || got.Counts["w2"][taskq.Waiting] != 1 {
		t.Fatalf("counts = %v", got.Counts)
	}
	if got.Tasks[1].WindowID != "w2" {
		t.Fatalf("task 2 window = %q", got.Tasks[1].WindowID)
	}
	if _, _, err := s.applyPaneTask(appRepo, paneTaskReq{Action: "file", Title: "Four", Plan: plan, After: afterp(2)}); err == nil {
		t.Fatal("a task started after another window's task")
	}

	// #1 and #3 wait in w1: up trades #3 with #1, never with w2's #2
	// sitting between them.
	rec := do(t, s, "POST", "/v1/tasks/3/move", `{"dir":"up"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"moved":true`) {
		t.Fatalf("move = %d %s", rec.Code, rec.Body)
	}
	order := []int64{}
	for _, v := range tasksOf(t, s).Tasks {
		order = append(order, v.ID)
	}
	if fmt.Sprint(order) != "[3 2 1]" {
		t.Fatalf("order after the move = %v, want [3 2 1] (#3 traded with #1, #2 untouched)", order)
	}
}

// "Send back to worker" is offered only while the worker's pane is open,
// and the route answers the rule's refusal as a conflict, not a crash; with
// no runner it says the runner is not there.
func TestTasks_SendBackRoute(t *testing.T) {
	s := taskServer(t)
	twoParts(t, s)
	parts, _ := s.tasks.Parts()
	parts[0].Status, parts[0].PaneID = taskq.Ready, "gone-pane"
	s.tasks.SavePart(parts[0])
	task, _ := s.tasks.Task(1)
	task.Status = taskq.MergeFailed
	s.tasks.SaveTask(*task)
	if v := tasksOf(t, s).Tasks[0].Parts[0]; v.SendBackable {
		t.Fatal("offered to send back to a worker whose pane is gone")
	}
	if rec := do(t, s, "POST", "/v1/tasks/1/parts/1/send-back", ""); rec.Code != 503 {
		t.Fatalf("no runner = %d %s, want 503", rec.Code, rec.Body)
	}
	s.taskRunner = &taskq.Runner{Store: s.tasks, Host: taskHost{mgr: s.mgr}, Lock: &s.tasksMu, Now: time.Now}
	if rec := do(t, s, "POST", "/v1/tasks/1/parts/2/send-back", ""); rec.Code != 409 || !strings.Contains(rec.Body.String(), "only a built part") {
		t.Fatalf("unbuilt part = %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := do(t, s, "POST", "/v1/tasks/1/parts/9/send-back", ""); rec.Code != 409 {
		t.Fatalf("no such part = %d %s, want 409", rec.Code, rec.Body)
	}
	if got := tasksOf(t, s).Tasks[0]; got.Status != taskq.MergeFailed || got.Parts[1].Status != parts[1].Status {
		t.Fatalf("a refused send-back changed the task: %+v", got)
	}
}

// With no bus, the runner's message reaches nobody and says so.
func TestTaskHost_TellWorkerWithoutABus(t *testing.T) {
	s := taskServer(t)
	if err := (taskHost{mgr: s.mgr}).TellWorker("pane-1", "", "hi"); err == nil {
		t.Fatal("a message with no bus was reported delivered")
	}
}

// Started after EnablePeers, the runner holds the bus. This does not pin
// the order main.go calls them in (only its comment there does): the first
// build started the runner first, and no worker could ever be told.
func TestStartTaskRunner_TakesTheBus(t *testing.T) {
	s := agentsServer(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s.SetTasks(st)
	s.EnablePeers(peers.NewService(st, s.mgr, testSecret))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.StartTaskRunner(ctx, time.Hour, 1, t.TempDir(), nil, "a test")
	if h, ok := s.taskRunner.Host.(taskHost); !ok || h.peers == nil {
		t.Fatalf("the runner's host has no bus: %+v", s.taskRunner.Host)
	}
}

// A daemon whose runner is stopped (-task-slots 0) still acts on the end of
// a merge the last daemon started: the handlers are there, though nothing
// ticks and the routes still answer that no runner runs. With no queue at
// all there is nothing to hand the job manager.
func TestStartTaskRunner_AStoppedRunnerStillSettlesJobs(t *testing.T) {
	s := taskServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if got := s.TaskJobHandlers(); got != nil {
		t.Fatalf("handlers before the runner is made: %v", got)
	}
	s.StartTaskRunner(ctx, time.Hour, 0, t.TempDir(), nil, "a test")
	if s.taskRunner != nil {
		t.Fatal("slots 0 started a runner")
	}
	got := s.TaskJobHandlers()
	if got[taskq.MergeKind] == nil || got[taskq.TidyKind] == nil || len(got) != 2 {
		t.Fatalf("a stopped runner hands over a handler per kind of job the queue starts: %v", got)
	}
	bare := &Server{}
	bare.StartTaskRunner(ctx, time.Hour, 1, t.TempDir(), nil, "a test")
	if bare.TaskJobHandlers() != nil || bare.taskRunner != nil {
		t.Fatal("a daemon with no queue made a runner")
	}
}

// Each task carries its place in line and the arrows a lens may draw: a
// waiting task's ↑/↓ trade with the row next to it in a list sorted by
// Ahead, so #4 (can start) moves up past #2 (one ahead) to trade with #3.
func TestTasks_ArrowsFollowThePlaceInLine(t *testing.T) {
	s := taskServer(t)
	add := func(status string, after int64) {
		t.Helper()
		if _, err := s.tasks.AddTaskWithParts(store.Task{Title: "t", Status: status, AfterIDs: taskq.AfterList([]int64{after}), WindowID: "w1", FiledBy: "app"},
			[]store.Part{{RepoPath: "/p/app", Plan: "p", Status: taskq.Pending}}); err != nil {
			t.Fatal(err)
		}
	}
	add(taskq.Running, 0) // #1
	add(taskq.Waiting, 1) // #2, one ahead
	add(taskq.Waiting, 0) // #3
	add(taskq.Waiting, 0) // #4
	byID := map[int64]taskView{}
	for _, v := range tasksOf(t, s).Tasks {
		byID[v.ID] = v
	}
	if byID[2].Ahead != 1 || byID[3].Ahead != 0 || byID[2].CanUp || byID[2].CanDown {
		t.Fatalf("#2 = ahead %d up %v down %v, #3 ahead %d; want 1, no arrows, 0",
			byID[2].Ahead, byID[2].CanUp, byID[2].CanDown, byID[3].Ahead)
	}
	if byID[3].CanUp || !byID[3].CanDown || !byID[4].CanUp || byID[4].CanDown || byID[1].CanUp || byID[1].CanDown {
		t.Fatalf("arrows #3 %v/%v #4 %v/%v #1 %v/%v", byID[3].CanUp, byID[3].CanDown, byID[4].CanUp, byID[4].CanDown, byID[1].CanUp, byID[1].CanDown)
	}
	if rec := do(t, s, "POST", "/v1/tasks/4/move", `{"dir":"up"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"moved":true`) {
		t.Fatalf("move = %d %s", rec.Code, rec.Body)
	}
	var order []int64
	for _, v := range tasksOf(t, s).Tasks {
		order = append(order, v.ID)
	}
	if fmt.Sprint(order) != "[1 2 4 3]" {
		t.Fatalf("queue after ↑ on #4 = %v, want [1 2 4 3] (#2 untouched)", order)
	}
}

// The started runner reads the numbers the lens stores: a window paused
// through the manager reads 0 in the runner, and a window nobody set has no
// number there (it runs the default). Without this wiring the lens would
// show Paused while the window kept starting tasks.
func TestStartTaskRunner_ReadsEachWindowsNumber(t *testing.T) {
	s := windowsFixture(t, fakeResolver{login: "patric@x.com", ok: true},
		&model.Workspace{ID: "w1"}, &model.Workspace{ID: "w2"})
	st, err := store.Open(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s.SetTasks(st)
	_ = putGroupReq(t, s, "w1", "ALPHA")
	_ = putGroupReq(t, s, "w2", "BETA")
	a, _ := s.mgr.WindowByName("ALPHA")
	b, _ := s.mgr.WindowByName("BETA")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.StartTaskRunner(ctx, time.Hour, 1, t.TempDir(), nil, "a test")
	if err := s.mgr.SetWindowSlots(a, 0); err != nil {
		t.Fatal(err)
	}
	if s.taskRunner.WindowSlots == nil {
		t.Fatal("the started runner reads no window numbers")
	}
	own, err := s.taskRunner.WindowSlots()
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := own[a]; !ok || n != 0 {
		t.Fatalf("runner reads ALPHA as %d %v, want 0", n, ok)
	}
	if _, ok := own[b]; ok {
		t.Fatalf("runner reads a number for BETA, which nobody set: %v", own)
	}
}

// Retry on a feature whose parts all failed lists it as Waiting with both
// parts to start again (one press retries the feature); a feature with a
// part still at work keeps its status and only the pressed part restarts.
func TestTasks_RetryAnIdleFeatureLiningItUpAsWaiting(t *testing.T) {
	s := taskServer(t)
	twoParts(t, s) // #1: parts 1 (app) and 2 (backend)
	twoParts(t, s) // #2: parts 3 and 4
	parts, _ := s.tasks.Parts()
	for i, st := range []string{taskq.Failed, taskq.Failed, taskq.Running, taskq.Failed} {
		parts[i].Status = st
		s.tasks.SavePart(parts[i])
	}
	for _, id := range []int64{1, 2} {
		task, _ := s.tasks.Task(id)
		task.Status = taskq.NeedsYou
		s.tasks.SaveTask(*task)
	}
	for _, path := range []string{"/v1/tasks/1/parts/2", "/v1/tasks/2/parts/4"} {
		if rec := do(t, s, "PATCH", path, `{"retry":true}`); rec.Code != 200 {
			t.Fatalf("retry %s = %d %s", path, rec.Code, rec.Body)
		}
	}
	got := tasksOf(t, s).Tasks
	if got[0].Status != taskq.Waiting || got[0].Parts[0].Status != taskq.Pending || got[0].Parts[1].Status != taskq.Pending {
		t.Fatalf("#1 = %s with %s/%s, want waiting with both parts pending", got[0].Status, got[0].Parts[0].Status, got[0].Parts[1].Status)
	}
	if got[1].Status != taskq.NeedsYou || got[1].Parts[0].Status != taskq.Running || got[1].Parts[1].Status != taskq.Pending {
		t.Fatalf("#2 = %s with %s/%s, want needs_you, running part untouched, retried part pending", got[1].Status, got[1].Parts[0].Status, got[1].Parts[1].Status)
	}
}

// The started runner reads the cap across windows from the same place the
// Settings page saves it. A runner built without that reads no cap at all,
// and the page would go on showing, saving and reading back a number that
// holds nothing.
func TestStartTaskRunner_ReadsTheCapAcrossWindows(t *testing.T) {
	s := windowsFixture(t, fakeResolver{login: "patric@x.com", ok: true}, &model.Workspace{ID: "w1"})
	st, err := store.Open(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s.SetTasks(st)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.StartTaskRunner(ctx, time.Hour, 1, t.TempDir(), nil, "a test")
	if s.taskRunner.TotalSlots == nil {
		t.Fatal("the started runner reads no cap across windows")
	}
	if n, err := s.taskRunner.TotalSlots(); n != 0 || err != nil {
		t.Fatalf("with no cap set the runner reads %d %v, want 0 (none)", n, err)
	}
	if err := s.mgr.SetTaskSlotsTotal(2); err != nil {
		t.Fatal(err)
	}
	if n, err := s.taskRunner.TotalSlots(); n != 2 || err != nil {
		t.Fatalf("after the cap is set to 2 the runner reads %d %v", n, err)
	}
	if s.taskRunner.BuilderSDK == nil {
		t.Fatal("the started runner reads no builder sdk")
	}
	if sdk, err := s.taskRunner.BuilderSDK(); sdk != store.BuilderFiler || err != nil {
		t.Fatalf("default builder mode = %q %v, want filer", sdk, err)
	}
	if err := s.mgr.SetTaskBuilderSDK(store.SDKAntigravity); err != nil {
		t.Fatal(err)
	}
	if sdk, err := s.taskRunner.BuilderSDK(); sdk != store.SDKAntigravity || err != nil {
		t.Fatalf("after setting antigravity the runner reads %q %v", sdk, err)
	}
}

// runningWorker starts task id's only part in pane, the way the runner
// does, and returns who that worker is.
func runningWorker(t *testing.T, s *Server, id int64, pane string) taskFiler {
	t.Helper()
	task, _ := s.tasks.Task(id)
	task.Status = taskq.Running
	s.tasks.SaveTask(*task)
	parts, _ := s.tasks.Parts()
	for _, p := range parts {
		if p.TaskID == id {
			p.Status, p.PaneID = taskq.Running, pane
			s.tasks.SavePart(p)
		}
	}
	w := appRepo
	w.pane = pane
	return w
}

// The builder decides the mark: a report with no lines leaves the task
// unmarked, one with lines marks it on the lens and in the tool's list. A
// person marking it read takes the mark away and keeps the lines; a later
// report with lines puts it back. Too many lines are refused.
func TestTasks_ForYouMark(t *testing.T) {
	s := taskServer(t)
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "plain", Plan: "p", Look: boolp(true)})
	call(t, s, appRepo, paneTaskReq{Action: "file", Title: "billing", Plan: "p"})
	quiet, busy := runningWorker(t, s, 1, "pane-1"), runningWorker(t, s, 2, "pane-2")
	if _, status, err := s.applyPaneTask(busy, paneTaskReq{Action: "report", Status: "done", Read: []string{"a", "b", "c", "d"}}); status != 409 || err == nil {
		t.Fatalf("four lines = %d %v, want 409", status, err)
	}
	call(t, s, quiet, paneTaskReq{Action: "report", Status: "done", Note: "built"})
	call(t, s, busy, paneTaskReq{Action: "report", Status: "stuck", Note: "half", Read: []string{"Prices change for every plan.", " Receipts email customers. "}})
	marks := func() string {
		t.Helper()
		v := tasksOf(t, s).Tasks
		return fmt.Sprintf("%v %v %q", v[0].Marked, v[1].Marked, v[1].Parts[0].ForYou)
	}
	if got := marks(); got != `false true ["Prices change for every plan." "Receipts email customers."]` {
		t.Fatalf("after the reports = %s", got)
	}
	tasks, parts, _ := s.board()
	listed := toolAnswerOf(tasks, parts, toolShows{}, nil).Tasks
	if listed[0].ForYou != nil || len(listed[1].ForYou) != 2 {
		t.Fatalf("the tool lists for you = %q, %q", listed[0].ForYou, listed[1].ForYou)
	}
	if rec := do(t, s, "PATCH", "/v1/tasks/2", `{"read":true}`); rec.Code != 200 || marks() != `false false ["Prices change for every plan." "Receipts email customers."]` {
		t.Fatalf("mark as read = %d %s, now %s", rec.Code, rec.Body, marks())
	}
	tasks, parts, _ = s.board()
	if listed := toolAnswerOf(tasks, parts, toolShows{}, nil).Tasks; listed[1].ForYou != nil {
		t.Fatalf("the tool still lists read lines: %q", listed[1].ForYou)
	}
	call(t, s, busy, paneTaskReq{Action: "report", Status: "done", Note: "all of it"}) // no read: lines kept, still read
	if got := marks(); got != `false false ["Prices change for every plan." "Receipts email customers."]` {
		t.Fatalf("a report without read = %s", got)
	}
	parts, _ = s.tasks.Parts()
	p := parts[1]
	p.Status = taskq.Running
	s.tasks.SavePart(p)
	call(t, s, busy, paneTaskReq{Action: "report", Status: "done", Read: []string{"Also drops old rows."}})
	if got := marks(); got != `false true ["Also drops old rows."]` {
		t.Fatalf("new lines after a read = %s", got)
	}
}

func strp(s string) *string { return &s }

func TestTasks_FilingSDKDetection(t *testing.T) {
	s := taskServer(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s.runnerRows = st
	repoDir := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	ws, err := s.mgr.CreateAgentHome("app", "tester", "w1", "", repoDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.mgr.SeedWindowMembership(ws.ID, "w1"); err != nil {
		t.Fatal(err)
	}

	agySess := store.RunnerSession{ID: "s-agy", PaneID: "pane-agy", WorkspaceID: ws.ID, Name: "app-agy", Cwd: repoDir, Wanted: store.SessionRunning, SDK: store.SDKAntigravity}
	claudeSess := store.RunnerSession{ID: "s-cl", PaneID: "pane-cl", WorkspaceID: ws.ID, Name: "app-cl", Cwd: repoDir, Wanted: store.SessionRunning, SDK: store.SDKClaude}
	ocSess := store.RunnerSession{ID: "s-oc", PaneID: "pane-oc", WorkspaceID: ws.ID, Name: "app-oc", Cwd: repoDir, Wanted: store.SessionRunning, SDK: store.SDKOpenCode}
	codexSess := store.RunnerSession{ID: "s-cx", PaneID: "pane-cx", WorkspaceID: ws.ID, Name: "app-cx", Cwd: repoDir, Wanted: store.SessionRunning, SDK: store.SDKCodex}
	for _, sess := range []store.RunnerSession{agySess, claudeSess, ocSess, codexSess} {
		if err := st.AddRunnerSession(sess); err != nil {
			t.Fatal(err)
		}
		s.mgr.SyncRunnerPane(sess)
	}

	whoAgy, status, msg := s.taskFilerOfPane("pane-agy")
	if msg != "" || status != 0 || whoAgy.sdk != store.SDKAntigravity {
		t.Fatalf("antigravity pane filer = %+v (%d %q)", whoAgy, status, msg)
	}
	whoCl, status, msg := s.taskFilerOfPane("pane-cl")
	if msg != "" || status != 0 || whoCl.sdk != store.SDKClaude {
		t.Fatalf("claude pane filer = %+v (%d %q), want claude", whoCl, status, msg)
	}
	whoOC, status, msg := s.taskFilerOfPane("pane-oc")
	if msg != "" || status != 0 || whoOC.sdk != store.SDKOpenCode {
		t.Fatalf("opencode pane filer = %+v (%d %q), want opencode", whoOC, status, msg)
	}
	whoCX, status, msg := s.taskFilerOfPane("pane-cx")
	if msg != "" || status != 0 || whoCX.sdk != store.SDKCodex {
		t.Fatalf("codex pane filer = %+v (%d %q), want codex", whoCX, status, msg)
	}
	if sdk, err := s.filingSDK("non-runner-pane"); err != nil || sdk != store.SDKClaude {
		t.Fatalf("non-runner pane sdk = %q %v, want claude", sdk, err)
	}
	s.runnerRows = unreadableRows{runnerRows: st, broken: map[string]bool{"s-agy": true}}
	if _, status, msg := s.taskFilerOfPane("pane-agy"); status != 500 || !strings.Contains(msg, "sdk") {
		t.Fatalf("broken runnerRows = %d %q, want 500", status, msg)
	}
}

func TestTasks_SDKOnFilingEditAndRetry(t *testing.T) {
	s := taskServer(t)
	root := t.TempDir()
	appDir, backendDir := filepath.Join(root, "app"), filepath.Join(root, "backend")
	for _, d := range []string{appDir, backendDir} {
		if err := os.MkdirAll(filepath.Join(d, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	appWS, err := s.mgr.CreateAgentHome("app", "tester", "w1", "", appDir)
	if err != nil {
		t.Fatal(err)
	}
	backendWS, err := s.mgr.CreateAgentHome("backend", "tester", "w1", "", backendDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{appWS.ID, backendWS.ID} {
		if err := s.mgr.SeedWindowMembership(id, "w1"); err != nil {
			t.Fatal(err)
		}
	}
	s.mgr.SyncRunnerPane(store.RunnerSession{ID: "s-app", PaneID: "pane-app", WorkspaceID: appWS.ID, Name: "app", Cwd: appDir, Wanted: store.SessionRunning, SDK: store.SDKAntigravity})
	filerApp := taskFiler{repo: appDir, session: "app", pane: "pane-app", window: "w1", sdk: store.SDKClaude}
	agyFiler := taskFiler{repo: appDir, session: "app", pane: "pane-app", window: "w1", sdk: store.SDKAntigravity}

	// Refusal of unavailable non-Claude SDKs (409) and unknown SDKs (400).
	for _, unavailable := range []string{store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex} {
		if _, status, _ := s.applyPaneTask(filerApp, paneTaskReq{Action: "file", Title: "no " + unavailable, Plan: "p", SDK: strp(unavailable)}); status != 409 {
			t.Fatalf("filing a %s part when unavailable = %d, want 409", unavailable, status)
		}
	}
	if _, status, _ := s.applyPaneTask(filerApp, paneTaskReq{Action: "file", Title: "bad sdk", Plan: "p", SDK: strp("bogus")}); status != 400 {
		t.Fatalf("filing with unknown sdk = %d, want 400", status)
	}

	s.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true, codex: true})
	call(t, s, agyFiler, paneTaskReq{Action: "file", Title: "from agy", Plan: "p"})
	call(t, s, filerApp, paneTaskReq{Action: "file", Title: "from claude", Plan: "p", Hard: boolp(true)})
	// Explicit sdk: "" is no pick (follows the filer); sdk: "claude" is saved
	// as the part's own. Every part, parts entries too, carries the filer.
	call(t, s, agyFiler, paneTaskReq{
		Action: "file", Title: "explicit overrides", Plan: "p", SDK: strp(""),
		Parts: []partReq{{Repo: "backend", Plan: "bp", Hard: true, SDK: strp(store.SDKClaude)}},
	})
	got := tasksOf(t, s).Tasks
	if p := got[0].Parts[0]; p.SDK != "" || p.FilerSDK != store.SDKAntigravity || p.WillRun == nil || *p.WillRun != taskq.AgyNormalRun {
		t.Fatalf("filed from antigravity = %+v will run %+v", p.Part, p.WillRun)
	}
	if p := got[1].Parts[0]; p.SDK != "" || p.FilerSDK != store.SDKClaude || p.Model != taskq.HardRun.Model || *p.WillRun != taskq.HardRun {
		t.Fatalf("filed from claude = %+v will run %+v", p.Part, p.WillRun)
	}
	if p0, p1 := got[2].Parts[0], got[2].Parts[1]; p0.SDK != "" || p0.FilerSDK != store.SDKAntigravity || *p0.WillRun != taskq.AgyNormalRun ||
		p1.SDK != store.SDKClaude || p1.FilerSDK != store.SDKAntigravity || p1.Model != taskq.HardRun.Model {
		t.Fatalf("explicit overrides from agy filer = %+v / %+v", p0.Part, p1.Part)
	}
	// Always Claude overrides the filer, never a part's own pick.
	if err := s.mgr.SetTaskBuilderSDK(store.SDKClaude); err != nil {
		t.Fatal(err)
	}
	if p := tasksOf(t, s).Tasks[0].Parts[0]; *p.WillRun != taskq.NormalRun {
		t.Fatalf("antigravity-filed part under Always Claude will run %+v", p.WillRun)
	}
	if err := s.mgr.SetTaskBuilderSDK(store.BuilderFiler); err != nil {
		t.Fatal(err)
	}
	call(t, s, filerApp, paneTaskReq{Action: "edit", ID: 2, SDK: strp(store.SDKAntigravity)})
	if p := tasksOf(t, s).Tasks[1].Parts[0]; p.SDK != store.SDKAntigravity || p.Model != taskq.AgyHardRun.Model || p.Effort != taskq.AgyHardRun.Effort {
		t.Fatalf("after tool edit sdk = %+v", p.Part)
	}
	// Clearing back to "" preserves HardRun.
	call(t, s, filerApp, paneTaskReq{Action: "edit", ID: 2, SDK: strp("")})
	if p := tasksOf(t, s).Tasks[1].Parts[0]; p.SDK != "" || p.Model != taskq.HardRun.Model || p.Effort != taskq.HardRun.Effort {
		t.Fatalf("after clearing sdk back to default = %+v", p.Part)
	}
	if _, status, _ := s.applyPaneTask(filerApp, paneTaskReq{Action: "edit", ID: 2, SDK: strp("bogus")}); status != 400 {
		t.Fatalf("edit with unknown sdk = %d, want 400", status)
	}
	// Refused sdk+retry leaves the failed part untouched; valid sdk+retry saves both.
	tk, _ := s.tasks.Task(2)
	tk.Status = taskq.NeedsYou
	s.tasks.SaveTask(*tk)
	ps, _ := s.tasks.Parts()
	for _, p := range ps {
		if p.TaskID == 2 {
			p.Status = taskq.Failed
			p.SDK, p.Model, p.Effort = "", taskq.HardRun.Model, taskq.HardRun.Effort
			s.tasks.SavePart(p)
			s.SetSDKCatalog(stubSDKCatalog{agy: false})
			if rec := do(t, s, "PATCH", fmt.Sprintf("/v1/tasks/2/parts/%d", p.ID), `{"sdk":"antigravity","retry":true}`); rec.Code != 409 {
				t.Fatalf("unavailable sdk+retry = %d, want 409", rec.Code)
			}
			if cur := tasksOf(t, s).Tasks[1].Parts[0]; cur.Status != taskq.Failed || cur.SDK != "" {
				t.Fatalf("failed sdk+retry mutated part: %+v", cur.Part)
			}
			s.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true, codex: true})
			rec := do(t, s, "PATCH", fmt.Sprintf("/v1/tasks/2/parts/%d", p.ID), `{"sdk":"antigravity","retry":true}`)
			if rec.Code != 200 {
				t.Fatalf("patch sdk+retry = %d %s", rec.Code, rec.Body)
			}
		}
	}
	if p := tasksOf(t, s).Tasks[1].Parts[0]; p.Status != taskq.Pending || p.SDK != store.SDKAntigravity || p.Model != taskq.AgyHardRun.Model {
		t.Fatalf("after sdk+retry = %+v", p.Part)
	}

	// OpenCode and Codex parts use configured default models in WillRun.
	if err := s.mgr.SetTaskBuilderModels(map[string]store.BuilderModels{
		store.SDKOpenCode: {Normal: "openai/gpt-5", Hard: "openai/o3"},
	}); err != nil {
		t.Fatal(err)
	}
	call(t, s, filerApp, paneTaskReq{Action: "file", Title: "oc task", Plan: "p", SDK: strp(store.SDKOpenCode)})
	call(t, s, filerApp, paneTaskReq{Action: "file", Title: "cx task", Plan: "p", Hard: boolp(true), SDK: strp(store.SDKCodex)})
	all := tasksOf(t, s).Tasks
	if p := all[len(all)-2].Parts[0]; p.WillRun == nil || *p.WillRun != (taskq.Run{SDK: store.SDKOpenCode, Model: "openai/gpt-5", Effort: "medium"}) {
		t.Fatalf("opencode part WillRun = %+v", p.WillRun)
	}
	if p := all[len(all)-1].Parts[0]; p.WillRun == nil || *p.WillRun != (taskq.Run{SDK: store.SDKCodex, Effort: "high"}) {
		t.Fatalf("codex part WillRun = %+v", p.WillRun)
	}
}

type tidyOpenJobs struct {
	taskq.Jobs
	open map[string]*store.Job
	err  error
}

func (j tidyOpenJobs) OpenJob(subject string) (*store.Job, error) {
	if j.err != nil {
		return nil, j.err
	}
	return j.open[subject], nil
}

// Cancelling a task removes its parts' worktrees, clears worktree/branch, and
// resets a ready part whose worktree was deleted back to pending so a requeue
// starts fresh. A removal failure is noted without blocking cancel, and a
// subsequent DELETE retries removing the leftover worktree.
func TestTasks_CancelAndDeleteRemoveWorktrees(t *testing.T) {
	s := taskServer(t)
	var dropped []string
	var dropErr error
	s.dropTaskWork = func(repo, wt, branch string) error {
		dropped = append(dropped, repo+"|"+wt+"|"+branch)
		return dropErr
	}
	twoParts(t, s)
	tk, _ := s.tasks.Task(1)
	tk.Status = taskq.Running
	s.tasks.SaveTask(*tk)
	parts, _ := s.tasks.Parts()
	parts[0].Status, parts[0].Worktree, parts[0].Branch, parts[0].PaneID = taskq.Running, "/wt/app/task-1", "task/1-x", "p-1"
	parts[1].Status, parts[1].Worktree, parts[1].Branch = taskq.Ready, "/wt/be/task-1", "task/1-x"
	s.tasks.SavePart(parts[0])
	s.tasks.SavePart(parts[1])

	if rec := do(t, s, "PATCH", "/v1/tasks/1", `{"status":"cancelled"}`); rec.Code != 200 {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body)
	}
	if len(dropped) != 2 || dropped[0] != "/p/app|/wt/app/task-1|task/1-x" || dropped[1] != "/p/backend|/wt/be/task-1|task/1-x" {
		t.Fatalf("dropped on cancel = %v", dropped)
	}
	got := tasksOf(t, s).Tasks[0]
	for i, p := range got.Parts {
		if p.Status != taskq.Pending || p.Worktree != "" || p.Branch != "" || p.PaneID != "" {
			t.Fatalf("part %d after cancel = %+v, want pending with cleared worktree/branch/pane", i, p.Part)
		}
	}

	// Task #2: cancel when removal fails logs/notes it and keeps worktree; DELETE retries removal.
	twoParts(t, s)
	tk2, _ := s.tasks.Task(2)
	tk2.Status = taskq.Running
	s.tasks.SaveTask(*tk2)
	parts, _ = s.tasks.Parts()
	for _, p := range parts {
		if p.TaskID == 2 && p.RepoPath == "/p/app" {
			p.Status, p.Worktree, p.Branch = taskq.Running, "/wt/app/task-2", "task/2-y"
			s.tasks.SavePart(p)
		}
	}
	dropped = nil
	dropErr = errors.New("busy")
	if rec := do(t, s, "PATCH", "/v1/tasks/2", `{"status":"cancelled"}`); rec.Code != 200 {
		t.Fatalf("cancel with failing drop = %d %s", rec.Code, rec.Body)
	}
	t2 := tasksOf(t, s).Tasks[1]
	if !strings.Contains(t2.Note, "worktree kept") || t2.Parts[0].Worktree != "/wt/app/task-2" {
		t.Fatalf("failed drop on cancel = note:%q part:%+v", t2.Note, t2.Parts[0].Part)
	}
	dropped = nil
	dropErr = nil
	if rec := do(t, s, "DELETE", "/v1/tasks/2", ""); rec.Code != 204 {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	// Task #3: real repo flock contention via SetTaskLocksDir. Cancel notes
	// "repo busy" without blocking; DELETE returns 409 and preserves the row
	// until the lock is released, then succeeds with 204 and drops the worktree.
	locksDir := t.TempDir()
	s.SetTaskLocksDir(locksDir)
	s.taskLockTimeout = 60 * time.Millisecond
	twoParts(t, s) // #3
	tk3, _ := s.tasks.Task(3)
	tk3.Status = taskq.Running
	s.tasks.SaveTask(*tk3)
	parts, _ = s.tasks.Parts()
	for _, p := range parts {
		if p.TaskID == 3 && p.RepoPath == "/p/app" {
			p.Status, p.Worktree, p.Branch = taskq.Running, "/wt/app/task-3", "task/3-z"
			s.tasks.SavePart(p)
		}
	}
	held, err := jobs.LockRepos(context.Background(), locksDir, []string{"/p/app"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	dropped = nil
	if rec := do(t, s, "PATCH", "/v1/tasks/3", `{"status":"cancelled"}`); rec.Code != 200 {
		held.Release()
		t.Fatalf("cancel while repo locked = %d %s", rec.Code, rec.Body)
	}
	if got3, _ := s.tasks.Task(3); !strings.Contains(got3.Note, "repo busy") {
		held.Release()
		t.Fatalf("cancel while locked note = %q, want repo busy", got3.Note)
	}
	if rec := do(t, s, "DELETE", "/v1/tasks/3", ""); rec.Code != 409 {
		held.Release()
		t.Fatalf("delete while repo locked = %d %s, want 409", rec.Code, rec.Body)
	}
	if got3, _ := s.tasks.Task(3); got3 == nil {
		held.Release()
		t.Fatal("delete while repo locked removed the task row")
	}
	held.Release()
	if rec := do(t, s, "DELETE", "/v1/tasks/3", ""); rec.Code != 204 {
		t.Fatalf("delete after lock release = %d %s", rec.Code, rec.Body)
	}
	if len(dropped) != 1 || dropped[0] != "/p/app|/wt/app/task-3|task/3-z" {
		t.Fatalf("dropped after lock release = %v", dropped)
	}
}

// Deleting a done task while its tidy-up job is still running is refused (409)
// so we never race task-tidy; once tidy-up is done, delete succeeds without
// force-removing worktrees that tidy-up or hand-merge intentionally preserved.
func TestTasks_DeleteRefusesWhileTidyOpen(t *testing.T) {
	s := taskServer(t)
	var dropped []string
	s.dropTaskWork = func(repo, wt, branch string) error {
		dropped = append(dropped, wt)
		return nil
	}
	twoParts(t, s)
	tk, _ := s.tasks.Task(1)
	tk.Status = taskq.Done
	s.tasks.SaveTask(*tk)
	parts, _ := s.tasks.Parts()
	parts[0].Worktree, parts[0].Branch = "/wt/app/task-1", "task/1-x"
	s.tasks.SavePart(parts[0])

	jobsStub := tidyOpenJobs{open: map[string]*store.Job{"task-tidy:1": {ID: "tidy-task-1"}}}
	s.taskSettler = &taskq.Runner{Jobs: jobsStub}
	if rec := do(t, s, "DELETE", "/v1/tasks/1", ""); rec.Code != 409 {
		t.Fatalf("delete with open tidy = %d %s, want 409", rec.Code, rec.Body)
	}
	delete(jobsStub.open, "task-tidy:1")
	if rec := do(t, s, "DELETE", "/v1/tasks/1", ""); rec.Code != 204 {
		t.Fatalf("delete after tidy = %d %s, want 204", rec.Code, rec.Body)
	}
	if len(dropped) != 0 {
		t.Fatalf("delete on done task force-dropped preserved worktrees: %v", dropped)
	}
}

type failLookTaskStore struct {
	taskStore
	lookErr error
}

func (f failLookTaskStore) SetTaskLook(id int64, look bool) (bool, error) {
	if f.lookErr != nil {
		return false, f.lookErr
	}
	return f.taskStore.SetTaskLook(id, look)
}

// Off-lock worktree cleanup releases s.tasksMu for unrelated requests, blocks
// concurrent mutations on the cleaning task with 409, re-checks waiters after
// reacquiring s.tasksMu on DELETE, aborts DELETE with 409 if ClearTaskFolder
// fails, and never leaks cleaningTasks when markLook fails after a cancel.
func TestTasks_OffLockCleanupConcurrencyAndErrorPaths(t *testing.T) {
	s := taskServer(t)
	twoParts(t, s) // #1
	twoParts(t, s) // #2 (unrelated task)
	tk1, _ := s.tasks.Task(1)
	tk1.Status = taskq.Running
	s.tasks.SaveTask(*tk1)
	parts, _ := s.tasks.Parts()
	parts[0].Status, parts[0].Worktree, parts[0].Branch = taskq.Running, "/wt/app/task-1", "task/1-x"
	s.tasks.SavePart(parts[0])

	started := make(chan struct{})
	release := make(chan struct{})
	s.dropTaskWork = func(repo, wt, branch string) error {
		close(started)
		<-release
		return nil
	}
	doneCancel := make(chan int, 1)
	go func() {
		doneCancel <- do(t, s, "PATCH", "/v1/tasks/1", `{"status":"cancelled"}`).Code
	}()
	<-started

	// Unrelated task requests succeed while dropTaskWork runs (proves tasksMu is unlocked).
	if rec := do(t, s, "PATCH", "/v1/tasks/2", `{"title":"renamed while #1 cleans"}`); rec.Code != 200 {
		close(release)
		t.Fatalf("unrelated PATCH blocked during cleanup: %d %s", rec.Code, rec.Body)
	}
	// Concurrent requeue, delete, and pane cancel on #1 all return 409 while cleaning.
	if rec := do(t, s, "PATCH", "/v1/tasks/1", `{"status":"waiting"}`); rec.Code != 409 {
		close(release)
		t.Fatalf("concurrent requeue during cleanup = %d, want 409", rec.Code)
	}
	if rec := do(t, s, "DELETE", "/v1/tasks/1", ""); rec.Code != 409 {
		close(release)
		t.Fatalf("concurrent delete during cleanup = %d, want 409", rec.Code)
	}
	if _, status, _ := s.applyPaneTask(appRepo, paneTaskReq{Action: "cancel", ID: 1}); status != 409 {
		close(release)
		t.Fatalf("concurrent pane cancel during cleanup = %d, want 409", status)
	}
	close(release)
	if code := <-doneCancel; code != 200 {
		t.Fatalf("cancel finished with %d, want 200", code)
	}

	// DELETE re-checks waiters after off-lock worktree removal: if #2 starts
	// waiting on #1 while #1's leftover worktree is being dropped, DELETE must
	// refuse with 409 and preserve #1.
	parts, _ = s.tasks.Parts()
	parts[0].Worktree, parts[0].Branch = "/wt/app/task-1-leftover", "task/1-x"
	s.tasks.SavePart(parts[0])
	started2 := make(chan struct{})
	release2 := make(chan struct{})
	s.dropTaskWork = func(repo, wt, branch string) error {
		close(started2)
		<-release2
		return nil
	}
	doneDel := make(chan int, 1)
	go func() {
		doneDel <- do(t, s, "DELETE", "/v1/tasks/1", "").Code
	}()
	<-started2
	// Seed #2 as a waiter on #1 while #1's DELETE is off-lock to exercise post-unlock revalidation.
	tkWait, _ := s.tasks.Task(2)
	tkWait.AfterIDs = []int64{1}
	s.tasks.SaveTask(*tkWait)
	close(release2)
	if code := <-doneDel; code != 409 {
		t.Fatalf("DELETE after new waiter appeared = %d, want 409", code)
	}
	if still, _ := s.tasks.Task(1); still == nil {
		t.Fatal("DELETE removed task #1 despite new waiter")
	}

	// ClearTaskFolder failure on DELETE returns 409 and preserves the task row.
	tkWait.AfterIDs = nil
	s.tasks.SaveTask(*tkWait)
	st2, err := store.Open(filepath.Join(t.TempDir(), "clearfail.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st2.Close() })
	mgr2 := manager.New(context.Background(), &tmux.Server{Socket: "unused"}, st2)
	mgr2.EndRunnerSession = func(string) error { return errors.New("systemd stuck") }
	s2 := &Server{mgr: mgr2}
	s2.SetTasks(st2)
	s2.dropTaskWork = func(repo, wt, branch string) error { return nil }
	twoParts(t, s2)
	tkC, _ := st2.Task(1)
	tkC.Status = taskq.Cancelled
	st2.SaveTask(*tkC)
	ps2, _ := st2.Parts()
	ps2[0].Worktree, ps2[0].Branch = "/wt/app/task-clearfail", "task/1-cf"
	st2.SavePart(ps2[0])
	if err := st2.AddRunnerSession(store.RunnerSession{
		ID: "b-stuck", PaneID: "p-stuck", WorkspaceID: "w1", Name: "app-task-1",
		Cwd: ps2[0].Worktree, Worktree: ps2[0].Worktree, Role: store.RoleBuilder, Wanted: store.SessionRunning,
	}); err != nil {
		t.Fatal(err)
	}
	if rec := do(t, s2, "DELETE", "/v1/tasks/1", ""); rec.Code != 409 {
		t.Fatalf("DELETE with failing ClearTaskFolder = %d %s, want 409", rec.Code, rec.Body)
	}
	if still, _ := st2.Task(1); still == nil {
		t.Fatal("DELETE removed task #1 despite ClearTaskFolder failure")
	}

	// Test markLook failure after cancel never leaks cleaningTasks[2].
	origStore := s.tasks
	tk2, _ := origStore.Task(2)
	tk2.Status = taskq.Running
	origStore.SaveTask(*tk2)
	parts, _ = origStore.Parts()
	for _, p := range parts {
		if p.TaskID == 2 && p.RepoPath == "/p/app" {
			p.Status, p.Worktree, p.Branch = taskq.Running, "/wt/app/task-2", "task/2-y"
			origStore.SavePart(p)
		}
	}
	s.dropTaskWork = func(repo, wt, branch string) error { return nil }
	s.tasks = failLookTaskStore{taskStore: origStore, lookErr: errors.New("look db error")}
	if rec := do(t, s, "PATCH", "/v1/tasks/2", `{"status":"cancelled","look":true}`); rec.Code != 500 {
		t.Fatalf("cancel+failing look = %d, want 500", rec.Code)
	}
	s.tasks = origStore
	// cleaningTasks[2] must have been cleared so DELETE succeeds instead of wedging at 409.
	if rec := do(t, s, "DELETE", "/v1/tasks/2", ""); rec.Code != 204 {
		t.Fatalf("DELETE after cancel+failing look = %d %s, want 204 (cleaningTasks leaked)", rec.Code, rec.Body)
	}
}
