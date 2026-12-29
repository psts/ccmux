package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/passkeys"
	"ccmux.dev/ccmuxd/internal/passkeys/passkeytest"
	"ccmux.dev/ccmuxd/internal/store"
)

const (
	passkeySite   = "ccmux.tail0.ts.net"
	passkeyOrigin = "https://" + passkeySite
	macBrowser    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Safari/605.1.15"
	phoneBrowser  = "Mozilla/5.0 (iPhone; CPU iPhone OS 26_1 like Mac OS X) Safari/604.1"
)

// browser is a person's browser on another device: it keeps the unlock's
// cookie and says which page it is on.
type browser struct {
	k                         *keysRig
	from, host, origin, agent string
	login, token, cookie      string
	unverified                bool
}

func (k *keysRig) browser(login string) *browser {
	return &browser{k: k, from: fromAway, origin: passkeyOrigin, agent: macBrowser, login: login}
}

func (b *browser) send(method, target, body string) *httptest.ResponseRecorder {
	b.k.login, b.k.verified = b.login, !b.unverified
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	host := b.host
	if host == "" {
		host = passkeySite
	}
	req.RemoteAddr, req.Host = b.from, host
	req.Header.Set("User-Agent", b.agent)
	if b.origin != "" {
		req.Header.Set("Origin", b.origin)
	}
	if b.token != "" {
		req.Header.Set("Authorization", "Bearer "+b.token)
	}
	if b.cookie != "" {
		req.AddCookie(&http.Cookie{Name: grantCookie, Value: b.cookie})
	}
	rec := httptest.NewRecorder()
	b.k.Handler().ServeHTTP(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Name == grantCookie {
			b.cookie = c.Value
		}
	}
	return rec
}

// got is an answer's fields, which must have come with a 200.
func got(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("an answer a browser may keep: %v", rec.Header())
	}
	return out
}

// refusal is an answer's status and code.
func refusal(rec *httptest.ResponseRecorder) string {
	var out struct{ Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return fmt.Sprint(rec.Code, " ", out.Code)
}

func challengeOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return got(t, rec)["publicKey"].(map[string]any)["challenge"].(string)
}

func response(extra string, answer []byte) string {
	return "{" + extra + `"response":` + string(answer) + "}"
}

func (b *browser) register(t *testing.T, label string) *passkeytest.Device {
	t.Helper()
	d := passkeytest.New(passkeySite, passkeyOrigin)
	c := challengeOf(t, b.send("POST", "/v1/passkeys/register/start", ""))
	got(t, b.send("POST", "/v1/passkeys/register/finish", response(`"label":"`+label+`",`, d.Create(c))))
	return d
}

func (b *browser) unlock(t *testing.T, d *passkeytest.Device) {
	t.Helper()
	c := challengeOf(t, b.send("POST", "/v1/passkeys/unlock/start", ""))
	rec := b.send("POST", "/v1/passkeys/unlock/finish", response("", d.Get(c)))
	if left := got(t, rec)["msLeft"].(float64); left < 299_000 || left > 300_000 {
		t.Fatalf("unlocked for %v ms", left)
	}
}

func (b *browser) reveal(id int, how string) *httptest.ResponseRecorder {
	return b.send("POST", fmt.Sprintf("/v1/keys/%d/reveal", id), `{"for":"`+how+`"}`)
}

// passkeyRig is the keys' rig with one key everywhere, and pat's Mac,
// registered and unlocked.
func passkeyRig(t *testing.T) (k *keysRig, id int, pat *browser, mac *passkeytest.Device) {
	t.Helper()
	k = newKeysRig(t)
	id = k.add(t, "/v1", "API", keyValueMark)
	pat = k.browser("pat@example.com")
	mac = pat.register(t, "Mac")
	pat.unlock(t, mac)
	return k, id, pat, mac
}

