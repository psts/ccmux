package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// Part is one repo's share of a task: its own plan, written by that repo's
// session, and the runner's record of where it is being built. SDK, Model and
// Effort are what its builder is started with: set when the part is filed
// (taskq.WithRunSDK) and saved again by the runner when it starts, empty on a
// part from before parts had them. SDK is set only when the part was given
// one explicitly; empty follows the Settings -> Tasks mode and FilerSDK.
// FilerSDK is the SDK of the session that filed the part ("claude" or
// "antigravity"; empty on a part filed before it was saved).
type Part struct {
	ID       int64  `json:"id"`
	TaskID   int64  `json:"taskId"`
	RepoPath string `json:"repoPath"`
	Plan     string `json:"plan"`
	Status   string `json:"status"`
	Note     string `json:"note,omitempty"`
	FiledBy  string `json:"filedBy,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Worktree string `json:"worktree,omitempty"`
	PaneID   string `json:"paneId,omitempty"`
	SDK      string `json:"sdk,omitempty"`
	FilerSDK string `json:"filerSdk,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	// ForYou is what its builder says a person must check before the work
	// ships (taskq.ForYouLines has the rules): at most three short lines,
	// none on most parts. A line here is what puts the mark on its task.
	ForYou     []string `json:"forYou,omitempty"`
	CreatedAt  int64    `json:"createdAt"`
	UpdatedAt  int64    `json:"updatedAt"`
	StartedAt  int64    `json:"startedAt,omitempty"`
	FinishedAt int64    `json:"finishedAt,omitempty"`
}

const addPartSQL = `
INSERT INTO task_parts (task_id,repo_path,plan,status,note,filed_by,sdk,filer_sdk,model,effort,created_at,updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`

// addPartArgs is addPartSQL's values for p as a part of task taskID. Both
// ways a part is added go through it, so neither can fall a column behind.
func addPartArgs(taskID int64, p Part) []any {
	return []any{taskID, p.RepoPath, p.Plan, p.Status, p.Note, p.FiledBy, p.SDK, p.FilerSDK, p.Model, p.Effort, p.CreatedAt, p.UpdatedAt}
}

const partCols = "id,task_id,repo_path,plan,status,note,filed_by,branch,worktree,pane_id,sdk,filer_sdk,model,effort,for_you,created_at,updated_at,started_at,finished_at"

// AddPart inserts a part. A task has at most one part per repo, so a second
// one for the same repo is an error.
func (s *SQLite) AddPart(p Part) (int64, error) {
	res, err := s.db.Exec(addPartSQL, addPartArgs(p.TaskID, p)...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Parts lists every part, by task and then in the order they were added.
func (s *SQLite) Parts() ([]Part, error) {
	return s.queryParts(`SELECT ` + partCols + ` FROM task_parts ORDER BY task_id, id`)
}

// TaskParts lists the parts of one task, in the order they were added.
func (s *SQLite) TaskParts(taskID int64) ([]Part, error) {
	return s.queryParts(`SELECT `+partCols+` FROM task_parts WHERE task_id=? ORDER BY id`, taskID)
}

func (s *SQLite) queryParts(query string, args ...any) ([]Part, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Part{}
	for rows.Next() {
		var p Part
		var forYou string
		if err := rows.Scan(&p.ID, &p.TaskID, &p.RepoPath, &p.Plan, &p.Status, &p.Note, &p.FiledBy,
			&p.Branch, &p.Worktree, &p.PaneID, &p.SDK, &p.FilerSDK, &p.Model, &p.Effort, &forYou,
			&p.CreatedAt, &p.UpdatedAt, &p.StartedAt, &p.FinishedAt); err != nil {
			return nil, err
		}
		if p.ForYou, err = linesOf(forYou); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SavePart writes back a part's plan and the runner's fields; false when
// the part no longer exists.
func (s *SQLite) SavePart(p Part) (bool, error) {
	return execSaved(s.db, savePartSQL, partArgs(p)...)
}

const savePartSQL = `
UPDATE task_parts SET plan=?, status=?, note=?, branch=?, worktree=?, pane_id=?,
  sdk=?, filer_sdk=?, model=?, effort=?, for_you=?, updated_at=?, started_at=?, finished_at=? WHERE id=?`

func partArgs(p Part) []any {
	return []any{p.Plan, p.Status, p.Note, p.Branch, p.Worktree, p.PaneID, p.SDK, p.FilerSDK, p.Model, p.Effort,
		linesText(p.ForYou), p.UpdatedAt, p.StartedAt, p.FinishedAt, p.ID}
}

// migratePartRun adds the model and effort a part's Claude starts with.
// Strict: every part read selects them. A part from before has neither.
func migratePartRun(db *sql.DB) error {
	for _, col := range []string{"model", "effort"} {
		_, err := db.Exec(`ALTER TABLE task_parts ADD COLUMN ` + col + ` TEXT DEFAULT ''`)
		if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			return fmt.Errorf("migrate task_parts.%s: %w", col, err)
		}
	}
	return nil
}

// migratePartSDK adds the sdk column to task_parts. Strict: partCols selects
// it. Existing rows keep ” (follow the queue's Builder SDK setting).
func migratePartSDK(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE task_parts ADD COLUMN sdk TEXT DEFAULT ''`)
	if err != nil && !strings.Contains(err.Error(), "duplicate column name") {
		return fmt.Errorf("migrate task_parts.sdk: %w", err)
	}
	return nil
}

// execer is what a save runs on: the database, or a transaction.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// execSaved runs one UPDATE and reports whether it matched a row.
func execSaved(ex execer, query string, args ...any) (bool, error) {
	res, err := ex.Exec(query, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
