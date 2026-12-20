package api

// Cards of saved logins: a session's `login use` waits (logins_pane.go)
// until a person has done what a card asks (internal/logins asks.go has the
// rules). One kind asks them to log in on the site; the other asks whether
// the session may use a login marked "Ask me first".
//
//	GET  /v1/login-asks       {asks, origin, cannot}: what waits for a person, oldest first
//	POST /v1/login-asks/{id}  {do} -> {state, message}
//
// do is "open" (show the site's page in the login's browser on the server's
// screen, for a person to log in on over VNC), "done" (I logged in: ccmux
// asks chrome-pool, and only a signed-in site ends the card), "allow" (a
// card that asks for the use) or "no".
//
// Reading is for whoever may manage the keys. Answering is for a key person
// at the page, exactly as for a key's "Ask me first" (keyasks.go): a login
// the tailnet vouches for, on another device than this machine, at the
// daemon's own address. So nothing a session can do from here answers its
// own card.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// loginAsksChanged wakes the requests that wait, and the pages that show
// cards.
func (s *Server) loginAsksChanged() {
	s.logins.answered.ring()
	s.mgr.LoginAsksChanged()
}

// loginPersonRoute is personRoute for a daemon that keeps logins.
func (s *Server) loginPersonRoute(do func(http.ResponseWriter, *http.Request, personCall) (any, error)) http.HandlerFunc {
	route := s.personRoute(do)
	return func(w http.ResponseWriter, r *http.Request) {
		if s.loginsReady(w) {
			route(w, r)
		}
	}
}

// loginAskView is a card as the page shows it.
type loginAskView struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind"` // login: log in on the site; use: allow the use
	SessionID   string `json:"sessionId,omitempty"`
	WorkspaceID string `json:"workspaceId"`
	Project     string `json:"project"`
	Who         string `json:"who"`
	Name        string `json:"name"`
	Site        string `json:"site"`
	Address     string `json:"address"`
	Why         string `json:"why,omitempty"`
	CreatedAt   int64  `json:"createdAt"`
	EndsAt      int64  `json:"endsAt"`
}

// listLoginAsks is every card whose session is still there. cannot is why
// this caller may not answer, "" when they may from the page at origin.
func (s *Server) listLoginAsks(r *http.Request, _ keyCall) (int, any, error) {
	list, ended, err := s.logins.book.Asks()
	if err != nil {
		return 0, nil, err
	}
	if ended {
		s.loginAsksChanged()
	}
	out := []loginAskView{}
	for _, a := range list {
		if ws := s.mgr.Workspace(s.mgr.WorkspaceForPane(a.PaneID)); ws != nil {
			out = append(out, loginAskView{ID: a.ID, Kind: a.Kind, SessionID: a.SessionID, WorkspaceID: ws.ID, Project: ws.Name, Who: a.Who,
				Name: a.Name, Site: siteOfAddress(a.Address), Address: a.Address, Why: a.Why, CreatedAt: a.CreatedAt, EndsAt: logins.AskEnds(a)})
		}
	}
	origin, cannot := s.mayAnswer(r)
	return http.StatusOK, map[string]any{"asks": out, "origin": origin, "cannot": cannot}, nil
}

// What a person may do with a card, by its word.
var loginAskMoves = map[string]func(*Server, context.Context, store.LoginAsk, personCall) (string, error){
	"open":  (*Server).openLoginPage,
	"done":  (*Server).loggedIn,
	"allow": (*Server).allowLoginUse,
	"no":    (*Server).denyLogin,
}

