package agent

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ccmux.dev/ccmuxd/internal/harness"
)

// The Antigravity ACP sidecar: a zero-dependency Node ESM program that drives
// `agy acp` over JSON-RPC stdio and serves runner.Protocol = 2 on the session's
// unix socket. Embedded here and written under <agents>/.ccmux/agy-serve/ with
// its shared protocol modules from claudeserve/ so relative imports match the
// source tree identically and no npm install is needed.

//go:embed agyserve/serve.mjs agyserve/agyargs.mjs agyserve/acpclient.mjs agyserve/acptranslate.mjs agyserve/acpquestion.mjs agyserve/acptasks.mjs agyserve/acphandover.mjs agyserve/acpcommands.mjs agyserve/acprewind.mjs agyserve/acpusage.mjs agyserve/loadoutbridge.mjs agyserve/fence.mjs agyserve/asking.mjs agyserve/agyagent.mjs
var agyServeFiles embed.FS

var agyServeShipped = []string{
	"serve.mjs", "agyargs.mjs", "acpclient.mjs", "acptranslate.mjs", "acpquestion.mjs", "acptasks.mjs", "acphandover.mjs", "acpcommands.mjs", "acprewind.mjs", "acpusage.mjs", "loadoutbridge.mjs", "fence.mjs", "asking.mjs", "agyagent.mjs",
}

// agySharedClaudeFiles are the SDK-free runner plumbing modules from
// claudeserve/ that agyserve imports via ../claudeserve/<name>.
var agySharedClaudeFiles = []string{
	"routes.mjs", "runnerstate.mjs", "runnerturns.mjs", "media.mjs", "loadout.mjs", "mcp.mjs",
	"walls.mjs", "readonly.mjs", "readcommands.mjs", "copyout.mjs", "shellmode.mjs", "rewind.mjs",
	"richtranscript.mjs", "translate.mjs", "toolview.mjs", "sessionself.mjs", "logins.mjs",
}

// AgyServeDir is where the store writes the Antigravity sidecar under Root.
const AgyServeDir = ".ccmux/agy-serve"

// AgyServeScript is the Antigravity sidecar's entry point under root.
func AgyServeScript(root string) string {
	return filepath.Join(root, AgyServeDir, "agyserve", "serve.mjs")
}

var agyInstallMu sync.Mutex

// EnsureAgyServe writes the embedded Antigravity sidecar under Root and
// returns its entry script path and node binary. No npm install is needed.
func (s *Store) EnsureAgyServe() (script, node string, err error) {
	if err := writeAgyServeFiles(filepath.Join(s.Root, AgyServeDir)); err != nil {
		return "", "", err
	}
	node, err = harness.LookPath("node")
	if err != nil {
		return "", "", fmt.Errorf("the Antigravity session runner needs node (Node.js 18+) on this host: %w", err)
	}
	return AgyServeScript(s.Root), node, nil
}

func writeAgyServeFiles(baseDir string) error {
	agyInstallMu.Lock()
	defer agyInstallMu.Unlock()
	if err := writeEmbeddedGroup(agyServeFiles, "agyserve", agyServeShipped, filepath.Join(baseDir, "agyserve")); err != nil {
		return err
	}
	return writeEmbeddedGroup(claudeServeFiles, "claudeserve", agySharedClaudeFiles, filepath.Join(baseDir, "claudeserve"))
}

func writeEmbeddedGroup(fsys embed.FS, srcDir string, names []string, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	for _, name := range names {
		body, err := fsys.ReadFile(srcDir + "/" + name)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(filepath.Join(dstDir, name), body); err != nil {
			return err
		}
	}
	return nil
}

