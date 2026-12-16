package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/passkeys"
)

func TestPasskeysResetAsksTheDaemonWithTheToken(t *testing.T) {
	t.Setenv("CCMUXD_ROOT", t.TempDir())
	var token, asked string
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Login string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		asked = r.Method + " " + r.URL.Path + " " + in.Login
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if in.Login == "pat@example.com" {
			w.Write([]byte(`{"removed":2}`))
			return
		}
		w.Write([]byte(`{"removed":0}`))
	}))
	defer daemon.Close()
	var err error
	if token, err = mintAPIToken(daemon.URL); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"reset"}, {"list", "pat@example.com"}, {"reset", "a", "b"}} {
		if err := cmdPasskeys(args); err == nil || !strings.Contains(err.Error(), "usage:") || asked != "" {
			t.Errorf("%v: %v (asked %q)", args, err, asked)
		}
	}
	if err := cmdPasskeys([]string{"reset", "pat@example.com"}); err != nil || asked != "POST /v1/passkeys/reset pat@example.com" {
		t.Errorf("%v (asked %q)", err, asked)
	}
	if err := cmdPasskeys([]string{"reset", "Pat"}); err == nil || !strings.Contains(err.Error(), "has no passkeys here") {
		t.Errorf("a login that has none: %v", err)
	}
}

// Passkeys belong to the node's own https name, never to a guess.
func TestSiteOf(t *testing.T) {
	if got := siteOf(nil); got != (passkeys.Site{}) {
		t.Errorf("no https names: %+v", got)
	}
	if got := httpsSite(nil)(); got != (passkeys.Site{}) {
		t.Errorf("no tailnet node: %+v", got)
	}
	want := passkeys.Site{ID: "sanlabs.tail0.ts.net", Origin: "https://sanlabs.tail0.ts.net"}
	if got := siteOf([]string{"Sanlabs.tail0.ts.net.", "other.example.com"}); got != want {
		t.Errorf("%+v", got)
	}
}
