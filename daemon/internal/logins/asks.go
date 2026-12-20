package logins

// Cards: a session wants a login that needs a person first. One kind asks a
// person to log in on the site, because the login ran out and ccmux could
// not log in again by itself. The other asks whether this session may use a
// login marked "Ask me first". A person answers on the page
// (api/loginasks.go); who may is the caller's to check.
//
// A yes is for one session and one login, once, within 15 minutes: it is
// used up when the session gets the browser, which it then keeps until it
// gives it back or ends. A card of kind login that a person answered with
// "I logged in" is a yes too: whoever logs in for a session has allowed it.

import (
	"errors"
	"fmt"
	"time"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/store"
)

const (
	// askFor is how long a card waits for a person.
	askFor = time.Hour
	// allowedFor is how long a yes waits for the session to come back.
	allowedFor = 15 * time.Minute
	// deniedFor is how long the same request does not ask again after a no.
	deniedFor = 10 * time.Minute
	// maxOpenAsks is how many cards one session may have open: each is a
	// push to people's phones.
	maxOpenAsks = 5
	// maxWhy is how much of a session's reason is kept.
	maxWhy = 300
)

// Waiting is the answer to a request that needs a person who has not
// answered yet. New says this request made the card, so people are to be
// told.
type Waiting struct {
	Ask store.LoginAsk
	New bool
}

func (w *Waiting) Error() string { return "a person has not answered yet" }

// endOldAsks ends what waited too long, and says whether anything did.
func (b *Book) endOldAsks() (bool, error) {
	now := b.now()
	n, err := b.Store.ExpireLoginAsks(now-askFor.Milliseconds(), now-allowedFor.Milliseconds(), now)
	return n > 0, err
}

// Ask finds a person's answer for a session and a login: nil when there is
// a yes, a *Waiting while nobody answered, and the Problem that a person
// said no. kind is what the person is asked to do, why the session's reason
// and what went wrong.
func (b *Book) Ask(l store.Login, kind string, c Caller, why string) error {
	if _, err := b.endOldAsks(); err != nil {
		return err
	}
	if r := []rune(why); len(r) > maxWhy {
		why = string(r[:maxWhy]) + "…"
	}
	a := store.LoginAsk{LoginID: l.ID, Name: l.Name, KeyScope: l.KeyScope, Address: l.Address, Kind: kind,
		PaneID: c.PaneID, SessionID: c.SessionID, WorkspaceID: c.WorkspaceID, Who: c.Who, Why: why, CreatedAt: b.now()}
	got, fresh, err := b.Store.FindOrAddLoginAsk(a, b.now()-deniedFor.Milliseconds(), maxOpenAsks)
	switch {
	case errors.Is(err, store.ErrManyAsks):
		return &keys.Problem{Kind: keys.Conflict, Msg: fmt.Sprintf("%d requests of this session are waiting for a person already. Wait for an answer before you ask for more", maxOpenAsks)}
	case err != nil:
		return err
	case got.State == store.AskDenied:
		return &keys.Problem{Kind: keys.Denied, Msg: "a person said no to this login. Do not try again unless the person says so"}
	case got.State == store.AskAllowed:
		return nil
	}
	return &Waiting{Ask: got, New: fresh}
}

// Asks is every card that waits for a person, and whether any has just run
// out.
func (b *Book) Asks() (list []store.LoginAsk, ended bool, err error) {
	if ended, err = b.endOldAsks(); err != nil {
		return nil, false, err
	}
	list, err = b.Store.OpenLoginAsks()
	return list, ended, err
}

// AskEnds is when an open card runs out, in unix milliseconds.
func AskEnds(a store.LoginAsk) int64 { return a.CreatedAt + askFor.Milliseconds() }

// Answer is a person's yes or no to a card. The first answer counts. For a
// card that asks a person to log in, yes is "I logged in": the caller has
// checked that the site agrees.
func (b *Book) Answer(id int64, yes bool, who, device string) (store.LoginAsk, error) {
	if _, err := b.endOldAsks(); err != nil {
		return store.LoginAsk{}, err
	}
	state, action := store.AskDenied, store.LoginDenied
	if yes {
		state, action = store.AskAllowed, store.LoginAllowed
	}
	a, answered, err := b.Store.AnswerLoginAsk(id, state, store.LoginUse{At: b.now(), Action: action, Who: who, Device: device})
	if err != nil {
		return a, err
	}
	if !answered {
		return a, &keys.Problem{Kind: keys.Conflict, Msg: alreadySaid(a)}
	}
	return a, nil
}

// alreadySaid is why a card can no longer be answered.
func alreadySaid(a store.LoginAsk) string {
	if a.AnsweredBy == "" {
		return "this request is over: nobody answered in time, or the login was changed"
	}
	word := "yes"
	if a.State == store.AskDenied {
		word = "no"
	}
	return a.AnsweredBy + " has answered this already: " + word
}

// Hold gives a session a login it may use: from now its browser calls are
// passed on. A login that asks a person first takes the session's yes with
// it; without one it is a NeedsTouch Problem, which no caller should see
// (Ask comes first).
func (b *Book) Hold(l store.Login, c Caller, why string) error {
	now := b.now()
	err := b.Store.HoldLogin(c.PaneID, l.ID, now-allowedFor.Milliseconds(), store.LoginUse{
		Name: l.Name, KeyScope: l.KeyScope, At: now, Action: store.LoginUsed, Who: c.Who, PaneID: c.PaneID, WorkspaceID: c.WorkspaceID, Note: why})
	if errors.Is(err, store.ErrLoginAsks) {
		return &keys.Problem{Kind: keys.Denied, Msg: l.Name + " asks a person first, and nobody has allowed this session to use it"}
	}
	b.forget()
	return err
}

// Release ends a session's use of a login, and says whether it had one.
func (b *Book) Release(l store.Login, c Caller) (bool, error) {
	return b.Store.ReleaseLogin(c.PaneID, l.ID, store.LoginUse{Name: l.Name, KeyScope: l.KeyScope, At: b.now(), Action: store.LoginReleased, Who: c.Who, PaneID: c.PaneID, WorkspaceID: c.WorkspaceID})
}

// Gone ends everything of a pane whose session is no more: its cards and
// what it held. It says whether anything changed.
func (b *Book) Gone(paneID string) (bool, error) {
	return b.Store.EndPaneLoginAsks(paneID, b.now())
}

// Stale ends a session's yes of one kind for a login: a person said they
// logged in, and the site says otherwise now, so the next request asks
// again.
func (b *Book) Stale(l store.Login, kind string, c Caller) error {
	return b.Store.EndLoginYes(c.PaneID, l.ID, kind, b.now())
}
