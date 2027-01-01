package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/loadout"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/threads"
)

// Session runners (internal/runner): Claude sessions on the Agent SDK in
// their own systemd service. These routes are the first, lens-less surface:
// make one, prompt it, put it to sleep or end it, switch its model. Same
// access as every other /v1 route: the tailnet decides who reaches it.
//
// A session belongs to a repo workspace and has a pane id there
// (manager/runnerpanes.go), which is what puts it on the bus and behind the
// alerts. What the bus needs of a session is in sessions_bus.go.

// runnerSupervisor is what the routes ask of internal/runner.
type runnerSupervisor interface {
	Create(runner.NewSession) (store.RunnerSession, error)
	Send(sessionID, text, sender string) (string, error)
	SendAs(sessionID, promptID, text, sender string) (string, error)
	SendPrompt(sessionID string, p runner.Prompt) (string, error)
	MediaDir(sessionID string) string
	ViolationsFile(sessionID string) string
	ControlSocket(sessionID string) string
	SandboxApplied(sessionID string) (mode, sig string, haveSpec bool, err error)
	RunningTarget(sessionID string) (sdk, llmAccount string, haveSpec bool, err error)
	SetWanted(sessionID, wanted string) error
	SetModel(sessionID, model string) error
	SetAccount(sessionID, account, model string) error
	SetSDK(sessionID, sdk, model string) error
	SetAdvisor(sessionID, advisor string) error
	SetEffort(sessionID, effort string) error
	Restart(sessionID string) error
	StartOver(sessionID string) error
	RestartBetweenTurns(sessionID string) error
	Liveness(sessionID string) (string, error)
	BackgroundWork(sessionID string) (bool, error)
	Sleep(sessionID string, fresh bool) error
	SetFresh(sessionID string, fresh bool) error
	ReplyCard(ctx context.Context, sessionID string, r runner.CardReply) (bool, error)
	Rewind(ctx context.Context, sessionID, to string, dry bool) (runner.Rewind, error)
}

// runnerRows is what the routes read.
type runnerRows interface {
	RunnerSessions() ([]store.RunnerSession, error)
	RunnerSession(id string) (*store.RunnerSession, error)
	UndeliveredPrompts(sessionID string) ([]store.InboxPrompt, error)
	OpenSessionCards(sessionID string) ([]store.SessionCard, error)
	SetSessionCardState(sessionID, id, state string, now int64) error
	RunnerLead(workspaceID string) (*store.RunnerSession, error)
	AgentSession(workspaceID string) (*store.RunnerSession, error)
	SetRunnerSessionTitle(id, title string, now int64) error
	SetRunnerSessionGoal(id, goal string, now int64) error
	RunnerPlanners() ([]store.RunnerSession, error)
	LastPlannerRun(workspaceID string) (model, sdk string, err error)
}

// SetRunners turns the session routes on.
func (s *Server) SetRunners(sup runnerSupervisor, rows runnerRows) {
	s.runners, s.runnerRows = sup, rows
	s.wirePeersRunners()
}

// sessionView is a session as the routes serve it: its row (with its pane
// id, its workspace and its pane's attention) and where it is now: running,
// asleep or done, or unknown when the registry or systemd could not be
// asked. The row's own "wanted" is still there to read; what is not known
// is never served as one of the other three.
//
// Loadout is what the session loaded from the capability catalog at its
// last start (internal/loadout): the entries, and notes on what was skipped
// and why. LoadoutStale says a running session's list has moved on since
// (its group's or repo's choices, or a version of something it loaded), so
// the page can offer a restart; nothing restarts by itself. A running
// session with no loadout started before loadouts did and is stale too.
type sessionView struct {
	store.RunnerSession
	State        string               `json:"state"`
	Loadout      *agent.LoadoutRecord `json:"loadout,omitempty"`
	LoadoutStale bool                 `json:"loadoutStale,omitempty"`
	SandboxMode  string               `json:"sandboxMode,omitempty"`
	SandboxStale bool                 `json:"sandboxStale,omitempty"`
}

