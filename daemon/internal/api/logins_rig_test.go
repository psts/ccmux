package api

// What the login tests stand on: the keys' rig (repos, a window, four
// sessions, a person on the tailnet), a chrome-pool that is a test server,
// and runners that keep what they were told.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"ccmux.dev/ccmuxd/internal/logins"
	"ccmux.dev/ccmuxd/internal/store"
)

// poolKeyMark is ccmux's key for chrome-pool in these tests: no answer to a
// session or a person, and no log line, may hold it.
const poolKeyMark = "pool-key-9f3b2a7c5d1e"

// fakePool is chrome-pool: it keeps what it was asked, and says of each
// login what a test set.
type fakePool struct {
	hs *httptest.Server

	mu       sync.Mutex
	calls    []string          // "PUT /login/x", in order
	bad      []string          // calls it refused: no key, another key, an Origin
	put      map[string]string // login id -> the body it was last sent
	state    map[string]string // login id -> what its site says
	lasting  bool
	screen   string        // what an open says of the server's screen; "" says nothing of it
	relogins []string      // the bodies of the relogins
	leaves   string        // the state a relogin leaves; "" changes nothing
	refuses  string        // a relogin answers 502 with this, the password after it
	doorSaw  []http.Header // the headers of each call to a door
	hold     chan struct{} // a relogin waits for it
	started  chan string   // told of each relogin that began
	events   chan string   // a door's GET streams these as they come
	streamed chan struct{} // closed when a door's GET has ended
	// inspect answers for POST /login/{id}/inspect by mode ("form", "signed_in").
	inspectRes map[string]logins.InspectResult
	inspectErr map[string]string
	inspectFn  func(id, mode string) (logins.InspectResult, string)
}

func newFakePool(t *testing.T) *fakePool {
	t.Helper()
	p := &fakePool{
		put: map[string]string{}, state: map[string]string{}, lasting: true,
		started:    make(chan string, 20),
		inspectRes: map[string]logins.InspectResult{},
		inspectErr: map[string]string{},
	}
	p.hs = httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.hs.Close)
	return p
}

func (p *fakePool) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	call := r.Method + " " + r.URL.Path
	p.mu.Lock()
	p.calls = append(p.calls, call)
	if r.Header.Get("Authorization") != "Bearer "+poolKeyMark || r.Header.Get("Origin") != "" {
		p.bad = append(p.bad, call)
		p.mu.Unlock()
		http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
		return
	}
	p.mu.Unlock()
	id, what, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/login/"), "/")
	switch r.Method + " " + what {
	case "PUT ":
		p.set(func() { p.put[id] = string(body) })
		w.WriteHeader(http.StatusNoContent)
	case "DELETE ":
		p.set(func() { delete(p.put, id) })
		w.WriteHeader(http.StatusNoContent)
	case "GET status":
		p.status(w, id)
	case "POST open":
		p.open(w, id)
	case "POST inspect":
		p.inspect(w, id, string(body))
	case "POST relogin":
		p.relogin(w, id, string(body))
	case "GET mcp", "POST mcp", "DELETE mcp":
		p.door(w, r, string(body))
	default:
		http.Error(w, `{"error":"no such route"}`, http.StatusNotFound)
	}
}

// open answers as chrome-pool does: the window, and the screen when it
// knows it.
func (p *fakePool) open(w http.ResponseWriter, id string) {
	p.mu.Lock()
	out := map[string]any{"opened": true, "window": "LOGIN " + id}
	if p.screen != "" {
		out["screen"] = p.screen
	}
	p.mu.Unlock()
	_ = json.NewEncoder(w).Encode(out)
}

func (p *fakePool) inspect(w http.ResponseWriter, id, body string) {
	var in struct{ Mode string }
	_ = json.Unmarshal([]byte(body), &in)
	p.mu.Lock()
	fn := p.inspectFn
	res := p.inspectRes[in.Mode]
	errMsg := p.inspectErr[in.Mode]
	p.mu.Unlock()
	if fn != nil {
		res, errMsg = fn(id, in.Mode)
	}
	if errMsg != "" {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": errMsg})
		return
	}
	_ = json.NewEncoder(w).Encode(res)
}

