package agent

import (
	"bufio"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// EnvExecPath is the program that loads env files ahead of an agent's
// harness: ccmuxd's own binary, whose env-exec verb parses the files and
// execs the harness with the variables set. main sets it to the running
// executable; the default is for tests and reads as intent.
var EnvExecPath = "ccmuxd"

var envKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// deniedEnvKeys are variables a .env may not set: they change which program
// runs or what code it loads before the harness starts, which is the one
// gate the file must not open (an agent can write the file; it must not
// gain a shell by it). The pane's own identity is on the list too, so a
// shared .env cannot make one agent register as another.
var deniedEnvKeys = map[string]bool{
	"PATH": true, "SHELL": true, "IFS": true, "ENV": true, "BASH_ENV": true,
	"NODE_OPTIONS": true, "PYTHONPATH": true, "PYTHONSTARTUP": true, "PYTHONHOME": true,
	// Node and every OpenSSL program load a module this file names.
	"OPENSSL_CONF": true, "OPENSSL_MODULES": true, "OPENSSL_ENGINES": true,
	"PERL5OPT": true, "PERL5LIB": true, "RUBYOPT": true, "RUBYLIB": true,
	// Where a harness reads its config from: a folder the agent can write
	// would carry a hook or an MCP command into the next start.
	"HOME": true, "CLAUDE_CONFIG_DIR": true,
}

// Whole families: loaders, git's own knobs, config locations, and every
// variable ccmux and the peers shim use for a pane's identity and bus.
var deniedEnvPrefixes = []string{"LD_", "DYLD_", "GIT_", "XDG_", "OPENCODE_CONFIG", "CCMUX_", "CLAUDE_PEERS_"}

// harnessEnvPrefixes are each harness's own switches, which a .env may not
// set: CLAUDE_CODE_SHELL_PREFIX names a program Claude Code runs every
// command and MCP server through, and CODEX_CONFIG carries the rules an agent
// is held to. Not in DeniedEnvKey: a person may store OPENCODE_API_KEY.
var harnessEnvPrefixes = []string{"CLAUDE_CODE_", "CODEX_", "OPENCODE_"}

// deniedInEnvFile says whether a .env line with this key is refused.
func deniedInEnvFile(k string) bool {
	return DeniedEnvKey(k) || hasAnyPrefix(k, harnessEnvPrefixes)
}

// DeniedEnvKey says whether a variable of this name changes what runs. The
// key store refuses these names too (keys.CheckName).
func DeniedEnvKey(k string) bool {
	if deniedEnvKeys[k] {
		return true
	}
	return hasAnyPrefix(k, deniedEnvPrefixes)
}

func hasAnyPrefix(k string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(k, p) })
}

// ParseEnvFile reads KEY=VALUE lines from path: blank lines and # comments
// skipped, an "export " prefix tolerated, matching single or double quotes
// around a value stripped. Nothing is expanded or executed — the file is
// DATA, which is what makes it safe for any agent to write: a .env can set
// variables and nothing else. Lines that are not that are reported, not
// applied. A missing file is empty, not an error.
//
// An agent can write the file, so a link is refused, not followed (it could
// name a file the agent itself may not read), and so is anything that is not
// a plain file (a pipe would hold the start for good).
func ParseEnvFile(path string) (vars map[string]string, problems []string, err error) {
	f, err := openPlain(path)
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	vars = map[string]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		key = strings.TrimSpace(key)
		if !ok || !envKey.MatchString(key) {
			problems = append(problems, fmt.Sprintf("%s:%d: not a KEY=VALUE line, skipped", path, n))
			continue
		}
		if deniedInEnvFile(key) {
			problems = append(problems, fmt.Sprintf("%s:%d: %s is not a variable a .env may set, skipped", path, n, key))
			continue
		}
		vars[key] = unquote(strings.TrimSpace(val))
	}
	return vars, problems, sc.Err()
}

// openPlain opens path for reading if it is a plain file, and no link to one.
func openPlain(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s: not a plain file", path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// LoadEnvFiles parses each file in order, a later file's value winning,
// and returns the variables as KEY=VALUE plus every problem found.
func LoadEnvFiles(paths []string) (vars map[string]string, problems []string, err error) {
	vars = map[string]string{}
	for _, p := range paths {
		got, probs, err := ParseEnvFile(p)
		if err != nil {
			return nil, nil, err
		}
		problems = append(problems, probs...)
		for k, v := range got {
			vars[k] = v
		}
	}
	return vars, problems, nil
}
