package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// askDaemonFor answers each request with the next of these; the last one
// stands for the rest. "" is a connection that is cut.
func askDaemonFor(t *testing.T, answers ...string) (door *keyDoor, asked *atomic.Int32) {
	t.Helper()
	asked = new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(asked.Add(1))
		var in struct {
			Argv [][]byte
			Wait int64
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Argv) != 2 || (in.Wait > 0) != (n > 1) {
			t.Errorf("request %d: %+v, %v", n, in, err)
		}
		code, body, _ := strings.Cut(answers[min(n, len(answers))-1], " ")
		switch code {
		case "":
			panic(http.ErrAbortHandler)
		case "403":
			w.WriteHeader(403)
		case "503":
			w.WriteHeader(503)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &keyDoor{url: srv.URL, token: "t", client: srv.Client()}, asked
}

const (
	waits = `200 {"waiting":7}`
	given = `200 {"values":{"A":"` + withKeysValue + `"}}`
)

func TestWithKeysWaitsForAPersonThroughARestart(t *testing.T) {
	door, asked := askDaemonFor(t, waits, waits, "", `503 {"error":"starting"}`, "502 <html>", waits, given)
	var said strings.Builder
	got, err := door.valuesOnceAllowed([]string{"A"}, []string{"run", "it"}, keyWait{total: 20 * time.Second, hold: time.Second, retry: time.Millisecond}, &said)
	if err != nil || len(got) != 1 || string(got[0].Value) != withKeysValue || asked.Load() != 7 {
		t.Fatalf("%d values, %v after %d requests", len(got), err, asked.Load())
	}
	if said.String() != "ccmuxd with-keys: waiting up to 20 seconds for a person to allow this in ccmux.\n" {
		t.Errorf("said %q", said.String())
	}
}

func TestWithKeysEndsWithANoOrWhenItsTimeIsUp(t *testing.T) {
	short := keyWait{total: 50 * time.Millisecond, hold: 10 * time.Millisecond, retry: time.Millisecond}
	for name, c := range map[string]struct {
		answers []string
		says    string
		not     string
	}{
		"a no":                        {[]string{waits, `403 {"error":"a person denied this. Do not try again unless the person says so"}`}, "Do not try again unless the person says so", "still waiting"},
		"no answer":                   {[]string{waits}, "still waiting for a person, so the command was not run. Run the same command again", "gave no answer"},
		"no answer after a restart":   {[]string{waits, `503 {"error":"starting"}`, waits}, "still waiting for a person", "starting"},
		"the daemon stays away":       {[]string{waits, ""}, "could not be reached", "still waiting"},
		"the daemon keeps failing":    {[]string{waits, `503 {"error":"disk I/O error"}`}, "disk I/O error. Run the same command again", "still waiting"},
		"no daemon to begin with":     {[]string{""}, "could not be reached", "a person"},
		"a daemon that cannot answer": {[]string{`503 {"error":"try again"}`}, "try again", "a person"},
	} {
		door, _ := askDaemonFor(t, c.answers...)
		got, err := door.valuesOnceAllowed([]string{"A"}, []string{"run", "it"}, short, &strings.Builder{})
		if len(got) != 0 || err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), c.not) {
			t.Errorf("%s: %d values, %v", name, len(got), err)
		}
	}
}

// Claude Code's shell stops a command after two minutes.
func TestWithKeysGivesUpBeforeClaudesShellDoes(t *testing.T) {
	if most := waitForPerson.total + askTimeout; most >= 2*time.Minute {
		t.Errorf("a run may wait %s", most)
	}
}

func TestAnOversizedCommandIsSentAsItsStart(t *testing.T) {
	in := keyRequest([]string{"A"}, []string{"x", strings.Repeat("y", maxSentCommand)})
	if _, whole := in["argv"]; whole || len(in["command"].(string)) != maxSentCommand {
		t.Error("a command cut short must not pass for the whole one")
	}
}
