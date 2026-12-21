package logins

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/store"
)

func TestAutoKeyName(t *testing.T) {
	for in, want := range map[string]string{
		"myheritage":  "LOGIN_MYHERITAGE_PASSWORD",
		"my-heritage": "LOGIN_MY_HERITAGE_PASSWORD",
		"a-1-b":       "LOGIN_A_1_B_PASSWORD",
		" spaced ":    "LOGIN_SPACED_PASSWORD",
	} {
		got := AutoKeyName(in)
		if got != want {
			t.Errorf("AutoKeyName(%q) = %q, want %q", in, got, want)
		}
		if err := keys.CheckName(got); err != nil {
			t.Errorf("AutoKeyName(%q) = %q is invalid under keys.CheckName: %v", in, got, err)
		}
	}
	// Max-length login name still produces a valid key name.
	longest := strings.Repeat("a", maxName)
	if err := keys.CheckName(AutoKeyName(longest)); err != nil {
		t.Errorf("max-length AutoKeyName: %v", err)
	}
}

func TestPickForm(t *testing.T) {
	res := InspectResult{
		Forms: []InspectForm{
			{UsernameSelector: "#u1", PasswordSelector: "", SubmitSelector: "#go1", TwoStep: true},
			{UsernameSelector: "#u2", PasswordSelector: "#p2", SubmitSelector: "", TwoStep: false},
			{UsernameSelector: " #email ", PasswordSelector: " #pass ", SubmitSelector: " button[type=submit] ", TwoStep: false},
			{UsernameSelector: "#u4", PasswordSelector: "#p4", SubmitSelector: "#go4", TwoStep: false},
		},
	}
	got, ok := PickForm(res)
	want := store.LoginForm{UsernameSelector: "#email", PasswordSelector: "#pass", SubmitSelector: "button[type=submit]"}
	if !ok || got != want {
		t.Fatalf("PickForm = %+v, %v; want %+v, true", got, ok, want)
	}
	// Two-step only -> false.
	if _, ok := PickForm(InspectResult{Forms: []InspectForm{{UsernameSelector: "#u", PasswordSelector: "#p", SubmitSelector: "#go", TwoStep: true}}}); ok {
		t.Error("two-step form should not be picked")
	}
	// Empty -> false.
	if _, ok := PickForm(InspectResult{}); ok {
		t.Error("empty forms should not be picked")
	}
	// Invalid multiline selector -> skipped.
	if _, ok := PickForm(InspectResult{Forms: []InspectForm{{UsernameSelector: "#u\nbad", PasswordSelector: "#p", SubmitSelector: "#go"}}}); ok {
		t.Error("multiline selector should not be picked")
	}
}

func TestPickSignedIn(t *testing.T) {
	const loginURL = "https://www.example.com/login"

	// Still on login page with password input -> rejected.
	if _, why := PickSignedIn(loginURL, InspectResult{
		URL:              "https://www.example.com/login?next=/dashboard",
		HasPasswordInput: true,
		Landmarks:        []InspectLandmark{{Selector: "#nav", Score: 90}},
	}); !strings.Contains(why, "still on the login page") {
		t.Errorf("still on login page: why = %q", why)
	}

	// Redirected to another /signin page with password input -> rejected.
	if _, why := PickSignedIn("https://www.example.com/", InspectResult{
		URL:              "https://auth.example.com/signin",
		HasPasswordInput: true,
		Landmarks:        []InspectLandmark{{Selector: "#nav", Score: 90}},
	}); !strings.Contains(why, "still on the login page") {
		t.Errorf("redirected to /signin with password box: why = %q", why)
	}

	// Empty landmarks -> rejected.
	if _, why := PickSignedIn(loginURL, InspectResult{URL: "https://www.example.com/dashboard"}); !strings.Contains(why, "Edit -> Advanced") {
		t.Errorf("no landmarks: why = %q", why)
	}

	// Picks the sign-out landmark whatever else scores higher, strips query/fragment on redirect.
	got, why := PickSignedIn(loginURL, InspectResult{
		URL: "https://www.example.com/dashboard?welcome=1#top",
		Landmarks: []InspectLandmark{
			{Selector: "#signin-btn", Text: "Sign in", Score: 100},
			{Selector: "#signup-link", AriaLabel: "Create account", Score: 95},
			{Selector: ".bad\nline", Text: "Account", Score: 99},
			{Selector: "#user-menu", Text: "Pat", Score: 60},
			{Selector: "[data-testid='logout']", Text: "Sign out", Score: 85},
		},
	})
	if why != "" {
		t.Fatalf("unexpected refusal: %q", why)
	}
	want := store.LoginCheck{URL: "https://www.example.com/dashboard", SignedInSelector: "[data-testid='logout']"}
	if got != want {
		t.Errorf("PickSignedIn = %+v, want %+v", got, want)
	}

	// SPA that stays on loginAddress after sign-in (password input gone) -> empty check URL.
	got, why = PickSignedIn(loginURL, InspectResult{
		URL:              "https://www.example.com/login/",
		HasPasswordInput: false,
		Landmarks:        []InspectLandmark{{Selector: "#out", AriaLabel: "Log out", Score: 105}},
	})
	if why != "" || got.URL != "" || got.SignedInSelector != "#out" {
		t.Errorf("same page SPA: %+v, %q", got, why)
	}

	// Non-login page with password input (e.g. account settings) is still allowed.
	got, why = PickSignedIn(loginURL, InspectResult{
		URL:              "https://www.example.com/settings/security",
		HasPasswordInput: true,
		Landmarks:        []InspectLandmark{{Selector: "#out", Text: "Sign out", Score: 105}},
	})
	if why != "" || got.URL != "https://www.example.com/settings/security" || got.SignedInSelector != "#out" {
		t.Errorf("settings page with password box: %+v, %q", got, why)
	}
}

