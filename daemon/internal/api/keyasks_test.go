package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// asking adds a key everywhere that asks a person first.
func (k *keysRig) asking(t *testing.T, name string) int {
	t.Helper()
	out := k.away(t, "POST", "/v1/keys", fmt.Sprintf(`{"name":%q,"note":"for tests","value":%q,"ask":true}`, name, keyValueMark))
	return int(out["key"].(map[string]any)["id"].(float64))
}

// runBody is what with-keys sends for a command.
func runBody(wait time.Duration, names string, argv ...string) string {
	var args [][]byte
	for _, a := range argv {
		args = append(args, []byte(a))
	}
	body, _ := json.Marshal(map[string]any{"names": strings.Fields(names), "argv": args, "wait": wait.Milliseconds()})
	return string(body)
}

func (b *browser) answer(id int, allow bool) *httptest.ResponseRecorder {
	return b.send("POST", fmt.Sprintf("/v1/key-asks/%d", id), fmt.Sprintf(`{"allow":%v}`, allow))
}

// said is a pane route's answer, in short, with no value in it unless it was
// "used".
func said(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	body := rec.Body.String()
	if strings.Contains(body, `"values"`) {
		return "used"
	}
	if strings.Contains(body, keyValueMark) || strings.Contains(body, "plain-value") {
		t.Fatalf("a value before a yes: %s", body)
	}
	return fmt.Sprint(rec.Code, " ", strings.TrimSpace(body))
}

func TestKeyAsks_NoValueBeforeAYesAndOneUseAfter(t *testing.T) {
	k := newKeysRig(t)
	k.asking(t, "PROD")
	k.add(t, "/v1", "PLAIN", "plain-value")
	pat := k.browser("pat@example.com")
	run := runBody(0, "PLAIN PROD", "./deploy")
	for range 2 {
		if got := said(t, k.pane("p-main", run)); got != `200 {"waiting":1}` {
			t.Fatalf("before an answer: %s", got)
		}
	}
	if got := got(t, pat.answer(1, true)); got["state"] != "allowed" {
		t.Fatalf("the answer: %v", got)
	}
	if got := said(t, k.pane("p-build", run)); got != `200 {"waiting":2}` {
		t.Errorf("another session of the repo: %s", got)
	}
	if got := said(t, k.pane("p-main", run)); got != "used" {
		t.Errorf("after the yes: %s", got)
	}
	if got := said(t, k.pane("p-main", run)); got != `200 {"waiting":3}` {
		t.Errorf("a second run: %s", got)
	}
	got(t, pat.answer(3, false))
	if got := said(t, k.pane("p-main", run)); !strings.HasPrefix(got, "403 ") || !strings.Contains(got, "Do not try again unless the person says so") {
		t.Errorf("after a no: %s", got)
	}
	if rec := pat.answer(3, true); rec.Code != 409 || !strings.Contains(rec.Body.String(), "pat@example.com has answered this already: denied") {
		t.Errorf("a second answer: %d %s", rec.Code, rec.Body)
	}
	for target, want := range map[string]int{"/v1/key-asks/99": 404, "/v1/key-asks/x": 404} {
		if rec := pat.send("POST", target, `{"allow":true}`); rec.Code != want {
			t.Errorf("%s: %d %s", target, rec.Code, rec.Body)
		}
	}
	if rec := pat.send("POST", "/v1/key-asks/2", `{}`); rec.Code != 400 {
		t.Errorf("no answer in it: %d %s", rec.Code, rec.Body)
	}
}

