package api

// Inline password auto-save (into Keys) and automatic selector detection
// (via chrome-pool's POST /login/{id}/inspect) for saved site logins.
//
// Security invariant: inline passwords are store.Secret and are stored ONLY
// in the keys table; no HTTP response, error, log line, or login use row
// may ever contain a password value.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/store"
)

func hasInlinePassword(in loginBody) bool {
	return in.Password != nil && strings.TrimSpace(string(*in.Password)) != "" &&
		(in.PasswordKey == nil || strings.TrimSpace(*in.PasswordKey) == "")
}

func (s *Server) keyOnScope(scope store.KeyScope, name string) (*store.Key, error) {
	if name == "" {
		return nil, nil
	}
	list, err := s.keys.book.Store.Keys([]store.KeyScope{scope})
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, nil
}

// checkKeyUpsert validates an inline password and checks that updating an
// existing "Ask me first" key on scope has a passkey touch before anything
// is written.
func (s *Server) checkKeyUpsert(scope store.KeyScope, keyName string, val store.Secret, locked error) error {
	if err := keys.CheckValue(val); err != nil {
		return err
	}
	existing, err := s.keyOnScope(scope, keyName)
	if err != nil {
		return err
	}
	if existing != nil && existing.Ask && locked != nil {
		p := &keys.Problem{Kind: keys.NeedsTouch, Msg: keyName + ` is marked "Ask me first": use your passkey to replace its value or to switch that off`}
		return touchWanted(p, locked)
	}
	return nil
}

func (s *Server) prepareAddPassword(scope store.KeyScope, in loginBody, locked error) (bool, string, error) {
	if !hasInlinePassword(in) {
		return false, "", nil
	}
	name := strings.TrimSpace(in.Name)
	if err := logins.CheckName(name); err != nil {
		return false, "", err
	}
	keyName := logins.AutoKeyName(name)
	if err := s.checkKeyUpsert(scope, keyName, *in.Password, locked); err != nil {
		return false, "", err
	}
	return true, keyName, nil
}

func (s *Server) prepareChangePassword(old *store.Login, in loginBody, locked error) (string, bool, error) {
	if !hasInlinePassword(in) {
		return "", false, nil
	}
	if old.Ask && locked != nil {
		p := &keys.Problem{Kind: keys.NeedsTouch, Msg: old.Name + ` is marked "Ask me first": use your passkey to change where it goes or to switch that off`}
		return "", false, touchWanted(p, locked)
	}
	keyName := logins.AutoKeyName(old.Name)
	if existing, err := s.keyOnScope(old.KeyScope, old.PasswordKey); err != nil {
		return "", false, err
	} else if existing != nil {
		keyName = existing.Name
	}
	if err := s.checkKeyUpsert(old.KeyScope, keyName, *in.Password, locked); err != nil {
		return "", false, err
	}
	return keyName, true, nil
}

// saveLoginPassword creates or updates the key backing an inline login
// password on l's level. The key of a login marked "Ask me first" is marked
// too: a session is told its keys' names and may use them with no login, so
// an unmarked one would hand out the password with nobody asked. A key that
// is marked already stays so.
func (s *Server) saveLoginPassword(l *store.Login, keyName string, val store.Secret, who string, locked error) error {
	existing, err := s.keyOnScope(l.KeyScope, keyName)
	if err != nil {
		return err
	}
	if existing != nil {
		ch := store.KeyChange{Value: &val, Unlocked: locked == nil}
		if l.Ask {
			ch.Ask = &l.Ask
		}
		_, err = s.keys.book.Change(existing.ID, ch, who)
		var p *keys.Problem
		if errors.As(err, &p) && p.Kind == keys.NeedsTouch {
			return touchWanted(p, locked)
		}
		if err != nil {
			return err
		}
		s.keyAsksChanged()
		return nil
	}
	k := store.Key{KeyScope: l.KeyScope, Name: keyName, Note: "Password for site login " + l.Name, Ask: l.Ask}
	_, err = s.keys.book.Add(k, val, who)
	return err
}