// stateUnknown is a session's state when it could not be read.
const stateUnknown = "unknown"

func (s *Server) viewOf(sess store.RunnerSession) sessionView {
	return s.viewWith(s.sessionLoadouts(), sess)
}

// viewWith is viewOf against choices already read (sessionLoadouts), for a
// list of sessions.
func (s *Server) viewWith(snap *loadout.Snapshot, sess store.RunnerSession) sessionView {
	rec, stale := loadoutOf(snap, sess)
	state := s.stateOf(sess.ID)
	sbMode, sbStale := s.sessionSandboxView(sess, state)
	return sessionView{
		RunnerSession: sess,
		State:         state,
		Loadout:       rec,
		LoadoutStale:  stale,
		SandboxMode:   sbMode,
		SandboxStale:  sbStale,
	}
}

// stateOf is where a session is now: running, asleep or done, or unknown
// when that could not be asked.
func (s *Server) stateOf(sessionID string) string {
	state, err := s.runners.Liveness(sessionID)
	if err != nil {
		log.Printf("sessions: state of %s not read, served as %q: %v", sessionID, stateUnknown, err)
		return stateUnknown
	}
	return state
}

func (s *Server) sessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/sdks", s.listSDKs)
	mux.HandleFunc("GET /v1/sessions", s.listRunnerSessions)
	mux.HandleFunc("POST /v1/sessions", s.createRunnerSession)
	mux.HandleFunc("GET /v1/sessions/{id}", s.getRunnerSession)
	mux.HandleFunc("POST /v1/sessions/{id}/prompt", s.promptRunnerSession)
	mux.HandleFunc("POST /v1/sessions/{id}/wanted", s.setRunnerWanted)
	mux.HandleFunc("POST /v1/sessions/{id}/model", s.setRunnerModel)
	mux.HandleFunc("POST /v1/sessions/{id}/account", s.setRunnerAccount)
	mux.HandleFunc("POST /v1/sessions/{id}/sdk", s.setRunnerSDK)
	mux.HandleFunc("POST /v1/sessions/{id}/advisor", s.setRunnerAdvisor)
	mux.HandleFunc("POST /v1/sessions/{id}/effort", s.setRunnerEffort)
	mux.HandleFunc("POST /v1/sessions/{id}/restart", s.restartRunnerSession)
	mux.HandleFunc("POST /v1/sessions/{id}/start-over", s.startOverRunnerSession)
	mux.HandleFunc("POST /v1/sessions/{id}/acted", s.actedRunnerSession)
	mux.HandleFunc("POST /v1/sessions/{id}/title", s.setRunnerTitle)
	// The thread page (sessionstream.go, sessioncards.go).
	mux.HandleFunc("GET /v1/sessions/{id}/ws", s.streamRunnerSession)
	mux.HandleFunc("GET /v1/sessions/{id}/messages", s.runnerSessionMessages)
	mux.HandleFunc("GET /v1/sessions/{id}/messages/before", s.runnerSessionBefore) // sessionbefore.go
	mux.HandleFunc("GET /v1/sessions/{id}/conversations", s.listPastConversations)
	mux.HandleFunc("GET /v1/sessions/{id}/conversations/{conv}", s.pastConversation)
	mux.HandleFunc("POST /v1/sessions/{id}/cards/{card}", s.answerRunnerCard)
	mux.HandleFunc("POST /v1/sessions/{id}/abort", s.abortRunnerSession)
	mux.HandleFunc("POST /v1/sessions/{id}/rewind", s.rewindRunnerSession)
	mux.HandleFunc("POST /v1/sessions/{id}/mode", s.setRunnerMode)
	mux.HandleFunc("POST /v1/sessions/{id}/tasks/{task}/stop", s.stopRunnerTask)
	mux.HandleFunc("POST /v1/sessions/{id}/shell", s.runRunnerShell) // sessionlive.go
	mux.HandleFunc("GET /v1/sessions/{id}/files", s.sessionFiles)
	mux.HandleFunc("GET /v1/sessions/{id}/document", s.sessionDocument) // sessiondoc.go
	mux.HandleFunc("GET /v1/sessions/{id}/commits", s.sessionCommits)   // sessioncommits.go
	mux.HandleFunc("POST /v1/sessions/{id}/images", s.uploadRunnerImage)
	mux.HandleFunc("POST /v1/sessions/{id}/attachments", s.uploadRunnerFile) // sessionattach.go
	mux.HandleFunc("GET /v1/sessions/{id}/media/{name}", s.runnerMedia)
	mux.HandleFunc("GET /v1/sessions/{id}/sandbox-violations", s.sessionSandboxViolations)
	mux.HandleFunc("POST /v1/sessions/{id}/sandbox-allow", s.sessionSandboxAllow)
}

