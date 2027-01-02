package main

import (
	"context"
	"errors"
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
	"ccmux.dev/ccmuxd/internal/walls"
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

type memoryTidyDeps struct {
	st        *store.SQLite
	mgr       *manager.Manager
	srv       *api.Server
	sb        *sandbox
	hour      int
	model     string
	proxyBase string
	holdsAuth func() bool
}

type tidySettingsReader interface {
	MemoryTidySDK() (string, error)
	MemoryTidyModel() (string, error)
	DefaultSessionSDK() (string, error)
}

// tidyRunners are the SDKs that can run the tidy-up and each one's program:
// the one list behind "is it on at all", Auto and a person's own choice.
// Codex is not on it (errCodexTidy).
var tidyRunners = map[string]string{
	store.SDKClaude:      "claude",
	store.SDKAntigravity: "agy",
	store.SDKOpenCode:    "opencode",
}

// errCodexTidy: `codex exec` runs each command in a sandbox of its own, which
// cannot start inside srt's. It could read nothing, answer politely, and the
// night would count as done.
var errCodexTidy = errors.New("the memory tidy-up cannot run on Codex yet: its own sandbox does not start inside ccmux's; choose another runner in Settings -> Harnesses")

// tidyRunnerPath is where an SDK's tidy-up program is, or why it cannot run.
func tidyRunnerPath(sdk string, lookPath func(string) (string, error)) (string, error) {
	if sdk == store.SDKCodex {
		return "", errCodexTidy
	}
	name, ok := tidyRunners[sdk]
	if !ok {
		return "", fmt.Errorf("memory tidy: no runner for sdk %q", sdk)
	}
	bin, err := lookPath(name)
	if err != nil {
		return "", fmt.Errorf("memory tidy runner %s (%s) is not installed: %w", sdk, name, err)
	}
	return bin, nil
}

func anyTidyRunnerInstalled(lookPath func(string) (string, error)) bool {
	for sdk := range tidyRunners {
		if _, err := tidyRunnerPath(sdk, lookPath); err == nil {
			return true
		}
	}
	return false
}

// resolveTidyRunner resolves the runner SDK, executable path, and optional
// model override for a single nightly pass. Settings read errors fail closed
// rather than guessing a runner.
func resolveTidyRunner(rd tidySettingsReader, lookPath func(string) (string, error)) (sdk, bin, model string, err error) {
	if rd == nil {
		return "", "", "", errors.New("memory tidy settings reader is not configured")
	}
	cfgSDK, err := rd.MemoryTidySDK()
	if err != nil {
		return "", "", "", fmt.Errorf("reading memory tidy sdk setting: %w", err)
	}
	cfgModel, err := rd.MemoryTidyModel()
	if err != nil {
		return "", "", "", fmt.Errorf("reading memory tidy model setting: %w", err)
	}
	if cfgSDK != "" {
		bin, err = tidyRunnerPath(cfgSDK, lookPath)
		if err != nil {
			return "", "", "", err
		}
		return cfgSDK, bin, cfgModel, nil
	}
	return resolveAutoTidyRunner(rd, cfgModel, lookPath)
}

// resolveAutoTidyRunner follows the host's default SDK, and runs on Claude
// when that one cannot run the tidy-up. The saved model was written for the
// default SDK, so Claude then runs on its own default.
func resolveAutoTidyRunner(rd tidySettingsReader, cfgModel string, lookPath func(string) (string, error)) (sdk, bin, model string, err error) {
	defSDK, err := rd.DefaultSessionSDK()
	if err != nil {
		return "", "", "", fmt.Errorf("reading default session sdk for auto memory tidy: %w", err)
	}
	bin, why := tidyRunnerPath(defSDK, lookPath)
	if why == nil {
		return defSDK, bin, cfgModel, nil
	}
	if defSDK == store.SDKClaude {
		return "", "", "", why
	}
	bin, err = tidyRunnerPath(store.SDKClaude, lookPath)
	if err != nil {
		return "", "", "", errors.Join(why, err)
	}
	log.Printf("memory tidy: runs on claude with its default model, not on the default sdk: %v", why)
	return store.SDKClaude, bin, "", nil
}

// startMemoryTidy runs the nightly tidy-up of each repo's memory
// (internal/memtidy). A scratch daemon runs none unless -memory-tidy-hour is
// given: a test must not rewrite the person's memory. The per-repo switches
// are served either way; where none runs, the lens is told so.
func startMemoryTidy(ctx context.Context, d memoryTidyDeps) {
	home, _ := os.UserHomeDir()
	stateDir := filepath.Join(filepath.Dir(runnerStateDir()), "memory-tidy")
	repos := &todos.Keys{}
	sw := &memtidy.Switches{Settings: d.st, Key: repos.Of, StateDir: stateDir}
	hour := d.hour
	if scratchRoot() != "" && !flagGiven("memory-tidy-hour") {
		hour = -1
	}
	if hour < 0 || hour > 23 {
		d.srv.SetMemoryTidy(sw, false)
		log.Printf("memory tidy: off")
		return
	}
	if !anyTidyRunnerInstalled(harness.LookPath) {
		d.srv.SetMemoryTidy(sw, false)
		log.Printf("memory tidy: off, none of claude, agy or opencode is installed on this host")
		return
	}
	d.srv.SetMemoryTidy(sw, true)
	t := &memtidy.Tidier{
		Sessions:    d.st.RunnerSessions,
		Projects:    filepath.Join(home, ".claude", "projects"),
		SessionsDir: runnerStateDir(),
		StateDir:    stateDir,
		Hour:        hour,
		Claude:      memoryTidyRunner(d, home, stateDir),
		Enabled:     sw.Enabled,
		Todo: func(repo, text, urgency string) error {
			return d.srv.AddTodo(repo, text, urgency, "memory tidy-up")
		},
		DreamOn: func() bool {
			return memtidy.DreamLive(filepath.Join(home, ".claude.json"), filepath.Join(home, ".claude", "settings.json"))
		},
		Secrets: func() ([]string, error) { return memoryTidySecrets(d.st) },
	}
	log.Printf("memory tidy: nightly from %02d:00 (default claude model %s)", hour, d.model)
	go t.Run(ctx)
}

func memoryTidyRunner(d memoryTidyDeps, home, stateDir string) func(ctx context.Context, dir, prompt string) (memtidy.Answer, error) {
	return func(ctx context.Context, dir, prompt string) (memtidy.Answer, error) {
		sdk, bin, cfgModel, err := resolveTidyRunner(d.mgr, harness.LookPath)
		if err != nil {
			return memtidy.Answer{}, err
		}
		if sdk == store.SDKClaude {
			effectiveModel := cfgModel
			if effectiveModel == "" {
				effectiveModel = d.model
			}
			holds := d.holdsAuth != nil && d.holdsAuth()
			env := memoryTidyEnv(runnerEnv(), d.proxyBase, holds)
			return memtidy.Headless(bin, effectiveModel, env, memoryTidyLimit)(ctx, dir, prompt)
		}
		return memtidy.HeadlessWalled(memtidy.WalledRunnerConfig{
			SDK:         sdk,
			Binary:      bin,
			Model:       cfgModel,
			Home:        home,
			Env:         runnerEnv(),
			Limit:       memoryTidyLimit,
			SrtReady:    memoryTidySrtReady(d.sb),
			SrtWrap:     memoryTidySrtWrap(d.sb),
			DenyRead:    memoryTidyDenyRead(home, stateDir, d.sb, d.mgr),
			CheckHidden: memoryTidyHiddenChecks(home),
		})(ctx, dir, prompt)
	}
}

func memoryTidySrtReady(sb *sandbox) func() error {
	return func() error {
		if sb == nil || sb.host == nil {
			return errors.New("srt sandbox prober is not available on this host")
		}
		return sb.host.SrtReady()
	}
}

func memoryTidySrtWrap(sb *sandbox) func() (string, string, error) {
	return func() (string, string, error) {
		if sb == nil || sb.srtWrap == nil {
			return "", "", errors.New("srtwrap launcher is not available on this host")
		}
		return sb.srtWrap()
	}
}

func memoryTidyDenyRead(home, stateDir string, sb *sandbox, mgr *manager.Manager) []string {
	opts := walls.StrictDenyReadOpts{
		Home:       home,
		UID:        os.Getuid(),
		PrivateDir: privateDir(),
		ConfigDir:  configDir(),
		RuntimeDir: runtimeDir(),
	}
	if sb != nil {
		opts.SessionsDir = sb.sessions
		opts.SocketsDir = sb.sockets
		opts.JobsDir = sb.jobs
	}
	deny := append(walls.SrtStrictDenyRead(opts), secrets()...)
	if sb != nil {
		for _, p := range []string{sb.paneStateDir(), sb.paneRunDir()} {
			if p != "" {
				deny = append(deny, p)
			}
		}
		deny = append(deny, walls.SrtSSHAuthSockPaths(sb.hostSSHAuthSock())...)
	}
	if stateDir != "" {
		deny = append(deny,
			filepath.Join(stateDir, "backups"),
			filepath.Join(stateDir, "log.jsonl"),
			filepath.Join(stateDir, "state.json"),
		)
	}
	if mgr != nil {
		for _, ws := range mgr.List() {
			if ws.RepoPath != "" {
				deny = append(deny, ws.RepoPath)
			}
		}
	}
	return deny
}

func memoryTidyHiddenChecks(home string) []string {
	uid := os.Getuid()
	checks := []string{
		privateDir(),
		configDir(),
		filepath.Join("/tmp", fmt.Sprintf("tmux-%d", uid)),
		fmt.Sprintf("/run/user/%d/bus", uid),
	}
	if home != "" {
		checks = append(checks,
			filepath.Join(home, ".ssh"),
			filepath.Join(home, ".claude", ".credentials.json"),
			filepath.Join(home, ".claude.json"),
			filepath.Join(home, ".claude", "settings.json"),
		)
	}
	return checks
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
