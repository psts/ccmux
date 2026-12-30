package publicshare

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"tailscale.com/ipn"
)

// The real thing: nodes in the tailnet, visited from the open internet.
// Skipped unless CCMUX_LIVE_SHARE names the tailnet's domain. It takes a few
// minutes, for public DNS:
//
//	CCMUX_LIVE_SHARE=tailXXXX.ts.net ccmuxd with-keys TS_PUBLIC_SHARE -- \
//	  go test ./internal/publicshare -run TestLive -v -count=1 -timeout 15m
func liveNet(t *testing.T) (*Tailnet, string) {
	domain := os.Getenv("CCMUX_LIVE_SHARE")
	if domain == "" {
		t.Skip("needs a tailnet: set CCMUX_LIVE_SHARE")
	}
	nodes := &Tailnet{Dir: t.TempDir(), Domain: func() string { return domain }}
	t.Cleanup(func() { // after the rig has stopped: a run that failed leaves no node behind
		left, _ := os.ReadDir(nodes.Dir)
		for _, f := range left {
			ctx, cancel := context.WithTimeout(context.Background(), partFor)
			if err := nodes.Remove(ctx, f.Name()); err != nil {
				t.Errorf("%s is still in the tailnet, delete it by hand: %v", f.Name(), err)
			}
			cancel()
		}
	})
	return nodes, os.Getenv("TS_PUBLIC_SHARE")
}

// outside dials a name as the internet does: by its public address.
func outside(ctx context.Context, _, addr string) (net.Conn, error) {
	name, _, _ := net.SplitHostPort(addr)
	ips, err := resolverAt(publicResolver).LookupIP(ctx, "ip4", name+".")
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", net.JoinHostPort(ips[0].String(), "443"))
}

func fetch(t *testing.T, link string, edit func(*http.Request)) (*http.Response, string, error) {
	t.Helper()
	req, err := http.NewRequest("GET", link, nil)
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(req)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := (&http.Transport{DialContext: outside, DisableKeepAlives: true}).RoundTrip(req.WithContext(ctx))
	if err != nil {
		return nil, "", err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, string(b), nil
}

func TestLiveAShareFromTheInternet(t *testing.T) {
	nodes, key := liveNet(t)
	r := newRig(t)
	r.host.key = key
	r.Nodes, r.Seen, r.Now = nodes, SeenPublicly, time.Now
	r.app("ws", 3000, func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/ws" {
			echo(w, q)
			return
		}
		hello(w, q)
	})
	began := time.Now()
	v, err := r.Start("ws", "app", "live test")
	if err != nil {
		t.Fatal(err)
	}
	sh := r.row(v.ID)
	for r.state(v.ID) != Live {
		if time.Since(began) > 11*time.Minute {
			t.Fatal("not live: ", r.state(v.ID))
		}
		time.Sleep(time.Second)
	}
	t.Logf("live after %s", time.Since(began).Round(time.Second))
	link, _ := r.Link(v.ID)
	u, _ := url.Parse(link)
	home := "https://" + u.Host + "/"
	visit := func(what string) {
		t.Helper()
		res, body, err := fetch(t, home, nil)
		if err != nil || res.StatusCode != 404 {
			t.Fatal(what, "without the link:", res, err)
		}
		res, _, err = fetch(t, link, nil)
		if err != nil || res.StatusCode != 303 || res.Header.Get("Location") != home {
			t.Fatal(what, "with the link:", res, err)
		}
		cookie := res.Cookies()[0]
		for _, host := range []string{"", "ccmux.dev.sanlabs.io", "sanlabs." + nodes.Suffix()} {
			res, body, err = fetch(t, home, func(q *http.Request) { q.AddCookie(cookie); q.Host = host })
			if err != nil || body != "the app" {
				t.Fatal(what, host, res, err)
			}
		}
	}
	visit("first run")

	r.shutdown() // as a daemon that restarts
	r.boot()
	r.Nodes, r.Seen, r.Now = nodes, SeenPublicly, time.Now
	r.Sweep()
	for began = time.Now(); r.state(v.ID) != Live; time.Sleep(200 * time.Millisecond) {
		if time.Since(began) > time.Minute {
			t.Fatal("not live after a restart: ", r.state(v.ID))
		}
	}
	// Seen to take half a minute.
	back := time.Now()
	for {
		_, _, err := fetch(t, home, nil)
		if err == nil {
			break
		}
		t.Logf("%s after the restart: %v", time.Since(back).Round(100*time.Millisecond), err)
		if time.Since(back) > 2*time.Minute {
			t.Fatal("the share did not come back")
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Logf("answers again %s after the restart", time.Since(back).Round(100*time.Millisecond))
	visit("after a restart")

	d := websocket.Dialer{NetDialContext: outside}
	c, _, err := d.Dial("wss://"+u.Host+"/ws", http.Header{"Cookie": {shareCookie + "=" + string(sh.Secret)}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.WriteMessage(websocket.TextMessage, []byte("hi"))
	if _, m, err := c.ReadMessage(); err != nil || string(m) != "hi" {
		t.Fatal(string(m), err)
	}
	if err := r.Stop(v.ID); err != nil {
		t.Fatal(err)
	}
	cut(t, c)
	stopped := time.Now()
	for r.row(v.ID) != nil {
		if time.Since(stopped) > partFor {
			t.Fatal("the node has not left: ", r.logs)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("the node left in %s", time.Since(stopped).Round(100*time.Millisecond))
	if res, _, err := fetch(t, link, nil); err == nil {
		t.Fatal("the link still answers: ", res.StatusCode)
	}
	free(t, nodes, sh.Node, key)
}

// free fails when a name is still taken in the tailnet: a second node of
// that name would get "-1" after it, which Open refuses.
func free(t *testing.T, nodes *Tailnet, name, key string) {
	t.Helper()
	again := &Tailnet{Dir: t.TempDir(), Domain: nodes.Domain}
	n, err := again.Open(t.Context(), name, key)
	if err != nil {
		t.Fatal("the old node is still there: ", err)
	}
	if err := n.Leave(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestLiveANodeThatDoesNotRunIsRemoved(t *testing.T) {
	for what, halfway := range map[string]bool{"stopped": false, "a logout that failed": true} {
		t.Run(what, func(t *testing.T) { removed(t, halfway) })
	}
}

func removed(t *testing.T, halfway bool) {
	nodes, key := liveNet(t)
	name := newLabel()
	n, err := nodes.Open(t.Context(), name, key)
	if err != nil {
		t.Fatal(err)
	}
	if halfway {
		// As a logout leaves it that did not reach Tailscale.
		out := &ipn.MaskedPrefs{WantRunningSet: true, LoggedOutSet: true, Prefs: ipn.Prefs{LoggedOut: true}}
		if _, err := n.(*tsNode).lc.EditPrefs(t.Context(), out); err != nil {
			t.Fatal(err)
		}
	}
	_ = n.Close()
	for range 2 { // the second time there is nothing left to do
		if err := nodes.Remove(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	free(t, nodes, name, key)
}

func TestLiveABadSecretIsAnError(t *testing.T) {
	nodes, _ := liveNet(t)
	if _, err := nodes.Open(t.Context(), newLabel(), "tskey-client-bogus-bogus"); err == nil || strings.Contains(err.Error(), "bogus") {
		t.Fatal(err)
	}
}
