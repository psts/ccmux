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
	// The same name twice on a level, a bad address, and an invalid name are
	// refused before chrome-pool hears of them.
	for body, code := range map[string]int{site("myheritage"): 409, `{"name":"other","address":"ftp://o.example.com"}`: 400, site("Not A Name"): 400} {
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

// Inline password on Add/Edit creates LOGIN_<NAME>_PASSWORD on the same level,
// sets passwordKey, and NEVER appears in any HTTP answer, error, log, or use row.
func TestLogins_InlinePasswordIsInNoAnswerLogOrUseRow(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	const secret = "inline-secret-99887766"
	k.pool.set(func() {
		k.pool.inspectRes["form"] = logins.InspectResult{
			Forms: []logins.InspectForm{{UsernameSelector: "#email", PasswordSelector: "#pass", SubmitSelector: "#go"}},
		}
	})
	var said strings.Builder
	addRec := k.call("POST", repo+"/logins", fromAway, "", `{"name":"my-site","address":"https://mysite.example/login","username":"pat","password":"`+secret+`"}`)
	said.WriteString(addRec.Body.String())
	if addRec.Code != 201 {
		t.Fatalf("add with inline password: %d %s", addRec.Code, addRec.Body)
	}
	var added struct {
		Login store.Login
		Door  string
	}
	if err := json.Unmarshal(addRec.Body.Bytes(), &added); err != nil {
		t.Fatal(err)
	}
	if added.Login.PasswordKey != "LOGIN_MY_SITE_PASSWORD" {
		t.Fatalf("passwordKey = %q, want LOGIN_MY_SITE_PASSWORD", added.Login.PasswordKey)
	}
	if added.Login.Form != (store.LoginForm{UsernameSelector: "#email", PasswordSelector: "#pass", SubmitSelector: "#go"}) {
		t.Errorf("auto-detected form = %+v", added.Login.Form)
	}
	// The key was created on the repo level with Ask: false and holds the secret.
	repoScope := []store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}}
	keysList, err := k.st.Keys(repoScope)
	if err != nil || len(keysList) != 1 || keysList[0].Name != "LOGIN_MY_SITE_PASSWORD" || keysList[0].Ask {
		t.Fatalf("auto-created key = %+v, err=%v", keysList, err)
	}
	// Also test invalid add with inline password does not leak secret or leave key behind.
	badRec := k.call("POST", repo+"/logins", fromAway, "", `{"name":"bad-site","address":"not-a-url","password":"`+secret+`"}`)
	said.WriteString(badRec.Body.String())
	if badRec.Code != 400 {
		t.Fatalf("bad url add: %d %s", badRec.Code, badRec.Body)
	}
	if keysAfter, _ := k.st.Keys(repoScope); len(keysAfter) != 1 {
		t.Errorf("failed add created a stray key: %+v", keysAfter)
	}
	// Update inline password via PATCH; verify stored key value updated and never leaked.
	const secret2 = "inline-secret-updated-5544"
	patchRec := k.call("PATCH", "/v1/logins/"+added.Login.ID, fromAway, "", `{"password":"`+secret2+`"}`)
	said.WriteString(patchRec.Body.String())
	if patchRec.Code != 200 {
		t.Fatalf("patch inline password: %d %s", patchRec.Code, patchRec.Body)
	}
	vals, err := k.st.KeyValues()
	if err != nil || len(vals) != 1 || string(vals[0].Value) != secret2 {
		t.Fatalf("key values = %d, want updated secret", len(vals))
	}
	for _, path := range []string{repo + "/logins", repo + "/logins/uses", repo + "/keys", repo + "/keys/uses"} {
		said.WriteString(k.call("GET", path, fromAway, "", "").Body.String())
	}
	for _, row := range k.rowsOf(t) {
		said.WriteString(row)
	}
	for _, s := range []string{secret, secret2, poolKeyMark} {
		if strings.Contains(said.String(), s) || strings.Contains(logged.String(), s) {
			t.Fatalf("secret %q leaked in answer, row, or log:\n%s\n%s", s, said.String(), logged.String())
		}
	}
}

