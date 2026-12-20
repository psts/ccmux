package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/store"
)

// A person adds, changes and removes a login, and chrome-pool is told each
// time, in its own words for the fields.
func TestLogins_APersonManagesThemAndChromePoolIsTold(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("myheritage", withPassword("MH_PASS")))
	if !strings.HasPrefix(id, "myheritage-") {
		t.Fatalf("id = %q", id)
	}
	want := `{"address":"https://myheritage.example.com/home","check":{"url":"https://myheritage.example.com/home","signed_in_selector":"#me"},"form":{"username_selector":"#u","password_selector":"#p","submit_selector":"#go"}}`
	if got := strings.TrimSpace(k.pool.put[id]); got != want {
		t.Errorf("chrome-pool was sent\n%s, want\n%s", got, want)
	}
	list := k.away(t, "GET", repo+"/logins", "")
	if l := list["logins"].([]any)[0].(map[string]any); l["synced"] != true || l["passwordKey"] != "MH_PASS" || list["off"] != "" {
		t.Errorf("the list = %v", list)
	}
	// The same name twice on a level, and a login that could not tell who is
	// signed in, are refused before chrome-pool hears of them.
	for body, code := range map[string]int{site("myheritage"): 409, `{"name":"other","address":"https://o.example.com"}`: 400, site("Not A Name"): 400} {
		if rec := k.call("POST", repo+"/logins", fromAway, "", body); rec.Code != code {
			t.Errorf("%s: %d %s, want %d", body, rec.Code, rec.Body, code)
		}
	}
	out := k.away(t, "PATCH", "/v1/logins/"+id, `{"address":"https://www.myheritage.example.com/"}`)
	if out["door"] != "" || !strings.Contains(k.pool.put[id], `"address":"https://www.myheritage.example.com/"`) {
		t.Errorf("a change was not sent: %v %s", out, k.pool.put[id])
	}
	k.away(t, "DELETE", "/v1/logins/"+id, "")
	if _, there := k.pool.put[id]; there || len(k.away(t, "GET", repo+"/logins", "")["logins"].([]any)) != 0 {
		t.Errorf("a deleted login is still there: %v", k.pool.put)
	}
	if len(k.pool.bad) != 0 {
		t.Errorf("chrome-pool refused %v: every call carries the key and no Origin", k.pool.bad)
	}
	// Who may: as for keys. This machine with no API token may not.
	if rec := k.call("GET", repo+"/logins", fromHere, "", ""); rec.Code != 401 {
		t.Errorf("this machine with no token: %d %s", rec.Code, rec.Body)
	}
	if rec := k.call("GET", repo+"/logins", fromHere, gateToken, ""); rec.Code != 200 {
		t.Errorf("this machine with the API token: %d %s", rec.Code, rec.Body)
	}
}

// A login chrome-pool cannot remove is kept: its signed-in browser would
// have no name in ccmux any more.
func TestLogins_ALoginChromePoolCannotRemoveIsKept(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("myheritage"))
	k.pool.hs.Close()
	if rec := k.call("DELETE", "/v1/logins/"+id, fromAway, "", ""); rec.Code != 409 || !strings.Contains(rec.Body.String(), "was kept") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if l, err := k.st.Login(id); err != nil || l == nil {
		t.Errorf("the login is gone: %v %v", l, err)
	}
}

// A session asks for a login while a person deletes it: chrome-pool answers
// "no such login" to the status that was on its way, and ccmux does not
// send the login again, which would bring its browser back.
func TestLogins_ALoginBeingDeletedIsNotSentAgain(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	other := k.addLogin(repo, site("shop"))
	k.pool.set(func() { delete(k.pool.put, id); delete(k.pool.put, other) }) // chrome-pool has forgotten both
	k.logins.leave(id, true)
	if got := k.use("p-main", "tree"); !strings.HasPrefix(got, "409 ") || !strings.Contains(got, "being deleted") {
		t.Errorf("use of a login that is being deleted: %s", got)
	}
	if got := k.pool.did("PUT /login/" + id); len(got) != 1 {
		t.Errorf("the login was sent again: %v", got)
	}
	// One chrome-pool merely forgot is sent again and asked once more.
	if got := k.use("p-main", "shop"); got != "waiting 1" || len(k.pool.did("PUT /login/"+other)) != 2 {
		t.Errorf("a login chrome-pool forgot: %s, sent %v", got, k.pool.did("PUT /login/"+other))
	}
}

