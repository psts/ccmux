package api

// The peers shim's `tasks` tool. A repo's session files a whole feature,
// its own part and every other repo's in its window, in one step, and lists,
// edits or cancels the features it has a part in. A worker building a part
// reports on it, and pulls in another repo by adding a part
// (tasks_worker.go). The filing repo is always the pane's own session's;
// the other repos are only ever ones in the same ccmux window.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
)

type paneTaskReq struct {
	Action string `json:"action"`
	ID     int64  `json:"id"`
	Title  string `json:"title"`
	Plan   string `json:"plan"`
	// After is "starts after": the tasks that must all be merged before
	// this one starts. On an edit, nil leaves them alone and an empty list
	// clears them.
	After *afterList `json:"after"`
	// Parts are the other repos' parts of a feature being filed.
	Parts []partReq `json:"parts"`
	// Draft is only read to refuse it: a session still holding the old tool
	// would file a draft for others to add to, and a draft read as a plain
	// filing starts with the lead's part alone.
	Draft *bool `json:"draft"`
	// Repo names a repo by its folder name: the one a worker adds a part
	// for, or the part an edit's plan replaces (this repo's when empty).
	Repo string `json:"repo"`
	// Status and Note are a worker's report on its own part, and Read its
	// For-you lines (taskq.ForYouLines): absent keeps the part's, [] clears.
	Status string   `json:"status"`
	Note   string   `json:"note"`
	Read   []string `json:"read"`
	// Hard says a part is hard to build, so its builder starts with the
	// stronger model (taskq.HardRun / AgyHardRun): this repo's part on a
	// filing, the one an edit's plan would go to on an edit, where nil leaves
	// it as it is.
	Hard *bool `json:"hard"`
	// SDK optionally pins this repo's part (on edit, the part in repo) to
	// "claude" or "antigravity". Omitted or "" leaves it unpinned: the part
	// builds on the filing session's SDK (Part.FilerSDK) unless Settings ->
	// Tasks says Always Claude or Always Antigravity (taskq.ResolveSDK).
	SDK *string `json:"sdk"`
	// Look is the planner's hint that the task may need a person's eye
	// (store.Task.Look; the builder's brief carries it); on an edit, nil
	// leaves it as it is.
	Look *bool `json:"look"`
	// Todo is the to-do items a filing is for (todos_tasks.go): each is
	// tasked from then on, and turns done when the task is merged.
	Todo todoList `json:"todo"`
}

// todoList is the tool's "todo": the numbers of the to-do items a filing
// is for. One number is one item, as the tool had it before a task could
// cover several, and 0 is none; a planner that merges items into one task
// sends a list. A number named twice counts once.
type todoList []int64

func (l *todoList) UnmarshalJSON(b []byte) error {
	var many []int64
	var one int64
	if json.Unmarshal(b, &one) == nil {
		many = []int64{one}
	} else if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("todo must be a to-do item's number, or a list of numbers")
	}
	*l = (*l)[:0]
	seen := map[int64]bool{}
	for _, id := range many {
		if id != 0 && !seen[id] {
			seen[id] = true
			*l = append(*l, id)
		}
	}
	return nil
}

// afterList is the tool's "after": a list of task numbers. A session still
// running the tool from before a task could wait on several sends one
// number, 0 for none, and it stays on that tool until it restarts.
type afterList []int64

func (a *afterList) UnmarshalJSON(b []byte) error {
	var one int64
	if json.Unmarshal(b, &one) == nil {
		*a = afterList{one}
		return nil
	}
	var many []int64
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("after must be a list of task numbers")
	}
	*a = many
	return nil
}

// partReq is one other repo's part of a feature being filed, hard to
// build or not (paneTaskReq.Hard).
type partReq struct {
	Repo string  `json:"repo"`
	Plan string  `json:"plan"`
	Hard bool    `json:"hard"`
	SDK  *string `json:"sdk"`
}

// taskFiler is who is asking: the repo, the session name stamped on what
// it files, the pane (a worker is known by its pane), the ccmux window
// its session is in, whose queue it files into ("" for none), and sdk, the
// filing session's own SDK ("antigravity" or "claude"), saved on every part
// it files as Part.FilerSDK.
type taskFiler struct{ repo, session, pane, window, sdk string }