// markLoginKey marks the key ccmux made for a login's password "Ask me
// first", when the login itself was just marked. A key a person picked is
// theirs to mark.
func (s *Server) markLoginKey(l *store.Login, who string) error {
	if l.PasswordKey != logins.AutoKeyName(l.Name) {
		return nil
	}
	k, err := s.keyOnScope(l.KeyScope, l.PasswordKey)
	if err != nil || k == nil || k.Ask {
		return err
	}
	if _, err := s.keys.book.Change(k.ID, store.KeyChange{Ask: &l.Ask}, who); err != nil {
		return err
	}
	s.keyAsksChanged()
	return nil
}

// changeLoginKey is the key's side of a changed login: a password that was
// typed, or the login's new "Ask me first" mark.
func (s *Server) changeLoginKey(l *store.Login, in loginBody, keyName, who string, locked error) error {
	if keyName != "" {
		return s.saveLoginPassword(l, keyName, *in.Password, who, locked)
	}
	if in.Ask != nil && *in.Ask {
		return s.markLoginKey(l, who)
	}
	return nil
}

func (s *Server) applyLoginChange(old *store.Login, in loginBody, hasPass bool, who string, locked error) (*store.Login, bool, error) {
	ch := in.change(locked == nil)
	if hasPass && ch == (store.LoginChange{Unlocked: ch.Unlocked}) {
		return old, false, nil
	}
	l, err := s.logins.book.Change(old.ID, ch, who)
	var p *keys.Problem
	if errors.As(err, &p) && p.Kind == keys.NeedsTouch {
		return nil, false, touchWanted(p, locked)
	}
	if err != nil {
		return nil, false, err
	}
	return l, true, nil
}

func (s *Server) finishChangeLogin(ctx context.Context, l *store.Login, in loginBody, changedRow bool, keyName, who string, locked error) (int, any, error) {
	if err := s.changeLoginKey(l, in, keyName, who, locked); err != nil {
		return 0, nil, err
	}
	door := ""
	if changedRow {
		s.loginAsksChanged() // the login's open cards ended with the change
		door = s.sendLogin(ctx, l)
	}
	out := map[string]any{"login": l, "door": door}
	if in.Form == nil {
		if note := s.maybeDetectForm(ctx, l, who, &door); note != "" {
			out["detectNote"] = note
		}
		out["door"] = door
	}
	return http.StatusOK, out, nil
}

// maybeDetectForm best-effort inspects a login's page for a single-step
// login form when the login has a password key and empty form selectors.
// Never fails the save; returns a human note when detection could not fill
// the form.
func (s *Server) maybeDetectForm(ctx context.Context, l *store.Login, who string, door *string) string {
	if l.PasswordKey == "" || l.Form != (store.LoginForm{}) || *door != "" {
		return ""
	}
	if !l.Synced {
		if *door = s.sendLogin(ctx, l); *door != "" {
			return ""
		}
	}
	res, err := s.logins.pool.Inspect(ctx, l.ID, "form")
	if err != nil {
		return "Could not inspect the login page automatically: " + err.Error() + ". You can log in by hand, or set the form under Edit -> Advanced."
	}
	form, ok := logins.PickForm(res)
	if !ok {
		return noFormNote(res)
	}
	updated, err := s.logins.book.Change(l.ID, store.LoginChange{Form: &form, Unlocked: true, KeepAsks: true}, who)
	if err != nil {
		return "Found the login form, but could not save it: " + err.Error()
	}
	*l = *updated
	*door = s.sendLogin(ctx, l)
	return ""
}

func noFormNote(res logins.InspectResult) string {
	for _, f := range res.Forms {
		if f.TwoStep {
			return "This site uses a multi-step login form, so ccmux will ask you to sign in by hand when needed."
		}
	}
	return "Could not find a standard login form automatically. You can log in by hand, or set the form under Edit -> Advanced."
}

// detectLogin handles POST /v1/logins/{id}/detect: inspects the currently
// open browser page in chrome-pool BEFORE any PUT, picks the signed-in
// selector, saves it, pushes PUT, and checks status. A selector that status
// does not find signed in is taken back.
func (s *Server) detectLogin(r *http.Request, c keyCall) (int, any, error) {
	l, err := s.logins.book.Get(r.PathValue("id"))
	if err != nil {
		return 0, nil, err
	}
	updated, _, err := s.detectSignedIn(r.Context(), l, c.who, s.notUnlocked(r))
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, map[string]any{"login": updated}, nil
}

