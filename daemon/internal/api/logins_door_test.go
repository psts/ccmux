package api

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A call to a door goes on to chrome-pool with ccmux's key in the place of
// the pane's token, the pane's id, and the MCP headers only; and only the
// door's own headers come back.
func TestLoginDoor_PassesACallOnWithTheKeyAndTheMCPHeaders(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	k.signedIn(id, true)
	if got := k.use("p-main", "tree"); got != "ready" {
		t.Fatal(got)
	}
	rec := k.door("POST", "p-main", id, `{"method":"tools/list"}`,
		"Accept", "application/json, text/event-stream", "Content-Type", "application/json", "Mcp-Protocol-Version", "2025-06-18",
		"Last-Event-Id", "7", "Cookie", "c=1", "X-Evil", "1", "Origin", "http://127.0.0.1:7900", "X-Ccmux-Client", "p-other")
	if rec.Code != 200 || rec.Body.String() != `{"echo":"{\"method\":\"tools/list\"}"}` {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if bad := k.door("POST", "p-main", id, `{}`, "Origin", "http://evil.example.com"); !refusedByCSRF(bad) {
		t.Errorf("cross-origin door call: want 403 cross-origin, got %d %s", bad.Code, bad.Body.String())
	}
	saw := k.pool.doorSaw[0]
	for name, want := range map[string]string{
		"Authorization": "Bearer " + poolKeyMark, "X-Ccmux-Client": "p-main", "Accept": "application/json, text/event-stream",
		"Content-Type": "application/json", "Mcp-Protocol-Version": "2025-06-18", "Last-Event-Id": "7",
		"Cookie": "", "X-Evil": "", "Origin": "", "Mcp-Session-Id": "",
	} {
		if got := saw.Get(name); got != want {
			t.Errorf("chrome-pool got %s: %q, want %q", name, got, want)
		}
	}
	back := rec.Header()
	if back.Get("Mcp-Session-Id") != "tab-of-p-main" || back.Get("Content-Type") != "application/json" || back.Get("Set-Cookie") != "" || back.Get("X-Door-Secret") != "" {
		t.Errorf("the session got %v", back)
	}
	if strings.Contains(fmt.Sprint(back)+rec.Body.String(), poolKeyMark) {
		t.Errorf("chrome-pool's key reached the session: %v", back)
	}
	// The session's later calls carry the tab's id on.
	k.door("POST", "p-main", id, `{}`, "Mcp-Session-Id", "tab-of-p-main")
	if got := k.pool.doorSaw[1].Get("Mcp-Session-Id"); got != "tab-of-p-main" {
		t.Errorf("the tab's id was not passed on: %q", got)
	}
}

// A daemon that restarted has forgotten its sessions' tabs, and chrome-pool
// names a session only when it makes it. So a call that comes with a tab's
// id, and is taken, is that session's tab too, and is closed when the login
// is given back. A tab chrome-pool refused is not one, and another
// session's tab stays open.
func TestLoginDoor_ATabFromBeforeARestartIsClosedToo(t *testing.T) {
	k := newLoginsRig(t)
	_, window, _ := k.levels()
	id := k.addLogin(window, site("tree"))
	k.signedIn(id, true)
	for _, pane := range []string{"p-main", "p-build"} {
		if got := k.use(pane, "tree"); got != "ready" {
			t.Fatalf("%s: %s", pane, got)
		}
	}
	if rec := k.door("POST", "p-main", id, `{}`, "Mcp-Session-Id", "tab-from-before"); rec.Code != 200 || rec.Header().Get("Mcp-Session-Id") != "" {
		t.Fatalf("a call with a tab of before: %d %v", rec.Code, rec.Header())
	}
	if rec := k.door("POST", "p-main", id, `{}`, "Mcp-Session-Id", tabItForgot); rec.Code != 404 {
		t.Fatalf("a tab chrome-pool does not know: %d", rec.Code)
	}
	if rec := k.door("POST", "p-build", id, `{}`, "Mcp-Session-Id", "tab-of-the-builder"); rec.Code != 200 {
		t.Fatalf("the other session's call: %d", rec.Code)
	}
	k.tool("p-main", `{"action":"release","name":"tree"}`)
	if got := fmt.Sprint(k.pool.did("DELETE")); got != "[DELETE /login/"+id+"/mcp]" {
		t.Fatalf("what was closed: %s", got)
	}
	if got := k.pool.doorSaw[len(k.pool.doorSaw)-1].Get("Mcp-Session-Id"); got != "tab-from-before" {
		t.Errorf("the tab that was closed: %q", got)
	}
}

// Every call is judged again: a login that was given back, replaced by a
// closer one, or deleted is refused from the next call on, and its tab is
// closed. Another session's hold is not touched.
func TestLoginDoor_ALoginThatIsNoLongerTheSessionsIsRefusedAtOnce(t *testing.T) {
	k := newLoginsRig(t)
	repo, window, _ := k.levels()
	id := k.addLogin(window, site("tree"))
	k.signedIn(id, true)
	call := func(pane, login string) int {
		return k.door("POST", pane, login, `{}`).Code
	}
	if code := call("p-main", id); code != 403 {
		t.Fatalf("a session that never asked for the login: %d", code)
	}
	for _, pane := range []string{"p-main", "p-build", "p-side"} {
		if got := k.use(pane, "tree"); got != "ready" || call(pane, id) != 200 {
			t.Fatalf("%s: %s", pane, got)
		}
	}
	// Given back: the tab chrome-pool made for it is closed by ccmux, since
	// Claude Code says nothing when it drops a server.
	k.tool("p-main", `{"action":"release","name":"tree"}`)
	if code := call("p-main", id); code != 403 {
		t.Errorf("after release: %d", code)
	}
	if got := fmt.Sprint(k.pool.did("DELETE")); got != "[DELETE /login/"+id+"/mcp]" || k.pool.doorSaw[len(k.pool.doorSaw)-1].Get("Mcp-Session-Id") != "tab-of-p-main" {
		t.Errorf("the tab was not closed: %s", got)
	}
	if call("p-build", id) != 200 || call("p-side", id) != 200 {
		t.Errorf("another session's hold went with it")
	}
	// A closer login of the same name: the repo's sessions' name now stands
	// for that one. The other repo's session keeps the window's.
	closer := k.addLogin(repo, site("tree"))
	if code := call("p-build", id); code != 404 {
		t.Errorf("a login a closer one replaced: %d", code)
	}
	if code := call("p-build", closer); code != 403 {
		t.Errorf("the closer login, not asked for yet: %d", code)
	}
	if call("p-side", id) != 200 {
		t.Errorf("another repo's session lost the window's login")
	}
	k.away(t, "DELETE", "/v1/logins/"+id, "")
	if code := call("p-side", id); code != 404 {
		t.Errorf("a deleted login: %d", code)
	}
	if got := fmt.Sprint(k.runnerDid("s-side")); !strings.HasSuffix(got, "logins ]") {
		t.Errorf("the runner of a session whose login was deleted was told %s", got)
	}
}

// An event stream comes through as it is sent, not when it ends.
func TestLoginDoor_StreamsEventsAsTheyCome(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	k.signedIn(id, true)
	if got := k.use("p-main", "tree"); got != "ready" {
		t.Fatal(got)
	}
	events := make(chan string)
	k.pool.set(func() { k.pool.events, k.pool.streamed = events, make(chan struct{}) })
	hs := httptest.NewServer(k.Handler())
	defer hs.Close()
	req, _ := http.NewRequest("GET", hs.URL+"/v1/panes/p-main/logins/"+id+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+k.peersSvc.MintPaneToken("p-main"))
	req.Header.Set("Accept", "text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %v", res.StatusCode, res.Header)
	}
	lines := bufio.NewReader(res.Body)
	for _, e := range []string{"one", "two"} {
		events <- e // the stream stays open after it
		line := make(chan string, 1)
		go func() {
			text, _ := lines.ReadString('\n')
			lines.ReadString('\n')
			line <- text
		}()
		select {
		case got := <-line:
			if got != "data: "+e+"\n" {
				t.Fatalf("got %q, want the event %s", got, e)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("the event %s waits in a buffer", e)
		}
	}
	// The session hangs up: chrome-pool's side ends too.
	res.Body.Close()
	select {
	case events <- "three":
	case <-time.After(time.Second):
	}
	close(events)
	select {
	case <-k.pool.streamed:
	case <-time.After(5 * time.Second):
		t.Fatal("chrome-pool's stream stayed open after the session hung up")
	}
}

// A chrome-pool that is down is the door's answer, not a hang or a 500.
func TestLoginDoor_ChromePoolDown(t *testing.T) {
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	k.signedIn(id, true)
	if got := k.use("p-main", "tree"); got != "ready" {
		t.Fatal(got)
	}
	k.pool.hs.Close()
	if rec := k.door("POST", "p-main", id, `{}`); rec.Code != 502 || strings.Contains(rec.Body.String(), poolKeyMark) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if got := k.use("p-build", "tree"); !strings.HasPrefix(got, "409 ") {
		t.Errorf("use with chrome-pool down: %s", got)
	}
}

// The gate opens the door's path for the pane's own token, and no path
// beside it.
func TestLoginDoorOpen(t *testing.T) {
	for route, want := range map[string]bool{
		"GET logins/tree-1a2b/mcp": true, "POST logins/tree-1a2b/mcp": true, "DELETE logins/tree-1a2b/mcp": true,
		"PUT logins/tree-1a2b/mcp": false, "PATCH logins/tree-1a2b/mcp": false,
		"POST logins/tree-1a2b": false, "POST logins//mcp": false, "POST logins/a/b/mcp": false,
		"POST logins/tree-1a2b/mcp/x": false, "POST logins/tree-1a2b/mcpx": false, "POST keys/tree-1a2b/mcp": false,
		"POST logins": false, "POST prompt": false,
	} {
		method, tail, _ := strings.Cut(route, " ")
		if got := loginDoorOpen(method, tail); got != want {
			t.Errorf("%s: %v, want %v", route, got, want)
		}
	}
	// Through the gate itself: another pane's token opens nothing, and a
	// path with an escaped piece is never one of the open ones.
	k := newLoginsRig(t)
	repo, _, _ := k.levels()
	id := k.addLogin(repo, site("tree"))
	other := k.peersSvc.MintPaneToken("p-build")
	for target, token := range map[string]string{
		"/v1/panes/p-main/logins/" + id + "/mcp":               other,
		"/v1/panes/p-build/logins/" + id + "/..%2Fmcp":         other,
		"/v1/panes/p-build/logins/" + id + "/mcp/..%2F..%2Fx":  other,
		"/v1/panes/p-build/logins/..%2F..%2Fsessions/" + "mcp": other,
	} {
		if rec := k.call("POST", target, fromHere, token, `{}`); rec.Code != 401 {
			t.Errorf("%s: %d %s, want the gate's 401", target, rec.Code, rec.Body)
		}
	}
}