// The password of a login marked "Ask me first" is a key a session could
// use with no login, so that key asks a person too, from the start or from
// when the login is marked.
func TestLogins_InlinePasswordOfAnAskingLoginAsksToo(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	asks := func(name string) bool {
		t.Helper()
		list, err := k.st.Keys([]store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}})
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range list {
			if key.Name == name {
				return key.Ask
			}
		}
		t.Fatalf("no key %s in %+v", name, list)
		return false
	}
	k.addLogin(repo, `{"name":"bank","address":"https://bank.example/login","password":"first-password","ask":true}`)
	if !asks("LOGIN_BANK_PASSWORD") {
		t.Error("the key of a new asking login does not ask")
	}
	id := k.addLogin(repo, `{"name":"later","address":"https://later.example/login","password":"first-password"}`)
	if asks("LOGIN_LATER_PASSWORD") {
		t.Error("the key of a login that does not ask asks")
	}
	k.away(t, "PATCH", "/v1/logins/"+id, `{"ask":true}`)
	if !asks("LOGIN_LATER_PASSWORD") {
		t.Error("marking the login did not mark its key")
	}
	// A key left from before, unmarked, taken over by an asking login.
	k.add(t, repo, "LOGIN_OLD_PASSWORD", "old-password")
	k.addLogin(repo, `{"name":"old","address":"https://old.example/login","password":"new-password","ask":true}`)
	if !asks("LOGIN_OLD_PASSWORD") {
		t.Error("an asking login's password went into a key that does not ask")
	}
	// A key a person picked stays as they left it.
	k.add(t, repo, "MINE", "my-password")
	id = k.addLogin(repo, `{"name":"mine","address":"https://mine.example/login","passwordKey":"MINE"}`)
	k.away(t, "PATCH", "/v1/logins/"+id, `{"ask":true}`)
	if asks("MINE") {
		t.Error("a person's own key was marked")
	}
}

// A site that could not be checked is not one where nobody is signed in:
// each has its own words, chrome-pool's own where it gave some.
func TestNotProved(t *testing.T) {
	for _, c := range []struct {
		st         logins.Status
		has, hasNo string
	}{
		{logins.Status{State: store.LoginUnknown, Detail: "net::ERR_TIMED_OUT"}, "net::ERR_TIMED_OUT", "was not there"},
		{logins.Status{State: store.LoginUnknown}, "did not load", "was not there"},
		{logins.Status{State: store.LoginSignedOut, Detail: "seen"}, "was not there", "could not check"},
	} {
		for _, lasting := range []bool{false, true} {
			got := notProved(c.st, lasting)
			if !strings.Contains(got, c.has) || strings.Contains(got, c.hasNo) {
				t.Errorf("%+v, lasting %v: %q, want %q and not %q", c.st, lasting, got, c.has, c.hasNo)
			}
			// Only a signed-out site that gave no lasting cookie may be to blame.
			want := c.st.State == store.LoginSignedOut && !lasting
			if strings.Contains(got, noLastingLogin) != want {
				t.Errorf("%+v, lasting %v: %q, says %q: want %v", c.st, lasting, got, noLastingLogin, want)
			}
		}
	}
}

// noLastingLogin is what a person reads when the site may have dropped the
// login itself.
const noLastingLogin = "it gave no lasting login"