func TestPasskeys_ATouchCopiesAndShowsAndTheLogSaysWhoAndWhere(t *testing.T) {
	k, id, pat, mac := passkeyRig(t)
	for _, how := range []string{"copy", "show"} {
		if v := got(t, pat.reveal(id, how))["value"]; v != keyValueMark {
			t.Fatalf("%s: %v", how, v)
		}
	}
	phone := k.browser("pat@example.com")
	phone.agent = phoneBrowser
	phone.unlock(t, mac) // the Mac's passkey, which the phone has too
	got(t, phone.reveal(id, "copy"))
	uses, err := k.st.KeyUses([]store.KeyScope{{Scope: store.KeyGlobal}}, 10)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, u := range uses[:3] {
		said = append(said, u.Action+" "+u.Who+" "+u.Device)
	}
	if want := "[copied pat@example.com iPhone, passkey Mac shown pat@example.com Mac copied pat@example.com Mac]"; fmt.Sprint(said) != want {
		t.Errorf("the use log = %v, want %s", said, want)
	}
	if key, _ := k.st.Key(int64(id)); key.LastUsedAt != 0 {
		t.Error("a copy counts as a session's use")
	}
	if rec := pat.reveal(id, "print"); rec.Code != 400 {
		t.Errorf("for something else: %d %s", rec.Code, rec.Body)
	}
	if rec := pat.reveal(999, "copy"); rec.Code != 404 {
		t.Errorf("no such key: %d %s", rec.Code, rec.Body)
	}
}

func TestPasskeys_TheCookieIsTheBrowsersAlone(t *testing.T) {
	k := newKeysRig(t)
	pat := k.browser("pat@example.com")
	mac := pat.register(t, "Mac")
	c := challengeOf(t, pat.send("POST", "/v1/passkeys/unlock/start", ""))
	rec := pat.send("POST", "/v1/passkeys/unlock/finish", response("", mac.Get(c)))
	set := rec.Header().Get("Set-Cookie")
	for _, part := range []string{"__Host-ccmux_unlock=", "Path=/", "Max-Age=300", "HttpOnly", "Secure", "SameSite=Strict"} {
		if !strings.Contains(set, part) {
			t.Errorf("the cookie %q is without %s", set, part)
		}
	}
	if strings.Contains(rec.Body.String(), pat.cookie) || strings.Contains(set, "Domain") {
		t.Errorf("the unlock is in the answer, or the cookie is for more than one host: %s %s", rec.Body, set)
	}
}

// Everyone who may not: each is the caller above, who gets the value, with
// one thing changed.
func TestPasskeys_WhoIsRefusedAValue(t *testing.T) {
	k, id, pat, _ := passkeyRig(t)
	for what, c := range map[string]struct {
		change func(*browser)
		want   string
	}{
		"nothing changed":                                   {func(*browser) {}, "200 "},
		"the API token on loopback":                         {func(b *browser) { b.from, b.token = fromHere, gateToken }, "403 this-machine"},
		"the API token at this host's own tailnet address":  {func(b *browser) { b.from, b.token = "100.99.0.1:5000", gateToken }, "403 this-machine"},
		"this host's own tailnet address without the token": {func(b *browser) { b.from = "100.99.0.1:5000" }, "401 local-key"},
		"a caller the tailnet does not vouch for":           {func(b *browser) { b.unverified = true }, "403 not-vouched"},
		"the API token from another device, not vouched":    {func(b *browser) { b.unverified, b.token = true, gateToken }, "403 not-vouched"},
		"another login with this one's cookie":              {func(b *browser) { b.login = "dana@example.com" }, "401 locked"},
		"no cookie":                                         {func(b *browser) { b.cookie = "" }, "401 locked"},
		"a made-up cookie":                                  {func(b *browser) { b.cookie = strings.Repeat("0", 64) }, "401 locked"},
		"the API token and no cookie":                       {func(b *browser) { b.cookie, b.token = "", gateToken }, "401 locked"},
		"another page":                                      {func(b *browser) { b.origin = "https://shop.tail0.ts.net" }, "403 cross-origin"},
		"the lens under its dev name":                       {func(b *browser) { b.host, b.origin = "ccmux.dev.example.com", "https://ccmux.dev.example.com" }, "403 wrong-address"},
		"no origin at all":                                  {func(b *browser) { b.origin = "" }, "403 wrong-address"},
	} {
		b := *pat
		c.change(&b)
		rec := b.reveal(id, "copy")
		if refusal(rec) != c.want || (rec.Code != 200 && strings.Contains(rec.Body.String(), keyValueMark)) {
			t.Errorf("%s: %d %s, want %s", what, rec.Code, rec.Body, c.want)
		}
	}
	// The owner setting opens nothing here, unlike canRevealSecrets.
	k.mgr.SetOwner("pat@example.com")
	b := *pat
	b.from, b.token, b.unverified = fromHere, gateToken, true
	if got := refusal(b.reveal(id, "copy")); got != "403 this-machine" {
		t.Errorf("the owner on loopback: %s", got)
	}
	// A host that cannot read its own addresses lets nobody in.
	k.own.addrs = func() ([]net.Addr, error) { return nil, errors.New("no") }
	k.own.at, k.own.ips = time.Time{}, nil
	if got := refusal(pat.reveal(id, "copy")); got != "403 this-machine" {
		t.Errorf("own addresses unknown: %s", got)
	}
}