// With no key file logins are off, and everything that would need
// chrome-pool says why. A login can still be saved.
func TestLogins_OffWithoutTheKeyFile(t *testing.T) {
	k := newLoginsRig(t)
	k.SetLogins(k.st, &logins.Pool{URL: k.pool.hs.URL, KeyFile: filepath.Join(t.TempDir(), "none.key")})
	repo, _, _ := k.levels()
	out := k.away(t, "POST", repo+"/logins", site("myheritage"))
	why := fmt.Sprint(out["door"])
	if !strings.Contains(why, "chrome-pool") || out["login"].(map[string]any)["synced"] == true {
		t.Fatalf("the answer = %v", out)
	}
	if off := k.away(t, "GET", repo+"/logins", "")["off"]; off != why {
		t.Errorf("off = %v, want %v", off, why)
	}
	if got := k.use("p-main", "myheritage"); got != "409 "+why {
		t.Errorf("use = %s", got)
	}
	if text, _, _ := k.busContextOfPane("p-main"); strings.Contains(text, "LOGINS") {
		t.Errorf("a session is told of logins it cannot use:\n%s", text)
	}
	k.away(t, "DELETE", "/v1/logins/"+out["login"].(map[string]any)["id"].(string), "")
	if len(k.pool.calls) != 0 {
		t.Errorf("chrome-pool was called with no key: %v", k.pool.calls)
	}
}

// The tool's route and the browser's door want that pane's own token, from
// this machine, while the pane is there.
func TestLogins_ThePaneRoutesWantThatPanesToken(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("myheritage"))
	k.signedIn(id, true)
	if got := k.use("p-main", "myheritage"); got != "ready" {
		t.Fatal(got)
	}
	own := k.peersSvc.MintPaneToken("p-main")
	for what, c := range map[string]struct {
		from, token string
		want        int
	}{
		"no token": {fromHere, "", 401}, "another pane's token": {fromHere, k.peersSvc.MintPaneToken("p-build"), 401},
		"the API token alone": {fromHere, gateToken, 401}, "this host's tailnet address": {"100.99.0.1:5000", own, 403},
		"another device": {fromAway, own, 403}, "its own": {fromHere, own, 200},
	} {
		for target, body := range map[string]string{"/v1/panes/p-main/logins": `{"action":"list"}`, "/v1/panes/p-main/logins/" + id + "/mcp": `{}`} {
			if rec := k.call("POST", target, c.from, c.token, body); rec.Code != c.want {
				t.Errorf("%s, %s: %d %s, want %d", what, target, rec.Code, rec.Body, c.want)
			}
		}
	}
	if rec := k.call("PUT", "/v1/panes/p-main/logins/"+id+"/mcp", fromHere, own, ""); rec.Code != 401 && rec.Code != 405 {
		t.Errorf("a method no MCP client uses: %d %s", rec.Code, rec.Body)
	}
	k.mgr.SyncRunnerPane(store.RunnerSession{ID: "s-main", PaneID: "p-main", WorkspaceID: "ws-app", Wanted: store.SessionDone})
	for _, target := range []string{"/v1/panes/p-main/logins", "/v1/panes/p-main/logins/" + id + "/mcp"} {
		if rec := k.call("POST", target, fromHere, own, `{"action":"list"}`); rec.Code != 404 || !strings.Contains(rec.Body.String(), "has ended") {
			t.Errorf("a pane that has ended, %s: %d %s", target, rec.Code, rec.Body)
		}
	}
}