// Nothing a session can reach answers an ask.
func TestKeyAsks_WhoMayAnswer(t *testing.T) {
	k := newKeysRig(t)
	k.asking(t, "PROD")
	run := runBody(0, "PROD", "./deploy")
	said(t, k.pane("p-main", run))
	pat := k.browser("pat@example.com")
	for what, c := range map[string]struct {
		change func(*browser)
		want   string
	}{
		"the API token on loopback":                        {func(b *browser) { b.from, b.token = fromHere, gateToken }, "403 this-machine"},
		"the API token at this host's own tailnet address": {func(b *browser) { b.from, b.token = "100.99.0.1:5000", gateToken }, "403 this-machine"},
		"this host's own tailnet address":                  {func(b *browser) { b.from = "100.99.0.1:5000" }, "401 local-key"},
		"the asking pane's token":                          {func(b *browser) { b.from, b.token = fromHere, k.peersSvc.MintPaneToken("p-main") }, "401 local-key"},
		"a caller the tailnet does not vouch for":          {func(b *browser) { b.unverified = true }, "403 not-vouched"},
		"the API token from elsewhere, not vouched":        {func(b *browser) { b.unverified, b.token = true, gateToken }, "403 not-vouched"},
		"another page open in the person's browser":        {func(b *browser) { b.origin = "https://shop.tail0.ts.net" }, "403 cross-origin"},
		"the lens under its dev name":                      {func(b *browser) { b.host, b.origin = "ccmux.dev.example.com", "https://ccmux.dev.example.com" }, "403 wrong-address"},
		"no origin at all":                                 {func(b *browser) { b.origin = "" }, "403 wrong-address"},
	} {
		b := *pat
		c.change(&b)
		if got := refusal(b.answer(1, true)); got != c.want {
			t.Errorf("%s: %s, want %s", what, got, c.want)
		}
	}
	if got := said(t, k.pane("p-main", run)); got != `200 {"waiting":1}` {
		t.Fatalf("a refused answer counted: %s", got)
	}
	// Anyone else the tailnet knows may, whoever added the key.
	got(t, k.browser("dana@example.com").answer(1, true))
	if got := said(t, k.pane("p-main", run)); got != "used" {
		t.Errorf("after dana's yes: %s", got)
	}
}

