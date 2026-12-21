// Package logins has the rules of the saved site logins sessions may use:
// what a login may be called and hold, which levels a session reads and
// which of two logins of one name it gets, the cards that ask a person
// (asks.go), and the client for chrome-pool, which keeps the browsers
// (pool.go). Rows are internal/store's, routes internal/api's, and a
// session's tool is `login` in the peers shim (cmd/ccmux-peers/login.go).
//
// A login is one site. It belongs to its level, as a key does: a repo, a
// window, or everywhere, and the closest level wins. Its password is never
// here: a login names the key that holds it.
package logins

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/store"
)

func invalid(format string, args ...any) error {
	return &keys.Problem{Kind: keys.Invalid, Msg: fmt.Sprintf(format, args...)}
}

const (
	// maxName keeps "mcp__login-<name>__<tool>" a tool name Claude takes
	// (64 characters): the longest of a door's tools has 24.
	maxName     = 24
	maxAddress  = 2000
	maxSelector = 500
	maxUsername = 200
	// maxUses is how many rows of a use log are read at once.
	maxUses = 200
	// usesKept is how long what was done with a login is remembered.
	usesKept = 90 * 24 * time.Hour
)

var nameShape = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// CheckName refuses what cannot be part of a tool's name and a door's id.
func CheckName(name string) error {
	switch {
	case name == "":
		return invalid("give the login a name")
	case !nameShape.MatchString(name):
		return invalid("a login's name has only small letters, numbers and -, and does not start with -")
	case len(name) > maxName:
		return invalid("a login's name has at most %d characters", maxName)
	}
	return nil
}

// AutoKeyName is the key name ccmux creates when a person types a password
// directly on a login's form. Guaranteed valid under keys.CheckName for any
// valid login name.
func AutoKeyName(loginName string) string {
	return "LOGIN_" + strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(loginName), "-", "_")) + "_PASSWORD"
}

// NewID is a new login's id, which is its door's name in chrome-pool:
// [a-z0-9-], at most 40 characters, the name with a random end.
func NewID(name string) (string, error) {
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return name + "-" + hex.EncodeToString(raw), nil
}

// checkAddress is a page's address as it is kept: http or https, with a
// host, on one line.
func checkAddress(what, addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	u, err := url.Parse(addr)
	switch {
	case addr == "":
		return "", invalid("give %s", what)
	case len(addr) > maxAddress:
		return "", invalid("%s has at most %d characters", what, maxAddress)
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || !oneLine(addr):
		return "", invalid("%s must be a web address that starts with https:// or http://", what)
	}
	return addr, nil
}

func oneLine(text string) bool {
	return !strings.ContainsFunc(text, unicode.IsControl)
}

// checkText is a selector or a user name as it is kept: one line, without
// the space around it.
func checkText(what, text string, most int) (string, error) {
	text = strings.TrimSpace(text)
	if !oneLine(text) {
		return "", invalid("%s is one line", what)
	}
	if len(text) > most {
		return "", invalid("%s has at most %d characters", what, most)
	}
	return text, nil
}

// tidy checks a login's parts and returns it as it is kept.
func tidy(l store.Login) (store.Login, error) {
	var err error
	if l.Address, err = checkAddress("the site's address", l.Address); err != nil {
		return l, err
	}
	if l.Check.URL != "" {
		if l.Check.URL, err = checkAddress("the page that shows who is signed in", l.Check.URL); err != nil {
			return l, err
		}
	}
	for _, f := range []struct {
		what string
		text *string
		most int
	}{
		{"what shows that someone is signed in", &l.Check.SignedInSelector, maxSelector},
		{"the user name's field", &l.Form.UsernameSelector, maxSelector},
		{"the password's field", &l.Form.PasswordSelector, maxSelector},
		{"the form's button", &l.Form.SubmitSelector, maxSelector},
		{"the user name", &l.Username, maxUsername},
	} {
		if *f.text, err = checkText(f.what, *f.text, f.most); err != nil {
			return l, err
		}
	}
	if err := checkForm(l.Form); err != nil {
		return l, err
	}
	return l, checkPassword(&l)
}

