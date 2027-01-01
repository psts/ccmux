package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// devServerToolText is the dev_server tool's description. It says what
// ccmux does and what the session must not: the rule in the bus context
// (buscontext/devserver.go) says the same to the sessions it reaches.
const devServerToolText = "This repo's dev server, run by ccmux: one server for the person and every session of the repo, kept running when your session restarts. Actions: status (its state, ports and who changed it last), log (the end of its output; lines, default 80), start, restart, stop. It runs the repo's saved dev command, or the one found in the repo's files; you cannot send a command, a folder or an environment. Never start a dev server of your own in the background: use this. A task builder and a role agent are refused (a builder has ports of its own)."

var devServerTool = map[string]any{
	"name":        "dev_server",
	"description": devServerToolText,
	"inputSchema": map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"status", "log", "start", "restart", "stop"},
				"description": "What to do.",
			},
			"lines": map[string]any{
				"type":        "integer",
				"description": "log: how many lines from the end (default 80, at most 1000).",
			},
		},
		"required": []string{"action"},
	},
}

// devState is the part of the daemon's answer the tool shows
// (devserver.Status).
type devState struct {
	State    string   `json:"state"`
	Command  string   `json:"command"`
	Source   string   `json:"source"`
	Ports    []int    `json:"ports"`
	ExitCode int      `json:"exitCode"`
	Result   string   `json:"result"`
	Tail     []string `json:"tail"`
	Wanted   bool     `json:"wanted"`
	Walls    string   `json:"walls"`
	Stale    bool     `json:"stale"`
	Why      string   `json:"why"`
	Last     *struct {
		Action string `json:"action"`
		By     string `json:"by"`
		Kind   string `json:"kind"`
		At     int64  `json:"at"`
	} `json:"last"`
	Held *struct {
		By   string `json:"by"`
		Name string `json:"name"`
		Port int    `json:"port"`
	} `json:"held"`
}

// toolDevServer forwards the dev_server tool to the pane's daemon, which
// takes the repo from the pane's own session. Only the action and the
// number of lines are sent, and this session's bus name: the daemon
// refuses a body that names anything else.
func (a *app) toolDevServer(args json.RawMessage) any {
	if a.paneID == "" {
		return toolText("The dev server is run by ccmux for a repo's own sessions; this one has no pane.", true)
	}
	var in struct {
		Action string `json:"action"`
		Lines  int    `json:"lines"`
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return toolText("Bad arguments: "+err.Error(), true)
	}
	body := map[string]any{"action": in.Action, "by": a.name}
	if in.Action == "log" {
		body["lines"] = in.Lines
		if in.Lines <= 0 {
			body["lines"] = 80
		}
	}
	var resp struct {
		Message   string   `json:"message"`
		DevServer devState `json:"devServer"`
		Log       []string `json:"log"`
	}
	if err := a.devClient().post("/v1/panes/"+a.paneID+"/dev-server", body, &resp); err != nil {
		return toolText("Dev server: "+err.Error(), true)
	}
	return toolText(devServerText(in.Action, resp.Message, resp.DevServer, resp.Log, time.Now()), false)
}

// devCallWithin is the longest one call may take. A stop waits for the
// unit, which gets 15 seconds before it is killed; a restart stops and then
// starts, and asks every walled session of the repo about its ports on the
// way. The shim's usual ten seconds would give up on a stop that worked.
const devCallWithin = 60 * time.Second

// devClient is the daemon client for the dev server's calls: the pane's
// own daemon, which is the one that runs its repo's units, with the longer
// limit.
func (a *app) devClient() *daemonClient {
	url, token := a.localURL, a.localToken
	if url == "" {
		url, token = a.daemon.target()
	}
	d := newDaemonClient(url, token)
	d.http = &http.Client{Timeout: devCallWithin}
	return d
}

// devServerText is the answer: what the action did, the state in a few
// lines, and for a log its lines.
func devServerText(action, message string, st devState, log []string, now time.Time) string {
	var b strings.Builder
	if message != "" {
		b.WriteString(message + ".\n")
	}
	b.WriteString(devStateLines(st, now))
	if action == "log" {
		if len(log) == 0 {
			b.WriteString("The log is empty.\n")
		} else {
			fmt.Fprintf(&b, "Last %d lines of its log:\n%s\n", len(log), strings.Join(log, "\n"))
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// devStateLines says a state as a session needs it: the word, where it
// listens, the command, who changed it last, and what stands in the way.
func devStateLines(st devState, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Dev server: %s%s.\n", devStateWord(st), devPortsText(st.Ports))
	if st.Command != "" {
		fmt.Fprintf(&b, "Command: %s (%s)\n", st.Command, st.Source)
	}
	if st.Walls == "unknown" {
		b.WriteString("Whether it runs behind this repo's sandbox could not be read.\n")
	} else if st.Walls != "" {
		fmt.Fprintf(&b, "It runs behind this repo's sandbox (%s): it listens inside its own sandbox, and its hostname reaches it. From your own sandbox 127.0.0.1:<port> reaches it only when the port is in the repo's Allowed ports (the person sets that in the repo's Sandbox… dialog).\n", st.Walls)
	}
	if st.Stale {
		b.WriteString("The repo's sandbox changed since it started: restart it to apply.\n")
	}
	if st.Last != nil {
		fmt.Fprintf(&b, "Last change: %s by %s, %s.\n", st.Last.Action, st.Last.By, ago(st.Last.At, now))
	}
	if st.Why != "" {
		b.WriteString(st.Why + "\n")
	}
	if len(st.Tail) > 0 {
		fmt.Fprintf(&b, "Its last lines:\n%s\n", strings.Join(st.Tail, "\n"))
	}
	return b.String()
}

// devStateWord is the state in a session's words.
func devStateWord(st devState) string {
	switch st.State {
	case "failed":
		return fmt.Sprintf("failed (exit status %d, %s); it is not started again by itself", st.ExitCode, st.Result)
	case "external":
		if st.Held != nil {
			return fmt.Sprintf("not run by ccmux: one is running in %s (port %d). Stop it there before ccmux can start or restart one", st.Held.Name, st.Held.Port)
		}
	case "unknown":
		return "unknown (systemd did not answer; this is not \"stopped\")"
	case "stopped":
		if st.Held != nil {
			return fmt.Sprintf("stopped, and port %d is held by %s", st.Held.Port, st.Held.Name)
		}
	}
	return st.State
}

func devPortsText(ports []int) string {
	if len(ports) == 0 {
		return ""
	}
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = fmt.Sprint(p)
	}
	return " on 127.0.0.1:" + strings.Join(parts, ", :")
}

// ago says how long since a time in unix milliseconds.
func ago(at int64, now time.Time) string {
	d := now.Sub(time.UnixMilli(at))
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}
