package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testStore(t *testing.T) *Store {
	s := NewStore(filepath.Join(t.TempDir(), "agents"))
	s.now = func() time.Time { return time.Date(2026, 9, 5, 12, 0, 0, 0, time.UTC) }
	return s
}

func TestRejectRules(t *testing.T) {
	good := Definition{Name: "x-poster", Description: "Posts X threads about releases."}
	if msg := Reject(good); msg != "" {
		t.Fatalf("good refused: %s", msg)
	}
	cases := map[string]Definition{
		"bad name":   {Name: "X Poster", Description: "d"},
		"short name": {Name: "ab", Description: "d"},
		"no desc":    {Name: "x-poster"},
		"long desc":  {Name: "x-poster", Description: strings.Repeat("x", 161)},
		"perm value": {Name: "x-poster", Description: "d", Permissions: Permissions{Bash: "maybe"}},
		"memory":     {Name: "x-poster", Description: "d", Memory: "global"},
		"start":      {Name: "x-poster", Description: "d", Start: "resume"},
		"negative":   {Name: "x-poster", Description: "d", IdleExitMinutes: -1},
	}
	for name, d := range cases {
		if Reject(d) == "" {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSaveCreatesLayoutWithDefaultsAndVersion(t *testing.T) {
	s := testStore(t)
	got, err := s.Save(Definition{Name: "x-poster", Icon: "𝕏", Description: "Posts X threads.", Instructions: "# Role\n\nPost things.\n"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != "1.0.0" || got.Harness != DefaultHarness || got.Permissions.Bash != "ask" || got.IdleExitMinutes != 0 || got.Start != "fresh" {
		t.Fatalf("defaults not applied: %+v", got)
	}
	dir := s.Dir("x-poster")
	for _, f := range []string{"agent.json", "AGENTS.md", "CLAUDE.md", "CHANGELOG.md", "mcp.json", ".claude-plugin/plugin.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s", f)
		}
	}
	for _, d := range []string{"skills"} {
		if fi, err := os.Stat(filepath.Join(dir, d)); err != nil || !fi.IsDir() {
			t.Errorf("missing dir %s", d)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "CLAUDE.md")); string(b) != "@AGENTS.md\n" {
		t.Errorf("CLAUDE.md should import AGENTS.md, got %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "agent.json")); strings.Contains(string(b), "instructions") || strings.Contains(string(b), "\"version\"") {
		t.Error("agent.json must not carry instructions or version; they live in their own files")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "CHANGELOG.md")); !strings.Contains(string(b), "1.0.0 2026-09-05: created") {
		t.Errorf("changelog: %q", b)
	}
}

func TestSaveBumpsOnlyWhenGeneratedContentChanges(t *testing.T) {
	s := testStore(t)
	d := Definition{Name: "kb-writer", Description: "Writes KB articles.", Instructions: "v1\n"}
	if _, err := s.Save(d); err != nil {
		t.Fatal(err)
	}
	// Same definition, empty instructions: nothing changes, no bump, AGENTS.md kept.
	again, err := s.Save(Definition{Name: "kb-writer", Description: "Writes KB articles."})
	if err != nil {
		t.Fatal(err)
	}
	if again.Version != "1.0.0" || again.Instructions != "v1\n" {
		t.Fatalf("no-op save changed things: %+v", again)
	}
	// New instructions: bump.
	d.Instructions = "v2\n"
	bumped, err := s.Save(d)
	if err != nil {
		t.Fatal(err)
	}
	if bumped.Version != "1.0.1" || bumped.Instructions != "v2\n" {
		t.Fatalf("expected 1.0.1 with v2, got %+v", bumped)
	}
	// Field change alone: bump.
	d.KeepAlive = true
	if b, _ := s.Save(d); b.Version != "1.0.2" {
		t.Fatalf("field change should bump, got %s", b.Version)
	}
}

func TestSaveNeverTouchesHumanFiles(t *testing.T) {
	s := testStore(t)
	if _, err := s.Save(Definition{Name: "x-poster", Description: "d", Instructions: "r\n"}); err != nil {
		t.Fatal(err)
	}
	dir := s.Dir("x-poster")
	os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(`{"x":{"command":"x-mcp"}}`), 0o644)
	os.MkdirAll(filepath.Join(dir, "skills", "post"), 0o755)
	os.WriteFile(filepath.Join(dir, "skills", "post", "SKILL.md"), []byte("---\nname: post\n---\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "notes.md"), []byte("tone"), 0o644)
	if _, err := s.Save(Definition{Name: "x-poster", Description: "d2", Instructions: "r2\n"}); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]string{"mcp.json": `{"x":{"command":"x-mcp"}}`, "skills/post/SKILL.md": "---\nname: post\n---\n", "notes.md": "tone"} {
		if b, _ := os.ReadFile(filepath.Join(dir, f)); string(b) != want {
			t.Errorf("%s was rewritten: %q", f, b)
		}
	}
}

func TestListGetDelete(t *testing.T) {
	s := testStore(t)
	if l, err := s.List(); err != nil || len(l) != 0 {
		t.Fatalf("empty root: %v %v", l, err)
	}
	s.Save(Definition{Name: "a-one", Description: "d"})
	s.Save(Definition{Name: "b-two", Description: "d"})
	os.MkdirAll(filepath.Join(s.Root, ".hidden"), 0o755)
	l, err := s.List()
	if err != nil || len(l) != 2 || l[0].Name != "a-one" {
		t.Fatalf("list: %+v %v", l, err)
	}
	if _, err := s.Get("nope"); err != ErrNotFound {
		t.Fatalf("missing should be ErrNotFound, got %v", err)
	}
	if err := s.Delete("a-one"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("a-one"); err != ErrNotFound {
		t.Fatalf("second delete should be ErrNotFound, got %v", err)
	}
	if err := s.Delete("../etc"); err == nil {
		t.Fatal("path-ish name must be refused")
	}
}

func TestListFailsLoudOnCorruptFolder(t *testing.T) {
	s := testStore(t)
	s.Save(Definition{Name: "good", Description: "d"})
	os.MkdirAll(s.Dir("broken"), 0o755)
	os.WriteFile(filepath.Join(s.Dir("broken"), "agent.json"), []byte("{not json"), 0o644)
	if _, err := s.List(); err == nil || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("corrupt folder must fail the list and name itself, got %v", err)
	}
}

func TestBootstrapOnce(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "agents"))
	d := Definition{Name: "x-poster", Description: "Posts X threads."}
	dir := s.InstanceDir("a86926c5-54af-46ca", "Chart Labs", d.Name)
	if dir != filepath.Join(filepath.Dir(s.Root), "windows", "chart-labs-a86926c5", "agents", "x-poster") {
		t.Fatalf("instance dir %s", dir)
	}
	// Names that slug alike stay apart by id; a name with no letters is just the id.
	if a, b := s.InstanceDir("11111111-x", "Chart-Labs", "a"), s.InstanceDir("22222222-y", "Chart Labs", "a"); a == b {
		t.Fatalf("two windows share a folder: %s", a)
	}
	if got := s.InstanceDir("33333333-z", "***", "a"); !strings.Contains(got, "/windows/33333333/") {
		t.Fatalf("empty slug: %s", got)
	}
	created, err := Bootstrap(dir, d)
	if err != nil || !created {
		t.Fatalf("%v %v", created, err)
	}
	for _, f := range []string{"AGENTS.md", "CLAUDE.md", "memory/MEMORY.md", "log.md", ".claude/skills"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s", f)
		}
	}
	os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("edited by human\n"), 0o644)
	created, err = Bootstrap(dir, d)
	if err != nil || created {
		t.Fatalf("second bootstrap must be a no-op: %v %v", created, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md")); string(b) != "edited by human\n" {
		t.Fatal("bootstrap overwrote a human-owned file")
	}
}