// checkForm takes a whole form or none: chrome-pool refuses a part of one.
func checkForm(f store.LoginForm) error {
	if f != (store.LoginForm{}) && (f.UsernameSelector == "" || f.PasswordSelector == "" || f.SubmitSelector == "") {
		return invalid("a login form is all three: the user name's field, the password's field and the button. Give all of them, or none")
	}
	return nil
}

// checkPassword is the key a login names for its password: a valid key name.
// Form selectors may be empty (auto-detected after save, or a multi-step
// site where a person logs in by hand).
func checkPassword(l *store.Login) error {
	l.PasswordKey = strings.TrimSpace(l.PasswordKey)
	if l.PasswordKey == "" {
		return nil
	}
	return keys.CheckName(l.PasswordKey)
}

// Entry is a login as a list shows it. ReplacedBy is the closer level that
// has its own login of this name, "" when this one is the login used.
type Entry struct {
	store.Login
	ReplacedBy string `json:"replacedBy,omitempty"`
}

// rank is how far a level is from the session: lower wins.
var rank = map[string]int{store.KeyRepo: 0, store.KeyWindow: 1, store.KeyGlobal: 2}

// entries marks in a list of logins (of one session's levels) the ones a
// closer level replaces.
func entries(list []store.Login) []Entry {
	closest := map[string]string{}
	for _, l := range list {
		if at, ok := closest[l.Name]; !ok || rank[l.Scope] < rank[at] {
			closest[l.Name] = l.Scope
		}
	}
	out := make([]Entry, 0, len(list))
	for _, l := range list {
		e := Entry{Login: l}
		if at := closest[l.Name]; at != l.Scope {
			e.ReplacedBy = at
		}
		out = append(out, e)
	}
	return out
}

// KeyLevels are the levels a login's password key is looked for on: the
// login's own and the wider ones, out of a session's levels. A closer level
// has no say: a repo could otherwise put a key of its own under a window's
// login.
func KeyLevels(l store.Login, session []store.KeyScope) []store.KeyScope {
	var out []store.KeyScope
	for _, s := range session {
		if rank[s.Scope] >= rank[l.Scope] {
			out = append(out, s)
		}
	}
	return out
}

// Store is where the logins are kept (store.SQLite).
type Store interface {
	Logins(scopes []store.KeyScope) ([]store.Login, error)
	LoginsUsedSince(since int64) ([]store.Login, error)
	Login(id string) (*store.Login, error)
	AddLogin(l store.Login, key *store.LoginKey, use store.LoginUse) error
	ChangeLogin(id string, c store.LoginChange, use store.LoginUse) error
	DeleteLogin(id string, use store.LoginUse) error
	SetLoginState(id, state string, lasting bool, at int64) error
	SetLoginSynced(id string, updatedAt int64) error
	HoldLogin(paneID, loginID string, approvedAfter int64, use store.LoginUse) error
	ReleaseLogin(paneID, loginID string, use store.LoginUse) (bool, error)
	LoginHeld(paneID, loginID string) (bool, error)
	LoginHolds(paneID string) ([]store.LoginHold, error)
	AddLoginUse(u store.LoginUse) error
	LoginUses(scopes []store.KeyScope, limit int) ([]store.LoginUse, error)
	DropLoginUses(before int64) error
	FindOrAddLoginAsk(a store.LoginAsk, deniedAfter int64, maxOpen int) (store.LoginAsk, bool, error)
	LoginAsk(id int64) (store.LoginAsk, error)
	AnswerLoginAsk(id int64, state string, use store.LoginUse) (store.LoginAsk, bool, error)
	OpenLoginAsks() ([]store.LoginAsk, error)
	ExpireLoginAsks(openBefore, allowedBefore, at int64) (int, error)
	EndPaneLoginAsks(paneID string, at int64) (bool, error)
	EndLoginYes(paneID, loginID, kind string, at int64) error
}

