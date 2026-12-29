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

// Codex ACP sidecar helpers: mirror OpenCodeAvailableModels / OpenCodeVersion /
// OpenCodeOfflineSessions / OpenCodeOfflineMessages using the shared agyserve
// sidecar with `--runtime codex --codex-acp <bin>`.

var (
	codexModelsMu    sync.Mutex
	codexModelsBin   string
	codexModelsCache []AgyModelInfo
	codexModelsAt    time.Time
)

const codexModelsTTL = 5 * time.Minute

// CodexAvailableModels reads Codex's models cache through agyserve's parser,
// caching successful results briefly so /v1/sdks polls do not re-run node
// repeatedly.
func CodexAvailableModels(ctx context.Context, root, codexAcpBin string) ([]AgyModelInfo, error) {
	if codexAcpBin == "" {
		return nil, errors.New("codex-acp binary not set")
	}
	codexModelsMu.Lock()
	if codexModelsBin == codexAcpBin && len(codexModelsCache) > 0 && time.Since(codexModelsAt) < codexModelsTTL {
		out := append([]AgyModelInfo(nil), codexModelsCache...)
		codexModelsMu.Unlock()
		return out, nil
	}
	codexModelsMu.Unlock()

	out, err := runAgyServe(ctx, root, "models", "--runtime", "codex", "--codex-acp", codexAcpBin)
	if err != nil {
		return nil, err
	}
	var list []AgyModelInfo
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("codex models: %w", err)
	}
	codexModelsMu.Lock()
	codexModelsBin = codexAcpBin
	codexModelsCache = append([]AgyModelInfo(nil), list...)
	codexModelsAt = time.Now()
	codexModelsMu.Unlock()
	return list, nil
}

// CodexVersion returns `codex-acp --version`'s trimmed line, or "" on failure.
func CodexVersion(ctx context.Context, codexAcpBin string) string {
	if codexAcpBin == "" {
		return ""
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(c, codexAcpBin, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// CodexOfflineSessions lists Codex ACP conversations in dir via agyserve.
func CodexOfflineSessions(ctx context.Context, root, codexAcpBin, dir string) ([]OpencodeSession, error) {
	out, err := runAgyServe(ctx, root, "sessions", "--runtime", "codex", "--codex-acp", codexAcpBin, "--dir", dir)
	if err != nil {
		return nil, err
	}
	return parseAcpOfflineSessions(out, dir, "codex")
}

// CodexOfflineMessages exports one Codex ACP conversation as the JSON list of
// {info, parts} messages that a runner snapshot holds.
func CodexOfflineMessages(ctx context.Context, root, codexAcpBin, dir, sessionID string, extra ...string) (json.RawMessage, error) {
	args := append([]string{"export", "--runtime", "codex", "--codex-acp", codexAcpBin, "--dir", dir, "--session", sessionID}, extra...)
	out, err := runAgyServe(ctx, root, args...)
	if err != nil {
		return nil, err
	}
	return parseAcpOfflineMessages(out, "codex")
}
