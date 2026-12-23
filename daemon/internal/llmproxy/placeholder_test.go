package llmproxy

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPlaceholderBlockedOnSyntheticPassThrough(t *testing.T) {
	var upstreamHits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	s := New(memStore{})
	s.defaultUpstream = up.URL
	p := mount(s)
	defer p.Close()

	// Placeholder on synthetic pass-through must be refused locally with 502,
	// never forwarded upstream.
	req, _ := http.NewRequest("POST", p.URL+"/llm/pane/p1/v1/messages", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+ProxyOAuthPlaceholder)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502 (body: %s)", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "restart the pane") {
		t.Fatalf("expected restart advice in refusal, got: %s", body)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("upstream was called %d times with placeholder token", upstreamHits.Load())
	}

	// Real user OAuth token on synthetic pass-through still passes through.
	resp = call(t, p.URL, "/llm/pane/p1/v1/messages", "sk-ant-oat01-real-user")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || upstreamHits.Load() != 1 {
		t.Fatalf("real token status = %d, hits = %d", resp.StatusCode, upstreamHits.Load())
	}
}

func TestPlaceholderBlockedOnNamedKeylessAndSkippedOnMixedFailover(t *testing.T) {
	var keylessHits atomic.Int32
	keylessUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keylessHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer keylessUp.Close()

	var keyedHits atomic.Int32
	var keyedStatus atomic.Int32
	keyedStatus.Store(http.StatusOK)
	keyedUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keyedHits.Add(1)
		if r.Header.Get("x-api-key") != "sk-ant-real" {
			t.Errorf("keyed upstream got x-api-key=%q, want sk-ant-real", r.Header.Get("x-api-key"))
		}
		w.WriteHeader(int(keyedStatus.Load()))
	}))
	defer keyedUp.Close()

	// Mixed pool: keyless head + keyed backup. A pane carrying the placeholder
	// skips the keyless account and hits the keyed account instead.
	s := configured(t, []Account{
		{Name: "local", Kind: "anthropic", BaseURL: keylessUp.URL, APIKey: ""},
		{Name: "paid", Kind: "anthropic", BaseURL: keyedUp.URL, APIKey: "sk-ant-real"},
	}, "local")
	p := mount(s)
	defer p.Close()

	resp := call(t, p.URL, "/llm/pane/p1/v1/messages", ProxyOAuthPlaceholder)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mixed pool status = %d, want 200 via keyed account", resp.StatusCode)
	}
	if keylessHits.Load() != 0 || keyedHits.Load() != 1 {
		t.Fatalf("hits keyless=%d keyed=%d, want 0 and 1", keylessHits.Load(), keyedHits.Load())
	}

	// Even when the keyed account returns 401, failover must NOT spill onto
	// the keyless account with the placeholder token.
	keyedStatus.Store(http.StatusUnauthorized)
	resp = call(t, p.URL, "/llm/pane/p1/v1/messages", ProxyOAuthPlaceholder)
	resp.Body.Close()
	if keylessHits.Load() != 0 {
		t.Fatalf("failover leaked placeholder to keyless upstream (%d hits)", keylessHits.Load())
	}

	// Pure keyless named account -> refused locally with 502.
	sOnly := configured(t, []Account{
		{Name: "local", Kind: "anthropic", BaseURL: keylessUp.URL, APIKey: ""},
	}, "local")
	pOnly := mount(sOnly)
	defer pOnly.Close()
	resp = call(t, pOnly.URL, "/llm/pane/p1/v1/messages", ProxyOAuthPlaceholder)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || keylessHits.Load() != 0 {
		t.Fatalf("named keyless status=%d hits=%d, want 502 and 0", resp.StatusCode, keylessHits.Load())
	}
}

type failingStore struct{}

func (failingStore) GetSetting(string) (string, error) { return "", errors.New("db locked") }
func (failingStore) SetSetting(string, string) error   { return errors.New("db locked") }

func TestPoolAllKeyedErrorPaths(t *testing.T) {
	// Store read error returns an error and false.
	if ok, err := New(failingStore{}).PoolAllKeyed("p1", nil, nil, false); err == nil || ok {
		t.Fatalf("failing store: ok=%v err=%v, want false + error", ok, err)
	}

	// Dangling global route returns an error and false.
	st := memStore{
		settingAccounts: `[{"name":"a1","kind":"claude","apiKey":"sk-real"}]`,
		settingRoute:    "deleted-account",
	}
	if ok, err := New(st).PoolAllKeyed("p1", nil, nil, false); err == nil || ok {
		t.Fatalf("dangling route: ok=%v err=%v, want false + error", ok, err)
	}
}
