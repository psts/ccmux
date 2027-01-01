package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/llmproxy"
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

// errCodexUnavailable is returned when Codex is not installed on this host.
var errCodexUnavailable = errors.New("Codex (codex-acp) is not installed on this host")

func sdkUnavailableErr(sdk string) error {
	switch store.NormalizeSDK(sdk) {
	case store.SDKOpenCode:
		return errOpenCodeUnavailable
	case store.SDKCodex:
		return errCodexUnavailable
	default:
		return errAgyUnavailable
	}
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
		{ID: store.SDKCodex, Name: "Codex", Available: false},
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

func (s *Server) sdkAndAccountTaken(w http.ResponseWriter, sdk, account string) bool {
	return s.sdkTaken(w, sdk) && s.llmAccountTaken(w, sdk, account)
}

func (s *Server) llmAccountTaken(w http.ResponseWriter, sdk, account string) bool {
	if account == "" {
		return true
	}
	norm := store.NormalizeSDK(sdk)
	if !store.SupportsLLMAccount(norm) {
		writeError(w, http.StatusBadRequest, "llmAccount is not supported for Antigravity sessions")
		return false
	}
	if s.llm == nil {
		writeError(w, http.StatusBadRequest, "llm proxy is not available on this daemon")
		return false
	}
	acct, ok, err := s.llm.AccountByName(account)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown llmAccount: "+account)
		return false
	}
	if msg := accountSDKProblem(norm, acct); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return false
	}
	return true
}

func accountSDKProblem(sdk string, acct llmproxy.RedactedAccount) string {
	switch sdk {
	case store.SDKClaude:
		if !llmproxy.KindAllowed(nil, acct.Kind) {
			return "llmAccount " + acct.Name + " has kind " + acct.Kind + ", which cannot serve Claude sessions"
		}
	case store.SDKOpenCode:
		return keyedAccountProblem(acct, "OpenCode", "openai", "anthropic", "claude")
	case store.SDKCodex:
		return keyedAccountProblem(acct, "Codex", "openai")
	}
	return ""
}

func keyedAccountProblem(acct llmproxy.RedactedAccount, label string, kinds ...string) string {
	if !acct.APIKeySet {
		return "llmAccount " + acct.Name + " holds no API key; " + label + " custom accounts require a keyed account"
	}
	if !slices.Contains(kinds, acct.Kind) {
		return "llmAccount " + acct.Name + " has kind " + acct.Kind + ", which cannot serve " + label + " sessions"
	}
	return ""
}

func (s *Server) syncSessionPaneRoute(paneID, account string) error {
	if s.llm == nil || paneID == "" {
		return nil
	}
	return s.llm.SetPaneRoute(paneID, account)
}

// setRunnerAccount: POST /v1/sessions/{id}/account with {account, model?}.
// Pins a Claude, OpenCode, or Codex session to a configured LLM account (or ""
// to clear the pin) and records its model; takes effect on the next restart.
func (s *Server) setRunnerAccount(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	var in struct{ Account, Model string }
	if !decodeJSON(w, r, &in) {
		return
	}
	in.Account = strings.TrimSpace(in.Account)
	in.Model = strings.TrimSpace(in.Model)
	id := r.PathValue("id")
	if _, ok := s.accountTargetSession(w, id, in.Account); !ok {
		return
	}
	if err := s.runners.SetAccount(id, in.Account, in.Model); err != nil {
		writeRunnerError(w, err)
		return
	}
	s.threadLeadChanged(id)
	writeJSON(w, http.StatusOK, map[string]any{
		"account": in.Account,
		"model":   in.Model,
		"applies": "on the next restart",
		"restart": "/v1/sessions/" + id + "/restart",
	})
}

func (s *Server) accountTargetSession(w http.ResponseWriter, id, account string) (*store.RunnerSession, bool) {
	sess, err := s.runnerRows.RunnerSession(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the session could not be read, so its account was not set; try again")
		return nil, false
	}
	if sess == nil {
		writeRunnerError(w, store.ErrNoSession)
		return nil, false
	}
	if sess.Kind == store.SessionAgent {
		writeError(w, http.StatusConflict, "an agent runs on the LLM account its base uses")
		return nil, false
	}
	if !s.llmAccountTaken(w, sess.SDKName(), account) {
		return nil, false
	}
	return sess, true
}
