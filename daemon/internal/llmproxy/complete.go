package llmproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Complete is a short one-shot request the daemon makes for itself (a
// repo's "owns" line, say). It tries keyed accounts in priority order —
// claude, then anthropic, then openai (non-manual before manual-only in each
// tier) — and returns the first answer's text. It records nothing about the
// accounts: a refusal here is as likely to be about this request as about
// the account, the same reasoning as a check.
func (s *Service) Complete(ctx context.Context, prompt string, maxTokens int) (string, error) {
	accs, err := s.Accounts()
	if err != nil {
		return "", err
	}
	cands := completeCandidates(accs)
	if len(cands) == 0 {
		return "", errors.New("no keyed llm account (claude, anthropic or openai) to ask with")
	}
	var errs []error
	for _, a := range cands {
		text, err := completeAccount(ctx, a, prompt, maxTokens)
		if err == nil {
			return text, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", a.Name, err))
	}
	return "", errors.Join(errs...)
}

var completeClient = &http.Client{Timeout: 60 * time.Second}

func completeCandidates(accs []Account) []Account {
	var out []Account
	for _, kind := range []string{"claude", "anthropic", "openai"} {
		for _, manual := range []bool{false, true} {
			for _, a := range accs {
				if a.Kind == kind && a.ManualOnly == manual && a.APIKey != "" {
					out = append(out, a)
				}
			}
		}
	}
	return out
}

func completeAccount(ctx context.Context, a Account, prompt string, maxTokens int) (string, error) {
	if a.Kind == "openai" {
		return completeOpenAI(ctx, a, prompt, maxTokens)
	}
	return completeAnthropic(ctx, a, prompt, maxTokens)
}

func completeAnthropic(ctx context.Context, a Account, prompt string, maxTokens int) (string, error) {
	body, err := json.Marshal(map[string]any{
		"model":      resolveCompleteModel(a, probeModel),
		"max_tokens": maxTokens,
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL(a.BaseURL, "/messages"), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if a.Kind == "claude" {
		req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	}
	applyAuth(req, a)
	return doCompleteRequest(req, a.APIKey, replyText)
}

func completeOpenAI(ctx context.Context, a Account, prompt string, maxTokens int) (string, error) {
	body, err := json.Marshal(map[string]any{
		"model":      resolveOpenAICompleteModel(a),
		"max_tokens": maxTokens,
		"messages":   []map[string]string{{"role": "user", "content": prompt}},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL(a.BaseURL, "/chat/completions"), bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("content-type", "application/json")
	applyAuth(req, a)
	return doCompleteRequest(req, a.APIKey, openAIReplyText)
}

func doCompleteRequest(req *http.Request, secret string, parse func(io.Reader) (string, error)) (string, error) {
	resp, err := completeClient.Do(req)
	if err != nil {
		return "", redactError(err, secret)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		msg := strings.TrimSpace(string(raw))
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, "[redacted]")
		}
		return "", fmt.Errorf("answered %d: %s", resp.StatusCode, msg)
	}
	return parse(resp.Body)
}

func redactError(err error, secret string) error {
	if err == nil || secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), secret, "[redacted]"))
}

func endpointURL(baseURL, path string) string {
	base := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(base, "/v1") {
		return base + path
	}
	return base + "/v1" + path
}

func matchAlias(aliases []ModelAlias, target string) (string, bool) {
	for _, al := range aliases {
		if al.To != "" && aliasMatches(al.From, target) {
			return al.To, true
		}
	}
	return "", false
}

func resolveCompleteModel(a Account, def string) string {
	if to, ok := matchAlias(a.ModelAliases, def); ok {
		return to
	}
	return def
}

func resolveOpenAICompleteModel(a Account) string {
	if to, ok := matchAlias(a.ModelAliases, probeModel); ok {
		return to
	}
	if to, ok := matchAlias(a.ModelAliases, "haiku"); ok {
		return to
	}
	for _, al := range a.ModelAliases {
		if al.To != "" {
			return al.To
		}
	}
	if u, err := url.Parse(a.BaseURL); err == nil && strings.Contains(strings.ToLower(u.Hostname()), "openrouter.ai") {
		return "openrouter/auto"
	}
	return "gpt-4o-mini"
}

// replyText is the text blocks of a Messages answer, joined.
func replyText(r io.Reader) (string, error) {
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("unreadable answer: %w", err)
	}
	var b strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return strings.TrimSpace(b.String()), nil
}

func openAIReplyText(r io.Reader) (string, error) {
	var out struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("unreadable answer: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", errors.New("empty answer")
	}
	text, err := parseOpenAIContent(out.Choices[0].Message.Content)
	if err != nil {
		return "", err
	}
	if text == "" {
		return "", errors.New("empty answer")
	}
	return text, nil
}

func parseOpenAIContent(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s), nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", fmt.Errorf("unreadable answer content: %w", err)
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "" || p.Type == "text" {
			b.WriteString(p.Text)
		}
	}
	return strings.TrimSpace(b.String()), nil
}
