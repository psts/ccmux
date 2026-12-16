package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/passkeys"
	"ccmux.dev/ccmuxd/internal/peers"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
)

// keyValueMark is the value that must never be seen but on the pane route.
const keyValueMark = "MARKER-value-0001"

// keysRig is a gated daemon with two repos (app, blog) and a role agent
// in the window Shop, and app's sessions: its main one, a builder in a
// worktree, and another repo's helper, which is in the repo it looks at.
type keysRig struct {
	*Server
	st       *store.SQLite
	app      string // app's main folder
	window   string
	login    string
	verified bool
}

func (k *keysRig) Resolve(string) (string, string, bool) { return k.login, k.login, k.verified }

func newKeysRig(t *testing.T) *keysRig {
	t.Helper()
	app, blog := todoGitRepo(t, "app"), todoGitRepo(t, "blog")
	worktree := filepath.Join(filepath.Dir(app), "wt-task-7")
	todoGit(t, app, "worktree", "add", "-q", "-b", "task/7", worktree)
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, ws := range []*model.Workspace{
		{ID: "ws-app", Name: "app", RepoPath: app, TmuxSession: "ccmux-keys-app"},
		{ID: "ws-blog", Name: "blog", RepoPath: blog, TmuxSession: "ccmux-keys-blog"},
		{ID: "ws-radar", Name: "radar", RepoPath: t.TempDir(), Agent: "radar", TmuxSession: "ccmux-keys-radar"},
	} {
		if err := st.SaveWorkspace(ws); err != nil {
			t.Fatal(err)
		}
	}
	mgr := manager.New(t.Context(), &tmux.Server{Socket: "ccmux-api-keys-none"}, st)
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ws-app", "ws-blog", "ws-radar"} {
		if err := mgr.SeedWindowMembership(id, "Shop"); err != nil {
			t.Fatal(err)
		}
	}
	for _, sess := range []store.RunnerSession{
		{ID: "s-main", PaneID: "p-main", WorkspaceID: "ws-app", Kind: store.SessionLead, Cwd: app},
		{ID: "s-build", PaneID: "p-build", WorkspaceID: "ws-app", Name: "app-task-7", ThreadID: 1, Cwd: worktree},
		{ID: "s-side", PaneID: "p-side", WorkspaceID: "ws-blog", Name: "blog-for-app", ThreadID: 2, Cwd: blog},
		{ID: "s-radar", PaneID: "p-radar", WorkspaceID: "ws-radar", Kind: store.SessionAgent, Name: "radar"},
	} {
		sess.Wanted = store.SessionRunning
		mgr.SyncRunnerPane(sess)
	}
	s := NewServer(mgr)
	s.peersSvc = peers.NewService(st, mgr, testSecret)
	s.SetKeys(st)
	s.SetPasskeys(st, func() passkeys.Site { return passkeys.HTTPS(passkeySite) })
	s.SetAPIToken(gateToken)
	s.own.addrs = func() ([]net.Addr, error) {
		return []net.Addr{&net.IPNet{IP: net.ParseIP("100.99.0.1"), Mask: net.CIDRMask(32, 32)}}, nil
	}
	window, err := mgr.WindowOfWorkspace("ws-app")
	if err != nil || window == "" {
		t.Fatalf("window = %q, %v", window, err)
	}
	k := &keysRig{Server: s, st: st, app: app, window: window, login: "pat@example.com", verified: true}
	s.SetIdentityResolver(k)
	return k
}

func (k *keysRig) call(method, target, from, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.RemoteAddr, req.Host = from, "127.0.0.1:7900"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	k.Handler().ServeHTTP(rec, req)
	return rec
}

