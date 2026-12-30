package runner

import (
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// browserRig is a walled rig whose sessions run at mode, with a browser of
// the version named, "" for none installed.
func browserRig(t *testing.T, mode walls.RepoMode, version string) (*walledRig, *string) {
	t.Helper()
	w := newWalledRig(t)
	cfg := &w.sup.cfg
	cfg.SandboxMeta = func(store.RunnerSession) (string, string, error) { return string(mode), "sig", nil }
	cfg.Browser = func() (Browser, bool) {
		return Browser{Script: "/agents/srt-wrap/browser.mjs", Install: "/agents/browser/" + version, Shell: "/agents/browser/shell"}, version != ""
	}
	cfg.Brief = func(store.RunnerSession) (string, error) { return "BRIEF", nil }
	cfg.BrowserBrief = func(has bool) string {
		if has {
			return "HAS-BROWSER"
		}
		return "NO-BROWSER"
	}
	cfg.AgySidecar = func() (string, string, error) { return "/agents/agy/serve.mjs", "/usr/bin/node", nil }
	cfg.Agy, cfg.OpenCode, cfg.CodexAcp = "/bin/agy", "/bin/opencode", "/bin/codex-acp"
	return w, &version
}

func browserArg(t *testing.T, sp Spec) *Browser {
	t.Helper()
	for i := 0; i+1 < len(sp.Args); i += 2 {
		if sp.Args[i] == browserFlag {
			var b Browser
			if err := json.Unmarshal([]byte(sp.Args[i+1]), &b); err != nil {
				t.Fatal(err)
			}
			return &b
		}
	}
	return nil
}

func TestOnlyTheMiddleLevelGetsABrowserOnEverySDK(t *testing.T) {
	for _, sdk := range []string{store.SDKClaude, store.SDKAntigravity, store.SDKOpenCode, store.SDKCodex} {
		for _, mode := range []walls.RepoMode{walls.RepoModeBuilder, walls.RepoModeStrict, walls.RepoModeStandard} {
			w, _ := browserRig(t, mode, "1.0.0-aa")
			sess := store.RunnerSession{ID: "s1", SDK: sdk, Cwd: w.worktree, Role: store.RoleBuilder}
			sp, err := w.sup.cfg.BuildSpec(sess, w.paths)
			if err != nil {
				t.Fatalf("%s %s: %v", sdk, mode, err)
			}
			b, want := browserArg(t, sp), mode == walls.RepoModeBuilder
			if (b != nil) != want || strings.Contains(sp.Brief, "HAS-BROWSER") != want || strings.Contains(sp.Runs, " browser=1.0.0-aa") != want {
				t.Errorf("%s %s: browser %+v, brief %q, runs %q; want it: %v", sdk, mode, b, sp.Brief, sp.Runs, want)
			}
			if want && b.Dir != w.paths.OwnDir("s1")+"/browser" {
				t.Errorf("%s: its folder is %s, not the session's own", sdk, b.Dir)
			}
			if want && sp.BrowserInstall() != "/agents/browser/1.0.0-aa" {
				t.Errorf("%s: BrowserInstall() = %q", sdk, sp.BrowserInstall())
			}
		}
	}
}

func TestABuilderInAnOpenRepoGetsNoBrowser(t *testing.T) {
	w, _ := browserRig(t, walls.RepoModeOff, "1.0.0-aa")
	w.srt = func(store.RunnerSession, Paths) (*walls.SrtSpec, error) { return nil, nil }
	sp, err := w.sup.cfg.BuildSpec(store.RunnerSession{ID: "s1", Cwd: w.worktree}, w.paths)
	if err != nil || browserArg(t, sp) != nil || sp.Brief != "BRIEF" {
		t.Fatalf("args %v brief %q err %v", sp.Args, sp.Brief, err)
	}
}

func TestAMissingBrowserFailsNoStartAndIsPickedUpLater(t *testing.T) {
	w, version := browserRig(t, walls.RepoModeBuilder, "")
	b, err := w.sup.Create(builder())
	if err != nil {
		t.Fatal(err)
	}
	if !w.units.active[w.paths.Unit(b.ID)] || browserArg(t, w.spec(b.ID)) != nil {
		t.Fatal("it starts, without a browser")
	}
	brief, err := os.ReadFile(w.paths.BriefFile(b.ID))
	if err != nil || !strings.HasPrefix(string(brief), "BRIEF") || !strings.Contains(string(brief), "NO-BROWSER") {
		t.Fatalf("its brief says it has none: %q %v", brief, err)
	}
	script, _, _ := w.sup.cfg.Sidecar()
	now := func() string { return RunsMark(w.sup.cfg.Claude, script, w.sup.cfg.RunnerCode) }
	if w.sup.startedOnOther(b.ID, now()) {
		t.Fatal("nothing changed, so nothing restarts it")
	}
	*version = "1.0.0-aa"
	if !w.sup.startedOnOther(b.ID, now()) {
		t.Fatal("the browser is there now: it reads as started on something else")
	}
}

func TestANewBrowserVersionRestartsTheSessionsThatHaveOne(t *testing.T) {
	w, version := browserRig(t, walls.RepoModeBuilder, "1.0.0-aa")
	b, err := w.sup.Create(builder())
	if err != nil {
		t.Fatal(err)
	}
	script, _, _ := w.sup.cfg.Sidecar()
	mark := RunsMark(w.sup.cfg.Claude, script, w.sup.cfg.RunnerCode)
	if w.sup.startedOnOther(b.ID, mark) {
		t.Fatal("the same version restarts nothing")
	}
	*version = "" // a new build's browser is still being fetched
	if w.sup.startedOnOther(b.ID, mark) {
		t.Fatal("a restart now would take its working browser away")
	}
	*version = "1.0.1-bb"
	if !w.sup.startedOnOther(b.ID, mark) {
		t.Fatal("another version does")
	}
}

// The two sides name the flag's fields apart (claudeserve/browsertools.mjs
// FIELDS), and one that differs fails every start that has a browser.
func TestTheBrowserFlagNamesTheFieldsTheRunnerReads(t *testing.T) {
	src, err := os.ReadFile("../agent/claudeserve/browsertools.mjs")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`const FIELDS = (\[[^\]]*\]);`).FindSubmatch(src)
	if m == nil {
		t.Fatal("browsertools.mjs has no FIELDS list")
	}
	var want []string
	if err := json.Unmarshal(m[1], &want); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(Browser{Script: "s", Install: "i", Shell: "h", Dir: "d"})
	var got map[string]string
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	keys := slices.Sorted(maps.Keys(got))
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Fatalf("the daemon sends %v, the runner reads %v", keys, want)
	}
}
