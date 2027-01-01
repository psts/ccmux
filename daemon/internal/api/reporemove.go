package api

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/threads"
)

// Removing a repo from ccmux, or a role agent from its group:
// DELETE /v1/workspaces/{id}. What is deleted is ccmux's own record (the
// place in its group, hostnames, notes, choices) and every session in it is
// ended. On disk the repo's folder stays, an agent's folder with its memory,
// and a thread's worktree with work that has not landed. A side helper's
// scratch copy goes with its session, as it always does (threads/side.go).
//
// Work the task queue or a merge has going here is refused, and ?force=1
// does not change that: force only answers archiveGuard, which asks about
// people. Without the refusal a builder would be ended under its task, and
// its part and worktree left with nobody to finish them.

// codeRepoInUse marks the refusals force cannot pass, so a page does not
// offer "remove anyway".
const codeRepoInUse = "repo-in-use"

func (s *Server) deleteWorkspace(w http.ResponseWriter, r *http.Request) {
	ws := s.mgr.Workspace(r.PathValue("id"))
	if ws == nil {
		writeError(w, http.StatusNotFound, "unknown workspace "+r.PathValue("id"))
		return
	}
	why, err := s.repoInUse(ws)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "nothing was removed: "+err.Error())
		return
	}
	if why != "" {
		refuse(w, http.StatusConflict, codeRepoInUse, why)
		return
	}
	warning, err := s.removeWorkspace(ws)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if warning != "" {
		log.Printf("workspace %s: %s", ws.Name, warning)
		writeJSON(w, http.StatusOK, map[string]string{"warning": warning})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// repoInUse says why ws cannot be removed now, "" when it can. What cannot
// be read is an error, never "not in use".
func (s *Server) repoInUse(ws *model.Workspace) (string, error) {
	if ws.Agent != "" {
		return "", nil
	}
	if why, err := s.tasksHolding(ws); why != "" || err != nil {
		return why, err
	}
	rows, err := s.liveSessionsOf(ws.ID)
	if err != nil {
		return "", err
	}
	merging, err := s.mergingThreads(rows)
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		if row.Role == store.RoleBuilder {
			return fmt.Sprintf("A task's builder (%s) still has its session here. Finish or cancel its task, or end that session, first.", row.Name), nil
		}
		if merging[row.ThreadID] {
			return fmt.Sprintf("Thread #%d is being merged. Wait for the merge to end, or stop it first.", row.ThreadID), nil
		}
	}
	return "", nil
}

// tasksHolding names the unfinished tasks with a part that is built in ws:
// of two entries of one repo, the one the queue would pick.
func (s *Server) tasksHolding(ws *model.Workspace) (string, error) {
	if s.tasks == nil {
		return "", nil
	}
	open, parts, err := s.unfinishedTasks()
	if err != nil {
		return "", fmt.Errorf("the task queue could not be read: %w", err)
	}
	var held []string
	for _, p := range parts {
		t, ok := open[p.TaskID]
		if !ok || p.RepoPath != ws.RepoPath {
			continue
		}
		home, err := s.mgr.TaskWorkspace(p.RepoPath, t.WindowID)
		if err != nil {
			return "", fmt.Errorf("where task #%d is built could not be read: %w", t.ID, err)
		}
		if home == ws.ID {
			held = append(held, fmt.Sprintf("#%d %q (%s)", t.ID, t.Title, strings.ReplaceAll(t.Status, "_", " ")))
		}
	}
	if len(held) == 0 {
		return "", nil
	}
	return "Unfinished tasks have a part in this repo: " + strings.Join(held, ", ") + ". Finish or cancel them first.", nil
}

// unfinishedTasks are the tasks that are neither merged nor cancelled, by
// id, and every task's parts.
func (s *Server) unfinishedTasks() (map[int64]store.Task, []store.Part, error) {
	tasks, err := s.tasks.Tasks()
	if err != nil {
		return nil, nil, err
	}
	open := map[int64]store.Task{}
	for _, t := range tasks {
		if t.Status != taskq.Done && t.Status != taskq.Cancelled {
			open[t.ID] = t
		}
	}
	parts, err := s.tasks.Parts()
	return open, parts, err
}

// mergingThreads are the threads of rows that are being merged now.
func (s *Server) mergingThreads(rows []store.RunnerSession) (map[int64]bool, error) {
	inThread := false
	for _, row := range rows {
		inThread = inThread || row.ThreadID != 0
	}
	if s.threads == nil || !inThread {
		return nil, nil
	}
	list, err := s.threads.List()
	if err != nil {
		return nil, fmt.Errorf("the threads could not be read: %w", err)
	}
	out := map[int64]bool{}
	for _, th := range list {
		out[th.ID] = th.State == store.ThreadMerging
	}
	return out, nil
}

// liveSessionsOf are the workspace's sessions that have not ended, asleep
// ones included.
func (s *Server) liveSessionsOf(wsID string) ([]store.RunnerSession, error) {
	if s.runners == nil || s.runnerRows == nil {
		return nil, nil
	}
	rows, err := s.runnerRows.RunnerSessions()
	if err != nil {
		return nil, fmt.Errorf("its sessions could not be read: %w", err)
	}
	var out []store.RunnerSession
	for _, row := range rows {
		if row.WorkspaceID == wsID && row.Wanted != store.SessionDone {
			out = append(out, row)
		}
	}
	return out, nil
}