func (s *Server) answerLoginAsk(_ http.ResponseWriter, r *http.Request, c personCall) (any, error) {
	id, err := keyID(r)
	if err != nil {
		return nil, missing("that request is gone")
	}
	var in struct{ Do string }
	if err := readKeyBody(r, &in); err != nil {
		return nil, err
	}
	move, ok := loginAskMoves[in.Do]
	if !ok {
		return nil, &keys.Problem{Kind: keys.Invalid, Msg: `say what to do: {do: "open"}, {do: "done"}, {do: "allow"} or {do: "no"}`}
	}
	a, err := s.logins.book.Store.LoginAsk(id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("that request is gone")
	}
	if err != nil {
		return nil, err
	}
	message, err := move(s, r.Context(), a, c)
	s.loginAsksChanged() // also when somebody else was first: this page is behind
	if err != nil {
		return nil, err
	}
	after, err := s.logins.book.Store.LoginAsk(id)
	if err != nil {
		return nil, err
	}
	return map[string]string{"state": after.State, "message": message}, nil
}

// stillOpen refuses a card that was answered or ran out, and one of the
// other kind than a move is for.
func stillOpen(a store.LoginAsk, kind string) error {
	if a.State != store.AskOpen {
		return &keys.Problem{Kind: keys.Conflict, Msg: "this request is over: it was answered, nobody answered in time, or the login was changed"}
	}
	if kind != "" && a.Kind != kind {
		return &keys.Problem{Kind: keys.Invalid, Msg: "that is not what this request asks for"}
	}
	return nil
}

// openLoginPage shows the site's page in the login's browser on the
// server's screen. The card stays open: the person logs in there and says
// so.
func (s *Server) openLoginPage(ctx context.Context, a store.LoginAsk, c personCall) (string, error) {
	if err := stillOpen(a, store.LoginAskLogin); err != nil {
		return "", err
	}
	l, err := s.logins.book.Get(a.LoginID)
	if err != nil {
		return "", err
	}
	o, err := s.openLogin(ctx, l, c.login, "for "+a.Who)
	if err != nil {
		return "", err
	}
	return openedText(l, o) + " Log in there, then press Done.", nil
}

// openLogin shows a login's site in its browser on the server's screen,
// sending chrome-pool the login first when it does not have it as it is
// here, and notes who did.
func (s *Server) openLogin(ctx context.Context, l *store.Login, who, note string) (logins.Opened, error) {
	if !l.Synced {
		if why := s.sendLogin(ctx, l); why != "" {
			return logins.Opened{}, poolProblem(errors.New(why))
		}
	}
	o, err := s.logins.pool.Open(ctx, l.ID)
	if err != nil {
		return o, poolProblem(err)
	}
	s.logins.book.Note(*l, store.LoginOpened, logins.Caller{Who: who}, note)
	return o, nil
}

// openedText says where the page that was opened is: the server's screen,
// at its address when chrome-pool says it.
func openedText(l *store.Login, o logins.Opened) string {
	at := "on the server's screen"
	if o.Screen != "" {
		at = "on the server's screen (" + o.Screen + ")"
	}
	return "The site is open " + at + ", in the window LOGIN " + l.ID + "."
}

// loggedIn is a person's "I logged in". Their word is not taken for it:
// chrome-pool is asked, and only a site that says signed in ends the card.
func (s *Server) loggedIn(ctx context.Context, a store.LoginAsk, c personCall) (string, error) {
	if err := stillOpen(a, store.LoginAskLogin); err != nil {
		return "", err
	}
	l, err := s.logins.book.Get(a.LoginID)
	if err != nil {
		return "", err
	}
	var st logins.Status
	if l.Check.SignedInSelector == "" {
		if _, st, err = s.detectSignedIn(ctx, l, c.login, nil); err != nil {
			return "", err
		}
	} else if st, err = s.loginStatus(ctx, l); err != nil {
		return "", err
	}
	if !st.SignedIn() {
		return "", &keys.Problem{Kind: keys.Conflict, Msg: notSignedIn(st)}
	}
	if _, err := s.logins.book.Answer(a.ID, true, c.login, c.device); err != nil {
		return "", err
	}
	log.Printf("logins: %s logged in to %s for %s", c.login, a.Name, a.Who)
	s.tellSessionOfAnswer(a, "A person logged in to "+a.Name+". Call login use "+a.Name+" again to get its browser.")
	if !st.LastingCookie {
		return "Signed in. The site set no lasting cookie, so this login ends when its browser next restarts: look for a \"keep me logged in\" box next time.", nil
	}
	return "Signed in.", nil
}