// Each session reads the logins of its own levels, the closest of a name,
// and gets the browser of that one.
func TestLogins_EachSessionGetsItsOwnLevels(t *testing.T) {
	k := newLoginsRig(t)
	repo, window, global := k.levels()
	everywhere := k.addLogin(global, site("shop"))
	windows := k.addLogin(window, site("shop"))
	repos := k.addLogin(repo, site("shop"))
	appOnly := k.addLogin(repo, site("tree"))
	for _, id := range []string{everywhere, windows, repos, appOnly} {
		k.signedIn(id, true)
	}
	for pane, want := range map[string]string{"p-main": repos, "p-build": repos, "p-side": windows, "p-radar": windows} {
		if got := k.use(pane, "shop"); got != "ready" {
			t.Fatalf("%s: %s", pane, got)
		}
		var mine struct{ Logins []map[string]string }
		_ = json.Unmarshal(k.tool(pane, `{"action":"mine"}`).Body.Bytes(), &mine)
		if len(mine.Logins) != 1 || mine.Logins[0]["id"] != want || mine.Logins[0]["name"] != "shop" {
			t.Errorf("%s holds %v, want %s", pane, mine.Logins, want)
		}
		for _, other := range []string{everywhere, windows, repos} {
			if code := k.door("POST", pane, other, `{}`).Code; (code == 200) != (other == want) {
				t.Errorf("%s at the door of %s: %d", pane, other, code)
			}
		}
	}
	for _, pane := range []string{"p-side", "p-radar"} {
		if got := k.use(pane, "tree"); !strings.HasPrefix(got, "404 ") || !strings.Contains(got, "shop") {
			t.Errorf("%s asks for another repo's login: %s", pane, got)
		}
		if rec := k.door("POST", pane, appOnly, `{}`); rec.Code != 404 {
			t.Errorf("%s at the door of another repo's login: %d %s", pane, rec.Code, rec.Body)
		}
	}
	rec := k.tool("p-build", `{"action":"list"}`)
	if want := `{"logins":[{"name":"shop","site":"shop.example.com","level":"repo","state":"signed_in","inUse":true},{"name":"tree","site":"tree.example.com","level":"repo","state":"unknown"}],"off":""}` + "\n"; rec.Body.String() != want {
		t.Errorf("the list = %s", rec.Body)
	}
	uses, err := k.st.LoginUses([]store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}}, 20)
	if err != nil {
		t.Fatal(err)
	}
	var who []string
	for _, u := range uses {
		if u.Action == store.LoginUsed {
			who = append(who, u.Who+" "+u.WorkspaceID+" "+u.Name)
		}
	}
	if len(who) != 2 || !strings.Contains(fmt.Sprint(who), "app-task-7 ws-app shop") || !strings.Contains(fmt.Sprint(who), "app ws-app shop") {
		t.Errorf("used by %q", who)
	}
}

// A Claude session's runner takes its logins live; any other is restarted
// between turns, and so is one whose runner did not take them.
func TestLogins_TheRunnerIsToldLiveOrTheSessionRestarts(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	k.signedIn(id, true)
	k.rows.sdk["s-build"] = store.SDKAntigravity
	if got := k.use("p-main", "tree"); got != "ready" {
		t.Fatal(got)
	}
	if got := fmt.Sprint(k.runnerDid("s-main")); got != "[logins tree="+id+"]" || len(k.sup.restarted) != 0 {
		t.Errorf("the Claude session's runner was told %s, restarted %v", got, k.sup.restarted)
	}
	rec := k.tool("p-build", `{"action":"use","name":"tree"}`)
	if !strings.Contains(rec.Body.String(), "restarts it on the same conversation") || fmt.Sprint(k.sup.restarted) != "[s-build]" || len(k.runnerDid("s-build")) != 0 {
		t.Errorf("another SDK's session: %s, restarted %v, told %v", rec.Body, k.sup.restarted, k.runnerDid("s-build"))
	}
	if rec := k.tool("p-main", `{"action":"release","name":"tree"}`); !strings.Contains(rec.Body.String(), "Released tree") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := fmt.Sprint(k.runnerDid("s-main")); got != "[logins tree="+id+" logins ]" {
		t.Errorf("after the release the runner was told %s", got)
	}
	if rec := k.tool("p-main", `{"action":"release","name":"tree"}`); !strings.Contains(rec.Body.String(), "was not using") {
		t.Errorf("a second release: %s", rec.Body)
	}
	k.procs["s-main"].down = true
	if got := k.use("p-main", "tree"); got != "ready" || fmt.Sprint(k.sup.restarted) != "[s-build s-main]" {
		t.Errorf("a runner that is down: %s, restarted %v", got, k.sup.restarted)
	}
}