// paneTasks: POST /v1/panes/{id}/tasks {action, ...} → {message, tasks,
// older}: the action's own message, then the short list of tasks_toollist.go.
func (s *Server) paneTasks(w http.ResponseWriter, r *http.Request) {
	if !s.tasksReady(w) {
		return
	}
	who, status, msg := s.taskFilerOfPane(r.PathValue("id"))
	if msg != "" {
		writeError(w, status, msg)
		return
	}
	var req paneTaskReq
	if !decodeJSON(w, r, &req) {
		return
	}
	message, status, err := s.applyPaneTask(who, req)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	s.tasksMu.Lock()
	shows, status, err := s.toolShowsFor(who, req)
	if err != nil {
		s.tasksMu.Unlock()
		writeError(w, status, err.Error())
		return
	}
	tasks, parts, err := s.board()
	s.tasksMu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	answer := toolAnswerOf(repoTasks(tasks, parts, who.repo), parts, shows, s.builderMode())
	writeJSON(w, http.StatusOK, map[string]any{"message": message, "tasks": answer.Tasks, "older": answer.Older})
}

// taskFilerOfPane names the repo a pane's session works in. A session on
// another host is unknown here: the queue runs only this daemon's repos.
func (s *Server) taskFilerOfPane(paneID string) (taskFiler, int, string) {
	ws := s.mgr.Workspace(s.mgr.WorkspaceForPane(paneID))
	if ws == nil {
		return taskFiler{}, http.StatusNotFound, "unknown pane: the task queue only takes tasks from sessions hosted on this daemon"
	}
	if _, err := os.Stat(filepath.Join(ws.RepoPath, ".git")); err != nil {
		return taskFiler{}, http.StatusBadRequest, "this session is not in a git repo, so there is nothing to build a task in"
	}
	window, err := s.mgr.WindowOfWorkspace(ws.ID)
	if err != nil {
		return taskFiler{}, http.StatusInternalServerError, "reading this session's window: " + err.Error()
	}
	sdk, err := s.filingSDK(paneID)
	if err != nil {
		return taskFiler{}, http.StatusInternalServerError, "reading this session's sdk: " + err.Error()
	}
	return taskFiler{repo: ws.RepoPath, session: ws.Name, pane: paneID, window: window, sdk: sdk}, 0, ""
}

// filingSDK returns store.SDKAntigravity when paneID belongs to an Antigravity
// runner session, and store.SDKClaude for every other filer (a Claude runner
// session, a planner, a terminal Claude, a pane with no session row). A
// database error is returned rather than silently defaulting to Claude.
func (s *Server) filingSDK(paneID string) (string, error) {
	info, ok := s.mgr.RunnerPane(paneID)
	if !ok || s.runnerRows == nil {
		return store.SDKClaude, nil
	}
	sess, err := s.runnerRows.RunnerSession(info.SessionID)
	if err != nil {
		return "", err
	}
	if sess == nil || sess.SDKName() != store.SDKAntigravity {
		return store.SDKClaude, nil
	}
	return store.SDKAntigravity, nil
}

// filerPaneOf is the pane id stamped on a newly filed task so merged and
// queue-drained notices return to the session that filed it. Planners return
// "" because a planner ends once its to-do line empties, so its tasks report
// back to the repo's main session.
func (s *Server) filerPaneOf(paneID string) string {
	if paneID == "" {
		return ""
	}
	if info, ok := s.mgr.RunnerPane(paneID); ok && info.Planner {
		return ""
	}
	return paneID
}

// checkPartSDK validates an explicit part SDK ("" is valid: no pick of its
// own, so the part follows Settings -> Tasks and its filer).
func (s *Server) checkPartSDK(sdk string) (string, int, error) {
	sdk = strings.TrimSpace(sdk)
	if sdk == "" {
		return "", 0, nil
	}
	if !store.ValidSDK(sdk) {
		return "", http.StatusBadRequest, fmt.Errorf("unknown sdk: %s", sdk)
	}
	if sdk != store.SDKClaude && sdk != store.SDKAntigravity {
		return "", http.StatusBadRequest, fmt.Errorf("%s is not supported for task builders yet; use claude or antigravity", sdk)
	}
	if !s.sdkAvailable(sdk) {
		return "", http.StatusConflict, errAgyUnavailable
	}
	return sdk, 0, nil
}

// repoTasks is the tasks with a part in repo.
func repoTasks(tasks []store.Task, parts []store.Part, repo string) []store.Task {
	in := map[int64]bool{}
	for _, p := range parts {
		if p.RepoPath == repo {
			in[p.TaskID] = true
		}
	}
	out := []store.Task{}
	for _, t := range tasks {
		if in[t.ID] {
			out = append(out, t)
		}
	}
	return out
}

