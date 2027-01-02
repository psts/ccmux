package memtidy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// WalledRunnerConfig configures a non-Claude headless memory tidy-up runner
// (Antigravity, OpenCode, or Codex) executed behind srtwrap (bubblewrap).
type WalledRunnerConfig struct {
	SDK            string
	Binary         string
	Model          string
	Home           string
	Env            []string
	Limit          time.Duration
	SrtReady       func() error
	SrtWrap        func() (script, node string, err error)
	DenyRead       []string
	CheckHidden    []string
	AllowedDomains []string
}

// HeadlessWalled returns a nightly tidy-up runner for non-Claude CLIs
// (antigravity, codex, opencode) strictly confined inside srtwrap.
// It fails closed if srt/bubblewrap is unavailable or srtwrap cannot be
// prepared — it never falls back to running unsandboxed.
func HeadlessWalled(cfg WalledRunnerConfig) func(ctx context.Context, dir, prompt string) (Answer, error) {
	return func(ctx context.Context, dir, prompt string) (Answer, error) {
		script, node, err := checkWalledPrereqs(cfg)
		if err != nil {
			return Answer{}, err
		}
		return runWalledHarness(ctx, cfg, script, node, dir, prompt)
	}
}

func checkWalledPrereqs(cfg WalledRunnerConfig) (script, node string, err error) {
	switch cfg.SDK {
	case store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex:
	default:
		return "", "", fmt.Errorf("walled memory tidy-up supports antigravity, opencode, or codex (got %q)", cfg.SDK)
	}
	if strings.TrimSpace(cfg.Binary) == "" {
		return "", "", fmt.Errorf("%s binary path is empty", cfg.SDK)
	}
	if cfg.SrtReady == nil {
		return "", "", fmt.Errorf("%s memory tidy-up refused: srt readiness check is not configured", cfg.SDK)
	}
	if err := cfg.SrtReady(); err != nil {
		return "", "", fmt.Errorf("%s memory tidy-up refused (srt walls required): %w", cfg.SDK, err)
	}
	if cfg.SrtWrap == nil {
		return "", "", fmt.Errorf("%s memory tidy-up refused: srtwrap launcher is not configured", cfg.SDK)
	}
	script, node, err = cfg.SrtWrap()
	if err != nil {
		return "", "", fmt.Errorf("%s memory tidy-up refused (srtwrap unavailable): %w", cfg.SDK, err)
	}
	if script == "" || node == "" {
		return "", "", fmt.Errorf("%s memory tidy-up refused: srtwrap returned empty script or node path", cfg.SDK)
	}
	return script, node, nil
}

func runWalledHarness(ctx context.Context, cfg WalledRunnerConfig, script, node, dir, prompt string) (Answer, error) {
	parent := filepath.Dir(dir)
	ownDir, err := os.MkdirTemp(parent, ".s*")
	if err != nil {
		return Answer{}, fmt.Errorf("%s memory tidy-up: creating sandbox state dir: %w", cfg.SDK, err)
	}
	defer os.RemoveAll(ownDir)
	if err := prepareWalledStateDir(cfg.SDK, cfg.Home, ownDir); err != nil {
		return Answer{}, fmt.Errorf("%s memory tidy-up: %w", cfg.SDK, err)
	}
	specFile, err := reserveSpecFile(parent)
	if err != nil {
		return Answer{}, fmt.Errorf("%s memory tidy-up: creating srt spec file: %w", cfg.SDK, err)
	}
	defer os.Remove(specFile)
	spec, err := buildWalledSrtSpec(cfg, dir, ownDir, specFile)
	if err != nil {
		return Answer{}, fmt.Errorf("%s memory tidy-up: building srt spec: %w", cfg.SDK, err)
	}
	if err := writeWalledSpecFile(specFile, spec); err != nil {
		return Answer{}, fmt.Errorf("%s memory tidy-up: writing srt spec: %w", cfg.SDK, err)
	}
	ans, err := execWalledCommand(ctx, cfg, script, node, specFile, dir, ownDir, prompt)
	if err != nil {
		err = errors.Join(err, checkSocketRoom(walledTmp(ownDir)))
	}
	return ans, err
}

