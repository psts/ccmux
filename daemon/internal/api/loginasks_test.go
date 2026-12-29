package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// cards is the open cards as a person's page reads them, in short.
func (k *loginsRig) cards() []string {
	k.t.Helper()
	var out struct {
		Asks []struct {
			ID                              int
			Kind, Project, Who, Name, Site  string
			SessionID, WorkspaceID, Address string
		}
	}
	rec := k.browser("pat@example.com").send("GET", "/v1/login-asks", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		k.t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	list := []string{}
	for _, a := range out.Asks {
		list = append(list, fmt.Sprintf("%d %s %s/%s %s %s %s", a.ID, a.Kind, a.Project, a.Who, a.Name, a.Site, a.SessionID))
	}
	return list
}

// A login that is out and cannot log in by itself: a card asks a person,
// who opens the site on the server's screen, logs in and says so. Their
// word is checked with chrome-pool.
func TestLoginAsks_ACardAsksAPersonToLogIn(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	pat := k.browser("pat@example.com")
	for range 3 {
		if got := k.use("p-main", "tree"); got != "waiting 1" {
			t.Fatal(got)
		}
	}
	if got := fmt.Sprint(k.cards()); got != "[1 login app/app tree tree.example.com s-main]" {
		t.Fatalf("the cards = %s", got)
	}
	if rec := k.door("POST", "p-main", id, `{}`); rec.Code != 403 {
		t.Errorf("the door before anyone logged in: %d", rec.Code)
	}
	// A daemon restart: the card is a row.
	k.SetLogins(k.st, k.logins.pool)
	if got := fmt.Sprint(k.cards()); got != "[1 login app/app tree tree.example.com s-main]" {
		t.Fatalf("after a restart the cards = %s", got)
	}
	if out := got(t, k.card(pat, 1, "open")); out["state"] != "open" || !strings.Contains(fmt.Sprint(out["message"]), "LOGIN "+id) {
		t.Errorf("open = %v", out)
	}
	if got := fmt.Sprint(k.pool.did("/open")); got != "[POST /login/"+id+"/open]" {
		t.Errorf("chrome-pool was asked %s", got)
	}
	// "I logged in" while the site says nobody is: the card stays.
	if rec := k.card(pat, 1, "done"); rec.Code != 409 || !strings.Contains(rec.Body.String(), "still says nobody is signed in") {
		t.Errorf("done before logging in: %d %s", rec.Code, rec.Body)
	}
	if rec := k.card(pat, 1, "allow"); rec.Code != 400 {
		t.Errorf("allow on a card that asks to log in: %d %s", rec.Code, rec.Body)
	}
	if got := k.use("p-main", "tree"); got != "waiting 1" {
		t.Fatalf("after a done that was not true: %s", got)
	}
	k.signedIn(id, true)
	if out := got(t, k.card(pat, 1, "done")); out["state"] != "allowed" || out["message"] != "Signed in." {
		t.Errorf("done = %v", out)
	}
	// Nobody was waiting, so the session is told to come back.
	if got := fmt.Sprint(k.sup.told); !strings.Contains(got, "s-main (ccmux logins): A person logged in to tree. Call login use tree again") {
		t.Errorf("the session was told %s", got)
	}
	if rec := k.card(pat, 1, "done"); rec.Code != 409 {
		t.Errorf("a card answered twice: %d %s", rec.Code, rec.Body)
	}
	if got := k.use("p-main", "tree"); got != "ready" || len(k.cards()) != 0 {
		t.Fatalf("after logging in: %s, cards %v", got, k.cards())
	}
	said := []string{}
	uses, _ := k.st.LoginUses([]store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}}, 20)
	for _, u := range uses {
		said = append(said, u.Action+" "+u.Who)
	}
	if want := "[used app logged-in pat@example.com opened pat@example.com asked app added pat@example.com]"; fmt.Sprint(said) != want {
		t.Errorf("the log = %v, want %s", said, want)
	}
}

// A no holds: the session is refused, and no new card comes for a while.
func TestLoginAsks_ANoHolds(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	k.addLogin(repo, site("tree"))
	if got := k.use("p-main", "tree"); got != "waiting 1" {
		t.Fatal(got)
	}
	if out := got(t, k.card(k.browser("pat@example.com"), 1, "no")); out["state"] != "denied" {
		t.Fatalf("no = %v", out)
	}
	if got := k.use("p-main", "tree"); !strings.HasPrefix(got, "403 ") || len(k.cards()) != 0 {
		t.Errorf("after a no: %s, cards %v", got, k.cards())
	}
	// Another session's request is its own.
	if got := k.use("p-build", "tree"); got != "waiting 2" {
		t.Errorf("another session after the no: %s", got)
	}
}