func (s *Server) applyPaneTask(who taskFiler, req paneTaskReq) (string, int, error) {
	if req.Draft != nil {
		return "", http.StatusBadRequest, errors.New("drafts are gone: file the whole feature in one call, this repo's part as plan and every other repo's in parts (restart this session for the current tasks tool)")
	}
	s.tasksMu.Lock()
	msg, toDrop, status, err := s.applyPaneTaskLocked(who, req)
	s.tasksMu.Unlock()
	if err == nil && len(toDrop) > 0 {
		if dropErr := s.finishCancelWorktrees(req.ID, toDrop); dropErr != nil {
			log.Printf("tasks: #%d cancel: saving worktree cleanup: %v", req.ID, dropErr)
		}
	}
	return msg, status, err
}

func (s *Server) applyPaneTaskLocked(who taskFiler, req paneTaskReq) (string, []store.Part, int, error) {
	switch req.Action {
	case "file":
		msg, status, err := s.fileTask(who, req)
		return msg, nil, status, err
	case "add_part":
		msg, status, err := s.addPart(who, req)
		return msg, nil, status, err
	case "list":
		return "", nil, 0, nil
	case "edit":
		msg, status, err := s.editPaneTask(who, req)
		return msg, nil, status, err
	case "cancel":
		cancel := taskq.Cancelled
		return s.changeMemberTask(who, req.ID, taskq.Edit{Status: &cancel}, "Cancelled")
	case "report":
		msg, status, err := s.reportPart(who, req)
		return msg, nil, status, err
	}
	return "", nil, http.StatusBadRequest, errors.New("action must be one of file, add_part, list, edit, cancel, report")
}

// fileTask files a whole feature at once from the session it was planned
// in: this repo's part (plan) and every other repo's (parts), all in this
// session's window. It waits in the queue at once; nothing else has to act.
func (s *Server) fileTask(who taskFiler, req paneTaskReq) (string, int, error) {
	if who.window == "" {
		return "", http.StatusConflict, errors.New("this session is in no ccmux window, and each window has its own task queue; put the session in a window first")
	}
	if err := taskq.CheckTitle(req.Title); err != nil {
		return "", http.StatusBadRequest, err
	}
	parts, status, err := s.partsToFile(who, req)
	if err != nil {
		return "", status, err
	}
	all, err := s.tasks.Tasks()
	if err != nil {
		return "", http.StatusInternalServerError, err
	}
	after := taskq.AfterList(deref(req.After))
	if err := taskq.CheckAfter(taskq.InWindow(all, who.window), 0, after); err != nil {
		return "", http.StatusBadRequest, err
	}
	if status, err := s.todoToFile(who, req.Todo); err != nil {
		return "", status, err
	}
	if err := s.requireChecksListed(partRepos(parts)); err != nil {
		return "", http.StatusBadRequest, err
	}
	now := s.taskNow()
	stampParts(parts, who.session, now)
	id, err := s.tasks.AddTaskWithParts(
		store.Task{Title: strings.TrimSpace(req.Title), Status: taskq.Waiting, AfterIDs: after, Look: deref(req.Look), FiledBy: who.session, FilerPane: s.filerPaneOf(who.pane), WindowID: who.window, CreatedAt: now, UpdatedAt: now},
		parts)
	if err != nil {
		return "", http.StatusInternalServerError, err
	}
	s.mgr.TasksChanged()
	s.filedStandsHelpersDown(who.pane, id)
	return fileMessage(id, parts, after, deref(req.Look)) + s.todoFiled(req.Todo, id), 0, nil
}

func stampParts(parts []store.Part, by string, now int64) {
	for i := range parts {
		parts[i].Status, parts[i].FiledBy, parts[i].CreatedAt, parts[i].UpdatedAt = taskq.Pending, by, now, now
	}
}

func partRepos(parts []store.Part) []string {
	repos := make([]string, len(parts))
	for i, p := range parts {
		repos[i] = p.RepoPath
	}
	return repos
}

