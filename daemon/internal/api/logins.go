package api

// The page's routes for the saved site logins sessions may use
// (internal/logins has the rules). A login is one site, kept signed in by
// chrome-pool in a browser of its own; it belongs to its level (a repo, a
// window, everywhere) and to nobody, as a key does. Its password is a key:
// a login only names it, and no answer, error or log line here carries one.
//
//	GET    /v1/workspaces/{id}/logins       {scopes, logins, off}: the repo's, its window's and the ones everywhere
//	POST   /v1/workspaces/{id}/logins       {name, address, check, form, username, passwordKey, ask} -> {login, door}, on the repo
//	GET    /v1/workspaces/{id}/logins/uses  {uses}: what was done with any of them, newest first
//	...    /v1/windows/{id}/logins          the same for a window: its own and the ones everywhere
//	...    /v1/logins                       the same for the ones everywhere
//	PATCH  /v1/logins/{id}                  {address?, check?, form?, username?, passwordKey?, ask?} -> {login, door}
//	DELETE /v1/logins/{id}                  -> {deleted, door}
//	POST   /v1/logins/{id}/check            -> {login}: asks chrome-pool now whether it is signed in
//	POST   /v1/logins/{id}/detect           -> {login}: inspects open page in chrome-pool and saves signed-in selector
//	POST   /v1/logins/{id}/open             -> {screen, said}: shows the site's page on the server's screen, to log in again on
//
// off is why logins do not work on this daemon ("" when they do), and door
// why chrome-pool does not have a login as it is here ("" when it does): a
// login is saved either way, and sent again when a session next uses it.
//
// Who may call these is who may manage keys (keyRoute). A login with ask is
// handed to a session only after a person allowed it (loginasks.go);
// switching that off, or changing where such a login goes, takes a person
// with their passkey, as for a key.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/store"
)

// loginDesk is what the login routes work with: the logins, chrome-pool,
// and what is only in memory: who waits for a person, the tabs sessions
// have open, and the logging in again that runs now.
type loginDesk struct {
	book     *logins.Book
	pool     *logins.Pool
	answered bell // rung when a card may have an answer (loginasks.go)

	mu      sync.Mutex
	tabs    map[tabOwner]map[string]bool // the MCP sessions chrome-pool keeps a tab for
	flights map[string]*flight           // login id -> its logging in again (logins_use.go)
	waiting map[tabOwner]int             // how many requests of a pane wait for a card of a login
	leaving map[string]bool              // login id -> it is being deleted: chrome-pool is not told of it again
	checked time.Time                    // when every login in use was last asked for its state
}

// tabOwner is a session, by its pane, and a login it uses.
type tabOwner struct{ pane, login string }

// SetLogins turns the saved logins on. SetKeys comes first: a login's
// password is a key, and the same people manage both.
func (s *Server) SetLogins(st logins.Store, pool *logins.Pool) {
	s.logins = &loginDesk{book: &logins.Book{Store: st}, pool: pool,
		tabs: map[tabOwner]map[string]bool{}, flights: map[string]*flight{}, waiting: map[tabOwner]int{}, leaving: map[string]bool{}}
}

func (s *Server) loginRoutes(mux *http.ServeMux) {
	for path, scopes := range map[string]scopesOf{
		"/v1/workspaces/{id}/logins": s.workspaceKeyScopes,
		"/v1/windows/{id}/logins":    s.windowKeyScopes,
		"/v1/logins":                 func(*http.Request) ([]store.KeyScope, error) { return keys.Scopes("", ""), nil },
	} {
		mux.HandleFunc("GET "+path, s.loginRoute(scopes, s.listLogins))
		mux.HandleFunc("POST "+path, s.loginRoute(scopes, s.addLogin))
		mux.HandleFunc("GET "+path+"/uses", s.loginRoute(scopes, s.listLoginUses))
	}
	mux.HandleFunc("PATCH /v1/logins/{id}", s.loginRoute(nil, s.changeLogin))
	mux.HandleFunc("DELETE /v1/logins/{id}", s.loginRoute(nil, s.deleteLogin))
	mux.HandleFunc("POST /v1/logins/{id}/check", s.loginRoute(nil, s.checkLogin))
	mux.HandleFunc("POST /v1/logins/{id}/detect", s.loginRoute(nil, s.detectLogin))
	mux.HandleFunc("POST /v1/logins/{id}/open", s.loginRoute(nil, s.openLoginRoute))
	mux.HandleFunc("POST /v1/panes/{id}/logins", s.paneLogins)
	for method := range doorMethods {
		mux.HandleFunc(method+" /v1/panes/{id}/logins/{login}/mcp", s.loginDoor)
	}
	mux.HandleFunc("GET /v1/login-asks", s.loginRoute(nil, s.listLoginAsks))
	mux.HandleFunc("POST /v1/login-asks/{id}", s.loginPersonRoute(s.answerLoginAsk))
}

