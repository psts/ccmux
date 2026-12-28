package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/store"
)

type stubSDKCatalog struct {
	agy      bool
	opencode bool
}

func (c stubSDKCatalog) Available(sdk string) bool {
	switch store.NormalizeSDK(sdk) {
	case store.SDKClaude:
		return true
	case store.SDKAntigravity:
		return c.agy
	case store.SDKOpenCode:
		return c.opencode
	default:
		return false
	}
}

func (c stubSDKCatalog) List(context.Context) []SDKInfo {
	return []SDKInfo{
		{ID: store.SDKClaude, Name: "Claude", Available: true},
		{
			ID: store.SDKAntigravity, Name: "Antigravity", Available: c.agy, Version: "1.5.25",
			Models: []agent.AgyModelInfo{{Value: "gemini-4-neon", Name: "Gemini 4 Neon", Model: "gemini-4-neon", Efforts: []string{"low", "medium", "high"}}},
		},
		{
			ID: store.SDKOpenCode, Name: "OpenCode", Available: c.opencode, Version: "opencode v2.2.5",
			Models: []agent.AgyModelInfo{{Value: "opencode/deepseek-v4.1-flash-free", Name: "opencode/deepseek-v4.1-flash-free", Model: "opencode/deepseek-v4.1-flash-free"}},
		},
	}
}

func TestListSDKsAndSetRunnerSDK(t *testing.T) {
	srv, fr, _ := sessionsServer(t, t.TempDir())
	srv.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true})

	// GET /v1/sdks returns all three SDKs with models.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/sdks", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/sdks: %d %s", rec.Code, rec.Body.String())
	}
	var listOut struct {
		SDKs []SDKInfo `json:"sdks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listOut); err != nil || len(listOut.SDKs) != 3 || !listOut.SDKs[1].Available || !listOut.SDKs[2].Available {
		t.Fatalf("unexpected /v1/sdks: %+v err=%v", listOut, err)
	}

	// POST /v1/sessions/s1/sdk accepts antigravity.
	req := httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"antigravity","model":"gemini-4-neon"}`))
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /sdk: %d %s", rec.Code, rec.Body.String())
	}
	if len(fr.models) != 1 || fr.models[0] != "antigravity:gemini-4-neon" {
		t.Fatalf("expected SetSDK call, got %v", fr.models)
	}

	// POST /v1/sessions/s1/sdk accepts opencode.
	req = httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"opencode","model":"opencode/deepseek-v4.1-flash-free"}`))
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /sdk opencode: %d %s", rec.Code, rec.Body.String())
	}
	if len(fr.models) != 2 || fr.models[1] != "opencode:opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("expected opencode SetSDK call, got %v", fr.models)
	}

	// Unknown SDK -> 400.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"bogus"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown sdk: got %d, want 400", rec.Code)
	}

	// Unavailable Antigravity -> 409 with Antigravity message.
	srv.SetSDKCatalog(stubSDKCatalog{agy: false, opencode: false})
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"antigravity"}`)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Antigravity") {
		t.Fatalf("unavailable antigravity: got %d %s", rec.Code, rec.Body.String())
	}

	// Unavailable OpenCode -> 409 with OpenCode-specific message.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/sessions/s1/sdk", strings.NewReader(`{"sdk":"opencode"}`)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "OpenCode (opencode) is not installed on this host") {
		t.Fatalf("unavailable opencode: got %d %s", rec.Code, rec.Body.String())
	}
}
