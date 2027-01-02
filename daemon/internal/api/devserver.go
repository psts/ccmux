package api

// A repo's dev server (internal/devserver, docs/dev-server.md): one systemd
// unit per repo, and one set of actions behind two doors.
//
//	The person's, with the API token:
//	POST /v1/workspaces/{id}/dev-server {action: start|stop|restart}  → {message, devServer}
//	GET  /v1/workspaces/{id}/dev-server                               → the state
//	GET  /v1/workspaces/{id}/dev-server/log?lines=N                   → {lines}
//
//	A session's, with its own pane token (the dev_server tool of the bus shim):
//	POST /v1/panes/{id}/dev-server {action: start|stop|restart|status|log, by, lines}
//
// The session's door is the one route that starts something on a pane
// token alone (docs/api-token.md). It is kept this narrow: the repo is the
// calling pane's own and no other, the command is the one saved for the
// repo or found in its files, and the body may name nothing but the
// action. A builder and a role agent are refused.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/devserver"
	"ccmux.dev/ccmuxd/internal/store"
)

const (
	devAskWindow          = 60 * time.Second
	devCommandSetupPrompt = "The person clicked Start on this repo's dev server, but no dev command is saved or detected. " +
		"Find how this repo's dev server starts, write the single start command to .ccmux/dev-command (one line), " +
		"then start it with the dev_server tool (action=\"start\") and check status (and log if it fails) so it is running. " +
		"If this repo has no dev server, say so."
)

// devServers is the service both doors call.
type devServers interface {
	Do(id, action string, who devserver.Who) (string, devserver.Status, error)
	Status(id string) (devserver.Status, error)
	Log(id string, lines int) ([]string, error)
	Forget(id string) error
}

// SetDevServers turns the dev server routes on.
func (s *Server) SetDevServers(d devServers) { s.dev = d }

func (s *Server) devServerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/workspaces/{id}/dev-server", s.scoped(s.devServerAct))
	mux.HandleFunc("GET /v1/workspaces/{id}/dev-server", s.scoped(s.devServerGet))
	mux.HandleFunc("GET /v1/workspaces/{id}/dev-server/log", s.scoped(s.devServerLog))
	mux.HandleFunc("POST /v1/panes/{id}/dev-server", s.paneDevServer)
}

func (s *Server) devReady(w http.ResponseWriter) bool {
	if s.dev == nil {
		refuse(w, http.StatusServiceUnavailable, devserver.Off, "this daemon runs no dev servers (they are systemd units, and its session runners are off)")
		return false
	}
	return true
}

// writeDevError answers a refusal with its sentence and code, and any
// other failure as the daemon's own.
func writeDevError(w http.ResponseWriter, err error) {
	var r *devserver.Refusal
	if !errors.As(err, &r) {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	status := http.StatusConflict
	switch r.Code {
	case devserver.NoRepo:
		status = http.StatusNotFound
	case devserver.BadAction:
		status = http.StatusBadRequest
	case devserver.Off:
		status = http.StatusServiceUnavailable
	}
	refuse(w, status, r.Code, r.Msg)
}

// decodeOnly reads a JSON body that may hold the fields of v and nothing
// else. A body that names more is refused whole: these routes run a
// command, and a caller must not think it chose which.
func decodeOnly(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "this route takes an action and nothing else (the command, the folder and the environment are the repo's own, and cannot be sent): "+err.Error())
		return false
	}
	return true
}