// The same bar stands before every route but the reset.
func TestPasskeys_EveryRouteWantsAKeyPersonAtThePage(t *testing.T) {
	k, _, pat, mac := passkeyRig(t)
	for _, route := range []string{"GET /v1/passkeys", "POST /v1/passkeys/register/start", "POST /v1/passkeys/register/finish", "POST /v1/passkeys/unlock/start", "POST /v1/passkeys/unlock/finish", "POST /v1/passkeys/lock", "DELETE /v1/passkeys/" + mac.ID()} {
		method, target, _ := strings.Cut(route, " ")
		for what, b := range map[string]*browser{
			"403 this-machine": {k: k, from: fromHere, token: gateToken, origin: passkeyOrigin, cookie: pat.cookie, login: pat.login},
			"403 not-vouched":  {k: k, from: fromAway, origin: passkeyOrigin, cookie: pat.cookie, login: pat.login, unverified: true},
		} {
			if rec := b.send(method, target, "{}"); refusal(rec) != what {
				t.Errorf("%s: %d %s, want %s", route, rec.Code, rec.Body, what)
			}
		}
		elsewhere := *pat
		elsewhere.origin = "https://shop.tail0.ts.net"
		if rec := elsewhere.send(method, target, "{}"); method != "GET" && refusal(rec) != "403 cross-origin" {
			t.Errorf("%s from another page: %d %s", route, rec.Code, rec.Body)
		}
		devLens := *pat
		devLens.host, devLens.origin = "ccmux.dev.example.com", "https://ccmux.dev.example.com"
		if rec := devLens.send(method, target, "{}"); method != "GET" && refusal(rec) != "403 wrong-address" {
			t.Errorf("%s from dev lens: %d %s", route, rec.Code, rec.Body)
		}
	}
	if list := got(t, pat.send("GET", "/v1/passkeys", ""))["devices"].([]any); len(list) != 1 {
		t.Errorf("a refused request changed the passkeys: %v", list)
	}
	k.passkeys.Site = func() passkeys.Site { return passkeys.Site{} }
	if got := refusal(pat.send("GET", "/v1/passkeys", "")); got != "503 no-address" {
		t.Errorf("no https name: %s", got)
	}
}

func TestPasskeys_LockAndTimeEndAnUnlock(t *testing.T) {
	k, id, pat, mac := passkeyRig(t)
	held := *pat
	if left := got(t, pat.send("POST", "/v1/passkeys/lock", ""))["msLeft"]; left != 0.0 || pat.cookie != "" {
		t.Errorf("after Lock: %v left, cookie %q", left, pat.cookie)
	}
	if got := refusal(held.reveal(id, "copy")); got != "401 locked" {
		t.Errorf("the cookie from before Lock: %s", got)
	}
	pat.unlock(t, mac)
	k.passkeys.Now = func() time.Time { return time.Now().Add(passkeys.UnlockedFor) }
	if got := refusal(pat.reveal(id, "copy")); got != "401 locked" {
		t.Errorf("after five minutes: %s", got)
	}
	if left := got(t, pat.send("GET", "/v1/passkeys", ""))["msLeft"]; left != 0.0 {
		t.Errorf("the page is told %v ms are left", left)
	}
}

