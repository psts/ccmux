package llmproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// Complete asks the small model with the account's own token and returns
// the answer's text; a refusal names the account and the status.
func TestComplete_AsksWithTheAccountAndReturnsTheText(t *testing.T) {
	var auth, beta string
	var body map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		beta = r.Header.Get("anthropic-beta")
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte(`{"content":[{"type":"text","text":" API, database, auth \n"}]}`))
	}))
	defer up.Close()
	s := checkService(t, up.URL)
	got, err := s.Complete(context.Background(), "what does it own?", 60)
	if err != nil || got != "API, database, auth" {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	if auth != "Bearer sk-ant-oat01-x" || beta != "oauth-2025-04-20" || body["model"] != probeModel || body["max_tokens"].(float64) != 60 {
		t.Fatalf("request: auth %q beta %q body %v", auth, beta, body)
	}

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":{"message":"not allowed"}}`))
	}))
	defer down.Close()
	if _, err := checkService(t, down.URL).Complete(context.Background(), "x", 10); err == nil ||
		!strings.Contains(err.Error(), "max") || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a refusal must name the account and status: %v", err)
	}
	if _, err := New(fakeStore{}).Complete(context.Background(), "x", 10); err == nil ||
		!strings.Contains(err.Error(), "no keyed llm account (claude, anthropic or openai) to ask with") {
		t.Fatalf("no account must return clear error: %v", err)
	}
}

// A refused first subscription moves on to the next claude account before
// falling back to other kinds, and keyless accounts are never asked.
func TestComplete_MovesOnToTheNextAccount(t *testing.T) {
	asked := map[string]int{}
	serve := func(name string, status int, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked[name]++
			w.WriteHeader(status)
			w.Write([]byte(body))
		}))
	}
	limited := serve("limited", http.StatusTooManyRequests, `{"error":{"message":"rate limited"}}`)
	defer limited.Close()
	open := serve("open", http.StatusOK, `{"content":[{"type":"text","text":"billing jobs"}]}`)
	defer open.Close()
	other := serve("other", http.StatusOK, `{"choices":[{"message":{"content":"wrong"}}]}`)
	defer other.Close()

	s := New(fakeStore{})
	accs := []Account{
		{Name: "router", Kind: "openai", BaseURL: other.URL, APIKey: "k"},
		{Name: "nokey", Kind: "claude", BaseURL: other.URL},
		{Name: "limited", Kind: "claude", BaseURL: limited.URL, APIKey: "t1"},
		{Name: "open", Kind: "claude", BaseURL: open.URL, APIKey: "t2"},
	}
	route := "limited"
	if err := s.Apply(&accs, &route); err != nil {
		t.Fatal(err)
	}
	got, err := s.Complete(context.Background(), "x", 10)
	if err != nil || got != "billing jobs" {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	if asked["limited"] != 1 || asked["open"] != 1 || asked["other"] != 0 {
		t.Fatalf("asked %v: claude accounts tried first; keyless and lower-priority skipped", asked)
	}
}

