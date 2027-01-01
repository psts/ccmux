package api

import (
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/store"
)

// An effort is saved on the row for every later start, and a running
// session's runner takes it at once; one whose runner does not take it
// (a runner from before the route) gets it at its next start.
func TestAnEffortIsSavedAndReachesARunningSession(t *testing.T) {
	r := newStreamRig(t)
	w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/effort", `{"effort":"xhigh"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"now"`) {
		t.Fatalf("running: %d %s", w.Code, w.Body)
	}
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/effort", `{"effort":""}`); w.Code != http.StatusOK {
		t.Fatalf("back to the model's own: %d %s", w.Code, w.Body)
	}
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/effort", `{"effort":"huge"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("only a listed effort is taken: %d", w.Code)
	}
	r.proc.mu.Lock()
	r.proc.down = true
	r.proc.mu.Unlock()
	w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/effort", `{"effort":"low"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "on the next restart") {
		t.Fatalf("a runner that did not take it: saved for the next start: %d %s", w.Code, w.Body)
	}
	r.sup.set(store.SessionAsleep)
	w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/effort", `{"effort":"max"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "when it next starts") {
		t.Fatalf("asleep: saved for its next start: %d %s", w.Code, w.Body)
	}
	if !slices.Equal(r.sup.efforts, []string{"xhigh", "", "low", "max"}) {
		t.Fatalf("saved: %q", r.sup.efforts)
	}
	if !slices.Equal(r.proc.did, []string{"effort xhigh", "effort "}) {
		t.Fatalf("what the runner was asked: %v", r.proc.did)
	}
}

func TestAnAgentsEffortIsItsBases(t *testing.T) {
	r := newStreamRig(t)
	r.rows.setKind(store.SessionAgent)
	if w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/effort", `{"effort":"high"}`); w.Code != http.StatusConflict {
		t.Fatalf("an agent: %d %s", w.Code, w.Body)
	}
	if len(r.sup.efforts) != 0 {
		t.Fatalf("saved for an agent: %q", r.sup.efforts)
	}
}