// notSignedIn is why a person's "I logged in" was not taken.
func notSignedIn(st logins.Status) string {
	if st.State == store.LoginSignedOut {
		return "the site still says nobody is signed in. Log in on the server's screen (Open), then press Done again"
	}
	if st.Detail != "" {
		return "ccmux cannot tell whether anyone is signed in: " + st.Detail + ". Check the login's settings, then press Done again"
	}
	return "ccmux cannot tell whether anyone is signed in: the page it checks did not load, or what it looks for there is not on it. Check the login's settings, then press Done again"
}

func (s *Server) allowLoginUse(_ context.Context, a store.LoginAsk, c personCall) (string, error) {
	if err := stillOpen(a, store.LoginAskUse); err != nil {
		return "", err
	}
	if _, err := s.logins.book.Answer(a.ID, true, c.login, c.device); err != nil {
		return "", err
	}
	log.Printf("logins: %s allowed %s to use %s, once", c.login, a.Who, a.Name)
	s.tellSessionOfAnswer(a, "A person allowed this session to use the login "+a.Name+". Call login use "+a.Name+" again within 15 minutes to get its browser.")
	return "Allowed.", nil
}

func (s *Server) denyLogin(_ context.Context, a store.LoginAsk, c personCall) (string, error) {
	if _, err := s.logins.book.Answer(a.ID, false, c.login, c.device); err != nil {
		return "", err
	}
	log.Printf("logins: %s said no to %s for %s", c.login, a.Name, a.Who)
	s.tellSessionOfAnswer(a, "A person said no to the login "+a.Name+". Do not ask for it again unless they say so.")
	return "Denied.", nil
}

// loginSender is who a session reads as the sender of what ccmux tells it
// about a login.
const loginSender = "ccmux logins"

// tellSessionOfAnswer tells a session that its card was answered, when no
// request of it is waiting to hear: its `login use` gave up waiting, and
// nothing else would bring it back. Best effort: the session can always
// ask again.
func (s *Server) tellSessionOfAnswer(a store.LoginAsk, what string) {
	if a.SessionID == "" || s.runners == nil || s.logins.heard(tabOwner{a.PaneID, a.LoginID}) {
		return
	}
	if _, err := s.runners.Send(a.SessionID, what, loginSender); err != nil {
		log.Printf("logins: %s was not told that its request for %s was answered: %v", a.Who, a.Name, err)
	}
}

// loginPushFor is how long the push about a card may take.
const loginPushFor = 30 * time.Second

// tellOfLoginAsk tells people of a new card: the open pages, and one push
// to every device that is subscribed for the session's window, whatever
// page has focus. The push names the project and the site and leads to the
// card; it has no way to answer.
func (s *Server) tellOfLoginAsk(ws *model.Workspace, a store.LoginAsk) {
	log.Printf("logins: %s asks a person for %s (%s)", a.Who, a.Name, a.Kind)
	s.mgr.LoginAsksChanged()
	if s.sender == nil || s.pushStore == nil {
		return
	}
	url := "/threads.html"
	if a.SessionID != "" {
		url = "/threads.html?s=" + a.SessionID
	}
	title, text := ws.Name+" needs a login for "+siteOfAddress(a.Address), a.Who+" needs someone to log in to "+a.Name+". Open it to log in."
	if a.Kind == store.LoginAskUse {
		title, text = ws.Name+" asks to use a login", a.Who+" wants to use the login "+a.Name+". Open it to allow or deny."
	}
	tag := fmt.Sprintf("login-ask-%d", a.ID)
	body, _ := json.Marshal(pushPayload{Title: title, Body: text, Tag: tag, URL: url, State: "page"})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), loginPushFor)
		defer cancel()
		if sent := s.pushToAll(ctx, ws.ID, body, pageTopic(ws.ID, tag), tag, s.windowLogins(ws.ID)); sent == 0 {
			log.Printf("logins: no device took the push about that request")
		}
	}()
}