// walledTmp is the run's temporary folder. srt makes its sockets there, and a
// socket's path holds 107 bytes, so it and ownDir have short names: with
// longer ones every night failed on this host (seen live 2027-01-02).
func walledTmp(ownDir string) string { return filepath.Join(ownDir, "t") }

// srtSocket is as long as the longest socket name srt makes in TMPDIR.
const srtSocket = "claude-socks-0123456789abcdef.sock"

// checkSocketRoom explains a failed run whose folder is too deep for srt: its
// own error names neither the path nor the limit.
func checkSocketRoom(tmp string) error {
	if n := len(filepath.Join(tmp, srtSocket)); n > 107 {
		return fmt.Errorf("the sandbox cannot start here: its socket path in %s is %d bytes long, and 107 is the most", tmp, n)
	}
	return nil
}

func execWalledCommand(ctx context.Context, cfg WalledRunnerConfig, script, node, specFile, dir, ownDir, prompt string) (Answer, error) {
	if cfg.Limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cfg.Limit)
		defer cancel()
	}
	targetArgs, stdinText, lastMsgFile := walledTargetArgs(cfg, dir, ownDir, prompt)
	args := append([]string{script, "--spec", specFile, "--"}, targetArgs...)
	cmd := exec.CommandContext(ctx, node, args...)
	cmd.Dir = dir
	cmd.Env = walledRunnerEnv(cfg, ownDir)
	cmd.WaitDelay = 10 * time.Second
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	runErr := cmd.Run()
	lastMsg := readOptionalFile(lastMsgFile)
	return parseWalledAnswer(cfg.SDK, out.Bytes(), errOut.String(), lastMsg, runErr)
}

func reserveSpecFile(parent string) (string, error) {
	f, err := os.CreateTemp(parent, ".srt-spec-*.json")
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

func writeWalledSpecFile(path string, spec *walls.SrtSpec) error {
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

func prepareWalledStateDir(sdk, home, ownDir string) error {
	dirs := []string{walledTmp(ownDir)}
	switch sdk {
	case store.SDKAntigravity, store.SDKOpenCode:
		dirs = append(dirs,
			filepath.Join(ownDir, "xdg-data"),
			filepath.Join(ownDir, "xdg-state"),
			filepath.Join(ownDir, "xdg-cache"),
		)
	case store.SDKCodex:
		dirs = append(dirs, filepath.Join(ownDir, "codex"))
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("creating sandbox subdir %s: %w", d, err)
		}
	}
	if sdk == store.SDKCodex && home != "" {
		return seedWalledCodexAuth(home, ownDir)
	}
	return nil
}

func seedWalledCodexAuth(home, ownDir string) error {
	root, err := os.OpenRoot(filepath.Join(ownDir, "codex"))
	if err != nil {
		return fmt.Errorf("opening sandbox codex dir: %w", err)
	}
	defer root.Close()
	srcDir := filepath.Join(home, ".codex")
	for _, name := range []string{"auth.json", "models_cache.json"} {
		if err := copySeedFile(root, filepath.Join(srcDir, name), name); err != nil {
			return err
		}
	}
	return nil
}

func copySeedFile(root *os.Root, src, name string) error {
	data, ok, err := readSeedFile(src, name)
	if err != nil || !ok {
		return err
	}
	return writeRootAtomic(root, name, data)
}

func readSeedFile(src, name string) ([]byte, bool, error) {
	fi, err := os.Stat(src)
	if errors.Is(err, os.ErrNotExist) || (err == nil && fi.IsDir()) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("stat %s: %w", name, err)
	}
	data, err := os.ReadFile(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading %s: %w", name, err)
	}
	return data, true, nil
}

func writeRootAtomic(root *os.Root, name string, data []byte) error {
	var rb [8]byte
	if _, err := rand.Read(rb[:]); err != nil {
		return err
	}
	tmp := fmt.Sprintf(".%s.%s.tmp", name, hex.EncodeToString(rb[:]))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = root.Remove(tmp)
		return errors.Join(werr, cerr)
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return nil
}

