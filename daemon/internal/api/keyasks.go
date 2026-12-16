package api

// Keys marked "Ask me first": a session that wants one waits (keys_pane.go)
// until a person allows or denies it here (internal/keys asks.go has the
// rules).
//
//	GET  /v1/key-asks       {asks, origin, cannot}: what waits for a person, oldest first
//	POST /v1/key-asks/{id}  {allow: bool} -> {state}
//
// Reading is for whoever may manage the keys. Answering is for a key person
// at the page, as Copy and Show are (passkeys.go), without the passkey: a
// login the tailnet vouches for, on another device than this machine. So
// nothing a session can do from here answers its own ask: not with the API
// token, not over loopback or this host's own tailnet address, and not from
// a page of its own that a person has open. Nor does the bus have any part
// in it: its permission relay would let another session answer.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/passkeys"
	"ccmux.dev/ccmuxd/internal/store"
)

// bell wakes everyone who waits for something to happen.
type bell struct {
	mu sync.Mutex
	ch chan struct{}
}

// next is closed at the next ring.
func (b *bell) next() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ch == nil {
		b.ch = make(chan struct{})
	}
	return b.ch
}

func (b *bell) ring() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ch != nil {
		close(b.ch)
		b.ch = nil
	}
}

// keyAsksChanged wakes the runs that wait, and the pages that show asks.
func (s *Server) keyAsksChanged() {
	s.keys.answered.ring()
	s.mgr.KeyAsksChanged()
}

// askView is an ask as the page shows it. Nothing in it holds a value.
type askView struct {
	ID          int64      `json:"id"`
	SessionID   string     `json:"sessionId,omitempty"`
	WorkspaceID string     `json:"workspaceId"`
	Project     string     `json:"project"`
	Who         string     `json:"who"`
	Keys        []askedKey `json:"keys"`
	Command     string     `json:"command"`
	Cut         int        `json:"cut,omitempty"` // characters of the command left out at its end
	CreatedAt   int64      `json:"createdAt"`
	EndsAt      int64      `json:"endsAt"`
}

type askedKey struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
	Ask  bool   `json:"ask"`
}

// listKeyAsks is every ask whose session is still there. cannot is why this
// caller may not answer, "" when they may from the page at origin.
func (s *Server) listKeyAsks(r *http.Request, _ keyCall) (int, any, error) {
	list, ended, err := s.keys.book.Asks()
	if err != nil {
		return 0, nil, err
	}
	if ended {
		s.keyAsksChanged()
	}
	out := []askView{}
	for _, a := range list {
		if ws := s.mgr.Workspace(s.mgr.WorkspaceForPane(a.PaneID)); ws != nil {
			out = append(out, viewAsk(ws, a))
		}
	}
	origin, cannot := s.mayAnswer(r)
	return http.StatusOK, map[string]any{"asks": out, "origin": origin, "cannot": cannot}, nil
}

func viewAsk(ws *model.Workspace, a store.KeyAsk) askView {
	v := askView{ID: a.ID, SessionID: a.SessionID, WorkspaceID: ws.ID, Project: ws.Name, Who: a.Who, Command: a.Command, Cut: a.Cut, CreatedAt: a.CreatedAt, EndsAt: keys.AskEnds(a)}
	for _, k := range a.Keys {
		v.Keys = append(v.Keys, askedKey{Name: k.Name, Note: k.Note, Ask: k.Ask})
	}
	return v
}

// mayAnswer is the address an answer is taken from, and the code of why
// this caller may not give one.
func (s *Server) mayAnswer(r *http.Request) (origin, cannot string) {
	if s.passkeys == nil {
		return "", passkeys.NoSite
	}
	_, err := s.personOf(r)
	var no *refused
	if errors.As(err, &no) {
		cannot = no.code
	}
	return s.passkeys.Site().Origin, cannot
}

func (s *Server) answerKeyAsk(_ http.ResponseWriter, r *http.Request, c personCall) (any, error) {
	id, err := keyID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Allow *bool }
	if err := readKeyBody(r, &in); err != nil {
		return nil, err
	}
	if in.Allow == nil {
		return nil, &keys.Problem{Kind: keys.Invalid, Msg: "say whether you allow it: {allow: true} or {allow: false}"}
	}
	a, err := s.keys.book.Answer(id, *in.Allow, c.login, c.device)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, missing("that ask is gone")
	}
	s.keyAsksChanged() // also when somebody else was first: this page is behind
	if err != nil {
		return nil, err
	}
	log.Printf("keys: %s %s %s the use of %s, once", c.login, a.State, a.Who, askedNames(a))
	return map[string]string{"state": a.State}, nil
}

func askedNames(a store.KeyAsk) string {
	names := make([]string, 0, len(a.Keys))
	for _, k := range a.Keys {
		names = append(names, k.Name)
	}
	return strings.Join(names, ", ")
}

// askPushFor is how long the push about an ask may take.
const askPushFor = 30 * time.Second

// tellOfAsk tells people of a new ask: the open pages, and one push to every
// device that is subscribed for the session's window. It ignores focus, as a
// page does (pushPage): a command is waiting. The push names the project and
// the keys and leads to the card; it has no way to answer, and no command.
func (s *Server) tellOfAsk(ws *model.Workspace, a store.KeyAsk) {
	log.Printf("keys: %s asks a person for %s", a.Who, askedNames(a))
	s.mgr.KeyAsksChanged()
	if s.sender == nil || s.pushStore == nil {
		return
	}
	url := "/threads.html?settings=keys" // a session with no conversation is answered there
	if a.SessionID != "" {
		url = "/threads.html?s=" + a.SessionID
	}
	tag := fmt.Sprintf("key-ask-%d", a.ID)
	body, _ := json.Marshal(pushPayload{Title: ws.Name + " asks for a key", Body: a.Who + " wants to use " + askedNames(a) + ". Open it to allow or deny.", Tag: tag, URL: url, State: "page"})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), askPushFor)
		defer cancel()
		if sent := s.pushToAll(ctx, ws.ID, body, pageTopic(ws.ID, tag), tag, s.windowLogins(ws.ID)); sent == 0 {
			log.Printf("keys: no device took the push about that ask")
		}
	}()
}

// windowLogins picks the logins that have a session's window open; nil,
// which is everyone, when nobody has or that is not known. Not the last
// driver alone, as for an alert (alertAudience): anyone may answer, and that
// person may be away.
func (s *Server) windowLogins(wsID string) func(string) bool {
	logins, grouped := s.mgr.WindowOpenLogins(wsID)
	if !grouped || len(logins) == 0 {
		return nil
	}
	return func(login string) bool { return logins[login] }
}
