package api

// What `login use NAME` does for a session.
//
//  1. The name is the session's closest login of that name.
//  2. A login marked "Ask me first" wants a person's yes for this session
//     before anything else is done for it (a card, loginasks.go).
//  3. chrome-pool is asked whether someone is signed in. If not, and the
//     login names a key for its password, ccmux has chrome-pool fill the
//     site's form with it: one such logging in at a time per login, and a
//     second session that comes meanwhile waits for the first one's result.
//     The key is read as a session reads one (keys.Book.Use), so the use
//     log has it and a key marked "Ask me first" asks its person.
//  4. Still not signed in (or nobody can tell): a card asks a person to log
//     in on the server's screen.
//  5. Signed in: the session holds the login, and its runner adds the
//     browser's tools.
//
// The password goes from the keys to chrome-pool in one call's body. It is
// in no answer, log line or use row, and no session ever holds it.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// loginUse is one request to use a login, as its steps pass it on.
type loginUse struct {
	ws     *model.Workspace
	scopes []store.KeyScope
	c      logins.Caller
	l      *store.Login
	why    string
}

// useLogin is the steps above. A person who has not answered yet is a
// *logins.Waiting or a *keys.Waiting.
func (s *Server) useLogin(ctx context.Context, ws *model.Workspace, paneID string, in paneLoginsAsk) (any, error) {
	u, err := s.loginUseOf(ws, paneID, in)
	if err != nil {
		return nil, err
	}
	held, err := s.logins.book.Store.LoginHeld(paneID, u.l.ID)
	if err != nil {
		return nil, err
	}
	if u.l.Ask && !held {
		if err := s.logins.book.Ask(*u.l, store.LoginAskUse, u.c, u.why); err != nil {
			return nil, err
		}
	}
	st, trouble, err := s.signIn(ctx, u)
	if err != nil {
		return nil, err
	}
	if !st.SignedIn() {
		return nil, s.askToLogIn(u, trouble)
	}
	if err := s.logins.book.Hold(*u.l, u.c, u.why); err != nil {
		return nil, err
	}
	s.loginAsksChanged() // a yes was used up
	how := s.tellRunnerItsLogins(paneID)
	return map[string]any{"ready": true, "message": readyText(u.l, st, how)}, nil
}

// loginUseOf works out whose request it is and for which login, and
// refuses what cannot go on: a terminal's session, a login that is not the
// session's, and a daemon whose logins are off.
func (s *Server) loginUseOf(ws *model.Workspace, paneID string, in paneLoginsAsk) (loginUse, error) {
	u := loginUse{ws: ws, why: strings.TrimSpace(in.Why)}
	var err error
	if u.c, err = s.loginCaller(ws, paneID); err != nil {
		return u, err
	}
	if u.scopes, err = s.scopesOfWorkspace(ws); err != nil {
		return u, err
	}
	if u.l, err = s.logins.book.Find(u.scopes, in.Name); err != nil {
		return u, err
	}
	if off := s.loginsOff(); off != "" {
		return u, &keys.Problem{Kind: keys.Conflict, Msg: off}
	}
	return u, nil
}

// readyText is what a session is told when it has the browser.
func readyText(l *store.Login, st logins.Status, how string) string {
	text := fmt.Sprintf("%s is signed in on %s. Its browser tools are mcp__login-%s__browser_* (a tab of this session's own; search for them if you do not see them).", l.Name, siteOfAddress(l.Address), l.Name)
	if !st.LastingCookie {
		text += " The site set no lasting cookie, so this login ends when its browser next restarts."
	}
	return text + " Call login release when you are done." + how
}

// askToLogIn makes or finds the card that asks a person to log in. A yes
// that is still there ("I logged in") is one the site no longer agrees
// with: it is ended, and a new card asks again.
func (s *Server) askToLogIn(u loginUse, trouble string) error {
	why := strings.TrimSpace(u.why + "\n" + trouble)
	err := s.logins.book.Ask(*u.l, store.LoginAskLogin, u.c, why)
	if err != nil {
		return err
	}
	if err := s.logins.book.Stale(*u.l, store.LoginAskLogin, u.c); err != nil {
		return err
	}
	if err := s.logins.book.Ask(*u.l, store.LoginAskLogin, u.c, why); err != nil {
		return err
	}
	return &keys.Problem{Kind: keys.Conflict, Msg: "a person logged in just now and the site still says nobody is signed in: try again"}
}

// signIn says whether someone is signed in to a login, after logging in
// again with its password key where that is needed and can be done.
// trouble is why a person is needed, for the card, when nobody is.
func (s *Server) signIn(ctx context.Context, u loginUse) (st logins.Status, trouble string, err error) {
	if u.l.Check.SignedInSelector == "" {
		return logins.Status{State: store.LoginSignedOut}, "This login has not been set up yet. Open it to sign in once, then press Done.", nil
	}
	if st, err = s.loginStatus(ctx, u.l); err != nil {
		return st, "", err
	}
	switch {
	case st.SignedIn():
		return st, "", nil
	case st.State != store.LoginSignedOut:
		return st, strings.TrimSpace("ccmux could not tell whether anyone is signed in. " + st.Detail), nil
	case u.l.PasswordKey == "":
		return st, "The site says nobody is signed in, and this login names no key to log in again with.", nil
	case u.l.Form == (store.LoginForm{}):
		return st, "The site says nobody is signed in, and this login has no form selectors to log in again by itself.", nil
	}
	return s.logInAgain(ctx, u)
}

