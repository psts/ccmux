package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/harness"
)

func TestHasChat(t *testing.T) {
	for name, want := range map[string]bool{"opencode": true, harness.Builtin: true, "pi": false, "codex": false, "": false} {
		if HasChat(name) != want {
			t.Errorf("HasChat(%q) = %v", name, !want)
		}
	}
}

func TestOfflineReadsRefuseAHarnessWithNoChat(t *testing.T) {
	ctx := context.Background()
	if _, err := OfflineSessions(ctx, "pi", t.TempDir(), "/x"); err == nil || !strings.Contains(err.Error(), "no chat history") {
		t.Errorf("sessions: %v", err)
	}
	if _, err := OfflineTranscript(ctx, "codex", t.TempDir(), "/x", "s"); err == nil || !strings.Contains(err.Error(), "no chat history") {
		t.Errorf("transcript: %v", err)
	}
	// Claude with no sidecar written yet says so rather than failing on a
	// missing file deep inside node.
	if _, err := OfflineSessions(ctx, harness.Builtin, t.TempDir(), "/x"); err == nil || !strings.Contains(err.Error(), "not installed yet") {
		t.Errorf("claude before first start: %v", err)
	}
}

// installClaudeServeDeps compares the pin with the RESOLVED version in
// node_modules, before (skip) and after (verify) npm ci. That only ever
// matches an exact version: a range like ^0.3.273 would install on every
// start and then fail the verify, and no claude agent could start. And npm
// ci refuses a lock that disagrees with package.json, so a pin bump that
// forgets to regenerate the lock would break every claude start: the two
// embedded files must name the same version.
func TestClaudeSDKPinIsAnExactVersionAndTheLockAgrees(t *testing.T) {
	v, err := pinnedSDKVersion()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(v) {
		t.Fatalf("claudeserve/package.json pins %q; it must be an exact x.y.z", v)
	}
	if got := installedSDKVersion(t.TempDir()); got != "" {
		t.Fatalf("no node_modules reads as %q, want empty", got)
	}
	body, err := claudeServeFiles.ReadFile("claudeserve/package-lock.json")
	if err != nil {
		t.Fatal(err)
	}
	var lock struct {
		Packages map[string]struct {
			Version      string            `json:"version"`
			Dependencies map[string]string `json:"dependencies"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(body, &lock); err != nil {
		t.Fatal(err)
	}
	if got := lock.Packages[""].Dependencies[sdkPackage]; got != v {
		t.Errorf("the lock's root wants %q, package.json pins %q: regenerate package-lock.json", got, v)
	}
	if got := lock.Packages["node_modules/"+sdkPackage].Version; got != v {
		t.Errorf("the lock resolves %q, package.json pins %q: regenerate package-lock.json", got, v)
	}
}

// Every embedded file that is not a test ships, and everything that ships
// is embedded: the two lists are hand-kept, and a module embedded but left
// off the shipped list fails at agent start (its import is missing) with
// every Go test green.
func TestClaudeServeEmbedAndShippedListsAgree(t *testing.T) {
	entries, err := claudeServeFiles.ReadDir("claudeserve")
	if err != nil {
		t.Fatal(err)
	}
	var embedded []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".test.mjs") {
			embedded = append(embedded, e.Name())
		}
	}
	slices.Sort(embedded)
	shipped := slices.Clone(claudeServeShipped)
	slices.Sort(shipped)
	if !slices.Equal(embedded, shipped) {
		t.Errorf("embedded %v, shipped %v", embedded, shipped)
	}
	if !slices.Contains(claudeServeShipped, "package-lock.json") {
		t.Error("the lock ships with the sidecar")
	}
}

// Every module in the folder that is not a test is embedded: a new module
// left off the embed line is missing at the runner's start (its import
// fails, and the session never comes up) while every node test passes.
func TestEveryClaudeServeModuleIsEmbedded(t *testing.T) {
	onDisk, err := os.ReadDir("claudeserve")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range onDisk {
		name := e.Name()
		if !strings.HasSuffix(name, ".mjs") || strings.HasSuffix(name, ".test.mjs") {
			continue
		}
		if _, err := claudeServeFiles.ReadFile("claudeserve/" + name); err != nil {
			t.Errorf("claudeserve/%s is not embedded (claudeserve.go's go:embed line and claudeServeShipped)", name)
		}
	}
}

// The offline reads run the sidecar's sessions/export verbs; a stub script
// stands in for it. Sessions are filtered to the pane's folder (a session
// elsewhere is not this agent's, however new) and ordered newest first.
func TestClaudeOfflineReadsThroughTheSidecar(t *testing.T) {
	if _, err := harness.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	root, dir := t.TempDir(), t.TempDir()
	script := ClaudeServeScript(root)
	os.MkdirAll(filepath.Dir(script), 0o755)
	stub := `const a = process.argv.slice(2);
if (a[0] === "sessions") console.log(JSON.stringify([
  {id: "old", title: "older here", directory: a[2], time: {updated: 5}},
  {id: "elsewhere", title: "newest but not here", directory: "/somewhere/else", time: {updated: 99}},
  {id: "new", title: "newest here", directory: a[2], time: {updated: 9}}]));
else if (a[0] === "export") console.log(JSON.stringify({messages: [
  {info: {id: "u1", role: "user", time: {created: 1}}, parts: [{id: "u1.0", messageID: "u1", type: "text", text: "asked " + a[4]}]},
  {info: {id: "a1", role: "assistant", time: {created: 2}}, parts: [{id: "a1.0", messageID: "a1", type: "tool", tool: "Bash", state: {status: "completed", input: {command: "ls"}, output: "a.go", title: "ls"}}]}]}));
else { console.error("bad verb " + a[0]); process.exit(2); }
`
	if err := os.WriteFile(script, []byte(stub), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sessions, err := ClaudeOfflineSessions(ctx, root, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 || sessions[0].ID != "new" || sessions[0].Updated != 9 || sessions[1].ID != "old" {
		t.Fatalf("sessions in %s: %+v", dir, sessions)
	}
	turns, err := ClaudeOfflineTranscript(ctx, root, dir, "new")
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[0].Parts[0].Text != "asked new" || turns[1].Parts[0].Tool != "Bash" || turns[1].Parts[0].Output != "a.go" {
		t.Fatalf("transcript: %+v", turns)
	}
	// The thread page reads the same export as the sidecar wrote it, nothing
	// dropped: fields the chat view's reader does not know stay in.
	raw, err := ClaudeOfflineMessages(ctx, root, dir, "new", "--media", "/m")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"asked new"`) || !strings.Contains(string(raw), `"messageID":"a1"`) || raw[0] != '[' {
		t.Fatalf("raw messages: %s", raw)
	}
	// A verb the stub refuses surfaces its stderr, not a silent empty answer.
	os.WriteFile(script, []byte(`console.error("store locked"); process.exit(3);`), 0o644)
	if _, err := ClaudeOfflineSessions(ctx, root, dir); err == nil || !strings.Contains(err.Error(), "store locked") {
		t.Fatalf("stderr must reach the caller: %v", err)
	}
	if _, err := ClaudeOfflineMessages(ctx, root, dir, "new"); err == nil || !strings.Contains(err.Error(), "store locked") {
		t.Fatalf("stderr must reach the caller: %v", err)
	}
	// A read that worked and still had something to say is heard in the
	// daemon's log: the export has no other way to tell anyone that a
	// picture of the conversation could not be kept. A read with nothing to
	// say logs nothing.
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	os.WriteFile(script, []byte(`console.error("image not kept at /m/x.png: ENOSPC"); console.log(JSON.stringify({messages: [{info: {id: "u1"}}]}))`), 0o644)
	if raw, err := ClaudeOfflineMessages(ctx, root, dir, "new"); err != nil || !strings.Contains(string(raw), `"u1"`) {
		t.Fatalf("a warning does not fail the read: %s %v", raw, err)
	}
	if !strings.Contains(logged.String(), "claude sidecar export: image not kept at /m/x.png: ENOSPC") {
		t.Fatalf("the warning was dropped: %q", logged.String())
	}
	logged.Reset()
	os.WriteFile(script, []byte(`console.log(JSON.stringify({messages: []}))`), 0o644)
	if _, err := ClaudeOfflineMessages(ctx, root, dir, "new"); err != nil || logged.Len() != 0 {
		t.Fatalf("a quiet read logs nothing: %q %v", logged.String(), err)
	}
	// A conversation with nothing in it is an empty list, not null.
	os.WriteFile(script, []byte(`console.log("{}")`), 0o644)
	if raw, err := ClaudeOfflineMessages(ctx, root, dir, "new"); err != nil || string(raw) != "[]" {
		t.Fatalf("an empty export: %s %v", raw, err)
	}
}

// npm is "#!/usr/bin/env node": under the daemon's bare PATH, node must be
// found through the folder of the node the install was given, or npm dies
// with 127 before it starts. A fake npm that needs node on its PATH stands
// in for the real one; the test's PATH holds only the fake. A nil return
// already proves the install left the pinned version (the function checks).
func TestInstallClaudeServeDepsPutsNodeOnNpmsPath(t *testing.T) {
	want, err := pinnedSDKVersion()
	if err != nil {
		t.Fatal(err)
	}
	nodeDir, npmDir, dir := t.TempDir(), t.TempDir(), t.TempDir()
	node := filepath.Join(nodeDir, "node")
	os.WriteFile(node, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	// Absolute /bin/mkdir: the test's PATH has no system folders, on purpose.
	fakeNpm := `#!/bin/sh
command -v node >/dev/null 2>&1 || { echo "/usr/bin/env: 'node': No such file or directory" >&2; exit 127; }
/bin/mkdir -p node_modules/` + sdkPackage + ` && printf '{"version":"` + want + `"}' > node_modules/` + sdkPackage + `/package.json
`
	os.WriteFile(filepath.Join(npmDir, "npm"), []byte(fakeNpm), 0o755)
	t.Setenv("PATH", npmDir) // npm findable, node NOT: the daemon's situation
	if err := installClaudeServeDeps(dir, node); err != nil {
		t.Fatalf("npm must run with node's folder on its PATH: %v", err)
	}
	// Already installed: npm is not run again, so a broken npm is never seen.
	os.WriteFile(filepath.Join(npmDir, "npm"), []byte("#!/bin/sh\nexit 9\n"), 0o755)
	if err := installClaudeServeDeps(dir, node); err != nil {
		t.Fatalf("a matching install must skip npm: %v", err)
	}
}

// EnsureClaudeServe writes the embedded files and skips the install when
// the pinned SDK is already there; the marker stands in for node_modules.
func TestEnsureClaudeServeWritesFilesAndSkipsAnInstalledSDK(t *testing.T) {
	if _, err := harness.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	want, err := pinnedSDKVersion()
	if err != nil {
		t.Fatal(err)
	}
	st := NewStore(t.TempDir())
	marker := filepath.Join(st.Root, ClaudeServeDir, "node_modules", sdkPackage, "package.json")
	os.MkdirAll(filepath.Dir(marker), 0o755)
	os.WriteFile(marker, []byte(`{"version":"`+want+`"}`), 0o644)
	script, node, err := st.EnsureClaudeServe()
	if err != nil {
		t.Fatal(err)
	}
	if script != ClaudeServeScript(st.Root) || node == "" {
		t.Errorf("script %q node %q", script, node)
	}
	for _, name := range claudeServeShipped {
		if _, err := os.Stat(filepath.Join(st.Root, ClaudeServeDir, name)); err != nil {
			t.Errorf("%s not written: %v", name, err)
		}
	}
	if _, _, err := st.EnsureClaudeServe(); err != nil {
		t.Errorf("second call: %v", err)
	}
	// An upgraded daemon must land ITS sidecar over whatever an older one
	// wrote, or the chat drifts from the Go client on exactly the hosts that
	// already ran an agent. A file nobody ships (the install's own notes)
	// is left alone.
	notes := filepath.Join(st.Root, ClaudeServeDir, "node_modules", ".package-lock.json")
	os.WriteFile(notes, []byte("{}"), 0o644)
	for _, name := range claudeServeShipped {
		os.WriteFile(filepath.Join(st.Root, ClaudeServeDir, name), []byte("// stale sidecar from an older daemon\n"), 0o644)
	}
	if _, _, err := st.EnsureClaudeServe(); err != nil {
		t.Fatalf("over stale files: %v", err)
	}
	for _, name := range claudeServeShipped {
		want, _ := claudeServeFiles.ReadFile("claudeserve/" + name)
		got, _ := os.ReadFile(filepath.Join(st.Root, ClaudeServeDir, name))
		if string(got) != string(want) {
			t.Errorf("%s was not replaced by the embedded copy", name)
		}
	}
	if got, _ := os.ReadFile(notes); string(got) != "{}" {
		t.Error("the install's own files under node_modules must not be touched")
	}
	for _, name := range []string{"translate.test.mjs", "routes.test.mjs", "agent.test.mjs", "args.test.mjs", "runnerstate.test.mjs", "runnerturns.test.mjs"} {
		if _, err := os.Stat(filepath.Join(st.Root, ClaudeServeDir, name)); err == nil {
			t.Errorf("%s is a test, not shipped", name)
		}
	}
}

// Every module a shipped sidecar file imports is itself shipped: a new
// module added to the source tree but not to claudeServeShipped (and the
// embed beside it) passes node --check and node --test against the tree
// and then fails every claude start with ERR_MODULE_NOT_FOUND in the
// extracted folder. The test files import the modules too but are not
// shipped, which is the row this must not flag.
func TestClaudeServeShipsEveryImportedModule(t *testing.T) {
	shipped := map[string]bool{}
	for _, name := range claudeServeShipped {
		shipped[name] = true
	}
	localImport := regexp.MustCompile(`from "\./([^"/]+\.mjs)"`)
	for _, name := range claudeServeShipped {
		if strings.HasSuffix(name, ".test.mjs") {
			t.Errorf("%s is a test file and must not ship", name)
		}
		if !strings.HasSuffix(name, ".mjs") {
			continue
		}
		src, err := claudeServeFiles.ReadFile("claudeserve/" + name)
		if err != nil {
			t.Fatalf("%s is shipped but not embedded: %v", name, err)
		}
		for _, m := range localImport.FindAllStringSubmatch(string(src), -1) {
			if !shipped[m[1]] {
				t.Errorf("%s imports ./%s, which is not in claudeServeShipped", name, m[1])
			}
		}
	}
}