// What chrome-pool answers for real pages (its own runs, 2026-12-21): only a
// way to sign out is proof, whatever the score.
func TestPickSignedIn_OnlyASignOutIsProof(t *testing.T) {
	for _, c := range []struct {
		name string
		lm   InspectLandmark
		want bool
	}{
		{"log out link", InspectLandmark{Selector: "a", Text: "Log out", Href: "/logout", Score: 100}, true},
		{"Swedish, scored as any header link", InspectLandmark{Selector: "a", Text: "Logga ut", Href: "/logga-ut", Score: 50}, true},
		{"icon with an id", InspectLandmark{Selector: "#user-log_out", ID: "user-log_out", Score: 105}, true},
		{"icon with a link", InspectLandmark{Selector: "a", Href: "/logout?next=/login", Score: 100}, true},
		{"its selector matches other elements too", InspectLandmark{Selector: "a", Text: "Log out", Score: 95}, false},
		{"cookie settings on a signed-out page", InspectLandmark{Selector: "#cookie-settings", ID: "cookie-settings", Text: "Cookie settings", Score: 90}, false},
		{"account link", InspectLandmark{Selector: "#acct", Text: "My account", Href: "/account", Score: 90}, false},
		{"the header", InspectLandmark{Selector: "#top", ID: "top", Score: 55}, false},
		{"sign in that comes back to logout", InspectLandmark{Selector: "a", Text: "Sign in", Href: "/login?next=/logout", Score: 100}, false},
		{"the same as an icon", InspectLandmark{Selector: "a", Href: "/login?next=/logout", Score: 100}, false},
		{"Swedish sign in", InspectLandmark{Selector: "a", Text: "Logga in som medlem", Href: "/member/start", Score: 85}, false},
	} {
		got, why := PickSignedIn("https://a.example/", InspectResult{URL: "https://a.example/", Landmarks: []InspectLandmark{c.lm}})
		if ok := why == "" && got.SignedInSelector == c.lm.Selector; ok != c.want {
			t.Errorf("%s: taken = %v, want %v (%+v, %q)", c.name, ok, c.want, got, why)
		}
	}
}

func TestPoolInspectAndEmptyCheckPut(t *testing.T) {
	f, p := newFakePool(t)
	f.answer = func(w http.ResponseWriter, c seenCall) {
		if c.Method == "POST" && strings.HasSuffix(c.Path, "/inspect") {
			_, _ = io.WriteString(w, `{"url":"https://a.example/home","title":"Home","has_password_input":false,"cookies":[{"name":"sid","domain":"a.example","lasting":true}],"forms":[],"landmarks":[{"selector":"#me","tag":"button","role":"button","aria_label":"Account","id":"me","data_testid":"acct","href":"","text":"Pat","score":90}]}`)
		}
	}
	ctx := context.Background()
	// Put with empty Check omits "check".
	if err := p.Put(ctx, store.Login{ID: "bare-1", Address: "https://a.example/login"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(f.calls[0].Body); got != `{"address":"https://a.example/login"}` {
		t.Errorf("PUT with empty check sent %s, want {\"address\":\"https://a.example/login\"}", got)
	}
	// Inspect sends mode and parses exact contract.
	res, err := p.Inspect(ctx, "bare-1", "signed_in")
	if err != nil {
		t.Fatal(err)
	}
	if c := f.calls[1]; c.Method != "POST" || c.Path != "/login/bare-1/inspect" {
		t.Errorf("inspect call = %+v", c)
	}
	var reqBody map[string]string
	if err := json.Unmarshal([]byte(f.calls[1].Body), &reqBody); err != nil || reqBody["mode"] != "signed_in" {
		t.Errorf("inspect request body = %s", f.calls[1].Body)
	}
	if res.URL != "https://a.example/home" || res.Title != "Home" || res.HasPasswordInput || len(res.Cookies) != 1 || !res.Cookies[0].Lasting || len(res.Landmarks) != 1 || res.Landmarks[0].DataTestID != "acct" || res.Landmarks[0].Score != 90 {
		t.Errorf("inspect result = %+v", res)
	}
}