func buildWalledSrtSpec(cfg WalledRunnerConfig, dir, ownDir, specFile string) (*walls.SrtSpec, error) {
	domains := cfg.AllowedDomains
	if len(domains) == 0 {
		domains = walledAllowedDomains(cfg.SDK)
	}
	spec := &walls.SrtSpec{
		AllowWrite:          walledAllowWrite(cfg.SDK, dir, ownDir),
		DenyWrite:           walledDenyWrite(cfg.Home),
		DenyRead:            walledDenyRead(cfg, dir, ownDir, specFile),
		AllowPublicInternet: false,
		AllowedDomains:      domains,
		AllowAllUnixSockets: runtime.GOOS == "linux",
		IgnoreViolations:    walls.SrtIgnoreViolations(cfg.Home),
		CheckReadOnlyDir:    cfg.Home,
		CheckHiddenPaths:    walledHiddenChecks(cfg),
	}
	if err := spec.OpenDaemonDirs(dir, ownDir); err != nil {
		return nil, err
	}
	spec.Normalize()
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	return spec, nil
}

func walledAllowWrite(sdk, dir, ownDir string) []string {
	out := []string{dir, ownDir, walledTmp(ownDir)}
	switch sdk {
	case store.SDKAntigravity, store.SDKOpenCode:
		out = append(out,
			filepath.Join(ownDir, "xdg-data"),
			filepath.Join(ownDir, "xdg-state"),
			filepath.Join(ownDir, "xdg-cache"),
		)
	case store.SDKCodex:
		out = append(out, filepath.Join(ownDir, "codex"))
	}
	return out
}

func walledDenyWrite(home string) []string {
	if home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".claude"),
		filepath.Join(home, ".claude.json"),
		filepath.Join(home, ".config"),
		filepath.Join(home, "go"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".gnupg"),
		filepath.Join(home, ".gemini"),
		filepath.Join(home, ".codex"),
		filepath.Join(home, ".local", "share", "opencode"),
	}
}

func walledDenyRead(cfg WalledRunnerConfig, dir, ownDir, specFile string) []string {
	deny := append([]string(nil), cfg.DenyRead...)
	deny = append(deny, "/tmp", specFile)
	if rp, err := filepath.EvalSymlinks(filepath.Dir(specFile)); err == nil {
		realSpec := filepath.Join(rp, filepath.Base(specFile))
		if realSpec != specFile {
			deny = append(deny, realSpec)
		}
	}
	if cfg.Home != "" {
		deny = append(deny,
			filepath.Join(cfg.Home, ".ssh"),
			filepath.Join(cfg.Home, ".aws"),
			filepath.Join(cfg.Home, ".gnupg"),
			filepath.Join(cfg.Home, ".config", "ccmux"),
			filepath.Join(cfg.Home, ".config", "ccmuxd"),
			filepath.Join(cfg.Home, ".config", "gh"),
			filepath.Join(cfg.Home, ".config", "opencode"),
			filepath.Join(cfg.Home, ".local", "share", "opencode"),
			filepath.Join(cfg.Home, ".codex"),
			filepath.Join(cfg.Home, ".claude"),
			filepath.Join(cfg.Home, ".claude.json"),
			filepath.Join(cfg.Home, ".claude", "settings.json"),
		)
		if cfg.SDK != store.SDKAntigravity {
			deny = append(deny, filepath.Join(cfg.Home, ".gemini"))
		}
	}
	if !pathInside(dir, "/ext/projects") && !pathInside(ownDir, "/ext/projects") {
		deny = append(deny, "/ext/projects")
	}
	return deny
}

func walledHiddenChecks(cfg WalledRunnerConfig) []string {
	out := append([]string(nil), cfg.CheckHidden...)
	if cfg.Home != "" {
		out = append(out,
			filepath.Join(cfg.Home, ".ssh"),
			filepath.Join(cfg.Home, ".aws"),
			filepath.Join(cfg.Home, ".gnupg"),
			filepath.Join(cfg.Home, ".claude.json"),
			filepath.Join(cfg.Home, ".claude", "settings.json"),
		)
	}
	return out
}

func pathInside(path, ancestor string) bool {
	cp := filepath.Clean(path)
	ca := filepath.Clean(ancestor)
	return cp == ca || strings.HasPrefix(cp, ca+string(filepath.Separator))
}