// devServerAct is the person's start, stop and restart.
func (s *Server) devServerAct(w http.ResponseWriter, r *http.Request) {
	if !s.devReady(w) {
		return
	}
	var req struct {
		Action string `json:"action"`
	}
	if !decodeOnly(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	who := devserver.Who{Name: s.resolveIdentity(r).Display, Kind: devserver.Person}
	msg, st, err := s.dev.Do(id, req.Action, who)
	if err != nil {
		if req.Action == "start" && isNoCommand(err) {
			s.askLeadForDevCommand(w, id, who, err)
			return
		}
		writeDevError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": msg, "devServer": st})
}

func isNoCommand(err error) bool {
	var r *devserver.Refusal
	return errors.As(err, &r) && r.Code == devserver.NoCommand
}

// askLeadForDevCommand wakes/prompts the repo's main session when a person
// clicks Start and no dev command is saved or detected. Never called from the
// session's pane-token door.
func (s *Server) askLeadForDevCommand(w http.ResponseWriter, id string, who devserver.Who, origErr error) {
	if s.runners == nil || s.runnerRows == nil {
		writeDevError(w, origErr)
		return
	}
	ws := s.mgr.Workspace(id)
	if ws == nil || ws.Agent != "" {
		writeDevError(w, origErr)
		return
	}
	claimedAt, claimed := s.claimDevCommandAsk(ws.ID)
	if !claimed {
		leadID := ""
		if lead := s.leadOf(ws.ID); lead != nil {
			leadID = lead.ID
		}
		s.writeDevAsking(w, id, leadID, "Already asked "+ws.Name+"'s main session to set up and start the dev server.")
		return
	}
	lead, err := s.ensureLead(ws, "")
	if err != nil {
		s.unclaimDevCommandAsk(ws.ID, claimedAt)
		log.Printf("dev server: %s (%s): could not start main session to detect dev command: %v", ws.ID, ws.Name, err)
		writeError(w, runnerStatus(err), fmt.Sprintf("no dev command is set, and %s's main session could not be started: %v (set a command in Hostnames… or .ccmux/dev-command)", ws.Name, err))
		return
	}
	if _, err := s.runners.Send(lead.ID, devCommandSetupPrompt, who.Name); err != nil {
		s.unclaimDevCommandAsk(ws.ID, claimedAt)
		log.Printf("dev server: %s (%s): could not prompt main session %s to detect dev command: %v", ws.ID, ws.Name, lead.ID, err)
		writeError(w, runnerStatus(err), fmt.Sprintf("no dev command is set, and %s's main session could not be prompted: %v (set a command in Hostnames… or .ccmux/dev-command)", ws.Name, err))
		return
	}
	s.writeDevAsking(w, id, lead.ID, "No dev command set yet. Asked "+ws.Name+"'s main session to find it and start the server.")
}

func (s *Server) writeDevAsking(w http.ResponseWriter, id, leadID, msg string) {
	resp := map[string]any{
		"asking":    true,
		"sessionId": leadID,
		"message":   msg,
	}
	if st, err := s.dev.Status(id); err != nil {
		log.Printf("dev server: %s: status after auto-ask not read: %v", id, err)
	} else {
		resp["devServer"] = st
	}
	writeJSON(w, http.StatusAccepted, resp)
}

func (s *Server) claimDevCommandAsk(wsID string) (time.Time, bool) {
	s.devAskMu.Lock()
	defer s.devAskMu.Unlock()
	now := time.Now()
	if t, ok := s.devAskAt[wsID]; ok && now.Sub(t) < devAskWindow {
		return time.Time{}, false
	}
	if s.devAskAt == nil {
		s.devAskAt = map[string]time.Time{}
	}
	s.devAskAt[wsID] = now
	return now, true
}

func (s *Server) unclaimDevCommandAsk(wsID string, claimedAt time.Time) {
	s.devAskMu.Lock()
	defer s.devAskMu.Unlock()
	if s.devAskAt[wsID].Equal(claimedAt) {
		delete(s.devAskAt, wsID)
	}
}

func (s *Server) devServerGet(w http.ResponseWriter, r *http.Request) {
	if !s.devReady(w) {
		return
	}
	st, err := s.dev.Status(r.PathValue("id"))
	if err != nil {
		writeDevError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) devServerLog(w http.ResponseWriter, r *http.Request) {
	if !s.devReady(w) {
		return
	}
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	out, err := s.dev.Log(r.PathValue("id"), lines)
	if err != nil {
		writeDevError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": out})
}

// paneDevReq is what a session may send: the action, its own name on the
// bus (used only when the daemon has no name for it), and how much of the
// log it wants. Nothing else.
type paneDevReq struct {
	Action string `json:"action"`
	By     string `json:"by"`
	Lines  int    `json:"lines"`
}

// paneDevServer is the session's door.
func (s *Server) paneDevServer(w http.ResponseWriter, r *http.Request) {
	if !requireLoopback(w, r) || !s.peersEnabled(w) || !s.devReady(w) {
		return
	}
	paneID := r.PathValue("id")
	if tok := bearerToken(r); tok == "" || !s.peersSvc.AuthorizePane(paneID, tok) {
		writeError(w, http.StatusUnauthorized, "pane token required (CCMUX_PANE_TOKEN in the session's environment)")
		return
	}
	var req paneDevReq
	if !decodeOnly(w, r, &req) {
		return
	}
	wsID, name, why := s.devCallerOfPane(paneID)
	if why != "" {
		refuse(w, http.StatusForbidden, "not-for-you", why)
		return
	}
	// The name is the one the daemon knows the session by. What the caller
	// says of itself only fills in for a session that has none.
	if name == "" {
		name = strings.TrimSpace(req.By)
	}
	body, err := s.paneDevAct(wsID, req, devserver.Who{Name: name, Kind: devserver.Session})
	if err != nil {
		writeDevError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// paneDevAct runs a session's action on its own repo's dev server.
func (s *Server) paneDevAct(wsID string, req paneDevReq, who devserver.Who) (map[string]any, error) {
	switch req.Action {
	case "status", "":
		st, err := s.dev.Status(wsID)
		return map[string]any{"devServer": st}, err
	case "log":
		lines, err := s.dev.Log(wsID, req.Lines)
		if err != nil {
			return nil, err
		}
		st, err := s.dev.Status(wsID)
		return map[string]any{"devServer": st, "log": lines}, err
	}
	msg, st, err := s.dev.Do(wsID, req.Action, who)
	if err != nil {
		return nil, err
	}
	return map[string]any{"message": msg, "devServer": st}, nil
}

// devCallerOfPane is the repo a session's call is about, which is always
// the calling pane's own, and the session's name. why says, in a sentence,
// why this caller gets no dev server: only a repo's own sessions (its main
// session, its co-workers, its helpers) do. A caller that cannot be read
// is refused, never let through.
func (s *Server) devCallerOfPane(paneID string) (wsID, name, why string) {
	info, ok := s.mgr.RunnerPane(paneID)
	if !ok || info.SessionID == "" || s.runnerRows == nil {
		return "", "", "The dev server tool is for a repo's own ccmux sessions; this caller is not one."
	}
	sess, err := s.runnerRows.RunnerSession(info.SessionID)
	if err != nil || sess == nil {
		return "", "", "This session could not be read, so it was not given the repo's dev server. Try again."
	}
	ws := s.mgr.Workspace(s.mgr.WorkspaceForPane(paneID))
	if ws == nil {
		return "", "", "This session has no repo."
	}
	if why := notADevCaller(*sess, ws.Agent != ""); why != "" {
		return "", "", why
	}
	return ws.ID, info.Name, ""
}

// notADevCaller says why a session is not one of a repo's own, "" when it
// is: a role agent has no repo, a builder has its own ports, and a planner
// runs nothing.
func notADevCaller(sess store.RunnerSession, agentRepo bool) string {
	switch {
	case sess.Kind == store.SessionAgent || agentRepo:
		return "A role agent has no repo of its own, so it has no dev server. Ask the repo's session."
	case sess.Role == store.RoleBuilder:
		return "A task builder does not use the repo's dev server: it has ports of its own (see \"Dev servers\" in your brief). Start your own test server on them, and leave the repo's server as it is."
	case sess.Kind == store.SessionPlanner:
		return "A planner plans tasks and runs nothing. The repo's main session has the dev server."
	}
	return ""
}

// mayDriveDevServer reports whether the session on a pane is told about
// its repo's dev server: one the session's door would take.
func (s *Server) mayDriveDevServer(paneID string) bool {
	if s.dev == nil {
		return false
	}
	_, _, why := s.devCallerOfPane(paneID)
	return why == ""
}