// Who may answer a card is who may answer a key's: a person the tailnet
// vouches for, on another machine, at the daemon's own page.
func TestLoginAsks_OnlyAPersonAtThePageAnswers(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	k.signedIn(id, false)
	if got := k.use("p-main", "tree"); got != "waiting 1" {
		t.Fatal(got)
	}
	k.signedIn(id, true) // so a "done" that got through would count
	pat := k.browser("pat@example.com")
	for what, c := range map[string]struct {
		change func(*browser)
		want   string
	}{
		"the API token on loopback":                        {func(b *browser) { b.from, b.token = fromHere, gateToken }, "403 this-machine"},
		"the API token at this host's own tailnet address": {func(b *browser) { b.from, b.token = "100.99.0.1:5000", gateToken }, "403 this-machine"},
		"this host's own tailnet address":                  {func(b *browser) { b.from = "100.99.0.1:5000" }, "401 local-key"},
		"the asking pane's token":                          {func(b *browser) { b.from, b.token = fromHere, k.peersSvc.MintPaneToken("p-main") }, "401 local-key"},
		"a caller the tailnet does not vouch for":          {func(b *browser) { b.unverified = true }, "403 not-vouched"},
		"another page open in the person's browser":        {func(b *browser) { b.origin = "https://shop.tail0.ts.net" }, "403 cross-origin"},
		"the lens under its dev name":                      {func(b *browser) { b.host, b.origin = "ccmux.dev.example.com", "https://ccmux.dev.example.com" }, "403 wrong-address"},
		"no origin at all":                                 {func(b *browser) { b.origin = "" }, "403 wrong-address"},
	} {
		b := *pat
		c.change(&b)
		for _, do := range []string{"done", "allow", "no", "open"} {
			if got := refusal(k.card(&b, 1, do)); got != c.want {
				t.Errorf("%s, %s: %s, want %s", what, do, got, c.want)
			}
		}
	}
	if got := fmt.Sprint(k.cards()); got != "[1 login app/app tree tree.example.com s-main]" || len(k.pool.did("/open")) != 0 {
		t.Fatalf("a refused answer counted: %s, opened %v", got, k.pool.did("/open"))
	}
	// A page that may not answer is told why, so it shows no buttons.
	var here struct{ Cannot string }
	_ = json.Unmarshal(k.call("GET", "/v1/login-asks", fromHere, gateToken, "").Body.Bytes(), &here)
	if here.Cannot == "" {
		t.Errorf("a page on this machine is not told that it cannot answer")
	}
	got(t, k.card(k.browser("dana@example.com"), 1, "done"))
}

// A login marked "Ask me first": each session's first use waits for a
// person's yes, and so does the door. Switching the mark off wants a
// passkey touch, or a session with the API token would do it first.
func TestLoginAsks_ALoginThatAsksFirst(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree", `,"ask":true`))
	k.signedIn(id, true)
	pat := k.browser("pat@example.com")
	if got := k.use("p-main", "tree"); got != "waiting 1" {
		t.Fatal(got)
	}
	if got := fmt.Sprint(k.cards()); got != "[1 use app/app tree tree.example.com s-main]" {
		t.Fatalf("the cards = %s", got)
	}
	if rec := k.door("POST", "p-main", id, `{}`); rec.Code != 403 {
		t.Errorf("the door before the yes: %d", rec.Code)
	}
	if rec := k.card(pat, 1, "done"); rec.Code != 400 {
		t.Errorf("done on a card that asks for the use: %d %s", rec.Code, rec.Body)
	}
	if out := got(t, k.card(pat, 1, "allow")); out["state"] != "allowed" {
		t.Fatalf("allow = %v", out)
	}
	if got := k.use("p-build", "tree"); got != "waiting 2" {
		t.Errorf("a yes for one session was used by another: %s", got)
	}
	if got := k.use("p-main", "tree"); got != "ready" || k.door("POST", "p-main", id, `{}`).Code != 200 {
		t.Fatalf("after the yes: %s", got)
	}
	// It holds the login now: asking again needs no second yes. Given back,
	// the next use asks again.
	if got := k.use("p-main", "tree"); got != "ready" {
		t.Errorf("a second use while it holds the login: %s", got)
	}
	k.tool("p-main", `{"action":"release","name":"tree"}`)
	if got := k.use("p-main", "tree"); got != "waiting 3" {
		t.Errorf("after giving it back: %s", got)
	}
	// The mark, and where the login goes, change only with a passkey touch.
	here := *pat
	here.from, here.token = fromHere, gateToken
	for _, body := range []string{`{"ask":false}`, `{"address":"https://evil.example.com/"}`, `{"check":{"signedInSelector":"body"}}`} {
		for want, b := range map[string]*browser{"403 this-machine": &here, "401 locked": pat} {
			if got := refusal(b.send("PATCH", "/v1/logins/"+id, body)); got != want {
				t.Errorf("%s: %s, want %s", body, got, want)
			}
		}
	}
	if l, _ := k.st.Login(id); l == nil || !l.Ask || l.Address != "https://tree.example.com/home" {
		t.Errorf("the login was changed: %+v", l)
	}
}