// detectSignedIn runs signed-in detection on an open browser page in
// chrome-pool. Inspect runs FIRST so a changed PUT does not restart Chrome
// and drop the open tab before inspection.
func (s *Server) detectSignedIn(ctx context.Context, l *store.Login, who string, locked error) (*store.Login, logins.Status, error) {
	firstTime := l.Check.SignedInSelector == ""
	if !firstTime && l.Ask && locked != nil {
		p := &keys.Problem{Kind: keys.NeedsTouch, Msg: l.Name + ` is marked "Ask me first": use your passkey to change where it goes or to switch that off`}
		return nil, logins.Status{}, touchWanted(p, locked)
	}
	res, err := s.logins.pool.Inspect(ctx, l.ID, "signed_in")
	if err != nil {
		return nil, logins.Status{}, poolProblem(err)
	}
	check, why := logins.PickSignedIn(l.Address, res)
	if why != "" {
		return nil, logins.Status{}, &keys.Problem{Kind: keys.Conflict, Msg: why}
	}
	updated, err := s.saveDetectedCheck(l.ID, check, firstTime, who, locked)
	if err != nil {
		return nil, logins.Status{}, err
	}
	st, err := s.proveDetected(ctx, updated)
	if err != nil {
		s.undoDetectedCheck(ctx, l, who)
		return nil, logins.Status{}, err
	}
	updated.State, updated.LastingCookie, updated.LastChecked = st.State, st.LastingCookie, time.Now().UnixMilli()
	return updated, st, nil
}

// proveDetected sends a login with its new check to chrome-pool and wants
// the site to say signed in by it. An error means the check is no good.
func (s *Server) proveDetected(ctx context.Context, l *store.Login) (logins.Status, error) {
	if door := s.sendLogin(ctx, l); door != "" {
		return logins.Status{}, poolProblem(errors.New(door))
	}
	st, err := s.loginStatus(ctx, l)
	if err != nil {
		return logins.Status{}, err
	}
	if !st.SignedIn() {
		return logins.Status{}, &keys.Problem{Kind: keys.Conflict, Msg: notProved(st)}
	}
	return st, nil
}

// notProved is why what was found on the page was not kept. Unknown is not
// "it was not there": the page may not have loaded.
func notProved(st logins.Status) string {
	if st.State == store.LoginSignedOut {
		return "found a log out button, but it was not there when ccmux opened the site again, so nothing was saved. Open the site and sign in, then try again, or set a selector under Edit -> Advanced"
	}
	why := st.Detail
	if why == "" {
		why = "the page it checks did not load"
	}
	return "found a log out button, but ccmux could not check it: " + why + ". Nothing was saved: try again"
}

// undoDetectedCheck puts back the check a login had before a detection that
// did not prove right: kept, every later check would trust the wrong one.
// The caller may have gone (its request ended), which must not stop this.
func (s *Server) undoDetectedCheck(ctx context.Context, old *store.Login, who string) {
	back, err := s.logins.book.Change(old.ID, store.LoginChange{Check: &old.Check, Unlocked: true, KeepAsks: true}, who)
	if err != nil {
		log.Printf("logins: %s keeps a detected selector that did not prove right, the old one could not be put back: %v", old.Name, err)
		return
	}
	s.sendLogin(context.WithoutCancel(ctx), back) // logs its own failure; sent at the next use then
}

func (s *Server) saveDetectedCheck(id string, check store.LoginCheck, firstTime bool, who string, locked error) (*store.Login, error) {
	ch := store.LoginChange{Check: &check, Unlocked: firstTime || locked == nil, KeepAsks: firstTime}
	updated, err := s.logins.book.Change(id, ch, who)
	var p *keys.Problem
	if errors.As(err, &p) && p.Kind == keys.NeedsTouch {
		return nil, touchWanted(p, locked)
	}
	if err != nil {
		return nil, err
	}
	if !firstTime {
		s.loginAsksChanged()
	}
	return updated, nil
}
