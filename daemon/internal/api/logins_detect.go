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
// password on scope. New keys start with Ask: false so the login's own card
// guards access without double-prompting; existing keys keep their Ask flag.
func (s *Server) saveLoginPassword(scope store.KeyScope, keyName, loginName string, val store.Secret, who string, locked error) error {
	existing, err := s.keyOnScope(scope, keyName)
	if err != nil {
		return err
	}
	if existing != nil {
		_, err = s.keys.book.Change(existing.ID, store.KeyChange{Value: &val, Unlocked: locked == nil}, who)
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
	k := store.Key{KeyScope: scope, Name: keyName, Note: "Password for site login " + loginName, Ask: false}
	_, err = s.keys.book.Add(k, val, who)
	return err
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

func (s *Server) finishChangeLogin(ctx context.Context, old, l *store.Login, in loginBody, changedRow, hasPass bool, keyName, who string, locked error) (int, any, error) {
	if hasPass {
		if err := s.saveLoginPassword(old.KeyScope, keyName, old.Name, *in.Password, who, locked); err != nil {
			return 0, nil, err
		}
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
// selector, saves it, pushes PUT, and checks status.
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
	if door := s.sendLogin(ctx, updated); door != "" {
		return nil, logins.Status{}, poolProblem(errors.New(door))
	}
	st, err := s.loginStatus(ctx, updated)
	if err != nil {
		return nil, logins.Status{}, err
	}
	updated.State, updated.LastingCookie, updated.LastChecked = st.State, st.LastingCookie, time.Now().UnixMilli()
	return updated, st, nil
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
