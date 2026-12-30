package walls

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// LoopbackPortMap forwards sandbox 127.0.0.1:LocalPort to host
// 127.0.0.1:HostPort via srtwrap's socat loopback proxy (used for dynamic
// host-side forwarders such as same-window sibling dev-mux bridges).
type LoopbackPortMap struct {
	LocalPort int `json:"localPort"`
	HostPort  int `json:"hostPort"`
}

// SrtSpec is the JSON sandbox specification consumed by the bundled srtwrap
// Node wrapper (daemon/internal/agent/srtwrap/config.mjs).
type SrtSpec struct {
	AllowWrite          []string `json:"allowWrite,omitempty"`
	DenyRead            []string `json:"denyRead,omitempty"`
	DenyWrite           []string `json:"denyWrite,omitempty"`
	AllowRead           []string `json:"allowRead,omitempty"`
	AllowPublicInternet bool     `json:"allowPublicInternet"`
	GitHubPush          bool     `json:"githubPush,omitempty"`
	// ClaudeLoginFile is the person's Claude login, which srtwrap reads on
	// the host and puts on the Artifact addresses only (srtwrap/claude.mjs).
	ClaudeLoginFile           string              `json:"claudeLoginFile,omitempty"`
	AllowSSHAgent             bool                `json:"allowSSHAgent,omitempty"`
	SSHAgentSockets           []string            `json:"sshAgentSockets,omitempty"`
	AllowedLoopbackPorts      []int               `json:"allowedLoopbackPorts,omitempty"`
	LoopbackPortMaps          []LoopbackPortMap   `json:"loopbackPortMaps,omitempty"`
	AllowedHosts              []string            `json:"allowedHosts,omitempty"`
	AllowedDomains            []string            `json:"allowedDomains,omitempty"`
	DeniedDomains             []string            `json:"deniedDomains,omitempty"`
	AllowUnixSockets          []string            `json:"allowUnixSockets,omitempty"`
	AllowAllUnixSockets       bool                `json:"allowAllUnixSockets,omitempty"`
	AllowGitConfig            bool                `json:"allowGitConfig,omitempty"`
	AllowNestedUserNamespaces bool                `json:"allowNestedUserNamespaces,omitempty"`
	IgnoreViolations          map[string][]string `json:"ignoreViolations,omitempty"`
	ControlSocket             string              `json:"controlSocket,omitempty"`
	DevMuxSocket              string              `json:"devMuxSocket,omitempty"`
	ViolationLog              string              `json:"violationLog,omitempty"`
	CheckWriteDir             string              `json:"checkWriteDir,omitempty"`
	CheckWriteDirs            []string            `json:"checkWriteDirs,omitempty"`
	CheckReadOnlyDir          string              `json:"checkReadOnlyDir,omitempty"`
	CheckHiddenPaths          []string            `json:"checkHiddenPaths,omitempty"`
	BwrapPath                 string              `json:"bwrapPath,omitempty"`
	SocatPath                 string              `json:"socatPath,omitempty"`
}

// Harness environment variable names used to keep per-session state and shared
// walled caches out of the user's home folders (Phase 1 caches; Phase 2
// OpenCode and Codex sessions).
const (
	EnvXDGDataHome  = "XDG_DATA_HOME"
	EnvXDGStateHome = "XDG_STATE_HOME"
	EnvXDGCacheHome = "XDG_CACHE_HOME"
	EnvCodexHome    = "CODEX_HOME"
	EnvGoCache      = "GOCACHE"
	EnvGoModCache   = "GOMODCACHE"
	EnvNPMConfigDir = "NPM_CONFIG_CACHE"
	EnvUVCacheDir   = "UV_CACHE_DIR"
	EnvPipCacheDir  = "PIP_CACHE_DIR"
)

