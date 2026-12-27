package api

import (
	"errors"
	"log"
	"net/http"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/todos"
	"ccmux.dev/ccmuxd/internal/walls"
)

// Per-repo sandbox policy routes, gated by the daemon API token (never added
// to localgate.go's open list so a sandboxed session cannot widen or disable
// its own sandbox):
//
//	GET /v1/workspaces/{id}/sandbox -> {policy, defaults, globalOn, hostReady}
//	PUT /v1/workspaces/{id}/sandbox -> validates & saves RepoPolicy, returns updated view

type repoSandboxStore interface {
	RepoSandbox(repoKey string) (walls.RepoPolicy, bool, error)
	SetRepoSandbox(repoKey string, p walls.RepoPolicy) error
}

type repoSandboxView struct {
	Policy    walls.RepoPolicy `json:"policy"`
	Defaults  walls.RepoPolicy `json:"defaults"`
	GlobalOn  bool             `json:"globalOn"`
	HostReady bool             `json:"hostReady"`
}

// SetRepoSandbox wires per-repo sandbox policy storage.
func (s *Server) SetRepoSandbox(st repoSandboxStore) {
	s.repoSandbox = st
	if st != nil && s.todoKeys == nil {
		s.todoKeys = &todos.Keys{}
	}
}

func (s *Server) repoSandboxRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/workspaces/{id}/sandbox", s.getRepoSandbox)
	mux.HandleFunc("PUT /v1/workspaces/{id}/sandbox", s.putRepoSandbox)
}

func (s *Server) repoSandboxTarget(w http.ResponseWriter, r *http.Request) (*model.Workspace, string, bool) {
	if s.repoSandbox == nil {
		writeError(w, http.StatusServiceUnavailable, "per-repo sandbox settings are not wired on this daemon")
		return nil, "", false
	}
	id := r.PathValue("id")
	var ws *model.Workspace
	if s.mgr != nil {
		ws = s.mgr.Workspace(id)
	}
	if ws == nil {
		writeError(w, http.StatusNotFound, "unknown workspace "+id)
		return nil, "", false
	}
	if ws.Agent != "" {
		writeError(w, http.StatusBadRequest, id+" is an agent's session: role agents do not use per-repo sandbox settings")
		return nil, "", false
	}
	if s.todoKeys == nil {
		s.todoKeys = &todos.Keys{}
	}
	key, err := s.todoKeys.Of(ws.RepoPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return nil, "", false
	}
	return ws, key, true
}

func (s *Server) getRepoSandbox(w http.ResponseWriter, r *http.Request) {
	_, key, ok := s.repoSandboxTarget(w, r)
	if !ok {
		return
	}
	s.writeRepoSandbox(w, key)
}

func (s *Server) putRepoSandbox(w http.ResponseWriter, r *http.Request) {
	ws, key, ok := s.repoSandboxTarget(w, r)
	if !ok {
		return
	}
	var policy walls.RepoPolicy
	if !decodeJSON(w, r, &policy) {
		return
	}
	if err := s.repoSandbox.SetRepoSandbox(key, policy); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, walls.ErrBadSettings) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	s.notifyRepoSandboxChanged(ws.ID, key)
	s.writeRepoSandbox(w, key)
}

func (s *Server) writeRepoSandbox(w http.ResponseWriter, repoKey string) {
	if s.mgr == nil {
		writeError(w, http.StatusServiceUnavailable, "manager unavailable")
		return
	}
	set, err := s.mgr.Sandbox()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	policy, _, err := s.repoSandbox.RepoSandbox(repoKey)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	hostReady := s.sandbox != nil && s.sandbox.Host(false).SrtReady()
	writeJSON(w, http.StatusOK, repoSandboxView{
		Policy:    policy,
		Defaults:  walls.DefaultRepoPolicy(),
		GlobalOn:  set.On,
		HostReady: hostReady,
	})
}

func (s *Server) notifyRepoSandboxChanged(wsID, repoKey string) {
	if s.mgr == nil {
		return
	}
	notified := false
	for _, ws := range s.mgr.List() {
		if ws.Agent != "" {
			continue
		}
		if ws.ID == wsID {
			s.mgr.SessionsChanged(ws.ID)
			notified = true
			continue
		}
		if s.todoKeys != nil {
			if k, err := s.todoKeys.Of(ws.RepoPath); err == nil && k == repoKey {
				s.mgr.SessionsChanged(ws.ID)
			}
		}
	}
	if !notified {
		s.mgr.SessionsChanged(wsID)
	}
}

func (s *Server) notifyAllSandboxChanged() {
	if s.mgr == nil {
		return
	}
	for _, ws := range s.mgr.List() {
		if ws.Agent == "" {
			s.mgr.SessionsChanged(ws.ID)
		}
	}
}

