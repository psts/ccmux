package api

// A session's own way to its saved logins: the `login` tool of the peers
// shim calls it with the session's pane token, and so does the session's
// runner when it starts, to learn which logins it holds.
//
//	POST /v1/panes/{id}/logins {action, name, why, wait}
//
//	list     {logins: [{name, site, level, ask, state, inUse}], off}
//	use      {ready: true, message} once the session has the browser, else
//	         {waiting: the card's number, message}: a person was asked, and
//	         the caller asks again
//	release  {message}
//	mine     {logins: [{name, id}]}: what the pane's session holds, for its runner
//
// No answer holds a password or chrome-pool's key: a session only ever gets
// tools, through this daemon (logins_door.go).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"time"

	"ccmux.dev/ccmuxd/internal/buscontext"
	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
)

// paneLoginsAsk is what a session asks for. Wait is how long, in
// milliseconds, the answer may be held back while a person has not
// answered.
type paneLoginsAsk struct {
	Action, Name, Why string
	Wait              int64
}

// paneLogin is a login as its session reads about it.
type paneLogin struct {
	Name  string `json:"name"`
	Site  string `json:"site"`
	Level string `json:"level"`
	Ask   bool   `json:"ask,omitempty"` // a person allows each session's use
	State string `json:"state"`
	InUse bool   `json:"inUse,omitempty"` // this session has its browser
}

