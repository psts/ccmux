package api

import (
	"context"
	"errors"
	"net/http"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/store"
)

// SDKInfo describes one runner SDK available on this host for GET /v1/sdks.
type SDKInfo struct {
	ID        string               `json:"id"`
	Name      string               `json:"name"`
	Available bool                 `json:"available"`
	Version   string               `json:"version,omitempty"`
	Models    []agent.AgyModelInfo `json:"models,omitempty"`
}

// SDKCatalog reports which runner SDKs are available on this host and what
// models non-Claude SDKs offer (before a session's runner has started).
type SDKCatalog interface {
	List(ctx context.Context) []SDKInfo
	Available(sdk string) bool
}

// SetSDKCatalog wires host SDK availability for /v1/sdks and SDK validation.
func (s *Server) SetSDKCatalog(c SDKCatalog) { s.sdks = c }

// errAgyUnavailable covers both reasons sdkAvailable says no to Antigravity.
var errAgyUnavailable = errors.New("Antigravity (agy) is not installed on this host, or not signed in: run `agy login` there")

// errOpenCodeUnavailable is returned when OpenCode is not installed on this host.
var errOpenCodeUnavailable = errors.New("OpenCode (opencode) is not installed on this host")

func sdkUnavailableErr(sdk string) error {
	if store.NormalizeSDK(sdk) == store.SDKOpenCode {
		return errOpenCodeUnavailable
	}
	return errAgyUnavailable
}

func (s *Server) sdkAvailable(sdk string) bool {
	if store.NormalizeSDK(sdk) == store.SDKClaude {
		return true
	}
	return s.sdks != nil && s.sdks.Available(sdk)
}

func (s *Server) sdkTaken(w http.ResponseWriter, sdk string) bool {
	if !store.ValidSDK(sdk) {
		writeError(w, http.StatusBadRequest, "unknown sdk: "+sdk)
		return false
	}
	if !s.sdkAvailable(sdk) {
		writeError(w, http.StatusConflict, sdkUnavailableErr(sdk).Error())
		return false
	}
	return true
}

// listSDKs: GET /v1/sdks lists the runner SDKs supported on this host.
func (s *Server) listSDKs(w http.ResponseWriter, r *http.Request) {
	if s.sdks != nil {
		writeJSON(w, http.StatusOK, map[string]any{"sdks": s.sdks.List(r.Context())})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sdks": []SDKInfo{
		{ID: store.SDKClaude, Name: "Claude", Available: true},
		{ID: store.SDKAntigravity, Name: "Antigravity", Available: false},
		{ID: store.SDKOpenCode, Name: "OpenCode", Available: false},
	}})
}

// setRunnerSDK: POST /v1/sessions/{id}/sdk with {sdk, model?}. Like model and
// advisor, it applies at the next restart (which rotates onto a new
// conversation and keeps the previous SDK's conversation above a divider).
func (s *Server) setRunnerSDK(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	var in struct{ SDK, Model string }
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.SDK == "" {
		writeError(w, http.StatusBadRequest, "no sdk named")
		return
	}
	if !s.sdkTaken(w, in.SDK) {
		return
	}
	id := r.PathValue("id")
	sess, err := s.runnerRows.RunnerSession(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the session could not be read, so its sdk was not set; try again")
		return
	}
	if sess != nil && sess.Kind == store.SessionAgent {
		writeError(w, http.StatusConflict, "an agent runs on the SDK its base names")
		return
	}
	if err := s.runners.SetSDK(id, in.SDK, in.Model); err != nil {
		writeRunnerError(w, err)
		return
	}
	s.threadLeadChanged(id)
	writeJSON(w, http.StatusOK, map[string]any{
		"sdk":        store.NormalizeSDK(in.SDK),
		"model":      in.Model,
		"applies":    "on the next restart",
		"cleanStart": true,
		"restart":    "/v1/sessions/" + id + "/restart",
	})
}