func rejectSessionRepoPersist(sess *store.RunnerSession) string {
	if sess.Kind == store.SessionAgent {
		return "role agents do not use per-repo sandbox settings"
	}
	if sess.Role != "" {
		return "task builders and thread helpers always run strict and cannot persist to repo sandbox settings"
	}
	if sess.WorkspaceID == "" {
		return "session has no workspace for per-repo sandbox settings"
	}
	return ""
}

func (s *Server) sessionRepoSandboxTarget(w http.ResponseWriter, sess *store.RunnerSession) (*model.Workspace, string, bool) {
	if s.repoSandbox == nil {
		writeError(w, http.StatusServiceUnavailable, "per-repo sandbox settings are not wired on this daemon")
		return nil, "", false
	}
	if reason := rejectSessionRepoPersist(sess); reason != "" {
		writeError(w, http.StatusBadRequest, reason)
		return nil, "", false
	}
	var ws *model.Workspace
	if s.mgr != nil {
		ws = s.mgr.Workspace(sess.WorkspaceID)
	}
	if ws == nil || ws.Agent != "" {
		writeError(w, http.StatusBadRequest, "session workspace does not support per-repo sandbox settings")
		return nil, "", false
	}
	if s.todoKeys == nil {
		s.todoKeys = &todos.Keys{}
	}
	key, err := s.todoKeys.Of(ws.RepoPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return nil, "", false
	}
	return ws, key, true
}

func (s *Server) checkRepoAllowsPersist(w http.ResponseWriter, key string) bool {
	policy, _, err := s.repoSandbox.RepoSandbox(key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if policy.Mode == walls.RepoModeStrict {
		writeError(w, http.StatusBadRequest, "this repo runs in strict sandbox mode, which ignores per-repo allowlists; switch the repo to Standard mode to save exceptions")
		return false
	}
	return true
}

func (s *Server) saveRepoSandboxMutation(w http.ResponseWriter, ws *model.Workspace, key string, mutate func(*walls.RepoPolicy)) bool {
	policy, _, err := s.repoSandbox.RepoSandbox(key)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if policy.Mode == walls.RepoModeStrict {
		writeError(w, http.StatusBadRequest, "this repo runs in strict sandbox mode, which ignores per-repo allowlists; switch the repo to Standard mode to save exceptions")
		return false
	}
	mutate(&policy)
	if err := s.repoSandbox.SetRepoSandbox(key, policy); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, walls.ErrBadSettings) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return false
	}
	s.notifyRepoSandboxChanged(ws.ID, key)
	return true
}

func (s *Server) persistRepoSandboxChange(w http.ResponseWriter, sess *store.RunnerSession, mutate func(*walls.RepoPolicy)) bool {
	ws, key, ok := s.sessionRepoSandboxTarget(w, sess)
	if !ok {
		return false
	}
	return s.saveRepoSandboxMutation(w, ws, key, mutate)
}

// sandboxSessionMeta is optionally implemented by sandboxService to compute
// the target sandbox mode and policy signature for a runner session.
type sandboxSessionMeta interface {
	SessionSandboxMeta(sess store.RunnerSession) (mode, sig string, globalOn bool, err error)
}

func (s *Server) sessionSandboxView(sess store.RunnerSession, state string) (mode string, stale bool) {
	if s.sandbox == nil || s.runners == nil {
		return "", false
	}
	meta, ok := s.sandbox.(sandboxSessionMeta)
	if !ok {
		return "", false
	}
	appMode, appSig, haveSpec, specErr := s.runners.SandboxApplied(sess.ID)
	if specErr != nil {
		log.Printf("sessions: applied sandbox spec of %s not read: %v", sess.ID, specErr)
		return "", false
	}
	wantMode, wantSig, _, err := meta.SessionSandboxMeta(sess)
	if err != nil {
		log.Printf("sessions: sandbox state of %s not read: %v", sess.ID, err)
		return fallbackAppliedMode(appMode, haveSpec), false
	}
	if !haveSpec {
		if state == "running" {
			return "", false
		}
		return wantMode, false
	}
	return appMode, isSandboxStale(sess, state, appMode, appSig, wantMode, wantSig)
}

func fallbackAppliedMode(appMode string, haveSpec bool) string {
	if haveSpec {
		return appMode
	}
	return ""
}

func isSandboxStale(sess store.RunnerSession, state, appMode, appSig, wantMode, wantSig string) bool {
	if sess.Wanted != store.SessionRunning || state != "running" {
		return false
	}
	if appSig != "" {
		return appSig != wantSig || appMode != wantMode
	}
	return appMode != wantMode
}
