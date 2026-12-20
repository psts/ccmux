package logins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/store"
)

const poolKey = "ccmux-key-for-the-pool"

// seenCall is one request the fake chrome-pool got.
type seenCall struct {
	Method, Path, Body string
	Header             http.Header
}

// fakePool is chrome-pool for a test: it keeps what it was sent and answers
// what answer says.
type fakePool struct {
	t      *testing.T
	srv    *httptest.Server
	calls  []seenCall
	answer func(w http.ResponseWriter, c seenCall)
}

func newFakePool(t *testing.T) (*fakePool, *Pool) {
	t.Helper()
	f := &fakePool{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c := seenCall{Method: r.Method, Path: r.URL.Path, Body: string(body), Header: r.Header.Clone()}
		f.calls = append(f.calls, c)
		if r.Header.Get("Authorization") != "Bearer "+poolKey || r.Header.Get("Origin") != "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if f.answer != nil {
			f.answer(w, c)
		}
	}))
	t.Cleanup(f.srv.Close)
	file := filepath.Join(t.TempDir(), "chrome-pool.key")
	if err := os.WriteFile(file, []byte(poolKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f, &Pool{URL: f.srv.URL, KeyFile: file}
}

func TestLoginsAreOffWithoutTheKeyAndSayWhy(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, c := range map[string]struct {
		pool *Pool
		says string
	}{
		"no pool":                {nil, "given no file"},
		"no file named":          {&Pool{}, "given no file"},
		"a file that is missing": {&Pool{KeyFile: filepath.Join(dir, "none")}, "is not there"},
		"a file others can read": {&Pool{KeyFile: write("open", poolKey, 0o644)}, "chmod 600"},
		"an empty file":          {&Pool{KeyFile: write("empty", "\n", 0o600)}, "on one line"},
		"two lines":              {&Pool{KeyFile: write("two", "a\nb\n", 0o600)}, "on one line"},
	} {
		var off *Off
		if err := c.pool.Ready(); !errors.As(err, &off) || !strings.Contains(off.Why, c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// And no call is made without it.
	f, p := newFakePool(t)
	p.KeyFile = filepath.Join(dir, "none")
	var off *Off
	if _, err := p.Status(context.Background(), "a"); !errors.As(err, &off) || len(f.calls) != 0 {
		t.Errorf("a status with no key: %v, %d calls", err, len(f.calls))
	}
}

func TestEveryCallCarriesTheKeyAndNoOrigin(t *testing.T) {
	f, p := newFakePool(t)
	f.answer = func(w http.ResponseWriter, c seenCall) {
		switch {
		case c.Path == "/login":
			_, _ = io.WriteString(w, `[{"id":"a-1","state":"signed_in"}]`)
		case strings.HasSuffix(c.Path, "/status"):
			_, _ = io.WriteString(w, `{"state":"signed_in","lasting_cookie":true,"checked_at":1700000000000}`)
		case strings.HasSuffix(c.Path, "/open"):
			_, _ = io.WriteString(w, `{"opened":true,"window":"LOGIN heritage-1a2b","screen":"vnc://100.64.0.9:5902"}`)
		}
	}
	ctx := context.Background()
	l := store.Login{ID: "heritage-1a2b", Address: "https://www.example.com/login",
		Check: store.LoginCheck{URL: "https://www.example.com/me", SignedInSelector: ".avatar"},
		Form:  store.LoginForm{UsernameSelector: "#u", PasswordSelector: "#p", SubmitSelector: "#go"}}
	if err := p.Put(ctx, l); err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(f.calls[0].Body), &sent); err != nil {
		t.Fatal(err)
	}
	want := `{"address":"https://www.example.com/login","check":{"signed_in_selector":".avatar","url":"https://www.example.com/me"},"form":{"password_selector":"#p","submit_selector":"#go","username_selector":"#u"}}`
	if got, _ := json.Marshal(sent); string(got) != want {
		t.Errorf("what PUT sent:\n%s\nwant\n%s", got, want)
	}
	// A login with no form sends none: chrome-pool refuses half of one, and
	// the page it checks is the site's own when none is named.
	if err := p.Put(ctx, store.Login{ID: "plain-1a2b", Address: "https://www.example.com/", Check: store.LoginCheck{SignedInSelector: ".avatar"}}); err != nil {
		t.Fatal(err)
	}
	if got, want := f.calls[len(f.calls)-1].Body, `{"address":"https://www.example.com/","check":{"url":"https://www.example.com/","signed_in_selector":".avatar"}}`; strings.TrimSpace(got) != want {
		t.Errorf("what PUT sent for a login with no form:\n%s\nwant\n%s", got, want)
	}
	st, err := p.Status(ctx, l.ID)
	if err != nil || !st.SignedIn() || !st.LastingCookie || st.CheckedAt != 1700000000000 {
		t.Errorf("status: %+v, %v", st, err)
	}
	if o, err := p.Open(ctx, l.ID); err != nil || o.Screen != "vnc://100.64.0.9:5902" || o.Window != "LOGIN heritage-1a2b" {
		t.Errorf("open: %+v, %v", o, err)
	}
	if list, err := p.List(ctx); err != nil || len(list) != 1 || list[0].ID != "a-1" {
		t.Errorf("list: %v, %v", list, err)
	}
	if err := p.Delete(ctx, l.ID); err != nil {
		t.Error(err)
	}
	bare := store.Login{ID: "bare-1", Address: "https://www.example.com/login", Check: store.LoginCheck{SignedInSelector: ".me"}}
	if err := p.Put(ctx, bare); err != nil || !strings.Contains(f.calls[len(f.calls)-1].Body, `"url":"https://www.example.com/login"`) {
		t.Errorf("a login with no page to check is checked on its own address: %v, %s", err, f.calls[len(f.calls)-1].Body)
	}
	f.calls = f.calls[:len(f.calls)-1]
	routes := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		routes = append(routes, c.Method+" "+c.Path)
		if c.Header.Get("Authorization") != "Bearer "+poolKey || c.Header.Get("Origin") != "" {
			t.Errorf("%s %s: wrong key or an Origin: %v", c.Method, c.Path, c.Header)
		}
	}
	if got := strings.Join(routes, ", "); got != "PUT /login/heritage-1a2b, PUT /login/plain-1a2b, GET /login/heritage-1a2b/status, POST /login/heritage-1a2b/open, GET /login, DELETE /login/heritage-1a2b" {
		t.Errorf("the routes: %s", got)
	}
}

func TestUnknownIsNeverSignedIn(t *testing.T) {
	f, p := newFakePool(t)
	for _, state := range []string{"unknown", "", "SIGNED_IN", "signed-in", "yes"} {
		f.answer = func(w http.ResponseWriter, _ seenCall) {
			_ = json.NewEncoder(w).Encode(map[string]any{"state": state})
		}
		st, err := p.Status(context.Background(), "a")
		if err != nil || st.SignedIn() || st.State != store.LoginUnknown {
			t.Errorf("state %q read as %+v, %v", state, st, err)
		}
	}
	f.answer = func(w http.ResponseWriter, _ seenCall) { _, _ = io.WriteString(w, "<html>") }
	if st, err := p.Status(context.Background(), "a"); err == nil || st.SignedIn() {
		t.Errorf("an answer that is no JSON: %+v, %v", st, err)
	}
}

func TestChromePoolsNoIsSaidInItsWords(t *testing.T) {
	f, p := newFakePool(t)
	f.answer = func(w http.ResponseWriter, c seenCall) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"no login a"}`)
	}
	_, err := p.Status(context.Background(), "a")
	var pe *PoolError
	if !errors.As(err, &pe) || pe.Status != 404 || !NotFound(err) || !strings.Contains(pe.Msg, "no login a") {
		t.Errorf("a 404: %v", err)
	}
	if err := p.Delete(context.Background(), "a"); err != nil {
		t.Errorf("deleting what chrome-pool does not know: %v", err)
	}
	p.URL = "http://127.0.0.1:1"
	if _, err := p.Status(context.Background(), "a"); !errors.As(err, &pe) || pe.Status != 0 || strings.Contains(pe.Msg, "127.0.0.1:1/login") {
		t.Errorf("a chrome-pool that is down: %v", err)
	}
	// A wrong key is chrome-pool's 403, and the error says where to look.
	f2, p2 := newFakePool(t)
	if err := os.WriteFile(p2.KeyFile, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p2.Status(context.Background(), "a"); !errors.As(err, &pe) || pe.Status != 403 || !strings.Contains(pe.Msg, "/etc/chrome-pool.keys") || len(f2.calls) != 1 {
		t.Errorf("a wrong key: %v", err)
	}
}

func TestAPasswordIsInTheCallsBodyAndInNoError(t *testing.T) {
	const password = "MARKER-password-0001"
	f, p := newFakePool(t)
	f.answer = func(w http.ResponseWriter, _ seenCall) {
		_, _ = io.WriteString(w, `{"state":"signed_in","lasting_cookie":false,"checked_at":5}`)
	}
	st, err := p.Relogin(context.Background(), "a", "pat@example.com", password)
	if err != nil || !st.SignedIn() {
		t.Fatalf("relogin: %+v, %v", st, err)
	}
	if c := f.calls[0]; c.Method != "POST" || c.Path != "/login/a/relogin" || c.Body != `{"password":"`+password+`","username":"pat@example.com"}` {
		t.Errorf("what was sent: %+v", c)
	}
	// A chrome-pool that broke its promise and echoed the password.
	f.answer = func(w http.ResponseWriter, c seenCall) {
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "the page refused " + password})
	}
	_, err = p.Relogin(context.Background(), "a", "pat@example.com", password)
	if err == nil || strings.Contains(err.Error(), password) || !strings.Contains(err.Error(), "the page refused [hidden]") {
		t.Errorf("the error of a failed relogin: %v", err)
	}
}

func TestADoorsCallIsPassedWithItsOwnHeadersOnly(t *testing.T) {
	f, p := newFakePool(t)
	f.answer = func(w http.ResponseWriter, _ seenCall) {
		w.Header().Set("Mcp-Session-Id", "tab-7")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "a=b")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}
	in := http.Header{}
	for k, v := range map[string]string{
		"Accept": "application/json, text/event-stream", "Content-Type": "application/json", "Mcp-Session-Id": "s1",
		"Mcp-Protocol-Version": "2025-11-25", "Last-Event-Id": "9", "Authorization": "Bearer the-panes-token",
		"Origin": "http://evil.example", "Cookie": "x=y", "X-Ccmux-Client": "forged",
	} {
		in.Set(k, v)
	}
	res, err := p.Pass(context.Background(), "heritage-1", "pane-1", http.MethodPost, in, strings.NewReader(`{"jsonrpc":"2.0"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	got := f.calls[0]
	if got.Method != "POST" || got.Path != "/login/heritage-1/mcp" || got.Body != `{"jsonrpc":"2.0"}` {
		t.Errorf("the call: %+v", got)
	}
	for name, want := range map[string]string{
		"Accept": "application/json, text/event-stream", "Content-Type": "application/json", "Mcp-Session-Id": "s1",
		"Mcp-Protocol-Version": "2025-11-25", "Last-Event-Id": "9", "Authorization": "Bearer " + poolKey,
		"Origin": "", "Cookie": "", "X-Ccmux-Client": "pane-1",
	} {
		if got.Header.Get(name) != want {
			t.Errorf("header %s: %q, want %q", name, got.Header.Get(name), want)
		}
	}
	back := http.Header{}
	AnswerHeaders(back, res.Header)
	if back.Get("Mcp-Session-Id") != "tab-7" || back.Get("Content-Type") != "application/json" || back.Get("Set-Cookie") != "" {
		t.Errorf("what goes back: %v", back)
	}
	if err := p.EndSession(context.Background(), "heritage-1", "pane-1", "tab-7"); err != nil {
		t.Fatal(err)
	}
	if end := f.calls[1]; end.Method != "DELETE" || end.Path != "/login/heritage-1/mcp" || end.Header.Get("Mcp-Session-Id") != "tab-7" {
		t.Errorf("the end of a session: %+v", end)
	}
}

func TestEndingASessionSaysWhenTheTabIsStillOpen(t *testing.T) {
	f, p := newFakePool(t)
	status := http.StatusOK
	f.answer = func(w http.ResponseWriter, c seenCall) {
		w.WriteHeader(status)
		if status >= 400 {
			_, _ = io.WriteString(w, `{"error":"the door is stuck"}`)
		}
	}
	for _, c := range []struct {
		status int
		ended  bool
	}{{200, true}, {204, true}, {404, true}, {409, false}, {500, false}} {
		status = c.status
		err := p.EndSession(context.Background(), "heritage-1", "pane-1", "tab-7")
		var pe *PoolError
		if c.ended != (err == nil) || (!c.ended && (!errors.As(err, &pe) || pe.Status != c.status || !strings.Contains(pe.Msg, "the door is stuck"))) {
			t.Errorf("an answer of %d: %v", c.status, err)
		}
	}
	// A key chrome-pool refuses is its 403, with where to look.
	if err := os.WriteFile(p.KeyFile, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	var pe *PoolError
	if err := p.EndSession(context.Background(), "heritage-1", "pane-1", "tab-7"); !errors.As(err, &pe) || pe.Status != 403 || !strings.Contains(pe.Msg, "/etc/chrome-pool.keys") {
		t.Errorf("a refused key: %v", err)
	}
}

// An open that chrome-pool answers with no body (204) opened all the same,
// and says nothing of a screen; a 200 with no JSON is still refused.
func TestOpenWithNoBodyOpened(t *testing.T) {
	f, p := newFakePool(t)
	code := http.StatusNoContent
	f.answer = func(w http.ResponseWriter, _ seenCall) { w.WriteHeader(code) }
	if o, err := p.Open(context.Background(), "a"); err != nil || o != (Opened{}) {
		t.Errorf("a 204: %+v, %v", o, err)
	}
	code = http.StatusOK
	if _, err := p.Open(context.Background(), "a"); err == nil {
		t.Error("a 200 with no body was taken")
	}
}