// logInAgain logs in with the login's password key, or waits for the
// session that is doing so already. A key that is not there, and a form
// that could not be filled, are trouble for a person; a key that asks its
// person first, or that a person denied, is the caller's answer.
func (s *Server) logInAgain(ctx context.Context, u loginUse) (logins.Status, string, error) {
	if st, trouble, joined := s.logins.join(ctx, u.l.ID); joined {
		return st, trouble, ctx.Err()
	}
	password, err := s.loginPassword(u)
	var p *keys.Problem
	if errors.As(err, &p) && p.Kind == keys.Missing {
		return logins.Status{State: store.LoginSignedOut}, "The site says nobody is signed in, and the login's password key " + u.l.PasswordKey + " is not there.", nil
	}
	if err != nil {
		return logins.Status{}, "", err
	}
	st, trouble := s.logins.fly(ctx, u.l.ID, func() (logins.Status, string) {
		// Not the caller's own time: the sessions that wait for this one's
		// result must get it also when this caller hangs up.
		st, err := s.logins.pool.Relogin(context.WithoutCancel(ctx), u.l.ID, u.l.Username, password)
		note := "the site says " + st.State
		if err != nil {
			note = "could not try: " + err.Error()
		}
		s.logins.book.Note(*u.l, store.LoginRelogin, u.c, note)
		if err != nil {
			return logins.Status{State: store.LoginUnknown}, "ccmux tried to log in again with the key " + u.l.PasswordKey + ", and chrome-pool could not do it: " + err.Error()
		}
		if err := s.logins.book.Checked(u.l.ID, st); err != nil {
			return st, "the login's state could not be saved: " + err.Error()
		}
		return st, "ccmux logged in again with the key " + u.l.PasswordKey + ", and the site still says nobody is signed in."
	})
	return st, trouble, nil
}

// loginPassword reads the value of a login's password key, as the session
// that asked: recorded in the key's use log as a re-login for it, and under
// the key's own "Ask me first". The key is the one of that name on the
// login's own level or a wider one, never one a closer level put there.
// What a person allows names the site the password is typed into, so a
// login pointed elsewhere is another ask.
func (s *Server) loginPassword(u loginUse) (store.Secret, error) {
	words := []string{"login", u.l.Name + ",", "re-login", "for", u.c.Who, "at", u.l.Address}
	argv := make([][]byte, 0, len(words))
	for _, w := range words {
		argv = append(argv, []byte(w))
	}
	got, err := s.keys.book.Use(logins.KeyLevels(*u.l, u.scopes), []string{u.l.PasswordKey}, keys.Caller{
		Who: u.c.Who, WorkspaceID: u.c.WorkspaceID, PaneID: u.c.PaneID, SessionID: u.c.SessionID,
		Command: strings.Join(words, " "), Argv: argv,
	})
	if err != nil {
		return "", err
	}
	if len(got) != 1 {
		return "", errors.New("the login's password key was not handed out")
	}
	return got[0].Value, nil
}

// flight is one logging in again of a login, and what came of it.
type flight struct {
	done    chan struct{}
	st      logins.Status
	trouble string
}

// join waits for a login's logging in again that runs now, and answers
// what came of it. joined is false when none runs.
func (d *loginDesk) join(ctx context.Context, id string) (st logins.Status, trouble string, joined bool) {
	d.mu.Lock()
	f := d.flights[id]
	d.mu.Unlock()
	if f == nil {
		return st, "", false
	}
	st, trouble = f.result(ctx)
	return st, trouble, true
}

// result waits for a flight to land. A caller that gave up is told nothing
// is known.
func (f *flight) result(ctx context.Context) (logins.Status, string) {
	select {
	case <-f.done:
		return f.st, f.trouble
	case <-ctx.Done():
		return logins.Status{State: store.LoginUnknown}, ""
	}
}

// fly logs in again, one at a time per login: a caller that finds one
// running waits for its result and does not start another.
func (d *loginDesk) fly(ctx context.Context, id string, do func() (logins.Status, string)) (logins.Status, string) {
	d.mu.Lock()
	if f := d.flights[id]; f != nil {
		d.mu.Unlock()
		return f.result(ctx)
	}
	f := &flight{done: make(chan struct{}), st: logins.Status{State: store.LoginUnknown}}
	d.flights[id] = f
	d.mu.Unlock()
	defer func() { // also when do panics: nobody may wait for ever
		d.mu.Lock()
		delete(d.flights, id)
		d.mu.Unlock()
		close(f.done)
	}()
	f.st, f.trouble = do()
	return f.st, f.trouble
}
