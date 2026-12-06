package store

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
)

// Task is one feature in the task queue, built by its Parts (one per repo).
// internal/taskq owns the rules: which statuses exist, which moves are
// allowed. Times are unix milliseconds.
type Task struct {
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	// AfterIDs is "starts after": the tasks that must all be done and
	// merged before this one starts. A change replaces the list, never
	// edits it in place: tasks are copied by value all over.
	AfterIDs  []int64 `json:"afterIds,omitempty"`
	Position  int64   `json:"position"`
	Note      string  `json:"note,omitempty"`
	FiledBy   string  `json:"filedBy,omitempty"`
	FilerPane string  `json:"filerPane,omitempty"`
	WindowID  string  `json:"windowId,omitempty"` // the ccmux window it was filed in; its queue
	// AutoFixes counts the times a failed merge went back to a worker on its
	// own, without a person (taskq/sendback.go).
	AutoFixes int `json:"autoFixes,omitempty"`
	// FixPart is the part a failed merge is waiting to send back to its
	// worker until the window has a slot free (taskq/sendback.go); 0 for none.
	FixPart int64 `json:"fixPart,omitempty"`
	// Look is the planner's hint that the task may touch something a
	// person must check (a migration, access rules). It no longer makes the
	// mark a person sees: it goes into the builder's brief, and the builder
	// decides (Part.ForYou). It changes nothing about how the task waits,
	// builds or merges. SetTaskLook writes it, never SaveTask.
	Look bool `json:"look,omitempty"`
	// ForYouRead says a person has read its builders' For-you lines, which
	// takes the mark away; the lines stay. SetTaskForYouRead writes it,
	// never SaveTask, for the same reason as Look.
	ForYouRead bool  `json:"forYouRead,omitempty"`
	CreatedAt  int64 `json:"createdAt"`
	UpdatedAt  int64 `json:"updatedAt"`
	StartedAt  int64 `json:"startedAt,omitempty"`
	FinishedAt int64 `json:"finishedAt,omitempty"`
}

const taskCols = "id,title,status,after_ids,position,note,filed_by,filer_pane,window_id,auto_fixes,fix_part,look,for_you_read,created_at,updated_at,started_at,finished_at"