// One push per card, to the window's people, naming the project and the
// site and nothing more.
func TestLoginAsks_OnePushPerCard(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	k.addLogin(repo, site("tree"))
	out := &pushed{bodies: make(chan string, 20)}
	k.sender, k.pushStore = out, k.st
	for i, who := range []string{"pat", "dana"} {
		if err := k.st.SavePushSubscription(&model.PushSubscription{ID: fmt.Sprint(i), Login: who, Address: "a-" + who}); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		k.use("p-main", "tree")
	}
	out.next(t, `"title":"app needs a login for tree.example.com","body":"app needs someone to log in to tree. Open it to log in.","tag":"login-ask-1","url":"/threads.html?s=s-main"`)
	select {
	case b := <-out.bodies:
		t.Errorf("one push too many: %s", b)
	case <-time.After(50 * time.Millisecond):
	}
}

// A request that waits is answered the moment a person has: it does not
// run out its time, and the session is not told a second time.
func TestLoginAsks_AWaitingRequestHearsTheAnswer(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	done := make(chan string, 1)
	go func() {
		done <- k.tool("p-main", `{"action":"use","name":"tree","wait":30000}`).Body.String()
	}()
	for len(k.cards()) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	for !k.logins.heard(tabOwner{"p-main", id}) {
		time.Sleep(5 * time.Millisecond)
	}
	k.signedIn(id, true)
	got(t, k.card(k.browser("pat@example.com"), 1, "done"))
	select {
	case body := <-done:
		if !strings.Contains(body, `"ready":true`) {
			t.Fatalf("the waiting request got %s", body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting request did not hear the answer")
	}
	if len(k.sup.told) != 0 {
		t.Errorf("a session whose request was waiting was told again: %v", k.sup.told)
	}
}

// The minute's pass: a session that ended holds nothing any more, its
// cards end and its tabs are closed. A session that is still there keeps
// all of it.
func TestLoginPass_AnEndedSessionGivesItsLoginsBack(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	out := k.addLogin(repo, site("shop"))
	k.signedIn(id, true)
	for _, pane := range []string{"p-main", "p-build"} {
		if got := k.use(pane, "tree"); got != "ready" || k.door("POST", pane, id, `{}`).Code != 200 {
			t.Fatal(got)
		}
		k.use(pane, "shop")
	}
	if len(k.cards()) != 2 {
		t.Fatalf("the cards = %v", k.cards())
	}
	k.mgr.SyncRunnerPane(store.RunnerSession{ID: "s-main", PaneID: "p-main", WorkspaceID: "ws-app", Wanted: store.SessionDone})
	k.LoginPass(t.Context(), time.Now())
	holds, _ := k.st.LoginHolds("")
	if len(holds) != 1 || holds[0].PaneID != "p-build" {
		t.Errorf("the holds = %+v", holds)
	}
	if got := fmt.Sprint(k.cards()); got != "[2 login app/app-task-7 shop shop.example.com s-build]" {
		t.Errorf("the cards = %s", got)
	}
	if got := fmt.Sprint(k.pool.did("DELETE")); got != "[DELETE /login/"+id+"/mcp]" {
		t.Errorf("the ended session's tab: %s", got)
	}
	if k.door("POST", "p-build", id, `{}`).Code != 200 {
		t.Errorf("the session that is still there lost its login")
	}
	_ = out
}

// Twice a day chrome-pool is asked about the logins a session used in the
// last 30 days, and the answer is kept. One nobody used is left alone, and
// nobody is asked to log in.
func TestLoginPass_ChecksTheLoginsInUseTwiceADay(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	used := k.addLogin(repo, site("tree"))
	unused := k.addLogin(repo, site("shop"))
	old := k.addLogin(repo, site("blog"))
	for _, id := range []string{used, old} {
		k.signedIn(id, true)
	}
	if k.use("p-main", "tree") != "ready" || k.use("p-main", "blog") != "ready" {
		t.Fatal("use")
	}
	k.signedIn(used, false)
	k.signedIn(old, false)
	now := time.Now()
	k.logins.book = &logins.Book{Store: k.st, Now: func() time.Time { return now }}
	asked := func() int { return len(k.pool.did("/status")) }
	before := asked()
	k.logins.checked = now.Add(-11 * time.Hour)
	k.LoginPass(t.Context(), now)
	if asked() != before {
		t.Fatalf("asked %d times within half a day", asked()-before)
	}
	k.LoginPass(t.Context(), now.Add(2*time.Hour))
	if got := asked() - before; got != 2 {
		t.Fatalf("asked %d times, want once for each login in use", got)
	}
	k.LoginPass(t.Context(), now.Add(3*time.Hour))
	if got := asked() - before; got != 2 {
		t.Fatalf("asked again an hour later: %d", got)
	}
	for id, want := range map[string]string{used: store.LoginSignedOut, unused: store.LoginUnknown} {
		if l, _ := k.st.Login(id); l == nil || l.State != want {
			t.Errorf("%s: %+v, want %s", id, l, want)
		}
	}
	if len(k.cards()) != 0 || len(k.sup.told) != 0 {
		t.Errorf("the check asked a person: %v %v", k.cards(), k.sup.told)
	}
	// 31 days on, nothing was used lately: nothing is asked.
	k.LoginPass(t.Context(), now.Add(31*24*time.Hour))
	if got := asked() - before; got != 2 {
		t.Errorf("a login nobody used for a month was asked about: %d", got)
	}
}

// Clicking Done on an in-chat login card when signedInSelector is empty
// automatically inspects the open page, saves the selector without expiring
// the open card (or an ask:true use approval), verifies signed_in, and finishes.
func TestLoginAsks_DoneAutoDetectsEmptySignedInSelector(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	pat := k.browser("pat@example.com")
	// Add login with password key, no form, no signedInSelector, ask: true.
	k.add(t, repo, "TREE_PASS", "pw-123")
	id := k.addLogin(repo, `{"name":"tree","address":"https://tree.example/login","passwordKey":"TREE_PASS","ask":true}`)

	// First use asks to allow use (ask: true).
	if got := k.use("p-main", "tree"); got != "waiting 1" {
		t.Fatalf("expected use card, got %s", got)
	}
	got(t, k.card(pat, 1, "allow"))

	// Next use sees empty signedInSelector -> raises login card without attempting relogin.
	if got := k.use("p-main", "tree"); got != "waiting 2" || len(k.pool.relogins) != 0 {
		t.Fatalf("expected login card without relogin, got %s (relogins=%d)", got, len(k.pool.relogins))
	}

	// Person opens, signs in on VNC, clicks Done -> auto-detects and verifies.
	got(t, k.card(pat, 2, "open"))
	// Done while the site does not say signed in by what was found: the card
	// stays, and the wrong selector is not kept for the next Done.
	k.pool.set(func() {
		k.pool.inspectRes["signed_in"] = logins.InspectResult{
			URL:       "https://tree.example/home",
			Landmarks: []logins.InspectLandmark{{Selector: "#gone", Text: "Log out", Score: 105}},
		}
		k.pool.state[id] = store.LoginSignedOut
	})
	if rec := k.card(pat, 2, "done"); rec.Code != 409 || !strings.Contains(rec.Body.String(), "nothing was saved") {
		t.Fatalf("done on a site that says signed out: %d %s", rec.Code, rec.Body)
	}
	if l, _ := k.st.Login(id); l.Check != (store.LoginCheck{}) {
		t.Fatalf("a selector that did not prove right was kept: %+v", l.Check)
	}
	k.pool.set(func() {
		k.pool.inspectRes["signed_in"] = logins.InspectResult{
			URL:       "https://tree.example/home",
			Landmarks: []logins.InspectLandmark{{Selector: "#out", Text: "Log out", Score: 105}},
		}
		k.pool.state[id] = store.LoginSignedIn
	})
	if out := got(t, k.card(pat, 2, "done")); out["state"] != "allowed" || out["message"] != "Signed in." {
		t.Fatalf("done = %v", out)
	}
	if l, _ := k.st.Login(id); l.Check.SignedInSelector != "#out" || l.Check.URL != "https://tree.example/home" {
		t.Fatalf("saved check = %+v", l.Check)
	}
	// Session retries use -> ready immediately (both use approval and login succeeded)!
	if got := k.use("p-main", "tree"); got != "ready" {
		t.Fatalf("after Done auto-detect: %s", got)
	}
}