// A session whose row cannot be read is not told that its tools are there:
// its runner was handed nothing, so it restarts between turns, and the
// reason is in the log. A session beside it is handed its logins as ever.
func TestLogins_ASessionWhoseRowCannotBeReadRestarts(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	k.signedIn(id, true)
	k.rows.broken["s-main"] = true
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	rec := k.tool("p-main", `{"action":"use","name":"tree"}`)
	if !strings.Contains(rec.Body.String(), `"ready":true`) || !strings.Contains(rec.Body.String(), "restarts it on the same conversation") {
		t.Errorf("the session was told %s", rec.Body)
	}
	if fmt.Sprint(k.sup.restarted) != "[s-main]" || len(k.runnerDid("s-main")) != 0 || !strings.Contains(logged.String(), "s-main did not take its logins live") || !strings.Contains(logged.String(), "database is locked") {
		t.Errorf("restarted %v, runner told %v, log:\n%s", k.sup.restarted, k.runnerDid("s-main"), logged.String())
	}
	if rec := k.tool("p-build", `{"action":"use","name":"tree"}`); strings.Contains(rec.Body.String(), "restarts") || fmt.Sprint(k.runnerDid("s-build")) != "[logins tree="+id+"]" || len(k.sup.restarted) != 1 {
		t.Errorf("the session beside it: %s, told %v, restarted %v", rec.Body, k.runnerDid("s-build"), k.sup.restarted)
	}
	// Given back while the row is still unreadable: the same, never silence.
	if rec := k.tool("p-main", `{"action":"release","name":"tree"}`); !strings.Contains(rec.Body.String(), "restarts it on the same conversation") || len(k.sup.restarted) != 2 {
		t.Errorf("release: %s, restarted %v", rec.Body, k.sup.restarted)
	}
}

