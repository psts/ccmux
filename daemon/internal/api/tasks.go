package api

// The task queue's lens routes (internal/taskq has the rules). A task is a
// feature with one part per repo; repo sessions file and add parts through
// the peers tool (tasks_pane.go). The lenses list them, edit before they
// run, reorder, cancel, retry a failed part and remove. The queue lives on
// the daemon the lenses talk to, so none of this is proxied.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/jobs"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
)

// taskStore is the slice of the registry the task queue needs.
type taskStore interface {
	AddTaskWithParts(store.Task, []store.Part) (int64, error)
	Task(id int64) (*store.Task, error)
	Tasks() ([]store.Task, error)
	SaveTask(store.Task) (bool, error)
	SetTaskLook(id int64, look bool) (bool, error)
	SetTaskForYouRead(id int64, read bool) (bool, error)
	SwapTaskPositions(a, b store.Task) error
	DeleteTask(id int64) (bool, error)
	AddPart(store.Part) (int64, error)
	Parts() ([]store.Part, error)
	SavePart(store.Part) (bool, error)
	// The runner's send-backs and their outbox (taskq/notices.go).
	SaveSendBack(store.Task, store.Part, store.TaskNotice) (bool, error)
	WaitingTaskNotices() ([]store.TaskNotice, error)
	EndTaskNotice(id string, sentAt int64, failed string) error
	PruneTaskNotices(beforeMillis int64) error
	// The runner's drain marks (taskq/filer.go).
	GetSetting(key string) (string, error)
	SetSetting(key, value string) error
}

// SetTasks wires the task queue's store.
func (s *Server) SetTasks(st taskStore) { s.tasks = st }

// taskRules is what a person may do to a task on this daemon (taskq.Rules):
// the runner's, from whether it runs merge jobs. With no runner nothing
// merges here at all, and the zero rules refuse marking merged by hand.
func (s *Server) taskRules() taskq.Rules {
	if s.taskSettler == nil {
		return taskq.Rules{}
	}
	return s.taskSettler.Rules()
}

func (s *Server) taskNow() int64 { return time.Now().UnixMilli() }

// taskView is a task on the wire with its parts, and what the rules allow
// on it now, so a lens draws only the buttons the daemon will accept (taskq
// has the rules, nothing else copies them).
type taskView struct {
	store.Task
	Parts     []partView `json:"parts"`
	Moves     []string   `json:"moves"`
	Editable  bool       `json:"editable"`
	Orderable bool       `json:"orderable"`
	Removable bool       `json:"removable"`
	// Ahead: unfinished tasks this one waits on through its "starts after"
	// chain, -1 when it holds until a person acts (taskq.Ahead). Lenses
	// list Waiting by it. CanUp and CanDown say whether ↑/↓ move it: the
	// move trades with the row next to it in that list (taskq.Neighbour).
	Ahead   int  `json:"ahead"`
	CanUp   bool `json:"canUp"`
	CanDown bool `json:"canDown"`
	// Marked: a builder listed something a person must check, and nobody
	// has marked it read yet (taskq.Marked). The lines are on the parts.
	Marked bool `json:"marked"`
	// Block: what holds a built feature's merge in a repo's own folder
	// (taskq.MergeBlock), with since when and whether it now asks a person;
	// nil when nothing does.
	Block *taskq.MergeBlock `json:"block,omitempty"`
}