// paneLogins is the route above.
func (s *Server) paneLogins(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	paneID := r.PathValue("id")
	ws := s.paneOfLoginCall(w, r, paneID)
	if ws == nil {
		return
	}
	var in paneLoginsAsk
	if err := readKeyBody(r, &in); err != nil {
		writeKeyError(w, err)
		return
	}
	act, ok := paneLoginActions[in.Action]
	if !ok {
		writeError(w, http.StatusBadRequest, "action must be one of list, use, release")
		return
	}
	body, err := act(s, r.Context(), ws, paneID, in)
	if err != nil {
		writeKeyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// paneOfLoginCall is the workspace of the pane a session's own call names,
// or nil when the call was refused and answered. The gate takes the API
// token too, and that is not enough here: the caller is on this machine and
// shows the pane's own token, whatever else it holds, and the pane must
// still be there.
func (s *Server) paneOfLoginCall(w http.ResponseWriter, r *http.Request, paneID string) *model.Workspace {
	if !requireLoopback(w, r) || !s.peersEnabled(w) || !s.keysReady(w) || !s.loginsReady(w) {
		return nil
	}
	if tok := bearerToken(r); tok == "" || !s.peersSvc.AuthorizePane(paneID, tok) {
		writeError(w, http.StatusUnauthorized, "pane token required (CCMUX_PANE_TOKEN in the session's environment)")
		return nil
	}
	ws := s.mgr.Workspace(s.mgr.WorkspaceForPane(paneID))
	if ws == nil {
		writeError(w, http.StatusNotFound, "this session has ended, or is not one of this daemon's: only a running ccmux session has logins")
	}
	return ws
}

// What each action of the tool does, by its name.
var paneLoginActions = map[string]func(*Server, context.Context, *model.Workspace, string, paneLoginsAsk) (any, error){
	"list":    (*Server).paneLoginList,
	"use":     (*Server).useLoginOrWait,
	"release": (*Server).paneLoginRelease,
	"mine":    (*Server).paneLoginMine,
}

func (s *Server) paneLoginList(_ context.Context, ws *model.Workspace, paneID string, _ paneLoginsAsk) (any, error) {
	scopes, err := s.scopesOfWorkspace(ws)
	if err != nil {
		return nil, err
	}
	usable, err := s.logins.book.Usable(scopes)
	if err != nil {
		return nil, err
	}
	held, err := s.heldBy(paneID)
	if err != nil {
		return nil, err
	}
	out := make([]paneLogin, 0, len(usable))
	for _, l := range usable {
		out = append(out, paneLogin{Name: l.Name, Site: siteOfAddress(l.Address), Level: l.Scope, Ask: l.Ask, State: l.State, InUse: held[l.ID]})
	}
	return map[string]any{"logins": out, "off": s.loginsOff()}, nil
}

// siteOfAddress is the host a login is for: what a session is told of
// where it goes.
func siteOfAddress(addr string) string {
	if u, err := url.Parse(addr); err == nil && u.Host != "" {
		return u.Host
	}
	return addr
}

// heldBy is the ids of the logins a pane's session holds.
func (s *Server) heldBy(paneID string) (map[string]bool, error) {
	holds, err := s.logins.book.Store.LoginHolds(paneID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(holds))
	for _, h := range holds {
		out[h.LoginID] = true
	}
	return out, nil
}

// paneLoginMine is what a pane's session holds and may still use: its
// runner adds a browser server for each when it starts.
func (s *Server) paneLoginMine(_ context.Context, ws *model.Workspace, paneID string, _ paneLoginsAsk) (any, error) {
	list, err := s.loginServers(ws, paneID)
	return map[string]any{"logins": list}, err
}

// loginServers is the logins a pane's session holds that are still the
// ones its names stand for: a login that was deleted, moved out of reach
// or replaced by a closer one is left out, and its hold stays for the
// proxy to refuse.
func (s *Server) loginServers(ws *model.Workspace, paneID string) ([]runner.LoginServer, error) {
	scopes, err := s.scopesOfWorkspace(ws)
	if err != nil {
		return nil, err
	}
	usable, err := s.logins.book.Usable(scopes)
	if err != nil {
		return nil, err
	}
	held, err := s.heldBy(paneID)
	if err != nil {
		return nil, err
	}
	out := []runner.LoginServer{}
	for _, l := range usable {
		if held[l.ID] {
			out = append(out, runner.LoginServer{Name: l.Name, ID: l.ID})
		}
	}
	return out, nil
}

// loginCaller is the session in a pane, as the use log names it. Only a
// session on the thread page can be given a browser: a terminal's Claude
// has no runner to add one to.
func (s *Server) loginCaller(ws *model.Workspace, paneID string) (logins.Caller, error) {
	info, ok := s.mgr.RunnerPane(paneID)
	if !ok {
		return logins.Caller{}, &keys.Problem{Kind: keys.Invalid, Msg: "saved logins work in a ccmux session on the thread page only: this one runs in a terminal"}
	}
	return logins.Caller{Who: s.sessionSaid(ws, paneID), WorkspaceID: ws.ID, PaneID: paneID, SessionID: info.SessionID}, nil
}

func (s *Server) paneLoginRelease(ctx context.Context, ws *model.Workspace, paneID string, in paneLoginsAsk) (any, error) {
	c, err := s.loginCaller(ws, paneID)
	if err != nil {
		return nil, err
	}
	scopes, err := s.scopesOfWorkspace(ws)
	if err != nil {
		return nil, err
	}
	l, err := s.logins.book.Find(scopes, in.Name)
	if err != nil {
		return nil, err
	}
	released, err := s.logins.book.Release(*l, c)
	if err != nil {
		return nil, err
	}
	if !released {
		return map[string]any{"message": "This session was not using " + l.Name + "."}, nil
	}
	s.closeTabs(ctx, tabOwner{paneID, l.ID})
	how := s.tellRunnerItsLogins(paneID)
	return map[string]any{"message": "Released " + l.Name + ": its tab is closed and its tools are gone." + how}, nil
}

// tellRunnerItsLogins has a pane's session take the browser servers of the
// logins it holds now, and answers what the session should know of how
// that went, "" when its tools changed at once or it is not running (it
// reads what it holds when it next starts). A Claude session takes them
// live (runner.SetLogins); any other, and one that could not be handed
// them, gets them at its next start, so it is restarted once its turn is
// over.
func (s *Server) tellRunnerItsLogins(paneID string) string {
	info, ok := s.mgr.RunnerPane(paneID)
	ws := s.mgr.Workspace(s.mgr.WorkspaceForPane(paneID))
	if !ok || ws == nil || info.Asleep || s.runners == nil || s.runnerRows == nil {
		return ""
	}
	err := s.loginsLive(ws, paneID, info.SessionID)
	if err == nil {
		return ""
	}
	if !errors.Is(err, errNotLive) {
		log.Printf("logins: %s did not take its logins live, so it restarts between turns: %v", info.SessionID, err)
	}
	if err := s.runners.RestartBetweenTurns(info.SessionID); err != nil {
		log.Printf("logins: %s could not be set to restart: %v", info.SessionID, err)
		return " This session could not be restarted to change its tools: restart it from its page."
	}
	return " This session takes new tools only when it starts: ccmux restarts it on the same conversation when this turn has ended, and the change is there after that."
}

// errNotLive is a session whose runner takes its logins only at its start.
var errNotLive = errors.New("this session's runner takes logins at its start")

// loginsLive hands a running Claude session's runner the logins it holds
// now. Any error means the runner does not have them: a session on another
// SDK (errNotLive), a row that could not be read, a runner that did not
// answer or refused.
func (s *Server) loginsLive(ws *model.Workspace, paneID, sessionID string) error {
	sess, err := s.runnerRows.RunnerSession(sessionID)
	if err != nil {
		return fmt.Errorf("its row could not be read: %w", err)
	}
	if sess == nil {
		return errors.New("it has no row")
	}
	if store.NormalizeSDK(sess.SDK) != store.SDKClaude || s.doors.Dial == nil {
		return errNotLive
	}
	list, err := s.loginServers(ws, paneID)
	if err != nil {
		return err
	}
	return s.setRunnerLogins(sessionID, list)
}

// setRunnerLogins hands a running Claude session's runner the logins it
// holds. A server the runner could not connect is an error in its words.
func (s *Server) setRunnerLogins(sessionID string, list []runner.LoginServer) error {
	ctx, cancel := context.WithTimeout(context.Background(), runnerActionWithin)
	defer cancel()
	got, err := s.doors.Dial(sessionID).SetLogins(ctx, list)
	if err != nil {
		return err
	}
	for name, why := range got.Errors {
		return fmt.Errorf("the browser server %s did not connect: %s", name, why)
	}
	return nil
}

// loginsToTell is the names of the logins a pane's session is told of at
// its start: none on a daemon whose logins are off, where the tool would
// only refuse. Logins that cannot be read are left out and logged: the
// rest of what the session is told must not fail with them.
func (s *Server) loginsToTell(ws *model.Workspace, paneID string) []buscontext.Login {
	if s.logins == nil || s.keys == nil || s.logins.pool.Ready() != nil {
		return nil
	}
	if _, ok := s.mgr.RunnerPane(paneID); !ok {
		return nil // a terminal's session cannot be given a browser
	}
	scopes, err := s.scopesOfWorkspace(ws)
	var usable []store.Login
	if err == nil {
		usable, err = s.logins.book.Usable(scopes)
	}
	if err != nil {
		log.Printf("logins: %s is not told of its logins: %v", ws.Name, err)
		return nil
	}
	out := make([]buscontext.Login, 0, len(usable))
	for _, l := range usable {
		out = append(out, buscontext.Login{Name: l.Name, Site: siteOfAddress(l.Address), Ask: l.Ask})
	}
	return out
}

// maxLoginHold is the longest one request waits for a person. The work
// before it (asking chrome-pool, logging in again) has its own limits.
const maxLoginHold = 60 * time.Second

// useLoginOrWait is useLogin, held back for as long as the request allows
// while a person has not answered: a card of the login's, or the ask of
// the key that holds its password.
func (s *Server) useLoginOrWait(ctx context.Context, ws *model.Workspace, paneID string, in paneLoginsAsk) (any, error) {
	over := time.After(min(time.Duration(in.Wait)*time.Millisecond, maxLoginHold))
	for {
		// Before the look: an answer in between still rings.
		card, key := s.logins.answered.next(), s.keys.answered.next()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		body, err := s.useLogin(ctx, ws, paneID, in)
		waiting, owner := s.loginWaits(ws, err)
		if waiting == nil {
			return body, err
		}
		s.logins.wait(owner, +1)
		select {
		case <-card:
		case <-key:
		case <-ctx.Done():
		case <-over:
			s.logins.wait(owner, -1)
			return waiting, nil
		}
		s.logins.wait(owner, -1)
	}
}

// loginWaits is the answer to a request that waits for a person, nil when
// err is anything else. People are told of a card or an ask that this
// request made.
func (s *Server) loginWaits(ws *model.Workspace, err error) (map[string]any, tabOwner) {
	var card *logins.Waiting
	var key *keys.Waiting
	switch {
	case errors.As(err, &card):
		if card.New {
			s.tellOfLoginAsk(ws, card.Ask)
		}
		return map[string]any{"waiting": card.Ask.ID, "message": waitingForCard(card.Ask)}, tabOwner{card.Ask.PaneID, card.Ask.LoginID}
	case errors.As(err, &key):
		if key.New {
			s.tellOfAsk(ws, key.Ask)
		}
		return map[string]any{"waiting": key.Ask.ID, "message": "The login's password is in the key " + askedNames(key.Ask) +
			", which asks a person first. A card in this conversation asks them to allow it. Call login use with the same name again to go on waiting."}, tabOwner{}
	}
	return nil, tabOwner{}
}

// waitingForCard is what a session is told while a person has not answered
// a card.
func waitingForCard(a store.LoginAsk) string {
	what := "to log in on " + siteOfAddress(a.Address)
	if a.Kind == store.LoginAskUse {
		what = "whether this session may use " + a.Name
	}
	return "A card in this conversation asks a person " + what + ". Nobody has answered yet. Call login use with the same name again to go on waiting, or carry on with other work: you are told when they have."
}

// wait counts the requests of a session that wait for a card of a login,
// so a person's answer knows whether anyone hears it.
func (d *loginDesk) wait(o tabOwner, by int) {
	if o.pane == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.waiting[o] += by; d.waiting[o] <= 0 {
		delete(d.waiting, o)
	}
}

func (d *loginDesk) heard(o tabOwner) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.waiting[o] > 0
}