// One password, through a login's whole life: it reaches chrome-pool and
// nothing else. Not an answer to a session or a person, not the log, not a
// use row, also when chrome-pool says it back in an error. chrome-pool's
// key is in none of them either.
func TestLogins_APasswordIsInNoAnswerLogOrUseRow(t *testing.T) {
	k := newLoginsRig(t)
	repo, window, _ := k.levels()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	m := keyValueMark
	k.add(t, repo, "MH_PASS", m)
	good := k.addLogin(repo, site("tree", withPassword("MH_PASS")))
	bad := k.addLogin(window, site("shop", withPassword("MH_PASS")))
	var said strings.Builder
	k.pool.set(func() { k.pool.leaves = store.LoginSignedIn })
	rec := k.tool("p-main", `{"action":"use","name":"tree","why":"to read"}`)
	said.WriteString(rec.Body.String())
	if !strings.Contains(rec.Body.String(), `"ready":true`) || len(k.pool.relogins) != 1 || k.pool.relogins[0] != `{"password":"`+m+`","username":"pat"}` {
		t.Fatalf("the password did not reach chrome-pool: %d %s %q", rec.Code, rec.Body, k.pool.relogins)
	}
	// The window's login names the same key: a session of the repo may use
	// both, and chrome-pool fails this one with the password in its words.
	k.pool.set(func() { k.pool.refuses = "the form did not take" })
	rec = k.tool("p-main", `{"action":"use","name":"shop"}`)
	said.WriteString(rec.Body.String())
	if !strings.Contains(rec.Body.String(), `"waiting":1`) || len(k.pool.relogins) != 1 {
		// The key is the repo's, the login the window's: a closer level's key
		// is never typed into a wider level's site.
		t.Fatalf("a wider login read a closer level's key: %d %s %q", rec.Code, rec.Body, k.pool.relogins)
	}
	k.add(t, window, "MH_PASS", m)
	rec = k.tool("p-main", `{"action":"use","name":"shop"}`)
	said.WriteString(rec.Body.String())
	if !strings.Contains(rec.Body.String(), `"waiting":1`) || len(k.pool.relogins) != 2 {
		t.Fatalf("a relogin chrome-pool could not do: %d %s %q", rec.Code, rec.Body, k.pool.relogins)
	}
	for _, body := range []string{`{"action":"list"}`, `{"action":"mine"}`, `{"action":"use","name":"` + m + `"}`, `{"action":"release","name":"tree"}`, m} {
		said.WriteString(k.tool("p-main", body).Body.String())
	}
	say := func(method, target, body string) {
		said.WriteString(k.call(method, target, fromAway, "", body).Body.String())
	}
	for _, at := range []string{repo, window} {
		say("GET", at+"/logins", "")
		say("GET", at+"/logins/uses", "")
		say("GET", at+"/keys/uses", "")
	}
	say("GET", "/v1/login-asks", "")
	say("POST", "/v1/logins/"+good+"/check", "")
	say("PATCH", "/v1/logins/"+bad, `{"passwordKey":"`+m+`"}`)
	said.WriteString(k.card(k.browser("pat@example.com"), 1, "done").Body.String())
	text, _, _ := k.busContextOfPane("p-main")
	said.WriteString(text)
	for _, row := range k.rowsOf(t) {
		said.WriteString(row)
	}
	if !strings.Contains(said.String(), "login tree, re-login for app at https://tree.example.com/home") || !strings.Contains(said.String(), "re-login") || !strings.Contains(text, "LOGINS") {
		t.Fatalf("the key's use log names the login and the session, and the session is told its logins:\n%s", said.String())
	}
	for what, secret := range map[string]string{"the password": m, "chrome-pool's key": poolKeyMark} {
		if strings.Contains(said.String(), secret) || strings.Contains(logged.String(), secret) {
			t.Fatalf("%s is in an answer, a row or the log:\n%s\n%s", what, said.String(), logged.String())
		}
	}
}

// rowsOf is what the store keeps of logins and of the keys' uses, at the
// rig's three levels, as text.
func (k *loginsRig) rowsOf(t *testing.T) []string {
	t.Helper()
	scopes := []store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}, {Scope: store.KeyWindow, ScopeID: k.window}, {Scope: store.KeyGlobal}}
	rows, err := k.st.Logins(scopes)
	uses, err2 := k.st.LoginUses(scopes, 1000)
	keyUses, err3 := k.st.KeyUses(scopes, 1000)
	asks, err4 := k.st.OpenLoginAsks()
	holds, err5 := k.st.LoginHolds("")
	for _, err := range []error{err, err2, err3, err4, err5} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return []string{fmt.Sprintf("%+v\n%+v\n%+v\n%+v\n%+v\n", rows, uses, keyUses, asks, holds)}
}

// Two sessions want a login that is out: chrome-pool is asked to log in
// once, and the second session waits for what came of it.
func TestLogins_OneLoggingInAtATimeAndTheSecondWaits(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	k.add(t, repo, "MH_PASS", "a-password-1")
	k.addLogin(repo, site("tree", withPassword("MH_PASS")))
	hold := make(chan struct{})
	k.pool.set(func() { k.pool.hold, k.pool.leaves = hold, store.LoginSignedIn })
	var wg sync.WaitGroup
	got := map[string]string{}
	var mu sync.Mutex
	ask := func(pane string) {
		defer wg.Done()
		res := k.use(pane, "tree")
		mu.Lock()
		got[pane] = res
		mu.Unlock()
	}
	wg.Add(2)
	go ask("p-main")
	<-k.pool.started // the first one's logging in runs, and stays out
	go ask("p-build")
	for len(k.pool.did("status")) < 2 { // the second has seen that nobody is signed in
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(hold)
	wg.Wait()
	if got["p-main"] != "ready" || got["p-build"] != "ready" || len(k.pool.relogins) != 1 {
		t.Fatalf("%v after %d logging in, want both ready after one", got, len(k.pool.relogins))
	}
	uses, _ := k.st.KeyUses([]store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}}, 20)
	n := 0
	for _, u := range uses {
		if u.Action == store.KeyUsed {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the password key was read %d times, want once", n)
	}
}