func TestKeyAsks_TheListSaysWhatWaitsAndWhoCannotAnswer(t *testing.T) {
	k := newKeysRig(t)
	k.asking(t, "PROD")
	long := strings.Repeat("x", 2100)
	said(t, k.pane("p-build", runBody(0, "PROD", "./deploy", "--token="+keyValueMark, long)))
	pat := k.browser("pat@example.com")
	rec := pat.send("GET", "/v1/key-asks", "")
	var out struct {
		Asks           []askView
		Origin, Cannot string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Asks) != 1 {
		t.Fatalf("%v %s", err, rec.Body)
	}
	a := out.Asks[0]
	if a.SessionID != "s-build" || a.Project != "app" || a.Who != "app-task-7" || fmt.Sprint(a.Keys) != "[{PROD for tests true}]" ||
		!strings.HasPrefix(a.Command, "./deploy --token=[PROD] xxx") || a.Cut != 124 || a.EndsAt-a.CreatedAt != time.Hour.Milliseconds() {
		t.Errorf("the ask = %+v", a)
	}
	if out.Origin != passkeyOrigin || out.Cannot != "" {
		t.Errorf("origin %q, cannot %q", out.Origin, out.Cannot)
	}
	here := *pat
	here.from, here.token = fromHere, gateToken
	if rec := here.send("GET", "/v1/key-asks", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"cannot":"this-machine"`) {
		t.Errorf("a browser on the server: %d %s", rec.Code, rec.Body)
	}
	here.token = k.peersSvc.MintPaneToken("p-build")
	if rec := here.send("GET", "/v1/key-asks", ""); !refusedByGate(rec) {
		t.Errorf("a session reads the asks: %d %s", rec.Code, rec.Body)
	}
	// A session that has ended asks for nothing.
	k.mgr.SyncRunnerPane(store.RunnerSession{ID: "s-build", PaneID: "p-build", WorkspaceID: "ws-app", Wanted: store.SessionDone})
	if rec := pat.send("GET", "/v1/key-asks", ""); !strings.Contains(rec.Body.String(), `"asks":[]`) {
		t.Errorf("after its session ended: %s", rec.Body)
	}
}

func TestKeyAsks_ARunIsHeldUntilTheAnswer(t *testing.T) {
	k := newKeysRig(t)
	k.asking(t, "PROD")
	run := runBody(15*time.Second, "PROD", "./deploy")
	start := time.Now()
	done := make(chan string, 1)
	go func() { done <- k.pane("p-main", run).Body.String() }()
	waitForAsk(t, k)
	// A change of the key ends the ask, and the run asks again by itself.
	k.away(t, "PATCH", "/v1/keys/1", `{"note":"another"}`)
	for !strings.Contains(openAsks(t, k), `[2]`) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("the run did not ask again after the key changed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := k.keys.book.Answer(2, true, "pat", ""); err != nil {
		t.Fatal(err)
	}
	k.keyAsksChanged()
	if got := <-done; !strings.Contains(got, keyValueMark) || time.Since(start) > 10*time.Second {
		t.Errorf("after %s: %s", time.Since(start), got)
	}
}

// A run that was given up does not spend the approval.
func TestKeyAsks_ARunThatHasGoneTakesNothing(t *testing.T) {
	k := newKeysRig(t)
	k.asking(t, "PROD")
	run := runBody(15*time.Second, "PROD", "./deploy")
	ctx, hangUp := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest("POST", "/v1/panes/p-main/keys", strings.NewReader(run)).WithContext(ctx)
		req.RemoteAddr = fromHere
		req.Header.Set("Authorization", "Bearer "+k.peersSvc.MintPaneToken("p-main"))
		k.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}()
	waitForAsk(t, k)
	hangUp()
	<-done
	if _, err := k.keys.book.Answer(1, true, "pat", ""); err != nil {
		t.Fatal(err)
	}
	if got := said(t, k.pane("p-main", run)); got != "used" {
		t.Errorf("the next run: %s", got)
	}
}

func openAsks(t *testing.T, k *keysRig) string {
	t.Helper()
	list, err := k.st.OpenKeyAsks()
	if err != nil {
		t.Fatal(err)
	}
	ids := []int64{}
	for _, a := range list {
		ids = append(ids, a.ID)
	}
	return fmt.Sprint(ids)
}

func waitForAsk(t *testing.T, k *keysRig) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); openAsks(t, k) == "[]"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no ask was made")
		}
	}
}

// Switching the asking off, or a new value, takes a person and their
// passkey; the API token a session may hold is not enough.
func TestKeyAsks_TheMarkCannotBeTakenOffFromHere(t *testing.T) {
	k, plain, pat, _ := passkeyRig(t)
	id := k.asking(t, "PROD")
	patch := func(b browser, id int, body string) string {
		rec := b.send("PATCH", fmt.Sprintf("/v1/keys/%d", id), body)
		if strings.Contains(rec.Body.String(), "another-value") {
			t.Errorf("the value is in the answer: %s", rec.Body)
		}
		return refusal(rec)
	}
	here, locked, elsewhere, devLens := *pat, *pat, *pat, *pat
	here.from, here.token = fromHere, gateToken
	locked.cookie = ""
	elsewhere.origin = "https://shop.tail0.ts.net"
	devLens.host, devLens.origin = "ccmux.dev.example.com", "https://ccmux.dev.example.com"
	for _, body := range []string{`{"ask":false}`, `{"value":"another-value"}`, `{"ask":false,"value":"another-value","note":"x"}`} {
		for want, b := range map[string]browser{"403 this-machine": here, "401 locked": locked, "403 cross-origin": elsewhere, "403 wrong-address": devLens} {
			if got := patch(b, id, body); got != want {
				t.Errorf("%s: %s, want %s", body, got, want)
			}
		}
	}
	if key, _ := k.st.Key(int64(id)); !key.Ask || key.Note != "for tests" {
		t.Fatalf("a refused change changed the key: %+v", key)
	}
	// Switching it on, the note, and a key with no mark are as before.
	for _, c := range []struct {
		id   int
		body string
	}{{id, `{"note":"new"}`}, {plain, `{"value":"another-value"}`}, {plain, `{"ask":true}`}} {
		if got := patch(here, c.id, c.body); got != "200 " {
			t.Errorf("%s from this machine: %s", c.body, got)
		}
	}
	if got := patch(*pat, id, `{"ask":false,"value":"another-value"}`); got != "200 " {
		t.Errorf("pat, after a touch: %s", got)
	}
	var said []string
	for _, u := range mustUses(t, k) {
		if u.Name == "PROD" || u.Action == store.KeyAskOn {
			said = append(said, u.Name+" "+u.Action+" "+u.Who)
		}
	}
	if want := "[PROD ask-off pat@example.com PROD changed pat@example.com API ask-on this machine PROD changed this machine PROD added pat@example.com]"; fmt.Sprint(said) != want {
		t.Errorf("the log = %v", said)
	}
}

func TestKeyAsks_OnePushPerAskToTheWindowsPeople(t *testing.T) {
	k := newKeysRig(t)
	k.asking(t, "PROD")
	out := &pushed{bodies: make(chan string, 20)}
	k.sender, k.pushStore = out, k.st
	for i, who := range []string{"pat", "dana"} {
		if err := k.st.SavePushSubscription(&model.PushSubscription{ID: fmt.Sprint(i), Login: who, Address: "a-" + who}); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		k.pane("p-main", runBody(0, "PROD", "./deploy", keyValueMark))
	}
	out.next(t, `"title":"app asks for a key"`) // nobody has the window open: everyone
	k.pane("p-build", runBody(0, "PROD", "./deploy"))
	out.next(t, `"body":"app-task-7 wants to use PROD. Open it to allow or deny.","tag":"key-ask-2","url":"/threads.html?s=s-build"`)
	select {
	case b := <-out.bodies:
		t.Errorf("one push too many: %s", b)
	case <-time.After(50 * time.Millisecond):
	}
}

// One value, through every step of an ask: it is in no card, push, log line,
// use row or stored ask.
func TestKeyAsks_AValueIsInNoAsk(t *testing.T) {
	k := newKeysRig(t)
	k.asking(t, "PROD")
	var logged, seen bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	out := &pushed{bodies: make(chan string, 20)}
	k.sender, k.pushStore = out, k.st
	if err := k.st.SavePushSubscription(&model.PushSubscription{ID: "1", Login: "pat", Address: "a-pat"}); err != nil {
		t.Fatal(err)
	}
	pat := k.browser("pat@example.com")
	run := runBody(0, "PROD", "sh", "-c", "echo '"+keyValueMark+"' x"+keyValueMark, keyValueMark)
	_, events := k.mgr.SubscribeEvents()
	see := func(rec *httptest.ResponseRecorder) { seen.WriteString(rec.Body.String()) }
	see(k.pane("p-main", run))
	seen.WriteString(<-out.bodies)
	see(pat.send("GET", "/v1/key-asks", ""))
	rows, _ := k.st.OpenKeyAsks()
	fmt.Fprintf(&seen, "%+v", rows)
	see(pat.answer(1, true))
	if got := said(t, k.pane("p-main", run)); got != "used" {
		t.Fatal(got)
	}
	see(k.pane("p-main", run))
	see(pat.answer(2, false))
	see(k.pane("p-main", run))
	see(pat.send("GET", "/v1/keys/uses", ""))
	for len(events) > 0 {
		e, _ := json.Marshal(<-events)
		seen.Write(e)
	}
	if !strings.Contains(seen.String(), "key-asks-changed") {
		t.Error("no event said that an ask changed")
	}
	if !strings.Contains(seen.String(), "[PROD]") || !strings.Contains(seen.String(), `"action":"denied"`) {
		t.Fatalf("the steps were not read: %s", seen.String())
	}
	for _, v := range []string{keyValueMark, base64.StdEncoding.EncodeToString([]byte(keyValueMark))} {
		if strings.Contains(seen.String(), v) || strings.Contains(logged.String(), v) {
			t.Fatalf("the value is in an answer, a push or the log:\n%s\n%s", seen.String(), logged.String())
		}
	}
}
