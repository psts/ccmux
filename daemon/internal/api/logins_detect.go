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
	"slices"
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

// typedPassword is the key a typed password goes into, on a login's level.
// The key of a login marked "Ask me first" is marked too: a session is told
// its keys' names and may use them with no login, so an unmarked one would
// hand out the password with nobody asked.
func typedPassword(at store.KeyScope, keyName, login string, ask bool, val *store.Secret, locked error) *store.LoginKey {
	return &store.LoginKey{KeyScope: at, Name: keyName, Note: "Password for site login " + login, Value: val, Ask: ask, Unlocked: locked == nil}
}

// newLoginKey is the key that is saved with a new login, nil when no
// password was typed.
func newLoginKey(row store.Login, in loginBody, locked error) *store.LoginKey {
	if !hasInlinePassword(in) {
		return nil
	}
	name := strings.TrimSpace(row.Name)
	return typedPassword(row.KeyScope, logins.AutoKeyName(name), name, row.Ask, in.Password, locked)
}

// changedLoginKey is what a change writes of a login's key: a typed
// password goes into the key the login names on its own level, or into one
// ccmux makes. With none typed, a login that is marked "Ask me first" has
// the key ccmux made for it marked too; a key a person picked is theirs to
// mark. nil is neither.
func (s *Server) changedLoginKey(old *store.Login, in loginBody, locked error) (*store.LoginKey, error) {
	auto := logins.AutoKeyName(old.Name)
	marks := in.Ask != nil && *in.Ask
	if !hasInlinePassword(in) {
		names := old.PasswordKey
		if in.PasswordKey != nil {
			names = strings.TrimSpace(*in.PasswordKey)
		}
		if !marks || names != auto {
			return nil, nil
		}
		return &store.LoginKey{KeyScope: old.KeyScope, Name: auto, Ask: true}, nil
	}
	own, err := s.keyOnScope(old.KeyScope, old.PasswordKey)
	if err != nil {
		return nil, err
	}
	if own != nil {
		auto = own.Name
	}
	asks := marks || (in.Ask == nil && old.Ask)
	return typedPassword(old.KeyScope, auto, old.Name, asks, in.Password, locked), nil
}

// orTouch is err, or what a change that wants a passkey touch lacks.
func orTouch(err, locked error) error {
	var p *keys.Problem
	if errors.As(err, &p) && p.Kind == keys.NeedsTouch {
		return touchWanted(p, locked)
	}
	return err
}

// movesForm says whether a change can have made another login form the one
// to fill: only then is the site looked at again, which can take a minute.
func (b loginBody) movesForm() bool {
	return b.Form == nil && (b.Address != nil || b.PasswordKey != nil || hasInlinePassword(b))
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
		log.Printf("logins: the login form of %s could not be read: %v", l.Name, err)
		return "Could not inspect the login page automatically: " + err.Error() + ". You can log in by hand, or set the form under Edit -> Advanced."
	}
	form, ok := logins.PickForm(res)
	if !ok {
		return noFormNote(res)
	}
	updated, err := s.logins.book.Change(l.ID, store.LoginChange{Form: &form, Unlocked: true, KeepAsks: true}, who)
	if err != nil {
		log.Printf("logins: the login form of %s was found and could not be saved: %v", l.Name, err)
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
	st, err := s.proveDetected(ctx, updated, anyLasting(res.Cookies))
	if err != nil {
		s.undoDetectedCheck(ctx, l, who)
		return nil, logins.Status{}, err
	}
	updated.State, updated.LastingCookie, updated.LastChecked = st.State, st.LastingCookie, time.Now().UnixMilli()
	return updated, st, nil
}

// proveDetected sends a login with its new check to chrome-pool and wants
// the site to say signed in by it. An error means the check is no good.
// lasting is whether the open page had any cookie that lasts.
func (s *Server) proveDetected(ctx context.Context, l *store.Login, lasting bool) (logins.Status, error) {
	if door := s.sendLogin(ctx, l); door != "" {
		return logins.Status{}, poolProblem(errors.New(door))
	}
	st, err := s.loginStatus(ctx, l)
	if err != nil {
		return logins.Status{}, err
	}
	if !st.SignedIn() {
		return logins.Status{}, &keys.Problem{Kind: keys.Conflict, Msg: notProved(st, lasting)}
	}
	return st, nil
}

// anyLasting is whether any cookie outlives the browser. True proves
// nothing, it may be a tracker's; only false says something.
func anyLasting(cookies []logins.InspectCookie) bool {
	return slices.ContainsFunc(cookies, func(c logins.InspectCookie) bool { return c.Lasting })
}

// notProved is why what was found on the page was not kept. Unknown is not
// "it was not there": the page may not have loaded. A site with no lasting
// cookie may have dropped the login itself, if its browser restarted.
func notProved(st logins.Status, lasting bool) string {
	if st.State == store.LoginSignedOut {
		why := "found a log out button, but it was not there when ccmux opened the site again, so nothing was saved. Open the site and sign in, then try again, or set a selector under Edit -> Advanced"
		if !lasting {
			why += `. The site may also have signed you out: it gave no lasting login, so look for a "keep me logged in" box when you sign in.`
		}
		return why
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
	if err != nil {
		return nil, orTouch(err, locked)
	}
	if !firstTime {
		s.loginAsksChanged()
	}
	return updated, nil
}