func (s *Server) runnersReady(w http.ResponseWriter) bool {
	if s.runners == nil || s.runnerRows == nil {
		writeError(w, http.StatusServiceUnavailable, "session runners are off on this host (they need systemd)")
		return false
	}
	return true
}

func (s *Server) listRunnerSessions(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	list, err := s.runnerRows.RunnerSessions()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	views := make([]sessionView, 0, len(list))
	snap := s.sessionLoadouts()
	for _, sess := range list {
		views = append(views, s.viewWith(snap, sess))
	}
	resp := map[string]any{"sessions": views}
	if s.sandbox != nil && s.mgr != nil {
		if set, err := s.mgr.Sandbox(); err == nil {
			resp["sandboxGlobalOn"] = set.On
		} else {
			log.Printf("sessions: global sandbox setting not read: %v", err)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// createRunnerSession: POST /v1/sessions {cwd, name?, model?, workspaceId?,
// kind?, title?}. The session joins a repo workspace: the one named, else
// the one whose folder is cwd or holds it. With neither it is refused
// (409): a session in no workspace would be on no bus and raise no alert,
// which is the session nobody can see that this route exists to stop
// making. A worktree outside its repo's folder names its workspace.
//
// kind "lead" asks for the repo's own session, of which a workspace has
// one: when it is there already (whoever made it, a moment ago or last
// week) the answer is that session with 200, never a second lead. Anything
// else is a thread, made new each time (201).
func (s *Server) createRunnerSession(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	var in struct {
		Cwd, Name, Model, WorkspaceID, Kind, Title, Advisor, SDK string
		LLMAccount                                               string `json:"llmAccount"`
	}
	if !decodeJSON(w, r, &in) || !s.prepareSessionSDK(w, in.Kind, &in.SDK, &in.LLMAccount) {
		return
	}
	if in.Kind == store.SessionCoworker {
		s.createCoworkerSession(w, in.Cwd, in.Name, in.Model, in.WorkspaceID, in.Title, in.Advisor, in.SDK, in.LLMAccount)
		return
	}
	if msg := newSessionProblem(in.Cwd, in.Kind, in.Advisor); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	cwd := filepath.Clean(in.Cwd)
	wsID, status, msg := s.sessionWorkspace(in.WorkspaceID, cwd)
	if msg != "" {
		writeError(w, status, msg)
		return
	}
	if in.Kind == store.SessionLead && s.answerLead(w, wsID) {
		return
	}
	s.finishCreateSession(w, runner.NewSession{
		Cwd: cwd, Name: in.Name, Model: in.Model, WorkspaceID: wsID, Kind: in.Kind,
		Title: sessionTitle(in.Title), Advisor: in.Advisor, SDK: in.SDK, LLMAccount: in.LLMAccount,
	})
}

// createCoworkerSession handles POST /v1/sessions with kind "coworker": it
// requires a valid repo workspace (refusing agent workspaces), forces cwd to
// the repo's main folder with no thread or read-only fence, assigns a unique
// stable bus name (<repo>-<slug>), and indexes the session for side helpers.
func (s *Server) createCoworkerSession(w http.ResponseWriter, cwd, name, modelName, wsID, title, advisor, sdk, llmAccount string) {
	if !advisorTaken(w, advisor) {
		return
	}
	ws, status, msg := s.coworkerWorkspace(wsID, cwd)
	if msg != "" {
		writeError(w, status, msg)
		return
	}
	if msg := sessionFolderProblem(ws.RepoPath); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	s.coworkerMu.Lock()
	defer s.coworkerMu.Unlock()
	rows, err := s.runnerRows.RunnerSessions()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "reading active sessions: "+err.Error())
		return
	}
	taken := func(candidate string) bool {
		return s.repoNameTaken(candidate) || s.sessionNameIn(rows, candidate)
	}
	busName := threads.CoworkerBusName(ws.RepoPath, name, sdk, taken)
	req := runner.NewSession{
		Cwd: ws.RepoPath, Name: busName, Model: modelName, WorkspaceID: ws.ID,
		Kind: store.SessionCoworker, Title: sessionTitle(title), Advisor: advisor, SDK: sdk, LLMAccount: llmAccount,
	}
	s.finishCreateSession(w, req)
}

func (s *Server) coworkerWorkspace(named, cwd string) (*model.Workspace, int, string) {
	if named != "" {
		ws := s.mgr.Workspace(named)
		if ws == nil || ws.Agent != "" {
			return nil, http.StatusBadRequest, "workspaceId is not a repo session on this host: " + named
		}
		return ws, 0, ""
	}
	if msg := sessionFolderProblem(cwd); msg != "" {
		return nil, http.StatusBadRequest, msg
	}
	wsID, status, msg := s.sessionWorkspace("", filepath.Clean(cwd))
	if msg != "" {
		return nil, status, msg
	}
	ws := s.mgr.Workspace(wsID)
	if ws == nil || ws.Agent != "" {
		return nil, http.StatusBadRequest, "workspaceId is not a repo session on this host: " + wsID
	}
	return ws, 0, ""
}

func (s *Server) repoNameTaken(name string) bool {
	for _, ws := range s.mgr.List() {
		if ws.Agent == "" && (filepath.Base(ws.RepoPath) == name || ws.Name == name) {
			return true
		}
	}
	return false
}

func (s *Server) sessionNameIn(rows []store.RunnerSession, name string) bool {
	for _, row := range rows {
		if row.Wanted == store.SessionDone {
			continue
		}
		if row.Name == name {
			return true
		}
		if info, ok := s.mgr.RunnerPane(row.PaneID); ok && info.Name == name {
			return true
		}
	}
	return false
}

func (s *Server) finishCreateSession(w http.ResponseWriter, req runner.NewSession) {
	sess, err := s.runners.Create(req)
	if errors.Is(err, store.ErrLeadExists) && s.answerLead(w, req.WorkspaceID) {
		return // another window made the lead between the look and the insert
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.LLMAccount != "" {
		if err := s.syncSessionPaneRoute(sess.PaneID, req.LLMAccount); err != nil {
			log.Printf("sessions: %s: pane llm route %q not synced: %v", sess.ID, req.LLMAccount, err)
		}
	}
	if s.threads != nil && sess.ThreadID == 0 && (sess.Kind == store.SessionLead || sess.Kind == store.SessionCoworker) {
		s.threads.NoteMain(sess)
	}
	writeJSON(w, http.StatusCreated, s.viewOf(sess))
}

// newSessionProblem says why a session cannot be made as asked, or "".
func newSessionProblem(cwd, kind, advisor string) string {
	if kind != "" && kind != store.SessionLead && kind != store.SessionCoworker {
		return `kind is "lead" (the repo's own session), "coworker" (a peer co-worker), or left out (a thread)`
	}
	if !slices.Contains(advisors, advisor) {
		return "not an advisor to pick: " + advisor
	}
	return sessionFolderProblem(cwd)
}

// answerLead answers with the workspace's lead when it has one, and says
// whether it did.
func (s *Server) answerLead(w http.ResponseWriter, wsID string) bool {
	lead := s.leadOf(wsID)
	if lead == nil {
		return false
	}
	writeJSON(w, http.StatusOK, s.viewOf(*lead))
	return true
}

// leadOf is a workspace's lead session that has not ended, or nil. A row
// that could not be read is logged and reads as none: the caller then
// makes one, and the store refuses a second lead (store.ErrLeadExists).
func (s *Server) leadOf(wsID string) *store.RunnerSession {
	lead, err := s.runnerRows.RunnerLead(wsID)
	if err != nil {
		log.Printf("sessions: lead of workspace %s not read: %v", wsID, err)
	}
	return lead
}

// resolveLeadSDK resolves the SDK for a new lead session: an explicit reqSDK
// wins; when omitted, the host-wide DefaultSessionSDK is read (503 on error,
// never guessed).
func (s *Server) resolveLeadSDK(w http.ResponseWriter, reqSDK string) (string, bool) {
	if trimmed := strings.TrimSpace(reqSDK); trimmed != "" {
		return trimmed, true
	}
	sdk, err := s.mgr.DefaultSessionSDK()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return "", false
	}
	return sdk, true
}

func (s *Server) prepareSessionSDK(w http.ResponseWriter, kind string, sdk, llmAccount *string) bool {
	*llmAccount = strings.TrimSpace(*llmAccount)
	if kind == store.SessionLead {
		resolved, ok := s.resolveLeadSDK(w, *sdk)
		if !ok {
			return false
		}
		*sdk = resolved
	}
	return s.sdkAndAccountTaken(w, *sdk, *llmAccount)
}

// ensureLead is a repo session's lead, made (on model, "" for the default)
// when the workspace has none: what a page's own first message to a repo
// does, for a daemon route that has something to say to the repo's session.
func (s *Server) ensureLead(ws *model.Workspace, modelName string) (store.RunnerSession, error) {
	if lead := s.leadOf(ws.ID); lead != nil {
		return *lead, nil
	}
	sdk, err := s.mgr.DefaultSessionSDK()
	if err != nil {
		return store.RunnerSession{}, err
	}
	if !s.sdkAvailable(sdk) {
		return store.RunnerSession{}, sdkUnavailableErr(sdk)
	}
	sess, err := s.runners.Create(runner.NewSession{Cwd: ws.RepoPath, Model: modelName, WorkspaceID: ws.ID, Kind: store.SessionLead, SDK: sdk})
	if errors.Is(err, store.ErrLeadExists) {
		if lead := s.leadOf(ws.ID); lead != nil {
			return *lead, nil // another page made it between the look and the insert
		}
	}
	return sess, err
}

// maxSessionTitle bounds a title: it is one line in a sidebar row.
const maxSessionTitle = 60

// sessionTitle is a title as it is kept: its first line, trimmed and cut.
func sessionTitle(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	if r := []rune(line); len(r) > maxSessionTitle {
		return strings.TrimSpace(string(r[:maxSessionTitle-1])) + "…"
	}
	return line
}

// setRunnerTitle: POST /v1/sessions/{id}/title {title} names a session.
func (s *Server) setRunnerTitle(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	var in struct{ Title string }
	if !decodeJSON(w, r, &in) {
		return
	}
	id, title := r.PathValue("id"), sessionTitle(in.Title)
	if err := s.runnerRows.SetRunnerSessionTitle(id, title, time.Now().UnixMilli()); err != nil {
		writeRunnerError(w, err)
		return
	}
	s.sessionChanged(id)
	writeJSON(w, http.StatusOK, map[string]string{"title": title})
}

// titleFromFirstPrompt names a thread that has no title yet after what it
// was first asked. A lead is named after its repo by the page, and a thread
// someone named keeps its name.
func (s *Server) titleFromFirstPrompt(sessionID, text string) {
	title := sessionTitle(text)
	sess, err := s.runnerRows.RunnerSession(sessionID)
	if err != nil || sess == nil || sess.Kind == store.SessionLead || sess.Title != "" || title == "" {
		return
	}
	if err := s.runnerRows.SetRunnerSessionTitle(sessionID, title, time.Now().UnixMilli()); err != nil {
		log.Printf("sessions: %s: its title was not kept: %v", sessionID, err)
		return
	}
	s.sessionChanged(sessionID)
}

// sessionChanged tells every lens a session's row changed in a way its page
// shows (its title, its goal), so they read the list again.
func (s *Server) sessionChanged(sessionID string) {
	if s.mgr == nil {
		return
	}
	sess, err := s.runnerRows.RunnerSession(sessionID)
	if err != nil || sess == nil {
		return
	}
	s.threadLeadChanged(sessionID)
	s.mgr.SessionsChanged(sess.WorkspaceID)
}

// sessionWorkspace is the workspace a new session joins, or why it has
// none (a status and a message).
func (s *Server) sessionWorkspace(named, cwd string) (wsID string, status int, msg string) {
	if named != "" {
		if ws := s.mgr.Workspace(named); ws == nil || ws.Agent != "" {
			return "", http.StatusBadRequest, "workspaceId is not a repo session on this host: " + named
		}
		return named, 0, ""
	}
	if wsID = s.mgr.RunnerWorkspaceFor(cwd); wsID == "" {
		return "", http.StatusConflict, "no ccmux session holds " + cwd + ": open the repo in ccmux first, or name its session with workspaceId"
	}
	return wsID, 0, ""
}

// sessionFolderProblem says why cwd cannot hold a session, or "".
func sessionFolderProblem(cwd string) string {
	if !filepath.IsAbs(cwd) {
		return "cwd must be an absolute folder"
	}
	if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
		return "cwd is not a folder on this host: " + cwd
	}
	return ""
}