func writeFileAtomic(path string, body []byte) error {
	if have, err := os.ReadFile(path); err == nil && bytes.Equal(have, body) {
		return nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// AgyModelInfo is one model offered by Antigravity (returned by `agy models`).
type AgyModelInfo struct {
	Value   string   `json:"value"`
	Name    string   `json:"name"`
	Model   string   `json:"model"`
	Efforts []string `json:"efforts,omitempty"`
}

// AgyOfflineSessions lists Antigravity conversations in dir via agyserve.
func AgyOfflineSessions(ctx context.Context, root, agyBin, dir string) ([]OpencodeSession, error) {
	out, err := runAgyServe(ctx, root, "sessions", "--dir", dir, "--agy", agyBin)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Directory string `json:"directory"`
		Time      struct {
			Updated int64 `json:"updated"`
		} `json:"time"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("antigravity sessions: %w", err)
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

// AgyOfflineMessages exports one Antigravity conversation as the JSON list of
// {info, parts} messages that a runner snapshot holds, for asleep/past reads.
func AgyOfflineMessages(ctx context.Context, root, agyBin, dir, sessionID string, extra ...string) (json.RawMessage, error) {
	args := append([]string{"export", "--dir", dir, "--session", sessionID, "--agy", agyBin}, extra...)
	out, err := runAgyServe(ctx, root, args...)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Messages json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, fmt.Errorf("antigravity export: %w", err)
	}
	if len(doc.Messages) == 0 {
		return json.RawMessage("[]"), nil
	}
	return doc.Messages, nil
}

// AgyAvailableModels queries `agy models` through agyserve's parser, caching
// successful results briefly so page polls do not shell out repeatedly.
var (
	agyModelsMu    sync.Mutex
	agyModelsCache []AgyModelInfo
	agyModelsAt    time.Time
)

const agyModelsTTL = 5 * time.Minute

func AgyAvailableModels(ctx context.Context, root, agyBin string) ([]AgyModelInfo, error) {
	agyModelsMu.Lock()
	if len(agyModelsCache) > 0 && time.Since(agyModelsAt) < agyModelsTTL {
		out := append([]AgyModelInfo(nil), agyModelsCache...)
		agyModelsMu.Unlock()
		return out, nil
	}
	agyModelsMu.Unlock()

	if err := writeAgyServeFiles(filepath.Join(root, AgyServeDir)); err != nil {
		return nil, err
	}
	out, err := runAgyServe(ctx, root, "models", "--agy", agyBin)
	if err != nil {
		return nil, err
	}
	var list []AgyModelInfo
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("antigravity models: %w", err)
	}
	agyModelsMu.Lock()
	agyModelsCache, agyModelsAt = append([]AgyModelInfo(nil), list...), time.Now()
	agyModelsMu.Unlock()
	return list, nil
}

// AgyVersion returns `agy --version`'s trimmed line, or "" on failure.
func AgyVersion(ctx context.Context, agyBin string) string {
	if agyBin == "" {
		return ""
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(c, agyBin, "--version").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// AgyLoggedIn checks `agy login --status` (agy 1.5.28+), cached briefly so
// /v1/sdks does not shell out on every page load. Older agy binaries without
// `login --status` are treated as signed in so existing hosts keep working.
var (
	agyLoginMu  sync.Mutex
	agyLoginBin string
	agyLoginOK  bool
	agyLoginAt  time.Time
)

const agyLoginTTL = 2 * time.Minute

// AgyLoggedIn's answer is the whole host's, so a check that could not be
// made (a timeout, a binary being replaced) is logged and never kept: the
// last known answer stands, and with none agy counts as signed in, since
// starting it says what is wrong. A caller that goes away ends nothing.
func AgyLoggedIn(ctx context.Context, agyBin string) bool {
	if agyBin == "" {
		return false
	}
	agyLoginMu.Lock()
	known, ok, at := agyLoginBin == agyBin, agyLoginOK, agyLoginAt
	agyLoginMu.Unlock()
	if known && time.Since(at) < agyLoginTTL {
		return ok
	}
	now, err := probeAgyLogin(context.WithoutCancel(ctx), agyBin)
	if err != nil {
		log.Printf("agy login --status could not be checked: %v", err)
		return !known || ok
	}
	agyLoginMu.Lock()
	agyLoginBin, agyLoginOK, agyLoginAt = agyBin, now, time.Now()
	agyLoginMu.Unlock()
	return now
}

// probeAgyLogin asks agy: exit 0 is signed in, exit 1 is not (its --help).
// Anything else is an error, not an answer.
func probeAgyLogin(ctx context.Context, agyBin string) (bool, error) {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(c, agyBin, "login", "--status").CombinedOutput()
	if err == nil {
		return true, nil
	}
	low := strings.ToLower(string(out))
	if strings.Contains(low, "unknown command") || strings.Contains(low, "flag provided but not defined") {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, err
}

func runAgyServe(ctx context.Context, root string, args ...string) ([]byte, error) {
	if err := writeAgyServeFiles(filepath.Join(root, AgyServeDir)); err != nil {
		return nil, fmt.Errorf("antigravity sidecar install: %w", err)
	}
	script := AgyServeScript(root)
	node, err := harness.LookPath("node")
	if err != nil {
		return nil, fmt.Errorf("node not installed: %w", err)
	}
	cmd := exec.CommandContext(ctx, node, append([]string{script}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	said := strings.TrimSpace(stderr.String())
	if err != nil {
		if said != "" {
			return nil, fmt.Errorf("agy sidecar %v: %w: %s", args, err, said)
		}
		return nil, fmt.Errorf("agy sidecar %v: %w", args, err)
	}
	if said != "" {
		log.Printf("agy sidecar %s: %s", args[0], said)
	}
	return out, nil
}
