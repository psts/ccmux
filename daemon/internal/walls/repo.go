package walls

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// RepoMode selects the sandbox posture for a repo's interactive sessions and
// co-workers when global Sandbox is on. Task builders and thread helpers
// run open in a repo that is off, as RepoModeBuilder in one that is
// standard, and Strict in every other.
type RepoMode string

const (
	RepoModeStandard RepoMode = "standard"
	RepoModeStrict   RepoMode = "strict"
	RepoModeOff      RepoMode = "off"
	// RepoModeBuilder is how a task builder or a thread helper runs in a repo
	// that is standard: files and secrets as Strict, the network as the
	// repo's Standard sessions minus the shared browser. It is only ever an
	// effective mode: no repo is saved with it (validateRepoMode refuses it).
	RepoModeBuilder RepoMode = "builder"
)

// SSHOptIn selects optional remote-SSH access for a repo's Standard-mode
// sessions (never applied to Strict repo mode, task builders, or thread
// helpers).
const (
	SSHOptInOff      = ""
	SSHOptInAgent    = "agent"
	SSHOptInReadOnly = "readonly"
)

// RepoPolicy holds per-repo sandbox settings keyed by the repo's main folder.
type RepoPolicy struct {
	Mode         RepoMode `json:"mode"`
	ExtraWrite   []string `json:"extraWrite"`
	AllowedPorts []int    `json:"allowedPorts"`
	AllowedHosts []string `json:"allowedHosts"`
	DenyRepoEnv  bool     `json:"denyRepoEnv"`
	SSHOptIn     string   `json:"sshOptIn"`
}

const (
	maxAllowedPorts = 64
	maxAllowedHosts = 64
)

// DefaultRepoPolicy returns the default per-repo policy: Standard mode with
// no extra paths, ports, or hosts, and repo .env files readable.
func DefaultRepoPolicy() RepoPolicy {
	return RepoPolicy{
		Mode:         RepoModeStandard,
		ExtraWrite:   []string{},
		AllowedPorts: []int{},
		AllowedHosts: []string{},
		DenyRepoEnv:  false,
		SSHOptIn:     SSHOptInOff,
	}
}

// Normalize trims, cleans, deduplicates, and sorts slices in place so stored
// policies and signatures are deterministic. Invalid entries are preserved for
// Validate to reject rather than silently dropped.
func (p *RepoPolicy) Normalize() {
	p.Mode = RepoMode(strings.ToLower(strings.TrimSpace(string(p.Mode))))
	p.ExtraWrite = normalizeExtraPaths(p.ExtraWrite)
	p.AllowedPorts = normalizePorts(p.AllowedPorts)
	p.AllowedHosts = normalizeHosts(p.AllowedHosts)
	p.SSHOptIn = strings.ToLower(strings.TrimSpace(p.SSHOptIn))
}

