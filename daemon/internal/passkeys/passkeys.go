// Package passkeys proves that a person is at the page before ccmux hands
// them a stored key's value: each registers their own devices (Touch ID on a
// Mac, Face ID on a phone), and one touch unlocks for five minutes.
//
// Who the person is comes from the tailnet; whoever calls this package has
// asked it, and has refused a caller on the daemon's own machine
// (api/passkeys.go). Nothing here trusts a login it was not given.
//
// The cryptography is go-webauthn's. What is here is what it leaves to its
// caller: challenges that work once, for one person and one purpose; which
// device may be added; and the unlocks, which are in memory only, so a
// restart of the daemon ends them all.
//
// internal/llmserve must not import this package: it would restart the LLM
// proxy at nearly every deploy.
package passkeys

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/go-webauthn/webauthn/protocol"

	"ccmux.dev/ccmuxd/internal/store"
)

const (
	// AskedFor is how long a challenge may wait for its touch.
	AskedFor = 2 * time.Minute
	// UnlockedFor is how long one touch lasts. Use does not extend it.
	UnlockedFor = 5 * time.Minute
	// asksKept is how many challenges one person may have open: a page that
	// asks over and over drops its own oldest.
	asksKept = 8
	maxLabel = 40
)

// Problem is a request the rules refuse, in words for whoever asked. Code is
// what the page acts on.
type Problem struct{ Code, Msg string }

func (p *Problem) Error() string { return p.Msg }

// The codes of a Problem.
const (
	Locked  = "locked"     // a touch is needed first
	None    = "no-passkey" // this person has no passkey yet
	Refused = "refused"    // the touch was not accepted
	Invalid = "invalid"    // what was sent cannot be used
	Taken   = "taken"      // that passkey is registered already
	Missing = "missing"    // no such passkey of this person's
	NoSite  = "no-address" // the daemon has no https name
)