// AddTaskWithParts files a task at the back of the queue together with all
// its parts, in one step: a task left without parts could never start, and
// one with half its parts would start half a feature.
func (s *SQLite) AddTaskWithParts(t Task, parts []Part) (int64, error) {
	if len(parts) == 0 {
		return 0, fmt.Errorf("a task needs at least one part")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(addTaskSQL, t.Title, t.Status, idsText(t.AfterIDs), t.Note, t.FiledBy, t.FilerPane, t.WindowID, t.Look, t.CreatedAt, t.UpdatedAt)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, p := range parts {
		if _, err := tx.Exec(addPartSQL, addPartArgs(id, p)...); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

const addTaskSQL = `
INSERT INTO tasks (title,status,after_ids,position,note,filed_by,filer_pane,window_id,look,created_at,updated_at)
VALUES (?,?,?,(SELECT COALESCE(MAX(position),0)+1 FROM tasks),?,?,?,?,?,?,?)`

// Task returns one task, or nil when there is none with that id.
func (s *SQLite) Task(id int64) (*Task, error) {
	list, err := s.queryTasks(`SELECT `+taskCols+` FROM tasks WHERE id=?`, id)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// Tasks lists every task in queue order.
func (s *SQLite) Tasks() ([]Task, error) {
	return s.queryTasks(`SELECT ` + taskCols + ` FROM tasks ORDER BY position, id`)
}

// SaveTask writes back the fields a lens or the runner may change. It
// reports false when the task no longer exists. Position is not one of them:
// only SwapTaskPositions moves a task, so saving a copy read before a move
// cannot undo it. Nor is Look, for the same reason: SetTaskLook.
func (s *SQLite) SaveTask(t Task) (bool, error) {
	return execSaved(s.db, saveTaskSQL, taskArgs(t)...)
}

const saveTaskSQL = `
UPDATE tasks SET title=?, status=?, after_ids=?, note=?, auto_fixes=?, fix_part=?,
  updated_at=?, started_at=?, finished_at=? WHERE id=?`

func taskArgs(t Task) []any {
	return []any{t.Title, t.Status, idsText(t.AfterIDs), t.Note, t.AutoFixes, t.FixPart, t.UpdatedAt, t.StartedAt, t.FinishedAt, t.ID}
}

// SetTaskLook sets or clears a task's mark for a person to read its work;
// false when there is no such task. It is a write of its own because the
// runner saves copies of a task it read minutes earlier, all through a
// build and a merge: with the mark in SaveTask, one of those would put
// back a mark a person had just cleared.
func (s *SQLite) SetTaskLook(id int64, look bool) (bool, error) {
	return execSaved(s.db, `UPDATE tasks SET look=? WHERE id=?`, look, id)
}

// SetTaskForYouRead records whether a person has read a task's For-you
// lines; false when there is no such task. Its own write, like SetTaskLook.
func (s *SQLite) SetTaskForYouRead(id int64, read bool) (bool, error) {
	return execSaved(s.db, `UPDATE tasks SET for_you_read=? WHERE id=?`, read, id)
}

// SwapTaskPositions trades two tasks' places in the queue in one step, so a
// failure halfway never leaves two tasks on the same position.
func (s *SQLite) SwapTaskPositions(a, b Task) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE tasks SET position=? WHERE id=?`, b.Position, a.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tasks SET position=? WHERE id=?`, a.Position, b.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteTask removes one task and its parts; false when there was none.
func (s *SQLite) DeleteTask(id int64) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM task_parts WHERE task_id=?`, id); err != nil {
		return false, err
	}
	res, err := tx.Exec(`DELETE FROM tasks WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, tx.Commit()
}

// WindowHasTasks says whether the queue holds any task of window id, done
// ones too: a window that is gone takes its Tasks row with it, and a task
// no row shows cannot be seen, cancelled or cleared.
func (s *SQLite) WindowHasTasks(windowID string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM tasks WHERE window_id=?`, windowID).Scan(&n)
	return n > 0, err
}

// migrateTaskWindow adds the window a task was filed in. Strict: every
// task read selects it. A task from before has none (the queue was empty
// everywhere when windows came to it).
func migrateTaskWindow(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE tasks ADD COLUMN window_id TEXT DEFAULT ''`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("migrate tasks.window_id: %w", err)
	}
	return nil
}

// migrateTaskAutoFixes adds the count of a task's automatic send-backs.
// Strict: every task read selects it. Tasks from before start at none.
func migrateTaskAutoFixes(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE tasks ADD COLUMN auto_fixes INTEGER DEFAULT 0`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("migrate tasks.auto_fixes: %w", err)
	}
	return nil
}

// migrateTaskFixPart adds the part a failed merge waits to send back to its
// worker. Strict: every task read selects it. Tasks from before wait on none.
func migrateTaskFixPart(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE tasks ADD COLUMN fix_part INTEGER DEFAULT 0`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("migrate tasks.fix_part: %w", err)
	}
	return nil
}

// migrateTaskLook adds the mark for a person to read a task's work.
// Strict: every task read selects it. Tasks from before carry none.
func migrateTaskLook(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE tasks ADD COLUMN look INTEGER DEFAULT 0`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("migrate tasks.look: %w", err)
	}
	return nil
}

// migrateTaskFilerPane adds the pane id of the session that filed a task, so
// merged and queue-drained notices return to the filing session (for example
// a thread or Antigravity session) rather than always the repo's main session.
// Strict: every task read selects it. Tasks from before carry none and fall
// back to the repo's main session.
func migrateTaskFilerPane(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE tasks ADD COLUMN filer_pane TEXT DEFAULT ''`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("migrate tasks.filer_pane: %w", err)
	}
	return nil
}

// migrateTaskAfterIDs adds the list of tasks a task starts after, and
// carries over the one task each could name before (after_id, which stays
// where it is and is no longer read or written). Strict: every task read
// selects the list. The column and the carry-over land in one transaction,
// so a daemon stopped between them cannot leave waiting tasks with their
// link lost and nothing to say the carry-over is still owed.
func migrateTaskAfterIDs(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("migrate tasks.after_ids: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`ALTER TABLE tasks ADD COLUMN after_ids TEXT DEFAULT ''`); err != nil {
		if strings.Contains(err.Error(), "duplicate column name") {
			return nil
		}
		return fmt.Errorf("migrate tasks.after_ids: %w", err)
	}
	if _, err := tx.Exec(`UPDATE tasks SET after_ids = CAST(after_id AS TEXT) WHERE after_id != 0`); err != nil {
		return fmt.Errorf("migrate tasks.after_ids: carrying after_id over: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrate tasks.after_ids: %w", err)
	}
	return nil
}

// idsText is a list of task ids as its column holds it ("58,71", "" for
// none); idsOf reads it back.
func idsText(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	return strings.Join(parts, ",")
}

func idsOf(text string) ([]int64, error) {
	if text == "" {
		return nil, nil
	}
	fields := strings.Split(text, ",")
	out := make([]int64, len(fields))
	for i, f := range fields {
		id, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("tasks.after_ids holds %q, not a list of task numbers", text)
		}
		out[i] = id
	}
	return out, nil
}

func (s *SQLite) queryTasks(query string, args ...any) ([]Task, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		var t Task
		var after string
		if err := rows.Scan(&t.ID, &t.Title, &t.Status, &after, &t.Position, &t.Note, &t.FiledBy, &t.FilerPane,
			&t.WindowID, &t.AutoFixes, &t.FixPart, &t.Look, &t.ForYouRead, &t.CreatedAt, &t.UpdatedAt, &t.StartedAt, &t.FinishedAt); err != nil {
			return nil, err
		}
		if t.AfterIDs, err = idsOf(after); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
