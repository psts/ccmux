package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/tmux"
)

func readTaskCap(t *testing.T, s *Server) int {
	t.Helper()
	rec := httptest.NewRecorder()
	s.getSettings(rec, httptest.NewRequest("GET", "/v1/settings", nil))
	var got struct {
		Cap *int `json:"taskSlotsTotal"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Cap == nil {
		t.Fatalf("settings carry no taskSlotsTotal: %v %s", err, rec.Body)
	}
	return *got.Cap
}

func putTaskCap(s *Server, body string) int {
	rec := httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest("PUT", "/v1/settings", strings.NewReader(body)))
	return rec.Code
}

// The cap across windows starts at none (0), saves, reads back where the
// runner reads it, refuses numbers off the picker without storing them, and
// a PUT without the field leaves it alone.
func TestSettings_TaskSlotsTotal(t *testing.T) {
	s := settingsServer(t)
	if got := readTaskCap(t, s); got != 0 {
		t.Fatalf("fresh daemon caps at %d, want 0 (none)", got)
	}
	if code := putTaskCap(s, `{"taskSlotsTotal":2}`); code != 200 {
		t.Fatalf("put = %d", code)
	}
	if got, err := s.mgr.TaskSlotsTotal(); got != 2 || err != nil || readTaskCap(t, s) != 2 {
		t.Fatalf("after put: runner reads %d %v, settings %d; want 2", got, err, readTaskCap(t, s))
	}
	for _, body := range []string{`{"taskSlotsTotal":-1}`, `{"taskSlotsTotal":7}`} {
		if code := putTaskCap(s, body); code != 400 {
			t.Fatalf("%s = %d, want 400", body, code)
		}
	}
	if code := putTaskCap(s, `{"owner":""}`); code != 200 || readTaskCap(t, s) != 2 {
		t.Fatalf("an unrelated put changed the cap to %d", readTaskCap(t, s))
	}
	if code := putTaskCap(s, `{"taskSlotsTotal":0}`); code != 200 || readTaskCap(t, s) != 0 {
		t.Fatalf("clearing the cap left %d", readTaskCap(t, s))
	}
}

// brokenTaskCap is a store whose cap across windows cannot be read; every
// other setting reads as it is.
type brokenTaskCap struct{ store.Store }

func (b brokenTaskCap) GetSetting(key string) (string, error) {
	if key == "task_slots_total" {
		return "", errors.New("database is locked")
	}
	return b.Store.GetSetting(key)
}

// A cap that cannot be read, or that holds no number, is an error all the
// way out: the runner then starts nothing new, and the Settings page gets
// no number at all. A 0 guessed from a failed read would be "no cap" to
// the runner and "No limit" on the page, and saving the page would write
// it. Other settings are not touched by it.
func TestSettings_AnUnreadableTaskCapIsAnError(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	serverOn := func(s store.Store) *Server {
		mgr := manager.New(context.Background(), &tmux.Server{Socket: "unused"}, s)
		mgr.Harnesses = harness.New(st)
		return &Server{mgr: mgr}
	}
	get := func(s *Server) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.getSettings(rec, httptest.NewRequest("GET", "/v1/settings", nil))
		return rec
	}

	broken := serverOn(brokenTaskCap{Store: st})
	if n, err := broken.mgr.TaskSlotsTotal(); err == nil {
		t.Fatalf("an unreadable cap read as %d with no error", n)
	}
	if rec := get(broken); rec.Code != 503 || strings.Contains(rec.Body.String(), "taskSlotsTotal") {
		t.Fatalf("settings with an unreadable cap = %d %s, want 503 and no number", rec.Code, rec.Body)
	}

	if err := st.SetSetting("task_slots_total", "lots"); err != nil {
		t.Fatal(err)
	}
	garbled := serverOn(st)
	if n, err := garbled.mgr.TaskSlotsTotal(); err == nil || !strings.Contains(err.Error(), "lots") {
		t.Fatalf("a cap that is no number read as %d %v, want an error naming it", n, err)
	}
	if rec := get(garbled); rec.Code != 503 {
		t.Fatalf("settings with a cap that is no number = %d, want 503", rec.Code)
	}

	// A readable cap on the same store serves as before.
	if err := st.SetSetting("task_slots_total", "3"); err != nil {
		t.Fatal(err)
	}
	if got := readTaskCap(t, serverOn(st)); got != 3 {
		t.Fatalf("a readable cap = %d, want 3", got)
	}
}

func readTaskSDK(t *testing.T, s *Server) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.getSettings(rec, httptest.NewRequest("GET", "/v1/settings", nil))
	var got struct {
		SDK *string `json:"taskBuilderSdk"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.SDK == nil {
		t.Fatalf("settings carry no taskBuilderSdk: %v %s", err, rec.Body)
	}
	return *got.SDK
}

func TestSettings_TaskBuilderSDK(t *testing.T) {
	s := settingsServer(t)
	if got := readTaskSDK(t, s); got != store.BuilderFiler {
		t.Fatalf("fresh daemon builder mode = %q, want filer", got)
	}
	if code := putTaskCap(s, `{"taskBuilderSdk":"antigravity"}`); code != 409 {
		t.Fatalf("antigravity without host catalog = %d, want 409", code)
	}
	s.SetSDKCatalog(stubSDKCatalog{agy: true})
	if code := putTaskCap(s, `{"taskBuilderSdk":"antigravity"}`); code != 200 {
		t.Fatalf("put antigravity = %d", code)
	}
	if got, err := s.mgr.TaskBuilderSDK(); got != store.SDKAntigravity || err != nil || readTaskSDK(t, s) != store.SDKAntigravity {
		t.Fatalf("after put: runner=%q %v settings=%q", got, err, readTaskSDK(t, s))
	}
	if code := putTaskCap(s, `{"taskBuilderSdk":"bogus"}`); code != 400 {
		t.Fatalf("unknown sdk = %d, want 400", code)
	}
	if code := putTaskCap(s, `{"owner":""}`); code != 200 || readTaskSDK(t, s) != store.SDKAntigravity {
		t.Fatalf("unrelated put changed taskBuilderSdk to %q", readTaskSDK(t, s))
	}
	if code := putTaskCap(s, `{"taskBuilderSdk":"claude"}`); code != 200 || readTaskSDK(t, s) != store.SDKClaude {
		t.Fatalf("put back to claude left %q", readTaskSDK(t, s))
	}
	if code := putTaskCap(s, `{"taskBuilderSdk":"filer"}`); code != 200 || readTaskSDK(t, s) != store.BuilderFiler {
		t.Fatalf("put filer left %q", readTaskSDK(t, s))
	}
	if got, err := s.mgr.TaskBuilderSDK(); got != store.BuilderFiler || err != nil {
		t.Fatalf("runner reads filer as %q %v", got, err)
	}
}

// Same as the filer is offered on a host without Antigravity: it needs no
// SDK of the host's own.
func TestSettings_TaskBuilderFilerNeedsNoAntigravity(t *testing.T) {
	s := settingsServer(t)
	if code := putTaskCap(s, `{"taskBuilderSdk":"claude"}`); code != 200 {
		t.Fatalf("put claude = %d", code)
	}
	if code := putTaskCap(s, `{"taskBuilderSdk":"filer"}`); code != 200 || readTaskSDK(t, s) != store.BuilderFiler {
		t.Fatalf("put filer without antigravity = %d, left %q", code, readTaskSDK(t, s))
	}
	if code := putTaskCap(s, `{"taskBuilderSdk":"Filer"}`); code != 400 {
		t.Fatalf("misspelled mode = %d, want 400", code)
	}
}

type brokenTaskSDK struct{ store.Store }

func (b brokenTaskSDK) GetSetting(key string) (string, error) {
	if key == "task_builder_mode" {
		return "", errors.New("database is locked")
	}
	return b.Store.GetSetting(key)
}

func TestSettings_AnUnreadableTaskBuilderSDKIsAnError(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	serverOn := func(s store.Store) *Server {
		mgr := manager.New(context.Background(), &tmux.Server{Socket: "unused"}, s)
		mgr.Harnesses = harness.New(st)
		return &Server{mgr: mgr}
	}
	get := func(s *Server) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.getSettings(rec, httptest.NewRequest("GET", "/v1/settings", nil))
		return rec
	}

	broken := serverOn(brokenTaskSDK{Store: st})
	if sdk, err := broken.mgr.TaskBuilderSDK(); err == nil {
		t.Fatalf("unreadable builder sdk read as %q with no error", sdk)
	}
	if rec := get(broken); rec.Code != 503 || strings.Contains(rec.Body.String(), "taskBuilderSdk") {
		t.Fatalf("settings with unreadable builder sdk = %d %s, want 503 and no sdk", rec.Code, rec.Body)
	}

	if err := st.SetSetting("task_builder_mode", "bogus"); err != nil {
		t.Fatal(err)
	}
	garbled := serverOn(st)
	if sdk, err := garbled.mgr.TaskBuilderSDK(); err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("garbled builder sdk read as %q %v, want error naming it", sdk, err)
	}
	if rec := get(garbled); rec.Code != 503 {
		t.Fatalf("settings with garbled builder sdk = %d, want 503", rec.Code)
	}
}