// A log out button that is gone when the site is opened again: the answer
// says so, blames the site's cookies only when none of them lasts, names no
// cookie, and the login keeps the check it had.
func TestLogins_DetectSaysWhenTheSiteKeepsNoLogin(t *testing.T) {
	session := logins.InspectCookie{Name: "sid-mark", Domain: "tree.example"}
	lasting := logins.InspectCookie{Name: "keep-mark", Domain: "tree.example", Lasting: true}
	for name, c := range map[string]struct {
		cookies []logins.InspectCookie
		says    bool
	}{
		"only a session cookie":       {[]logins.InspectCookie{session}, true},
		"a lasting one after another": {[]logins.InspectCookie{session, lasting}, false},
	} {
		t.Run(name, func(t *testing.T) {
			k := newLoginsRig(t)
			repo, _, _ := k.levels()
			id := k.addLogin(repo, `{"name":"tree","address":"https://tree.example/login"}`)
			before, _ := k.st.Login(id)
			k.pool.set(func() {
				k.pool.inspectRes["signed_in"] = logins.InspectResult{
					URL:       "https://tree.example/home",
					Cookies:   c.cookies,
					Landmarks: []logins.InspectLandmark{{Selector: "#out", Text: "Log out", Score: 105}},
				}
				k.pool.state[id] = store.LoginSignedOut
			})
			rec := k.call("POST", "/v1/logins/"+id+"/detect", fromAway, "", "")
			body := rec.Body.String()
			if rec.Code != 409 || !strings.Contains(body, "was not there") || strings.Contains(body, noLastingLogin) != c.says {
				t.Errorf("%d %s, want 409, and %q in it: %v", rec.Code, body, noLastingLogin, c.says)
			}
			if strings.Contains(body, "-mark") {
				t.Errorf("the answer names a cookie: %s", body)
			}
			if after, _ := k.st.Login(id); after.Check != before.Check {
				t.Errorf("the check is %+v, was %+v", after.Check, before.Check)
			}
		})
	}
}

// Editing an inline password on an "Ask me first" login requires a passkey touch.
func TestLogins_InlinePasswordEditRequiresPasskeyWhenAskFirst(t *testing.T) {
	k := newLoginsRig(t)
	repo, window, _ := k.levels()
	pat := k.browser("pat@example.com")
	id := k.addLogin(repo, `{"name":"bank","address":"https://bank.example/login","password":"first-password","ask":true}`)
	if got := refusal(pat.send("PATCH", "/v1/logins/"+id, `{"password":"second-password"}`)); got != "401 locked" {
		t.Fatalf("patch inline password on ask:true without passkey = %s, want 401 locked", got)
	}
	// Unlock via passkey and retry: succeeds.
	mac := pat.register(t, "Mac")
	pat.unlock(t, mac)
	if rec := pat.send("PATCH", "/v1/logins/"+id, `{"password":"second-password"}`); rec.Code != 200 {
		t.Fatalf("patch inline password after passkey unlock: %d %s", rec.Code, rec.Body)
	}
	// A login pointing to a wider-level key creates its own auto key on its own level when edited inline.
	k.add(t, window, "SHARED_PASS", "window-secret")
	id2 := k.addLogin(repo, `{"name":"shared","address":"https://shared.example/login","passwordKey":"SHARED_PASS"}`)
	out := k.away(t, "PATCH", "/v1/logins/"+id2, `{"password":"repo-override-secret"}`)
	if out["login"].(map[string]any)["passwordKey"] != "LOGIN_SHARED_PASSWORD" {
		t.Errorf("expected repo-level auto key, got %v", out["login"])
	}
}

