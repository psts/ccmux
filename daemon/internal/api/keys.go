package api

// The page's routes for the API keys sessions may use (internal/keys has
// the rules). A key belongs to its level (a repo, a window, everywhere) and
// to nobody: whoever may call these manages them all. No answer, error or
// log line here ever carries a value; a session gets them on its pane's own
// route (keys_pane.go), and a person one at a time after a passkey
// (passkeys.go).
//
//	GET    /v1/workspaces/{id}/keys       {scopes, keys}: the repo's, its window's and the ones everywhere
//	POST   /v1/workspaces/{id}/keys       {name, note, value, ask} -> {key}, on the repo
//	GET    /v1/workspaces/{id}/keys/uses  {uses}: what was done with any of them, newest first
//	...    /v1/windows/{id}/keys          the same for a window: its own and the ones everywhere
//	...    /v1/keys                       the same for the ones everywhere
//	PATCH  /v1/keys/{id}                  {note?, value?, ask?} -> {key}
//	DELETE /v1/keys/{id}
//
// scopes are the levels of the answer, closest first, and a key with
// replacedBy is not used there: that closer level has one of its name.
//
// A key with ask is handed out only after a person allowed it (keyasks.go).
// Switching that off, or replacing such a key's value, takes a person with
// their passkey (notUnlocked): a session that holds the API token could
// otherwise do it and then use the key.
//
// The keys are this daemon's own and never proxied. From this machine the
// API token lets a caller in (localgate.go: these are on no open list). From
// another device it takes a login the tailnet vouches for, which the use
// log keeps.

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/todos"
)

// keyring is what the key routes work with: the keys, and the names of the
// repos they are on (a repo's main folder, as for its to-do list).
type keyring struct {
	book     *keys.Book
	repos    *todos.Keys
	answered bell // rung when an ask may have an answer (keyasks.go)
}

// SetKeys turns the keys on.
func (s *Server) SetKeys(st keys.Store) {
	s.keys = &keyring{book: &keys.Book{Store: st}, repos: &todos.Keys{}}
}

func (s *Server) keyRoutes(mux *http.ServeMux) {
	for path, scopes := range map[string]scopesOf{
		"/v1/workspaces/{id}/keys": s.workspaceKeyScopes,
		"/v1/windows/{id}/keys":    s.windowKeyScopes,
		"/v1/keys":                 func(*http.Request) ([]store.KeyScope, error) { return keys.Scopes("", ""), nil },
	} {
		mux.HandleFunc("GET "+path, s.keyRoute(scopes, s.listKeys))
		mux.HandleFunc("POST "+path, s.keyRoute(scopes, s.addKey))
		mux.HandleFunc("GET "+path+"/uses", s.keyRoute(scopes, s.listKeyUses))
	}
	mux.HandleFunc("PATCH /v1/keys/{id}", s.keyRoute(nil, s.changeKey))
	mux.HandleFunc("DELETE /v1/keys/{id}", s.keyRoute(nil, s.deleteKey))
	mux.HandleFunc("POST /v1/panes/{id}/keys", s.paneKeys)
	mux.HandleFunc("GET /v1/key-asks", s.keyRoute(nil, s.listKeyAsks))
	mux.HandleFunc("POST /v1/key-asks/{id}", s.personRoute(s.answerKeyAsk))
}

// scopesOf is the levels a request is about, closest first.
type scopesOf func(*http.Request) ([]store.KeyScope, error)

// keyCall is one request that may go on: its levels and who sent it.
type keyCall struct {
	scopes []store.KeyScope
	who    string
}

// keyRoute lets a caller who may manage keys through to do, and answers
// what do returns.
func (s *Server) keyRoute(scopes scopesOf, do func(*http.Request, keyCall) (int, any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.keysReady(w) {
			return
		}
		who, ok := s.keyPerson(r)
		if !ok {
			writeError(w, http.StatusForbidden, "only someone the tailnet knows may manage keys")
			return
		}
		call := keyCall{who: who}
		var err error
		if scopes != nil {
			call.scopes, err = scopes(r)
		}
		if err != nil {
			writeKeyError(w, err)
			return
		}
		status, body, err := do(r, call)
		if err != nil {
			writePasskeyError(w, err) // a change may want a passkey
			return
		}
		writeJSON(w, status, body)
	}
}

func (s *Server) keysReady(w http.ResponseWriter) bool {
	if s.keys == nil {
		writeError(w, http.StatusServiceUnavailable, "keys are not available on this daemon")
	}
	return s.keys != nil
}

// thisMachine is who the use log names for a caller on the daemon's own
// machine: it holds the API token, which says nothing of who it is, and the
// tailnet's word for this host's own address is not a person's either.
const thisMachine = "this machine"

// keyPerson is who manages keys with this request, and whether they may:
// anyone the tailnet vouches for, and a caller on this machine, which the
// gate has asked for the API token.
func (s *Server) keyPerson(r *http.Request) (string, bool) {
	if s.own.local(r.RemoteAddr) {
		return thisMachine, true
	}
	id := s.resolveIdentity(r)
	return id.Login, id.Verified
}

// errUnreadable is a level that could not be worked out. It refuses the
// whole request: going on with the wider levels alone would hand out or
// list another key of the same name.
type errUnreadable struct{ why error }

func (e errUnreadable) Error() string {
	return "which keys belong here could not be read, try again: " + e.why.Error()
}