func problem(code, format string, args ...any) error {
	return &Problem{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// Site is the one address passkeys belong to: the host name they are bound
// to and the page's exact origin. The zero Site is "there is none".
type Site struct{ ID, Origin string }

// HTTPS is the site of an https host name.
func HTTPS(name string) Site {
	if name == "" {
		return Site{}
	}
	return Site{ID: name, Origin: "https://" + name}
}

// Store is where the passkeys are kept (store.SQLite).
type Store interface {
	Passkeys(login string) ([]store.Passkey, error)
	AddPasskey(p store.Passkey) error
	PasskeyUsed(p store.Passkey) error
	DeletePasskeys(login, id string) (int64, error)
}

// The purposes of a challenge.
const (
	toRegister = "register"
	toUnlock   = "unlock"
)

// ask is a challenge that waits for its touch.
type ask struct {
	login, purpose string
	session        session
	at             time.Time
}

// Grant is one unlock: a secret the browser holds, good for its login until
// a time. Label is the passkey it was made with.
type Grant struct {
	Value string
	Login string
	Label string
	Until time.Time
	id    string // the passkey's
}

// Desk is the passkeys with their rules.
type Desk struct {
	Store Store
	// Site is asked at each use: the daemon's https name may come later than
	// the daemon.
	Site func() Site
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	// mu is held over a whole step, the store's part included: "has this
	// person a passkey yet" and the saving of one must not be split.
	mu     sync.Mutex
	asks   map[string]ask     // by challenge
	grants map[[32]byte]Grant // by SHA-256 of cookie value; stored Value is ""
}

func grantKey(value string) [32]byte { return sha256.Sum256([]byte(value)) }

func (d *Desk) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// List is a person's passkeys, oldest first.
func (d *Desk) List(login string) ([]store.Passkey, error) { return d.Store.Passkeys(login) }

// Unlocked is the grant a browser's secret stands for, if it is this
// login's and its time is not up.
func (d *Desk) Unlocked(login, value string) (Grant, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.unlocked(login, value)
}

func (d *Desk) unlocked(login, value string) (Grant, bool) {
	if value == "" {
		return Grant{}, false
	}
	g, ok := d.grants[grantKey(value)]
	if !ok || g.Login != login || !d.now().Before(g.Until) {
		return Grant{}, false
	}
	return g, true
}

// Lock ends one unlock now.
func (d *Desk) Lock(value string) {
	if value == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.grants, grantKey(value))
}

// mayChange refuses a change of a person's passkeys that wants a touch on
// one of those they have: every change but the adding of their first.
func (d *Desk) mayChange(login, grant string) ([]store.Passkey, error) {
	have, err := d.Store.Passkeys(login)
	if err != nil {
		return nil, err
	}
	if _, ok := d.unlocked(login, grant); len(have) > 0 && !ok {
		return nil, problem(Locked, "use one of your passkeys first")
	}
	return have, nil
}

// StartRegister is what a browser needs to make a passkey for login.
func (d *Desk) StartRegister(login, grant string) (*protocol.CredentialCreation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	have, err := d.mayChange(login, grant)
	if err != nil {
		return nil, err
	}
	out, sess, err := d.beginRegister(login, have)
	if err != nil {
		return nil, err
	}
	d.keepAsk(ask{login: login, purpose: toRegister, session: sess, at: d.now()})
	return out, nil
}

// FinishRegister saves the passkey a browser made. Whether it may is asked
// again: another device may have been the first meanwhile.
func (d *Desk) FinishRegister(login, grant, label string, response []byte) (store.Passkey, error) {
	label, err := checkLabel(label)
	if err != nil {
		return store.Passkey{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	cred, err := d.finishRegister(login, response)
	if err != nil {
		return store.Passkey{}, err
	}
	if _, err := d.mayChange(login, grant); err != nil {
		return store.Passkey{}, err
	}
	p := store.Passkey{ID: credentialID(cred.ID), Login: login, Label: label, CreatedAt: d.now().UnixMilli()}
	if p.Credential, err = kept(cred); err != nil {
		return store.Passkey{}, err
	}
	if err := d.Store.AddPasskey(p); errors.Is(err, store.ErrPasskeyTaken) {
		return store.Passkey{}, problem(Taken, "that passkey is registered already")
	} else if err != nil {
		return store.Passkey{}, err
	}
	return p, nil
}

// StartUnlock is what a browser needs to ask for a touch on one of login's
// passkeys.
func (d *Desk) StartUnlock(login string) (*protocol.CredentialAssertion, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	have, err := d.Store.Passkeys(login)
	if err != nil {
		return nil, err
	}
	if len(have) == 0 {
		return nil, problem(None, "you have no passkey here yet")
	}
	out, sess, err := d.beginUnlock(login, have)
	if err != nil {
		return nil, err
	}
	d.keepAsk(ask{login: login, purpose: toUnlock, session: sess, at: d.now()})
	return out, nil
}

// FinishUnlock checks a touch and gives the unlock it earned. old is the
// browser's grant from before, which ends.
func (d *Desk) FinishUnlock(login, old string, response []byte) (Grant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	used, err := d.finishUnlock(login, response)
	if err != nil {
		return Grant{}, err
	}
	used.LastUsedAt = d.now().UnixMilli()
	// A sign count that could not be saved would let a copied passkey go
	// unseen, so no unlock without it.
	if err := d.Store.PasskeyUsed(used); err != nil {
		return Grant{}, err
	}
	value, err := secret()
	if err != nil {
		return Grant{}, err
	}
	g := Grant{Value: value, Login: login, Label: used.Label, Until: d.now().Add(UnlockedFor), id: used.ID}
	if d.grants == nil {
		d.grants = map[[32]byte]Grant{}
	}
	if old != "" {
		delete(d.grants, grantKey(old))
	}
	d.dropGrants(func(g Grant) bool { return !d.now().Before(g.Until) })
	stored := g
	stored.Value = ""
	d.grants[grantKey(value)] = stored
	return g, nil
}

// Remove takes one of a person's passkeys away, and ends the unlocks made
// with it.
func (d *Desk) Remove(login, grant, id string) (store.Passkey, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	have, err := d.mayChange(login, grant)
	if err != nil {
		return store.Passkey{}, err
	}
	for _, p := range have {
		if p.ID != id {
			continue
		}
		if _, err := d.Store.DeletePasskeys(login, id); err != nil {
			return store.Passkey{}, err
		}
		d.dropGrants(func(g Grant) bool { return g.Login == login && g.id == id })
		return p, nil
	}
	return store.Passkey{}, problem(Missing, "that passkey is gone")
}

// Reset takes all of a person's passkeys away, for a lost device, with
// every unlock and open challenge of theirs. It says how many there were.
func (d *Desk) Reset(login string) (int64, error) {
	if login == "" {
		return 0, problem(Invalid, "say whose passkeys: their tailnet login")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	n, err := d.Store.DeletePasskeys(login, "")
	if err != nil {
		return 0, err
	}
	d.dropGrants(func(g Grant) bool { return g.Login == login })
	for c, a := range d.asks {
		if a.login == login {
			delete(d.asks, c)
		}
	}
	return n, nil
}

func (d *Desk) dropGrants(gone func(Grant) bool) {
	for v, g := range d.grants {
		if gone(g) {
			delete(d.grants, v)
		}
	}
}

// keepAsk remembers a challenge. The ones whose time is up go, and so does
// this person's oldest when they have too many.
func (d *Desk) keepAsk(a ask) {
	if d.asks == nil {
		d.asks = map[string]ask{}
	}
	oldest, mine := "", 0
	for c, o := range d.asks {
		if d.over(o) {
			delete(d.asks, c)
			continue
		}
		if o.login != a.login {
			continue
		}
		if mine++; oldest == "" || o.at.Before(d.asks[oldest].at) {
			oldest = c
		}
	}
	if mine >= asksKept {
		delete(d.asks, oldest)
	}
	d.asks[a.session.Challenge] = a
}

func (d *Desk) over(a ask) bool { return !d.now().Before(a.at.Add(AskedFor)) }

// takeAsk is the open challenge an answer is for. It is gone from here on,
// whatever comes of the answer: a challenge works once.
func (d *Desk) takeAsk(login, purpose, challenge string) (ask, error) {
	a, ok := d.asks[challenge]
	delete(d.asks, challenge)
	switch {
	case !ok || d.over(a):
		return ask{}, problem(Refused, "that took too long, or was used already: try again")
	case a.login != login || a.purpose != purpose:
		log.Printf("passkeys: %s sent an answer to a challenge of %s's to %s as one to %s", login, a.login, a.purpose, purpose)
		return ask{}, problem(Refused, "that answer is not for this: try again")
	}
	return a, nil
}

// checkLabel is a device's name as it is kept and put in a push: one short
// line.
func checkLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	switch {
	case label == "":
		return "", problem(Invalid, "give the device a name")
	case len([]rune(label)) > maxLabel:
		return "", problem(Invalid, "the device's name has at most %d characters", maxLabel)
	case strings.ContainsFunc(label, func(r rune) bool { return !unicode.IsPrint(r) }):
		return "", problem(Invalid, "the device's name is one line of plain text")
	}
	return label, nil
}

func secret() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func credentialID(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

// handle is the id an authenticator keeps a person under: the same at every
// registration, and not their address.
func handle(login string) []byte {
	sum := sha256.Sum256([]byte("ccmux passkeys\x00" + login))
	return sum[:]
}
