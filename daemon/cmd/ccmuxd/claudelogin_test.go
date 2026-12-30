package main

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/llmproxy"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

func TestClaudeLoginUsable(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	past, future := now.Add(-time.Hour).UnixMilli(), now.Add(time.Hour).UnixMilli()
	for name, c := range map[string]struct {
		body string
		want bool
		bad  bool // an error, not an answer
	}{
		"fresh":                    {fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"a","expiresAt":%d}}`, future), true, false},
		"expired, can be renewed":  {fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"a","expiresAt":%d,"refreshToken":"r","refreshTokenExpiresAt":%d}}`, past, future), true, false},
		"expired, no end on renew": {fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"a","expiresAt":%d,"refreshToken":"r"}}`, past), true, false},
		"both expired":             {fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"a","expiresAt":%d,"refreshToken":"r","refreshTokenExpiresAt":%d}}`, past, past), false, false},
		"signed out":               {`{}`, false, false},
		"half written":             {`{"claudeAiOauth":{"accessToken":"secret-part`, false, true},
	} {
		file := filepath.Join(t.TempDir(), "c.json")
		if err := os.WriteFile(file, []byte(c.body), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := claudeLoginUsable(file, now)
		if got != c.want || (err != nil) != c.bad {
			t.Errorf("%s: usable = %v, %v; want %v", name, got, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "secret-part") {
			t.Errorf("%s: the error quotes the file: %v", name, err)
		}
	}
	if got, err := claudeLoginUsable(filepath.Join(t.TempDir(), "none"), now); got || err != nil {
		t.Errorf("a missing file is a host that is signed out: %v %v", got, err)
	}
	if _, err := claudeLoginUsable(t.TempDir(), now); err == nil {
		t.Error("a file that cannot be read passed for signed out")
	}
}

// Only a person's open session on Anthropic's own models starts on the
// host's login; every other one keeps the stand-in.
func TestOnlyAPersonsOpenSessionStartsOnTheHostsLogin(t *testing.T) {
	const name = "CLAUDE_CODE_OAUTH_TOKEN"
	stamp := func(store.RunnerSession) map[string]string {
		return map[string]string{name: llmproxy.ProxyOAuthPlaceholder, "KEEP": "1"}
	}
	person := store.RunnerSession{ID: "s", Kind: store.SessionLead}
	rules := ownLogin{
		open:       func(store.RunnerSession) (bool, error) { return true, nil },
		usable:     func() (bool, error) { return true, nil },
		thirdParty: func(account string) (bool, error) { return account == "openrouter", nil },
	}
	has := func(r ownLogin, sess store.RunnerSession) bool {
		env := r.wrap(stamp)(sess)
		if env["KEEP"] != "1" {
			t.Fatal("the rest of the environment was touched")
		}
		_, ok := env[name]
		return ok
	}
	if has(rules, person) {
		t.Error("a person's open session kept the stand-in")
	}
	for why, sess := range map[string]store.RunnerSession{
		"builder":     {ID: "b", Role: store.RoleBuilder},
		"helper":      {ID: "h", Role: store.RoleHelper},
		"role agent":  {ID: "a", Kind: store.SessionAgent},
		"third party": {ID: "t", LLMAccount: "openrouter"},
	} {
		if !has(rules, sess) {
			t.Errorf("a %s lost the stand-in", why)
		}
	}
	walled, unknown, signedOut, noAccount, unread := rules, rules, rules, rules, rules
	unread.usable = func() (bool, error) { return true, errors.New("permission denied") }
	walled.open = func(store.RunnerSession) (bool, error) { return false, nil }
	unknown.open = func(store.RunnerSession) (bool, error) { return true, errors.New("locked") }
	signedOut.usable = func() (bool, error) { return false, nil }
	noAccount.thirdParty = func(string) (bool, error) { return false, errors.New("locked") }
	for why, r := range map[string]ownLogin{"walled": walled, "unreadable mode": unknown, "no login": signedOut, "unreadable account": noAccount, "unreadable login": unread} {
		if !has(r, person) {
			t.Errorf("%s: lost the stand-in", why)
		}
	}
	var said bytes.Buffer
	log.SetOutput(&said)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	has(signedOut, person)
	if said.Len() != 0 {
		t.Errorf("a signed-out host is no fault to log: %s", &said)
	}
	has(unread, person)
	if !strings.Contains(said.String(), "session s keeps the stand-in login") || !strings.Contains(said.String(), "permission denied") {
		t.Errorf("an unreadable login was not logged: %q", &said)
	}
	real := rules.wrap(func(store.RunnerSession) map[string]string {
		return map[string]string{name: "a-persons-own", "KEEP": "1"}
	})(person)
	if real[name] != "a-persons-own" {
		t.Error("only the stand-in is ever taken away")
	}
}

func TestOnlyAStandardClaudeSessionGetsTheLoginFile(t *testing.T) {
	set := on()
	host := true
	sb := testSrtSandbox(t, &set, &host)
	sb.host.Probe()
	if !sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}
	repo, worktree := gitRepo(t, t.TempDir())
	pol := walls.DefaultRepoPolicy()
	sb.repoSandbox = func(string) (walls.RepoPolicy, bool, error) { return pol, true, nil }
	paths := runner.Paths{State: t.TempDir(), Runtime: t.TempDir()}
	file := func(sess store.RunnerSession) string {
		t.Helper()
		spec, err := sb.sessionSrtSpec(sess, paths)
		if err != nil || spec == nil {
			t.Fatalf("spec: %+v %v", spec, err)
		}
		return spec.ClaudeLoginFile
	}
	lead := store.RunnerSession{ID: "l", Kind: store.SessionLead, Repo: repo, Cwd: repo}
	want := filepath.Join(sb.home, ".claude", ".credentials.json")
	if got := file(lead); got != want {
		t.Errorf("standard session = %q, want %q", got, want)
	}
	agy := lead
	agy.SDK = store.SDKAntigravity
	builder := store.RunnerSession{ID: "b", Role: store.RoleBuilder, Repo: repo, Worktree: worktree, Cwd: worktree}
	for who, sess := range map[string]store.RunnerSession{"antigravity": agy, "builder": builder} {
		if got := file(sess); got != "" {
			t.Errorf("%s was given the login file %q", who, got)
		}
	}
	pol.Mode = walls.RepoModeStrict
	if got := file(lead); got != "" {
		t.Errorf("a strict repo's session was given the login file %q", got)
	}
}

// The wrapper knows the stand-in by its text, so the two must not drift.
func TestTheWrapperKnowsTheSameStandIn(t *testing.T) {
	src, err := os.ReadFile("../../internal/agent/srtwrap/claude.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `"`+llmproxy.ProxyOAuthPlaceholder+`"`) {
		t.Error("claude.mjs names another stand-in than llmproxy.ProxyOAuthPlaceholder")
	}
}
