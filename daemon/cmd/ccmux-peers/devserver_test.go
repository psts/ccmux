package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The dev_server tool hands the action to the daemon on the session's own
// pane and sends nothing but the action, the lines and its bus name: a
// command, a folder or a repo in the tool's arguments never leaves the shim.
func TestDevServerTool(t *testing.T) {
	var got []string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/panes/{id}/dev-server", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.PathValue("id")+" "+string(body))
		var in struct{ Action string }
		_ = json.Unmarshal(body, &in)
		switch {
		case r.PathValue("id") == "build-pane":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":"A task builder does not use the repo's dev server: it has ports of its own.","code":"not-for-you"}`))
		case in.Action == "log":
			w.Write([]byte(`{"devServer":{"state":"running","ports":[3000],"command":"npm run dev","source":"package.json","wanted":true},"log":["ready on 3000","GET / 200"]}`))
		case in.Action == "status":
			w.Write([]byte(`{"devServer":{"state":"failed","exitCode":1,"result":"exit-code","command":"npm run dev","source":"package.json","tail":["Error: boom"],"wanted":true,
				"last":{"action":"start","by":"Pat","kind":"person","at":1}}}`))
		default:
			w.Write([]byte(`{"message":"Restarted app's dev server (npm run dev)","devServer":{"state":"starting","command":"npm run dev","source":"package.json","wanted":true,"walls":"standard"}}`))
		}
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	call := func(pane, args string) (string, bool) {
		a := &app{mcp: newMCPServerIO(strings.NewReader(""), &bytes.Buffer{}), paneID: pane, name: "app"}
		a.daemon = newDaemonClient(ts.URL, "")
		res := a.toolDevServer(json.RawMessage(args)).(map[string]any)
		isErr, _ := res["isError"].(bool)
		return res["content"].([]map[string]any)[0]["text"].(string), isErr
	}

	text, isErr := call("pane-1", `{"action":"restart","command":"rm -rf /","cwd":"/","repo":"other","env":{"X":"1"}}`)
	if isErr || !strings.HasPrefix(text, "Restarted app's dev server (npm run dev).\nDev server: starting.") || !strings.Contains(text, "behind this repo's sandbox (standard)") {
		t.Fatalf("restart = %q %v", text, isErr)
	}
	var sent map[string]any
	if len(got) != 1 || json.Unmarshal([]byte(strings.TrimPrefix(got[0], "pane-1 ")), &sent) != nil {
		t.Fatalf("the pane is the identity: %v", got)
	}
	if len(sent) != 2 || sent["action"] != "restart" || sent["by"] != "app" {
		t.Fatalf("the shim sent more than the action and its name: %v", sent)
	}

	text, isErr = call("pane-1", `{"action":"log"}`)
	if isErr || !strings.Contains(text, "Dev server: running on 127.0.0.1:3000.") || !strings.HasSuffix(text, "Last 2 lines of its log:\nready on 3000\nGET / 200") {
		t.Fatalf("log = %q %v", text, isErr)
	}
	if !strings.Contains(got[1], `"lines":80`) {
		t.Fatalf("a log with no count asks for 80 lines: %s", got[1])
	}

	text, _ = call("pane-1", `{"action":"status"}`)
	for _, want := range []string{"failed (exit status 1, exit-code)", "not started again by itself", "Last change: start by Pat", "Error: boom"} {
		if !strings.Contains(text, want) {
			t.Errorf("status lacks %q:\n%s", want, text)
		}
	}

	if text, isErr = call("build-pane", `{"action":"start"}`); !isErr || !strings.Contains(text, "ports of its own") {
		t.Fatalf("a refusal is shown with its sentence: %q %v", text, isErr)
	}
	if text, isErr = call("", `{"action":"start"}`); !isErr || !strings.Contains(text, "no pane") {
		t.Fatalf("a Claude with no pane = %q %v", text, isErr)
	}
	if len(got) != 4 {
		t.Fatalf("%d calls reached the daemon, want 4: %v", len(got), got)
	}
}

func TestDevServerToolIsListedAndSaysTheRule(t *testing.T) {
	found := false
	for _, tool := range toolsList {
		found = found || tool["name"] == "dev_server"
	}
	if !found || toolHandlers["dev_server"] == nil {
		t.Fatal("the dev_server tool is not listed with a handler")
	}
	for _, want := range []string{"one server", "start, restart, stop", "Never start a dev server of your own", "cannot send a command"} {
		if !strings.Contains(devServerToolText, want) {
			t.Errorf("the tool's text lost %q", want)
		}
	}
	if n := len(devServerToolText); n > 800 {
		t.Errorf("the tool's text is %d chars", n)
	}
	props := devServerTool["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if len(props) != 2 || props["action"] == nil || props["lines"] == nil {
		t.Errorf("the tool takes more than an action and a line count: %v", props)
	}
}

func TestDevStateWordsAndAges(t *testing.T) {
	now := time.UnixMilli(10 * 3600 * 1000)
	if got := ago(now.UnixMilli()-5*60*1000, now); got != "5 min ago" {
		t.Errorf("ago = %q", got)
	}
	st := devState{State: "external"}
	st.Held = &struct {
		By   string `json:"by"`
		Name string `json:"name"`
		Port int    `json:"port"`
	}{"session", "app-agy", 3000}
	if got := devStateLines(st, now); !strings.Contains(got, "one is running in app-agy (port 3000)") {
		t.Errorf("external = %q", got)
	}
	if got := devStateLines(devState{State: "running", Walls: "unknown"}, now); !strings.Contains(got, "could not be read") || strings.Contains(got, "Allowed ports") {
		t.Errorf("walls unknown = %q", got)
	}
	if got := devStateLines(devState{State: "running", Walls: "standard"}, now); !strings.Contains(got, "sandbox (standard)") || !strings.Contains(got, "Allowed ports") {
		t.Errorf("walled = %q", got)
	}
	if got := devStateLines(devState{State: "unknown"}, now); !strings.Contains(got, `not "stopped"`) {
		t.Errorf("unknown = %q", got)
	}
}

// A stop waits for the unit, which may take longer than the shim's usual
// ten seconds: the dev server's calls get their own limit, and the shim's
// other calls keep theirs.
func TestDevServerCallsOutlastASlowStop(t *testing.T) {
	a := &app{paneID: "pane-1", name: "app"}
	a.daemon = newDaemonClient("http://127.0.0.1:1", "tok")
	d := a.devClient()
	if d.http.Timeout < 45*time.Second {
		t.Errorf("a dev server call gives up after %s: a unit gets 15 s to stop before it is killed", d.http.Timeout)
	}
	if url, token := d.target(); url != "http://127.0.0.1:1" || token != "tok" {
		t.Errorf("the call goes to %q with %q", url, token)
	}
	if a.daemon.http.Timeout != 10*time.Second {
		t.Errorf("the shim's other calls now wait %s", a.daemon.http.Timeout)
	}
	// A pane on a member host asks its own daemon, not the hub's bus.
	a.localURL, a.localToken = "http://127.0.0.1:2", "local"
	if url, token := a.devClient().target(); url != "http://127.0.0.1:2" || token != "local" {
		t.Errorf("with a daemon of its own the call goes to %q with %q", url, token)
	}
}
