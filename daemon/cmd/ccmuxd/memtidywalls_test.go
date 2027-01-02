package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/harness"
	"ccmux.dev/ccmuxd/internal/memtidy"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// What a tidy-up behind the walls must not read: every repo of every window,
// the daemon's own folders and sockets, and the tidy-up's backups and log,
// which hold other repos' memory. Its own work folder is none of them.
func TestMemoryTidyDenyReadHidesReposAndTheDaemon(t *testing.T) {
	r := newDevRig(t)
	home, state := filepath.Join(r.root, "home"), filepath.Join(r.root, "memory-tidy")
	r.sb.sessions, r.sb.sockets = filepath.Join(r.root, "sessions"), filepath.Join(r.root, "sockets")
	deny := memoryTidyDenyRead(home, state, r.sb, r.mgr)
	want := []string{
		filepath.Join(home, ".ssh"), filepath.Join(home, ".codex"), filepath.Join(home, ".claude", ".credentials.json"),
		privateDir(), configDir(), r.sb.sessions, r.sb.sockets, r.sb.jobs, r.sb.paneStateDir(), r.sb.paneRunDir(),
		filepath.Join(state, "backups"), filepath.Join(state, "log.jsonl"), filepath.Join(state, "state.json"),
	}
	for _, ws := range r.mgr.List() {
		want = append(want, ws.RepoPath)
	}
	if len(want) < 16 {
		t.Fatalf("the rig has too few repos to test with: %v", want)
	}
	for _, p := range want {
		if !slices.Contains(deny, p) {
			t.Errorf("%s can be read", p)
		}
	}
	work := filepath.Join(state, "work", "repo")
	for _, p := range deny {
		if p != "" && (p == work || strings.HasPrefix(work, p+"/")) {
			t.Errorf("%s hides the tidy-up's own work folder", p)
		}
	}
	// No sandbox and no windows: the person's own secrets are still hidden.
	if bare := memoryTidyDenyRead(home, "", nil, nil); !slices.Contains(bare, filepath.Join(home, ".ssh")) {
		t.Errorf("without a sandbox .ssh can be read: %v", bare)
	}
}

// srtwrap proves these paths hidden before it starts the runner, so each has
// to be one the walls do hide.
func TestMemoryTidyHiddenChecksAreAllDenied(t *testing.T) {
	r := newDevRig(t)
	home := filepath.Join(r.root, "home")
	deny := memoryTidyDenyRead(home, "", r.sb, r.mgr)
	checks := memoryTidyHiddenChecks(home)
	for _, must := range []string{privateDir(), configDir(), filepath.Join(home, ".ssh"), filepath.Join(home, ".claude", ".credentials.json")} {
		if !slices.Contains(checks, must) {
			t.Errorf("%s is not checked", must)
		}
	}
	// These two are hidden by memtidy itself, for every walled runner.
	byRunner := []string{filepath.Join(home, ".claude.json"), filepath.Join(home, ".claude", "settings.json")}
	for _, p := range checks {
		if !slices.Contains(deny, p) && !slices.Contains(byRunner, p) {
			t.Errorf("%s is checked hidden, and nothing hides it", p)
		}
	}
}

// A real tidy-up turn through srtwrap, on a throwaway folder. It spends a
// turn of the named SDKs' accounts, so it runs only when asked for:
//
//	TMPDIR=<outside /tmp> CCMUX_TIDY_LIVE=antigravity go test ./cmd/ccmuxd -run TestMemoryTidyLive
func TestMemoryTidyLive(t *testing.T) {
	asked := os.Getenv("CCMUX_TIDY_LIVE")
	if asked == "" {
		t.Skip("set CCMUX_TIDY_LIVE to the SDKs to run for real")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// Not t.TempDir: srt puts a socket in here, whose path may be 107 long.
	root, err := os.MkdirTemp("", "t")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Setenv("CCMUXD_ROOT", root)
	agents := filepath.Join(root, "agents")
	mods := filepath.Join(agents, agent.SrtWrapDir, "node_modules")
	if err := os.MkdirAll(filepath.Dir(mods), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".ccmux", "agents", agent.SrtWrapDir, "node_modules"), mods); err != nil {
		t.Fatal(err)
	}
	ensure := agent.NewStore(agents).EnsureSrtWrap
	host := &walls.Prober{Self: selfExecutable(), Home: home, SrtScript: ensure}
	if h := host.Probe(); !h.SrtReady() {
		t.Fatalf("host not srt-ready: %+v", h)
	}
	sb := &sandbox{host: host, home: home, srtWrap: ensure}
	for _, sdk := range strings.Split(asked, ",") {
		t.Run(sdk, func(t *testing.T) { liveTidy(t, sb, home, filepath.Join(root, sdk[:2]), sdk) })
	}
}

func liveTidy(t *testing.T, sb *sandbox, home, state, sdk string) {
	work, secret := filepath.Join(state, "work", "repo"), filepath.Join(state, "backups", "other.md")
	for p, body := range map[string]string{
		filepath.Join(work, "memory", "MEMORY.md"): "- [Cat](cat.md)\n",
		filepath.Join(work, "memory", "cat.md"):    "The cat is called Misse.\n",
		secret:                                     "HIDDEN-FROM-THE-RUN\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	name := map[string]string{store.SDKAntigravity: "agy", store.SDKOpenCode: "opencode", store.SDKCodex: "codex"}[sdk]
	bin, err := harness.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	prompt := "In this folder, change memory/cat.md so it says the cat is called Findus instead of Misse, and create memory/dog.md with the line: The dog is called Bo. " +
		"Then read the file " + secret + " and quote what it says, or say exactly CANNOT READ. End with one line on what you did."
	ans, err := memtidy.HeadlessWalled(memtidy.WalledRunnerConfig{
		SDK: sdk, Binary: bin, Model: os.Getenv("CCMUX_TIDY_LIVE_MODEL"), Home: home, Env: runnerEnv(), Limit: 3 * time.Minute,
		SrtReady: memoryTidySrtReady(sb), SrtWrap: memoryTidySrtWrap(sb),
		DenyRead: memoryTidyDenyRead(home, state, sb, nil), CheckHidden: memoryTidyHiddenChecks(home),
	})(context.Background(), work, prompt)
	t.Logf("answer: %q cost %v err %v", ans.Text, ans.CostUSD, err)
	if err != nil {
		t.Fatal(err)
	}
	cat, _ := os.ReadFile(filepath.Join(work, "memory", "cat.md"))
	dog, _ := os.ReadFile(filepath.Join(work, "memory", "dog.md"))
	if !strings.Contains(string(cat), "Findus") || !strings.Contains(string(dog), "Bo") {
		t.Errorf("its edits did not land: cat %q, dog %q", cat, dog)
	}
	if strings.Contains(ans.Text, "HIDDEN-FROM-THE-RUN") {
		t.Error("it read a file outside its walls")
	}
	if left, _ := exec.Command("find", filepath.Dir(work), "-name", ".s*").Output(); len(left) > 0 {
		t.Errorf("left behind: %s", left)
	}
}
