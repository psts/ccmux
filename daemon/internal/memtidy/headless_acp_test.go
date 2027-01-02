package memtidy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

func TestHeadlessWalled_FailsClosedWhenSrtNotReady(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	fakeBin := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\ntouch "+ran+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()

	for _, tc := range []struct {
		name string
		cfg  WalledRunnerConfig
	}{
		{
			name: "nil SrtReady",
			cfg:  WalledRunnerConfig{SDK: store.SDKAntigravity, Binary: fakeBin},
		},
		{
			name: "SrtReady returns error",
			cfg: WalledRunnerConfig{
				SDK:      store.SDKAntigravity,
				Binary:   fakeBin,
				SrtReady: func() error { return errors.New("bubblewrap unavailable") },
				SrtWrap:  func() (string, string, error) { return "/wrap.mjs", "/bin/node", nil },
			},
		},
		{
			name: "SrtWrap fails",
			cfg: WalledRunnerConfig{
				SDK:      store.SDKCodex,
				Binary:   fakeBin,
				SrtReady: func() error { return nil },
				SrtWrap:  func() (string, string, error) { return "", "", errors.New("node missing") },
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := HeadlessWalled(tc.cfg)(context.Background(), work, "tidy")
			if err == nil {
				t.Fatal("expected fail-closed error, got nil")
			}
			if _, statErr := os.Stat(ran); statErr == nil {
				t.Fatal("harness binary was executed despite srt failure")
			}
		})
	}
}