// Form auto-detection on Add is best-effort: succeeds when single-step form found,
// and keeps the saved login with detectNote when inspect fails or finds a 2-step form.
func TestLogins_FormAutoDetectBestEffort(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	// Inspect fails -> Add still succeeds with detectNote.
	k.pool.set(func() { k.pool.inspectErr["form"] = "page timed out" })
	out := k.away(t, "POST", repo+"/logins", `{"name":"flaky","address":"https://flaky.example/login","password":"p1"}`)
	if out["login"].(map[string]any)["id"] == "" || !strings.Contains(fmt.Sprint(out["detectNote"]), "page timed out") {
		t.Fatalf("inspect failure should not fail Add: %v", out)
	}
	// Two-step form -> Add succeeds with multi-step detectNote and empty form.
	k.pool.set(func() {
		k.pool.inspectErr["form"] = ""
		k.pool.inspectRes["form"] = logins.InspectResult{
			Forms: []logins.InspectForm{{UsernameSelector: "#u", SubmitSelector: "#next", TwoStep: true}},
		}
	})
	out = k.away(t, "POST", repo+"/logins", `{"name":"twostep","address":"https://two.example/login","password":"p2"}`)
	if !strings.Contains(fmt.Sprint(out["detectNote"]), "multi-step") {
		t.Fatalf("two-step form note = %v", out)
	}
}

// POST /v1/logins/{id}/detect calls Inspect("signed_in") BEFORE Put, saves check,
// verifies status, and respects passkey rules (first-time free, overwrite guarded).
func TestLogins_DetectSignedInOrderAndPasskey(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	pat := k.browser("pat@example.com")
	id := k.addLogin(repo, `{"name":"tree","address":"https://tree.example/login","ask":true}`)

	// Still on login page (password input visible) -> 409 Conflict, row untouched.
	k.pool.set(func() {
		k.pool.inspectRes["signed_in"] = logins.InspectResult{
			URL:              "https://tree.example/login",
			HasPasswordInput: true,
			Landmarks:        []logins.InspectLandmark{{Selector: "#nav", Score: 90}},
		}
	})
	if rec := pat.send("POST", "/v1/logins/"+id+"/detect", ""); rec.Code != 409 || !strings.Contains(rec.Body.String(), "still on the login page") {
		t.Fatalf("still on login page: %d %s", rec.Code, rec.Body)
	}
	if l, _ := k.st.Login(id); l.Check.SignedInSelector != "" {
		t.Fatalf("failed detect modified row: %+v", l.Check)
	}

	// Signed in on dashboard -> Inspect runs BEFORE Put, then Status -> signed_in.
	// First-time detection works on ask:true WITHOUT passkey touch!
	beforeCalls := len(k.pool.did(id))
	k.pool.set(func() {
		k.pool.inspectRes["signed_in"] = logins.InspectResult{
			URL:       "https://tree.example/dashboard?welcome=1",
			Landmarks: []logins.InspectLandmark{{Selector: "#out", Text: "Log out", Score: 105}},
		}
		k.pool.state[id] = store.LoginSignedIn
	})
	rec := pat.send("POST", "/v1/logins/"+id+"/detect", "")
	if rec.Code != 200 {
		t.Fatalf("first-time detect on ask:true: %d %s", rec.Code, rec.Body)
	}
	afterCalls := k.pool.did(id)[beforeCalls:]
	wantOrder := []string{"POST /login/" + id + "/inspect", "PUT /login/" + id, "GET /login/" + id + "/status"}
	if fmt.Sprint(afterCalls) != fmt.Sprint(wantOrder) {
		t.Fatalf("call order = %v, want %v", afterCalls, wantOrder)
	}
	l, _ := k.st.Login(id)
	if l.Check.URL != "https://tree.example/dashboard" || l.Check.SignedInSelector != "#out" || l.State != store.LoginSignedIn {
		t.Fatalf("detected login = %+v", l)
	}

	// Overwriting an existing selector on ask:true REQUIRES passkey touch.
	if got := refusal(pat.send("POST", "/v1/logins/"+id+"/detect", "")); got != "401 locked" {
		t.Fatalf("re-detect on ask:true without passkey = %s, want 401 locked", got)
	}
	mac := pat.register(t, "Mac")
	pat.unlock(t, mac)
	k.pool.set(func() {
		k.pool.inspectRes["signed_in"] = logins.InspectResult{
			URL:       "https://tree.example/home",
			Landmarks: []logins.InspectLandmark{{Selector: ".logout-btn", Text: "Sign out", Score: 105}},
		}
	})
	if rec := pat.send("POST", "/v1/logins/"+id+"/detect", ""); rec.Code != 200 {
		t.Fatalf("re-detect with passkey: %d %s", rec.Code, rec.Body)
	}
	if l, _ = k.st.Login(id); l.Check.SignedInSelector != ".logout-btn" || l.Check.URL != "https://tree.example/home" {
		t.Fatalf("re-detected login = %+v", l)
	}
	// A new find the site does not confirm: refused, and the old one is back
	// here and in chrome-pool.
	k.pool.set(func() {
		k.pool.inspectRes["signed_in"] = logins.InspectResult{
			URL:       "https://tree.example/home",
			Landmarks: []logins.InspectLandmark{{Selector: "#wrong", Text: "Sign out", Score: 105}},
		}
		k.pool.state[id] = store.LoginUnknown
	})
	if got := refusal(pat.send("POST", "/v1/logins/"+id+"/detect", "")); !strings.HasPrefix(got, "409") {
		t.Fatalf("a find the site does not confirm = %s, want 409", got)
	}
	if l, _ = k.st.Login(id); l.Check.SignedInSelector != ".logout-btn" || !strings.Contains(k.pool.put[id], ".logout-btn") {
		t.Fatalf("the old check is not back: %+v, chrome-pool has %s", l.Check, k.pool.put[id])
	}
	k.pool.set(func() {
		k.pool.inspectRes["signed_in"] = logins.InspectResult{
			URL:       "https://plain.example/home",
			Landmarks: []logins.InspectLandmark{{Selector: ".logout-btn", Text: "Sign out", Score: 100}},
		}
	})

	// POST /v1/logins/{id}/check on a login with empty selector auto-detects.
	id2 := k.addLogin(repo, `{"name":"plain","address":"https://plain.example/login"}`)
	k.pool.set(func() { k.pool.state[id2] = store.LoginSignedIn })
	out := k.away(t, "POST", "/v1/logins/"+id2+"/check", "")
	if out["login"].(map[string]any)["state"] != store.LoginSignedIn {
		t.Fatalf("check auto-detect = %v", out)
	}
	if l, _ := k.st.Login(id2); l.Check.SignedInSelector != ".logout-btn" {
		t.Fatalf("check learned nothing: %+v", l.Check)
	}
}