// partView is a part with its repo's short name, its Claude's bus name, and
// the session holding its pane (empty once that pane is gone), so a lens
// can open it. SessionID is its builder's own session (a conversation on
// the thread page), "" for a worker from before builders were sessions,
// whose pane is a terminal in the repo's tmux session.
type partView struct {
	store.Part
	Repo        string `json:"repo"`
	BusName     string `json:"busName"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	SessionID   string `json:"sessionId,omitempty"`
	Retryable   bool   `json:"retryable"`
	// SendBackable: the feature failed to merge, this part is built, and
	// its worker's pane is still open (taskq.SendBack has the rule).
	SendBackable bool `json:"sendBackable"`
	// WillRun is what a part that has yet to start would start with now
	// (taskq.RunFor under the Settings -> Tasks mode): its SDK ("" for
	// Claude), model and effort. Nil once it has started (sdk, model and
	// effort are then what it ran on) or when the mode cannot be read.
	WillRun *taskq.Run `json:"willRun,omitempty"`
}

type builderRunConfig struct {
	mode   string
	models map[string]store.BuilderModels
}

// builderRunConfig reads the Settings -> Tasks builder mode and per-SDK
// default models for a view, nil when either cannot be read: the view then
// shows only what each part saved.
func (s *Server) builderRunConfig() *builderRunConfig {
	mode, err := s.mgr.TaskBuilderSDK()
	if err != nil {
		log.Printf("tasks: builder mode unreadable, views show saved runs only: %v", err)
		return nil
	}
	models, err := s.mgr.TaskBuilderModels()
	if err != nil {
		log.Printf("tasks: builder models unreadable, views show saved runs only: %v", err)
		return nil
	}
	return &builderRunConfig{mode: mode, models: models}
}

// willRun is what part p starts with under cfg if it starts now; nil for
// a part not waiting to start, or when settings are unknown.
func willRun(p store.Part, cfg *builderRunConfig) *taskq.Run {
	if p.Status != taskq.Pending || cfg == nil {
		return nil
	}
	run := taskq.RunForWithDefaults(p, cfg.mode, cfg.models)
	return &run
}

func (s *Server) taskViewsOf(tasks []store.Task, parts []store.Part) []taskView {
	out := make([]taskView, 0, len(tasks))
	cfg := s.builderRunConfig()
	for _, t := range tasks {
		queue := taskq.InWindow(tasks, t.WindowID)
		v := taskView{
			Task: t, Parts: []partView{}, Moves: s.taskRules().Moves(t.Status),
			Editable: taskq.Editable(t.Status), Orderable: taskq.Orderable(t.Status),
			Removable: taskq.Removable(t.Status), Ahead: taskq.Ahead(queue, t.ID),
			Marked: taskq.Marked(t, parts),
		}
		v.Block = s.mergeBlockOf(t)
		if v.Editable {
			_, v.CanUp = taskq.Neighbour(queue, t.ID, true)
			_, v.CanDown = taskq.Neighbour(queue, t.ID, false)
		}
		for _, p := range taskq.PartsOf(parts, t.ID) {
			v.Parts = append(v.Parts, s.partViewOf(t, p, cfg))
		}
		out = append(out, v)
	}
	return out
}

// mergeBlockOf is what the runner saw holding built feature t's merge.
func (s *Server) mergeBlockOf(t store.Task) *taskq.MergeBlock {
	if t.Status != taskq.ReadyToMerge || s.taskSettler == nil {
		return nil
	}
	if b, ok := s.taskSettler.BlockOf(t.ID); ok {
		return &b
	}
	return nil
}

func (s *Server) partViewOf(t store.Task, p store.Part, cfg *builderRunConfig) partView {
	v := partView{Part: p, Repo: filepath.Base(p.RepoPath), BusName: taskq.BusName(p.RepoPath, t.ID), WillRun: willRun(p, cfg)}
	if p.PaneID != "" {
		v.WorkspaceID = s.mgr.WorkspaceForPane(p.PaneID)
		if info, ok := s.mgr.RunnerPane(p.PaneID); ok {
			v.SessionID = info.SessionID
		}
	}
	_, err := taskq.Retry(t, p)
	v.Retryable = err == nil
	_, _, err = taskq.SendBack(t, p, time.Now())
	v.SendBackable = err == nil && v.WorkspaceID != ""
	return v
}

// board reads every task and part.
func (s *Server) board() ([]store.Task, []store.Part, error) {
	tasks, err := s.tasks.Tasks()
	if err != nil {
		return nil, nil, err
	}
	parts, err := s.tasks.Parts()
	return tasks, parts, err
}

// tasksReady answers 503 when this daemon has no task store.
func (s *Server) tasksReady(w http.ResponseWriter) bool {
	if s.tasks == nil {
		writeError(w, http.StatusServiceUnavailable, "the task queue is not available on this daemon")
		return false
	}
	return true
}

// listTasks: GET /v1/tasks → {tasks, counts}: every window's tasks, each
// stamped with its windowId, and counts keyed by window id, so a lens draws
// each window's own queue row.
func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	if !s.tasksReady(w) {
		return
	}
	tasks, parts, err := s.board()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	views := s.taskViewsOf(tasks, parts)
	writeJSON(w, http.StatusOK, map[string]any{"tasks": views, "counts": taskCounts(tasks, views)})
}

// stuckKey is the count, beside the statuses', of built features whose
// merge has waited on a repo's folder long enough to ask a person
// (MergeBlock.NeedsPerson): the sidebar counts them with what needs you.
const stuckKey = "merge_stuck"

// taskCounts tallies each window's tasks by status, and its stuck merges.
func taskCounts(tasks []store.Task, views []taskView) map[string]map[string]int {
	counts := map[string]map[string]int{}
	for _, t := range tasks {
		if _, done := counts[t.WindowID]; !done {
			counts[t.WindowID] = taskq.Counts(taskq.InWindow(tasks, t.WindowID))
			counts[t.WindowID][stuckKey] = 0
		}
	}
	for _, v := range views {
		if v.Block != nil && v.Block.NeedsPerson {
			counts[v.WindowID][stuckKey]++
		}
	}
	return counts
}

// taskOf loads {id} with its window's queue, which its order, "starts
// after" and waiters are all within; or writes the error and returns false.
func (s *Server) taskOf(w http.ResponseWriter, r *http.Request) (store.Task, []store.Task, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad task id")
		return store.Task{}, nil, false
	}
	all, err := s.tasks.Tasks()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return store.Task{}, nil, false
	}
	for _, t := range all {
		if t.ID == id {
			return t, taskq.InWindow(all, t.WindowID), true
		}
	}
	writeError(w, http.StatusNotFound, "no task #"+r.PathValue("id"))
	return store.Task{}, nil, false
}

// saveTask writes an edited task and tells the lenses.
func (s *Server) saveTask(t store.Task) error {
	t.UpdatedAt = s.taskNow()
	if _, err := s.tasks.SaveTask(t); err != nil {
		return err
	}
	s.mgr.TasksChanged()
	s.settleTodos()
	return nil
}

// taskPatch is what a lens may change on a task: what the rules judge
// (taskq.Edit), the planner's hint (Look), and Read, which a person sets
// once they have read its builders' For-you lines, whatever the task's
// status by then: the mark goes, the lines stay.
type taskPatch struct {
	taskq.Edit
	Look *bool `json:"look"`
	Read *bool `json:"read"`
}

// patchTask: PATCH /v1/tasks/{id} with any of {title, status, afterIds,
// look, read}. A cancelled task queued again has its unbuilt parts set to start
// again. When cancelling, worktrees are removed off tasksMu after saving
// Cancelled so large removals never stall the runner or other tasks.
func (s *Server) patchTask(w http.ResponseWriter, r *http.Request) {
	if !s.tasksReady(w) {
		return
	}
	var p taskPatch
	if !decodeJSON(w, r, &p) {
		return
	}
	s.tasksMu.Lock()
	t, all, ok := s.taskOf(w, r)
	if !ok {
		s.tasksMu.Unlock()
		return
	}
	next, toDrop, status, err := s.applyTaskPatch(t, all, p)
	s.tasksMu.Unlock()
	if len(toDrop) > 0 {
		if dropErr := s.finishCancelWorktrees(t.ID, toDrop); dropErr != nil {
			log.Printf("tasks: #%d cancel: saving worktree cleanup: %v", t.ID, dropErr)
		}
	}
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": next.ID, "status": next.Status})
}

// applyTaskPatch makes p's changes to t under s.tasksMu: the edit first,
// which the rules may refuse, and then nothing has changed; then the mark.
// Returns any cancelled parts whose worktrees should be dropped off tasksMu.
func (s *Server) applyTaskPatch(t store.Task, all []store.Task, p taskPatch) (store.Task, []store.Part, int, error) {
	if s.cleaningTasks[t.ID] {
		return t, nil, http.StatusConflict, errors.New("still removing this task's worktrees; try again in a moment")
	}
	next := t
	var toDrop []store.Part
	if p.Edit != (taskq.Edit{}) {
		var err error
		if next, err = s.taskRules().Apply(t, all, p.Edit); err != nil {
			return t, nil, http.StatusConflict, err
		}
		if toDrop, err = s.saveTaskChange(t, next); err != nil {
			return t, nil, http.StatusInternalServerError, err
		}
	}
	if err := s.markLook(t.ID, p.Look); err != nil {
		return t, toDrop, http.StatusInternalServerError, err
	}
	if err := s.markRead(t.ID, p.Read); err != nil {
		return t, toDrop, http.StatusInternalServerError, err
	}
	return next, toDrop, 0, nil
}

// markRead records whether a person has read task id's For-you lines, and
// tells the lenses. nil leaves it as it is.
func (s *Server) markRead(id int64, read *bool) error {
	if read == nil {
		return nil
	}
	if _, err := s.tasks.SetTaskForYouRead(id, *read); err != nil {
		return err
	}
	s.mgr.TasksChanged()
	return nil
}

// markLook sets or clears task id's planner hint, and tells the lenses. nil leaves the mark as it is.
func (s *Server) markLook(id int64, look *bool) error {
	if look == nil {
		return nil
	}
	if _, err := s.tasks.SetTaskLook(id, *look); err != nil {
		return err
	}
	s.mgr.TasksChanged()
	return nil
}

// SetTaskLocksDir gives cancel and delete the per-repo lock folder shared with
// merge and tidy-up jobs so worktree removal never races an active job.
func (s *Server) SetTaskLocksDir(dir string) { s.taskLocksDir = dir }

// saveTaskChange saves an edited task under s.tasksMu with what its status
// change means for its parts. When cancelling a task whose parts have
// worktrees, it marks taskID in cleaningTasks and returns those parts for the
// caller to remove off tasksMu via finishCancelWorktrees.
func (s *Server) saveTaskChange(was, next store.Task) ([]store.Part, error) {
	parts, err := s.tasks.Parts()
	if err != nil {
		return nil, err
	}
	mine := taskq.PartsOf(parts, next.ID)
	changed, err := s.partsForStatusChange(was.Status, next.Status, mine)
	if err != nil {
		return nil, err
	}
	if err := s.saveParts(changed); err != nil {
		return nil, err
	}
	if err := s.saveTask(next); err != nil {
		return nil, err
	}
	if was.Status != taskq.Cancelled && next.Status == taskq.Cancelled {
		if toDrop := partsWithWorktree(mine); len(toDrop) > 0 {
			s.markCleaning(next.ID, true)
			return toDrop, nil
		}
	}
	return nil, nil
}

func (s *Server) partsForStatusChange(was, next string, mine []store.Part) ([]store.Part, error) {
	if was == next {
		return nil, nil
	}
	switch next {
	case taskq.Cancelled, taskq.Done:
		return s.stopWorkers(mine)
	case taskq.Waiting:
		if was == taskq.Cancelled {
			return taskq.Requeued(mine), nil
		}
	}
	return nil, nil
}

func (s *Server) saveParts(parts []store.Part) error {
	for _, p := range parts {
		p.UpdatedAt = s.taskNow()
		if _, err := s.tasks.SavePart(p); err != nil {
			return err
		}
	}
	return nil
}

// markCleaning sets or clears taskID in cleaningTasks. Caller holds s.tasksMu.
func (s *Server) markCleaning(taskID int64, active bool) {
	if active {
		if s.cleaningTasks == nil {
			s.cleaningTasks = map[int64]bool{}
		}
		s.cleaningTasks[taskID] = true
		return
	}
	delete(s.cleaningTasks, taskID)
}

// finishCancelWorktrees removes toDrop off s.tasksMu, then briefly acquires
// s.tasksMu to clear cleaningTasks and record cleaned/kept worktrees.
func (s *Server) finishCancelWorktrees(taskID int64, toDrop []store.Part) error {
	removed := map[int64]bool{}
	var kept []string
	defer func() {
		s.tasksMu.Lock()
		s.markCleaning(taskID, false)
		s.tasksMu.Unlock()
	}()
	for _, p := range toDrop {
		if err := s.removePartWorktree(p); err != nil {
			log.Printf("tasks: #%d cancel: worktree %s stayed: %v", taskID, p.Worktree, err)
			kept = append(kept, fmt.Sprintf("%s (%v)", filepath.Base(p.RepoPath), err))
		} else {
			removed[p.ID] = true
		}
	}
	s.tasksMu.Lock()
	defer s.tasksMu.Unlock()
	return s.recordCancelledWorktrees(taskID, removed, kept)
}

func partsWithWorktree(parts []store.Part) []store.Part {
	var out []store.Part
	for _, p := range parts {
		if p.Worktree != "" {
			out = append(out, p)
		}
	}
	return out
}

func (s *Server) recordCancelledWorktrees(taskID int64, removed map[int64]bool, kept []string) error {
	cur, err := s.tasks.Task(taskID)
	if err != nil || cur == nil || cur.Status != taskq.Cancelled {
		return err
	}
	if err := s.clearRemovedParts(taskID, removed); err != nil {
		return err
	}
	if len(kept) > 0 {
		cur.Note = appendKeptNote(cur.Note, kept)
		return s.saveTask(*cur)
	}
	s.mgr.TasksChanged()
	return nil
}

func (s *Server) clearRemovedParts(taskID int64, removed map[int64]bool) error {
	if len(removed) == 0 {
		return nil
	}
	parts, err := s.tasks.Parts()
	if err != nil {
		return err
	}
	var cleared []store.Part
	for _, p := range taskq.PartsOf(parts, taskID) {
		if !removed[p.ID] {
			continue
		}
		p.Worktree, p.Branch, p.PaneID = "", "", ""
		if p.Status == taskq.Ready {
			p.Status = taskq.Pending
		}
		cleared = append(cleared, p)
	}
	return s.saveParts(cleared)
}

func appendKeptNote(note string, kept []string) string {
	if len(kept) == 0 {
		return note
	}
	msg := "worktree kept: " + strings.Join(kept, "; ")
	if note == "" {
		return msg
	}
	return note + "; " + msg
}

// removePartWorktree deletes one part's worktree, branch, brief and rebase
// mark, taking the repo's job lock (bounded to taskLockTimeout, default 5s)
// when configured so it never races an active merge or tidy-up job.
func (s *Server) removePartWorktree(p store.Part) error {
	if p.Worktree == "" {
		return nil
	}
	if s.taskLocksDir != "" && p.RepoPath != "" {
		timeout := s.taskLockTimeout
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		lock, err := jobs.LockRepos(ctx, s.taskLocksDir, []string{p.RepoPath}, nil)
		if err != nil {
			return fmt.Errorf("repo busy: %w", err)
		}
		defer lock.Release()
	}
	drop := s.dropTaskWork
	if drop == nil {
		drop = taskq.DropTaskWork
	}
	return drop(p.RepoPath, p.Worktree, p.Branch)
}

// stopWorkers closes every part's Claude, and returns the parts that were
// still at work, stopped, to start again if the task is queued again.
func (s *Server) stopWorkers(parts []store.Part) ([]store.Part, error) {
	var out []store.Part
	for _, p := range parts {
		if p.Worktree != "" {
			if err := s.mgr.ClearTaskFolder(p.Worktree); err != nil {
				return nil, fmt.Errorf("closing the %s worker: %w", filepath.Base(p.RepoPath), err)
			}
		}
		if p.Status == taskq.Running || p.Status == taskq.NeedsYou {
			p.Status, p.Note, p.PaneID = taskq.Pending, "stopped: the task was cancelled", ""
			out = append(out, p)
		}
	}
	return out, nil
}

// moveTask: POST /v1/tasks/{id}/move {dir: "up"|"down"} trades places with
// the nearest editable task on that side. Only planning and waiting tasks
// move: the runner's order for the rest is already history.
func (s *Server) moveTask(w http.ResponseWriter, r *http.Request) {
	if !s.tasksReady(w) {
		return
	}
	var req struct {
		Dir string `json:"dir"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Dir != "up" && req.Dir != "down" {
		writeError(w, http.StatusBadRequest, `dir must be "up" or "down"`)
		return
	}
	s.tasksMu.Lock()
	defer s.tasksMu.Unlock()
	t, all, ok := s.taskOf(w, r)
	if !ok {
		return
	}
	if !taskq.Editable(t.Status) {
		writeError(w, http.StatusConflict, "only a planning or waiting task can be moved")
		return
	}
	other, found := taskq.Neighbour(all, t.ID, req.Dir == "up")
	if found {
		if err := s.tasks.SwapTaskPositions(t, other); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		s.mgr.TasksChanged()
	}
	writeJSON(w, http.StatusOK, map[string]any{"moved": found})
}

