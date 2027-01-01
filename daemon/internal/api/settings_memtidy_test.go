package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
)

type failingSettingsStore struct {
	store.Store
	failKey string
}

func (f failingSettingsStore) GetSetting(key string) (string, error) {
	if key == f.failKey {
		return "", errors.New("database is locked")
	}
	return f.Store.GetSetting(key)
}

func TestSettings_MemoryTidySDKAndModel(t *testing.T) {
	srv, _, _ := sessionsServer(t, t.TempDir())

	// 1. GET /v1/settings defaults to "" for both fields.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/settings: %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		MemoryTidySDK   *string `json:"memoryTidySdk"`
		MemoryTidyModel *string `json:"memoryTidyModel"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.MemoryTidySDK == nil || *got.MemoryTidySDK != "" || got.MemoryTidyModel == nil || *got.MemoryTidyModel != "" {
		t.Fatalf("default memory tidy settings = (%v, %v), want (\"\", \"\")", got.MemoryTidySDK, got.MemoryTidyModel)
	}

	// 2. Reject unknown SDK (400), bad model (400), and unavailable SDK (409).
	if w := callSessions(t, srv, http.MethodPut, "/v1/settings", `{"memoryTidySdk":"bogus"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown memoryTidySdk: got %d %s, want 400", w.Code, w.Body.String())
	}
	if w := callSessions(t, srv, http.MethodPut, "/v1/settings", `{"memoryTidyModel":"bad\nmodel"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad memoryTidyModel: got %d %s, want 400", w.Code, w.Body.String())
	}
	if w := callSessions(t, srv, http.MethodPut, "/v1/settings", `{"memoryTidySdk":"antigravity"}`); w.Code != http.StatusConflict {
		t.Fatalf("unavailable antigravity: got %d %s, want 409", w.Code, w.Body.String())
	}

	// 3. Available SDKs save cleanly, and empty string resets to auto/default.
	srv.SetSDKCatalog(stubSDKCatalog{agy: true, opencode: true, codex: true})
	for _, sdk := range []string{store.SDKClaude, store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex, ""} {
		body := `{"memoryTidySdk":"` + sdk + `","memoryTidyModel":"test-model"}`
		w := callSessions(t, srv, http.MethodPut, "/v1/settings", body)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT sdk=%q: got %d %s, want 200", sdk, w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if *got.MemoryTidySDK != sdk || *got.MemoryTidyModel != "test-model" {
			t.Fatalf("after PUT sdk=%q got (%q, %q)", sdk, *got.MemoryTidySDK, *got.MemoryTidyModel)
		}
	}

	// 4. Unrelated PUT leaves memoryTidySdk/memoryTidyModel intact.
	w := callSessions(t, srv, http.MethodPut, "/v1/settings", `{"memoryTidySdk":"codex","memoryTidyModel":"gpt-6-astra"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT codex: %d %s", w.Code, w.Body.String())
	}
	w = callSessions(t, srv, http.MethodPut, "/v1/settings", `{"owner":""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("unrelated PUT: %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if *got.MemoryTidySDK != store.SDKCodex || *got.MemoryTidyModel != "gpt-6-astra" {
		t.Fatalf("unrelated PUT clobbered settings: (%q, %q)", *got.MemoryTidySDK, *got.MemoryTidyModel)
	}
}

func TestSettings_MemoryTidyFailClosedOnDBError(t *testing.T) {
	for _, key := range []string{"memory_tidy_sdk", "memory_tidy_model"} {
		st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		mgr := manager.New(context.Background(), &tmux.Server{Socket: "unused"}, failingSettingsStore{Store: st, failKey: key})
		srv := NewServer(mgr)

		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/settings", nil))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "database is locked") {
			t.Fatalf("GET /v1/settings when %s fails: got %d %s, want 503", key, rec.Code, rec.Body.String())
		}
	}
}
