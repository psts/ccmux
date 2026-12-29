package api

import (
	"errors"
	"log"
	"net/http"
	"path/filepath"
	"sort"

	"ccmux.dev/ccmuxd/internal/buscontext"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/todos"
	"ccmux.dev/ccmuxd/internal/tunnels"
)

// Host-managed SSH tunnel routes. All routes stay behind the daemon API token
// (never added to localgate.go's open lists so a sandboxed session cannot
// create, redirect, or grant itself SSH tunnels):
//
//	GET    /v1/tunnels            -> {tunnels, repos, windows}
//	POST   /v1/tunnels            -> create (and start if autoStart)
//	PUT    /v1/tunnels/{id}       -> update (restarts if running and conn params changed)
//	DELETE /v1/tunnels/{id}       -> stop and delete
//	POST   /v1/tunnels/{id}/start -> start now
//	POST   /v1/tunnels/{id}/stop  -> stop now

type tunnelService interface {
	Store() tunnels.Store
	List() ([]tunnels.ActiveTunnel, error)
	Status(id string) tunnels.Status
	IsRunning(id string) bool
	Start(id string) error
	Stop(id string) error
	Restart(id string) error
	Delete(id string) error
	AllowedFor(repoKey, windowID string) ([]tunnels.ActiveTunnel, error)
}

// SetTunnels wires host-managed SSH tunnels into the API server and bus context.
func (s *Server) SetTunnels(tm tunnelService) {
	s.tunnels = tm
	if tm != nil && s.todoKeys == nil {
		s.todoKeys = &todos.Keys{}
	}
}

func (s *Server) tunnelRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/tunnels", s.listTunnels)
	mux.HandleFunc("POST /v1/tunnels", s.createTunnel)
	mux.HandleFunc("PUT /v1/tunnels/{id}", s.updateTunnel)
	mux.HandleFunc("DELETE /v1/tunnels/{id}", s.deleteTunnel)
	mux.HandleFunc("POST /v1/tunnels/{id}/start", s.startTunnel)
	mux.HandleFunc("POST /v1/tunnels/{id}/stop", s.stopTunnel)
}

type tunnelView struct {
	store.Tunnel
	Status tunnels.Status `json:"status"`
}

type tunnelRepoOption struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

type tunnelWindowOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type tunnelsListView struct {
	Tunnels []tunnelView         `json:"tunnels"`
	Repos   []tunnelRepoOption   `json:"repos"`
	Windows []tunnelWindowOption `json:"windows"`
}

type tunnelInput struct {
	Name       string              `json:"name"`
	SSHTarget  string              `json:"sshTarget"`
	RemoteHost string              `json:"remoteHost"`
	RemotePort int                 `json:"remotePort"`
	LocalPort  int                 `json:"localPort"`
	AutoStart  bool                `json:"autoStart"`
	Scopes     []store.TunnelScope `json:"scopes"`
}

func (in tunnelInput) toStore(id string) store.Tunnel {
	return store.Tunnel{
		ID:         id,
		Name:       in.Name,
		SSHTarget:  in.SSHTarget,
		RemoteHost: in.RemoteHost,
		RemotePort: in.RemotePort,
		LocalPort:  in.LocalPort,
		AutoStart:  in.AutoStart,
		Scopes:     in.Scopes,
	}
}

func (s *Server) tunnelsReady(w http.ResponseWriter) bool {
	if s.tunnels != nil {
		return true
	}
	writeError(w, http.StatusServiceUnavailable, "managed SSH tunnels are not configured on this daemon")
	return false
}

func writeTunnelError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrBadTunnel):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrTunnelNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, store.ErrTunnelConflict):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func (s *Server) listTunnels(w http.ResponseWriter, _ *http.Request) {
	if !s.tunnelsReady(w) {
		return
	}
	list, err := s.tunnels.List()
	if err != nil {
		writeTunnelError(w, err)
		return
	}
	views := make([]tunnelView, 0, len(list))
	for _, item := range list {
		views = append(views, tunnelView{Tunnel: item.Tunnel, Status: item.Status})
	}
	writeJSON(w, http.StatusOK, tunnelsListView{
		Tunnels: views,
		Repos:   s.tunnelRepoOptions(),
		Windows: s.tunnelWindowOptions(),
	})
}

func (s *Server) createTunnel(w http.ResponseWriter, r *http.Request) {
	if !s.tunnelsReady(w) {
		return
	}
	var in tunnelInput
	if !decodeJSON(w, r, &in) {
		return
	}
	created, err := s.tunnels.Store().CreateTunnel(in.toStore(""))
	if err != nil {
		writeTunnelError(w, err)
		return
	}
	if created.AutoStart {
		if err := s.tunnels.Start(created.ID); err != nil {
			log.Printf("tunnels: start on create %q failed: %v", created.ID, err)
		}
	}
	s.notifyAllSandboxChanged()
	writeJSON(w, http.StatusCreated, map[string]any{
		"tunnel": tunnelView{Tunnel: created, Status: s.tunnels.Status(created.ID)},
	})
}