// loginRoute is keyRoute for a daemon that keeps logins.
func (s *Server) loginRoute(scopes scopesOf, do func(*http.Request, keyCall) (int, any, error)) http.HandlerFunc {
	route := s.keyRoute(scopes, do)
	return func(w http.ResponseWriter, r *http.Request) {
		if s.loginsReady(w) {
			route(w, r)
		}
	}
}

func (s *Server) loginsReady(w http.ResponseWriter) bool {
	if s.logins == nil {
		writeError(w, http.StatusServiceUnavailable, "saved logins are not available on this daemon")
	}
	return s.logins != nil
}

// loginsOff is why logins do not work here, "" when they do.
func (s *Server) loginsOff() string {
	if err := s.logins.pool.Ready(); err != nil {
		return err.Error()
	}
	return ""
}

func (s *Server) listLogins(_ *http.Request, c keyCall) (int, any, error) {
	list, err := s.logins.book.List(c.scopes)
	return http.StatusOK, map[string]any{"scopes": c.scopes, "logins": list, "off": s.loginsOff()}, err
}

func (s *Server) listLoginUses(_ *http.Request, c keyCall) (int, any, error) {
	uses, err := s.logins.book.Uses(c.scopes)
	return http.StatusOK, map[string]any{"uses": uses}, err
}

// loginBody is a login as the page sends it; nil is a part it leaves alone.
type loginBody struct {
	Name        string
	Address     *string
	Check       *store.LoginCheck
	Form        *store.LoginForm
	Username    *string
	PasswordKey *string
	Password    *store.Secret
	Ask         *bool
}

func (b loginBody) change(unlocked bool) store.LoginChange {
	return store.LoginChange{Address: b.Address, Check: b.Check, Form: b.Form, Username: b.Username, PasswordKey: b.PasswordKey, Ask: b.Ask, Unlocked: unlocked}
}

// addLogin puts a new login on the closest of the request's levels, the
// one its path names, and tells chrome-pool of it.
func (s *Server) addLogin(r *http.Request, c keyCall) (int, any, error) {
	var in loginBody
	if err := readKeyBody(r, &in); err != nil {
		return 0, nil, err
	}
	locked := s.notUnlocked(r)
	row := newLogin(c.scopes[0], in)
	key := newLoginKey(row, in, locked)
	if key != nil {
		row.PasswordKey = key.Name
	}
	l, err := s.logins.book.Add(row, key, c.who)
	if err != nil {
		return 0, nil, orTouch(err, locked)
	}
	if key != nil {
		s.keyAsksChanged() // a key that was there may have had open asks
	}
	door := s.sendLogin(r.Context(), l)
	note := s.maybeDetectForm(r.Context(), l, c.who, &door)
	out := map[string]any{"login": l, "door": door}
	if note != "" {
		out["detectNote"] = note
	}
	return http.StatusCreated, out, nil
}