func readTaskModels(t *testing.T, s *Server) map[string]store.BuilderModels {
	t.Helper()
	rec := httptest.NewRecorder()
	s.getSettings(rec, httptest.NewRequest("GET", "/v1/settings", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /v1/settings = %d %s", rec.Code, rec.Body)
	}
	var got struct {
		Models map[string]store.BuilderModels `json:"taskBuilderModels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Models == nil {
		t.Fatalf("settings carry no taskBuilderModels: %v %s", err, rec.Body)
	}
	return got.Models
}

func TestSettings_TaskBuilderSDKOpenCodeAndCodex(t *testing.T) {
	s := settingsServer(t)
	for _, sdk := range []string{store.SDKOpenCode, store.SDKCodex} {
		if code := putTaskCap(s, `{"taskBuilderSdk":"`+sdk+`"}`); code != 409 {
			t.Fatalf("%s without host catalog = %d, want 409", sdk, code)
		}
	}
	s.SetSDKCatalog(stubSDKCatalog{opencode: true, codex: true})
	for _, sdk := range []string{store.SDKOpenCode, store.SDKCodex} {
		if code := putTaskCap(s, `{"taskBuilderSdk":"`+sdk+`"}`); code != 200 || readTaskSDK(t, s) != sdk {
			t.Fatalf("put %s = %d, read %q", sdk, code, readTaskSDK(t, s))
		}
	}
}

func TestSettings_TaskBuilderModels(t *testing.T) {
	s := settingsServer(t)
	if got := readTaskModels(t, s); len(got) != 0 {
		t.Fatalf("fresh daemon taskBuilderModels = %+v, want empty", got)
	}
	body := `{"taskBuilderModels":{"opencode":{"normal":" openai/gpt-5 ","hard":"openai/o3"},"codex":{"normal":"  ","hard":""}}}`
	if code := putTaskCap(s, body); code != 200 {
		t.Fatalf("put taskBuilderModels = %d", code)
	}
	got := readTaskModels(t, s)
	if len(got) != 1 || got[store.SDKOpenCode] != (store.BuilderModels{Normal: "openai/gpt-5", Hard: "openai/o3"}) {
		t.Fatalf("saved taskBuilderModels = %+v", got)
	}
	if code := putTaskCap(s, `{"owner":""}`); code != 200 || len(readTaskModels(t, s)) != 1 {
		t.Fatalf("unrelated put changed taskBuilderModels: %+v", readTaskModels(t, s))
	}
	for _, bad := range []string{`{"taskBuilderModels":{"bogus":{"normal":"x"}}}`, `{"taskBuilderModels":{"":{"normal":"x"}}}`} {
		if code := putTaskCap(s, bad); code != 400 {
			t.Fatalf("%s = %d, want 400", bad, code)
		}
	}
	if code := putTaskCap(s, `{"taskBuilderModels":{}}`); code != 200 || len(readTaskModels(t, s)) != 0 {
		t.Fatalf("clearing taskBuilderModels = %d, got %+v", code, readTaskModels(t, s))
	}
}

type brokenTaskModels struct{ store.Store }

func (b brokenTaskModels) GetSetting(key string) (string, error) {
	if key == "task_builder_models" {
		return "", errors.New("database is locked")
	}
	return b.Store.GetSetting(key)
}

func TestSettings_AnUnreadableTaskBuilderModelsIsAnError(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	serverOn := func(s store.Store) *Server {
		mgr := manager.New(context.Background(), &tmux.Server{Socket: "unused"}, s)
		mgr.Harnesses = harness.New(st)
		return &Server{mgr: mgr}
	}
	get := func(s *Server) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.getSettings(rec, httptest.NewRequest("GET", "/v1/settings", nil))
		return rec
	}

	broken := serverOn(brokenTaskModels{Store: st})
	if m, err := broken.mgr.TaskBuilderModels(); err == nil {
		t.Fatalf("unreadable builder models read as %+v with no error", m)
	}
	if rec := get(broken); rec.Code != 503 || strings.Contains(rec.Body.String(), "taskBuilderModels") {
		t.Fatalf("settings with unreadable builder models = %d %s, want 503", rec.Code, rec.Body)
	}

	if err := st.SetSetting("task_builder_models", "{not-json"); err != nil {
		t.Fatal(err)
	}
	garbled := serverOn(st)
	if m, err := garbled.mgr.TaskBuilderModels(); err == nil {
		t.Fatalf("garbled builder models read as %+v with no error", m)
	}
	if rec := get(garbled); rec.Code != 503 {
		t.Fatalf("settings with garbled builder models = %d, want 503", rec.Code)
	}
}