// deleteTask: DELETE /v1/tasks/{id}, for a done or cancelled task. For a
// cancelled task, any leftover worktrees, branches and briefs are removed off
// tasksMu first; for a done task, worktrees preserved by tidy-up or hand-merge
// are left untouched.
func (s *Server) deleteTask(w http.ResponseWriter, r *http.Request) {
	if !s.tasksReady(w) {
		return
	}
	s.tasksMu.Lock()
	t, all, ok := s.taskOf(w, r)
	if !ok {
		s.tasksMu.Unlock()
		return
	}
	toDrop, status, msg := s.prepareDeleteLocked(t, all)
	if msg != "" {
		s.tasksMu.Unlock()
		writeError(w, status, msg)
		return
	}
	if len(toDrop) > 0 {
		s.markCleaning(t.ID, true)
		s.tasksMu.Unlock()
		status, msg = s.dropCancelledWorktrees(t.ID, toDrop)
		s.tasksMu.Lock()
		s.markCleaning(t.ID, false)
		if msg != "" {
			s.tasksMu.Unlock()
			writeError(w, status, msg)
			return
		}
		cur, allNow, ok := s.taskOf(w, r)
		if !ok {
			s.tasksMu.Unlock()
			return
		}
		if status, msg := s.checkDeletable(cur, allNow); msg != "" {
			s.tasksMu.Unlock()
			writeError(w, status, msg)
			return
		}
	}
	if _, err := s.tasks.DeleteTask(t.ID); err != nil {
		s.tasksMu.Unlock()
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.mgr.TasksChanged()
	s.settleTodos()
	s.tasksMu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) checkDeletable(t store.Task, all []store.Task) (int, string) {
	if s.cleaningTasks[t.ID] {
		return http.StatusConflict, "still removing this task's worktrees; try again in a moment"
	}
	if !taskq.Removable(t.Status) {
		return http.StatusConflict, "cancel the task first; only a done or cancelled task can be removed"
	}
	if waiters := taskq.Waiters(all, t.ID); len(waiters) > 0 {
		return http.StatusConflict, fmt.Sprintf("task #%d still starts after this one; change or cancel it first", waiters[0])
	}
	return 0, ""
}

// prepareDeleteLocked verifies t can be deleted, refuses while a done task's
// tidy-up job is running (leaving done tasks' preserved worktrees untouched),
// and returns any leftover worktrees of a cancelled task to drop off tasksMu.
func (s *Server) prepareDeleteLocked(t store.Task, all []store.Task) ([]store.Part, int, string) {
	if status, msg := s.checkDeletable(t, all); msg != "" {
		return nil, status, msg
	}
	if t.Status == taskq.Done {
		if s.taskSettler != nil {
			open, err := s.taskSettler.HasOpenTidy(t.ID)
			if err != nil {
				return nil, http.StatusInternalServerError, "checking this task's tidy-up job: " + err.Error()
			}
			if open {
				return nil, http.StatusConflict, "wait for this task's tidy-up to finish before removing it"
			}
		}
		return nil, 0, ""
	}
	parts, err := s.tasks.Parts()
	if err != nil {
		return nil, http.StatusInternalServerError, err.Error()
	}
	return partsWithWorktree(taskq.PartsOf(parts, t.ID)), 0, ""
}

// dropCancelledWorktrees closes any stray worker and removes leftover
// worktrees of a cancelled task off s.tasksMu, refusing with 409 if a worker
// cannot be closed or a repo lock is busy.
func (s *Server) dropCancelledWorktrees(taskID int64, toDrop []store.Part) (int, string) {
	for _, p := range toDrop {
		if err := s.mgr.ClearTaskFolder(p.Worktree); err != nil {
			return http.StatusConflict, fmt.Sprintf("could not close the %s worker before deleting: %v", filepath.Base(p.RepoPath), err)
		}
		if err := s.removePartWorktree(p); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return http.StatusConflict, fmt.Sprintf("%s is busy with another job; try deleting again once it finishes", filepath.Base(p.RepoPath))
			}
			log.Printf("tasks: #%d delete: worktree %s stayed: %v", taskID, p.Worktree, err)
		}
	}
	return 0, ""
}
