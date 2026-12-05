package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
)

// What the thread page does to a running session beside prompting it:
// switch its permission mode, stop a background task, run a shell command
// (runner/live.go).
// All go straight to the session's runner, like Stop.

// setRunnerMode: POST /v1/sessions/{id}/mode with {mode}. 204 when the
// runner took it; 409 in its words when it did not (a mode it does not
// offer) or the session is not running; 500 when the session's state could
// not be read; 502, logged, when the runner did not answer.
func (s *Server) setRunnerMode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Mode string `json:"mode"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	s.runnerAction(w, r, "switch modes", func(ctx context.Context, sr SessionRunner) error { return sr.SetMode(ctx, in.Mode) })
}

// stopRunnerTask: POST /v1/sessions/{id}/tasks/{task}/stop. Answers as
// setRunnerMode does.
func (s *Server) stopRunnerTask(w http.ResponseWriter, r *http.Request) {
	task := r.PathValue("task")
	s.runnerAction(w, r, "stop a task", func(ctx context.Context, sr SessionRunner) error { return sr.StopTask(ctx, task) })
}

// shellMax is the longest command the page may send: a line typed after
// "!", not a script.
const shellMax = 8 << 10

// runRunnerShell: POST /v1/sessions/{id}/shell with {command}, a person's
// "! command" on the thread page (Claude Code's bash mode). It runs in the
// session's runner, so in its folder and inside its walls, and answers
// {stdout, stderr, code}; Claude gets it with the next prompt. Errors as
// setRunnerMode's, and 400 for no command or one over 8 KiB.
func (s *Server) runRunnerShell(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Command string `json:"command"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	command := strings.TrimSpace(in.Command)
	if command == "" {
		writeError(w, http.StatusBadRequest, "no command to run")
		return
	}
	if len(command) > shellMax {
		writeError(w, http.StatusBadRequest, "the command is longer than 8 KiB")
		return
	}
	s.runnerCall(w, r, "run a shell command", runner.ShellWithin+10*time.Second, func(ctx context.Context, sr SessionRunner) (any, error) {
		return sr.RunShell(ctx, command)
	})
}

// runnerAction runs one page action on a running session's runner: 204
// when it took.
func (s *Server) runnerAction(w http.ResponseWriter, r *http.Request, what string, act func(context.Context, SessionRunner) error) {
	s.runnerCall(w, r, what, runnerActionWithin, func(ctx context.Context, sr SessionRunner) (any, error) {
		return nil, act(ctx, sr)
	})
}

// runnerCall runs one call on a running session's runner, within the time
// given, and answers what it returned (204 for nil).
func (s *Server) runnerCall(w http.ResponseWriter, r *http.Request, what string, within time.Duration, act func(context.Context, SessionRunner) (any, error)) {
	if !s.doorsReady(w) {
		return
	}
	sess, state := s.sessionState(r.PathValue("id"))
	if sess == nil {
		writeRunnerError(w, store.ErrNoSession)
		return
	}
	if state == stateUnknown {
		// Already logged by sessionState or stateOf. Not "not running": that
		// would tell the person something nobody knows.
		writeError(w, http.StatusInternalServerError, "the session's state could not be read, so it was not asked to "+what+"; try again")
		return
	}
	if state != store.SessionRunning {
		writeError(w, http.StatusConflict, "the session is not running, so there is nothing to "+what+" in")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), within)
	defer cancel()
	out, err := act(ctx, s.doors.Dial(sess.ID))
	switch {
	case errors.Is(err, runner.ErrRunnerSaidNo):
		writeError(w, http.StatusConflict, strings.TrimPrefix(err.Error(), runner.ErrRunnerSaidNo.Error()+": "))
	case err != nil:
		log.Printf("sessions: %s on %s: the runner did not take it: %v", what, sess.ID, err)
		writeError(w, http.StatusBadGateway, "the session's runner did not take it: "+err.Error())
	case out == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, http.StatusOK, out)
	}
}