// newLogin is a login out of what the page sent, on a level.
func newLogin(at store.KeyScope, in loginBody) store.Login {
	l := store.Login{KeyScope: at, Name: in.Name}
	set := func(to, from *string) {
		if from != nil {
			*to = *from
		}
	}
	set(&l.Address, in.Address)
	set(&l.Username, in.Username)
	set(&l.PasswordKey, in.PasswordKey)
	if in.Check != nil {
		l.Check = *in.Check
	}
	if in.Form != nil {
		l.Form = *in.Form
	}
	l.Ask = in.Ask != nil && *in.Ask
	return l
}

// sendLogin tells chrome-pool of a login as it is now, and answers why it
// could not, "" when it did. The row says whether chrome-pool has it
// (synced), so a login that was not sent is sent when it is next used.
func (s *Server) sendLogin(ctx context.Context, l *store.Login) string {
	if s.logins.isLeaving(l.ID) {
		// A status that was on its way when the login was deleted answers
		// "no such login": sending it again would bring its browser back.
		return "the login is being deleted"
	}
	if err := s.logins.pool.Put(ctx, *l); err != nil {
		log.Printf("logins: %s was not sent to chrome-pool: %v", l.Name, err)
		return err.Error()
	}
	if err := s.logins.book.Store.SetLoginSynced(l.ID, l.UpdatedAt); err != nil {
		log.Printf("logins: %s was sent to chrome-pool, and that could not be saved: %v", l.Name, err)
		return ""
	}
	l.Synced = true
	return ""
}

// changeLogin changes a login, and its key when a password was typed, in one
// step: a refusal leaves both as they were.
func (s *Server) changeLogin(r *http.Request, c keyCall) (int, any, error) {
	var in loginBody
	if err := readKeyBody(r, &in); err != nil {
		return 0, nil, err
	}
	old, err := s.logins.book.Get(r.PathValue("id"))
	if err != nil {
		return 0, nil, err
	}
	l, err := s.saveLoginChange(old, in, c.who, s.notUnlocked(r))
	if err != nil {
		return 0, nil, err
	}
	out := map[string]any{}
	door := s.sendLogin(r.Context(), l)
	if in.movesForm() {
		if note := s.maybeDetectForm(r.Context(), l, c.who, &door); note != "" {
			out["detectNote"] = note
		}
	}
	out["login"], out["door"] = l, door
	return http.StatusOK, out, nil
}

// saveLoginChange saves a change here and tells the pages of the cards that
// ended with it. locked is why no passkey touch counts, nil when one does.
func (s *Server) saveLoginChange(old *store.Login, in loginBody, who string, locked error) (*store.Login, error) {
	key, err := s.changedLoginKey(old, in, locked)
	if err != nil {
		return nil, err
	}
	if key != nil && key.Value != nil {
		in.PasswordKey = nil
		if old.PasswordKey != key.Name {
			in.PasswordKey = &key.Name
		}
	}
	ch := in.change(locked == nil)
	ch.KeepAsks = ch == store.LoginChange{Unlocked: ch.Unlocked} // a new password and nothing else
	ch.Key = key
	l, err := s.logins.book.Change(old.ID, ch, who)
	if err != nil {
		return nil, orTouch(err, locked)
	}
	if key != nil {
		s.keyAsksChanged()
	}
	s.loginAsksChanged()
	return l, nil
}

// deleteLogin removes a login here and its browser profile in chrome-pool.
// The profile goes first: a login deleted here whose profile stayed would
// be a signed-in browser nothing in ccmux names any more. Where chrome-pool
// cannot be reached at all (no key), the login goes and door says that its
// profile, if it had one, is still there.
func (s *Server) deleteLogin(r *http.Request, c keyCall) (int, any, error) {
	l, err := s.logins.book.Get(r.PathValue("id"))
	if err != nil {
		return 0, nil, err
	}
	door := ""
	var off *logins.Off
	s.logins.leave(l.ID, true)
	defer s.logins.leave(l.ID, false) // kept, or gone with its row
	if err := s.logins.pool.Delete(r.Context(), l.ID); errors.As(err, &off) {
		door = off.Why + ". So its browser profile, if chrome-pool had one, was not removed."
	} else if err != nil {
		return 0, nil, &keys.Problem{Kind: keys.Conflict, Msg: "chrome-pool could not remove the login's browser, so the login was kept: " + err.Error()}
	}
	holders, err := s.logins.book.Store.LoginHolds("")
	if err != nil {
		return 0, nil, err
	}
	if _, err := s.logins.book.Delete(l.ID, c.who); err != nil {
		return 0, nil, err
	}
	for _, h := range holders {
		if h.LoginID == l.ID {
			s.logins.forgetTabs(tabOwner{h.PaneID, l.ID})
			s.tellRunnerItsLogins(h.PaneID)
		}
	}
	s.loginAsksChanged()
	return http.StatusOK, map[string]any{"deleted": l.ID, "door": door}, nil
}

