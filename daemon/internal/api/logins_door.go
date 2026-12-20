package api

// A session's browser for a saved login: the MCP server its runner adds as
// login-<name> is this route, which passes every call on to the login's
// door in chrome-pool.
//
//	GET, POST, DELETE /v1/panes/{id}/logins/{login}/mcp
//
// The session never holds chrome-pool's key: it shows its pane's own token,
// and this daemon adds the key. Every single request is judged again: the
// pane is still there, the login is still the one its name stands for on
// the pane's levels, and the session holds it (so it went through `login
// use`, with a person's yes where the login asks for one). A login that was
// deleted, moved out of reach, or released is refused from the next call
// on.
//
// Only the door's own headers go either way (logins.Pool.Pass), and a body
// is streamed, never read here: an answer may be an event stream that
// stays open.

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/store"
)

// maxDoorBody is the most one call to a door may send.
const maxDoorBody = 16 << 20

// doorMethods is what an MCP client calls a door with; the route is there
// for these only.
var doorMethods = map[string]bool{http.MethodGet: true, http.MethodPost: true, http.MethodDelete: true}

func (s *Server) loginDoor(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !requireLoopback(w, r) || !s.peersEnabled(w) || !s.keysReady(w) || !s.loginsReady(w) {
		return
	}
	paneID := r.PathValue("id")
	if tok := bearerToken(r); tok == "" || !s.peersSvc.AuthorizePane(paneID, tok) {
		writeError(w, http.StatusUnauthorized, "pane token required")
		return
	}
	l, err := s.doorLogin(paneID, r.PathValue("login"))
	if err != nil {
		writeKeyError(w, err)
		return
	}
	res, err := s.logins.pool.Pass(r.Context(), l.ID, paneID, r.Method, r.Header, http.MaxBytesReader(w, r.Body, maxDoorBody))
	if err != nil {
		writeError(w, http.StatusBadGateway, "the login's browser did not answer: "+err.Error())
		return
	}
	defer res.Body.Close()
	owner := tabOwner{paneID, l.ID}
	if r.Method == http.MethodDelete {
		s.logins.forgetTab(owner, r.Header.Get(logins.SessionHeader))
	} else {
		s.logins.sawTab(owner, tabOf(r, res))
	}
	logins.AnswerHeaders(w.Header(), res.Header)
	w.WriteHeader(res.StatusCode)
	stream(w, res.Body)
}

// tabOf is the MCP session of a call chrome-pool took: the one its answer
// names (a new one), else the one the call came with. The second is how a
// daemon that restarted learns again which tabs its sessions have, since
// chrome-pool names a session only when it makes it. A call it refused
// tells nothing: the session it named may not be there.
func tabOf(r *http.Request, res *http.Response) string {
	if made := res.Header.Get(logins.SessionHeader); made != "" {
		return made
	}
	if res.StatusCode >= http.StatusBadRequest {
		return ""
	}
	return r.Header.Get(logins.SessionHeader)
}

// doorLogin is the login a pane's session may reach through its door, or
// the refusal. It says nothing of a login the session has no claim to: one
// that is not there and one that is another level's read the same.
func (s *Server) doorLogin(paneID, loginID string) (*store.Login, error) {
	gone := &keys.Problem{Kind: keys.Missing, Msg: "this session has no such login any more. Call login list to see what it has."}
	ws := s.mgr.Workspace(s.mgr.WorkspaceForPane(paneID))
	if ws == nil {
		return nil, &keys.Problem{Kind: keys.Missing, Msg: "this session has ended"}
	}
	scopes, err := s.scopesOfWorkspace(ws)
	if err != nil {
		return nil, err
	}
	usable, err := s.logins.book.Usable(scopes)
	if err != nil {
		return nil, err
	}
	for _, l := range usable {
		if l.ID != loginID {
			continue
		}
		held, err := s.logins.book.Store.LoginHeld(paneID, l.ID)
		if err != nil {
			return nil, err
		}
		if !held {
			return nil, &keys.Problem{Kind: keys.Denied, Msg: "this session is not using " + l.Name + ": call login use " + l.Name + " first"}
		}
		return &l, nil
	}
	return nil, gone
}

// stream copies an answer to the caller as it comes, each piece sent on at
// once: an event stream must not wait in a buffer. It ends when either
// side does.
func stream(w http.ResponseWriter, from io.Reader) {
	flush := func() {}
	if f, ok := w.(http.Flusher); ok {
		flush = f.Flush
	}
	flush()
	buf := make([]byte, 32<<10)
	for {
		n, err := from.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			flush()
		}
		if err != nil {
			return
		}
	}
}

// sawTab keeps the MCP session of a call: chrome-pool has a tab for it,
// which ccmux closes when the session gives the login back.
func (d *loginDesk) sawTab(o tabOwner, session string) {
	if session == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.tabs[o] == nil {
		d.tabs[o] = map[string]bool{}
	}
	d.tabs[o][session] = true
}

func (d *loginDesk) forgetTab(o tabOwner, session string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.tabs[o], session)
}

// forgetTabs takes a session's tabs of a login out of memory and answers
// which they were.
func (d *loginDesk) forgetTabs(o tabOwner) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.tabs[o]))
	for session := range d.tabs[o] {
		out = append(out, session)
	}
	delete(d.tabs, o)
	return out
}

// closeTabs has chrome-pool close the tabs a session had open on a login.
// Claude Code does not say when it drops a server, so nothing else would
// until chrome-pool's own idle time is up. A tab that could not be closed
// is logged: the session's hold is gone either way.
func (s *Server) closeTabs(ctx context.Context, o tabOwner) {
	for _, session := range s.logins.forgetTabs(o) {
		if err := s.logins.pool.EndSession(ctx, o.login, o.pane, session); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("logins: a tab of %s was not closed, chrome-pool closes it when it has been idle: %v", o.login, err)
		}
	}
}
