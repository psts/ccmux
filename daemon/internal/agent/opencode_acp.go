package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// OpenCode ACP sidecar helpers: mirror AgyAvailableModels / AgyVersion /
// AgyOfflineSessions / AgyOfflineMessages using the shared agyserve sidecar
// with `--runtime opencode --opencode <bin>`.

var (
	opencodeModelsMu    sync.Mutex
	opencodeModelsBin   string
	opencodeModelsCache []AgyModelInfo
	opencodeModelsAt    time.Time
)

const opencodeModelsTTL = 5 * time.Minute

// OpenCodeAvailableModels queries `opencode models` through agyserve's parser,
// caching successful results briefly so /v1/sdks polls do not shell out
// repeatedly.
func OpenCodeAvailableModels(ctx context.Context, root, opencodeBin string) ([]AgyModelInfo, error) {
	if opencodeBin == "" {
		return nil, errors.New("opencode binary not set")
	}
	opencodeModelsMu.Lock()
	if opencodeModelsBin == opencodeBin && len(opencodeModelsCache) > 0 && time.Since(opencodeModelsAt) < opencodeModelsTTL {
		out := append([]AgyModelInfo(nil), opencodeModelsCache...)
		opencodeModelsMu.Unlock()
		return out, nil
	}
	opencodeModelsMu.Unlock()

	out, err := runAgyServe(ctx, root, "models", "--runtime", "opencode", "--opencode", opencodeBin)
	if err != nil {
		return nil, err
	}
	var list []AgyModelInfo
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("opencode models: %w", err)
	}
	opencodeModelsMu.Lock()
	opencodeModelsBin = opencodeBin
	opencodeModelsCache = append([]AgyModelInfo(nil), list...)
	opencodeModelsAt = time.Now()
	opencodeModelsMu.Unlock()
	return list, nil
}

// OpenCodeVersion returns `opencode --version`'s trimmed line, or "" on failure.
func OpenCodeVersion(ctx context.Context, opencodeBin string) string {
	if opencodeBin == "" {
		return ""
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(c, opencodeBin, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// OpenCodeOfflineSessions lists OpenCode ACP conversations in dir via agyserve.
func OpenCodeOfflineSessions(ctx context.Context, root, opencodeBin, dir string) ([]OpencodeSession, error) {
	out, err := runAgyServe(ctx, root, "sessions", "--runtime", "opencode", "--opencode", opencodeBin, "--dir", dir)
	if err != nil {
		return nil, err
	}
	return parseAcpOfflineSessions(out, dir, "opencode")
}

// OpenCodeOfflineMessages exports one OpenCode ACP conversation as the JSON
// list of {info, parts} messages that a runner snapshot holds.
func OpenCodeOfflineMessages(ctx context.Context, root, opencodeBin, dir, sessionID string, extra ...string) (json.RawMessage, error) {
	args := append([]string{"export", "--runtime", "opencode", "--opencode", opencodeBin, "--dir", dir, "--session", sessionID}, extra...)
	out, err := runAgyServe(ctx, root, args...)
	if err != nil {
		return nil, err
	}
	return parseAcpOfflineMessages(out, "opencode")
}

func parseAcpOfflineSessions(out []byte, dir, label string) ([]OpencodeSession, error) {
	var raw []struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Directory string `json:"directory"`
		Time      struct {
			Updated int64 `json:"updated"`
		} `json:"time"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("%s sessions: %w", label, err)
	}
	mine := make([]OpencodeSession, 0, len(raw))
	for _, s := range raw {
		if SameDir(s.Directory, dir) {
			mine = append(mine, OpencodeSession{ID: s.ID, Title: s.Title, Directory: s.Directory, Updated: s.Time.Updated})
		}
	}
	sortNewestFirst(mine)
	return mine, nil
}

func parseAcpOfflineMessages(out []byte, label string) (json.RawMessage, error) {
	var doc struct {
		Messages json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("%s export: %w", label, err)
	}
	if len(doc.Messages) == 0 {
		return json.RawMessage("[]"), nil
	}
	return doc.Messages, nil
}