func normalizeExtraPaths(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if filepath.IsAbs(s) && !strings.ContainsAny(s, "\n\r\x00") {
			s = filepath.Clean(s)
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func normalizePorts(raw []int) []int {
	if len(raw) == 0 {
		return []int{}
	}
	out := uniquePorts(raw)
	if out == nil {
		return []int{}
	}
	return out
}

func normalizeHosts(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, s := range raw {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" {
			continue
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Validate checks mode, extra writable paths, loopback ports, and host rules
// against the current user's home directory, wrapping ErrBadSettings on error.
func (p RepoPolicy) Validate() error {
	home, err := os.UserHomeDir()
	if err != nil && len(p.ExtraWrite) > 0 {
		return badRepoSetting("home directory could not be determined to validate extraWrite: %v", err)
	}
	return p.ValidateForHome(home)
}

// ValidateForHome validates p against a specific home directory.
func (p RepoPolicy) ValidateForHome(home string) error {
	if err := validateRepoMode(p.Mode); err != nil {
		return err
	}
	if err := validateRepoExtraWrite(p.ExtraWrite, home); err != nil {
		return err
	}
	if err := validateRepoPorts(p.AllowedPorts); err != nil {
		return err
	}
	if err := validateRepoHosts(p.AllowedHosts); err != nil {
		return err
	}
	return validateRepoSSHOptIn(p.SSHOptIn)
}

func validateRepoSSHOptIn(opt string) error {
	switch opt {
	case SSHOptInOff, SSHOptInAgent, SSHOptInReadOnly:
		return nil
	default:
		return badRepoSetting("sshOptIn %q must be \"\", \"agent\", or \"readonly\"", opt)
	}
}

func badRepoSetting(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrBadSettings, fmt.Sprintf(format, args...))
}

func validateRepoMode(mode RepoMode) error {
	switch mode {
	case RepoModeStandard, RepoModeStrict, RepoModeOff:
		return nil
	default:
		return badRepoSetting("sandbox mode %q must be standard, strict, or off", mode)
	}
}

func validateRepoExtraWrite(paths []string, home string) error {
	if len(paths) > maxExtraWrite {
		return badRepoSetting("%d extra folders, and at most %d fit", len(paths), maxExtraWrite)
	}
	for _, path := range paths {
		if err := validateSafeExtraWrite(path, home); err != nil {
			return badRepoSetting("%v", err)
		}
	}
	return nil
}

func validateSafeExtraWrite(path, home string) error {
	if strings.ContainsRune(path, '\x00') {
		return fmt.Errorf("%q contains a NUL byte", path)
	}
	if err := ValidPath(path); err != nil {
		return err
	}
	cleanP := filepath.Clean(path)
	if cleanP == "/" {
		return fmt.Errorf("%q is too broad to open for writing", path)
	}
	if home == "" {
		return fmt.Errorf("home directory is unknown; extraWrite cannot be verified against protected paths")
	}
	return checkHomeForbidden(cleanP, filepath.Clean(home))
}

func checkHomeForbidden(cleanP, cleanHome string) error {
	if under(cleanHome, cleanP) {
		return fmt.Errorf("%q contains your home folder and cannot be opened for writing", cleanP)
	}
	for _, rel := range []string{
		".ssh",
		".config",
		filepath.Join(".config", "ccmuxd"),
		filepath.Join(".config", "ccmux"),
		"go",
		".claude",
		".claude.json",
		".aws",
	} {
		if under(cleanP, filepath.Join(cleanHome, rel)) {
			return fmt.Errorf("%q is protected and cannot be opened for writing", cleanP)
		}
	}
	return nil
}

func validateRepoPorts(ports []int) error {
	if len(ports) > maxAllowedPorts {
		return badRepoSetting("%d allowed ports, and at most %d fit", len(ports), maxAllowedPorts)
	}
	for _, port := range ports {
		if port < 1 || port > 65535 {
			return badRepoSetting("port %d must be between 1 and 65535", port)
		}
	}
	return nil
}

func validateRepoHosts(hosts []string) error {
	if len(hosts) > maxAllowedHosts {
		return badRepoSetting("%d allowed hosts, and at most %d fit", len(hosts), maxAllowedHosts)
	}
	for _, h := range hosts {
		if _, ok := ValidHostTarget(h); !ok {
			return badRepoSetting("invalid host %q", h)
		}
	}
	return nil
}

// ValidHostTarget validates a host or host:port token for sandbox allow rules
// (shared by per-repo AllowedHosts and live /sandbox-allow calls).
func ValidHostTarget(raw string) (string, bool) {
	if raw == "" || len(raw) > 255 || strings.Contains(raw, "://") || hasBadTargetChar(raw) {
		return "", false
	}
	if strings.HasPrefix(raw, "[") {
		return validBracketedIPv6Target(raw)
	}
	if strings.Contains(raw, ":") {
		return validHostPortTarget(raw)
	}
	if !validSandboxHostToken(raw) {
		return "", false
	}
	return raw, true
}

func hasBadTargetChar(raw string) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] <= 0x20 || raw[i] == 0x7f || raw[i] == '/' {
			return true
		}
	}
	return false
}

func validHostPortTarget(raw string) (string, bool) {
	host, port, err := net.SplitHostPort(raw)
	if err != nil || !validSandboxPort(port) || !validSandboxHostToken(host) {
		return "", false
	}
	return raw, true
}

func validBracketedIPv6Target(raw string) (string, bool) {
	closeIdx := strings.IndexByte(raw, ']')
	if closeIdx < 2 {
		return "", false
	}
	ip := net.ParseIP(raw[1:closeIdx])
	if ip == nil || ip.To4() != nil {
		return "", false
	}
	rest := raw[closeIdx+1:]
	if rest == "" {
		return raw, true
	}
	if !strings.HasPrefix(rest, ":") || !validSandboxPort(rest[1:]) {
		return "", false
	}
	return raw, true
}

func validSandboxPort(port string) bool {
	if port == "" || strings.HasPrefix(port, "0") {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

func validDomainLabels(s string, minParts int) bool {
	if strings.Contains(s, "*") {
		return false
	}
	parts := strings.Split(s, ".")
	if len(parts) < minParts {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
	}
	return true
}

func validSandboxHostToken(host string) bool {
	if host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.To4() != nil {
		return true
	}
	if rest, ok := strings.CutPrefix(host, "*."); ok {
		return validDomainLabels(rest, 2)
	}
	return validDomainLabels(host, 2)
}