func TestPasskeys_ASecondDeviceWantsATouchAndEachSeesTheirOwn(t *testing.T) {
	k, _, pat, mac := passkeyRig(t)
	open := pat.cookie
	pat.cookie = ""
	if got := refusal(pat.send("POST", "/v1/passkeys/register/start", "")); got != "401 locked" {
		t.Errorf("a second device without a touch: %s", got)
	}
	if got := refusal(pat.send("DELETE", "/v1/passkeys/"+mac.ID(), "")); got != "401 locked" {
		t.Errorf("a removal without a touch: %s", got)
	}
	pat.cookie = open
	phone := pat.register(t, "Phone")
	dana := k.browser("dana@example.com")
	if got := refusal(dana.send("POST", "/v1/passkeys/unlock/start", "")); got != "409 no-passkey" {
		t.Errorf("a person with none: %s", got)
	}
	dana.register(t, "Dana's Mac")
	mine := got(t, pat.send("GET", "/v1/passkeys", ""))
	if fmt.Sprint(mine["login"], mine["origin"], mine["device"]) != "pat@example.com"+passkeyOrigin+"Mac" || len(mine["devices"].([]any)) != 2 || strings.Contains(fmt.Sprint(mine), "publicKey") {
		t.Errorf("what the page is told = %v", mine)
	}
	got(t, pat.send("DELETE", "/v1/passkeys/"+phone.ID(), ""))
	if got := refusal(pat.send("DELETE", "/v1/passkeys/"+phone.ID(), "")); got != "404 missing" {
		t.Errorf("removed twice: %s", got)
	}
}

// pushed is a push service that keeps what it was sent.
type pushed struct{ bodies chan string }

func (p *pushed) PublicKey() string { return "pub" }
func (p *pushed) Send(_ context.Context, address string, body []byte, _ string) (int, error) {
	p.bodies <- address + " " + string(body)
	return 201, nil
}

func (p *pushed) next(t *testing.T, want string) {
	t.Helper()
	for _, who := range []string{"a-pat ", "a-dana "} {
		select {
		case b := <-p.bodies:
			if !strings.HasPrefix(b, who) || !strings.Contains(b, want) {
				t.Fatalf("pushed %q, want %s%q", b, who, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no push to %s about %q", who, want)
		}
	}
}

func TestPasskeys_EveryChangeIsPushedToEveryoneAndLogged(t *testing.T) {
	k := newKeysRig(t)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	out := &pushed{bodies: make(chan string, 10)}
	k.sender, k.pushStore = out, k.st
	for i, who := range []string{"pat", "dana"} {
		if err := k.st.SavePushSubscription(&model.PushSubscription{ID: fmt.Sprint(i), Login: who, Address: "a-" + who}); err != nil {
			t.Fatal(err)
		}
	}
	pat := k.browser("pat@example.com")
	mac := pat.register(t, "Old Mac")
	out.next(t, "pat@example.com added a passkey: Old Mac.")
	pat.unlock(t, mac)
	got(t, pat.send("DELETE", "/v1/passkeys/"+mac.ID(), ""))
	out.next(t, "pat@example.com removed a passkey: Old Mac.")
	id := k.add(t, "/v1", "API", keyValueMark)
	mac = pat.register(t, "Mac")
	out.next(t, "added a passkey: Mac.")
	pat.unlock(t, mac)

	reset := func(from, token, body string) *httptest.ResponseRecorder {
		return k.call("POST", "/v1/passkeys/reset", from, token, body)
	}
	who := `{"login":"pat@example.com"}`
	for what, rec := range map[string]*httptest.ResponseRecorder{
		"another device with no token": reset(fromAway, "", who), "another device with the token": reset(fromAway, gateToken, who),
		"this machine with no token": reset(fromHere, "", who), "a pane's token": reset(fromHere, k.peersSvc.MintPaneToken("p-main"), who),
	} {
		if rec.Code != 403 && rec.Code != 401 {
			t.Errorf("a reset from %s: %d %s", what, rec.Code, rec.Body)
		}
	}
	// A browser on this machine holds the token in a cookie, which another
	// page could make it send: not enough either.
	cookie := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "ccmux_key_7900", Value: gateToken}) }
	if rec := gateCall(k.Server, "POST", "/v1/passkeys/reset", fromHere, cookie); rec.Code != 403 {
		t.Errorf("a reset with the cookie alone: %d %s", rec.Code, rec.Body)
	}
	if got := refusal(pat.reveal(id, "copy")); got != "200 " {
		t.Fatalf("a refused reset locked pat: %s", got)
	}
	if rec := reset(fromHere, gateToken, `{"login":"nobody"}`); rec.Body.String() != `{"removed":0}`+"\n" {
		t.Errorf("a reset of nobody: %d %s", rec.Code, rec.Body)
	}
	if rec := reset(fromHere, gateToken, who); rec.Body.String() != `{"removed":1}`+"\n" {
		t.Errorf("the reset: %d %s", rec.Code, rec.Body)
	}
	out.next(t, "All passkeys of pat@example.com (1) were removed on the server.")
	if got := refusal(pat.reveal(id, "copy")); got != "401 locked" {
		t.Errorf("after the reset: %s", got)
	}
	if n := strings.Count(logged.String(), "passkeys: "); n != 4 {
		t.Errorf("%d log lines, want one per change:\n%s", n, logged.String())
	}
}