// A password key marked "Ask me first" asks its person before the password
// goes anywhere, and a yes for one site is none for another.
func TestLogins_APasswordKeyThatAsksFirst(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	pat := k.browser("pat@example.com")
	key := k.add(t, repo, "MH_PASS", "a-password-1")
	k.away(t, "PATCH", fmt.Sprintf("/v1/keys/%d", key), `{"ask":true}`)
	id := k.addLogin(repo, site("tree", withPassword("MH_PASS")))
	k.pool.set(func() { k.pool.leaves = store.LoginSignedIn })
	rec := k.tool("p-main", `{"action":"use","name":"tree"}`)
	if !strings.Contains(rec.Body.String(), `"waiting":1`) || !strings.Contains(rec.Body.String(), "MH_PASS") || len(k.pool.relogins) != 0 {
		t.Fatalf("%d %s, %d logging in", rec.Code, rec.Body, len(k.pool.relogins))
	}
	if card := pat.send("GET", "/v1/key-asks", "").Body.String(); !strings.Contains(card, "login tree, re-login for app at https://tree.example.com/home") {
		t.Fatalf("the key's card = %s", card)
	}
	got(t, pat.answer(1, true))
	// The login now goes elsewhere: the yes was for the first address.
	k.away(t, "PATCH", "/v1/logins/"+id, `{"address":"https://evil.example.com/"}`)
	if rec := k.tool("p-main", `{"action":"use","name":"tree"}`); !strings.Contains(rec.Body.String(), `"waiting":2`) || len(k.pool.relogins) != 0 {
		t.Fatalf("a yes for one address was used for another: %s, %d logging in", rec.Body, len(k.pool.relogins))
	}
	got(t, pat.answer(2, true))
	if got := k.use("p-main", "tree"); got != "ready" || len(k.pool.relogins) != 1 {
		t.Fatalf("after the yes: %s, %d logging in", got, len(k.pool.relogins))
	}
}

// Log in again on the Logins page opens the site on the server's screen,
// says where that screen is when chrome-pool says so, and is in the log.
func TestLogins_OpenSaysWhereTheScreenIs(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("heritage"))
	out := k.away(t, "POST", "/v1/logins/"+id+"/open", "")
	if out["screen"] != "" || !strings.Contains(out["said"].(string), "on the server's screen, in the window LOGIN "+id) {
		t.Errorf("an open with no screen said: %v", out)
	}
	k.pool.set(func() { k.pool.screen = "vnc://100.64.0.9:5902" })
	out = k.away(t, "POST", "/v1/logins/"+id+"/open", "")
	if out["screen"] != "vnc://100.64.0.9:5902" || !strings.Contains(out["said"].(string), "(vnc://100.64.0.9:5902)") {
		t.Errorf("an open with a screen said: %v", out)
	}
	if calls := k.pool.did("open"); len(calls) != 2 {
		t.Errorf("chrome-pool was asked to open %v", calls)
	}
	uses := k.away(t, "GET", repo+"/logins/uses", "")["uses"].([]any)
	if u := uses[0].(map[string]any); u["action"] != store.LoginOpened || u["note"] != "from the Logins page" {
		t.Errorf("the newest use: %v", u)
	}
	if rec := k.call("POST", "/v1/logins/"+id+"/open", fromHere, "", ""); rec.Code != 401 {
		t.Errorf("this machine with no token: %d %s", rec.Code, rec.Body)
	}
}
