package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/publicshare"
)

const shareClientMark = "tskey-client-MARKER-0002"

type shareTestHost struct{ *manager.Manager }

func (shareTestHost) DevHost(h model.Hostname) string { return h.Name + ".dev.example.com" }

// noNodes is a tailnet that takes no node: the routes need none to be up.
type noNodes struct{}

func (noNodes) Suffix() string { return "tail0.ts.net" }
func (noNodes) Open(context.Context, string, string) (publicshare.Node, error) {
	return nil, errors.New("no tailnet in tests: " + shareClientMark)
}
func (noNodes) Remove(context.Context, string) error { return nil }

func newShareRig(t *testing.T) *keysRig {
	t.Helper()
	k := newKeysRig(t)
	if _, err := k.mgr.SetHostnames("ws-app", []model.Hostname{{Name: "app", Port: 3000}}); err != nil {
		t.Fatal(err)
	}
	if err := k.mgr.SetPublicShareSecret(shareClientMark); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	desk := publicshare.New(ctx, k.st, shareTestHost{k.mgr}, noNodes{})
	if err := errors.Join(k.mgr.SetDevDomain("dev.example.com"), k.mgr.SetCloudflareToken("cf-MARKER"), k.mgr.SetLensHostname("ccmux")); err != nil {
		t.Fatal(err)
	}
	k.SetPublicShares(desk)
	t.Cleanup(func() { stop(); desk.Wait() })
	return k
}

// at is a person away whose page is at a dev name.
func (k *keysRig) at(host string) *browser {
	b := k.browser("pat@example.com")
	b.host, b.origin = host, "https://"+host
	return b
}

func TestPublicShares_TheLensUnderItsDevNameMayToo(t *testing.T) {
	k := newShareRig(t)
	lens := k.at("ccmux.dev.example.com")
	got(t, lens.send("POST", makePublic, ""))
	lens.origin = "" // a browser names none on a read
	if link := got(t, lens.send("GET", "/v1/public-shares/1/link", ""))["link"].(string); !strings.Contains(link, "ccmux_key=") {
		t.Fatal(link)
	}
	here := k.at("ccmux.dev.example.com")
	here.from, here.token = "127.0.0.1:5000", gateToken
	if rec := here.send("POST", makePublic, ""); refusal(rec) != "403 this-machine" {
		t.Fatal(rec.Code, rec.Body)
	}
}

func TestPublicShares_AnAppsOwnPageReadsNoLink(t *testing.T) {
	k := newShareRig(t)
	got(t, k.browser("pat@example.com").send("POST", makePublic, ""))
	page := k.at("app.dev.example.com")
	page.origin = ""
	if rec := page.send("GET", "/v1/public-shares/1/link", ""); refusal(rec) != "403 wrong-address" {
		t.Error("it read a link:", rec.Code)
	}
}