// Book is the logins with their rules.
type Book struct {
	Store Store
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (b *Book) now() int64 {
	if b.Now != nil {
		return b.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// forget drops the use rows that are too old. A failure is logged only: it
// must not stop what was asked.
func (b *Book) forget() {
	if err := b.Store.DropLoginUses(b.now() - usesKept.Milliseconds()); err != nil {
		log.Printf("logins: the old rows of the use log were not removed: %v", err)
	}
}

// List is every login of these levels, the replaced ones marked.
func (b *Book) List(scopes []store.KeyScope) ([]Entry, error) {
	list, err := b.Store.Logins(scopes)
	if err != nil {
		return nil, err
	}
	return entries(list), nil
}

// Usable is the logins a session on these levels gets, by name: the closest
// of each name.
func (b *Book) Usable(scopes []store.KeyScope) ([]store.Login, error) {
	list, err := b.List(scopes)
	if err != nil {
		return nil, err
	}
	out := []store.Login{}
	for _, e := range list {
		if e.ReplacedBy == "" {
			out = append(out, e.Login)
		}
	}
	return out, nil
}

// Find is the login a session on these levels gets under a name. Nothing is
// said of where else a login of that name might be.
func (b *Book) Find(scopes []store.KeyScope, name string) (*store.Login, error) {
	name = strings.TrimSpace(name)
	if err := CheckName(name); err != nil {
		return nil, err
	}
	usable, err := b.Usable(scopes)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(usable))
	for _, l := range usable {
		if l.Name == name {
			return &l, nil
		}
		names = append(names, l.Name)
	}
	msg := "this session has no login named " + name
	if len(names) > 0 {
		msg += ". It has: " + strings.Join(names, ", ")
	}
	return nil, &keys.Problem{Kind: keys.Missing, Msg: msg + ". A person adds one under Logins in ccmux."}
}

// Add saves a new login, by who: its level and what it holds are in l. key
// is the password that was typed for it, nil for none; both are saved, or
// neither.
func (b *Book) Add(l store.Login, key *store.LoginKey, who string) (*store.Login, error) {
	l.Name = strings.TrimSpace(l.Name)
	if err := CheckName(l.Name); err != nil {
		return nil, err
	}
	l, err := tidy(l)
	if err != nil {
		return nil, err
	}
	if err := checkKey(key); err != nil {
		return nil, err
	}
	if l.ID, err = NewID(l.Name); err != nil {
		return nil, err
	}
	l.CreatedAt = b.now()
	l.UpdatedAt, l.State = l.CreatedAt, store.LoginUnknown
	err = b.Store.AddLogin(l, key, store.LoginUse{Name: l.Name, KeyScope: l.KeyScope, At: l.CreatedAt, Action: store.LoginAdded, Who: who})
	if errors.Is(err, store.ErrLoginTaken) {
		return nil, &keys.Problem{Kind: keys.Conflict, Msg: l.Name + " is already there. Use Edit to change it."}
	}
	if err != nil {
		return nil, asksProblem(err, l.Name, key)
	}
	b.forget()
	return &l, nil
}

// checkKey checks the password typed for a login, when one was.
func checkKey(k *store.LoginKey) error {
	if k == nil {
		return nil
	}
	if err := keys.CheckName(k.Name); err != nil || k.Value == nil {
		return err
	}
	return keys.CheckValue(*k.Value)
}

// asksProblem puts the refusal of a login, or of its key, that asks a
// person first in words; any other error stays as it is.
func asksProblem(err error, name string, key *store.LoginKey) error {
	switch {
	case errors.Is(err, store.ErrLoginAsks):
		return &keys.Problem{Kind: keys.NeedsTouch, Msg: name + ` is marked "Ask me first": use your passkey to change where it goes or to switch that off`}
	case errors.Is(err, store.ErrKeyAsks) && key != nil:
		return &keys.Problem{Kind: keys.NeedsTouch, Msg: key.Name + ` is marked "Ask me first": use your passkey to replace its value`}
	}
	return err
}

// changed is a login with a change laid over it.
func changed(l store.Login, c store.LoginChange) store.Login {
	if c.Address != nil {
		l.Address = *c.Address
	}
	if c.Check != nil {
		l.Check = *c.Check
	}
	if c.Form != nil {
		l.Form = *c.Form
	}
	if c.Username != nil {
		l.Username = *c.Username
	}
	if c.PasswordKey != nil {
		l.PasswordKey = *c.PasswordKey
	}
	if c.Ask != nil {
		l.Ask = *c.Ask
	}
	if c.Unsets() {
		l.State, l.LastingCookie, l.LastChecked = store.LoginUnknown, false, 0
	}
	return l
}

// tidied is a change with its parts as they are kept, taken from the login
// it makes.
func tidied(c store.LoginChange, l store.Login) store.LoginChange {
	if c.Address != nil {
		c.Address = &l.Address
	}
	if c.Check != nil {
		c.Check = &l.Check
	}
	if c.Form != nil {
		c.Form = &l.Form
	}
	if c.Username != nil {
		c.Username = &l.Username
	}
	if c.PasswordKey != nil {
		c.PasswordKey = &l.PasswordKey
	}
	return c
}

// Change replaces parts of a login; nil leaves one as it is. Any change
// ends the cards the login is part of. A login that asks a person first
// keeps its mark and where it goes unless c is Unlocked (NeedsTouch).
func (b *Book) Change(id string, c store.LoginChange, who string) (*store.Login, error) {
	old, err := b.Get(id)
	if err != nil {
		return nil, err
	}
	if c == (store.LoginChange{Unlocked: c.Unlocked, KeepAsks: c.KeepAsks}) {
		return nil, invalid("nothing to change")
	}
	l, err := tidy(changed(*old, c))
	if err != nil {
		return nil, err
	}
	if err := checkKey(c.Key); err != nil {
		return nil, err
	}
	l.UpdatedAt, l.Synced = b.now(), false
	err = b.Store.ChangeLogin(id, tidied(c, l), store.LoginUse{Name: l.Name, KeyScope: l.KeyScope, At: l.UpdatedAt, Action: store.LoginChanged, Who: who})
	if err != nil {
		return nil, asksProblem(err, l.Name, c.Key)
	}
	return &l, nil
}

// Delete removes a login and answers what it was. What was done with it
// stays in the use log.
func (b *Book) Delete(id, who string) (*store.Login, error) {
	l, err := b.Get(id)
	if err != nil {
		return nil, err
	}
	return l, b.Store.DeleteLogin(id, store.LoginUse{Name: l.Name, KeyScope: l.KeyScope, At: b.now(), Action: store.LoginDeleted, Who: who})
}

// Get is one login by its id; a Problem for one that is gone.
func (b *Book) Get(id string) (*store.Login, error) {
	l, err := b.Store.Login(id)
	if err == nil && l == nil {
		return nil, &keys.Problem{Kind: keys.Missing, Msg: "that login is gone"}
	}
	return l, err
}

// Uses is what was done with the logins of these levels, newest first.
func (b *Book) Uses(scopes []store.KeyScope) ([]store.LoginUse, error) {
	b.forget()
	return b.Store.LoginUses(scopes, maxUses)
}

// Caller is the session that asks for a login, as the use log names it.
type Caller struct{ Who, WorkspaceID, PaneID, SessionID string }

// Note records one thing done with a login for a session, or by a person
// (c.Who alone). A failure is logged only: the record must not stop the
// work.
func (b *Book) Note(l store.Login, action string, c Caller, note string) {
	err := b.Store.AddLoginUse(store.LoginUse{Name: l.Name, KeyScope: l.KeyScope, At: b.now(), Action: action, Who: c.Who, PaneID: c.PaneID, WorkspaceID: c.WorkspaceID, Note: note})
	if err != nil {
		log.Printf("logins: %s of %s by %s was not recorded: %v", action, l.Name, c.Who, err)
	}
}

// Checked keeps what chrome-pool said of a login just now.
func (b *Book) Checked(id string, st Status) error {
	return b.Store.SetLoginState(id, st.State, st.LastingCookie, b.now())
}
