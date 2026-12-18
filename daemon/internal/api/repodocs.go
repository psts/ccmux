package api

import (
	"errors"
	"log"
	"net/http"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/repodocs"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/todos"
)

// SetRepoDocs wires each repo workspace's shared Markdown docs shelf and its
// per-repo git-tracking switch (internal/repodocs).
func (s *Server) SetRepoDocs(st repodocs.Settings) {
	keys := s.todoKeys
	if keys == nil {
		keys = &todos.Keys{}
	}
	s.repoDocs = &repodocs.Switches{Settings: st, Key: keys.Of}
}

func (s *Server) repoDocRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/workspaces/{id}/docs", s.listWorkspaceDocs)
	mux.HandleFunc("GET /v1/workspaces/{id}/docs/file", s.getWorkspaceDocFile)
	mux.HandleFunc("PUT /v1/workspaces/{id}/docs/settings", s.putWorkspaceDocSettings)
	mux.HandleFunc("POST /v1/workspaces/{id}/docs/promote", s.promoteWorkspaceDoc)
	mux.HandleFunc("DELETE /v1/workspaces/{id}/docs/file", s.deleteWorkspaceDocFile)
}

func (s *Server) repoDocsWorkspace(w http.ResponseWriter, r *http.Request) (*model.Workspace, bool) {
	if s.repoDocs == nil {
		writeError(w, http.StatusServiceUnavailable, "repo docs are not wired on this daemon")
		return nil, false
	}
	id := r.PathValue("id")
	var ws *model.Workspace
	if s.mgr != nil {
		ws = s.mgr.Workspace(id)
	}
	if ws == nil {
		writeError(w, http.StatusNotFound, "unknown workspace "+id)
		return nil, false
	}
	if ws.Agent != "" {
		writeError(w, http.StatusBadRequest, id+" is an agent workspace and has no repo docs folder")
		return nil, false
	}
	return ws, true
}

func (s *Server) repoDocsFor(ws *model.Workspace) (string, bool) {
	if s.repoDocs == nil || ws == nil || ws.Agent != "" || ws.RepoPath == "" {
		return "", false
	}
	tracked, err := s.repoDocs.Tracked(ws.RepoPath)
	if err != nil {
		log.Printf("repodocs: %s: git-track setting unreadable: %v", ws.RepoPath, err)
		return "", false
	}
	if !tracked {
		if err := repodocs.EnsureExcluded(ws.RepoPath); err != nil {
			log.Printf("repodocs: %s: ensure excluded failed: %v", ws.RepoPath, err)
		}
	}
	return repodocs.Dir(ws.RepoPath, tracked), tracked
}

// listWorkspaceDocs: GET /v1/workspaces/{id}/docs
func (s *Server) listWorkspaceDocs(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.repoDocsWorkspace(w, r)
	if !ok {
		return
	}
	tracked, err := s.repoDocs.Tracked(ws.RepoPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	docs, err := repodocs.List(ws.RepoPath, tracked)
	if err != nil {
		writeRepoDocError(w, err)
		return
	}
	dir := repodocs.Dir(ws.RepoPath, tracked)
	recent := s.recentSessionDocs(ws, dir)
	writeJSON(w, http.StatusOK, map[string]any{
		"dir":     dir,
		"tracked": tracked,
		"docs":    docs,
		"recent":  recent,
	})
}

// getWorkspaceDocFile: GET /v1/workspaces/{id}/docs/file?name=...
func (s *Server) getWorkspaceDocFile(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.repoDocsWorkspace(w, r)
	if !ok {
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "name a file: ?name=")
		return
	}
	tracked, err := s.repoDocs.Tracked(ws.RepoPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	doc, err := repodocs.Read(ws.RepoPath, tracked, name)
	if err != nil {
		writeRepoDocError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

// putWorkspaceDocSettings: PUT /v1/workspaces/{id}/docs/settings {"tracked": bool}
func (s *Server) putWorkspaceDocSettings(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.repoDocsWorkspace(w, r)
	if !ok {
		return
	}
	var req struct {
		Tracked *bool `json:"tracked"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Tracked == nil {
		writeError(w, http.StatusBadRequest, `say {"tracked": true} or {"tracked": false}`)
		return
	}
	if err := s.repoDocs.SetTracked(ws.RepoPath, *req.Tracked); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !*req.Tracked {
		if err := repodocs.EnsureExcluded(ws.RepoPath); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"dir":     repodocs.Dir(ws.RepoPath, *req.Tracked),
		"tracked": *req.Tracked,
	})
}

// promoteWorkspaceDoc: POST /v1/workspaces/{id}/docs/promote {"sessionId","path","name"?}
func (s *Server) promoteWorkspaceDoc(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.repoDocsWorkspace(w, r)
	if !ok {
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
		Path      string `json:"path"`
		Name      string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	sess, ok := s.promoteSession(w, ws, req.SessionID, req.Path)
	if !ok {
		return
	}
	view, err := s.readDocument(*sess, req.Path)
	if err != nil {
		writeSessionDocError(w, sess.ID, err)
		return
	}
	s.savePromotedDoc(w, ws, *sess, view, req.Name)
}

func (s *Server) promoteSession(w http.ResponseWriter, ws *model.Workspace, sessionID, path string) (*store.RunnerSession, bool) {
	if sessionID == "" || path == "" {
		writeError(w, http.StatusBadRequest, "sessionId and path are required")
		return nil, false
	}
	if s.runnerRows == nil {
		writeError(w, http.StatusServiceUnavailable, "sessions are not enabled on this daemon")
		return nil, false
	}
	sess, err := s.runnerRows.RunnerSession(sessionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	if sess == nil {
		writeError(w, http.StatusNotFound, "unknown session "+sessionID)
		return nil, false
	}
	if sess.WorkspaceID != ws.ID {
		writeError(w, http.StatusForbidden, "session does not belong to this workspace")
		return nil, false
	}
	return sess, true
}

func (s *Server) savePromotedDoc(w http.ResponseWriter, ws *model.Workspace, sess store.RunnerSession, view sessionDocView, desired string) {
	tracked, err := s.repoDocs.Tracked(ws.RepoPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if desired == "" {
		desired = view.Name
	}
	doc, err := repodocs.Save(ws.RepoPath, tracked, desired, view.Content, repodocs.SaveMeta{
		Author: authorOfSession(sess),
		Status: "draft",
	})
	if err != nil {
		writeRepoDocError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, doc)
}

func authorOfSession(sess store.RunnerSession) string {
	if sess.Name != "" {
		return sess.Name
	}
	return sess.Title
}

// deleteWorkspaceDocFile: DELETE /v1/workspaces/{id}/docs/file?name=...
func (s *Server) deleteWorkspaceDocFile(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.repoDocsWorkspace(w, r)
	if !ok {
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "name a file: ?name=")
		return
	}
	tracked, err := s.repoDocs.Tracked(ws.RepoPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := repodocs.Delete(ws.RepoPath, tracked, name); err != nil {
		writeRepoDocError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeSessionDocError(w http.ResponseWriter, sessionID string, err error) {
	if status, known := docStatus[err]; known {
		writeError(w, status, err.Error())
		return
	}
	log.Printf("repodocs: promote from %s failed: %v", sessionID, err)
	writeError(w, http.StatusInternalServerError, "The file could not be read")
}

func writeRepoDocError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, repodocs.ErrInvalidName):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, repodocs.ErrSymlink):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, repodocs.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, repodocs.ErrTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, repodocs.ErrNotUTF8):
		writeError(w, http.StatusUnsupportedMediaType, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}