// getRunnerSession is one session with what still waits on it: prompts
// Claude does not have yet, and open cards.
func (s *Server) getRunnerSession(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	id := r.PathValue("id")
	sess, err := s.runnerRows.RunnerSession(id)
	if sess == nil {
		writeRunnerError(w, orNoRunner(err))
		return
	}
	waiting, err := s.runnerRows.UndeliveredPrompts(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cards, err := s.runnerRows.OpenSessionCards(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": s.viewOf(*sess), "waiting": len(waiting), "cards": cards})
}

func orNoRunner(err error) error {
	if err != nil {
		return err
	}
	return store.ErrNoSession
}

func writeRunnerError(w http.ResponseWriter, err error) {
	writeError(w, runnerStatus(err), err.Error())
}

// runnerStatus is the HTTP status of a supervisor's refusal.
func runnerStatus(err error) int {
	var capped errAgentCap
	if errors.Is(err, runner.ErrSessionDone) || errors.Is(err, runner.ErrPromptWaiting) || errors.Is(err, runner.ErrCleanRefused) || errors.As(err, &capped) {
		return http.StatusConflict
	}
	if errors.Is(err, store.ErrNoSession) {
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}

func (s *Server) promptRunnerSession(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	var in struct {
		Text, Sender string
		// Images are names POST .../images gave: pictures that go to Claude
		// with the text. A picture with no words is still a prompt.
		Images []string
		// Clean asks for a new conversation first (runner/cleanstart.go):
		// the message's own key, the same when the page sends it again.
		Clean string
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Text == "" && len(in.Images) == 0 {
		writeError(w, http.StatusBadRequest, "empty prompt")
		return
	}
	sessionID := r.PathValue("id")
	if s.agentWakeRefused(w, sessionID) {
		return
	}
	if len(in.Images) == 0 && in.Clean == "" {
		id, err := s.runners.Send(sessionID, in.Text, in.Sender)
		s.answerPrompt(w, r, sessionID, in.Text, id, err)
		return
	}
	if msg := s.promptImagesProblem(sessionID, in.Images); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	id, err := s.runners.SendPrompt(sessionID, runner.Prompt{Text: in.Text, Sender: in.Sender, Images: in.Images, Clean: in.Clean})
	s.answerPrompt(w, r, sessionID, in.Text, id, err)
}

// startOverRunnerSession: POST /v1/sessions/{id}/start-over gives the
// session a new conversation with no message (runner.StartOver); a main
// session's side helpers are stood down by the runner's CleanStarted. 409
// while Claude is in a turn, and for an agent.
func (s *Server) startOverRunnerSession(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	id := r.PathValue("id")
	if err := s.runners.StartOver(id); err != nil {
		writeRunnerError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"startedOver": id})
}

func (s *Server) answerPrompt(w http.ResponseWriter, r *http.Request, sessionID, text, id string, err error) {
	if err != nil {
		writeRunnerError(w, err)
		return
	}
	s.titleFromFirstPrompt(sessionID, text)
	s.personTyped(sessionID)
	s.personDrove(r, sessionID)
	writeJSON(w, http.StatusAccepted, map[string]string{"id": id})
}

// personTyped tells the task queue's watchdog that a person sent this
// session a prompt, when the session is a task's builder (the manager
// keeps the mark for no other pane). A tmux worker's own hook says so; a
// builder's is not heard (manager.ApplyAttention), and its runner's "busy"
// a second later looks the same for a person's prompt and a teammate's bus
// message. The mark is what puts a part that reported "stuck" back to work
// once a person has answered it in its session.
func (s *Server) personTyped(sessionID string) {
	if s.mgr == nil {
		return
	}
	sess, err := s.runnerRows.RunnerSession(sessionID)
	if err != nil || sess == nil || sess.PaneID == "" {
		return
	}
	s.mgr.NoteTaskPrompt(sess.PaneID)
}

func (s *Server) setRunnerWanted(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	var in struct{ Wanted string }
	if !decodeJSON(w, r, &in) {
		return
	}
	switch in.Wanted {
	case store.SessionRunning, store.SessionAsleep, store.SessionDone:
	default:
		writeError(w, http.StatusBadRequest, "wanted is running, asleep or done")
		return
	}
	handled, err := s.setAgentWanted(r.PathValue("id"), in.Wanted)
	if !handled {
		err = s.runners.SetWanted(r.PathValue("id"), in.Wanted)
	}
	if err != nil {
		writeRunnerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"wanted": in.Wanted})
}

func (s *Server) setRunnerModel(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	var in struct{ Model string }
	if !decodeJSON(w, r, &in) {
		return
	}
	in.Model = strings.TrimSpace(in.Model)
	if in.Model == "" {
		writeError(w, http.StatusBadRequest, "no model named")
		return
	}
	id := r.PathValue("id")
	sess, err := s.runnerRows.RunnerSession(id)
	if err != nil {
		log.Printf("sessions: row of %s not read for its model: %v", id, err)
		writeError(w, http.StatusInternalServerError, "the session could not be read, so its model was not set; try again")
		return
	}
	if sess != nil && sess.Kind == store.SessionAgent {
		writeError(w, http.StatusConflict, "an agent runs on the model its base names: change it in the agent editor")
		return
	}
	if err := s.runners.SetModel(id, in.Model); err != nil {
		writeRunnerError(w, err)
		return
	}
	// A running session takes the model live when its current process matches
	// the saved SDK and account (modelNow); otherwise it applies on the next
	// restart and the lens offers Restart now. A thread's helpers follow their
	// lead's model at their own next start.
	s.threadLeadChanged(id)
	state := ""
	if sess != nil {
		state = s.stateOf(sess.ID)
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"model":   in.Model,
		"applies": s.modelNow(r.Context(), sess, state, in.Model),
		"restart": "/v1/sessions/" + id + "/restart",
	})
}

func (s *Server) modelNow(ctx context.Context, sess *store.RunnerSession, state, model string) string {
	if sess == nil || state != store.SessionRunning || s.doors.Dial == nil {
		return "on the next restart"
	}
	if !s.canHotswapModel(sess) {
		return "on the next restart"
	}
	ctx, cancel := context.WithTimeout(ctx, runnerActionWithin)
	defer cancel()
	if err := s.doors.Dial(sess.ID).SetModel(ctx, model); err != nil {
		log.Printf("sessions: model on %s: the runner did not take it, it applies on the next restart: %v", sess.ID, err)
		return "on the next restart"
	}
	return "now"
}

// canHotswapModel reports whether a running session's current process matches
// its saved SDK and LLM account and can take a live model switch without a
// restart. Third-party Claude accounts and pinned OpenCode/Codex accounts stay
// restart-only because their custom model IDs and provider definitions are
// injected in process startup config.
func (s *Server) canHotswapModel(sess *store.RunnerSession) bool {
	specSDK, specAccount, haveSpec, err := s.runners.RunningTarget(sess.ID)
	if err != nil {
		log.Printf("sessions: running target of %s unreadable, deferring model to restart: %v", sess.ID, err)
		return false
	}
	if !haveSpec {
		log.Printf("sessions: running target spec of %s missing, deferring model to restart", sess.ID)
		return false
	}
	if specSDK != sess.SDKName() || specAccount != sess.LLMAccount {
		return false
	}
	if sess.LLMAccount == "" {
		return true
	}
	switch sess.SDKName() {
	case store.SDKOpenCode, store.SDKCodex:
		return false
	case store.SDKClaude:
		return !s.isThirdPartyLLMAccount(sess.ID, sess.LLMAccount)
	default:
		return true
	}
}

func (s *Server) isThirdPartyLLMAccount(sessionID, name string) bool {
	if s.llm == nil {
		log.Printf("sessions: llm proxy unavailable on %s for account %q, deferring model to restart", sessionID, name)
		return true
	}
	acct, ok, err := s.llm.AccountByName(name)
	if err != nil {
		log.Printf("sessions: llm account %q unreadable on %s, deferring model to restart: %v", name, sessionID, err)
		return true
	}
	if !ok {
		log.Printf("sessions: llm account %q missing on %s, deferring model to restart", name, sessionID)
		return true
	}
	return acct.Kind == "openai" || (acct.ManualOnly && acct.Kind != "claude")
}

// restartRunnerSession is "Restart now": the session starts again on its
// row as it is, so a model just set takes effect.
func (s *Server) restartRunnerSession(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	if s.agentWakeRefused(w, r.PathValue("id")) {
		return
	}
	if err := s.runners.Restart(r.PathValue("id")); err != nil {
		writeRunnerError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"restarting": r.PathValue("id")})
}

// actedRunnerSession: POST /v1/sessions/{id}/acted. A human dealt with what
// the session was waiting to show them, so its claim (done, needs input) is
// retired everywhere. It is a runner session's only "seen": no lens looking
// at its workspace's terminal has seen it (manager.MarkActed).
func (s *Server) actedRunnerSession(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	sess, err := s.runnerRows.RunnerSession(r.PathValue("id"))
	if sess == nil {
		writeRunnerError(w, orNoRunner(err))
		return
	}
	s.mgr.MarkActed(sess.WorkspaceID, sess.PaneID)
	w.WriteHeader(http.StatusNoContent)
}
