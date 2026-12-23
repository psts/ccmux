package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ccmux.dev/ccmuxd/internal/api"
	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/keys"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/memtidy"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/todos"
)

// tokenWarn says once that the API token is not checked for.
var tokenWarn sync.Once

// memoryTidyLimit is how long one repo's tidy-up may take.
const memoryTidyLimit = 30 * time.Minute

// memoryTidyPaneID is the synthetic pane ID used in ANTHROPIC_BASE_URL so
// nightly memory tidy-up flows through the LLM proxy's default account pool
// rather than depending on ~/.claude/.credentials.json.
const memoryTidyPaneID = "memory-tidy"

func proxyBaseURL(llmProxyURL, localURL string) string {
	if llmProxyURL != "" {
		return llmProxyURL
	}
	return localURL
}

// startMemoryTidy runs the nightly tidy-up of each repo's Claude Code
// memory (internal/memtidy). A scratch daemon runs none unless
// -memory-tidy-hour is given: a test must not rewrite the person's memory.
// The per-repo switches are served either way; where none runs, the
// lens is told so.
func startMemoryTidy(ctx context.Context, st *store.SQLite, srv *api.Server, hour int, model, proxyBase string, holdsAuth func() bool) {
	home, _ := os.UserHomeDir()
	stateDir := filepath.Join(filepath.Dir(runnerStateDir()), "memory-tidy")
	repos := &todos.Keys{}
	sw := &memtidy.Switches{Settings: st, Key: repos.Of, StateDir: stateDir}
	if scratchRoot() != "" && !flagGiven("memory-tidy-hour") {
		hour = -1
	}
	if hour < 0 || hour > 23 {
		srv.SetMemoryTidy(sw, false)
		log.Printf("memory tidy: off")
		return
	}
	claude, err := harness.LookPath("claude")
	if err != nil {
		srv.SetMemoryTidy(sw, false)
		log.Printf("memory tidy: off, no claude on this host: %v", err)
		return
	}
	srv.SetMemoryTidy(sw, true)
	t := &memtidy.Tidier{
		Sessions:    st.RunnerSessions,
		Projects:    filepath.Join(home, ".claude", "projects"),
		SessionsDir: runnerStateDir(),
		StateDir:    stateDir,
		Hour:        hour,
		Claude: func(ctx context.Context, dir, prompt string) (memtidy.Answer, error) {
			holds := holdsAuth != nil && holdsAuth()
			env := memoryTidyEnv(runnerEnv(), proxyBase, holds)
			return memtidy.Headless(claude, model, env, memoryTidyLimit)(ctx, dir, prompt)
		},
		Enabled: sw.Enabled,
		Todo: func(repo, text, urgency string) error {
			return srv.AddTodo(repo, text, urgency, "memory tidy-up")
		},
		DreamOn: func() bool {
			return memtidy.DreamLive(filepath.Join(home, ".claude.json"), filepath.Join(home, ".claude", "settings.json"))
		},
		Secrets: func() ([]string, error) { return memoryTidySecrets(st) },
	}
	log.Printf("memory tidy: nightly from %02d:00 on %s", hour, model)
	go t.Run(ctx)
}

// memoryTidyEnv prepares the environment for a single nightly tidy-up run.
// When proxyBase is set, claude -p routes through the LLM proxy's default
// account pool; when holdsAuth is also true, it carries the OAuth placeholder
// so an expired ~/.claude/.credentials.json on the host never aborts a run.
func memoryTidyEnv(base []string, proxyBase string, holdsAuth bool) []string {
	out := make([]string, 0, len(base)+4)
	for _, kv := range base {
		if dropTidyEnv(kv, proxyBase != "", holdsAuth) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	if proxyBase == "" {
		return out
	}
	out = append(out,
		"ANTHROPIC_BASE_URL="+strings.TrimRight(proxyBase, "/")+"/llm/pane/"+memoryTidyPaneID,
		"_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL=1",
	)
	if holdsAuth {
		out = append(out, "CLAUDE_CODE_OAUTH_TOKEN="+manager.ProxyOAuthPlaceholder)
	}
	return out
}

func dropTidyEnv(kv string, hasProxy, holdsAuth bool) bool {
	if strings.HasPrefix(kv, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=") {
		return true
	}
	if kv == "CLAUDE_CODE_OAUTH_TOKEN="+manager.ProxyOAuthPlaceholder {
		return true
	}
	if !hasProxy {
		return false
	}
	if strings.HasPrefix(kv, "ANTHROPIC_BASE_URL=") || strings.HasPrefix(kv, "_CLAUDE_CODE_ASSUME_FIRST_PARTY_BASE_URL=") {
		return true
	}
	return holdsAuth && strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=")
}

// memoryTidySecrets are the values never written into memory or a to-do:
// the daemon's API token and every stored key of 8 characters or more (a
// shorter one is in ordinary text). Keys that cannot be read are an error:
// the tidy-up reads conversations, where a session may have printed one, so
// it must not go on as if there were none.
func memoryTidySecrets(st interface {
	KeyValues() ([]store.KeyValue, error)
}) ([]string, error) {
	var out []string
	tok, err := readPrivate(apiTokenFile())
	if err != nil || tok == "" {
		tokenWarn.Do(func() { log.Printf("memory tidy: the API token could not be read, so it is not checked for: %v", err) })
	} else {
		out = append(out, tok)
	}
	values, err := st.KeyValues()
	if err != nil {
		return nil, fmt.Errorf("the stored keys: %w", err)
	}
	for _, v := range values {
		if len(v.Value) >= keys.MinMasked {
			out = append(out, string(v.Value))
		}
	}
	return out, nil
}