// leave marks a login as being deleted, or takes the mark off.
func (d *loginDesk) leave(id string, yes bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if yes {
		d.leaving[id] = true
	} else {
		delete(d.leaving, id)
	}
}

func (d *loginDesk) isLeaving(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.leaving[id]
}

// checkLogin asks chrome-pool now whether a login is signed in, and keeps
// the answer. When no signed-in selector is set yet, it runs auto-detection.
func (s *Server) checkLogin(r *http.Request, c keyCall) (int, any, error) {
	l, err := s.logins.book.Get(r.PathValue("id"))
	if err != nil {
		return 0, nil, err
	}
	if l.Check.SignedInSelector == "" {
		updated, _, err := s.detectSignedIn(r.Context(), l, c.who, s.notUnlocked(r))
		if err != nil {
			return 0, nil, err
		}
		return http.StatusOK, map[string]any{"login": updated}, nil
	}
	st, err := s.loginStatus(r.Context(), l)
	if err != nil {
		return 0, nil, err
	}
	l.State, l.LastingCookie, l.LastChecked = st.State, st.LastingCookie, time.Now().UnixMilli()
	return http.StatusOK, map[string]any{"login": l}, nil
}

// openLoginRoute is a person's "Log in" / "Log in again": the site's page
// opens in the login's browser on the server's screen, where they log in
// over VNC. The answer says where that screen is (screen, "" when
// chrome-pool does not say) and what to do.
func (s *Server) openLoginRoute(r *http.Request, c keyCall) (int, any, error) {
	l, err := s.logins.book.Get(r.PathValue("id"))
	if err != nil {
		return 0, nil, err
	}
	o, err := s.openLogin(r.Context(), l, c.who, "from the Logins page")
	if err != nil {
		return 0, nil, err
	}
	said := openedText(l, o) + " Log in there, then press I've signed in."
	return http.StatusOK, map[string]any{"screen": o.Screen, "said": said}, nil
}

// loginStatus asks chrome-pool whether a login is signed in and keeps the
// answer. A login chrome-pool does not have as it is here is sent first,
// and one it has forgotten is sent and asked for once more. A chrome-pool
// that cannot be asked is a Problem in its words.
func (s *Server) loginStatus(ctx context.Context, l *store.Login) (logins.Status, error) {
	if !l.Synced {
		if why := s.sendLogin(ctx, l); why != "" {
			return logins.Status{}, poolProblem(errors.New(why))
		}
	}
	st, err := s.logins.pool.Status(ctx, l.ID)
	if logins.NotFound(err) {
		if why := s.sendLogin(ctx, l); why != "" {
			return logins.Status{}, poolProblem(errors.New(why))
		}
		st, err = s.logins.pool.Status(ctx, l.ID)
	}
	if err != nil {
		return st, poolProblem(err)
	}
	if err := s.logins.book.Checked(l.ID, st); err != nil {
		log.Printf("logins: the state of %s could not be saved: %v", l.Name, err)
	}
	return st, nil
}

// poolProblem is a chrome-pool that could not do what was asked, as a
// refusal in words for whoever asked: nothing here is this daemon's fault,
// and the caller can do nothing with a 500.
func poolProblem(err error) error {
	return &keys.Problem{Kind: keys.Conflict, Msg: "the browser for saved logins (chrome-pool) could not do that: " + err.Error()}
}