// The value is in the reveal's answer and nowhere else, and a use that
// cannot be recorded gives no value.
func TestPasskeys_AValueIsInTheRevealAloneAndNeverUnrecorded(t *testing.T) {
	k, id, pat, mac := passkeyRig(t)
	var logged, said bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	say := func(rec *httptest.ResponseRecorder) { said.WriteString(rec.Body.String()) }
	got(t, pat.reveal(id, "copy"))
	got(t, pat.reveal(id, "show"))
	say(pat.reveal(id, keyValueMark))
	say(pat.send("POST", fmt.Sprintf("/v1/keys/%d/reveal", id), `{"for":`+keyValueMark))
	say(pat.reveal(999, "copy"))
	say(pat.send("GET", "/v1/keys", ""))
	say(pat.send("GET", "/v1/keys/uses", ""))
	say(pat.send("GET", "/v1/passkeys", ""))
	say(pat.send("POST", "/v1/passkeys/unlock/finish", `{"response":"`+keyValueMark+`"}`))
	say(pat.send("POST", "/v1/passkeys/register/finish", response(`"label":"Mac",`, mac.Create("x"))))
	if !strings.Contains(said.String(), `"action":"shown"`) {
		t.Fatalf("the use log was not read:\n%s", said.String())
	}

	before := len(mustUses(t, k))
	k.keys.book.Store = unrecorded{k.st}
	rec := pat.reveal(id, "copy")
	say(rec)
	if rec.Code != 500 || len(mustUses(t, k)) != before {
		t.Errorf("a use that cannot be recorded: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(said.String(), keyValueMark) || strings.Contains(logged.String(), keyValueMark) {
		t.Fatalf("the value is in an answer or the log:\n%s\n%s", said.String(), logged.String())
	}
}

// unrecorded is a store that cannot write its use log, and so gives no value
// (store/passkeys_test.go holds the real one to that).
type unrecorded struct{ *store.SQLite }

func (u unrecorded) RevealKey(int64, store.KeyUse) (store.Secret, error) {
	return "", errors.New("disk full")
}

func mustUses(t *testing.T, k *keysRig) []store.KeyUse {
	t.Helper()
	uses, err := k.st.KeyUses([]store.KeyScope{{Scope: store.KeyGlobal}}, 100)
	if err != nil {
		t.Fatal(err)
	}
	return uses
}

func TestDeviceKind(t *testing.T) {
	for agent, want := range map[string]string{macBrowser: "Mac", phoneBrowser: "iPhone", "Mozilla/5.0 (Linux; Android 16; Pixel)": "Android", "Mozilla/5.0 (X11; Linux x86_64)": "Linux PC", "curl/8": "Device"} {
		if got := deviceKind(agent); got != want {
			t.Errorf("%s: %s, want %s", agent, got, want)
		}
	}
}