// away is a call from another device on the tailnet, which must be taken.
func (k *keysRig) away(t *testing.T, method, target, body string) map[string]any {
	t.Helper()
	rec := k.call(method, target, fromAway, "", body)
	if rec.Code >= 300 {
		t.Fatalf("%s %s = %d %s", method, target, rec.Code, rec.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (k *keysRig) pane(pane, body string) *httptest.ResponseRecorder {
	return k.call("POST", "/v1/panes/"+pane+"/keys", fromHere, k.peersSvc.MintPaneToken(pane), body)
}

func (k *keysRig) add(t *testing.T, at, name, value string) int {
	t.Helper()
	out := k.away(t, "POST", at+"/keys", fmt.Sprintf(`{"name":%q,"note":"for tests","value":%q}`, name, value))
	return int(out["key"].(map[string]any)["id"].(float64))
}

func (k *keysRig) levels() (repo, window, global string) {
	return "/v1/workspaces/ws-app", "/v1/windows/" + k.window, "/v1"
}

// Each kind of session gets its own levels, whatever folder it works in.
func TestKeys_EachSessionGetsItsOwnLevels(t *testing.T) {
	k := newKeysRig(t)
	repo, window, global := k.levels()
	k.add(t, global, "API", "global-value")
	k.add(t, window, "API", "window-value")
	k.add(t, repo, "API", "repo-value-1")
	k.add(t, repo, "APP_ONLY", "app-only-value")
	for pane, want := range map[string]string{"p-main": "repo-value-1", "p-build": "repo-value-1", "p-side": "window-value", "p-radar": "window-value"} {
		rec := k.pane(pane, `{"names":["API"],"command":"npm test"}`)
		if rec.Code != 200 || rec.Body.String() != `{"values":{"API":"`+want+`"}}`+"\n" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %s (%v), want %s", pane, rec.Code, rec.Body, rec.Header(), want)
		}
	}
	for _, pane := range []string{"p-side", "p-radar"} {
		if rec := k.pane(pane, `{"names":["API","APP_ONLY"]}`); rec.Code != 404 || strings.Contains(rec.Body.String(), "value") {
			t.Errorf("%s asks for another repo's key: %d %s", pane, rec.Code, rec.Body)
		}
	}
	if rec := k.pane("p-build", `{}`); rec.Body.String() != `{"keys":[{"name":"API","note":"for tests","level":"repo"},{"name":"APP_ONLY","note":"for tests","level":"repo"}]}`+"\n" {
		t.Errorf("the list = %s", rec.Body)
	}
	// The log: who used it, where, on what level.
	uses, err := k.st.KeyUses([]store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var who []string
	for _, u := range uses {
		if u.Action == store.KeyUsed {
			who = append(who, u.Who+" "+u.WorkspaceID+" "+u.Command)
		}
	}
	if len(who) != 2 || !strings.Contains(fmt.Sprint(who), "app-task-7 ws-app npm test") || !strings.Contains(fmt.Sprint(who), "app ws-app npm test") {
		t.Errorf("used by %q", who)
	}
}

func TestKeys_ThePaneRouteWantsThatPanesTokenAndALivePane(t *testing.T) {
	k := newKeysRig(t)
	_, _, global := k.levels()
	k.add(t, global, "API", keyValueMark)
	ask := `{"names":["API"]}`
	own := k.peersSvc.MintPaneToken("p-main")
	for what, c := range map[string]struct {
		from, token string
		want        int
	}{
		"no token": {fromHere, "", 401}, "another pane's token": {fromHere, k.peersSvc.MintPaneToken("p-build"), 401},
		"the API token alone": {fromHere, gateToken, 401}, "this host's tailnet address": {"100.99.0.1:5000", own, 403},
		"another device": {fromAway, own, 403}, "its own": {fromHere, own, 200},
	} {
		rec := k.call("POST", "/v1/panes/p-main/keys", c.from, c.token, ask)
		if rec.Code != c.want || (c.want != 200 && strings.Contains(rec.Body.String(), keyValueMark)) {
			t.Errorf("%s: %d %s, want %d", what, rec.Code, rec.Body, c.want)
		}
	}
	k.mgr.SyncRunnerPane(store.RunnerSession{ID: "s-main", PaneID: "p-main", WorkspaceID: "ws-app", Wanted: store.SessionDone})
	if rec := k.call("POST", "/v1/panes/p-main/keys", fromHere, own, ask); rec.Code != 404 || !strings.Contains(rec.Body.String(), "has ended") {
		t.Errorf("a pane that has ended: %d %s", rec.Code, rec.Body)
	}
}

func TestKeys_WhoMayManageThem(t *testing.T) {
	k := newKeysRig(t)
	repo, _, _ := k.levels()
	body := `{"name":"API","value":"a-value-12"}`
	k.mgr.SetOwner("owner@example.com")
	if rec := k.call("POST", repo+"/keys", fromHere, gateToken, body); rec.Code != 201 {
		t.Fatalf("with the API token: %d %s", rec.Code, rec.Body)
	}
	for _, from := range []string{fromHere, "100.99.0.1:5000"} {
		for _, token := range []string{"", k.peersSvc.MintPaneToken("p-main")} {
			if rec := k.call("GET", repo+"/keys", from, token, ""); !refusedByGate(rec) {
				t.Errorf("from %s without the API token: %d", from, rec.Code)
			}
		}
	}
	k.away(t, "PATCH", "/v1/keys/1", `{"note":"new"}`)
	k.verified = false
	if rec := k.call("GET", repo+"/keys?user=pat@example.com", fromAway, "", ""); rec.Code != 403 {
		t.Errorf("a device the tailnet does not vouch for: %d %s", rec.Code, rec.Body)
	}
	uses, _ := k.st.KeyUses([]store.KeyScope{{Scope: store.KeyRepo, ScopeID: k.app}}, 10)
	if len(uses) != 2 || uses[0].Who != "pat@example.com" || uses[1].Who != thisMachine {
		t.Errorf("who did it = %+v, want the login, and no owner for the local caller", uses)
	}
}

func TestKeys_TheListSaysWhichOneWins(t *testing.T) {
	k := newKeysRig(t)
	repo, window, global := k.levels()
	k.add(t, global, "API", "global-value")
	k.add(t, window, "API", "window-value")
	id := k.add(t, repo, "API", "repo-value-1")
	replaced := func(at string) string {
		out := ""
		for _, e := range k.away(t, "GET", at+"/keys", "")["keys"].([]any) {
			e := e.(map[string]any)
			out += fmt.Sprint(e["scope"], ":", e["replacedBy"], " ")
		}
		return out
	}
	if got := replaced(repo); got != "global:repo window:repo repo:<nil> " {
		t.Errorf("the repo's list: %s", got)
	}
	k.away(t, "DELETE", fmt.Sprintf("/v1/keys/%d", id), "")
	if got := replaced(repo); got != "global:window window:<nil> " {
		t.Errorf("after a delete: %s", got)
	}
	if got := replaced(global); got != "global:<nil> " {
		t.Errorf("everywhere: %s", got)
	}
	for target, want := range map[string]int{"/v1/workspaces/nope/keys": 404, "/v1/windows/nope/keys": 404, "/v1/workspaces/ws-radar/keys": 400} {
		if rec := k.call("GET", target, fromAway, "", ""); rec.Code != want {
			t.Errorf("%s = %d %s", target, rec.Code, rec.Body)
		}
	}
}

// A level that cannot be worked out refuses the request: the wider levels
// alone would give another key of the same name.
func TestKeys_AnUnreadableLevelRefuses(t *testing.T) {
	k := newKeysRig(t)
	_, _, global := k.levels()
	k.add(t, global, "API", keyValueMark)
	k.keys.repos.Git = func(string, ...string) (string, error) { return "", fmt.Errorf("git is broken") }
	if rec := k.pane("p-build", `{"names":["API"]}`); rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), keyValueMark) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// One value, put through every route and every refusal: it is in no answer
// but the pane route's, no log line and no use row.
func TestKeys_AValueIsInNoAnswerLogOrUseRow(t *testing.T) {
	k := newKeysRig(t)
	repo, window, global := k.levels()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	m := keyValueMark
	var said strings.Builder
	say := func(method, target, body string) {
		said.WriteString(k.call(method, target, fromAway, "", body).Body.String())
	}
	for _, at := range []string{repo, window, global} {
		say("POST", at+"/keys", `{"name":"API","value":"`+m+`"}`)
		say("POST", at+"/keys", `{"name":"API","value":"`+m+`"}`)
		say("POST", at+"/keys", `{"name":"PATH","value":"`+m+`"}`)
		say("POST", at+"/keys", `{"name":"B","value":"`+m+`\u0000"}`)
		say("POST", at+"/keys", `{"name":"B","value":["`+m+`"]}`)
		say("POST", at+"/keys", `{"name":"B","value":"`+m)
		say("POST", at+"/keys", m)
	}
	say("PATCH", "/v1/keys/1", `{"value":"`+m+`","note":"n"}`)
	say("PATCH", "/v1/keys/99", `{"value":"`+m+`"}`)
	if rec := k.pane("p-main", `{"names":["API"],"command":"curl -H 'x: `+m+`' ; echo `+m+m+`"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), m) {
		t.Fatalf("the pane route: %d %s", rec.Code, rec.Body)
	}
	said.WriteString(k.pane("p-main", `{"names":["NOPE"],"command":"`+m+`"}`).Body.String())
	said.WriteString(k.pane("p-main", `{}`).Body.String())
	k.keys.repos.Git = func(string, ...string) (string, error) { return "", fmt.Errorf("broken") }
	_, _, _ = k.busContextOfPane("p-main")
	k.keys.repos.Git = nil
	for _, at := range []string{repo, window, global} {
		say("GET", at+"/keys", "")
		say("GET", at+"/keys/uses", "")
	}
	text, _, _ := k.busContextOfPane("p-main")
	said.WriteString(text)
	if !strings.Contains(said.String(), "curl -H 'x: [API]' ; echo [API][API]") || !strings.Contains(text, "- API") {
		t.Fatalf("the use log keeps the command with the name in place of the value, and the session is told the name:\n%s", said.String())
	}
	if strings.Contains(said.String(), m) || strings.Contains(logged.String(), m) {
		t.Fatalf("the value is in an answer or the log:\n%s\n%s", said.String(), logged.String())
	}
}
