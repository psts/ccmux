package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The login tool hands the action to the pane's own daemon on the pane's
// token, waits there for a person, and says back what the daemon said.
func TestLoginTool(t *testing.T) {
	var got []string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/panes/{id}/logins", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.PathValue("id")+" "+r.Header.Get("Authorization")+" "+string(body))
		var in struct{ Action, Name string }
		_ = json.Unmarshal(body, &in)
		switch {
		case in.Name == "nope":
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":"no login called nope here. This session has: tree"}`))
		case in.Action == "list" && r.PathValue("id") == "pane-off":
			w.Write([]byte(`{"logins":[{"name":"tree","site":"tree.example.com","level":"repo","state":"unknown"}],"off":"logins are off: no key file"}`))
		case in.Action == "list" && r.PathValue("id") == "pane-none":
			w.Write([]byte(`{"logins":[],"off":""}`))
		case in.Action == "list":
			w.Write([]byte(`{"logins":[
				{"name":"tree","site":"tree.example.com","level":"repo","state":"signed_in","inUse":true},
				{"name":"bank","site":"bank.example.com","level":"window","ask":true,"state":"signed_out"},
				{"name":"shop","site":"shop.example.com","level":"global","state":"unknown"}],"off":""}`))
		case in.Action == "use":
			w.Write([]byte(`{"waiting":3,"message":"A card in this conversation asks a person to log in on tree.example.com."}`))
		default:
			w.Write([]byte(`{"message":"Released tree: its tab is closed and its tools are gone."}`))
		}
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	call := func(pane, args string) (string, bool) {
		a := &app{mcp: newMCPServerIO(strings.NewReader(""), &bytes.Buffer{}), paneID: pane, name: "app"}
		// The bus is a hub elsewhere; the pane's own daemon is the one asked.
		a.daemon = newDaemonClient("http://127.0.0.1:1", "hub-token")
		a.localURL, a.localToken = ts.URL, "pane-token"
		res := a.toolLogin(json.RawMessage(args)).(map[string]any)
		isErr, _ := res["isError"].(bool)
		return res["content"].([]map[string]any)[0]["text"].(string), isErr
	}

	want := "Saved logins this session may use (login use NAME):\n" +
		"- tree: tree.example.com (signed in)  in use by this session: mcp__login-tree__browser_*\n" +
		"- bank: bank.example.com (signed out: use it and ccmux logs in again, or asks a person)  asks a person first\n" +
		"- shop: shop.example.com (not checked yet)"
	if text, isErr := call("pane-1", `{"action":"list"}`); isErr || text != want {
		t.Fatalf("the list:\n%s\nwant\n%s", text, want)
	}
	if text, _ := call("pane-off", `{"action":"list"}`); text != "Saved logins do not work on this machine right now: logins are off: no key file" {
		t.Errorf("logins off: %q", text)
	}
	if text, _ := call("pane-none", `{"action":"list"}`); !strings.HasPrefix(text, "This session has no saved logins.") {
		t.Errorf("no logins: %q", text)
	}
	got = nil
	if text, isErr := call("pane-1", `{"action":"use","name":" tree ","why":"to read the tree"}`); isErr || text != "A card in this conversation asks a person to log in on tree.example.com." {
		t.Fatalf("a use that waits says so, and is no error: %q %v", text, isErr)
	}
	if want := `pane-1 Bearer pane-token {"action":"use","name":"tree","wait":45000,"why":"to read the tree"}`; len(got) != 1 || got[0] != want {
		t.Fatalf("what the daemon was sent: %v, want %s", got, want)
	}
	if text, isErr := call("pane-1", `{"action":"release","name":"tree"}`); isErr || text != "Released tree: its tab is closed and its tools are gone." {
		t.Errorf("release: %q %v", text, isErr)
	}
	if text, isErr := call("pane-1", `{"action":"use","name":"nope"}`); !isErr || !strings.Contains(text, "no login called nope here") {
		t.Errorf("the daemon's refusal, in its words: %q %v", text, isErr)
	}
	// The runner's own action is not the session's to call, and a session
	// with no pane has no logins.
	got = nil
	if text, isErr := call("pane-1", `{"action":"mine"}`); !isErr || text != "action must be one of list, use, release" || len(got) != 0 {
		t.Errorf("an action that is not the tool's: %q %v %v", text, isErr, got)
	}
	if text, isErr := call("", `{"action":"list"}`); !isErr || !strings.Contains(text, "need a ccmux session") {
		t.Errorf("no pane: %q %v", text, isErr)
	}
}