func TestModelHotswapsOnRunningSessionAndDefersWhenUnsafe(t *testing.T) {
	r := newStreamRig(t)
	r.sup.runningTarget = map[string][2]string{"s1": {store.SDKClaude, ""}}

	// 1. Live Claude session on matching default account hotswaps immediately.
	w := callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"haiku"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"now"`) {
		t.Fatalf("live hotswap: %d %s", w.Code, w.Body)
	}

	// 2. Runner refusal falls back cleanly to next restart.
	w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"refuse-me"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
		t.Fatalf("refused model: %d %s", w.Code, w.Body)
	}

	// 3. Pending SDK or account mismatch, missing spec, or unreadable spec never dials runner.
	r.sup.runningTarget["s1"] = [2]string{store.SDKAntigravity, ""}
	if w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"sonnet"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
		t.Fatalf("sdk mismatch: %d %s", w.Code, w.Body)
	}
	r.sup.runningTarget["s1"] = [2]string{store.SDKClaude, "openrouter"}
	if w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"sonnet"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
		t.Fatalf("account mismatch: %d %s", w.Code, w.Body)
	}
	delete(r.sup.runningTarget, "s1")
	if w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"sonnet"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
		t.Fatalf("missing spec: %d %s", w.Code, w.Body)
	}
	r.sup.targetErr = errors.New("corrupt spec")
	if w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"sonnet"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
		t.Fatalf("unreadable spec: %d %s", w.Code, w.Body)
	}
	r.sup.targetErr = nil

	// 4. Third-party, missing, and nil-llm Claude accounts defer to restart.
	r.rows.setTarget(store.SDKClaude, "openrouter")
	r.sup.runningTarget["s1"] = [2]string{store.SDKClaude, "openrouter"}
	if w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"z-ai/glm-latest:free"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
		t.Fatalf("nil llm service: %d %s", w.Code, w.Body)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	llm := llmproxy.New(st)
	accs := []llmproxy.Account{
		{Name: "openrouter", Kind: "openai", BaseURL: "https://openrouter.ai/api", APIKey: "sk-or", ManualOnly: true},
		{Name: "zai", Kind: "anthropic", BaseURL: "https://api.z.ai/api/anthropic", APIKey: "sk-zai", ManualOnly: true},
		{Name: "claude-work", Kind: "claude", APIKey: "sk-ant-oat01-work"},
	}
	if err := llm.Apply(&accs, nil); err != nil {
		t.Fatal(err)
	}
	r.srv.llm = llm
	for _, tc := range []struct{ acct, model string }{
		{"openrouter", "z-ai/glm-latest:free"},
		{"zai", "glm-5"},
		{"deleted-acct", "opus"},
	} {
		r.rows.setTarget(store.SDKClaude, tc.acct)
		r.sup.runningTarget["s1"] = [2]string{store.SDKClaude, tc.acct}
		if w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"`+tc.model+`"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
			t.Fatalf("account %s: %d %s", tc.acct, w.Code, w.Body)
		}
	}

	// 5. First-party Claude account and OpenCode on matching specs hotswap live.
	r.rows.setTarget(store.SDKClaude, "claude-work")
	r.sup.runningTarget["s1"] = [2]string{store.SDKClaude, "claude-work"}
	w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"opus"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"now"`) {
		t.Fatalf("first-party account: %d %s", w.Code, w.Body)
	}
	r.rows.setTarget(store.SDKOpenCode, "")
	r.sup.runningTarget["s1"] = [2]string{store.SDKOpenCode, ""}
	w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"opencode/deepseek-v4.1-flash-free"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"now"`) {
		t.Fatalf("opencode live hotswap: %d %s", w.Code, w.Body)
	}

	// 5b. Pinned OpenCode and Codex sessions defer model changes to the next restart.
	for _, tc := range []struct{ sdk, acct, model string }{
		{store.SDKOpenCode, "openrouter", "deepseek/deepseek-chat"},
		{store.SDKCodex, "openrouter", "deepseek/deepseek-r1"},
	} {
		r.rows.setTarget(tc.sdk, tc.acct)
		r.sup.runningTarget["s1"] = [2]string{tc.sdk, tc.acct}
		if w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"`+tc.model+`"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
			t.Fatalf("pinned %s (%s): %d %s", tc.sdk, tc.acct, w.Code, w.Body)
		}
	}

	// 6. Asleep session defers to restart without dialing runner; DB read error fails closed with 500.
	r.sup.set(store.SessionAsleep)
	w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"sonnet"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"on the next restart"`) {
		t.Fatalf("asleep: %d %s", w.Code, w.Body)
	}
	beforeModels := len(r.sup.models)
	r.rows.setRowErr(errors.New("database is locked"))
	if w = callSessions(t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"opus"}`); w.Code != http.StatusInternalServerError || len(r.sup.models) != beforeModels {
		t.Fatalf("db read error must fail 500 without saving: %d %s", w.Code, w.Body)
	}

	if !slices.Equal(r.proc.did, []string{"model haiku", "model opus", "model opencode/deepseek-v4.1-flash-free"}) {
		t.Fatalf("what reached the runner: %v", r.proc.did)
	}
}

// postModel sets s1's model and fails the test unless the answer says it
// applies as wanted.
func (r *streamRig) postModel(model, applies string) {
	r.t.Helper()
	w := callSessions(r.t, r.srv, "POST", "/v1/sessions/s1/model", `{"model":"`+model+`"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"applies":"`+applies+`"`) {
		r.t.Fatalf("model %s, want applies %q: %d %s", model, applies, w.Code, w.Body)
	}
}

// Whether an account is third-party is not guessed when the account list
// cannot be read: the model is saved and waits for a restart.
func TestAnUnreadableAccountListDefersTheModelToARestart(t *testing.T) {
	r := newStreamRig(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	llm := llmproxy.New(st)
	accs := []llmproxy.Account{{Name: "claude-work", Kind: "claude", APIKey: "sk-ant-oat01-work"}}
	if err := llm.Apply(&accs, nil); err != nil {
		t.Fatal(err)
	}
	r.srv.llm = llm
	r.rows.setTarget(store.SDKClaude, "claude-work")
	r.sup.runningTarget = map[string][2]string{"s1": {store.SDKClaude, "claude-work"}}

	// With a readable list the same session takes the model live.
	r.postModel("opus", "now")

	if err := st.SetSetting("llm_accounts", "{not json"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := llm.AccountByName("claude-work"); err == nil {
		t.Fatal("the corrupt account list was read without an error")
	}
	r.postModel("sonnet", "on the next restart")
	if !slices.Contains(r.sup.models, "sonnet") {
		t.Fatalf("not saved for the next start: %q", r.sup.models)
	}
	if !slices.Equal(r.proc.did, []string{"model opus"}) {
		t.Fatalf("what reached the runner: %v", r.proc.did)
	}
}