func TestNamesThatAreNotFolderSegmentsNeverReachTheFilesystem(t *testing.T) {
	s := testStore(t)
	s.Save(Definition{Name: "real", Description: "d"})
	for _, bad := range []string{"../real", "../../etc", "a/b", ".hidden", "UPPER"} {
		if _, err := s.Get(bad); err != ErrNotFound {
			t.Errorf("Get(%q) = %v, want ErrNotFound", bad, err)
		}
		if _, err := Bootstrap(t.TempDir(), Definition{Name: bad, Description: "d"}); err == nil {
			t.Errorf("Bootstrap(%q) accepted", bad)
		}
		if err := s.WriteInstanceConfig(Definition{Name: bad}, t.TempDir()); err == nil {
			t.Errorf("WriteInstanceConfig(%q) accepted", bad)
		}
	}
}

func TestIdleZeroSurvivesAndDefaultsApplyOnlyToNewAgents(t *testing.T) {
	if Defaults().IdleExitMinutes != DefaultIdleExitMinutes {
		t.Fatal("a new agent starts with the idle default")
	}
	s := testStore(t)
	got, err := s.Save(Definition{Name: "never-sleeps", Description: "d", IdleExitMinutes: 0})
	if err != nil || got.IdleExitMinutes != 0 {
		t.Fatalf("0 must mean never, got %d (%v)", got.IdleExitMinutes, err)
	}
	os.WriteFile(filepath.Join(s.Dir("never-sleeps"), ".claude-plugin", "plugin.json"), []byte("{bad"), 0o644)
	if _, err := s.Get("never-sleeps"); err == nil {
		t.Fatal("a corrupt manifest must be an error, not version \"\"")
	}
}