// requireChecksListed refuses repos that list no checks (.claude/qa-gates on
// their trunk) when the daemon merges automatically: otherwise the task builds
// in full only to stop at merge time. Where hand-merge is on (or no settler is
// wired) nothing is checked. A repo whose checks list cannot be read is logged
// and skipped so transient git errors do not block filing.
func (s *Server) requireChecksListed(repos []string) error {
	if s.taskSettler == nil || s.taskSettler.Rules().HandMerge {
		return nil
	}
	var missing []string
	for _, repo := range repos {
		name := filepath.Base(repo)
		ok, trunk, err := taskq.ChecksListed(taskq.ExecGit{}, repo)
		if err != nil {
			log.Printf("tasks: could not read %s's checks list: %v", name, err)
			continue
		}
		if !ok {
			missing = append(missing, fmt.Sprintf("%s (no .claude/qa-gates on %s)", name, trunk))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("cannot file task: %s; add and commit .claude/qa-gates on each repo's trunk first (or enable hand-merge)", strings.Join(missing, ", "))
}

// filedStandsHelpersDown stands down the side helpers of the main session
// that just filed task id: the planning they helped with is done. Off the
// answer's path: standing a helper down stops its unit. A planner keeps
// its helpers: filing is what it does all day, and the next item in its
// line asks the same repos again. They end when their cache is cold, or
// with the planner.
func (s *Server) filedStandsHelpersDown(paneID string, id int64) {
	info, ok := s.mgr.RunnerPane(paneID)
	if s.threads == nil || !ok || info.Planner {
		return
	}
	go s.threads.MainMovedOn(info.SessionID, fmt.Sprintf("filed task #%d", id))
}

// partsToFile is a feature's parts: this repo's, always (the filing session
// reaches its task through its own part: list, edit, cancel), then each
// named repo's, found among the sessions in this one's window. One part per
// repo, each with a plan and what its Claude starts with (taskq.WithRun).
func (s *Server) partsToFile(who taskFiler, req paneTaskReq) ([]store.Part, int, error) {
	var out []store.Part
	seen := map[string]bool{}
	add := func(repo, plan string, hard bool, rawSDK *string) (int, error) {
		name := filepath.Base(repo)
		if seen[repo] {
			return http.StatusBadRequest, fmt.Errorf("%s has two parts; give each repo one plan", name)
		}
		if err := taskq.CheckPlan(plan); err != nil {
			return http.StatusBadRequest, fmt.Errorf("%s's part: %w", name, err)
		}
		sdk, status, err := s.checkPartSDK(deref(rawSDK))
		if err != nil {
			return status, err
		}
		seen[repo] = true
		out = append(out, taskq.WithRunSDK(store.Part{RepoPath: repo, Plan: plan, FilerSDK: who.sdk}, hard, sdk))
		return 0, nil
	}
	if status, err := add(who.repo, req.Plan, deref(req.Hard), req.SDK); err != nil {
		return nil, status, err
	}
	if len(req.Parts) == 0 {
		return out, 0, nil
	}
	peers := s.mgr.WindowPeers(who.pane)
	for _, p := range req.Parts {
		repo, err := repoNamed(peers, p.Repo)
		if err != nil {
			return nil, http.StatusBadRequest, fmt.Errorf("%w (a feature's parts are repos in this session's ccmux window)", err)
		}
		if status, err := add(repo, p.Plan, p.Hard, p.SDK); err != nil {
			return nil, status, err
		}
	}
	return out, 0, nil
}

func fileMessage(id int64, parts []store.Part, after []int64, look bool) string {
	names := make([]string, len(parts))
	for i, p := range parts {
		names[i] = filepath.Base(p.RepoPath)
	}
	msg := fmt.Sprintf("Filed task #%d with parts for %s: it waits in the queue for a free slot", id, strings.Join(names, ", "))
	if len(after) > 0 {
		msg += fmt.Sprintf(", and will not start before %s done and merged", tasksAre(after))
	}
	if look {
		return msg + ". Its builder is told you think it touches something a person must check; the mark shows only if the builder lists something."
	}
	return msg + "."
}

// tasksAre names tasks for a sentence: "task #5 is", "tasks #5, #6 and #7 are".
func tasksAre(ids []int64) string {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = fmt.Sprintf("#%d", id)
	}
	if len(names) == 1 {
		return "task " + names[0] + " is"
	}
	return "tasks " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " are"
}

// editPaneTask changes a task this repo has a part in: its title, what it
// starts after, its mark for a person to read it, and one part's plan and
// whether it is hard (this repo's part, or the one req.Repo names).
// Everything is checked before anything is saved, so a refused edit
// changes nothing.
func (s *Server) editPaneTask(who taskFiler, req paneTaskReq) (string, int, error) {
	t, all, status, err := s.memberTask(who, req.ID)
	if err != nil {
		return "", status, err
	}
	next, err := s.taskRules().Apply(t, all, taskEditOf(req))
	if err != nil {
		return "", http.StatusConflict, err
	}
	part, status, err := s.partEditOf(t, partRepoOf(who, req), req)
	if err != nil {
		return "", status, err
	}
	if part != nil {
		if err := s.savePart(*part); err != nil {
			return "", http.StatusInternalServerError, err
		}
	}
	if _, err := s.saveTaskChange(t, next); err != nil {
		return "", http.StatusInternalServerError, err
	}
	if err := s.markLook(t.ID, req.Look); err != nil {
		return "", http.StatusInternalServerError, err
	}
	return fmt.Sprintf("Updated task #%d (%s).", t.ID, next.Status), 0, nil
}

// taskEditOf is the task-level part of an edit request.
func taskEditOf(req paneTaskReq) taskq.Edit {
	var e taskq.Edit
	if req.After != nil {
		afters := []int64(*req.After)
		e.AfterIDs = &afters
	}
	if req.Title != "" {
		e.Title = &req.Title
	}
	return e
}

// partRepoOf is the folder name of the part an edit is for: the one named,
// else the caller's own repo's.
func partRepoOf(who taskFiler, req paneTaskReq) string {
	if name := strings.TrimSpace(req.Repo); name != "" {
		return name
	}
	return filepath.Base(who.repo)
}

// partEditOf checks an edit's changes to one part of task t, the one in
// the repo whose folder is named name: a new plan, and whether the part is
// hard. nil when the edit carries neither.
func (s *Server) partEditOf(t store.Task, name string, req paneTaskReq) (*store.Part, int, error) {
	if !hasPartEdit(req) {
		return nil, 0, nil
	}
	next, status, err := s.partNamed(t, name)
	if err != nil {
		return nil, status, err
	}
	next, status, err = s.applyPartEdits(t, next, req)
	if err != nil {
		return nil, status, err
	}
	return &next, 0, nil
}

func hasPartEdit(req paneTaskReq) bool {
	return req.Plan != "" || req.Hard != nil || req.SDK != nil
}

func (s *Server) applyPartEdits(t store.Task, next store.Part, req paneTaskReq) (store.Part, int, error) {
	var err error
	if req.Plan != "" {
		if next, err = taskq.EditPlan(t, next, req.Plan); err != nil {
			return next, http.StatusConflict, err
		}
	}
	if req.Hard != nil {
		if next, err = taskq.EditRun(t, next, *req.Hard); err != nil {
			return next, http.StatusConflict, err
		}
	}
	if req.SDK != nil {
		return s.applyPartSDK(t, next, *req.SDK)
	}
	return next, 0, nil
}

func (s *Server) applyPartSDK(t store.Task, p store.Part, raw string) (store.Part, int, error) {
	sdk, status, err := s.checkPartSDK(raw)
	if err != nil {
		return p, status, err
	}
	next, err := taskq.EditSDK(t, p, sdk)
	if err != nil {
		return p, http.StatusConflict, err
	}
	return next, 0, nil
}

// partNamed is the part of task t in the repo whose folder is named name.
func (s *Server) partNamed(t store.Task, name string) (store.Part, int, error) {
	parts, err := s.tasks.Parts()
	if err != nil {
		return store.Part{}, http.StatusInternalServerError, err
	}
	for _, p := range taskq.PartsOf(parts, t.ID) {
		if filepath.Base(p.RepoPath) == name {
			return p, 0, nil
		}
	}
	return store.Part{}, http.StatusNotFound, fmt.Errorf("task #%d has no part in %s", t.ID, name)
}

// changeMemberTask applies e to a task the caller's repo has a part in.
// Any other task is a 404, never a change to work the session does not know.
func (s *Server) changeMemberTask(who taskFiler, id int64, e taskq.Edit, verb string) (string, []store.Part, int, error) {
	t, all, status, err := s.memberTask(who, id)
	if err != nil {
		return "", nil, status, err
	}
	if s.cleaningTasks[t.ID] {
		return "", nil, http.StatusConflict, errors.New("still removing this task's worktrees; try again in a moment")
	}
	next, err := s.taskRules().Apply(t, all, e)
	if err != nil {
		return "", nil, http.StatusConflict, err
	}
	toDrop, err := s.saveTaskChange(t, next)
	if err != nil {
		return "", nil, http.StatusInternalServerError, err
	}
	return fmt.Sprintf("%s task #%d (%s).", verb, id, next.Status), toDrop, 0, nil
}

// memberTask loads task id with its window's queue, if the caller's repo
// has a part in it.
func (s *Server) memberTask(who taskFiler, id int64) (store.Task, []store.Task, int, error) {
	tasks, parts, err := s.board()
	if err != nil {
		return store.Task{}, nil, http.StatusInternalServerError, err
	}
	for _, t := range repoTasks(tasks, parts, who.repo) {
		if t.ID == id {
			return t, taskq.InWindow(tasks, t.WindowID), 0, nil
		}
	}
	return store.Task{}, nil, http.StatusNotFound, fmt.Errorf("no task #%d with a part in this repo", id)
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