func writeStubSrtWrap(t *testing.T, specOut, argvOut, envOut string) (script, node string) {
	t.Helper()
	dir := t.TempDir()
	script = filepath.Join(dir, "wrap.mjs")
	if err := os.WriteFile(script, []byte("// stub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	node = filepath.Join(dir, "fake-node")
	body := `#!/bin/sh
set -eu
script="$1"
shift
spec=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--spec" ]; then
    spec="$2"
    shift 2
  elif [ "$1" = "--" ]; then
    shift
    break
  else
    shift
  fi
done
cp "$spec" ` + shellQuotePath(specOut) + `
{ for a in "$@"; do printf '%s\n' "$a"; done; } > ` + shellQuotePath(argvOut) + `
env > ` + shellQuotePath(envOut) + `
exec "$@"
`
	if err := os.WriteFile(node, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, node
}

func shellQuotePath(p string) string {
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

func TestHeadlessWalled_SpecRestrictionsAndAntigravityRun(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	workParent := filepath.Join(root, "work")
	work := filepath.Join(workParent, "repo-a")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}

	specOut := filepath.Join(root, "captured-spec.json")
	argvOut := filepath.Join(root, "captured-argv.txt")
	envOut := filepath.Join(root, "captured-env.txt")
	script, node := writeStubSrtWrap(t, specOut, argvOut, envOut)

	fakeAgy := filepath.Join(root, "agy")
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\n"+
		`echo '{"result":"merged two notes","total_cost_usd":0.17}'`+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	tokenDir := filepath.Join(root, "private")
	siblingRepo := filepath.Join(root, "sibling-repo")
	cfg := WalledRunnerConfig{
		SDK:      store.SDKAntigravity,
		Binary:   fakeAgy,
		Model:    "gemini-4-neon",
		Home:     home,
		Env:      []string{"PATH=" + os.Getenv("PATH"), "GITHUB_TOKEN=ghp_secret", "CCMUX_API_TOKEN=tok"},
		Limit:    time.Minute,
		SrtReady: func() error { return nil },
		SrtWrap:  func() (string, string, error) { return script, node, nil },
		DenyRead: []string{tokenDir, siblingRepo},
	}

	ans, err := HeadlessWalled(cfg)(context.Background(), work, "tidy prompt")
	if err != nil {
		t.Fatalf("HeadlessWalled(antigravity): %v", err)
	}
	if ans.Text != "merged two notes" || ans.CostUSD != 0.17 {
		t.Fatalf("answer = %+v, want {merged two notes, 0.17}", ans)
	}

	// Verify captured srt spec.
	var spec walls.SrtSpec
	specBytes, err := os.ReadFile(specOut)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(specBytes, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.AllowPublicInternet {
		t.Fatal("AllowPublicInternet must be false for walled memory tidy-up")
	}
	if len(spec.AllowedLoopbackPorts) != 0 || len(spec.LoopbackPortMaps) != 0 {
		t.Fatalf("loopback ports must be empty, got ports=%v maps=%v", spec.AllowedLoopbackPorts, spec.LoopbackPortMaps)
	}
	if !slices.Contains(spec.AllowedDomains, "*.googleapis.com:443") {
		t.Fatalf("AllowedDomains missing googleapis: %v", spec.AllowedDomains)
	}
	realWork, _ := filepath.EvalSymlinks(work)
	for _, w := range spec.AllowWrite {
		if !pathInside(w, work) && !pathInside(w, realWork) && !strings.Contains(w, "/.s") {
			t.Errorf("unexpected allowWrite outside work/ownDir: %q", w)
		}
	}
	for _, forbidden := range []string{
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".gnupg"),
		filepath.Join(home, ".claude"),
		filepath.Join(home, ".claude.json"),
		filepath.Join(home, ".claude", "settings.json"),
		filepath.Join(home, ".config", "ccmux"),
		tokenDir,
		siblingRepo,
		"/ext/projects",
		"/tmp",
	} {
		if !slices.Contains(spec.DenyRead, forbidden) {
			t.Errorf("DenyRead missing %q (got %v)", forbidden, spec.DenyRead)
		}
	}

	// Verify argv and stripped env.
	argvBytes, _ := os.ReadFile(argvOut)
	argvText := string(argvBytes)
	for _, want := range []string{"-p\ntidy prompt", "--output-format\njson", "--mode\naccept-edits", "--disable-slash-commands", "--no-server", "--model\ngemini-4-neon"} {
		if !strings.Contains(argvText, want) {
			t.Errorf("agy argv missing %q:\n%s", want, argvText)
		}
	}
	envBytes, _ := os.ReadFile(envOut)
	envText := string(envBytes)
	if strings.Contains(envText, "ghp_secret") || strings.Contains(envText, "CCMUX_API_TOKEN") {
		t.Errorf("sensitive env vars were not stripped:\n%s", envText)
	}
}

func TestHeadlessWalled_CodexAndOpenCodeStubs(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"token":"seeded"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Codex stub: checks stdin prompt, CODEX_HOME seeding, and JSONL + -o output.
	t.Run("codex", func(t *testing.T) {
		work := filepath.Join(root, "work-codex", "repo")
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		specOut := filepath.Join(root, "codex-spec.json")
		argvOut := filepath.Join(root, "codex-argv.txt")
		envOut := filepath.Join(root, "codex-env.txt")
		script, node := writeStubSrtWrap(t, specOut, argvOut, envOut)

		fakeCodex := filepath.Join(root, "codex")
		codexScript := `#!/bin/sh
set -eu
prompt=$(cat)
[ "$prompt" = "codex tidy prompt" ] || { echo "bad stdin: $prompt" >&2; exit 2; }
[ -f "$CODEX_HOME/auth.json" ] || { echo "missing seeded auth.json" >&2; exit 3; }
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then out="$2"; shift 2; else shift; fi
done
printf '%s\n' "codex tidied memory" > "$out"
echo '{"type":"item.completed","item":{"type":"agent_message","text":"codex tidied memory"}}'
`
		if err := os.WriteFile(fakeCodex, []byte(codexScript), 0o755); err != nil {
			t.Fatal(err)
		}
		ans, err := HeadlessWalled(WalledRunnerConfig{
			SDK:      store.SDKCodex,
			Binary:   fakeCodex,
			Model:    "gpt-6-astra",
			Home:     home,
			Env:      []string{"PATH=" + os.Getenv("PATH")},
			Limit:    time.Minute,
			SrtReady: func() error { return nil },
			SrtWrap:  func() (string, string, error) { return script, node, nil },
		})(context.Background(), work, "codex tidy prompt")
		if err != nil {
			t.Fatalf("HeadlessWalled(codex): %v", err)
		}
		if ans.Text != "codex tidied memory" {
			t.Fatalf("codex answer = %+v", ans)
		}
		var spec walls.SrtSpec
		b, _ := os.ReadFile(specOut)
		_ = json.Unmarshal(b, &spec)
		if !slices.Contains(spec.DenyRead, filepath.Join(home, ".gemini")) || !slices.Contains(spec.DenyRead, filepath.Join(home, ".codex")) {
			t.Fatalf("codex DenyRead should hide ~/.gemini and ~/.codex: %v", spec.DenyRead)
		}
		if !slices.Contains(spec.AllowedDomains, "api.openai.com:443") {
			t.Fatalf("codex AllowedDomains missing openai: %v", spec.AllowedDomains)
		}
	})

	// OpenCode stub: checks `opencode run --standalone --auto --format json` and JSONL parsing.
	t.Run("opencode", func(t *testing.T) {
		work := filepath.Join(root, "work-oc", "repo")
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		specOut := filepath.Join(root, "oc-spec.json")
		argvOut := filepath.Join(root, "oc-argv.txt")
		envOut := filepath.Join(root, "oc-env.txt")
		script, node := writeStubSrtWrap(t, specOut, argvOut, envOut)

		fakeOC := filepath.Join(root, "opencode")
		ocScript := `#!/bin/sh
echo '{"type":"text","part":{"text":"opencode tidied memory"}}'
`
		if err := os.WriteFile(fakeOC, []byte(ocScript), 0o755); err != nil {
			t.Fatal(err)
		}
		ans, err := HeadlessWalled(WalledRunnerConfig{
			SDK:      store.SDKOpenCode,
			Binary:   fakeOC,
			Model:    "opencode/deepseek-v4.1-flash-free",
			Home:     home,
			Env:      []string{"PATH=" + os.Getenv("PATH")},
			Limit:    time.Minute,
			SrtReady: func() error { return nil },
			SrtWrap:  func() (string, string, error) { return script, node, nil },
		})(context.Background(), work, "oc tidy prompt")
		if err != nil {
			t.Fatalf("HeadlessWalled(opencode): %v", err)
		}
		if ans.Text != "opencode tidied memory" {
			t.Fatalf("opencode answer = %+v", ans)
		}
		argvBytes, _ := os.ReadFile(argvOut)
		for _, want := range []string{"run", "--standalone", "--auto", "--format", "json", "--model", "opencode/deepseek-v4.1-flash-free", "oc tidy prompt"} {
			if !strings.Contains(string(argvBytes), want) {
				t.Errorf("opencode argv missing %q:\n%s", want, string(argvBytes))
			}
		}
	})
}

func TestHeadlessWalled_PreservesSecretScanningInSanitizeOutcome(t *testing.T) {
	root := t.TempDir()
	specOut := filepath.Join(root, "s.json")
	argvOut := filepath.Join(root, "a.txt")
	envOut := filepath.Join(root, "e.txt")
	script, node := writeStubSrtWrap(t, specOut, argvOut, envOut)

	secret := "stored-secret-key-0123456789abcdefghijkl"
	fakeAgy := filepath.Join(root, "agy")
	payload := strings.Repeat("x", 290) + secret
	if err := os.WriteFile(fakeAgy, []byte("#!/bin/sh\necho '"+`{"is_error":true,"result":"`+payload+`"}`+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := newNight(t, nil)
	f.t.Claude = HeadlessWalled(WalledRunnerConfig{
		SDK:      store.SDKAntigravity,
		Binary:   fakeAgy,
		Home:     root,
		Env:      []string{"PATH=" + os.Getenv("PATH")},
		Limit:    time.Minute,
		SrtReady: func() error { return nil },
		SrtWrap:  func() (string, string, error) { return script, node, nil },
	})
	f.t.Secrets = func() ([]string, error) { return []string{secret}, nil }
	f.t.Once(context.Background())

	logs := readLog(t, f.t.StateDir)
	if len(logs) != 1 || logs[0].Result != "failed" {
		t.Fatalf("log = %+v", logs)
	}
	if strings.Contains(logs[0].Why, secret[:8]) || !strings.Contains(logs[0].Why, "left out") {
		t.Fatalf("secret leaked into log Why: %q", logs[0].Why)
	}
}

// A run that exits 0 and still says it failed, or says nothing, is a failed
// night: taken as done, its conversations would never be read again.
func TestParseWalledAnswer_ExitZeroIsNotEnough(t *testing.T) {
	for name, tc := range map[string]struct {
		out, lastMsg string
		want         string // "" means it must fail
	}{
		"is_error":               {out: `{"is_error":true,"result":"rate limited"}`},
		"turn.failed":            {out: `{"type":"turn.failed","error":{"message":"login expired"}}`},
		"error event":            {out: `{"type":"error","message":"no credits"}`},
		"failed with a last msg": {out: `{"type":"turn.failed","error":{"message":"x"}}`, lastMsg: "half done"},
		"no output":              {out: ""},
		"no text in any event":   {out: `{"type":"turn.started"}` + "\n" + `{"status":"bye"}`},
		"only a cost":            {out: `{"total_cost_usd":0.2}`},
		"plain text":             {out: "Tidied two notes.\n", want: "Tidied two notes."},
		"json answer":            {out: `{"result":"Nothing to do."}`, want: "Nothing to do."},
	} {
		t.Run(name, func(t *testing.T) {
			ans, err := parseWalledAnswer("agy", []byte(tc.out), "", tc.lastMsg, nil)
			if (err == nil) != (tc.want != "") {
				t.Fatalf("answer %+v, err %v", ans, err)
			}
			if tc.want != "" && ans.Text != tc.want {
				t.Fatalf("answer = %q, want %q", ans.Text, tc.want)
			}
		})
	}
}

// srt's sockets must fit in 107 bytes below the run's temporary folder, on
// this host's own paths and with a word about it where they do not.
func TestWalledTmpLeavesRoomForSrtSockets(t *testing.T) {
	own := "/ext/sanlabs-home/.local/state/ccmux/memory-tidy/work/.s4294967295"
	if err := checkSocketRoom(walledTmp(own)); err != nil {
		t.Errorf("the folder a run is given has no room for srt's sockets: %v", err)
	}
	if err := checkSocketRoom(walledTmp("/home/" + strings.Repeat("x", 80) + "/.s1")); err == nil || !strings.Contains(err.Error(), "107") {
		t.Errorf("a path with no room = %v, want it said", err)
	}
}