// keyNow is a repo key as it is stored, with its value; nil for none.
func (k *loginsRig) keyNow(name string) (*store.Key, string) {
	k.t.Helper()
	list, err := k.st.Keys([]store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}})
	if err != nil {
		k.t.Fatal(err)
	}
	vals, err := k.st.KeyValues()
	if err != nil {
		k.t.Fatal(err)
	}
	for i := range list {
		if list[i].Name != name {
			continue
		}
		for _, v := range vals {
			if v.Name == name {
				return &list[i], string(v.Value)
			}
		}
	}
	return nil, ""
}

// A typed password that may not go into its key saves nothing at all: no
// login, no moved address, no ended card, nothing sent to chrome-pool.
func TestLogins_ARefusedPasswordChangesNothing(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	pat := k.browser("pat@example.com")
	marked := func(name string) {
		t.Helper()
		if rec := k.call("POST", repo+"/keys", fromAway, "", `{"name":"`+name+`","value":"kept-value-1","ask":true}`); rec.Code != 201 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	add := `{"name":"fresh","address":"https://fresh.example/login","password":"typed-value-1"}`
	marked("LOGIN_FRESH_PASSWORD")
	if got := refusal(pat.send("POST", repo+"/logins", add)); got != "401 locked" {
		t.Fatalf("add onto a marked key = %s", got)
	}
	if list, _ := k.st.Logins([]store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}}); len(list) != 0 {
		t.Fatalf("the refused login was saved: %+v", list)
	}

	id := k.addLogin(repo, `{"name":"tree","address":"https://tree.example/login"}`)
	marked("LOGIN_TREE_PASSWORD")
	if got := k.use("p-main", "tree"); got != "waiting 1" {
		t.Fatalf("use = %s", got)
	}
	before, _ := k.st.Login(id)
	did := len(k.pool.did(id))
	change := `{"address":"https://moved.example/login","password":"typed-value-1"}`
	if got := refusal(pat.send("PATCH", "/v1/logins/"+id, change)); got != "401 locked" {
		t.Fatalf("change onto a marked key = %s", got)
	}
	if after, _ := k.st.Login(id); *after != *before {
		t.Errorf("the refused change left %+v, was %+v", after, before)
	}
	if asks, _ := k.st.OpenLoginAsks(); len(asks) != 1 {
		t.Errorf("open cards = %+v, want the one that was", asks)
	}
	if n := len(k.pool.did(id)); n != did {
		t.Errorf("chrome-pool was called: %v", k.pool.did(id)[did:])
	}
	for _, name := range []string{"LOGIN_FRESH_PASSWORD", "LOGIN_TREE_PASSWORD"} {
		if _, v := k.keyNow(name); v != "kept-value-1" {
			t.Errorf("%s was overwritten", name)
		}
	}

	// After a touch both go through, and the keys go on asking.
	pat.unlock(t, pat.register(t, "Mac"))
	if rec := pat.send("POST", repo+"/logins", add); rec.Code != 201 {
		t.Fatalf("add after a touch: %d %s", rec.Code, rec.Body)
	}
	if rec := pat.send("PATCH", "/v1/logins/"+id, change); rec.Code != 200 {
		t.Fatalf("change after a touch: %d %s", rec.Code, rec.Body)
	}
	if after, _ := k.st.Login(id); after.Address != "https://moved.example/login" || after.PasswordKey != "LOGIN_TREE_PASSWORD" {
		t.Errorf("changed login = %+v", after)
	}
	for _, name := range []string{"LOGIN_FRESH_PASSWORD", "LOGIN_TREE_PASSWORD"} {
		if key, v := k.keyNow(name); v != "typed-value-1" || !key.Ask {
			t.Errorf("%s: new value %v, asks %v; want both", name, v == "typed-value-1", key.Ask)
		}
	}
}