func walledAllowedDomains(sdk string) []string {
	switch sdk {
	case store.SDKAntigravity:
		return []string{
			"*.googleapis.com:443",
			"*.google.com:443",
			"*.gstatic.com:443",
		}
	case store.SDKCodex:
		return []string{
			"api.openai.com:443",
			"auth.openai.com:443",
			"chatgpt.com:443",
			"*.chatgpt.com:443",
			"*.openai.com:443",
		}
	case store.SDKOpenCode:
		return []string{
			"opencode.ai:443",
			"*.opencode.ai:443",
			"models.dev:443",
			"api.anthropic.com:443",
			"api.openai.com:443",
			"*.openai.com:443",
			"*.googleapis.com:443",
			"openrouter.ai:443",
			"*.openrouter.ai:443",
		}
	default:
		return nil
	}
}

func walledTargetArgs(cfg WalledRunnerConfig, dir, ownDir, prompt string) (args []string, stdinText, lastMsgFile string) {
	switch cfg.SDK {
	case store.SDKAntigravity:
		args = []string{
			cfg.Binary, "-p", prompt,
			"--output-format", "json",
			"--mode", "accept-edits",
			"--disable-slash-commands",
			"--no-server",
			"--log-file", filepath.Join(ownDir, "agy.log"),
		}
		if cfg.Model != "" {
			args = append(args, "--model", cfg.Model)
		}
		return args, "", ""
	case store.SDKCodex:
		lastMsgFile = filepath.Join(ownDir, "last-message.txt")
		args = []string{
			cfg.Binary, "exec",
			"--skip-git-repo-check",
			"--ephemeral",
			"--ignore-user-config",
			"--ignore-rules",
			"--color", "never",
			"--sandbox", "workspace-write",
			"--json",
			"-C", dir,
			"-o", lastMsgFile,
		}
		if cfg.Model != "" {
			args = append(args, "--model", cfg.Model)
		}
		args = append(args, "-")
		return args, prompt, lastMsgFile
	case store.SDKOpenCode:
		args = []string{cfg.Binary, "run", "--standalone", "--auto", "--format", "json"}
		if cfg.Model != "" {
			args = append(args, "--model", cfg.Model)
		}
		args = append(args, prompt)
		return args, "", ""
	default:
		return nil, "", ""
	}
}