func writeKeyError(w http.ResponseWriter, err error) {
	var p *keys.Problem
	var unreadable errUnreadable
	switch {
	case errors.As(err, &p):
		writeError(w, map[int]int{keys.Invalid: http.StatusBadRequest, keys.Missing: http.StatusNotFound, keys.Conflict: http.StatusConflict, keys.Denied: http.StatusForbidden, keys.NeedsTouch: http.StatusForbidden}[p.Kind], p.Msg)
	case errors.As(err, &unreadable):
		writeError(w, http.StatusServiceUnavailable, unreadable.Error())
	default:
		log.Printf("keys: %v", err)
		writeError(w, http.StatusInternalServerError, "the keys could not be read or saved: "+err.Error())
	}
}

func missing(msg string) error { return &keys.Problem{Kind: keys.Missing, Msg: msg} }

// workspaceKeyScopes is a repo row's levels. A role agent's home is no
// repo: it uses its window's keys, which are on the window.
func (s *Server) workspaceKeyScopes(r *http.Request) ([]store.KeyScope, error) {
	ws := s.mgr.Workspace(r.PathValue("id"))
	if ws == nil {
		return nil, missing("unknown workspace " + r.PathValue("id"))
	}
	if ws.Agent != "" {
		return nil, &keys.Problem{Kind: keys.Invalid, Msg: "an agent has no keys of its own: it uses its window's and the ones for everywhere"}
	}
	return s.scopesOfWorkspace(ws)
}

// scopesOfWorkspace is what a session in ws reads, closest first: its
// repo's (by the main folder, so a worktree reads its repo's), its
// window's, and the ones everywhere. A role agent has no repo.
func (s *Server) scopesOfWorkspace(ws *model.Workspace) ([]store.KeyScope, error) {
	window, err := s.mgr.WindowOfWorkspace(ws.ID)
	if err != nil {
		return nil, errUnreadable{err}
	}
	if ws.Agent != "" {
		return keys.Scopes("", window), nil
	}
	repo, err := s.keys.repos.Of(ws.RepoPath)
	if err != nil {
		return nil, errUnreadable{err}
	}
	if repo == "" {
		return nil, errUnreadable{errors.New(ws.Name + " has no folder")}
	}
	return keys.Scopes(repo, window), nil
}

func (s *Server) windowKeyScopes(r *http.Request) ([]store.KeyScope, error) {
	win, status, msg := s.windowByID(r.PathValue("id"))
	switch {
	case status == http.StatusNotFound:
		return nil, missing(msg)
	case msg != "":
		return nil, errUnreadable{errors.New(msg)}
	}
	return keys.Scopes("", win.ID), nil
}

func (s *Server) listKeys(_ *http.Request, c keyCall) (int, any, error) {
	list, err := s.keys.book.List(c.scopes)
	return http.StatusOK, map[string]any{"scopes": c.scopes, "keys": list}, err
}

func (s *Server) listKeyUses(_ *http.Request, c keyCall) (int, any, error) {
	uses, err := s.keys.book.Uses(c.scopes)
	return http.StatusOK, map[string]any{"uses": uses}, err
}

// addKey puts a new key on the closest of the request's levels: the one
// its path names.
func (s *Server) addKey(r *http.Request, c keyCall) (int, any, error) {
	var in struct {
		Name, Note, Value string
		Ask               bool
	}
	if err := readKeyBody(r, &in); err != nil {
		return 0, nil, err
	}
	k, err := s.keys.book.Add(store.Key{KeyScope: c.scopes[0], Name: in.Name, Note: in.Note, Ask: in.Ask}, store.Secret(in.Value), c.who)
	return http.StatusCreated, map[string]any{"key": k}, err
}

func (s *Server) changeKey(r *http.Request, c keyCall) (int, any, error) {
	var in struct {
		Note, Value *string
		Ask         *bool
	}
	id, err := keyID(r)
	if err != nil {
		return 0, nil, err
	}
	if err := readKeyBody(r, &in); err != nil {
		return 0, nil, err
	}
	locked := s.notUnlocked(r)
	k, err := s.keys.book.Change(id, store.KeyChange{Note: in.Note, Value: (*store.Secret)(in.Value), Ask: in.Ask, Unlocked: locked == nil}, c.who)
	var p *keys.Problem
	if errors.As(err, &p) && p.Kind == keys.NeedsTouch {
		return 0, nil, touchWanted(p, locked)
	}
	s.keyAsksChanged() // the key's open asks ended with the change
	return http.StatusOK, map[string]any{"key": k}, err
}

// touchWanted says what a change needs and what it lacks: the page asks for
// a touch when that is all.
func touchWanted(p *keys.Problem, lacks error) error {
	var no *refused
	if errors.As(lacks, &no) {
		return &refused{no.status, no.code, p.Msg + " (" + no.msg + ")"}
	}
	return lacks
}

func (s *Server) deleteKey(r *http.Request, c keyCall) (int, any, error) {
	id, err := keyID(r)
	if err != nil {
		return 0, nil, err
	}
	err = s.keys.book.Delete(id, c.who)
	s.keyAsksChanged()
	return http.StatusOK, map[string]any{"deleted": id}, err
}

func keyID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, missing("no such key")
	}
	return id, nil
}

// maxKeyBody is the most a request about keys may send: a value or a
// command, with room to spare.
const maxKeyBody = 1 << 20

// readKeyBody reads a request's JSON. What the parser says of a broken one
// is not passed on: it may quote what was sent.
func readKeyBody(r *http.Request, into any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxKeyBody)).Decode(into); err != nil {
		return &keys.Problem{Kind: keys.Invalid, Msg: "the request is not the JSON this route takes, or is over 1 MB"}
	}
	return nil
}