// OpenDaemonDirs opens folders the daemon made itself for a walled session
// (its state, its caches), and has the self-check refuse the start when one
// of them is not writable inside.
//
// srt drops an allowed folder, without a word, when its path goes through a
// link: whoever can write the link could point it anywhere. On a host where
// ~/.local is a link that is all of the daemon's state. So a link ABOVE the
// folder is resolved here, which is safe only because no walled session can
// write where the daemon keeps these. Never use it for a folder in a repo or
// one a person named: a session could swap a link there and have its next
// start open the target. The folder's own name is not resolved either.
func (s *SrtSpec) OpenDaemonDirs(dirs ...string) error {
	for _, dir := range dirs {
		parent, err := filepath.EvalSymlinks(filepath.Dir(dir))
		if err != nil {
			return fmt.Errorf("a folder of its walls: %w", err)
		}
		real := filepath.Join(parent, filepath.Base(dir))
		s.AllowWrite = append(s.AllowWrite, real)
		s.CheckWriteDirs = append(s.CheckWriteDirs, real)
	}
	return nil
}

// Normalize cleans, deduplicates, and sorts path and port slices in place so
// identical specs serialize deterministically.
func (s *SrtSpec) Normalize() {
	s.AllowWrite = clean(s.AllowWrite)
	s.DenyRead = clean(s.DenyRead)
	s.DenyWrite = clean(s.DenyWrite)
	s.AllowRead = clean(s.AllowRead)
	s.AllowUnixSockets = clean(s.AllowUnixSockets)
	s.CheckHiddenPaths = clean(s.CheckHiddenPaths)
	s.CheckWriteDirs = clean(s.CheckWriteDirs)
	s.AllowedLoopbackPorts = uniquePorts(s.AllowedLoopbackPorts)
	s.LoopbackPortMaps = uniquePortMaps(s.LoopbackPortMaps)
	s.AllowedHosts = uniqueStrings(s.AllowedHosts)
	s.AllowedDomains = uniqueStrings(s.AllowedDomains)
	s.DeniedDomains = uniqueStrings(s.DeniedDomains)
	if s.ControlSocket != "" {
		s.ControlSocket = filepath.Clean(s.ControlSocket)
	}
	if s.DevMuxSocket != "" {
		s.DevMuxSocket = filepath.Clean(s.DevMuxSocket)
	}
	if s.ViolationLog != "" {
		s.ViolationLog = filepath.Clean(s.ViolationLog)
	}
	if s.CheckWriteDir != "" {
		s.CheckWriteDir = filepath.Clean(s.CheckWriteDir)
	}
	if s.CheckReadOnlyDir != "" {
		s.CheckReadOnlyDir = filepath.Clean(s.CheckReadOnlyDir)
	}
}

// Validate checks invariants that srtwrap/config.mjs enforces at startup.
func (s SrtSpec) Validate() error {
	if err := validatePathLists(map[string][]string{
		"allowWrite":       s.AllowWrite,
		"denyRead":         s.DenyRead,
		"denyWrite":        s.DenyWrite,
		"allowRead":        s.AllowRead,
		"allowUnixSockets": s.AllowUnixSockets,
		"checkHiddenPaths": s.CheckHiddenPaths,
		"checkWriteDirs":   s.CheckWriteDirs,
	}); err != nil {
		return err
	}
	if err := validateOptionalPaths(map[string]string{
		"controlSocket":    s.ControlSocket,
		"devMuxSocket":     s.DevMuxSocket,
		"violationLog":     s.ViolationLog,
		"checkWriteDir":    s.CheckWriteDir,
		"checkReadOnlyDir": s.CheckReadOnlyDir,
		"claudeLoginFile":  s.ClaudeLoginFile,
	}); err != nil {
		return err
	}
	if err := validateLoopbackPorts(s.AllowedLoopbackPorts); err != nil {
		return err
	}
	if err := validateLoopbackPortMaps(s.AllowedLoopbackPorts, s.LoopbackPortMaps); err != nil {
		return err
	}
	if s.ControlSocket != "" && slices.Contains(clean(s.AllowUnixSockets), filepath.Clean(s.ControlSocket)) {
		return errors.New("controlSocket must stay host-side and must not appear in allowUnixSockets")
	}
	if s.ControlSocket != "" && s.DevMuxSocket != "" && filepath.Clean(s.ControlSocket) == filepath.Clean(s.DevMuxSocket) {
		return errors.New("devMuxSocket must not equal controlSocket")
	}
	return nil
}

