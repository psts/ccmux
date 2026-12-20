package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// loginToolText is the login tool's description. Short: it sits in every
// session's context, and the session's instructions name the logins it has.
const loginToolText = "Saved site logins: a browser already signed in to a site, kept by ccmux. Actions: list (the logins this session may use), use (name, why: you get that site's browser tools, mcp__login-<name>__browser_*, in a tab of your own; when nobody is signed in or the login asks first, a person is asked on a card, and you call use again), release (name: give it back when done). You never see or type a password."

var loginTool = map[string]any{
	"name":        "login",
	"description": loginToolText,
	"inputSchema": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"list", "use", "release"},
				"description": "What to do.",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "use, release: the login's name, as list gives it.",
			},
			"why": map[string]any{
				"type":        "string",
				"description": "use: one line on what you need the site for. A person reads it when they are asked.",
			},
		},
		"required": []string{"action"},
	},
}

const (
	// loginWait is how long one use waits for a person before it answers
	// "nobody has answered yet". Short of two minutes, where a client may
	// give up on a tool call.
	loginWait = 45 * time.Second
	// loginCallWithin is the longest one call may take: asking the browser
	// (60 s), logging in again (90 s), asking once more, and the wait.
	loginCallWithin = 5 * time.Minute
)

// listedLogin is a login as the tool shows it.
type listedLogin struct {
	Name  string `json:"name"`
	Site  string `json:"site"`
	Level string `json:"level"`
	Ask   bool   `json:"ask"`
	State string `json:"state"`
	InUse bool   `json:"inUse"`
}

// toolLogin forwards the `login` tool to the pane's own daemon, which
// takes the session from the pane. A login is that daemon's: never a
// hub's, whatever bus this session is on.
func (a *app) toolLogin(args json.RawMessage) any {
	if a.paneID == "" {
		return toolText("Saved logins need a ccmux session; this one has no pane.", true)
	}
	var in struct {
		Action string `json:"action"`
		Name   string `json:"name"`
		Why    string `json:"why"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return toolText("Bad arguments: "+err.Error(), true)
	}
	if in.Action != "list" && in.Action != "use" && in.Action != "release" {
		return toolText("action must be one of list, use, release", true)
	}
	body := map[string]any{"action": in.Action, "name": strings.TrimSpace(in.Name), "why": in.Why}
	if in.Action == "use" {
		body["wait"] = loginWait.Milliseconds()
	}
	var resp struct {
		Message string        `json:"message"`
		Off     string        `json:"off"`
		Logins  []listedLogin `json:"logins"`
	}
	if err := a.loginDaemon().post("/v1/panes/"+a.paneID+"/logins", body, &resp); err != nil {
		return toolText("Login failed: "+err.Error(), true)
	}
	if in.Action == "list" {
		return toolText(loginListText(resp.Logins, resp.Off), false)
	}
	return toolText(resp.Message, false)
}

// loginDaemon is the pane's own daemon, with time for a person to answer.
func (a *app) loginDaemon() *daemonClient {
	url, token := a.localURL, a.localToken
	if url == "" {
		url, token = a.daemon.target()
	}
	d := newDaemonClient(url, token)
	d.http = &http.Client{Timeout: loginCallWithin}
	return d
}

// loginListText is the answer to a list.
func loginListText(list []listedLogin, off string) string {
	if off != "" {
		return "Saved logins do not work on this machine right now: " + off
	}
	if len(list) == 0 {
		return "This session has no saved logins. A person adds one in ccmux; say which site you need and why."
	}
	var b strings.Builder
	b.WriteString("Saved logins this session may use (login use NAME):\n")
	for _, l := range list {
		b.WriteString(loginLine(l) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// loginLine is one login: its name and site, what is known of it, and
// whether this session has its browser.
func loginLine(l listedLogin) string {
	state := map[string]string{"signed_in": "signed in", "signed_out": "signed out: use it and ccmux logs in again, or asks a person"}[l.State]
	if state == "" {
		state = "not checked yet"
	}
	line := fmt.Sprintf("- %s: %s (%s)", l.Name, l.Site, state)
	if l.Ask {
		line += "  asks a person first"
	}
	if l.InUse {
		line += "  in use by this session: mcp__login-" + l.Name + "__browser_*"
	}
	return line
}
