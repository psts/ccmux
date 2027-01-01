package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// routedFocus is a focusOracle with a scripted driver, for audience tests —
// presenceHub sets lastInput to time.Now() on Input, so staleness cannot be
// produced through the real hub.
type routedFocus struct {
	owners   map[string]bool
	driver   string
	atMillis int64
	driving  bool
}

func (f routedFocus) ActiveOwners() map[string]bool { return f.owners }
func (f routedFocus) DriverLogin(string) (string, int64, bool) {
	return f.driver, f.atMillis, f.driving
}

// The audience ladder: the last driver alone, however long ago; else the
// window's open-holders; else unbounded (everyone — the pre-multi-user
// behavior).
func TestAlertAudience_Ladder(t *testing.T) {
	ws := &model.Workspace{ID: "w1"}
	s := windowsFixture(t, fakeResolver{login: "patric@x.com", ok: true}, ws)
	if rec := putGroupReq(t, s, "w1", "CHARTLABS"); rec.Code != 204 {
		t.Fatal(rec.Code)
	}
	wid, _ := s.mgr.WindowByName("CHARTLABS")
	if _, _, err := s.mgr.SetWindowOpen(store.WindowOpenFlag{Login: "patric@x.com", WindowID: wid}, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()

	// Fresh driver → theirs alone, even though patric holds the window open.
	s.focus = routedFocus{driver: "dasha@x.com", atMillis: now, driving: true}
	audience, bounded := s.alertAudience("w1")
	if !bounded || !audience["dasha@x.com"] || audience["patric@x.com"] {
		t.Fatalf("fresh driver: audience = %v bounded=%v, want dasha alone", audience, bounded)
	}

	// An old driver is still THE driver: no recency, the repo stays theirs
	// until someone else types, however long ago the keystroke was.
	old := time.Now().Add(-48 * time.Hour).UnixMilli()
	s.focus = routedFocus{driver: "dasha@x.com", atMillis: old, driving: true}
	audience, bounded = s.alertAudience("w1")
	if !bounded || !audience["dasha@x.com"] || audience["patric@x.com"] {
		t.Fatalf("old driver: audience = %v bounded=%v, want dasha alone", audience, bounded)
	}

	// No driver, window open by nobody → unbounded (nothing goes silent).
	if _, _, err := s.mgr.SetWindowOpen(store.WindowOpenFlag{Login: "patric@x.com", WindowID: wid}, false); err != nil {
		t.Fatal(err)
	}
	s.focus = routedFocus{}
	if _, bounded = s.alertAudience("w1"); bounded {
		t.Fatal("window open by nobody must be unbounded, not silence")
	}

	// Ungrouped workspace → unbounded.
	if _, bounded = s.alertAudience("nowhere"); bounded {
		t.Fatal("an ungrouped workspace must be unbounded")
	}
}

// The original complaint, end to end: two people present, the repo in
// patric's open window — only patric's lens is told to alert. Dasha's lens
// stays quiet WITHOUT an identity-mismatch note (deliberate routing is not a
// fault), and an unidentified (old-app) reader keeps the old global rule.
func TestAlertsFor_RoutesByAudience(t *testing.T) {
	ws := &model.Workspace{ID: "w1"}
	s := windowsFixture(t, fakeResolver{login: "patric@x.com", ok: true}, ws)
	if rec := putGroupReq(t, s, "w1", "CHARTLABS"); rec.Code != 204 {
		t.Fatal(rec.Code)
	}
	wid, _ := s.mgr.WindowByName("CHARTLABS")
	if _, _, err := s.mgr.SetWindowOpen(store.WindowOpenFlag{Login: "patric@x.com", WindowID: wid}, true); err != nil {
		t.Fatal(err)
	}
	s.focus = routedFocus{owners: map[string]bool{"patric@x.com": true, "dasha@x.com": true}}

	patric := firehoseReader{login: "patric@x.com", identified: true}
	dasha := firehoseReader{login: "dasha@x.com", identified: true}
	if !s.alertsFor(patric, "w1", model.AttentionNeedsInput, false) {
		t.Error("the window holder must be alerted")
	}
	if s.alertsFor(dasha, "w1", model.AttentionNeedsInput, false) {
		t.Error("a present reader without the window open must NOT be alerted")
	}
	if len(s.alertMissed) != 0 {
		t.Errorf("routing quiet must not be reported as an identity mismatch: %v", s.alertMissed)
	}
	if !s.alertsFor(firehoseReader{}, "w1", model.AttentionNeedsInput, false) {
		t.Error("an unidentified reader keeps the old anybody-present rule")
	}
}

// The loopback owner tier vouches the reader, so a Mac on the hub box gets
// per-reader routing instead of the everything-alerts fallback.
func TestReaderOf_OwnerTierIsIdentified(t *testing.T) {
	s := newIdentityServer(t, fakeResolver{ok: false})
	if err := s.mgr.SetOwner("patric@x.com"); err != nil {
		t.Fatal(err)
	}
	id := s.resolveIdentity(req("127.0.0.1:5000", ""))
	if r := readerOf(id); !r.identified || r.login != "patric@x.com" {
		t.Fatalf("owner-tier reader = %+v, want identified as the owner", r)
	}
	// Self-declared stays unidentified: nothing vouched for the name.
	id = s.resolveIdentity(req("100.64.0.9:5000", "?user=someone"))
	if readerOf(id).identified {
		t.Fatal("a self-declared name must not be treated as identified")
	}
}

// The member half of driver federation: the endpoint serves canonical logins
// with their last-typed stamp, and the anon guard keeps unroutable names out.
func TestPresenceDrivers_Endpoint(t *testing.T) {
	s := newIdentityServer(t, fakeResolver{ok: false})
	conn := s.presence.Join("w1", ClientInfo{User: "Patric"}, "patric@x.com", "")
	s.presence.Input("w1", conn)
	anon := s.presence.Join("w2", ClientInfo{User: "anon"}, "anon", "")
	s.presence.Input("w2", anon)

	rec := httptest.NewRecorder()
	s.presenceDrivers(rec, httptest.NewRequest("GET", "/v1/presence/drivers", nil))
	if rec.Code != 200 {
		t.Fatalf("drivers = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"w1"`) || !strings.Contains(body, "patric@x.com") {
		t.Fatalf("drivers missing the real driver: %s", body)
	}
	if strings.Contains(body, `"w2"`) {
		t.Fatalf("anon driver must not be served (it would route notifications to nobody real): %s", body)
	}
}

// The federation fetch behind the driver tier: real payloads decode, a 404
// (old member) is empty-and-fine, and a 500 is an error — because "no drivers"
// and "could not ask" must stay distinguishable (the poll latches the latter).
func TestFetchDrivers(t *testing.T) {
	member := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/presence/drivers":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"drivers":{"w1":{"login":"patric@x.com","atMillis":42}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer member.Close()
	f := &federatedFocus{client: member.Client()}

	drivers, err := f.fetchDrivers(t.Context(), member.URL)
	if err != nil || drivers["w1"].Login != "patric@x.com" || drivers["w1"].AtMillis != 42 {
		t.Fatalf("fetch = %v, %v", drivers, err)
	}

	empty, err := f.fetchDrivers(t.Context(), member.URL+"/old")
	if err != nil || len(empty) != 0 {
		t.Fatalf("404 must mean an old member with nothing to say: %v, %v", empty, err)
	}

	broken := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()
	f.client = broken.Client()
	if _, err := f.fetchDrivers(t.Context(), broken.URL); err == nil {
		t.Fatal("a 500 must be an error, not an empty map")
	}
}

// The alias tier vouches its reader — an alias is a deliberate per-name
// mapping, STRONGER than the blanket owner tier. Before this, configuring an
// alias was worse than none: the reader fell to the global alert rule and
// received every repo's notification.
func TestReaderOf_AliasIsIdentified(t *testing.T) {
	s := newIdentityServer(t, fakeResolver{ok: false})
	if err := s.mgr.SetIdentityAliases(map[string]string{"Patric Sandelin": "patric@x.com"}); err != nil {
		t.Fatal(err)
	}
	id := s.resolveIdentity(req("127.0.0.1:5000", "?user=Patric%20Sandelin"))
	if r := readerOf(id); !r.identified || r.login != "patric@x.com" {
		t.Fatalf("aliased reader = %+v, want identified under the aliased login", r)
	}
}

// The page has no terminal, so a prompt is what makes someone a repo's
// driver there: its alerts follow the last person who prompted it. A caller
// nobody vouches for (a script on this machine) takes no repo over, and a
// prompt that was refused moves nothing.
func TestAPromptFromThePageMakesItsPersonTheDriver(t *testing.T) {
	s, _, _ := builderServer(t)
	s.focus = newPresenceHub(s.mgr)
	s.mgr.RecordDriver("ws-app", "patric@x.com", 1)
	prompt := func(login string, known bool, session string) {
		s.identity = fakeResolver{login: login, ok: known}
		callSessions(t, s, "POST", "/v1/sessions/"+session+"/prompt", `{"text":"go on"}`)
	}
	want := func(when, login string) {
		t.Helper()
		got, bounded := s.alertAudience("ws-app")
		if !bounded || len(got) != 1 || !got[login] {
			t.Fatalf("%s: audience = %v bounded=%v, want %s alone", when, got, bounded, login)
		}
	}
	prompt("dasha@x.com", true, "nope")
	want("a prompt to no session", "patric@x.com")
	prompt("dasha@x.com", true, "s1")
	want("dasha prompted", "dasha@x.com")
	prompt("", false, "s1")
	want("a nameless caller prompted", "dasha@x.com")
	if err := s.mgr.SetOwner("patric@x.com"); err != nil {
		t.Fatal(err)
	}
	script := httptest.NewRequest("POST", "/", nil)
	script.RemoteAddr = "127.0.0.1:5000"
	if id := s.resolveIdentity(script); id.Login != "patric@x.com" {
		t.Fatalf("a local caller is %+v, want the owner (or this case proves nothing)", id)
	}
	s.personDrove(script, "s1")
	want("a script on the owner's machine prompted", "dasha@x.com")
	prompt("patric@x.com", true, "s1")
	want("patric prompted", "patric@x.com")
}

// An answered card counts as a prompt does; one answered too late does not.
func TestAnAnsweredCardMakesItsPersonTheDriver(t *testing.T) {
	rig := newStreamRig(t)
	s, _, _ := builderServer(t)
	rig.srv.mgr, rig.srv.focus, rig.srv.runnerRows = s.mgr, newPresenceHub(s.mgr), s.runnerRows
	rig.srv.identity = fakeResolver{login: "dasha@x.com", ok: true}
	rig.proc.gone["late1"] = true
	callSessions(t, rig.srv, "POST", "/v1/sessions/s1/cards/late1", `{"kind":"permission","reply":"once"}`)
	if _, ok := s.mgr.LastDriver("ws-app"); ok {
		t.Fatal("an answer that was not taken made a driver")
	}
	callSessions(t, rig.srv, "POST", "/v1/sessions/s1/cards/abcde", `{"kind":"permission","reply":"once"}`)
	if d, _ := s.mgr.LastDriver("ws-app"); d.Login != "dasha@x.com" {
		t.Fatalf("driver after an answered card = %+v, want dasha", d)
	}
}