// The lens's address is trusted, so a session that could move it could put
// its own app's page there.
func TestSettings_OnlyAPersonAwayMovesTheLens(t *testing.T) {
	k := newShareRig(t)
	session := k.browser("pat@example.com")
	session.from, session.token = "127.0.0.1:5000", gateToken
	moves := []string{`{"lensHostname":"other"}`, `{"lensHostname":""}`, `{"devDomain":"dev.example.org"}`, `{"devDomain":""}`, `{"owner":"eve","lensHostname":"other"}`}
	for _, body := range moves {
		if rec := session.send("PUT", "/v1/settings", body); refusal(rec) != "403 this-machine" {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if name, domain, err := k.mgr.LensAddress(); name != "ccmux" || domain != "dev.example.com" || err != nil || k.mgr.Owner() != "" {
		t.Fatal("a refused save changed something:", name, domain, err, k.mgr.Owner())
	}
	// What leaves the address as it is stays open to a session.
	for _, body := range []string{`{"owner":"pat@example.com"}`, `{"lensHostname":" CCMUX ","devDomain":"Dev.Example.com"}`, `{"cloudflareToken":"cf-2"}`} {
		if rec := session.send("PUT", "/v1/settings", body); rec.Code != http.StatusOK {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := k.browser("pat@example.com").send("PUT", "/v1/settings", `{"lensHostname":"lens"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body)
	}
	got(t, k.at("lens.dev.example.com").send("POST", makePublic, ""))
}

func TestPublicShares_ALensAddressThatCannotBeReadIsNoGuess(t *testing.T) {
	k := newShareRig(t)
	k.st.Close()
	for _, c := range [][2]string{{"GET", "/v1/public-shares/1/link"}, {"POST", makePublic}} {
		if rec := k.at("ccmux.dev.example.com").send(c[0], c[1], ""); rec.Code != http.StatusInternalServerError {
			t.Errorf("%v: %d %s", c, rec.Code, rec.Body)
		}
	}
	if rec := k.browser("pat@example.com").send("PUT", "/v1/settings", `{"lensHostname":"ccmux"}`); rec.Code != http.StatusServiceUnavailable {
		t.Error(rec.Code, rec.Body)
	}
}

const makePublic = "/v1/workspaces/ws-app/hostnames/app/public"

func TestPublicShares_OnlyAPersonAwayStartsOneOrSeesItsLink(t *testing.T) {
	k := newShareRig(t)
	for what, b := range map[string]*browser{
		"this machine with the API token":    {k: k, from: "127.0.0.1:5000", origin: passkeyOrigin, login: "pat@example.com", token: gateToken},
		"this machine's own tailnet address": {k: k, from: "100.99.0.1:5000", origin: passkeyOrigin, login: "pat@example.com", token: gateToken},
		"a tagged node":                      {k: k, from: fromAway, origin: passkeyOrigin, unverified: true},
		"another page":                       {k: k, from: fromAway, origin: "https://app.dev.example.com", login: "pat@example.com"},
	} {
		if rec := b.send("POST", makePublic, ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	pat := k.browser("pat@example.com")
	made := got(t, pat.send("POST", makePublic, `{"hours": 9000}`))
	if ends := made["expiresAt"].(float64) - made["createdAt"].(float64); ends != float64((24 * time.Hour).Milliseconds()) {
		t.Fatal("a request chose how long:", ends)
	}
	for what, b := range map[string]*browser{
		"this machine with the API token": {k: k, from: "127.0.0.1:5000", login: "pat@example.com", token: gateToken},
		"a tagged node":                   {k: k, from: fromAway, unverified: true},
	} {
		if rec := b.send("GET", "/v1/public-shares/1/link", ""); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "ccmux_key") {
			t.Errorf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	link := got(t, pat.send("GET", "/v1/public-shares/1/link", ""))["link"].(string)
	if !strings.HasPrefix(link, "https://p-") || !strings.Contains(link, ".tail0.ts.net/?ccmux_key=") {
		t.Fatal(link)
	}
	if rec := pat.send("POST", makePublic, ""); rec.Code != http.StatusConflict {
		t.Fatal(rec.Code, rec.Body)
	}
	if rec := pat.send("POST", "/v1/workspaces/ws-app/hostnames/nope/public", ""); rec.Code != http.StatusNotFound {
		t.Fatal(rec.Code, rec.Body)
	}
}

func TestPublicShares_TheListAndStopWantTheAPIToken(t *testing.T) {
	k := newShareRig(t)
	got(t, k.browser("pat@example.com").send("POST", makePublic, ""))
	const here = "127.0.0.1:5000"
	for _, c := range [][2]string{{"GET", "/v1/public-shares"}, {"DELETE", "/v1/public-shares/1"}} {
		if rec := k.call(c[0], c[1], here, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%v with no token: %d", c, rec.Code)
		}
	}
	list := got(t, k.call("GET", "/v1/public-shares", here, gateToken, ""))
	if len(list["shares"].([]any)) != 1 || !reflect.DeepEqual(list["origins"], []any{"https://ccmux.dev.example.com", passkeyOrigin}) {
		t.Fatal(list)
	}
	got(t, k.call("DELETE", "/v1/public-shares/1", here, gateToken, ""))
	if list := got(t, k.call("GET", "/v1/public-shares", here, gateToken, "")); len(list["shares"].([]any)) != 0 {
		t.Fatal(list)
	}
	if rec := k.call("DELETE", "/v1/public-shares/1", here, gateToken, ""); rec.Code != http.StatusNotFound {
		t.Fatal(rec.Code)
	}
}

func TestPublicShares_ASavedHostnameChangeEndsItsShareAtOnce(t *testing.T) {
	k := newShareRig(t)
	got(t, k.browser("pat@example.com").send("POST", makePublic, ""))
	k.away(t, "PUT", "/v1/workspaces/ws-app/hostnames", `{"hostnames":[{"name":"app","port":3001}]}`)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if list, err := k.publicShares.List(); err == nil && len(list) == 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the share outlived its hostname")
		}
	}
}

func TestPublicShares_TheSecretsAreInNoAnswerOrLog(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	k := newShareRig(t)
	pat := k.browser("pat@example.com")
	seen := pat.send("POST", makePublic, "").Body.String()
	rows, err := k.st.PublicShares()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if list, _ := k.publicShares.List(); strings.HasPrefix(list[0].State, "error") {
			break
		}
	}
	list := pat.send("GET", "/v1/public-shares", "").Body.String()
	settings := pat.send("GET", "/v1/settings", "").Body.String()
	bad := pat.send("PUT", "/v1/settings", `{"publicShareClientSecret":"tskey-auth-MARKER"}`)
	if bad.Code != http.StatusBadRequest {
		t.Fatal(bad.Code, bad.Body)
	}
	pat.send("DELETE", "/v1/public-shares/1", "")
	if !strings.Contains(list, "error: ") || !strings.Contains(settings, `"publicShareClientSecretSet":true`) {
		t.Fatal(list, settings)
	}
	for _, secret := range []string{"MARKER", string(rows[0].Secret)} {
		if strings.Contains(seen+list+settings+bad.Body.String()+logs.String(), secret) {
			t.Fatal("a secret got out")
		}
	}
	var after map[string]any
	_ = json.Unmarshal(pat.send("PUT", "/v1/settings", `{"publicShareClientSecret":""}`).Body.Bytes(), &after)
	if after["publicShareClientSecretSet"] != false {
		t.Fatal(after)
	}
	if rec := pat.send("POST", makePublic, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not set up") {
		t.Fatal(rec.Code, rec.Body)
	}
}