func TestComplete_PriorityOrder(t *testing.T) {
	var order []string
	fail := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			order = append(order, name)
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"message":"busy"}}`))
		}))
	}
	cAuto := fail("c-auto")
	defer cAuto.Close()
	cMan := fail("c-man")
	defer cMan.Close()
	aAuto := fail("a-auto")
	defer aAuto.Close()
	aMan := fail("a-man")
	defer aMan.Close()
	oAuto := fail("o-auto")
	defer oAuto.Close()
	oMan := fail("o-man")
	defer oMan.Close()
	skip := fail("skip")
	defer skip.Close()

	s := New(fakeStore{})
	accs := []Account{
		{Name: "o-man", Kind: "openai", BaseURL: oMan.URL, APIKey: "k1", ManualOnly: true},
		{Name: "a-man", Kind: "anthropic", BaseURL: aMan.URL, APIKey: "k2", ManualOnly: true},
		{Name: "c-man", Kind: "claude", BaseURL: cMan.URL, APIKey: "k3", ManualOnly: true},
		{Name: "o-auto", Kind: "openai", BaseURL: oAuto.URL, APIKey: "k4"},
		{Name: "a-auto", Kind: "anthropic", BaseURL: aAuto.URL, APIKey: "k5"},
		{Name: "c-auto", Kind: "claude", BaseURL: cAuto.URL, APIKey: "k6"},
		{Name: "nokey-claude", Kind: "claude", BaseURL: skip.URL},
		{Name: "nokey-anth", Kind: "anthropic", BaseURL: skip.URL},
		{Name: "nokey-oai", Kind: "openai", BaseURL: skip.URL},
		{Name: "codex-pass", Kind: "codex", BaseURL: CodexUpstream},
	}
	route := "o-auto"
	if err := s.Apply(&accs, &route); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Complete(context.Background(), "x", 10); err == nil {
		t.Fatal("expected error when all candidates fail")
	}
	want := []string{"c-auto", "c-man", "a-auto", "a-man", "o-auto", "o-man"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestComplete_FallbackToAnthropic(t *testing.T) {
	var path, apiKey, auth, beta string
	var body map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		apiKey = r.Header.Get("x-api-key")
		auth = r.Header.Get("Authorization")
		beta = r.Header.Get("anthropic-beta")
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte(`{"content":[{"type":"text","text":"search, indexing"}]}`))
	}))
	defer up.Close()

	s := New(fakeStore{})
	accs := []Account{
		{
			Name:         "anth",
			Kind:         "anthropic",
			BaseURL:      up.URL + "/v1",
			APIKey:       "sk-ant-api03-secret",
			ModelAliases: []ModelAlias{{From: "claude-haiku-*", To: "custom-haiku"}},
		},
	}
	route := "anth"
	if err := s.Apply(&accs, &route); err != nil {
		t.Fatal(err)
	}
	got, err := s.Complete(context.Background(), "what?", 40)
	if err != nil || got != "search, indexing" {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	if path != "/v1/messages" {
		t.Fatalf("path = %q, want /v1/messages (no double /v1)", path)
	}
	if apiKey != "sk-ant-api03-secret" || auth != "" || beta != "" {
		t.Fatalf("headers: x-api-key=%q auth=%q beta=%q", apiKey, auth, beta)
	}
	if body["model"] != "custom-haiku" {
		t.Fatalf("model = %v, want custom-haiku", body["model"])
	}
}

func TestComplete_FallbackToOpenAI(t *testing.T) {
	tests := []struct {
		name       string
		urlSuffix  string
		wantPath   string
		aliases    []ModelAlias
		wantModel  string
		respBody   string
		wantAnswer string
	}{
		{
			name:       "openrouter-style /api/v1 with manualOnly and alias",
			urlSuffix:  "/api/v1",
			wantPath:   "/api/v1/chat/completions",
			aliases:    []ModelAlias{{From: "haiku", To: "anthropic/claude-haiku-4.5"}},
			wantModel:  "anthropic/claude-haiku-4.5",
			respBody:   `{"choices":[{"message":{"content":"  payments, billing  "}}]}`,
			wantAnswer: "payments, billing",
		},
		{
			name:       "plain openai without /v1 suffix and array content",
			urlSuffix:  "",
			wantPath:   "/v1/chat/completions",
			aliases:    nil,
			wantModel:  "gpt-4o-mini",
			respBody:   `{"choices":[{"message":{"content":[{"type":"text","text":"auth, "},{"type":"text","text":"sessions"}]}}]}`,
			wantAnswer: "auth, sessions",
		},
		{
			name:       "first alias fallback when no haiku/probe match",
			urlSuffix:  "/v1",
			wantPath:   "/v1/chat/completions",
			aliases:    []ModelAlias{{From: "claude-sonnet-4-6", To: "deepseek-chat"}},
			wantModel:  "deepseek-chat",
			respBody:   `{"choices":[{"message":{"content":"analytics"}}]}`,
			wantAnswer: "analytics",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var path, auth string
			var body map[string]any
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				auth = r.Header.Get("Authorization")
				json.NewDecoder(r.Body).Decode(&body)
				w.Write([]byte(tc.respBody))
			}))
			defer up.Close()

			s := New(fakeStore{})
			accs := []Account{
				{
					Name:         "oai",
					Kind:         "openai",
					BaseURL:      up.URL + tc.urlSuffix,
					APIKey:       "sk-or-v1-secret",
					ManualOnly:   true,
					ModelAliases: tc.aliases,
				},
			}
			route := "oai"
			if err := s.Apply(&accs, &route); err != nil {
				t.Fatal(err)
			}
			got, err := s.Complete(context.Background(), "owns?", 50)
			if err != nil || got != tc.wantAnswer {
				t.Fatalf("Complete = %q, %v (want %q)", got, err, tc.wantAnswer)
			}
			if path != tc.wantPath {
				t.Fatalf("path = %q, want %q", path, tc.wantPath)
			}
			if auth != "Bearer sk-or-v1-secret" {
				t.Fatalf("auth = %q, want Bearer token", auth)
			}
			if body["model"] != tc.wantModel {
				t.Fatalf("model = %v, want %q", body["model"], tc.wantModel)
			}
		})
	}
}

func TestResolveOpenAICompleteModel(t *testing.T) {
	if got := resolveOpenAICompleteModel(Account{BaseURL: "https://openrouter.ai/api/v1"}); got != "openrouter/auto" {
		t.Fatalf("openrouter default = %q, want openrouter/auto", got)
	}
	if got := resolveOpenAICompleteModel(Account{BaseURL: "https://api.openai.com/v1"}); got != "gpt-4o-mini" {
		t.Fatalf("openai default = %q, want gpt-4o-mini", got)
	}
	if got := resolveOpenAICompleteModel(Account{
		BaseURL:      "https://openrouter.ai/api/v1",
		ModelAliases: []ModelAlias{{From: "*", To: "google/gemini-flash"}},
	}); got != "google/gemini-flash" {
		t.Fatalf("wildcard alias = %q, want google/gemini-flash", got)
	}
}

func TestComplete_OpenAIEmptyAndNoKeyLeak(t *testing.T) {
	const secret = "sk-super-secret-value-12345"
	emptyUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"choices":[{"message":{"content":"   "}}]}`))
	}))
	defer emptyUp.Close()
	echoErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`invalid key ` + secret))
	}))
	defer echoErr.Close()

	s := New(fakeStore{})
	accs := []Account{
		{Name: "empty", Kind: "openai", BaseURL: emptyUp.URL, APIKey: secret},
		{Name: "bad", Kind: "openai", BaseURL: echoErr.URL, APIKey: secret},
	}
	route := "empty"
	if err := s.Apply(&accs, &route); err != nil {
		t.Fatal(err)
	}
	_, err := s.Complete(context.Background(), "x", 10)
	if err == nil {
		t.Fatal("expected error when all openai candidates fail or return empty")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked API key: %v", err)
	}
}