// removeWorkspace has two halves, and the line between them is what the
// answer means. Up to it an error says ws is still there, and the removal
// can be tried again: every step may run twice. Past it ws is gone, so
// whatever fails is a warning about what was left.
func (s *Server) removeWorkspace(ws *model.Workspace) (warning string, err error) {
	// The planners' pass would start a new planner for the one that is ended
	// here as long as the repo is still listed.
	s.plannerMu.Lock()
	defer s.plannerMu.Unlock()
	if err := s.emptyWorkspace(ws); err != nil {
		return "", fmt.Errorf("%s was not removed: %w", ws.Name, err)
	}
	left := s.forgetWorkspace(ws)
	log.Printf("workspace %s (%s) removed; %s stays on disk", ws.Name, ws.ID, ws.RepoPath)
	if left != nil {
		return fmt.Sprintf("%s was removed, but not all of it: %v", ws.Name, left), nil
	}
	return "", nil
}

// emptyWorkspace closes what ws has open and ends its sessions. One that
// would not stop keeps its repo, so that it can be seen.
func (s *Server) emptyWorkspace(ws *model.Workspace) error {
	if err := s.closeShares(ws); err != nil {
		return err
	}
	if err := s.endSessionsOf(ws); err != nil {
		return err
	}
	// Its dev server goes with it: the unit is stopped here, so a server
	// that will not stop keeps its repo, where it can be seen.
	if s.dev != nil && ws.Agent == "" {
		if err := s.dev.Forget(ws.ID); err != nil {
			return fmt.Errorf("its dev server: %w", err)
		}
	}
	return s.pauseAgentSchedules(ws)
}

// forgetWorkspace takes ws out of ccmux and returns what was left. The
// manager lets go of it before it deletes the saved row, so an error from
// there is never "still listed". A session that was started while the
// others ended is ended here: it has no repo to be seen in.
func (s *Server) forgetWorkspace(ws *model.Workspace) error {
	var row error
	if err := s.mgr.KillWorkspace(ws.ID); err != nil {
		row = fmt.Errorf("its saved row may come back when ccmux restarts: %w", err)
	}
	s.mgr.NotifyDevhost() // its hostnames answer no more
	return errors.Join(row, s.endSessionsOf(ws))
}

// closeShares ends the repo's public links before anything else goes. One
// whose end was not saved is shut all the same, and the sweep saves it.
func (s *Server) closeShares(ws *model.Workspace) error {
	if s.publicShares == nil {
		return nil
	}
	list, err := s.publicShares.List()
	if err != nil {
		return fmt.Errorf("its public links could not be read: %w", err)
	}
	for _, sh := range list {
		if sh.WorkspaceID != ws.ID {
			continue
		}
		if err := s.publicShares.Stop(sh.ID); err != nil {
			log.Printf("workspace %s: public link of %s is shut, its end was not saved yet: %v", ws.Name, sh.Name, err)
		}
	}
	return nil
}

// endSessionsOf ends every session of ws and says which would not stop.
func (s *Server) endSessionsOf(ws *model.Workspace) error {
	rows, err := s.liveSessionsOf(ws.ID)
	if err != nil {
		return err
	}
	var failed []error
	for _, row := range rows {
		if err := s.endForRemoval(row); err != nil {
			failed = append(failed, fmt.Errorf("session %s (%s) did not stop: %w", sessionWord(row), row.ID, err))
		}
	}
	return errors.Join(failed...)
}

// endForRemoval ends one session. A helper goes through its thread's stand
// down, which removes its worktree when nothing in it would be lost and
// tells its lead. Ending any other session takes its own team with it.
func (s *Server) endForRemoval(row store.RunnerSession) error {
	if row.Role == store.RoleHelper && s.threads != nil {
		who := row.Name // its own among the thread's helpers, as two repos may share a folder name
		if who == "" {
			who = filepath.Base(row.Repo)
		}
		if _, err := s.threads.StandDown(row.ThreadID, who, threads.ByPerson); err != nil {
			log.Printf("session %s: not stood down by its thread, ended directly: %v", row.ID, err)
		}
	}
	// Ending an ended session is no change; one that did not stop says so.
	return s.runners.SetWanted(row.ID, store.SessionDone)
}

func sessionWord(row store.RunnerSession) string {
	for _, word := range []string{row.Name, row.Title, row.Kind} {
		if word != "" {
			return word
		}
	}
	return row.ID
}

// pauseAgentSchedules pauses the schedules of an agent that is leaving its
// group: a due one starts the agent wherever it points, which would bring
// it back. They are kept, for when the agent is added again.
func (s *Server) pauseAgentSchedules(ws *model.Workspace) error {
	if ws.Agent == "" || s.schedules == nil {
		return nil
	}
	win, found, err := s.windowOfWorkspace(ws.ID)
	if err != nil {
		return fmt.Errorf("its group could not be read: %w", err)
	}
	if !found {
		return nil
	}
	list, err := s.schedules.AgentSchedulesFor(win.ID, ws.Agent)
	if err != nil {
		return fmt.Errorf("its schedules could not be read: %w", err)
	}
	for _, sc := range list {
		if sc.Paused {
			continue
		}
		if _, err := s.schedules.SetAgentSchedulePaused(sc.ID, true, sc.NextRunAt); err != nil {
			return fmt.Errorf("schedule #%d was not paused: %w", sc.ID, err)
		}
	}
	return nil
}