func (p *fakePool) set(do func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	do()
}

// status answers as chrome-pool does: a login it was never sent is unknown
// to it.
func (p *fakePool) status(w http.ResponseWriter, id string) {
	p.mu.Lock()
	_, known := p.put[id]
	state, lasting := p.state[id], p.lasting
	p.mu.Unlock()
	if !known {
		http.Error(w, `{"error":"no such login"}`, http.StatusNotFound)
		return
	}
	if state == "" {
		state = store.LoginSignedOut
	}
	json.NewEncoder(w).Encode(map[string]any{"state": state, "lasting_cookie": lasting, "checked_at": 1})
}

func (p *fakePool) relogin(w http.ResponseWriter, id, body string) {
	p.mu.Lock()
	p.relogins = append(p.relogins, body)
	hold, refuses := p.hold, p.refuses
	p.mu.Unlock()
	p.started <- id
	if hold != nil {
		<-hold
	}
	if refuses != "" {
		var in struct{ Password string }
		_ = json.Unmarshal([]byte(body), &in)
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{"error": refuses + " " + in.Password})
		return
	}
	p.set(func() {
		if p.leaves != "" {
			p.state[id] = p.leaves
		}
	})
	p.status(w, id)
}

// tabItForgot is an MCP session the fake chrome-pool does not know.
const tabItForgot = "tab-it-forgot"