func validatePathLists(lists map[string][]string) error {
	for field, list := range lists {
		for _, p := range list {
			if err := validateAbsNoNul(field, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateOptionalPaths(paths map[string]string) error {
	for field, p := range paths {
		if p != "" {
			if err := validateAbsNoNul(field, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateLoopbackPorts(ports []int) error {
	for _, port := range ports {
		if port < 1 || port > 65535 {
			return fmt.Errorf("allowedLoopbackPorts entry out of range: %d", port)
		}
	}
	return nil
}

func validateLoopbackPortMaps(direct []int, maps []LoopbackPortMap) error {
	seen := make(map[int]bool, len(direct)+len(maps))
	for _, p := range direct {
		seen[p] = true
	}
	for _, m := range maps {
		if m.LocalPort < 1 || m.LocalPort > 65535 || m.HostPort < 1 || m.HostPort > 65535 {
			return fmt.Errorf("loopbackPortMaps entry out of range: %+v", m)
		}
		if seen[m.LocalPort] {
			return fmt.Errorf("loopbackPortMaps localPort collides or duplicates: %d", m.LocalPort)
		}
		seen[m.LocalPort] = true
	}
	return nil
}

func uniquePortMaps(maps []LoopbackPortMap) []LoopbackPortMap {
	if len(maps) == 0 {
		return nil
	}
	seen := make(map[LoopbackPortMap]bool, len(maps))
	out := make([]LoopbackPortMap, 0, len(maps))
	for _, m := range maps {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LocalPort != out[j].LocalPort {
			return out[i].LocalPort < out[j].LocalPort
		}
		return out[i].HostPort < out[j].HostPort
	})
	return out
}

func validateAbsNoNul(field, p string) error {
	if p == "" || strings.ContainsRune(p, '\x00') || !filepath.IsAbs(p) {
		return fmt.Errorf("%s entry must be an absolute path without NUL bytes: %q", field, p)
	}
	return nil
}

func uniquePorts(ports []int) []int {
	if len(ports) == 0 {
		return nil
	}
	seen := make(map[int]bool, len(ports))
	out := make([]int, 0, len(ports))
	for _, p := range ports {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Ints(out)
	return out
}

func uniqueStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// SrtClaudeWrite returns the writable paths for a Claude Code session behind
// srt: ~/.claude/projects (so conversations and memory persist) and the
// session's own state folder. Never opens ~/.claude wholesale, ~/.claude.json,
// ~/.claude/.credentials.json, or shared hook/snapshot folders.
func SrtClaudeWrite(home, ownDir string) []string {
	var out []string
	if home != "" {
		out = append(out, filepath.Join(home, ".claude", claudeData))
	}
	if ownDir != "" {
		out = append(out, ownDir)
	}
	return clean(out)
}

// SrtClaudeDenyWrite returns the Claude Code config and credential paths sealed
// against writes inside srt (defense in depth even if ExtraWrite opens a parent).
func SrtClaudeDenyWrite(home string) []string {
	if home == "" {
		return nil
	}
	out := append(claudeConfig(home), filepath.Join(home, ".claude", ".credentials.json"))
	return clean(out)
}

// SrtAntigravityWrite returns the writable paths for an Antigravity session
// behind srt: ~/.gemini/antigravity-cli/brain (plus conversations and runtime
// scratch subdirs) and the session's own state folder. Never opens ~/.gemini,
// ~/.gemini/config, settings.json, or antigravity-oauth-token.
func SrtAntigravityWrite(home, ownDir string) []string {
	var out []string
	if home != "" {
		cli := filepath.Join(home, ".gemini", "antigravity-cli")
		out = append(out, filepath.Join(cli, agyData))
		for _, sub := range agyPrivate {
			out = append(out, filepath.Join(cli, sub))
		}
	}
	if ownDir != "" {
		out = append(out, ownDir)
	}
	return clean(out)
}

// SrtAntigravityDenyWrite returns the Antigravity config and token paths sealed
// against writes inside srt.
func SrtAntigravityDenyWrite(home string) []string {
	if home == "" {
		return nil
	}
	return clean(agyConfig(home))
}

// SrtOpenCodeWrite returns the writable paths for an OpenCode session behind
// srt: ownDir and its per-session XDG data, state, and cache folders. Never
// opens home, ~/.config, ~/.local, or ~/.cache.
func SrtOpenCodeWrite(home, ownDir string) []string {
	if ownDir == "" {
		return nil
	}
	return clean([]string{
		ownDir,
		filepath.Join(ownDir, "xdg-data"),
		filepath.Join(ownDir, "xdg-state"),
		filepath.Join(ownDir, "xdg-cache"),
	})
}

// SrtOpenCodeDenyWrite returns OpenCode config and host-data paths sealed
// against writes inside srt (defense in depth).
func SrtOpenCodeDenyWrite(home string) []string {
	if home == "" {
		return nil
	}
	return clean([]string{
		filepath.Join(home, ".config", "opencode"),
		filepath.Join(home, ".local", "share", "opencode"),
	})
}

// SrtOpenCodeEnv returns per-session XDG overrides that redirect OpenCode's
// writable data, state, and cache directories into ownDir.
func SrtOpenCodeEnv(ownDir string) map[string]string {
	if ownDir == "" {
		return nil
	}
	return map[string]string{
		EnvXDGDataHome:  filepath.Join(ownDir, "xdg-data"),
		EnvXDGStateHome: filepath.Join(ownDir, "xdg-state"),
		EnvXDGCacheHome: filepath.Join(ownDir, "xdg-cache"),
	}
}

// SrtCodexWrite returns the writable paths for a Codex session behind srt:
// ownDir and its per-session CODEX_HOME folder. Never opens home or ~/.codex.
func SrtCodexWrite(home, ownDir string) []string {
	if ownDir == "" {
		return nil
	}
	return clean([]string{
		ownDir,
		filepath.Join(ownDir, "codex"),
	})
}

// SrtCodexDenyWrite returns Codex config/auth paths sealed against writes
// inside srt (defense in depth).
func SrtCodexDenyWrite(home string) []string {
	if home == "" {
		return nil
	}
	return clean([]string{filepath.Join(home, ".codex")})
}

// SrtCodexEnv returns the CODEX_HOME override that keeps Codex session state
// inside ownDir.
func SrtCodexEnv(ownDir string) map[string]string {
	if ownDir == "" {
		return nil
	}
	return map[string]string{
		EnvCodexHome: filepath.Join(ownDir, "codex"),
	}
}

// FormatSrtShellCommand renders a POSIX shell command line that launches cmd
// through srtwrap (node <script> --spec <specFile> -- sh -c <cmd>) with any
// per-pane environment overrides prefixed via env.
func FormatSrtShellCommand(node, script, specFile, cmd string, env map[string]string) string {
	var parts []string
	if len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts = append(parts, "env")
		for _, k := range keys {
			parts = append(parts, shellQuote(k+"="+env[k]))
		}
	}
	parts = append(parts,
		shellQuote(node),
		shellQuote(script),
		"--spec", shellQuote(specFile),
		"--", "sh", "-c", shellQuote(cmd),
	)
	return strings.Join(parts, " ")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SrtCacheEnv returns environment overrides that direct build/package caches
// (Go, npm, uv, pip, XDG) into the shared walled-caches folder so the user's
// own ~/go/pkg/mod, ~/.cache, and ~/.npm remain read-only.
func SrtCacheEnv(cachesDir string) map[string]string {
	if cachesDir == "" {
		return nil
	}
	return map[string]string{
		EnvGoCache:      filepath.Join(cachesDir, "go-build"),
		EnvGoModCache:   filepath.Join(cachesDir, "go-mod"),
		EnvNPMConfigDir: filepath.Join(cachesDir, "npm"),
		EnvXDGCacheHome: filepath.Join(cachesDir, "xdg-cache"),
		EnvUVCacheDir:   filepath.Join(cachesDir, "uv"),
		EnvPipCacheDir:  filepath.Join(cachesDir, "pip"),
	}
}

// SrtWorktree returns the allowWrite and denyWrite paths for a git worktree
// under srt, matching WorktreeWalls: the worktree itself, its worktrees/<name>
// admin dir, and only objects, refs, and logs of the common .git dir. Never
// opens .git/hooks, .git/config, or the repo's main folder.
func SrtWorktree(worktree string) (allowWrite, denyWrite []string, err error) {
	git, err := GitOf(worktree)
	if err != nil {
		return nil, nil, err
	}
	if git.Dir == git.Common {
		return nil, nil, fmt.Errorf("%s is a repo's own folder, not a worktree: a session is walled into a worktree only", worktree)
	}
	allowWrite = clean([]string{
		worktree,
		git.Dir,
		filepath.Join(git.Common, "objects"),
		filepath.Join(git.Common, "refs"),
		filepath.Join(git.Common, "logs"),
	})
	denyWrite = clean([]string{
		filepath.Join(worktree, ".git"),
		filepath.Join(git.Dir, "commondir"),
		filepath.Join(git.Dir, "gitdir"),
		filepath.Join(git.Dir, "config.worktree"),
		filepath.Join(git.Common, "hooks"),
		filepath.Join(git.Common, "config"),
	})
	return allowWrite, denyWrite, nil
}

// SrtRepoStandardWrite returns the writable paths for a Standard-mode repo
// session or co-worker: the repo folder itself, <repo>/.ccmux/docs, the repo's
// optional window shared/<repo> folder, and its git metadata. Main repos open
// git.Common (with sensitive subpaths sealed in SrtRepoStandardDenyWrite);
// linked worktrees open only git.Dir plus objects/refs/logs (matching
// SrtWorktree) so git.Common/worktrees is never writable for existing or future
// sibling worktrees.
func SrtRepoStandardWrite(repo, sharedRepoDir string) ([]string, error) {
	out := []string{repo, filepath.Join(repo, ".ccmux", "docs")}
	if sharedRepoDir != "" {
		out = append(out, sharedRepoDir)
	}
	git, hasGit, err := repoGitIfPresent(repo)
	if err != nil {
		return nil, err
	}
	if hasGit {
		if git.Dir == git.Common {
			out = append(out, git.Common)
		} else {
			out = append(out,
				git.Dir,
				filepath.Join(git.Common, "objects"),
				filepath.Join(git.Common, "refs"),
				filepath.Join(git.Common, "logs"),
			)
		}
	}
	return clean(out), nil
}

func unlinkEmptyPlaceholder(path string) error {
	err := syscall.Unlink(path)
	if err == nil || errors.Is(err, syscall.ENOENT) {
		return nil
	}
	if fi, serr := os.Lstat(path); serr == nil && fi.IsDir() {
		return nil
	}
	return err
}

func mkdirInRoot(root *os.Root, name string) error {
	err := root.Mkdir(name, 0o755)
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		if cur, lerr := root.Lstat(name); lerr == nil && cur.IsDir() {
			return nil
		}
	}
	return err
}

// ensureGitSealedDir makes sure dir exists as a real directory before srt
// puts it in denyWrite. Without a directory on disk, bwrap creates a 0-byte
// regular file as its mount point for --ro-bind /dev/null <dir>, which then
// breaks git commands (like `git worktree add`) that expect a directory there.
// Uses os.OpenRoot + Mkdir (never MkdirAll) so a raced symlink is never
// followed; a 0-byte regular file left by an earlier sandbox run is unlinked
// and replaced with a directory, while non-empty files or symlinks fail closed.
func ensureGitSealedDir(dir string) error {
	parent, name := filepath.Dir(dir), filepath.Base(dir)
	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer root.Close()
	fi, err := root.Lstat(name)
	if err == nil {
		if fi.IsDir() {
			return nil
		}
		if !fi.Mode().IsRegular() || fi.Size() != 0 {
			return fmt.Errorf("%s exists and is not a directory", dir)
		}
		if err := unlinkEmptyPlaceholder(dir); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return mkdirInRoot(root, name)
}

// SrtRepoStandardDenyWrite returns the paths sealed read-only inside a
// Standard-mode repo: .git/hooks, .git/config, .git/config.worktree,
// .git/modules, plus .git/worktrees and .git/commondir on main repos (and
// <repo>/.git whenever it is a gitdir pointer file rather than a directory).
// Ensures .git/hooks, .git/modules, and (on main repos) .git/worktrees exist
// as real directories and .git/commondir exists as "." before sealing so bwrap
// never creates 0-byte file mount points over them.
func SrtRepoStandardDenyWrite(repo string) ([]string, error) {
	git, hasGit, err := repoGitIfPresent(repo)
	if err != nil {
		return nil, err
	}
	if !hasGit {
		return clean([]string{
			filepath.Join(repo, ".git", "hooks"),
			filepath.Join(repo, ".git", "config"),
			filepath.Join(repo, ".git", "config.worktree"),
			filepath.Join(repo, ".git", "commondir"),
			filepath.Join(repo, ".git", "modules"),
			filepath.Join(repo, ".git", "worktrees"),
		}), nil
	}
	hooks := filepath.Join(git.Common, "hooks")
	if err := ensureGitSealedDir(hooks); err != nil {
		return nil, fmt.Errorf("%s has no hooks folder to seal, and none could be made: %w", repo, err)
	}
	modules := filepath.Join(git.Common, "modules")
	if err := ensureGitSealedDir(modules); err != nil {
		return nil, fmt.Errorf("%s has no modules folder to seal, and none could be made: %w", repo, err)
	}
	deny := []string{
		hooks,
		filepath.Join(git.Common, "config"),
		filepath.Join(git.Common, "config.worktree"),
		modules,
	}
	if git.Dir == git.Common {
		worktrees := filepath.Join(git.Common, "worktrees")
		if err := ensureGitSealedDir(worktrees); err != nil {
			return nil, fmt.Errorf("%s has no worktrees folder to seal, and none could be made: %w", repo, err)
		}
		commondir, err := ensureGitMainCommonDir(git.Common)
		if err != nil {
			return nil, fmt.Errorf("%s has no commondir file to seal, and none could be made: %w", repo, err)
		}
		deny = append(deny, worktrees, commondir)
		if filepath.Clean(git.Dir) != filepath.Clean(filepath.Join(repo, ".git")) {
			deny = append(deny, filepath.Join(repo, ".git"))
		}
	} else {
		deny = append(deny,
			filepath.Join(repo, ".git"),
			filepath.Join(git.Dir, "commondir"),
			filepath.Join(git.Dir, "gitdir"),
			filepath.Join(git.Dir, "config.worktree"),
		)
	}
	return clean(deny), nil
}

func repoGitIfPresent(repo string) (Git, bool, error) {
	if _, err := os.Lstat(filepath.Join(repo, ".git")); err != nil {
		if os.IsNotExist(err) {
			return Git{}, false, nil
		}
		return Git{}, false, err
	}
	git, err := GitOf(repo)
	if err != nil {
		return Git{}, false, err
	}
	return git, true, nil
}

// SrtRepoEnvDenyRead returns existing .env and .env.* files directly under
// repo to add to DenyRead when DenyRepoEnv is enabled. Non-ENOENT read errors
// fail closed instead of silently starting with .env files exposed.
func SrtRepoEnvDenyRead(repo string) ([]string, error) {
	entries, err := os.ReadDir(repo)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read repo %s for .env denyRead: %w", repo, err)
	}
	var out []string
	for _, entry := range entries {
		name := entry.Name()
		if name == ".env" || strings.HasPrefix(name, ".env.") {
			out = append(out, filepath.Join(repo, name))
		}
	}
	return clean(out), nil
}

var sshPrivateKeyNames = []string{
	"id_rsa",
	"id_ed25519",
	"id_ecdsa",
	"id_dsa",
	"id_xmss",
	"id_ed25519_sk",
	"id_ecdsa_sk",
	"identity",
	"authorized_keys",
}

// SrtSSHAgentDenyRead returns the paths inside ~/.ssh that must remain denied
// under sshOptIn="agent": every entry in ~/.ssh except config and known_hosts,
// plus standard private key names as defense in depth. If ~/.ssh cannot be
// read for a reason other than not existing, it fails closed by denying all of
// ~/.ssh.
func SrtSSHAgentDenyRead(home string) []string {
	if home == "" {
		return nil
	}
	sshDir := filepath.Clean(filepath.Join(home, ".ssh"))
	deny := make([]string, 0, len(sshPrivateKeyNames))
	for _, name := range sshPrivateKeyNames {
		deny = append(deny, filepath.Join(sshDir, name))
	}
	entries, err := os.ReadDir(sshDir)
	if err != nil {
		if os.IsNotExist(err) {
			return clean(deny)
		}
		return []string{sshDir}
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "config" || name == "known_hosts" {
			continue
		}
		deny = append(deny, filepath.Join(sshDir, name))
	}
	return clean(deny)
}

// SrtSSHAuthSock validates a host SSH_AUTH_SOCK path for forwarding into a
// Standard session with sshOptIn="agent". Returns the cleaned path when it is
// an existing Unix domain socket, or "" otherwise.
func SrtSSHAuthSock(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsRune(raw, '\x00') || !filepath.IsAbs(raw) {
		return ""
	}
	p := filepath.Clean(raw)
	fi, err := os.Stat(p)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return ""
	}
	return p
}

// SrtSSHAuthSockPaths returns both the cleaned host SSH_AUTH_SOCK path and its
// symlink-resolved real path (when different) so symlinked agent sockets are
// both hidden when opt-in is off and reachable when opt-in is "agent".
func SrtSSHAuthSockPaths(raw string) []string {
	p := SrtSSHAuthSock(raw)
	if p == "" {
		return nil
	}
	out := []string{p}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		rc := filepath.Clean(resolved)
		if rc != "" && rc != p {
			out = append(out, rc)
		}
	}
	return out
}

// SrtApplySSHOptIn adjusts a base denyRead list for Standard-mode per-repo
// remote-SSH opt-in.
//   - When sshOptIn != "agent", any host SSH_AUTH_SOCK socket (and its
//     symlink-resolved target) is explicitly added to denyRead.
//   - Under "agent", ~/.ssh is replaced by SrtSSHAgentDenyRead (leaving only
//     config and known_hosts readable), and a valid host SSH_AUTH_SOCK (plus
//     resolved target) is unmasked and returned in allowRead when a parent dir
//     stays in denyRead.
//   - Under "readonly", ~/.ssh is removed from denyRead (remaining read-only
//     under bwrap, never writable) while SSH_AUTH_SOCK stays denied.
func SrtApplySSHOptIn(denyRead []string, home, sshOptIn, sshAuthSock string) (deny, allowRead []string, sock string) {
	hostSocks := SrtSSHAuthSockPaths(sshAuthSock)
	if home == "" || (sshOptIn != SSHOptInAgent && sshOptIn != SSHOptInReadOnly) {
		return appendNonEmptyPaths(denyRead, hostSocks), nil, ""
	}
	sshDir := filepath.Clean(filepath.Join(home, ".ssh"))
	drop := []string{sshDir}
	if sshOptIn == SSHOptInAgent && len(hostSocks) > 0 {
		sock = hostSocks[0]
		drop = append(drop, hostSocks...)
	}
	out := filterOutSet(denyRead, drop)
	if sshOptIn == SSHOptInAgent {
		out = append(out, filterOutSet(SrtSSHAgentDenyRead(home), hostSocks)...)
	} else {
		out = append(out, hostSocks...)
	}
	deny = clean(out)
	if sock != "" {
		for _, hs := range hostSocks {
			if pathUnderAny(hs, deny) {
				allowRead = append(allowRead, hs)
			}
		}
		allowRead = clean(allowRead)
	}
	return deny, allowRead, sock
}

func appendNonEmptyPaths(list, extra []string) []string {
	if len(extra) == 0 {
		return list
	}
	out := append([]string(nil), list...)
	return clean(append(out, extra...))
}

func filterOutSet(list, drop []string) []string {
	skip := make(map[string]bool, len(drop))
	for _, d := range drop {
		if d != "" {
			skip[filepath.Clean(d)] = true
		}
	}
	out := make([]string, 0, len(list))
	for _, p := range list {
		cp := filepath.Clean(p)
		if !skip[cp] {
			out = append(out, cp)
		}
	}
	return out
}

func pathUnderAny(path string, dirs []string) bool {
	p := filepath.Clean(path)
	for _, d := range dirs {
		cd := filepath.Clean(d)
		if p == cd || strings.HasPrefix(p, cd+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// StrictDenyReadOpts names the host and daemon paths hidden from every Strict
// srt session (task builders and thread helpers).
type StrictDenyReadOpts struct {
	Home          string
	UID           int
	PrivateDir    string
	ConfigDir     string
	RuntimeDir    string
	SessionsDir   string
	SocketsDir    string
	JobsDir       string
	ControlSocket string
}

// SrtStrictDenyRead builds the Strict denyRead list: SSH keys, daemon and CLI
// configs/credentials, the daemon's API-token folder, AWS credentials, Claude
// credentials, systemd user sockets, Claude Code sockets, Docker sockets,
// other sessions' state/sockets, jobs state, and this session's host-side
// srt control socket.
func SrtStrictDenyRead(o StrictDenyReadOpts) []string {
	var out []string
	if o.Home != "" {
		out = append(out,
			filepath.Join(o.Home, ".ssh"),
			filepath.Join(o.Home, ".config", "ccmux"),
			filepath.Join(o.Home, ".config", "ccmuxd"),
			filepath.Join(o.Home, ".config", "gh"),
			filepath.Join(o.Home, ".config", "opencode"),
			filepath.Join(o.Home, ".local", "share", "opencode"),
			filepath.Join(o.Home, ".codex"),
			filepath.Join(o.Home, ".aws"),
			filepath.Join(o.Home, ".claude", ".credentials.json"),
		)
	}
	runUser := fmt.Sprintf("/run/user/%d", o.UID)
	out = append(out,
		filepath.Join("/tmp", fmt.Sprintf("tmux-%d", o.UID)),
		"/tmp/ccmux-hooks.sock",
		filepath.Join(runUser, "bus"),
		filepath.Join(runUser, "systemd", "private"),
		filepath.Join(runUser, "cc-socks"),
		filepath.Join(runUser, "openssh_agent"),
		filepath.Join(runUser, "ssh-agent.socket"),
		filepath.Join(runUser, "keyring"),
		filepath.Join(runUser, "gnupg"),
		filepath.Join(runUser, "gcr"),
		filepath.Join(runUser, "docker.sock"),
		filepath.Join(runUser, "podman"),
		"/var/run/docker.sock",
		"/run/docker.sock",
	)
	for _, p := range []string{o.PrivateDir, o.ConfigDir, o.SessionsDir, o.SocketsDir, o.JobsDir, o.ControlSocket} {
		if p != "" {
			out = append(out, p)
		}
	}
	if o.RuntimeDir != "" {
		out = append(out, filepath.Join(o.RuntimeDir, "clipboard-token"))
	}
	return clean(out)
}

// SrtIgnoreViolations returns known harmless write-attempt patterns suppressed
// from the violation log (e.g. Claude Code's ~/.claude.json lock attempts).
func SrtIgnoreViolations(home string) map[string][]string {
	if home == "" {
		return nil
	}
	return map[string][]string{
		"*": {
			filepath.Join(home, ".claude.json"),
			filepath.Join(home, ".claude", "statsig"),
			filepath.Join(home, ".claude", "telemetry"),
		},
	}
}

// LoopbackPort extracts a valid TCP port from a loopback URL (127.0.0.1,
// localhost, or ::1). Returns (0, false) for empty, invalid, or non-loopback
// URLs.
func LoopbackPort(rawURL string) (int, bool) {
	if rawURL == "" {
		return 0, false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return 0, false
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return 0, false
	}
	portStr := u.Port()
	if portStr == "" {
		return 0, false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return 0, false
	}
	return port, true
}