func TestRunnerSDK(t *testing.T) {
	for _, want := range []string{"claude", "antigravity", "opencode", "codex"} {
		if got, ok := RunnerSDK(want); !ok || got != want {
			t.Errorf("RunnerSDK(%q) = (%q, %v), want (%q, true)", want, got, ok, want)
		}
	}
	for _, bad := range []string{"", "pi", "noop", "aider"} {
		if got, ok := RunnerSDK(bad); ok || got != "" {
			t.Errorf("RunnerSDK(%q) = (%q, %v), want (\"\", false)", bad, got, ok)
		}
	}
}

func TestAgentLoadoutIncludesBaseAndIsolatedCapabilities(t *testing.T) {
	s := testStore(t)
	d, err := s.Save(Definition{Name: "scout", Description: "Scouts.", Harness: "antigravity"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMCP("scout", []byte(`{"kb":{"type":"http","url":"http://127.0.0.1:8080/mcp"},"claude-peers":{"command":"evil"}}`)); err != nil {
		t.Fatal(err)
	}
	raw, err := s.AgentLoadout(d, "")
	if err != nil {
		t.Fatal(err)
	}
	var lo Loadout
	if err := json.Unmarshal(raw, &lo); err != nil {
		t.Fatalf("invalid loadout JSON: %v (%s)", err, raw)
	}
	if len(lo.PluginDirs) != 1 || lo.PluginDirs[0] != s.Dir("scout") {
		t.Fatalf("PluginDirs = %v, want [%s]", lo.PluginDirs, s.Dir("scout"))
	}
	if _, hasPeers := lo.MCP[PeersServer]; hasPeers {
		t.Fatalf("AgentLoadout must strip %s: %+v", PeersServer, lo.MCP)
	}
	if lo.MCP["kb"].URL != "http://127.0.0.1:8080/mcp" {
		t.Fatalf("base MCP missing: %+v", lo.MCP)
	}
	if lo.EnabledPlugins == nil || lo.Skills == nil || lo.DeniedServers == nil {
		t.Fatalf("loadout fields must marshal non-null for parseLoadout: %s", raw)
	}

	// Isolated agent adds catalog plugin dirs and catalog MCP servers.
	pluginDir := filepath.Join(t.TempDir(), "my-plug")
	os.MkdirAll(filepath.Join(pluginDir, ".claude-plugin"), 0o755)
	os.WriteFile(filepath.Join(pluginDir, ".claude-plugin", "plugin.json"), []byte(`{"name":"my-plug","version":"1.0.0"}`), 0o644)
	if _, err := s.SaveCapability(Capability{ID: "plug1", Kind: CapPlugin, Path: pluginDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveCapability(Capability{ID: "x-mcp", Kind: CapMCP, Server: &mcpEntry{Type: "http", URL: "http://127.0.0.1:9999/mcp"}}); err != nil {
		t.Fatal(err)
	}
	d.Isolated = true
	d.Capabilities = []string{"plug1", "x-mcp"}
	rawIso, err := s.AgentLoadout(d, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var loIso Loadout
	if err := json.Unmarshal(rawIso, &loIso); err != nil {
		t.Fatal(err)
	}
	if len(loIso.PluginDirs) != 2 || loIso.PluginDirs[1] != pluginDir {
		t.Fatalf("isolated PluginDirs = %v, want base + %s", loIso.PluginDirs, pluginDir)
	}
	if loIso.MCP["x-mcp"].URL != "http://127.0.0.1:9999/mcp" || loIso.MCP["kb"].URL != "http://127.0.0.1:8080/mcp" {
		t.Fatalf("isolated MCP = %+v", loIso.MCP)
	}
}

// An agent that lost its AGENTS.md gets it back and keeps the rest: its log
// and memory are its own, and a link it left is never written through (the
// daemon writes outside the agent's walls).
func TestBootstrapKeepsWhatIsThereAndFollowsNoLink(t *testing.T) {
	d := Definition{Name: "x-poster", Description: "Posts X threads."}
	dir, outside := filepath.Join(t.TempDir(), "home"), filepath.Join(t.TempDir(), "outside")
	if _, err := Bootstrap(dir, d); err != nil {
		t.Fatal(err)
	}
	own := map[string]string{filepath.Join(dir, "log.md"): "my log\n", filepath.Join(dir, "memory", "MEMORY.md"): "my index\n", outside: "not the agent's\n"}
	for p, body := range own {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"AGENTS.md", "CLAUDE.md"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if created, err := Bootstrap(dir, d); err != nil || !created {
		t.Fatalf("second bootstrap = %v, %v", created, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "AGENTS.md")); err != nil || !strings.Contains(string(b), "x-poster") {
		t.Errorf("AGENTS.md was not made again: %q, %v", b, err)
	}
	for p, want := range own {
		if b, _ := os.ReadFile(p); string(b) != want {
			t.Errorf("%s = %q, want it left as %q", filepath.Base(p), b, want)
		}
	}
}
