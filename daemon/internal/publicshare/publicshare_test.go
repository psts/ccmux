package publicshare

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"github.com/gorilla/websocket"
)

func hello(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("the app")) }

func TestOnlyTheLinkGetsIn(t *testing.T) {
	r := newRig(t)
	var saw []*http.Request
	r.app("ws", 3000, func(w http.ResponseWriter, q *http.Request) { saw = append(saw, q); hello(w, q) })
	sh := r.live()
	for _, path := range []string{"/", "/?ccmux_key=", "/?ccmux_key=wrong", "/deep/page"} {
		res, body := r.visit(sh, path, func(q *http.Request) { q.Header.Set("Cookie", shareCookie+"=wrong") })
		if res.StatusCode != 404 || strings.Contains(strings.ToLower(body), "ccmux") || strings.Contains(body, "app") {
			t.Fatalf("%s: %d %q", path, res.StatusCode, body)
		}
	}
	if len(saw) != 0 {
		t.Fatal("the app saw a request without the link")
	}
	link, err := r.Link(sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(link)
	if u.Host != sh.Node+".tail0.ts.net" || u.Scheme != "https" {
		t.Fatal(link)
	}
	res, _ := r.visit(sh, "//evil.example/x?b=2&"+u.RawQuery+"&a=%20", nil)
	if got := res.Header.Get("Location"); res.StatusCode != 303 || got != "https://"+u.Host+"//evil.example/x?b=2&a=%20" {
		t.Fatalf("%d %s", res.StatusCode, got)
	}
	if res.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal(res.Header)
	}
	c := res.Cookies()[0]
	if c.Name != shareCookie || !c.Secure || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || c.MaxAge > 86400 || c.MaxAge < 86000 {
		t.Fatalf("%+v", c)
	}
	res, body := r.visit(sh, "/in?q=1", func(q *http.Request) {
		withCookie(sh, "own=1; ")(q)
		q.Header.Set("Tailscale-User-Login", "boss@example.com")
		q.Header.Set("X-Forwarded-Host", "liar")
	})
	if res.StatusCode != 200 || body != "the app" || res.Header.Get("X-Robots-Tag") != "noindex" {
		t.Fatalf("%d %q %v", res.StatusCode, body, res.Header)
	}
	q := saw[0]
	if q.Header.Get("Cookie") != "own=1" || q.Host != "app.dev.example.com" || q.Header.Get("X-Forwarded-Host") != u.Host || q.Header.Get("X-Forwarded-Proto") != "https" || q.Header.Get("Tailscale-User-Login") != "" || q.URL.RawQuery != "q=1" {
		t.Fatalf("%s %v", q.Host, q.Header)
	}
}

func TestOneSharesCookieOpensNoOther(t *testing.T) {
	r := newRig(t)
	r.app("ws", 3000, hello)
	r.host.change(func(f *fakeHost) { f.names["ws/two"] = model.Hostname{Name: "two", Port: 3000} })
	one := r.live()
	v, err := r.Start("ws", "two", "pat")
	if err != nil {
		t.Fatal(err)
	}
	r.until("two live", func() bool { return r.state(v.ID) == Live })
	if res, _ := r.visit(r.row(v.ID), "/", withCookie(one, "")); res.StatusCode != 404 {
		t.Fatal(res.StatusCode)
	}
}

// The Host header is the visitor's to choose, so it must choose nothing.
func TestAnyHostReachesOnlyThisSharesApp(t *testing.T) {
	r := newRig(t)
	r.app("ws", 3000, hello)
	r.app("other", 4000, func(w http.ResponseWriter, _ *http.Request) { t.Error("another repo's app was reached") })
	r.host.change(func(f *fakeHost) { f.names["other/blog"] = model.Hostname{Name: "blog", Port: 4000} })
	sh := r.live()
	for _, host := range []string{"ccmux.dev.sanlabs.io", "blog.dev.example.com", "sanlabs.tail0.ts.net", "127.0.0.1:7890", "localhost"} {
		for _, path := range []string{"/", "/v1/health", "/v1/workspaces"} {
			res, body := r.visit(sh, path, func(q *http.Request) { withCookie(sh, "")(q); q.Host = host })
			if res.StatusCode != 200 || body != "the app" {
				t.Fatalf("%s%s: %d %q", host, path, res.StatusCode, body)
			}
			if res, _ := r.visit(sh, path, func(q *http.Request) { q.Host = host }); res.StatusCode != 404 {
				t.Fatalf("%s%s without the link: %d", host, path, res.StatusCode)
			}
		}
	}
}

