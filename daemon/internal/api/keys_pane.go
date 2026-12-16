package api

// A session's own way to its keys: `ccmuxd with-keys` calls it from the
// session's shell, with the session's pane token. It and the page's reveal
// (passkeys.go) are the only routes that answer with a value.

import (
	"log"
	"net/http"

	"ccmux.dev/ccmuxd/internal/buscontext"
	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// paneKey is a key as its session reads about it: no value.
type paneKey struct {
	Name  string `json:"name"`
	Note  string `json:"note"`
	Level string `json:"level"`
}

// paneKeys: POST /v1/panes/{id}/keys {names, command} -> {values: {name:
// value}}, one use of each recorded with the command; with no names {keys:
// [{name, note, level}]}. The gate takes the API token too, and that is not
// enough here: the caller shows the pane's own token, whatever else it
// holds. A token outlives its pane, so the pane must still be there.
func (s *Server) paneKeys(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !requireLoopback(w, r) || !s.peersEnabled(w) || !s.keysReady(w) {
		return
	}
	paneID := r.PathValue("id")
	if tok := bearerToken(r); tok == "" || !s.peersSvc.AuthorizePane(paneID, tok) {
		writeError(w, http.StatusUnauthorized, "pane token required (CCMUX_PANE_TOKEN in the session's environment)")
		return
	}
	ws := s.mgr.Workspace(s.mgr.WorkspaceForPane(paneID))
	if ws == nil {
		writeError(w, http.StatusNotFound, "this session has ended, or is not one of this daemon's: only a running ccmux session has keys")
		return
	}
	var in struct {
		Names   []string
		Command string
	}
	if err := readKeyBody(r, &in); err != nil {
		writeKeyError(w, err)
		return
	}
	body, err := s.keysForPane(ws, paneID, in.Names, in.Command)
	if err != nil {
		writeKeyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

func (s *Server) keysForPane(ws *model.Workspace, paneID string, names []string, command string) (any, error) {
	scopes, err := s.scopesOfWorkspace(ws)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		list, err := s.keys.book.Usable(scopes)
		if err != nil {
			return nil, err
		}
		out := make([]paneKey, 0, len(list))
		for _, k := range list {
			out = append(out, paneKey{Name: k.Name, Note: k.Note, Level: k.Scope})
		}
		return map[string]any{"keys": out}, nil
	}
	got, err := s.keys.book.Use(scopes, names, keys.Caller{Who: s.sessionSaid(ws, paneID), WorkspaceID: ws.ID, Command: command})
	if err != nil {
		return nil, err
	}
	values := make(map[string]string, len(got))
	for _, v := range got {
		values[v.Name] = string(v.Value)
	}
	return map[string]any{"values": values}, nil
}

// sessionSaid is a session as the use log names it: its name on the bus
// ("app-task-7"), and for a repo's main session just the repo's.
func (s *Server) sessionSaid(ws *model.Workspace, paneID string) string {
	if info, ok := s.mgr.RunnerPane(paneID); ok && !info.Main && info.Name != "" {
		return info.Name
	}
	return ws.Name
}

// keysToTell is the names and notes a pane's session is told of at its
// start, and whether it can use keys at all. Keys that cannot be read are
// left out and logged: the rest of what the session is told must not fail
// with them, and `ccmuxd with-keys -list` says what is wrong.
func (s *Server) keysToTell(ws *model.Workspace) (list []buscontext.Key, can bool) {
	if s.keys == nil {
		return nil, false
	}
	scopes, err := s.scopesOfWorkspace(ws)
	var usable []store.Key
	if err == nil {
		usable, err = s.keys.book.Usable(scopes)
	}
	if err != nil {
		log.Printf("keys: %s is not told of its keys: %v", ws.Name, err)
		return nil, true
	}
	for _, k := range usable {
		list = append(list, buscontext.Key{Name: k.Name, Note: k.Note})
	}
	return list, true
}