// A name that is taken leaves the password of the login that has it alone.
func TestLogins_ATakenNameLeavesTheOtherLoginsPassword(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	k.addLogin(repo, `{"name":"tree","address":"https://tree.example/login","password":"first-value"}`)
	rec := k.call("POST", repo+"/logins", fromAway, "", `{"name":"tree","address":"https://other.example/login","password":"second-value"}`)
	if _, v := k.keyNow("LOGIN_TREE_PASSWORD"); rec.Code != 409 || v != "first-value" {
		t.Fatalf("%d %s, first password kept: %v", rec.Code, rec.Body, v == "first-value")
	}
}

// A new password for a login on a key a person picked goes into that key,
// and ends no card: nothing a card showed has changed.
func TestLogins_ANewPasswordGoesIntoTheKeyTheLoginNames(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	k.add(t, repo, "MH_PASS", "old-value")
	id := k.addLogin(repo, `{"name":"tree","address":"https://tree.example/login","passwordKey":"MH_PASS"}`)
	if got := k.use("p-main", "tree"); got != "waiting 1" {
		t.Fatalf("use = %s", got)
	}
	k.away(t, "PATCH", "/v1/logins/"+id, `{"password":"new-value"}`)
	if key, v := k.keyNow("MH_PASS"); v != "new-value" || key.Ask {
		t.Errorf("the picked key has the new value: %v, asks: %v", v == "new-value", key.Ask)
	}
	if key, _ := k.keyNow("LOGIN_TREE_PASSWORD"); key != nil {
		t.Error("a second key was made")
	}
	if l, _ := k.st.Login(id); l.PasswordKey != "MH_PASS" {
		t.Errorf("the login names %q now", l.PasswordKey)
	}
	if asks, _ := k.st.OpenLoginAsks(); len(asks) != 1 {
		t.Errorf("open cards = %+v, want the one that was", asks)
	}
}