func TestRedirectsToTheDevHostnameStayPublic(t *testing.T) {
	r := newRig(t)
	to := ""
	r.app("ws", 3000, func(w http.ResponseWriter, _ *http.Request) { w.Header().Set("Location", to); w.WriteHeader(302) })
	sh := r.live()
	for from, want := range map[string]string{
		"https://app.dev.example.com/a?b=1":     "https://" + sh.Node + ".tail0.ts.net/a?b=1",
		"http://app.dev.example.com:3000/a":     "https://" + sh.Node + ".tail0.ts.net/a",
		"/login":                                "/login",
		"https://accounts.example.org/o?next=x": "https://accounts.example.org/o?next=x",
	} {
		to = from
		if res, _ := r.visit(sh, "/", withCookie(sh, "")); res.Header.Get("Location") != want {
			t.Errorf("%s -> %s", from, res.Header.Get("Location"))
		}
	}
}

func TestTheTimeIsUpWithNoSweepRunning(t *testing.T) {
	r := newRig(t)
	r.app("ws", 3000, hello)
	sh := r.live()
	r.forward(openFor - time.Second)
	if res, _ := r.visit(sh, "/", withCookie(sh, "")); res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	r.forward(time.Second)
	for _, path := range []string{"/", "/?" + keyParam + "=" + string(sh.Secret)} {
		if res, body := r.visit(sh, path, withCookie(sh, "")); res.StatusCode != 404 {
			t.Fatal(res.StatusCode, body)
		}
	}
	if _, err := r.Link(sh.ID); !errors.Is(err, ErrNoShare) {
		t.Fatal(err)
	}
	r.Sweep()
	r.until("the row and the node are gone", func() bool { return r.row(sh.ID) == nil && !r.net.has(sh.Node) })
}

func echo(w http.ResponseWriter, r *http.Request) {
	c, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer c.Close()
	for {
		kind, m, err := c.ReadMessage()
		if err != nil || c.WriteMessage(kind, m) != nil {
			return
		}
	}
}

func (r *rig) socket(sh *store.PublicShare) *websocket.Conn {
	r.t.Helper()
	c, _, err := websocket.DefaultDialer.Dial("ws://"+r.addr(sh.Node)+"/ws", http.Header{"Cookie": {shareCookie + "=" + string(sh.Secret)}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { c.Close() })
	_ = c.WriteMessage(websocket.TextMessage, []byte("hi"))
	if _, m, err := c.ReadMessage(); err != nil || string(m) != "hi" {
		r.t.Fatal(string(m), err)
	}
	return c
}

func cut(t *testing.T, c *websocket.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(4 * time.Second))
	_, _, err := c.ReadMessage()
	var slow interface{ Timeout() bool }
	if err == nil || errors.As(err, &slow) && slow.Timeout() {
		t.Fatalf("the websocket is still open: %v", err)
	}
}