// door is a login's MCP server: it says what it was sent, gives a new
// caller a session, refuses a session it does not know, and streams events
// to a GET.
func (p *fakePool) door(w http.ResponseWriter, r *http.Request, body string) {
	p.mu.Lock()
	p.doorSaw = append(p.doorSaw, r.Header.Clone())
	events, streamed := p.events, p.streamed
	p.mu.Unlock()
	w.Header().Set("Set-Cookie", "door=1")
	w.Header().Set("X-Door-Secret", poolKeyMark)
	if r.Method == http.MethodGet && events != nil {
		defer close(streamed)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for e := range events {
			fmt.Fprintf(w, "data: %s\n\n", e)
			w.(http.Flusher).Flush()
		}
		return
	}
	switch r.Header.Get(logins.SessionHeader) {
	case "":
		w.Header().Set(logins.SessionHeader, "tab-of-"+r.Header.Get("X-Ccmux-Client"))
	case tabItForgot:
		http.Error(w, `{"error":"no such session"}`, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"echo":%q}`, body)
}

// did is the calls chrome-pool got that hold a word, in order.
func (p *fakePool) did(word string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, c := range p.calls {
		if strings.Contains(c, word) {
			out = append(out, c)
		}
	}
	return out
}

// loginSup is the sessions' supervisor: it keeps what sessions were told
// and which were set to restart.
type loginSup struct {
	*fakeRunners
	mu        sync.Mutex
	told      []string // "session: text"
	restarted []string
}

func (f *loginSup) Send(id, text, sender string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.told = append(f.told, id+" ("+sender+"): "+text)
	return "p1", nil
}

func (f *loginSup) RestartBetweenTurns(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restarted = append(f.restarted, id)
	return nil
}

// loginRows is the session rows: every session of the rig, on the SDK a
// test gave it (Claude's when it gave none).
type loginRows struct {
	fakeRunnerRows
	sdk    map[string]string
	broken map[string]bool // the sessions whose row cannot be read
}

func (r loginRows) RunnerSession(id string) (*store.RunnerSession, error) {
	if r.broken[id] {
		return nil, errors.New("database is locked")
	}
	return &store.RunnerSession{ID: id, SDK: r.sdk[id]}, nil
}

type loginsRig struct {
	*keysRig
	t     *testing.T
	pool  *fakePool
	sup   *loginSup
	rows  loginRows
	procs map[string]*fakeProc // session id -> its runner
}

func newLoginsRig(t *testing.T) *loginsRig {
	t.Helper()
	k := &loginsRig{keysRig: newKeysRig(t), t: t, pool: newFakePool(t), sup: &loginSup{fakeRunners: &fakeRunners{}},
		rows: loginRows{sdk: map[string]string{}, broken: map[string]bool{}}, procs: map[string]*fakeProc{}}
	keyFile := filepath.Join(t.TempDir(), "chrome-pool.key")
	if err := os.WriteFile(keyFile, []byte(poolKeyMark+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	k.SetLogins(k.st, &logins.Pool{URL: k.pool.hs.URL, KeyFile: keyFile})
	k.SetRunners(k.sup, k.rows)
	for _, id := range []string{"s-main", "s-build", "s-side", "s-radar"} {
		k.procs[id] = newProc("b-" + id)
	}
	k.SetRunnerDoors(RunnerDoors{Dial: func(id string) SessionRunner { return k.procs[id] }})
	return k
}

// site is a login as a person fills it in, for a site of that name.
func site(name string, more ...string) string {
	return fmt.Sprintf(`{"name":%q,"address":"https://%s.example.com/home","check":{"signedInSelector":"#me"}%s}`, name, name, strings.Join(more, ""))
}

// withPassword is the parts of a login that name a key for its password.
func withPassword(key string) string {
	return fmt.Sprintf(`,"username":"pat","passwordKey":%q,"form":{"usernameSelector":"#u","passwordSelector":"#p","submitSelector":"#go"}`, key)
}

// addLogin adds a login at a level (a path as keysRig.levels gives them)
// and answers its id.
func (k *loginsRig) addLogin(at, body string) string {
	k.t.Helper()
	out := k.away(k.t, "POST", at+"/logins", body)
	if out["door"] != "" {
		k.t.Fatalf("chrome-pool did not take the login: %v", out["door"])
	}
	return out["login"].(map[string]any)["id"].(string)
}

// tool is a session's login tool: one call of the pane route, on the
// pane's own token.
func (k *loginsRig) tool(pane, body string) *httptest.ResponseRecorder {
	return k.call("POST", "/v1/panes/"+pane+"/logins", fromHere, k.peersSvc.MintPaneToken(pane), body)
}

// use is `login use NAME` that does not wait for a person, in short: "ready",
// "waiting <card>" or the refusal.
func (k *loginsRig) use(pane, name string) string {
	k.t.Helper()
	rec := k.tool(pane, fmt.Sprintf(`{"action":"use","name":%q,"why":"to read the tree"}`, name))
	var out struct {
		Ready   bool
		Waiting int
		Error   string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		k.t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	switch {
	case out.Ready:
		return "ready"
	case out.Waiting != 0:
		return fmt.Sprint("waiting ", out.Waiting)
	}
	return fmt.Sprint(rec.Code, " ", out.Error)
}

// door is one call of a session's browser for a login, on a pane's token.
func (k *loginsRig) door(method, pane, login, body string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/v1/panes/"+pane+"/logins/"+login+"/mcp", strings.NewReader(body))
	req.RemoteAddr, req.Host = fromHere, "127.0.0.1:7900"
	req.Header.Set("Authorization", "Bearer "+k.peersSvc.MintPaneToken(pane))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	k.Handler().ServeHTTP(rec, req)
	return rec
}

// signedIn sets what a login's site says.
func (k *loginsRig) signedIn(id string, yes bool) {
	k.pool.set(func() {
		k.pool.state[id] = store.LoginSignedOut
		if yes {
			k.pool.state[id] = store.LoginSignedIn
		}
	})
}

// card answers a card as a person at the page.
func (k *loginsRig) card(b *browser, id int, do string) *httptest.ResponseRecorder {
	return b.send("POST", fmt.Sprintf("/v1/login-asks/%d", id), fmt.Sprintf(`{"do":%q}`, do))
}

// runnerDid is what a session's runner was told, in order.
func (k *loginsRig) runnerDid(session string) []string {
	p := k.procs[session]
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.did...)
}
