package logins

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/store"
)

func newBook(t *testing.T) (*Book, *store.SQLite) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Book{Store: st}, st
}

func kindOf(err error) int {
	var p *keys.Problem
	if errors.As(err, &p) {
		return p.Kind
	}
	return 0
}

var (
	repoA  = keys.Scopes("/r/a", "w1")
	repoB  = keys.Scopes("/r/b", "w1")
	agentW = keys.Scopes("", "w1")
	other  = keys.Scopes("/r/c", "w2")
)

func site(name string) store.Login {
	return store.Login{Name: name, Address: "https://www.example.com/login", Check: store.LoginCheck{SignedInSelector: ".avatar"}}
}

func mustAdd(t *testing.T, b *Book, at store.KeyScope, l store.Login) *store.Login {
	t.Helper()
	l.KeyScope = at
	got, err := b.Add(l, nil, "pat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestTheClosestLevelWins(t *testing.T) {
	b, _ := newBook(t)
	repo, window, global := repoA[0], repoA[1], repoA[2]
	g := mustAdd(t, b, global, site("heritage"))
	w := mustAdd(t, b, window, site("heritage"))
	r := mustAdd(t, b, repo, site("heritage"))
	only := mustAdd(t, b, global, site("archive"))

	for name, c := range map[string]struct {
		scopes []store.KeyScope
		want   string
	}{
		"the repo's own":             {repoA, r.ID},
		"another repo of the window": {repoB, w.ID},
		"an agent of the window":     {agentW, w.ID},
		"another window":             {other, g.ID},
	} {
		got, err := b.Find(c.scopes, "heritage")
		if err != nil || got.ID != c.want {
			t.Errorf("%s: got %+v, %v; want %s", name, got, err, c.want)
		}
	}
	if got, err := b.Find(other, "archive"); err != nil || got.ID != only.ID {
		t.Errorf("a login everywhere: %+v, %v", got, err)
	}
	list, err := b.List(repoA)
	if err != nil || len(list) != 4 {
		t.Fatalf("list: %v, %v", list, err)
	}
	for _, e := range list {
		want := map[string]string{g.ID: store.KeyRepo, w.ID: store.KeyRepo}[e.ID]
		if e.ReplacedBy != want {
			t.Errorf("%s (%s) replaced by %q, want %q", e.Name, e.Scope, e.ReplacedBy, want)
		}
	}
}

func TestALoginOfAnotherLevelIsNotFoundAndNotNamed(t *testing.T) {
	b, _ := newBook(t)
	mustAdd(t, b, repoA[0], site("secret-site"))
	mustAdd(t, b, repoB[0], site("mine"))
	_, err := b.Find(repoB, "secret-site")
	if kindOf(err) != keys.Missing {
		t.Fatalf("a login of another repo: %v", err)
	}
	if !strings.Contains(err.Error(), "mine") || strings.Contains(err.Error(), "/r/a") {
		t.Errorf("the refusal names the session's own logins and no other place: %q", err)
	}
}

func TestWhatALoginMayHold(t *testing.T) {
	b, _ := newBook(t)
	form := store.LoginForm{UsernameSelector: "#u", PasswordSelector: "#p", SubmitSelector: "button"}
	check := store.LoginCheck{SignedInSelector: ".me"}
	for name, l := range map[string]store.Login{
		"no name":                 {Address: "https://a.example"},
		"a capital":               {Name: "MyHeritage", Address: "https://a.example"},
		"a name too long":         {Name: strings.Repeat("a", 25), Address: "https://a.example"},
		"no address":              {Name: "a"},
		"an address of a file":    {Name: "a", Address: "file:///etc/passwd"},
		"an address with no host": {Name: "a", Address: "https://"},
		"a script as address":     {Name: "a", Address: "javascript:alert(1)"},
		"a check that is no page": {Name: "a", Address: "https://a.example", Check: store.LoginCheck{URL: "about:blank", SignedInSelector: ".me"}},
		"a selector of two lines": {Name: "a", Address: "https://a.example", Check: store.LoginCheck{SignedInSelector: "a\nb"}},
		"a key that is no name":   {Name: "a", Address: "https://a.example", Check: check, Form: form, PasswordKey: "not a name"},
		"half a form":             {Name: "a", Address: "https://a.example", Check: check, Form: store.LoginForm{PasswordSelector: "#p", SubmitSelector: "button"}},
	} {
		l.KeyScope = repoA[2]
		if _, err := b.Add(l, nil, "pat"); kindOf(err) != keys.Invalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Empty signedInSelector and passwordKey without form selectors are allowed
	// (selectors can be auto-detected later).
	minimal, err := b.Add(store.Login{KeyScope: repoA[2], Name: "minimal", Address: "https://min.example/login", PasswordKey: "MIN_PASS"}, nil, "pat")
	if err != nil || minimal.Check.SignedInSelector != "" || minimal.PasswordKey != "MIN_PASS" {
		t.Fatalf("minimal login without selectors: %+v, %v", minimal, err)
	}
	ok := store.Login{KeyScope: repoA[2], Name: "my-heritage-2", Address: " https://www.myheritage.se/ ", Check: check, Form: form, Username: " pat@example.com ", PasswordKey: "SITE_PASSWORD"}
	got, err := b.Add(ok, nil, "pat")
	if err != nil {
		t.Fatal(err)
	}
	if got.Address != "https://www.myheritage.se/" || got.Username != "pat@example.com" || got.State != store.LoginUnknown {
		t.Errorf("kept as: %+v", got)
	}
	if !strings.HasPrefix(got.ID, "my-heritage-2-") || len(got.ID) > 40 || !nameShape.MatchString(got.ID) {
		t.Errorf("its id %q is not a door's name", got.ID)
	}
	if _, err := b.Add(ok, nil, "pat"); kindOf(err) != keys.Conflict {
		t.Errorf("a second of the name on the level: %v", err)
	}
}

func TestAChangeIsCheckedAndEndsTheCards(t *testing.T) {
	b, _ := newBook(t)
	l := mustAdd(t, b, repoA[0], site("heritage"))
	c := Caller{Who: "app", PaneID: "p1", WorkspaceID: "ws1"}
	var w *Waiting
	if err := b.Ask(*l, store.LoginAskLogin, c, "to read the tree"); !errors.As(err, &w) || !w.New {
		t.Fatalf("the first request makes a card: %v", err)
	}
	bad := "ftp://x"
	if _, err := b.Change(l.ID, store.LoginChange{Address: &bad}, "pat"); kindOf(err) != keys.Invalid {
		t.Errorf("a bad address: %v", err)
	}
	if _, err := b.Change(l.ID, store.LoginChange{}, "pat"); kindOf(err) != keys.Invalid {
		t.Errorf("nothing to change: %v", err)
	}
	to := " https://www.example.org/ "
	got, err := b.Change(l.ID, store.LoginChange{Address: &to}, "pat")
	if err != nil || got.Address != "https://www.example.org/" {
		t.Fatalf("change: %+v, %v", got, err)
	}
	if kept, _ := b.Get(l.ID); kept.Address != "https://www.example.org/" || kept.Synced {
		t.Errorf("kept as %+v", kept)
	}
	if list, _, _ := b.Asks(); len(list) != 0 {
		t.Errorf("the card outlived the change: %+v", list)
	}
	if _, err := b.Change("nope", store.LoginChange{Address: &to}, "pat"); kindOf(err) != keys.Missing {
		t.Errorf("a login that is gone: %v", err)
	}
}

func TestALoginThatAsksKeepsItsMarkAndItsSite(t *testing.T) {
	b, _ := newBook(t)
	l := site("heritage")
	l.Ask = true
	got := mustAdd(t, b, repoA[0], l)
	off, to := false, "https://evil.example/"
	for name, c := range map[string]store.LoginChange{"switching it off": {Ask: &off}, "another site": {Address: &to}} {
		if _, err := b.Change(got.ID, c, "a session"); kindOf(err) != keys.NeedsTouch {
			t.Errorf("%s without a passkey: %v", name, err)
		}
	}
	if kept, _ := b.Get(got.ID); !kept.Ask || kept.Address != l.Address {
		t.Fatalf("the refused changes left a mark: %+v", kept)
	}
	if _, err := b.Change(got.ID, store.LoginChange{Ask: &off, Address: &to, Unlocked: true}, "pat"); err != nil {
		t.Errorf("with a passkey: %v", err)
	}
	uses, _ := b.Uses(repoA)
	var actions []string
	for _, u := range uses {
		actions = append(actions, u.Action)
	}
	if strings.Join(actions, " ") != "ask-off changed added" {
		t.Errorf("the use log: %v", actions)
	}
}

func TestThePasswordKeyIsLookedForOnTheLoginsOwnLevelAndWider(t *testing.T) {
	window := store.Login{KeyScope: repoA[1]}
	if got := KeyLevels(window, repoA); len(got) != 2 || got[0] != repoA[1] || got[1] != repoA[2] {
		t.Errorf("a window's login in a repo's session: %v", got)
	}
	if got := KeyLevels(store.Login{KeyScope: repoA[0]}, repoA); len(got) != 3 {
		t.Errorf("a repo's login: %v", got)
	}
	if got := KeyLevels(store.Login{KeyScope: repoA[2]}, repoA); len(got) != 1 || got[0].Scope != store.KeyGlobal {
		t.Errorf("a login everywhere: %v", got)
	}
}

// clock is a Book's time, moved by hand.
type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

func TestACardsLife(t *testing.T) {
	b, _ := newBook(t)
	ck := &clock{time.UnixMilli(1_000_000)}
	b.Now = ck.now
	l := mustAdd(t, b, repoA[0], site("heritage"))
	c := Caller{Who: "app", PaneID: "p1", WorkspaceID: "ws1", SessionID: "s1"}
	var w *Waiting
	if err := b.Ask(*l, store.LoginAskLogin, c, "to read the tree"); !errors.As(err, &w) || !w.New || w.Ask.Why != "to read the tree" || w.Ask.Address != l.Address {
		t.Fatalf("a new card: %v", err)
	}
	first := w.Ask.ID
	if err := b.Ask(*l, store.LoginAskLogin, c, "again"); !errors.As(err, &w) || w.New || w.Ask.ID != first {
		t.Fatalf("the same request again shares the card: %+v, %v", w, err)
	}
	if err := b.Ask(*l, store.LoginAskLogin, Caller{Who: "other", PaneID: "p2"}, ""); !errors.As(err, &w) || !w.New {
		t.Fatalf("another session has a card of its own: %v", err)
	}
	if _, err := b.Answer(first, false, "pat", "iPhone"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Answer(first, true, "kim", "Mac"); kindOf(err) != keys.Conflict || !strings.Contains(err.Error(), "pat has answered this already: no") {
		t.Errorf("a second answer: %v", err)
	}
	if err := b.Ask(*l, store.LoginAskLogin, c, ""); kindOf(err) != keys.Denied {
		t.Errorf("after a no: %v", err)
	}
	ck.at = ck.at.Add(deniedFor + time.Second)
	if err := b.Ask(*l, store.LoginAskLogin, c, ""); !errors.As(err, &w) || !w.New {
		t.Fatalf("ten minutes after a no it may ask again: %v", err)
	}
	if _, err := b.Answer(w.Ask.ID, true, "pat", "iPhone"); err != nil {
		t.Fatal(err)
	}
	if err := b.Ask(*l, store.LoginAskLogin, c, ""); err != nil {
		t.Errorf("after a yes: %v", err)
	}
	if err := b.Stale(*l, store.LoginAskUse, c); err != nil {
		t.Fatal(err)
	}
	if err := b.Ask(*l, store.LoginAskLogin, c, ""); err != nil {
		t.Errorf("a yes of another kind was ended: %v", err)
	}
	if err := b.Stale(*l, store.LoginAskLogin, c); err != nil {
		t.Fatal(err)
	}
	if err := b.Ask(*l, store.LoginAskLogin, c, ""); !errors.As(err, &w) || !w.New {
		t.Fatalf("a yes the site no longer agrees with asks again: %v", err)
	}
	if _, err := b.Answer(w.Ask.ID, true, "pat", "iPhone"); err != nil {
		t.Fatal(err)
	}
	ck.at = ck.at.Add(allowedFor + time.Second)
	if err := b.Ask(*l, store.LoginAskLogin, c, ""); !errors.As(err, &w) || !w.New {
		t.Errorf("a yes nobody used is over after 15 minutes: %v", err)
	}
	ck.at = ck.at.Add(askFor + time.Second)
	list, ended, err := b.Asks()
	if err != nil || !ended || len(list) != 0 {
		t.Errorf("a card nobody answers ends after an hour: %v, %v, %v", list, ended, err)
	}
	if _, err := b.Answer(w.Ask.ID, true, "pat", ""); kindOf(err) != keys.Conflict {
		t.Errorf("answering a card that is over: %v", err)
	}
}

func TestASessionHasAtMostFiveCardsOpen(t *testing.T) {
	b, _ := newBook(t)
	c := Caller{Who: "app", PaneID: "p1"}
	for i := range maxOpenAsks {
		l := mustAdd(t, b, repoA[0], site("site-"+string(rune('a'+i))))
		var w *Waiting
		if err := b.Ask(*l, store.LoginAskLogin, c, ""); !errors.As(err, &w) {
			t.Fatal(err)
		}
	}
	l := mustAdd(t, b, repoA[0], site("one-more"))
	if err := b.Ask(*l, store.LoginAskLogin, c, ""); kindOf(err) != keys.Conflict {
		t.Errorf("a sixth card: %v", err)
	}
}

func TestALoginThatAsksIsHeldOnlyAfterAYes(t *testing.T) {
	b, st := newBook(t)
	l := site("heritage")
	l.Ask = true
	got := mustAdd(t, b, repoA[0], l)
	c := Caller{Who: "app", PaneID: "p1", WorkspaceID: "ws1"}
	if err := b.Hold(*got, c, "why"); kindOf(err) != keys.Denied {
		t.Fatalf("a hold with no yes: %v", err)
	}
	if held, _ := st.LoginHeld("p1", got.ID); held {
		t.Fatal("the refused hold was made")
	}
	var w *Waiting
	if err := b.Ask(*got, store.LoginAskUse, c, "why"); !errors.As(err, &w) {
		t.Fatal(err)
	}
	if _, err := b.Answer(w.Ask.ID, true, "pat", "Mac"); err != nil {
		t.Fatal(err)
	}
	if err := b.Hold(*got, Caller{Who: "other", PaneID: "p2"}, ""); kindOf(err) != keys.Denied {
		t.Errorf("the yes was for another session: %v", err)
	}
	if err := b.Hold(*got, c, "why"); err != nil {
		t.Fatalf("a hold after the yes: %v", err)
	}
	if err := b.Hold(*got, c, "why"); err != nil {
		t.Errorf("a session that holds it needs no second yes: %v", err)
	}
	if kept, _ := b.Get(got.ID); kept.LastUsedBy != "app" || kept.LastUsed == 0 {
		t.Errorf("last used: %+v", kept)
	}
	if released, err := b.Release(*got, c); err != nil || !released {
		t.Fatalf("release: %v, %v", released, err)
	}
	if released, _ := b.Release(*got, c); released {
		t.Error("a second release found a hold")
	}
	if err := b.Hold(*got, c, ""); kindOf(err) != keys.Denied {
		t.Errorf("the yes was good for one hold: %v", err)
	}
}

func TestAPersonWhoLoggedInHasAllowedTheSession(t *testing.T) {
	b, _ := newBook(t)
	l := site("heritage")
	l.Ask = true
	got := mustAdd(t, b, repoA[0], l)
	c := Caller{Who: "app", PaneID: "p1"}
	var w *Waiting
	if err := b.Ask(*got, store.LoginAskLogin, c, ""); !errors.As(err, &w) {
		t.Fatal(err)
	}
	if _, err := b.Answer(w.Ask.ID, true, "pat", "Mac"); err != nil {
		t.Fatal(err)
	}
	if err := b.Hold(*got, c, ""); err != nil {
		t.Errorf("a hold after a person logged in for the session: %v", err)
	}
}

func TestAPlainLoginIsHeldAtOnceAndAGoneSessionHoldsNothing(t *testing.T) {
	b, st := newBook(t)
	l := mustAdd(t, b, repoA[0], site("heritage"))
	c := Caller{Who: "app", PaneID: "p1"}
	if err := b.Hold(*l, c, ""); err != nil {
		t.Fatal(err)
	}
	var w *Waiting
	if err := b.Ask(*l, store.LoginAskLogin, c, ""); !errors.As(err, &w) {
		t.Fatal(err)
	}
	if changed, err := b.Gone("p1"); err != nil || !changed {
		t.Fatalf("gone: %v, %v", changed, err)
	}
	if held, _ := st.LoginHeld("p1", l.ID); held {
		t.Error("a gone session still holds the login")
	}
	if list, _, _ := b.Asks(); len(list) != 0 {
		t.Errorf("a gone session's card is still open: %+v", list)
	}
	if changed, _ := b.Gone("p1"); changed {
		t.Error("nothing was left to end")
	}
	if err := b.Hold(*l, c, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Delete(l.ID, "pat"); err != nil {
		t.Fatal(err)
	}
	if holds, _ := st.LoginHolds(""); len(holds) != 0 {
		t.Errorf("a deleted login is still held: %+v", holds)
	}
}