func TestAnOpenWebsocketIsCut(t *testing.T) {
	t.Run("on Stop", func(t *testing.T) {
		r := newRig(t)
		r.app("ws", 3000, echo)
		sh := r.live()
		c := r.socket(sh)
		if err := r.Stop(sh.ID); err != nil {
			t.Fatal(err)
		}
		cut(t, c)
		r.until("the row and the node are gone", func() bool { return r.row(sh.ID) == nil && !r.net.has(sh.Node) })
	})
	t.Run("when the time is up", func(t *testing.T) {
		r := newRig(t)
		r.app("ws", 3000, echo)
		sh, err := r.st.AddPublicShare(store.PublicShare{WorkspaceID: "ws", Name: "app", Port: 3000, Node: "p-short", Secret: "s", CreatedAt: 1, ExpiresAt: time.Now().Add(700 * time.Millisecond).UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		r.Sweep()
		r.until("live", func() bool { return r.state(sh.ID) == Live })
		cut(t, r.socket(&sh))
		r.until("the row and the node are gone", func() bool { return r.row(sh.ID) == nil && !r.net.has(sh.Node) })
	})
}

func TestARestartKeepsAnOpenShare(t *testing.T) {
	r := newRig(t)
	r.app("ws", 3000, hello)
	sh := r.live()
	r.shutdown()
	if !r.net.has(sh.Node) || r.row(sh.ID) == nil || r.row(sh.ID).EndedAt != 0 {
		t.Fatal("a restart ended the share")
	}
	r.boot()
	r.Sweep()
	r.until("live again", func() bool { return r.state(sh.ID) == Live })
	if res, _ := r.visit(sh, "/", withCookie(sh, "")); res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
}

func TestARestartFinishesWhatEnded(t *testing.T) {
	r := newRig(t)
	add := func(name string, expires, ended int64) store.PublicShare {
		sh, err := r.st.AddPublicShare(store.PublicShare{WorkspaceID: "ws", Name: name, Port: 3000, Node: "p-" + name, Secret: "s", ExpiresAt: expires})
		if err != nil {
			t.Fatal(err)
		}
		if ended != 0 {
			_ = r.st.EndPublicShare(sh.ID, ended)
		}
		r.net.in[sh.Node] = true
		return sh
	}
	late := add("late", r.clock().Add(-time.Second).UnixMilli(), 0)
	half := add("half", r.clock().Add(time.Hour).UnixMilli(), 5)
	r.net.set(func(f *fakeNet) { f.leaveErr = errors.New("no route") })
	r.Sweep()
	r.until("both were tried", func() bool {
		return strings.Contains(r.logs.String(), "late: its node is not confirmed gone") && strings.Contains(r.logs.String(), "half: its node is not confirmed gone")
	})
	if r.row(late.ID).EndedAt == 0 || r.row(half.ID).EndedAt != 5 {
		t.Fatal("a node that would not leave lost its row")
	}
	r.net.set(func(f *fakeNet) { f.leaveErr = nil })
	r.until("the sweep finishes them", func() bool { r.Sweep(); return r.row(late.ID) == nil && r.row(half.ID) == nil })
	if r.net.opens() != 0 || r.net.has("p-late") || r.net.has("p-half") {
		t.Fatal("an ended share came up, or its node stayed")
	}
}

func TestUnreadableRowsStartNothing(t *testing.T) {
	r := newRig(t)
	sh := r.live()
	r.shutdown()
	was := r.net.opens()
	r.boot()
	r.st.fail(true, false)
	r.Sweep()
	if r.net.opens() != was {
		t.Fatal("a share was started on a guess")
	}
	if _, err := r.List(); err == nil {
		t.Fatal("an unreadable list reads as no shares")
	}
	r.st.fail(false, false)
	r.Sweep()
	r.until("live", func() bool { return r.state(sh.ID) == Live })
}

func TestAStopHoldsWhenTheDiskFails(t *testing.T) {
	for what, unreadable := range map[string]bool{"writing": false, "reading and writing": true} {
		t.Run(what, func(t *testing.T) {
			r := newRig(t)
			r.app("ws", 3000, hello)
			sh := r.live()
			r.st.fail(unreadable, true)
			if err := r.Stop(sh.ID); err == nil {
				t.Fatal("a stop that was not saved says so")
			}
			r.until("the door is shut", func() bool {
				res, _ := r.visit(sh, "/", withCookie(sh, ""))
				return res == nil || res.StatusCode == 404
			})
			r.st.fail(false, false)
			r.until("the sweep saves it", func() bool { r.Sweep(); return r.row(sh.ID) == nil })
			if r.net.opens() != 1 {
				t.Fatal("a stopped share came up again")
			}
		})
	}
}

func TestAChangedHostnameEndsItsShare(t *testing.T) {
	for what, change := range map[string]func(*fakeHost){
		"deleted": func(f *fakeHost) { delete(f.names, "ws/app") },
		"renamed": func(f *fakeHost) {
			delete(f.names, "ws/app")
			f.names["ws/new"] = model.Hostname{Name: "new", Port: 3000}
		},
		"other port": func(f *fakeHost) { f.names["ws/app"] = model.Hostname{Name: "app", Port: 3001} },
	} {
		t.Run(what, func(t *testing.T) {
			r := newRig(t)
			r.app("ws", 3000, hello)
			sh := r.live()
			r.host.change(change)
			if res, _ := r.visit(sh, "/", withCookie(sh, "")); res.StatusCode != 404 {
				t.Fatal("before the sweep:", res.StatusCode)
			}
			r.Sweep()
			r.until("gone", func() bool { return r.row(sh.ID) == nil && !r.net.has(sh.Node) })
		})
	}
}

func TestAPortHeldByAnotherRepoIsRefused(t *testing.T) {
	r := newRig(t)
	r.app("ws", 3000, hello)
	sh := r.live()
	r.host.change(func(f *fakeHost) { f.targets["ws:3000"] = devhost.Target{} })
	if res, body := r.visit(sh, "/", withCookie(sh, "")); res.StatusCode != 503 || strings.Contains(body, "the app") {
		t.Fatal(res.StatusCode, body)
	}
	r.host.change(func(f *fakeHost) { f.targets["ws:3000"] = devhost.Target{Port: 1} })
	if res, body := r.visit(sh, "/", withCookie(sh, "")); res.StatusCode != 502 || strings.Contains(body, "127.0.0.1") {
		t.Fatal(res.StatusCode, body)
	}
}

func TestAnAppThatGivesNothingIsInTheLogOnceAMinute(t *testing.T) {
	r := newRig(t)
	r.host.change(func(f *fakeHost) { f.names["ws/broken"] = model.Hostname{Name: "broken", Port: 3000} })
	fail := true
	r.app("ws", 3000, func(w http.ResponseWriter, q *http.Request) {
		if !fail {
			http.Error(w, "the app's own error", 500)
			return
		}
		c, _, _ := w.(http.Hijacker).Hijack()
		c.Close()
	})
	v, err := r.Start("ws", "broken", "pat")
	if err != nil {
		t.Fatal(err)
	}
	r.until("live", func() bool { return r.state(v.ID) == Live })
	sh := r.row(v.ID)
	said := func() int {
		return strings.Count(r.logs.String(), "broken: the app behind the public link did not answer: EOF")
	}
	visit := func(status int) {
		t.Helper()
		if res, body := r.visit(sh, "/private?q=mine", withCookie(sh, "")); res.StatusCode != status {
			t.Fatal(res.StatusCode, body)
		}
	}
	fail = false
	visit(500)
	if said() != 0 {
		t.Fatal("an app's own error is not a missing answer")
	}
	fail = true
	visit(502)
	visit(502)
	if said() != 1 {
		t.Fatalf("logged %d times", said())
	}
	r.forward(time.Minute)
	visit(502)
	if said() != 2 || strings.Contains(r.logs.String(), "q=mine") || strings.Contains(r.logs.String(), string(sh.Secret)) {
		t.Fatal(said(), r.logs)
	}
}

func TestStartRefuses(t *testing.T) {
	r := newRig(t)
	if _, err := r.Start("ws", "nope", "pat"); !errors.Is(err, ErrNoHostname) {
		t.Fatal(err)
	}
	r.host.change(func(f *fakeHost) { f.key = "" })
	if _, err := r.Start("ws", "app", "pat"); !errors.Is(err, ErrNotSetUp) {
		t.Fatal(err)
	}
	r.host.change(func(f *fakeHost) { f.key = clientSecret })
	first := r.live()
	if _, err := r.Start("ws", "app", "pat"); !errors.Is(err, store.ErrShareOpen) {
		t.Fatal(err)
	}
	_ = r.Stop(first.ID)
	r.until("gone", func() bool { return r.row(first.ID) == nil })
	if again := r.live(); again.Node == first.Node || again.Secret == first.Secret {
		t.Fatal("a name or a secret was used twice")
	}
}

func TestStatesAndNoSecretInLogsOrList(t *testing.T) {
	r := newRig(t)
	r.net.set(func(f *fakeNet) { f.openErr = errors.New("bad key " + clientSecret); f.seen = false })
	v, err := r.Start("ws", "app", "pat")
	if err != nil || v.State != Starting {
		t.Fatal(v, err)
	}
	r.until("the error shows", func() bool { return r.state(v.ID) == "error: bad key [hidden]" })
	sh := r.row(v.ID)
	list, _ := r.List()
	b, _ := json.Marshal(list)
	for _, secret := range []string{clientSecret, string(sh.Secret)} {
		if strings.Contains(string(b)+r.logs.String(), secret) {
			t.Fatal("a secret got out")
		}
	}
	_ = r.Stop(v.ID)
	r.until("gone", func() bool { return r.row(v.ID) == nil })
	r.net.set(func(f *fakeNet) { f.openErr = nil })
	v, _ = r.Start("ws", "app", "pat")
	r.until("waiting", func() bool { return r.state(v.ID) == Waiting })
}

func TestALabelIsOneTheTailnetTakes(t *testing.T) {
	seen := []string{}
	for range 200 {
		l := newLabel()
		if len(l) != 12 || !strings.HasPrefix(l, "p-") || strings.Trim(l[2:], "abcdefghijklmnopqrstuvwxyz234567") != "" || slices.Contains(seen, l) {
			t.Fatal(l)
		}
		seen = append(seen, l)
	}
	if zoneOf("p-x.tail0.ts.net") != "ts.net" {
		t.Fatal(zoneOf("p-x.tail0.ts.net"))
	}
}

func TestAProxyInTheEnvironmentIsNotUsed(t *testing.T) {
	if devhost.NewTargetTransport().Proxy != nil {
		t.Fatal("an app's requests would go through the environment's proxy, and share its connections with other apps'")
	}
}