func (s *Server) updateTunnel(w http.ResponseWriter, r *http.Request) {
	if !s.tunnelsReady(w) {
		return
	}
	id := r.PathValue("id")
	old, err := s.tunnels.Store().GetTunnel(id)
	if err != nil {
		writeTunnelError(w, err)
		return
	}
	var in tunnelInput
	if !decodeJSON(w, r, &in) {
		return
	}
	updated, err := s.tunnels.Store().UpdateTunnel(in.toStore(id))
	if err != nil {
		writeTunnelError(w, err)
		return
	}
	if s.tunnels.IsRunning(id) && tunnels.ConnectionParamsChanged(*old, updated) {
		if err := s.tunnels.Restart(id); err != nil {
			log.Printf("tunnels: restart on update %q failed: %v", id, err)
		}
	}
	s.notifyAllSandboxChanged()
	writeJSON(w, http.StatusOK, map[string]any{
		"tunnel": tunnelView{Tunnel: updated, Status: s.tunnels.Status(id)},
	})
}

func (s *Server) deleteTunnel(w http.ResponseWriter, r *http.Request) {
	if !s.tunnelsReady(w) {
		return
	}
	id := r.PathValue("id")
	if err := s.tunnels.Delete(id); err != nil {
		writeTunnelError(w, err)
		return
	}
	s.notifyAllSandboxChanged()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) startTunnel(w http.ResponseWriter, r *http.Request) {
	if !s.tunnelsReady(w) {
		return
	}
	id := r.PathValue("id")
	if err := s.tunnels.Start(id); err != nil {
		writeTunnelError(w, err)
		return
	}
	tun, err := s.tunnels.Store().GetTunnel(id)
	if err != nil {
		writeTunnelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tunnel": tunnelView{Tunnel: *tun, Status: s.tunnels.Status(id)},
	})
}

func (s *Server) stopTunnel(w http.ResponseWriter, r *http.Request) {
	if !s.tunnelsReady(w) {
		return
	}
	id := r.PathValue("id")
	tun, err := s.tunnels.Store().GetTunnel(id)
	if err != nil {
		writeTunnelError(w, err)
		return
	}
	if err := s.tunnels.Stop(id); err != nil {
		writeTunnelError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tunnel": tunnelView{Tunnel: *tun, Status: s.tunnels.Status(id)},
	})
}

func (s *Server) tunnelRepoOptions() []tunnelRepoOption {
	if s.mgr == nil {
		return []tunnelRepoOption{}
	}
	seen := map[string]string{}
	for _, ws := range s.mgr.List() {
		key, name, ok := s.repoOptionOf(ws)
		if ok && seen[key] == "" {
			seen[key] = name
		}
	}
	out := make([]tunnelRepoOption, 0, len(seen))
	for k, n := range seen {
		out = append(out, tunnelRepoOption{Key: k, Name: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Server) repoOptionOf(ws *model.Workspace) (key, name string, ok bool) {
	if ws == nil || ws.Agent != "" || ws.RepoPath == "" {
		return "", "", false
	}
	key = s.workspaceRepoKey(ws)
	if key == "" {
		return "", "", false
	}
	name = ws.Name
	if name == "" {
		name = filepath.Base(key)
	}
	return key, name, true
}

func (s *Server) workspaceRepoKey(ws *model.Workspace) string {
	if ws == nil || ws.Agent != "" || ws.RepoPath == "" {
		return ""
	}
	if s.todoKeys == nil {
		s.todoKeys = &todos.Keys{}
	}
	k, err := s.todoKeys.Of(ws.RepoPath)
	if err != nil {
		return ""
	}
	return k
}

func (s *Server) workspaceWindowID(ws *model.Workspace) string {
	if s.mgr == nil || ws == nil {
		return ""
	}
	w, err := s.mgr.WindowOfWorkspace(ws.ID)
	if err != nil {
		return ""
	}
	return w
}

func (s *Server) tunnelWindowOptions() []tunnelWindowOption {
	if s.mgr == nil {
		return []tunnelWindowOption{}
	}
	wins := s.mgr.Windows()
	out := make([]tunnelWindowOption, 0, len(wins))
	for _, win := range wins {
		out = append(out, tunnelWindowOption{ID: win.ID, Name: win.Name})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// tunnelsToTell returns active host-managed SSH tunnels authorized for ws's
// repo or window, for injection into buscontext.Reader.
func (s *Server) tunnelsToTell(ws *model.Workspace) []buscontext.Tunnel {
	if s.tunnels == nil || ws == nil {
		return nil
	}
	allowed, err := s.tunnels.AllowedFor(s.workspaceRepoKey(ws), s.workspaceWindowID(ws))
	if err != nil {
		log.Printf("tunnels: list failed for bus context: %v", err)
		return nil
	}
	var out []buscontext.Tunnel
	for _, item := range allowed {
		if !item.Active() {
			continue
		}
		out = append(out, buscontext.Tunnel{
			Name:       item.Tunnel.Name,
			LocalPort:  item.Tunnel.LocalPort,
			RemoteHost: item.Tunnel.RemoteHost,
			RemotePort: item.Tunnel.RemotePort,
		})
	}
	return out
}
