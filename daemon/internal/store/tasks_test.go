package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// addTask files a task with one part in /r/app, the only way tasks are made.
func addTask(st *SQLite, t Task) (int64, error) {
	return st.AddTaskWithParts(t, []Part{{RepoPath: "/r/app", Plan: "p", Status: "pending"}})
}

func TestTasks_AddQueuesAtTheBack(t *testing.T) {
	st := taskStore(t)
	a, err := addTask(st, Task{Title: "one", Status: "waiting", CreatedAt: 1, UpdatedAt: 1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := addTask(st, Task{Title: "two", Status: "waiting", AfterIDs: []int64{a, 99}, CreatedAt: 2, UpdatedAt: 2})
	if err != nil {
		t.Fatal(err)
	}
	list, err := st.Tasks()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != a || list[1].ID != b || list[0].Position >= list[1].Position {
		t.Fatalf("order = %+v", list)
	}
	if got := list[1].AfterIDs; len(got) != 2 || got[0] != a || got[1] != 99 || list[0].AfterIDs != nil {
		t.Fatalf("after = %v and %v, want [%d 99] and none", got, list[0].AfterIDs, a)
	}
	list[1].AfterIDs = []int64{a}
	if ok, err := st.SaveTask(list[1]); !ok || err != nil {
		t.Fatalf("save = %v, %v", ok, err)
	}
	if saved, _ := st.Task(b); len(saved.AfterIDs) != 1 || saved.AfterIDs[0] != a {
		t.Fatalf("after a save = %v, want [%d]", saved.AfterIDs, a)
	}
}

// A registry from before a task could start after several opens with each
// task's one link carried over. Every task read selects the list, so a
// missed migration would stop the whole queue, and a link lost on the way
// would start a waiting task before the one it waits for.
func TestTasks_PreMigrationTaskKeepsWhatItStartsAfter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE tasks (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL, status TEXT NOT NULL,
			after_id INTEGER DEFAULT 0, position INTEGER DEFAULT 0, note TEXT DEFAULT '', filed_by TEXT DEFAULT '',
			created_at INTEGER, updated_at INTEGER, started_at INTEGER DEFAULT 0, finished_at INTEGER DEFAULT 0)`,
		`INSERT INTO tasks (title, status, position, created_at, updated_at) VALUES ('first', 'running', 1, 1, 1)`,
		`INSERT INTO tasks (title, status, after_id, position, created_at, updated_at) VALUES ('second', 'waiting', 1, 2, 1, 1)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	open := func() *SQLite {
		t.Helper()
		st, err := Open(path)
		if err != nil {
			t.Fatalf("open a pre-migration registry: %v", err)
		}
		return st
	}
	second := func(st *SQLite) Task {
		t.Helper()
		list, err := st.Tasks()
		if err != nil || len(list) != 2 || list[0].AfterIDs != nil {
			t.Fatalf("tasks = %+v, %v", list, err)
		}
		return list[1]
	}

	st := open()
	task := second(st)
	if len(task.AfterIDs) != 1 || task.AfterIDs[0] != 1 {
		t.Fatalf("carried over = %v, want [1]", task.AfterIDs)
	}
	// The carry-over runs once: a link cleared since stays cleared.
	task.AfterIDs = nil
	if ok, err := st.SaveTask(task); !ok || err != nil {
		t.Fatalf("save = %v, %v", ok, err)
	}
	st.Close()

	st = open()
	defer st.Close()
	if got := second(st).AfterIDs; got != nil {
		t.Fatalf("a cleared link came back on the next start: %v", got)
	}
}

// The mark that asks a person to read a task's work is filed with it and
// changed by its own write. A save of a copy read earlier does not put a
// cleared mark back: the runner saves such copies all through a build and
// a merge, minutes after it read them.
func TestTasks_LookIsNotUndoneByAStaleSave(t *testing.T) {
	st := taskStore(t)
	id, err := addTask(st, Task{Title: "risky", Status: "waiting", Look: true})
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := addTask(st, Task{Title: "plain", Status: "waiting"})
	stale, _ := st.Task(id)
	if other, _ := st.Task(plain); !stale.Look || other.Look {
		t.Fatalf("filed marks = %v and %v, want true and false", stale.Look, other.Look)
	}
	if ok, err := st.SetTaskLook(id, false); !ok || err != nil {
		t.Fatalf("clear = %v, %v", ok, err)
	}
	stale.Status = "done"
	if ok, err := st.SaveTask(*stale); !ok || err != nil {
		t.Fatalf("save = %v, %v", ok, err)
	}
	if got, _ := st.Task(id); got.Look || got.Status != "done" {
		t.Fatalf("after a stale save = look %v, %s; want the mark still cleared and the save applied", got.Look, got.Status)
	}
	if ok, err := st.SetTaskLook(id, true); !ok || err != nil {
		t.Fatalf("set = %v, %v", ok, err)
	}
	if got, _ := st.Task(id); !got.Look {
		t.Fatal("the mark was not set again")
	}
	if ok, _ := st.SetTaskLook(999, true); ok {
		t.Fatal("marking a task that is not there reported a change")
	}
}

func TestTasks_SaveSwapDelete(t *testing.T) {
	st := taskStore(t)
	a, _ := addTask(st, Task{Title: "one", Status: "waiting"})
	b, _ := addTask(st, Task{Title: "two", Status: "waiting"})
	ta, _ := st.Task(a)
	tb, _ := st.Task(b)
	if err := st.SwapTaskPositions(*ta, *tb); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.Tasks(); list[0].ID != b {
		t.Fatalf("after swap first = %d, want %d", list[0].ID, b)
	}
	ta.Status, ta.Title, ta.Note = "cancelled", "renamed", "why"
	if ok, err := st.SaveTask(*ta); err != nil || !ok {
		t.Fatalf("save = %v, %v", ok, err)
	}
	got, _ := st.Task(a)
	if got.Status != "cancelled" || got.Title != "renamed" || got.Note != "why" || got.Position != tb.Position {
		t.Fatalf("saved = %+v (save must not undo the swap's position)", got)
	}
	if ok, _ := st.DeleteTask(a); !ok {
		t.Fatal("delete reported nothing removed")
	}
	if got, err := st.Task(a); err != nil || got != nil {
		t.Fatalf("deleted task = %+v, %v; want nil, nil", got, err)
	}
	if parts, _ := st.Parts(); len(parts) != 1 || parts[0].TaskID != b {
		t.Fatalf("parts after delete = %+v; want only the other task's", parts)
	}
}

func TestParts_OnePerRepoAndSave(t *testing.T) {
	st := taskStore(t)
	id, err := st.AddTaskWithParts(Task{Title: "feature", Status: "planning"},
		[]Part{{RepoPath: "/r/app", Plan: "app plan", Status: "pending", FiledBy: "app"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddPart(Part{TaskID: id, RepoPath: "/r/backend", Plan: "be plan", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddPart(Part{TaskID: id, RepoPath: "/r/app", Plan: "again", Status: "pending"}); err == nil {
		t.Fatal("a second part for the same repo was accepted")
	}
	parts, _ := st.Parts()
	p := parts[0]
	if p.TaskID != id || p.FiledBy != "app" || p.Plan != "app plan" {
		t.Fatalf("first part = %+v", p)
	}
	p.Status, p.Branch, p.Worktree, p.PaneID, p.Plan = "running", "task/1-x", "/wt", "pane-1", "better"
	if ok, err := st.SavePart(p); err != nil || !ok {
		t.Fatalf("save part = %v, %v", ok, err)
	}
	parts, _ = st.Parts()
	if got := parts[0]; got.Status != "running" || got.Branch != "task/1-x" || got.PaneID != "pane-1" || got.Plan != "better" {
		t.Fatalf("saved part = %+v", got)
	}
}

// A task keeps the window and filing pane it was filed in, and a save never
// moves them: only filing sets them.
func TestTasks_KeepTheirWindow(t *testing.T) {
	st := taskStore(t)
	id, err := addTask(st, Task{Title: "one", Status: "waiting", WindowID: "win-a", FilerPane: "pane-agy"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := st.Task(id)
	if got == nil || got.WindowID != "win-a" || got.FilerPane != "pane-agy" {
		t.Fatalf("filed = %+v, want window win-a and filerPane pane-agy", got)
	}
	got.WindowID, got.FilerPane, got.Title = "win-b", "pane-other", "renamed"
	if _, err := st.SaveTask(*got); err != nil {
		t.Fatal(err)
	}
	if again, _ := st.Task(id); again.WindowID != "win-a" || again.FilerPane != "pane-agy" || again.Title != "renamed" {
		t.Fatalf("after a save = %+v, want renamed and still in win-a with pane-agy", again)
	}
}

// A feature is filed whole or not at all: a part that cannot be written
// (two for one repo) leaves no task behind, and no parts is refused.
func TestTasks_FiledWholeOrNotAtAll(t *testing.T) {
	st := taskStore(t)
	if _, err := st.AddTaskWithParts(Task{Title: "none", Status: "waiting"}, nil); err == nil {
		t.Fatal("a task with no parts was filed")
	}
	_, err := st.AddTaskWithParts(Task{Title: "twice", Status: "waiting"}, []Part{
		{RepoPath: "/r/app", Plan: "a", Status: "pending"}, {RepoPath: "/r/app", Plan: "b", Status: "pending"}})
	if err == nil {
		t.Fatal("two parts for one repo were filed")
	}
	if list, _ := st.Tasks(); len(list) != 0 {
		t.Fatalf("a refused filing left %+v", list)
	}
	id, err := st.AddTaskWithParts(Task{Title: "two", Status: "waiting"}, []Part{
		{RepoPath: "/r/app", Plan: "a", Status: "pending"}, {RepoPath: "/r/api", Plan: "b", Status: "pending"}})
	if parts, _ := st.Parts(); err != nil || len(parts) != 2 || parts[0].TaskID != id || parts[1].TaskID != id {
		t.Fatalf("two-part filing = %v, %+v", err, parts)
	}
}

// AutoFixes is the only cap on automatic send-backs after a failed merge:
// it must survive a save and read back, start at none, and not leak to a
// task that was not saved with it.
func TestTasks_AutoFixesRoundTrip(t *testing.T) {
	st := taskStore(t)
	a, _ := addTask(st, Task{Title: "one", Status: "running"})
	b, _ := addTask(st, Task{Title: "two", Status: "running"})
	ta, _ := st.Task(a)
	if ta.AutoFixes != 0 {
		t.Fatalf("a new task starts with %d auto fixes", ta.AutoFixes)
	}
	ta.AutoFixes, ta.Status = 1, "running"
	if ok, err := st.SaveTask(*ta); err != nil || !ok {
		t.Fatalf("save = %v, %v", ok, err)
	}
	got, _ := st.Task(a)
	other, _ := st.Task(b)
	if got.AutoFixes != 1 || got.Status != "running" || other.AutoFixes != 0 {
		t.Fatalf("after save: %+v, other task %+v", got, other)
	}
	if list, _ := st.Tasks(); list[0].AutoFixes != 1 || list[1].AutoFixes != 0 {
		t.Fatalf("list reads auto fixes %d, %d", list[0].AutoFixes, list[1].AutoFixes)
	}
}

// A send-back is saved whole or not at all: the task, its part and the
// notice to the part's worker. With the part's row gone nothing is written,
// the notice neither; with both rows there all three land; another task is
// never touched. A notice waits until it is ended, and the same id cannot
// be saved a second time.
func TestTasks_SaveSendBackIsAllOrNothing(t *testing.T) {
	st := taskStore(t)
	a, _ := addTask(st, Task{Title: "one", Status: "merge_failed"})
	b, _ := addTask(st, Task{Title: "two", Status: "merge_failed"})
	task, _ := st.Task(a)
	var part Part
	parts, _ := st.Parts()
	for _, p := range parts {
		if p.TaskID == a {
			part = p
		}
	}
	task.Status, part.Status = "running", "running"
	notice := TaskNotice{ID: "merge-task-1-ab12cd:part-1:send-back", TaskID: a, PartID: part.ID, PaneID: "pane-1", Text: "the merge failed", CreatedAt: 500}
	missing := part
	missing.ID = 999
	if ok, err := st.SaveSendBack(*task, missing, notice); ok || err != nil {
		t.Fatalf("save with a missing part = %v, %v; want false, nil", ok, err)
	}
	if got, _ := st.Task(a); got.Status != "merge_failed" {
		t.Fatalf("task saved without its part: %s", got.Status)
	}
	if waiting, _ := st.WaitingTaskNotices(); len(waiting) != 0 {
		t.Fatalf("a notice was saved without the rows it is about: %+v", waiting)
	}
	if ok, err := st.SaveSendBack(*task, part, notice); !ok || err != nil {
		t.Fatalf("save = %v, %v", ok, err)
	}
	got, _ := st.Task(a)
	other, _ := st.Task(b)
	parts, _ = st.Parts()
	saved := ""
	for _, p := range parts {
		if p.ID == part.ID {
			saved = p.Status
		}
	}
	if got.Status != "running" || saved != "running" || other.Status != "merge_failed" {
		t.Fatalf("after save: task %s, part %s, other task %s", got.Status, saved, other.Status)
	}
	waiting, err := st.WaitingTaskNotices()
	if err != nil || len(waiting) != 1 || waiting[0] != notice || !waiting[0].Waiting() {
		t.Fatalf("the notice waits in the outbox as it was saved: %+v %v", waiting, err)
	}

	// The same send-back a second time: an error, and nothing written.
	task.Note = "again"
	if ok, err := st.SaveSendBack(*task, part, notice); ok || err == nil {
		t.Fatalf("a second notice with the same id = %v, %v; want an error", ok, err)
	}
	if got, _ := st.Task(a); got.Note == "again" {
		t.Fatal("the task was saved though its notice was refused")
	}

	// Ended, it no longer waits; pruning takes only ended ones.
	second := notice
	second.ID, second.CreatedAt = "merge-task-1-ef34ab:part-1:send-back", 600
	if ok, err := st.SaveSendBack(*task, part, second); !ok || err != nil {
		t.Fatalf("a later send-back = %v, %v", ok, err)
	}
	if err := st.EndTaskNotice(notice.ID, 700, ""); err != nil {
		t.Fatal(err)
	}
	if waiting, _ := st.WaitingTaskNotices(); len(waiting) != 1 || waiting[0].ID != second.ID {
		t.Fatalf("only the one not delivered waits: %+v", waiting)
	}
	if err := st.PruneTaskNotices(10_000); err != nil {
		t.Fatal(err)
	}
	if waiting, _ := st.WaitingTaskNotices(); len(waiting) != 1 {
		t.Fatalf("pruning removed a notice that still waits: %+v", waiting)
	}
	var rows int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM task_notices`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("pruning leaves the waiting one and takes the delivered one: %d rows, %v", rows, err)
	}
}

// FixPart, the part a failed merge waits to send back to its worker, saves
// and reads back, starts at none, clears to none, and stays on its own task.
func TestTasks_FixPartRoundTrip(t *testing.T) {
	st := taskStore(t)
	a, _ := addTask(st, Task{Title: "one", Status: "merge_failed"})
	b, _ := addTask(st, Task{Title: "two", Status: "merge_failed"})
	ta, _ := st.Task(a)
	if ta.FixPart != 0 {
		t.Fatalf("a new task waits to send back part %d", ta.FixPart)
	}
	ta.FixPart = 7
	if ok, err := st.SaveTask(*ta); err != nil || !ok {
		t.Fatalf("save = %v, %v", ok, err)
	}
	if list, _ := st.Tasks(); list[0].FixPart != 7 || list[1].FixPart != 0 {
		t.Fatalf("list reads fix parts %d, %d", list[0].FixPart, list[1].FixPart)
	}
	ta.FixPart = 0
	st.SaveTask(*ta)
	if got, _ := st.Task(a); got.FixPart != 0 {
		t.Fatalf("cleared fix part reads %d", got.FixPart)
	}
	_ = b
}

// A part's For-you lines come back as they were saved, and a person's
// "read" is its own write: a stale save of the task keeps it, and the
// lines stay after it.
func TestTasks_ForYouLinesAndRead(t *testing.T) {
	st := taskStore(t)
	id, err := addTask(st, Task{Title: "billing", Status: "running"})
	if err != nil {
		t.Fatal(err)
	}
	parts, _ := st.Parts()
	p := parts[0]
	if p.ForYou != nil {
		t.Fatalf("a new part has lines %q", p.ForYou)
	}
	p.ForYou = []string{"Prices change for every plan: check the table.", "The receipt email goes to customers."}
	if ok, err := st.SavePart(p); !ok || err != nil {
		t.Fatalf("save part = %v, %v", ok, err)
	}
	stale, _ := st.Task(id)
	if ok, err := st.SetTaskForYouRead(id, true); !ok || err != nil {
		t.Fatalf("read = %v, %v", ok, err)
	}
	stale.Status = "done"
	if _, err := st.SaveTask(*stale); err != nil {
		t.Fatal(err)
	}
	got, _ := st.Task(id)
	parts, _ = st.Parts()
	if !got.ForYouRead || got.Status != "done" || len(parts[0].ForYou) != 2 || parts[0].ForYou[1] != "The receipt email goes to customers." {
		t.Fatalf("after read and a stale save: read %v, %s, lines %q", got.ForYouRead, got.Status, parts[0].ForYou)
	}
	if ok, _ := st.SetTaskForYouRead(999, true); ok {
		t.Fatal("reading a task that is not there reported a change")
	}
}