func walledRunnerEnv(cfg WalledRunnerConfig, ownDir string) []string {
	out := make([]string, 0, len(cfg.Env)+6)
	for _, kv := range cfg.Env {
		if dropWalledEnv(kv) {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "TMPDIR="+walledTmp(ownDir))
	switch cfg.SDK {
	case store.SDKAntigravity, store.SDKOpenCode:
		out = append(out,
			walls.EnvXDGDataHome+"="+filepath.Join(ownDir, "xdg-data"),
			walls.EnvXDGStateHome+"="+filepath.Join(ownDir, "xdg-state"),
			walls.EnvXDGCacheHome+"="+filepath.Join(ownDir, "xdg-cache"),
		)
	case store.SDKCodex:
		out = append(out, walls.EnvCodexHome+"="+filepath.Join(ownDir, "codex"))
	}
	return out
}

func dropWalledEnv(kv string) bool {
	for _, prefix := range []string{
		"TMPDIR=", "XDG_DATA_HOME=", "XDG_STATE_HOME=", "XDG_CACHE_HOME=",
		"CODEX_HOME=", "CODEX_CONFIG=", "OPENCODE_CONFIG_CONTENT=",
		"ANTHROPIC_BASE_URL=", "CLAUDE_CODE_", "CCMUX_", "CLAUDE_PEERS_",
		"GITHUB_TOKEN=", "GH_TOKEN=", "SSH_AUTH_SOCK=", "MODEL_PROVIDER=",
	} {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}

func readOptionalFile(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

type walledJSONResult struct {
	Result       *string `json:"result"`
	Response     *string `json:"response"`
	Text         *string `json:"text"`
	Content      *string `json:"content"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	CostUSD      float64 `json:"cost_usd"`
	IsError      bool    `json:"is_error"`
	Subtype      string  `json:"subtype"`
	Error        any     `json:"error"`
}

func parseWalledAnswer(sdk string, out []byte, errOut, lastMsg string, runErr error) (Answer, error) {
	ans, isErr, parsed, errText := decodeWalledOutput(out)
	if lastMsg != "" {
		ans.Text = lastMsg
		parsed = true
	}
	why := firstNonEmpty(errText, ans.Text, lastLine(errOut+"\n"+string(out)))
	switch {
	case runErr != nil:
		return ans, fmt.Errorf("%s: %w: %s", sdk, runErr, why)
	case isErr:
		return ans, fmt.Errorf("%s: %s", sdk, why)
	case !parsed:
		ans = Answer{Text: strings.TrimSpace(string(out))}
		log.Printf("memory tidy: %s's answer is not the JSON it should be, so its cost is not known", sdk)
	}
	// The prompt asks for an answer. None means no turn ran, whatever the
	// exit status says: the night failed, and its conversations are read
	// again the next one.
	if strings.TrimSpace(ans.Text) == "" {
		return ans, fmt.Errorf("%s: ended without an answer: %s", sdk, lastLine(errOut+"\n"+string(out)))
	}
	return ans, nil
}

func decodeWalledOutput(out []byte) (ans Answer, isErr, parsed bool, errText string) {
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 {
		return Answer{}, false, false, ""
	}
	if a, ie, ok, et := decodeSingleJSON(trimmed); ok {
		return a, ie, true, et
	}
	return decodeJSONL(trimmed)
}

func decodeSingleJSON(data []byte) (ans Answer, isErr, ok bool, errText string) {
	var r walledJSONResult
	if json.Unmarshal(data, &r) != nil {
		return Answer{}, false, false, ""
	}
	text := firstStringPtr(r.Result, r.Response, r.Text, r.Content)
	et := stringifyErrorField(r.Error)
	if text == "" && r.Subtype == "" && !r.IsError && et == "" && r.TotalCostUSD == 0 && r.CostUSD == 0 {
		return Answer{}, false, false, ""
	}
	cost := r.TotalCostUSD
	if cost == 0 {
		cost = r.CostUSD
	}
	return Answer{Text: text, CostUSD: cost}, r.IsError || et != "", true, firstNonEmpty(et, r.Subtype)
}

func decodeJSONL(data []byte) (ans Answer, isErr, ok bool, errText string) {
	var texts []string
	var errMsg string
	for _, rawLine := range bytes.Split(data, []byte("\n")) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var ev map[string]any
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		ok = true
		collectJSONLEvent(ev, &texts, &ans.CostUSD, &isErr, &errMsg)
	}
	ans.Text = strings.TrimSpace(strings.Join(texts, "\n"))
	return ans, isErr, ok, errMsg
}

func collectJSONLEvent(ev map[string]any, texts *[]string, cost *float64, isErr *bool, errMsg *string) {
	if c := extractCost(ev); c > 0 {
		*cost = c
	}
	if t := extractEventText(ev); t != "" {
		*texts = append(*texts, t)
	}
	if msg, failed := extractEventError(ev); failed {
		*isErr = true
		if msg != "" {
			*errMsg = msg
		}
	}
}

func extractCost(ev map[string]any) float64 {
	for _, k := range []string{"total_cost_usd", "cost_usd", "cost"} {
		if v, ok := ev[k].(float64); ok && v > 0 {
			return v
		}
	}
	return 0
}

func extractEventText(ev map[string]any) string {
	for _, k := range []string{"result", "response", "text"} {
		if s := stringField(ev, k); s != "" {
			return s
		}
	}
	if t := extractItemText(ev); t != "" {
		return t
	}
	if part, ok := ev["part"].(map[string]any); ok {
		return stringField(part, "text")
	}
	return ""
}

func extractItemText(ev map[string]any) string {
	item, ok := ev["item"].(map[string]any)
	if !ok {
		return ""
	}
	typ := stringField(item, "type")
	if typ != "agent_message" && typ != "message" {
		return ""
	}
	return stringField(item, "text")
}

func extractEventError(ev map[string]any) (string, bool) {
	if b, ok := ev["is_error"].(bool); ok && b {
		return firstNonEmpty(stringifyErrorField(ev["error"]), stringField(ev, "message")), true
	}
	if typ, _ := ev["type"].(string); typ == "error" || typ == "turn.failed" {
		return firstNonEmpty(stringifyErrorField(ev["error"]), stringField(ev, "message")), true
	}
	if et := stringifyErrorField(ev["error"]); et != "" {
		return et, true
	}
	return "", false
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func stringifyErrorField(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case map[string]any:
		return firstNonEmpty(stringField(x, "message"), stringField(x, "error"))
	default:
		return ""
	}
}

func firstStringPtr(ptrs ...*string) string {
	for _, p := range ptrs {
		if p != nil && *p != "" {
			return *p
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