// The site is looked at for a login form only when a change can have made
// it another one.
func TestLogins_OnlyAChangeToTheSiteOrPasswordLooksForAForm(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, `{"name":"tree","address":"https://tree.example/login","password":"first-value"}`)
	inspects := func() (n int) {
		for _, call := range k.pool.did(id) {
			if strings.HasSuffix(call, "/inspect") {
				n++
			}
		}
		return n
	}
	for _, c := range []struct {
		body string
		want int
	}{
		{`{"username":"pat"}`, 0},
		{`{"check":{"url":"","signedInSelector":"#out"}}`, 0},
		{`{"address":"https://tree.example/signin"}`, 1},
		{`{"password":"second-value"}`, 1},
		{`{"passwordKey":"OTHER"}`, 1},
		{`{"ask":true}`, 0},
	} {
		was := inspects()
		out := k.away(t, "PATCH", "/v1/logins/"+id, c.body)
		if got := inspects() - was; got != c.want || (out["detectNote"] != nil) != (c.want == 1) {
			t.Errorf("%s: looked %d times, want %d; note %v", c.body, got, c.want, out["detectNote"])
		}
	}
}

// A login whose selector is taken away was last said to be signed in by
// that selector, so nothing is known of it any more. Another selector, or
// another part, leaves what was said.
func TestLogins_AClearedSelectorTakesTheStateWithIt(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, `{"name":"tree","address":"https://tree.example/login","check":{"url":"","signedInSelector":"#out"}}`)
	k.signedIn(id, true)
	k.away(t, "POST", "/v1/logins/"+id+"/check", "")
	for _, body := range []string{`{"username":"pat"}`, `{"check":{"url":"","signedInSelector":"#bye"}}`} {
		k.away(t, "PATCH", "/v1/logins/"+id, body)
		if l, _ := k.st.Login(id); l.State != store.LoginSignedIn || l.LastChecked == 0 {
			t.Fatalf("%s changed the state: %+v", body, l)
		}
	}
	out := k.away(t, "PATCH", "/v1/logins/"+id, `{"check":{"url":"","signedInSelector":""}}`)
	l, _ := k.st.Login(id)
	if l.State != store.LoginUnknown || l.LastChecked != 0 || l.LastingCookie {
		t.Errorf("stored: %+v", l)
	}
	if got := out["login"].(map[string]any); got["state"] != store.LoginUnknown || got["lastChecked"] != 0.0 {
		t.Errorf("answered: %v", got)
	}
}

// A login with a password key and no form (a site that asks in two steps)
// asks a person when it is signed out. Its password is not read for that.
func TestLogins_ALoginWithNoFormAsksAPersonAndLeavesTheKeyAlone(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	k.add(t, repo, "MH_PASS", "a-password")
	id := k.addLogin(repo, `{"name":"tree","address":"https://tree.example/login","passwordKey":"MH_PASS","check":{"url":"","signedInSelector":"#out"}}`)
	k.signedIn(id, false)
	if got := k.use("p-main", "tree"); got != "waiting 1" {
		t.Fatalf("use = %s, want a card", got)
	}
	if asks, _ := k.st.OpenLoginAsks(); len(asks) != 1 || asks[0].Kind != store.LoginAskLogin {
		t.Errorf("cards = %+v", asks)
	}
	if len(k.pool.relogins) != 0 {
		t.Errorf("the password was sent with no form to fill (%d times)", len(k.pool.relogins))
	}
	if key, _ := k.keyNow("MH_PASS"); key.LastUsedAt != 0 {
		t.Error("the key was read")
	}
}
