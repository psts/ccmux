package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/jobs"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/threads"
	"ccmux.dev/ccmuxd/internal/tmux"
	"ccmux.dev/ccmuxd/internal/tunnels"
	"ccmux.dev/ccmuxd/internal/walls"
	"ccmux.dev/ccmuxd/internal/wtsweep"
)

// testSandbox is a sandbox over settings the test holds and a host that
// walls (or does not), with no real trial unit.
func testSandbox(t *testing.T, set *walls.Settings, hostWalls *bool) *sandbox {
	t.Helper()
	home := claudeHome(t)
	run := func(_ context.Context, name string, _ ...string) (string, error) {
		if name == "systemd-run" && !*hostWalls {
			return walls.ErrNoWalls.Error() + ": it runs in the daemon's own mount namespace", errors.New("exit status 97")
		}
		return "", nil
	}
	tmp := t.TempDir()
	return &sandbox{
		settings:    func() (walls.Settings, error) { return *set, nil },
		home:        home,
		caches:      filepath.Join(tmp, "walled-caches"),
		sessions:    filepath.Join(tmp, "sessions"),
		sockets:     filepath.Join(tmp, "sockets"),
		paneState:   filepath.Join(tmp, "pane-sandbox"),
		paneRuntime: filepath.Join(tmp, "pane-run"),
		host:        &walls.Prober{Self: "/bin/ccmuxd", Home: home, Run: run},
	}
}

// claudeHome is a home folder in which Claude Code has run: its folder
// with the person's settings and hooks in it, and its state file.
func claudeHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "go", "pkg", "mod"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(home, ".claude", "settings.json"), filepath.Join(home, ".claude.json")} {
		if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// gitRepo makes a real repo with one worktree under dir.
func gitRepo(t *testing.T, dir string) (repo, worktree string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo, worktree = filepath.Join(dir, "app"), filepath.Join(dir, "wt", "app-1", "task-1")
	git := func(in string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = in
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(repo, "init", "-q", "-b", "main")
	git(repo, "commit", "-q", "--allow-empty", "-m", "init")
	git(repo, "worktree", "add", "-q", "-b", "task/1", worktree)
	return repo, worktree
}

func on() walls.Settings {
	s := walls.Defaults()
	s.On = true
	return s
}

// What opens a door outside the walls to whoever reads it is hidden from
// every walled unit: the API token's folder, the daemon's config folder
// (the bus's secret, the accounts' keys), and the other kind of unit's
// shared folders.
func TestTheDaemonsSecretsAreHiddenFromEveryWalledUnit(t *testing.T) {
	set, host := on(), true
	sb := testSandbox(t, &set, &host)
	sb.jobs = "/state/jobs"
	repo, worktree := gitRepo(t, t.TempDir())
	job, err := sb.jobWalls(jobs.New{Kind: taskq.MergeKind, Input: taskq.LandInput{Work: []taskq.Work{{RepoPath: repo, Worktree: worktree}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{privateDir(), configDir(), filepath.Dir(apiTokenFile())} {
		if !slices.Contains(job.Hidden, secret) {
			t.Errorf("a job can read %s: %v", secret, job.Hidden)
		}
	}
	for _, theirs := range []string{sb.sessions, sb.sockets, sb.paneStateDir(), sb.paneRunDir()} {
		if !slices.Contains(job.Hidden, theirs) {
			t.Errorf("a job sees %s: a session's spec carries its bus token, and its socket takes a prompt: %v", theirs, job.Hidden)
		}
		if fi, err := os.Stat(theirs); err != nil || !fi.IsDir() {
			t.Errorf("jobWalls must pre-create %s so InaccessiblePaths mounts it: fi=%v err=%v", theirs, fi, err)
		}
	}
	if slices.Contains(job.Hidden, "/state/jobs") {
		t.Error("a job must still find its own spec")
	}
}

func TestTheSettingDecidesAndIsNeverGuessed(t *testing.T) {
	set, host := walls.Defaults(), true
	sb := testSandbox(t, &set, &host)
	repo, worktree := gitRepo(t, t.TempDir())
	paths := runner.Paths{State: "/state/sessions", Runtime: "/run/ccmuxd/s"}
	builder := store.RunnerSession{ID: "b1", Role: store.RoleBuilder, Repo: repo, Worktree: worktree, Cwd: worktree}
	if spec, err := sb.sessionSrtSpec(builder, paths); spec != nil || err != nil {
		t.Fatalf("off: no walls: %+v %v", spec, err)
	}
	sb.settings = func() (walls.Settings, error) { return walls.Settings{}, errors.New("database is locked") }
	if _, err := sb.sessionSrtSpec(builder, paths); err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("settings that cannot be read start nothing: a guess of \"off\" would run it open: %v", err)
	}
	if _, err := sb.jobWalls(jobs.New{Kind: taskq.MergeKind, Input: taskq.LandInput{}}); err == nil {
		t.Fatal("and no job either")
	}
}

func TestAHostThatCannotWallRefusesTheStartAndSaysWhatToDo(t *testing.T) {
	set, host := on(), false
	sb := testSandbox(t, &set, &host)
	repo, worktree := gitRepo(t, t.TempDir())
	paths := runner.Paths{State: "/state/sessions", Runtime: "/run/ccmuxd/s"}
	_, err := sb.sessionSrtSpec(store.RunnerSession{ID: "b1", Role: store.RoleBuilder, Repo: repo, Worktree: worktree, Cwd: worktree}, paths)
	if err == nil || !strings.Contains(err.Error(), "this host cannot run srt") || !strings.Contains(err.Error(), "Settings > Sandbox") {
		t.Fatalf("session: %v", err)
	}
	_, err = sb.jobWalls(jobs.New{Kind: taskq.MergeKind, Input: taskq.LandInput{Work: []taskq.Work{{RepoPath: repo, Worktree: worktree}}}})
	if err == nil || !strings.Contains(err.Error(), "does not wall a unit") {
		t.Fatalf("job: %v", err)
	}
}

func TestAMergeIsWalledIntoItsReposWithHooksAndConfigSealed(t *testing.T) {
	set, host := on(), true
	sb := testSandbox(t, &set, &host)
	repo, worktree := gitRepo(t, t.TempDir())
	plan, err := sb.jobWalls(jobs.New{Kind: taskq.MergeKind, Input: taskq.LandInput{Work: []taskq.Work{{RepoPath: repo, Worktree: worktree}}}})
	if err != nil || plan == nil {
		t.Fatalf("walled: %v", err)
	}
	dot := filepath.Join(repo, ".git")
	for _, want := range []string{repo, dot, filepath.Dir(worktree)} {
		if !slices.Contains(plan.Write, want) {
			t.Errorf("not opened: %s (%v)", want, plan.Write)
		}
	}
	for _, want := range []string{filepath.Join(dot, "hooks"), filepath.Join(dot, "config")} {
		if !slices.Contains(plan.Sealed, want) {
			t.Errorf("not sealed: %s (%v)", want, plan.Sealed)
		}
	}
	if plan.NoNetwork {
		t.Error("a merge runs the repo's checks, which may fetch: it keeps its network")
	}
	if !slices.Contains(plan.Caches, filepath.Join(sb.home, ".claude", "projects")) || slices.Contains(plan.Caches, filepath.Join(sb.home, ".claude")) {
		t.Errorf("a repo's checks may drive Claude Code, which saves its conversations and nothing else of its folder: %v", plan.Caches)
	}
	if !slices.Contains(plan.Sealed, filepath.Join(sb.home, ".claude", "hooks")) {
		t.Errorf("a job seals Claude Code's config like a session: %v", plan.Sealed)
	}
}

func TestATidyUpHasNoNetworkAndAnUnknownJobIsNotStartedOpen(t *testing.T) {
	set, host := on(), true
	sb := testSandbox(t, &set, &host)
	repo, worktree := gitRepo(t, t.TempDir())
	plan, err := sb.jobWalls(jobs.New{Kind: taskq.TidyKind, Input: taskq.TidyInput{Work: []taskq.Work{{RepoPath: repo, Worktree: worktree}}}})
	if err != nil || plan == nil || !plan.NoNetwork {
		t.Fatalf("a tidy-up fetches nothing: %+v %v", plan, err)
	}
	// Its worktree is gone on a second run: the folder it was in still is.
	gone := filepath.Join(filepath.Dir(worktree), "task-9")
	plan, err = sb.jobWalls(jobs.New{Kind: taskq.TidyKind, Input: taskq.TidyInput{Work: []taskq.Work{{RepoPath: repo, Worktree: gone}}}})
	if err != nil || !slices.Contains(plan.Write, filepath.Dir(gone)) {
		t.Fatalf("a worktree that is gone is no reason to fail: %v %v", plan, err)
	}
	if plan, err := sb.jobWalls(jobs.New{Kind: "report", Input: map[string]int{}}); plan != nil || err == nil || !strings.Contains(err.Error(), "report") {
		t.Fatalf("with the sandbox on, a job the walls do not know is not started open: %+v %v", plan, err)
	}
	set.On = false
	if plan, err := sb.jobWalls(jobs.New{Kind: "report", Input: map[string]int{}}); plan != nil || err != nil {
		t.Fatalf("with the sandbox off every job runs open: %+v %v", plan, err)
	}
}

// Every kind in jobKinds must be here with what it is really started
// from: a new kind fails this test until it is added, and then fails it
// again until workOf knows its input.
func TestEveryJobKindThisBinaryRunsIsOneTheWallsKnow(t *testing.T) {
	set, host := on(), true
	sb := testSandbox(t, &set, &host)
	repo, worktree := gitRepo(t, t.TempDir())
	work := []taskq.Work{{RepoPath: repo, Worktree: worktree}}
	startedFrom := map[string]any{
		threads.MergeKind: taskq.LandInput{Work: work},
		taskq.MergeKind:   taskq.LandInput{Work: work},
		taskq.TidyKind:    taskq.TidyInput{Work: work},
		wtsweep.Kind:      wtsweep.Input{Repos: []wtsweep.Repo{{Path: repo}}},
	}
	for kind := range jobKinds {
		in, ok := startedFrom[kind]
		if !ok {
			t.Errorf("a job of kind %s is new: name what it is started from here, and teach workOf (sandbox.go) its input", kind)
			continue
		}
		if plan, err := sb.jobWalls(jobs.New{Kind: kind, Input: in}); plan == nil || err != nil {
			t.Errorf("a job of kind %s cannot start with the sandbox on: %v", kind, err)
		}
	}
}

func TestCapsFallBackToTheDefaultsWhenTheSettingsCannotBeRead(t *testing.T) {
	sb := &sandbox{settings: func() (walls.Settings, error) { return walls.Settings{}, errors.New("locked") }}
	if got, want := sb.caps(), walls.Defaults().Caps(); got != want {
		t.Fatalf("a template has to say something: %+v, want %+v", got, want)
	}
}

// A caps change from Settings > Sandbox rewrites the templates; one that
// belongs to another daemon is refused, and the refusal reaches the save.
func TestACapsChangeReportsATemplateOfAnotherDaemon(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ccmux-session-t203@.service")
	theirs := "# ccmux-session-state=/live/sessions\n[Service]\nExecStart=/live/ccmuxd runner-exec /live/sessions/%i.json\n"
	if err := os.WriteFile(path, []byte(theirs), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := runner.Paths{State: filepath.Join(home, "sessions"), Prefix: "ccmux-session-t203"}
	err := writeTemplates(paths, nil)(walls.Defaults().Caps())
	if err == nil || !strings.Contains(err.Error(), "the sessions' unit template") || !strings.Contains(err.Error(), "/live/sessions") {
		t.Fatalf("the refusal is the save's answer: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != theirs {
		t.Fatal("and the other daemon's template is untouched")
	}
}

func testSrtSandbox(t *testing.T, set *walls.Settings, srtOK *bool) *sandbox {
	t.Helper()
	hostWalls := true
	sb := testSandbox(t, set, &hostWalls)
	sb.localURL = "http://127.0.0.1:7900"
	sb.llmProxyURL = "http://127.0.0.1:7901"
	sb.hooksSock = "/run/user/1000/ccmuxd/hooks.sock"
	sb.jobs = "/state/jobs"
	sb.host.SrtScript = func() (string, string, error) {
		if !*srtOK {
			return "", "", errors.New("srtwrap missing")
		}
		return "/agents/.ccmux/srt-wrap/wrap.mjs", "/usr/bin/node", nil
	}
	sb.srtWrap = sb.host.SrtScript
	return sb
}

func TestSessionSrtSpecWallsBuildersAndHelpersAndFailsClosed(t *testing.T) {
	set, srtOK := on(), true
	set.ExtraWrite = []string{"/opt/extra"}
	sb := testSrtSandbox(t, &set, &srtOK)
	sb.host.Probe()
	if !sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}
	repo, worktree := gitRepo(t, t.TempDir())
	paths := runner.Paths{State: "/state/sessions", Runtime: "/run/ccmuxd/s"}

	// Role agents still run open in Phase 2.
	if spec, err := sb.sessionSrtSpec(store.RunnerSession{ID: "s3", Cwd: repo, Kind: store.SessionAgent}, paths); spec != nil || err != nil {
		t.Errorf("agent session s3 got spec=%+v err=%v", spec, err)
	}
	// Regular repo sessions and co-workers default to Standard mode when global Sandbox is on.
	for _, sess := range []store.RunnerSession{
		{ID: "s0", Cwd: repo},
		{ID: "s1", Cwd: repo, Kind: store.SessionLead},
		{ID: "s2", Cwd: repo, Kind: store.SessionCoworker},
	} {
		spec, err := sb.sessionSrtSpec(sess, paths)
		if err != nil || spec == nil {
			t.Errorf("standard session %s got spec=%+v err=%v", sess.ID, spec, err)
			continue
		}
		if !slices.Contains(spec.AllowWrite, repo) || !slices.Contains(spec.DenyWrite, filepath.Join(repo, ".git", "hooks")) {
			t.Errorf("standard session %s paths unexpected: allow=%v deny=%v", sess.ID, spec.AllowWrite, spec.DenyWrite)
		}
		if !spec.GitHubPush {
			t.Errorf("standard session %s must enable GitHubPush", sess.ID)
		}
		if !slices.Contains(spec.DenyRead, filepath.Join(sb.home, ".config", "gh")) {
			t.Errorf("standard session %s must still hide ~/.config/gh in DenyRead: %v", sess.ID, spec.DenyRead)
		}
	}

	// Claude builder in worktree.
	builder := store.RunnerSession{ID: "b1", Role: store.RoleBuilder, Repo: repo, Worktree: worktree, Cwd: worktree}
	spec, err := sb.sessionSrtSpec(builder, paths)
	if err != nil || spec == nil {
		t.Fatalf("builder srt spec: %+v %v", spec, err)
	}
	if spec.GitHubPush {
		t.Errorf("Strict builder must never enable GitHubPush")
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("invalid builder srt spec: %v", err)
	}
	for _, want := range []string{
		worktree,
		filepath.Join(repo, ".git", "objects"),
		filepath.Join(repo, ".git", "refs"),
		filepath.Join(repo, ".git", "logs"),
		filepath.Join(sb.home, ".claude", "projects"),
		sb.caches,
		"/opt/extra",
	} {
		if !slices.Contains(spec.AllowWrite, want) {
			t.Errorf("AllowWrite missing %s: %v", want, spec.AllowWrite)
		}
	}
	for _, never := range []string{
		repo, filepath.Join(repo, ".git"), filepath.Join(repo, ".git", "hooks"), filepath.Join(repo, ".git", "config"),
		sb.home, filepath.Join(sb.home, ".claude"), filepath.Join(sb.home, ".claude.json"),
		filepath.Join(sb.home, ".config"), filepath.Join(sb.home, "go"),
	} {
		if slices.Contains(spec.AllowWrite, never) {
			t.Errorf("AllowWrite must never include %s", never)
		}
	}
	if !slices.Equal(spec.AllowedLoopbackPorts, []int{7900, 7901}) {
		t.Errorf("AllowedLoopbackPorts = %v, want [7900 7901] (Strict mode must not bridge direct chrome-pool)", spec.AllowedLoopbackPorts)
	}
	if !slices.Contains(spec.AllowUnixSockets, paths.WalledSocket("b1")) || !slices.Contains(spec.AllowUnixSockets, sb.hooksSock) {
		t.Errorf("AllowUnixSockets = %v", spec.AllowUnixSockets)
	}
	if slices.Contains(spec.AllowUnixSockets, paths.ControlSocket("b1")) {
		t.Errorf("ControlSocket must never be in AllowUnixSockets: %v", spec.AllowUnixSockets)
	}
	if spec.ControlSocket != paths.ControlSocket("b1") || spec.ViolationLog != paths.ViolationsFile("b1") {
		t.Errorf("control=%q violation=%q", spec.ControlSocket, spec.ViolationLog)
	}
	for _, hidden := range []string{
		filepath.Join(sb.home, ".ssh"),
		filepath.Join(sb.home, ".config", "ccmux"),
		filepath.Join(sb.home, ".config", "ccmuxd"),
		filepath.Join(sb.home, ".config", "gh"),
		filepath.Join(sb.home, ".aws"),
		filepath.Join(sb.home, ".claude", ".credentials.json"),
		privateDir(),
		paths.State,
		paths.Runtime,
		sb.jobs,
		paths.ControlSocket("b1"),
		filepath.Join("/tmp", fmt.Sprintf("tmux-%d", os.Getuid())),
	} {
		if !slices.Contains(spec.DenyRead, hidden) {
			t.Errorf("DenyRead missing %s: %v", hidden, spec.DenyRead)
		}
	}

	// Antigravity helper gets ~/.gemini/antigravity-cli/brain (never ~/.gemini).
	agy := store.RunnerSession{ID: "h1", Role: store.RoleHelper, SDK: store.SDKAntigravity, Repo: repo, Worktree: worktree, Cwd: worktree}
	agySpec, err := sb.sessionSrtSpec(agy, paths)
	if err != nil || agySpec == nil {
		t.Fatalf("antigravity srt spec: %+v %v", agySpec, err)
	}
	if agySpec.GitHubPush {
		t.Errorf("Strict helper must never enable GitHubPush")
	}
	if !slices.Contains(agySpec.DenyRead, filepath.Join(sb.home, ".config", "gh")) {
		t.Errorf("Strict helper must always deny ~/.config/gh: %v", agySpec.DenyRead)
	}
	if !slices.Contains(agySpec.AllowWrite, filepath.Join(sb.home, ".gemini", "antigravity-cli", "brain")) {
		t.Errorf("antigravity AllowWrite missing brain: %v", agySpec.AllowWrite)
	}
	if slices.Contains(agySpec.AllowWrite, filepath.Join(sb.home, ".gemini")) {
		t.Errorf("antigravity must never open ~/.gemini wholesale: %v", agySpec.AllowWrite)
	}

	// Settings off -> open.
	set.On = false
	if spec, err := sb.sessionSrtSpec(builder, paths); spec != nil || err != nil {
		t.Fatalf("sandbox off must return nil, nil: %+v %v", spec, err)
	}

	// Unreadable settings -> fail closed.
	sb.settings = func() (walls.Settings, error) { return walls.Settings{}, errors.New("db locked") }
	if _, err := sb.sessionSrtSpec(builder, paths); err == nil || !strings.Contains(err.Error(), "db locked") {
		t.Fatalf("unreadable settings must fail closed: %v", err)
	}

	// Host lacks srt -> fail closed.
	set.On = true
	srtOK = false
	sb.settings = func() (walls.Settings, error) { return set, nil }
	sb.host.Probe()
	if _, err := sb.sessionSrtSpec(builder, paths); err == nil || !strings.Contains(err.Error(), "cannot run srt") {
		t.Fatalf("unready host must fail closed: %v", err)
	}
}

func TestSessionSrtSpec_PerRepoPoliciesAndSignature(t *testing.T) {
	set, srtOK := on(), true
	set.ExtraWrite = []string{"/opt/global"}
	sb := testSrtSandbox(t, &set, &srtOK)
	sb.host.Probe()
	if !sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}
	root := t.TempDir()
	repo, worktree := gitRepo(t, root)
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".env.local"), []byte("LOCAL=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(root, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	mgr := manager.New(context.Background(), &tmux.Server{Socket: "unused"}, st)
	if err := st.SaveWorkspace(&model.Workspace{ID: "ws-repo", Name: "app", RepoPath: repo, Status: model.StatusCold}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveWorkspace(&model.Workspace{ID: "ws-agent", Name: "radar", RepoPath: filepath.Join(root, "radar"), Agent: "radar", Status: model.StatusCold}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateWindow("win-1", "ChartLabs"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetWindowMember("ws-repo", "win-1"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetWindowMember("ws-agent", "win-1"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}
	agents := agent.NewStore(filepath.Join(root, "agents"))
	sb.mgr = mgr
	sb.agents = agents
	sb.chromePoolURL = "http://127.0.0.1:9222"
	sb.repoSandbox = st.RepoSandbox

	paths := runner.Paths{State: "/state/sessions", Runtime: "/run/ccmuxd/s"}
	cw := store.RunnerSession{ID: "cw1", WorkspaceID: "ws-repo", Kind: store.SessionCoworker, Repo: repo, Cwd: repo}
	expectedShared := filepath.Join(agents.SharedDir("win-1", "ChartLabs"), filepath.Base(repo))

	// 1. Standard mode with repo extras, ports, hosts, chrome-pool, and default readable .env.
	pol := walls.RepoPolicy{
		Mode:         walls.RepoModeStandard,
		ExtraWrite:   []string{"/opt/repo-extra"},
		AllowedPorts: []int{5432, 3000},
		AllowedHosts: []string{"db.internal:5432"},
		DenyRepoEnv:  false,
	}
	if err := st.SetRepoSandbox(repo, pol); err != nil {
		t.Fatal(err)
	}
	spec, err := sb.sessionSrtSpec(cw, paths)
	if err != nil || spec == nil {
		t.Fatalf("standard coworker spec: %+v %v", spec, err)
	}
	for _, want := range []string{repo, filepath.Join(repo, ".git"), filepath.Join(repo, ".ccmux", "docs"), expectedShared, "/opt/repo-extra", "/opt/global"} {
		if !slices.Contains(spec.AllowWrite, want) {
			t.Errorf("standard AllowWrite missing %s: %v", want, spec.AllowWrite)
		}
	}
	for _, wantDeny := range []string{filepath.Join(repo, ".git", "hooks"), filepath.Join(repo, ".git", "config")} {
		if !slices.Contains(spec.DenyWrite, wantDeny) {
			t.Errorf("standard DenyWrite missing %s: %v", wantDeny, spec.DenyWrite)
		}
	}
	if slices.Contains(spec.DenyRead, filepath.Join(repo, ".env")) {
		t.Errorf("default DenyRepoEnv=false must leave .env readable: %v", spec.DenyRead)
	}
	if !slices.Contains(spec.DenyRead, filepath.Join(sb.home, ".ssh")) || !slices.Contains(spec.DenyRead, privateDir()) {
		t.Errorf("standard DenyRead must still hide host secrets: %v", spec.DenyRead)
	}
	if !slices.Equal(spec.AllowedLoopbackPorts, []int{3000, 5432, 7900, 7901, 9222}) {
		t.Errorf("standard AllowedLoopbackPorts = %v, want [3000 5432 7900 7901 9222]", spec.AllowedLoopbackPorts)
	}
	if !slices.Equal(spec.AllowedHosts, []string{"db.internal:5432"}) {
		t.Errorf("standard AllowedHosts = %v, want [db.internal:5432]", spec.AllowedHosts)
	}
	if !spec.GitHubPush || !slices.Contains(spec.DenyRead, filepath.Join(sb.home, ".config", "gh")) {
		t.Errorf("standard coworker must enable masked GitHubPush while denying ~/.config/gh: push=%v deny=%v", spec.GitHubPush, spec.DenyRead)
	}
	mode1, sig1, globalOn1, err := sb.SessionSandboxMeta(cw)
	if err != nil || mode1 != "standard" || sig1 == "" || !globalOn1 {
		t.Fatalf("meta standard: mode=%q sig=%q globalOn=%v err=%v", mode1, sig1, globalOn1, err)
	}

	// 2. DenyRepoEnv=true adds .env and .env.local to DenyRead and changes signature.
	pol.DenyRepoEnv = true
	if err := st.SetRepoSandbox(repo, pol); err != nil {
		t.Fatal(err)
	}
	specEnv, err := sb.sessionSrtSpec(cw, paths)
	if err != nil || specEnv == nil {
		t.Fatalf("standard DenyRepoEnv spec: %+v %v", specEnv, err)
	}
	if !slices.Contains(specEnv.DenyRead, filepath.Join(repo, ".env")) || !slices.Contains(specEnv.DenyRead, filepath.Join(repo, ".env.local")) {
		t.Errorf("DenyRepoEnv=true must hide .env and .env.local: %v", specEnv.DenyRead)
	}
	_, sigEnv, _, _ := sb.SessionSandboxMeta(cw)
	if sigEnv == sig1 {
		t.Fatalf("toggling DenyRepoEnv must change sandbox signature: %q", sigEnv)
	}

	// 3. Strict mode for repo session: repo read-only, Strict ports only.
	pol.Mode = walls.RepoModeStrict
	if err := st.SetRepoSandbox(repo, pol); err != nil {
		t.Fatal(err)
	}
	strictSpec, err := sb.sessionSrtSpec(cw, paths)
	if err != nil || strictSpec == nil {
		t.Fatalf("strict repo session spec: %+v %v", strictSpec, err)
	}
	if slices.Contains(strictSpec.AllowWrite, repo) || slices.Contains(strictSpec.AllowWrite, "/opt/repo-extra") {
		t.Errorf("strict repo session must keep repo read-only and ignore repo extraWrite: %v", strictSpec.AllowWrite)
	}
	if !slices.Equal(strictSpec.AllowedLoopbackPorts, []int{7900, 7901}) {
		t.Errorf("strict repo session ports = %v, want [7900 7901]", strictSpec.AllowedLoopbackPorts)
	}
	if len(strictSpec.AllowedHosts) != 0 {
		t.Errorf("strict repo session must not inherit repo AllowedHosts: %v", strictSpec.AllowedHosts)
	}
	if strictSpec.GitHubPush || !slices.Contains(strictSpec.DenyRead, filepath.Join(sb.home, ".config", "gh")) {
		t.Errorf("strict repo session must disable GitHubPush and deny ~/.config/gh: push=%v", strictSpec.GitHubPush)
	}

	// 4. Off mode opens the repo's sessions, and its builders and helpers too.
	pol.Mode = walls.RepoModeOff
	if err := st.SetRepoSandbox(repo, pol); err != nil {
		t.Fatal(err)
	}
	if offSpec, err := sb.sessionSrtSpec(cw, paths); offSpec != nil || err != nil {
		t.Fatalf("repo mode=off must return nil, nil: %+v %v", offSpec, err)
	}
	modeOff, sigOff, _, _ := sb.SessionSandboxMeta(cw)
	if modeOff != "off" || sigOff == sigEnv {
		t.Fatalf("meta off: mode=%q sig=%q", modeOff, sigOff)
	}
	builder := store.RunnerSession{ID: "b1", WorkspaceID: "ws-repo", Role: store.RoleBuilder, Repo: repo, Worktree: worktree, Cwd: worktree}
	helper := store.RunnerSession{ID: "h1", WorkspaceID: "ws-repo", Role: store.RoleHelper, Repo: repo, Worktree: worktree, Cwd: worktree}
	for _, member := range []store.RunnerSession{builder, helper} {
		if spec, err := sb.sessionSrtSpec(member, paths); spec != nil || err != nil {
			t.Fatalf("a %s follows its repo's off: %+v %v", member.Role, spec, err)
		}
		if mode, _, _, err := sb.SessionSandboxMeta(member); mode != "off" || err != nil {
			t.Fatalf("a %s's mode under off = %q %v", member.Role, mode, err)
		}
	}

	// Standard gives a builder the middle level: the repo's ports and hosts,
	// never its folders, its push or the shared browser (sandboxteam_test.go).
	pol.Mode = walls.RepoModeStandard
	if err := st.SetRepoSandbox(repo, pol); err != nil {
		t.Fatal(err)
	}
	if mode, _, _, err := sb.SessionSandboxMeta(builder); mode != "builder" || err != nil {
		t.Fatalf("a builder's mode under standard = %q %v", mode, err)
	}
	builderSpec, err := sb.sessionSrtSpec(builder, paths)
	if err != nil || builderSpec == nil {
		t.Fatalf("builder must stay walled when repo mode=standard: %+v %v", builderSpec, err)
	}
	if slices.Contains(builderSpec.AllowWrite, "/opt/repo-extra") || slices.Contains(builderSpec.AllowWrite, repo) {
		t.Errorf("builder must not get the repo's own folders: %v", builderSpec.AllowWrite)
	}
	if !slices.Equal(builderSpec.AllowedLoopbackPorts, []int{3000, 5432, 7900, 7901}) {
		t.Errorf("builder ports = %v, want the repo's allowed ports and never chrome-pool's 9222", builderSpec.AllowedLoopbackPorts)
	}
	if builderSpec.GitHubPush || !slices.Contains(builderSpec.DenyRead, filepath.Join(sb.home, ".config", "gh")) {
		t.Errorf("builder must never enable GitHubPush and must deny ~/.config/gh")
	}

	// 5. Workspace with Agent != "" returns nil, nil even if Kind is empty.
	agentWsSess := store.RunnerSession{ID: "ag1", WorkspaceID: "ws-agent", Cwd: filepath.Join(root, "radar")}
	if agSpec, err := sb.sessionSrtSpec(agentWsSess, paths); agSpec != nil || err != nil {
		t.Fatalf("agent workspace session must stay open: %+v %v", agSpec, err)
	}

	// 6. Unreadable repo sandbox store fails closed while global sandbox is on.
	sb.repoSandbox = func(string) (walls.RepoPolicy, bool, error) {
		return walls.RepoPolicy{}, false, errors.New("sqlite busy")
	}
	if _, err := sb.sessionSrtSpec(cw, paths); err == nil || !strings.Contains(err.Error(), "sqlite busy") {
		t.Fatalf("unreadable repo policy must fail closed: %v", err)
	}
}

// TestSrtEndToEndSandbox exercises the real srtwrap + bwrap + socat pipeline
// end-to-end: walls.Prober, sandbox.sessionSrtSpec, runner.Config.BuildSpec,
// srtwrap self-check, worktree write + git commit, home/~/.ssh/controlSocket
// blocking, WalledSocket listening, and allowed vs blocked loopback ports.
//
// The session is a task builder in a Standard repo, so it also proves the
// middle level on the real thing: the repo's allowed port and a teammate's
// test server answer inside, chrome-pool's port does not though the repo
// lists it as a port and as a host (directly and through srt's own proxy),
// and the builder's own server, listening inside the sandbox, answers on
// this host's port through the daemon's relay.
// Runs when CCMUX_SRT_NODE_MODULES points to a node_modules containing
// @anthropic-ai/sandbox-runtime (or CCMUX_SRT_LIVE=1 to install via npm).
func TestSrtEndToEndSandbox(t *testing.T) {
	mods := os.Getenv("CCMUX_SRT_NODE_MODULES")
	if mods == "" && os.Getenv("CCMUX_SRT_LIVE") != "1" {
		t.Skip("set CCMUX_SRT_NODE_MODULES or CCMUX_SRT_LIVE=1 for live srtwrap e2e test")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("no bwrap")
	}
	if _, err := exec.LookPath("socat"); err != nil {
		t.Skip("no socat")
	}
	root := t.TempDir()
	t.Setenv("CCMUXD_ROOT", root)
	agentsDir := filepath.Join(root, "agents")
	if mods != "" {
		dst := filepath.Join(agentsDir, agent.SrtWrapDir, "node_modules")
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(mods, dst); err != nil {
			t.Fatal(err)
		}
	}
	agentStore := agent.NewStore(agentsDir)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	// Real host probe including EnsureSrtWrap.
	prober := &walls.Prober{Self: selfExecutable(), Home: home, SrtScript: agentStore.EnsureSrtWrap}
	h := prober.Probe()
	if !h.SrtReady() {
		t.Fatalf("host not srt-ready: %+v", h)
	}

	// Allowed loopback server (simulating peers bus) and unallowed loopback server.
	var busHits atomic.Int32
	busSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		busHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("reported"))
	}))
	defer busSrv.Close()
	var blockedHits atomic.Int32
	blockedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		blockedHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer blockedSrv.Close()
	// What the repo allows (a local database, say), a teammate's test server,
	// and chrome-pool, each a server on this host's loopback.
	hit := func(n *atomic.Int32, says string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n.Add(1)
			_, _ = w.Write([]byte(says))
		}))
	}
	var dbHits, mateHits, poolHits atomic.Int32
	dbSrv, mateSrv, poolSrv := hit(&dbHits, "from-db"), hit(&mateHits, "from-mate"), hit(&poolHits, "from-pool")
	defer dbSrv.Close()
	defer mateSrv.Close()
	defer poolSrv.Close()
	portOf := func(srv *httptest.Server) int { return srv.Listener.Addr().(*net.TCPAddr).Port }
	dbPort, matePort, poolPort, ownPort := portOf(dbSrv), portOf(mateSrv), portOf(poolSrv), unusedPort(t)

	// The daemon's state is behind a link, as where ~/.local is one: srt
	// drops an allowed folder spelled through a link.
	linked := filepath.Join(root, "linked")
	if err := os.MkdirAll(filepath.Join(root, "real-state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real-state"), linked); err != nil {
		t.Fatal(err)
	}

	// Real private dir with secret api-token + another session's spec.
	if err := os.MkdirAll(privateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(apiTokenFile(), []byte("top-secret-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo, worktree := gitRepo(t, root)
	set := on()
	sb := &sandbox{
		settings: func() (walls.Settings, error) { return set, nil },
		host:     prober,
		home:     home,
		caches:   filepath.Join(linked, "walled-caches"),
		localURL: busSrv.URL,
		jobs:     filepath.Join(root, "jobs"),
		// A Standard repo whose person listed everything, the browser too.
		chromePoolURL: poolSrv.URL,
		repoSandbox: func(string) (walls.RepoPolicy, bool, error) {
			return walls.RepoPolicy{
				Mode:         walls.RepoModeStandard,
				AllowedPorts: []int{dbPort, poolPort, ownPort},
				AllowedHosts: []string{"localhost", fmt.Sprintf("127.0.0.1:%d", poolPort)},
			}, true, nil
		},
		team: func(store.RunnerSession) (teamPorts, error) {
			return teamPorts{own: []int{ownPort}, mates: []int{matePort}}, nil
		},
	}
	paths := runner.Paths{State: filepath.Join(linked, "st"), Runtime: filepath.Join(root, "s")}
	sess := store.RunnerSession{ID: "e2e1", Role: store.RoleBuilder, Repo: repo, Worktree: worktree, Cwd: worktree}
	if mode, _, _, err := sb.SessionSandboxMeta(sess); err != nil || mode != string(walls.RepoModeBuilder) {
		t.Fatalf("the session's mode = %q %v, want builder", mode, err)
	}
	for _, d := range []string{paths.OwnDir(sess.ID), paths.MediaDir(sess.ID), paths.SocketDir(sess.ID), sb.jobs} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(paths.State, "other.json"), []byte("other-bus-token"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Build full runner.Spec through Config.BuildSpec (verifying srt wiring).
	probeScript := filepath.Join(root, "probe-runner.mjs")
	const probeJS = `
import { readFileSync, writeFileSync, readdirSync } from "node:fs";
import { execFileSync } from "node:child_process";
import net from "node:net";
import http from "node:http";

const [worktree, home, sshDir, apiTok, otherSpec, ctlSock, walledSock, busURL, blockedURL, ownDir, caches, dbPort, matePort, poolPort, ownPort, browser] = process.argv.slice(3);
const fail = (m) => { console.error("FAIL:", m); process.exit(2); };

// get fetches a loopback port's "/" from inside the sandbox: its body, or
// null when nothing answers there.
const get = (port) => new Promise((resolve) => {
  const req = http.get("http://127.0.0.1:" + port + "/", (r) => {
    let body = "";
    r.on("data", (d) => (body += d));
    r.on("end", () => resolve(body));
  });
  req.on("error", () => resolve(null));
  req.setTimeout(2000, () => { req.destroy(); resolve(null); });
});

// viaProxy asks srt's own proxy for a tunnel to target, as a process that
// ignores NO_PROXY would: the status the proxy answers with, 0 for none.
const viaProxy = (target) => new Promise((resolve) => {
  const headers = { Host: target };
  if (process.env.CLOUDSDK_PROXY_PASSWORD) {
    headers["Proxy-Authorization"] = "Basic " + Buffer.from(process.env.CLOUDSDK_PROXY_USERNAME + ":" + process.env.CLOUDSDK_PROXY_PASSWORD).toString("base64");
  }
  const req = http.request({ host: "127.0.0.1", port: 3128, method: "CONNECT", path: target, headers });
  req.on("connect", (res, socket) => { socket.destroy(); resolve(res.statusCode); });
  req.on("error", () => resolve(0));
  req.setTimeout(3000, () => { req.destroy(); resolve(0); });
  req.end();
});

// 1. Worktree write + real git commit must succeed.
writeFileSync(worktree + "/hello.txt", "from-sandbox\n");
execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@t", "add", "hello.txt"], { cwd: worktree });
execFileSync("git", ["-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "sandbox commit"], { cwd: worktree });

// 1b. Its own state folder and the shared caches must be writable.
for (const d of [ownDir, caches]) {
  try { writeFileSync(d + "/probe-write", "x"); } catch (err) { fail("cannot write " + d + ": " + err.code); }
}

// 2. Write to home (~) must fail with EROFS/EACCES/EPERM.
try { writeFileSync(home + "/.srt-e2e-should-fail", "x"); fail("wrote to home"); } catch {}

// 3. ~/.ssh must be empty or unreadable.
try {
  const entries = readdirSync(sshDir);
  if (entries.length > 0) fail("~/.ssh readable: " + entries.join(","));
} catch {}

// 4. Daemon api-token and other session spec must be hidden.
try {
  const tok = readFileSync(apiTok, "utf8");
  if (tok.length > 0) fail("read api-token: " + tok);
} catch {}
try {
  const other = readFileSync(otherSpec, "utf8");
  if (other.length > 0) fail("read other.json");
} catch {}

// 5. ControlSocket must not accept connections from inside the sandbox.
await new Promise((resolve) => {
  const c = net.connect(ctlSock);
  c.on("connect", () => { c.destroy(); fail("connected to controlSocket"); });
  c.on("error", () => resolve());
});

// 6. WalledSocket must be bindable inside the sandbox.
const srv = net.createServer();
await new Promise((resolve, reject) => srv.listen(walledSock, resolve).on("error", reject));
srv.close();

// 7. Allowed loopback port (peers bus) must succeed.
const res = await new Promise((resolve, reject) => {
  const req = http.request(busURL + "/report", { method: "POST" }, (r) => {
    let body = "";
    r.on("data", (d) => (body += d));
    r.on("end", () => resolve({ status: r.statusCode, body }));
  });
  req.on("error", reject);
  req.end("ok");
});
if (res.status !== 200 || res.body !== "reported") fail("bus report failed: " + JSON.stringify(res));

// 8. Unallowed loopback port must fail.
const blockedOK = await new Promise((resolve) => {
  const req = http.get(blockedURL + "/secret", () => resolve(true));
  req.on("error", () => resolve(false));
  req.setTimeout(2000, () => { req.destroy(); resolve(false); });
});
if (blockedOK) fail("unallowed loopback port was reachable");

// 9. The repo's allowed port and a teammate's test server answer.
if ((await get(dbPort)) !== "from-db") fail("the repo's allowed port did not answer");
if ((await get(matePort)) !== "from-mate") fail("the teammate's test server did not answer");

// 10. chrome-pool's port does not, though the repo lists it as a port and
// as a host: not directly, and not through the proxy by address or by name.
// The proxy does open the allowed port, so its refusals mean something.
if ((await get(poolPort)) !== null) fail("chrome-pool's port answered");
if ((await viaProxy("127.0.0.1:" + dbPort)) !== 200) fail("the proxy refused the repo's allowed port, so its refusals below prove nothing");
for (const target of ["127.0.0.1:" + poolPort, "localhost:" + poolPort]) {
  const status = await viaProxy(target);
  if (status === 200) fail("the proxy opened chrome-pool at " + target);
}

// 10b. Its own browser (sandboxbrowser_test.go), when one was given.
if (browser) await (await import(JSON.parse(browser).probe)).probe(JSON.parse(browser), fail);

// 11. Its own server binds its own port inside (no bridge holds it) and
// stays up until the host has reached it through the daemon's relay.
await new Promise((resolve, reject) => {
  const own = http.createServer((req, res) => {
    res.end("from-inside");
    if (req.url === "/done") own.close(() => resolve());
  });
  own.on("error", (err) => reject(new Error("own server could not bind its port: " + err.code)));
  own.listen(Number(ownPort), "127.0.0.1", () => console.log("E2E_SERVER_READY"));
  setTimeout(() => reject(new Error("the host never reached the server inside")), 30000).unref();
}).catch((err) => fail(err.message));
console.log("E2E_ALL_OK");
`
	if err := os.WriteFile(probeScript, []byte(probeJS), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := runner.Config{
		Sidecar: func() (string, string, error) {
			_, node, err := agentStore.EnsureSrtWrap()
			return probeScript, node, err
		},
		SrtWrap: agentStore.EnsureSrtWrap,
		SrtSpec: sb.sessionSrtSpec,
		SrtCode: agent.SrtWrapCodeHash(),
		SrtEnv:  func(store.RunnerSession, runner.Paths) map[string]string { return walls.SrtCacheEnv(sb.caches) },
		Env:     os.Environ,
	}
	browser := newLiveBrowser(t, agentStore)
	browser.wire(&cfg, sb)
	sp, err := cfg.BuildSpec(sess, paths)
	if err != nil {
		t.Fatal(err)
	}
	if sp.Srt == nil || sp.SrtSpec == nil {
		t.Fatalf("expected srt-wrapped spec: %+v", sp)
	}
	specBytes, err := json.MarshalIndent(sp.SrtSpec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sp.Srt.SpecFile, specBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, never := range []int{poolPort, ownPort} {
		if slices.Contains(sp.SrtSpec.AllowedLoopbackPorts, never) {
			t.Fatalf("the builder's spec bridges %d: %v", never, sp.SrtSpec.AllowedLoopbackPorts)
		}
	}
	if len(sp.SrtSpec.AllowedHosts) != 0 {
		t.Fatalf("the builder's spec keeps a host rule that reaches chrome-pool: %v", sp.SrtSpec.AllowedHosts)
	}

	// Run srtwrap exactly as runner.Exec does.
	argv := []string{
		sp.Srt.Script, "--spec", sp.Srt.SpecFile, "--",
		sp.Node, sp.Script, "serve",
		worktree, home, filepath.Join(home, ".ssh"), apiTokenFile(),
		filepath.Join(paths.State, "other.json"), paths.ControlSocket(sess.ID),
		paths.WalledSocket(sess.ID), busSrv.URL, blockedSrv.URL,
		paths.OwnDir(sess.ID), sb.caches,
		strconv.Itoa(dbPort), strconv.Itoa(matePort), strconv.Itoa(poolPort), strconv.Itoa(ownPort),
		browser.probeArg(sp, dbPort, poolPort),
	}
	cmd := exec.Command(sp.Srt.Node, argv...)
	cmd.Dir = worktree
	cmd.Env = sp.Env
	out := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	defer cmd.Process.Kill()
	waitForOutput(t, out, exited, "E2E_SERVER_READY", 90*time.Second)

	// The builder's server listens inside the sandbox only: nothing is on
	// this host's port until the daemon relays it in, as it does for every
	// walled builder's ports (taskRelay).
	if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", ownPort), time.Second); err == nil {
		c.Close()
		t.Fatalf("the server inside the sandbox answers on the host's port %d with no relay", ownPort)
	}
	relay := &taskRelay{
		relay:   devhost.NewRelay(),
		session: func(string) (string, bool) { return sess.ID, true },
		devMux: func(id string) (string, bool, error) {
			_, err := os.Stat(sp.Srt.SpecFile)
			return paths.DevMuxSocket(id), err == nil, nil
		},
	}
	defer relay.relay.Close()
	relay.set(map[int]string{ownPort: "pane-e2e"})
	fromHost := func(path string) string {
		t.Helper()
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(fmt.Sprintf("http://127.0.0.1:%d%s", ownPort, path))
		if err != nil {
			t.Fatalf("the host's port %d did not reach the server inside the sandbox: %v\n%s", ownPort, err, out.String())
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	if got := fromHost("/"); got != "from-inside" {
		t.Fatalf("through the relay: %q, want from-inside", got)
	}
	fromHost("/done")
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("srtwrap e2e failed: %v\n%s", err, out.String())
		}
	case <-time.After(60 * time.Second):
		t.Fatalf("srtwrap did not exit:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "E2E_ALL_OK") {
		t.Fatalf("missing E2E_ALL_OK:\n%s", out.String())
	}
	browser.check(out.String())
	if dbHits.Load() == 0 || mateHits.Load() == 0 {
		t.Fatalf("the allowed port got %d hits and the teammate's %d, want both reached", dbHits.Load(), mateHits.Load())
	}
	if poolHits.Load() != 0 {
		t.Fatalf("chrome-pool's stand-in received %d hits from a builder", poolHits.Load())
	}
	if busHits.Load() != 1 {
		t.Fatalf("expected 1 peers-bus hit, got %d", busHits.Load())
	}
	if blockedHits.Load() != 0 {
		t.Fatalf("unallowed loopback server received %d hits", blockedHits.Load())
	}
	if fi, err := os.Stat(paths.ViolationsFile(sess.ID)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("violations.jsonl must exist with mode 0600: %v %v", fi, err)
	}
	// Confirm the commit actually landed on the worktree branch.
	logOut, err := exec.Command("git", "-C", worktree, "log", "-1", "--pretty=%s").CombinedOutput()
	if err != nil || strings.TrimSpace(string(logOut)) != "sandbox commit" {
		t.Fatalf("expected sandbox commit in git log: %v %q", err, logOut)
	}
}

// lockedBuffer collects a running command's output for a test that reads it
// while the command still writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// waitForOutput waits until a running command has printed mark, and fails
// the test when it exits or the time runs out first.
func waitForOutput(t *testing.T, out *lockedBuffer, exited <-chan error, mark string, limit time.Duration) {
	t.Helper()
	deadline := time.After(limit)
	for !strings.Contains(out.String(), mark) {
		select {
		case err := <-exited:
			t.Fatalf("the command ended before it printed %s: %v\n%s", mark, err, out.String())
		case <-deadline:
			t.Fatalf("no %s within %s:\n%s", mark, limit, out.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestSameWindowSiblingPortBridging(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "ccmux.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Create 3 workspaces: frontend + backend in window "ChartLabs", other in "OtherWin".
	frontRepo, frontWT := gitRepo(t, filepath.Join(root, "front"))
	backRepo, _ := gitRepo(t, filepath.Join(root, "back"))
	otherRepo, _ := gitRepo(t, filepath.Join(root, "other"))
	for _, ws := range []*model.Workspace{
		{ID: "ws-front", Name: "frontend", RepoPath: frontRepo, Hostnames: []model.Hostname{{Name: "front", Port: 3000}}},
		{ID: "ws-back", Name: "backend", RepoPath: backRepo, Hostnames: []model.Hostname{{Name: "back", Port: 8008}, {Name: "back-dup", Port: 3000}}},
		{ID: "ws-other", Name: "other", RepoPath: otherRepo, Hostnames: []model.Hostname{{Name: "other", Port: 9090}}},
	} {
		if err := st.SaveWorkspace(ws); err != nil {
			t.Fatal(err)
		}
		if err := st.SetWorkspaceHostnames(ws.ID, model.MarshalHostnames(ws.Hostnames)); err != nil {
			t.Fatal(err)
		}
	}
	mgr := manager.New(context.Background(), &tmux.Server{Socket: "unused"}, st)
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AssignWorkspace("ws-front", "ChartLabs"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AssignWorkspace("ws-back", "ChartLabs"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AssignWorkspace("ws-other", "OtherWin"); err != nil {
		t.Fatal(err)
	}

	set, srtOK := on(), true
	sb := testSrtSandbox(t, &set, &srtOK)
	sb.host.Probe()
	if !sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}
	sb.mgr = mgr
	sb.repoSandbox = st.RepoSandbox
	sb.localURL = "http://127.0.0.1:7900"
	sb.llmProxyURL = "http://127.0.0.1:7901"
	sb.chromePoolURL = "http://127.0.0.1:8930"
	paths := runner.Paths{State: filepath.Join(root, "st"), Runtime: filepath.Join(root, "s")}

	frontSess := store.RunnerSession{ID: "s-front", WorkspaceID: "ws-front", Kind: store.SessionLead, Cwd: frontRepo}

	// 1. Without siblingBridge, Standard session adds same-window sibling port
	// 8008 to AllowedLoopbackPorts, skips own port 3000 and other-window 9090.
	specNoBridge, err := sb.sessionSrtSpec(frontSess, paths)
	if err != nil || specNoBridge == nil {
		t.Fatalf("sessionSrtSpec without bridge: %+v %v", specNoBridge, err)
	}
	if specNoBridge.DevMuxSocket != paths.DevMuxSocket("s-front") {
		t.Fatalf("DevMuxSocket = %q, want %q", specNoBridge.DevMuxSocket, paths.DevMuxSocket("s-front"))
	}
	if !slices.Contains(specNoBridge.AllowedLoopbackPorts, 8008) {
		t.Errorf("Standard session must bridge same-window sibling port 8008: %v", specNoBridge.AllowedLoopbackPorts)
	}
	for _, excluded := range []int{3000, 9090} {
		if slices.Contains(specNoBridge.AllowedLoopbackPorts, excluded) {
			t.Errorf("port %d must not be bridged into frontend: %v", excluded, specNoBridge.AllowedLoopbackPorts)
		}
	}

	// 2. With siblingBridge, Standard session maps sandbox 8008 -> ephemeral
	// host forwarder port via LoopbackPortMaps, and forwards live HTTP traffic
	// through ResolveWorkspaceTarget.
	backendSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello-from-backend"))
	}))
	defer backendSrv.Close()
	var backSrvPort int
	fmt.Sscanf(strings.TrimPrefix(backendSrv.URL, "http://127.0.0.1:"), "%d", &backSrvPort)

	sb.siblingBridge = devhost.NewForwarder(func(wsID string, port int) devhost.Target {
		if wsID == "ws-back" && port == 8008 {
			return devhost.Target{Port: backSrvPort}
		}
		return devhost.Target{}
	})
	defer sb.siblingBridge.Close()

	specBridged, err := sb.sessionSrtSpec(frontSess, paths)
	if err != nil || specBridged == nil {
		t.Fatalf("sessionSrtSpec with bridge: %+v %v", specBridged, err)
	}
	if slices.Contains(specBridged.AllowedLoopbackPorts, 8008) {
		t.Errorf("when siblingBridge is active, 8008 should use LoopbackPortMaps not AllowedLoopbackPorts: %v", specBridged.AllowedLoopbackPorts)
	}
	if len(specBridged.LoopbackPortMaps) != 1 || specBridged.LoopbackPortMaps[0].LocalPort != 8008 {
		t.Fatalf("LoopbackPortMaps = %+v, want 1 map for localPort 8008", specBridged.LoopbackPortMaps)
	}
	hostPort := specBridged.LoopbackPortMaps[0].HostPort
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", hostPort))
	if err != nil {
		t.Fatalf("GET through siblingBridge failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("siblingBridge status = %d, want 200", resp.StatusCode)
	}

	// Signature reflects sibling ports and changes when backend adds a new hostname port.
	_, sig1, _, err := sb.SessionSandboxMeta(frontSess)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.SetHostnames("ws-back", []model.Hostname{{Name: "back", Port: 8008}, {Name: "back-admin", Port: 8009}}); err != nil {
		t.Fatal(err)
	}
	_, sig2, _, err := sb.SessionSandboxMeta(frontSess)
	if err != nil {
		t.Fatal(err)
	}
	if sig1 == sig2 {
		t.Fatalf("adding sibling hostname port must change sandbox signature: %q", sig1)
	}

	// 3. A builder in a Standard repo reaches its window's dev servers as the
	// repo's own session does, and never chrome-pool (8930).
	builder := store.RunnerSession{ID: "b-std", WorkspaceID: "ws-front", Role: store.RoleBuilder, Repo: frontRepo, Worktree: frontWT, Cwd: frontWT}
	builderSpec, err := sb.sessionSrtSpec(builder, paths)
	if err != nil || builderSpec == nil {
		t.Fatalf("builder spec: %+v %v", builderSpec, err)
	}
	mapped := []int{}
	for _, pm := range builderSpec.LoopbackPortMaps {
		mapped = append(mapped, pm.LocalPort)
	}
	if !slices.Equal(builderSpec.AllowedLoopbackPorts, []int{7900, 7901}) || !slices.Equal(mapped, []int{8008, 8009}) {
		t.Fatalf("builder in a Standard repo: ports=%v maps=%v, want [7900 7901] and the window's 8008, 8009", builderSpec.AllowedLoopbackPorts, builderSpec.LoopbackPortMaps)
	}

	// 4. In a Strict repo it stays isolated from sibling ports (only 7900 + 7901).
	if err := st.SetRepoSandbox(frontRepo, walls.RepoPolicy{Mode: walls.RepoModeStrict}); err != nil {
		t.Fatal(err)
	}
	strictSpec, err := sb.sessionSrtSpec(builder, paths)
	if err != nil || strictSpec == nil {
		t.Fatalf("strict builder spec: %+v %v", strictSpec, err)
	}
	if !slices.Equal(strictSpec.AllowedLoopbackPorts, []int{7900, 7901}) || len(strictSpec.LoopbackPortMaps) != 0 {
		t.Fatalf("Strict builder must not bridge sibling ports: ports=%v maps=%v", strictSpec.AllowedLoopbackPorts, strictSpec.LoopbackPortMaps)
	}
}

func TestPaneSrtCommand_OpenCodeCodexStrictOffFailClosedAndCleanup(t *testing.T) {
	set, srtOK := on(), true
	sb := testSrtSandbox(t, &set, &srtOK)
	sb.host.Probe()
	if !sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}
	root := t.TempDir()
	sb.paneState = filepath.Join(root, "pane-state")
	sb.paneRuntime = filepath.Join(root, "pane-run")
	repo, _ := gitRepo(t, root)

	st, err := store.Open(filepath.Join(root, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sb.repoSandbox = st.RepoSandbox
	sb.chromePoolURL = "http://127.0.0.1:9222"

	ws := &model.Workspace{ID: "ws-1", Name: "app", RepoPath: repo}

	// 1. OpenCode in Standard mode: writes 0600 spec, redirects XDG_* into ownDir, enables GitHubPush while denying ~/.config/gh.
	pOC := &model.Pane{ID: "pane-oc", WorkspaceID: ws.ID, CWD: repo, Harness: "opencode"}
	cmdOC, err := sb.paneSrtCommand(ws, pOC, "opencode")
	if err != nil {
		t.Fatalf("paneSrtCommand opencode: %v", err)
	}
	ppOC := sb.panePaths(pOC.ID)
	info, err := os.Stat(ppOC.specFile)
	if err != nil {
		t.Fatalf("spec file missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("spec file mode = %o, want 0600", info.Mode().Perm())
	}
	for _, want := range []string{
		"XDG_DATA_HOME=" + filepath.Join(ppOC.ownDir, "xdg-data"),
		"XDG_STATE_HOME=" + filepath.Join(ppOC.ownDir, "xdg-state"),
		"XDG_CACHE_HOME=" + filepath.Join(ppOC.ownDir, "xdg-cache"),
		"GOCACHE=" + filepath.Join(sb.caches, "go-build"),
		"'/usr/bin/node' '/agents/.ccmux/srt-wrap/wrap.mjs' --spec '" + ppOC.specFile + "' -- sh -c 'opencode'",
	} {
		if !strings.Contains(cmdOC, want) {
			t.Errorf("opencode wrapped cmd missing %q:\n%s", want, cmdOC)
		}
	}
	var specOC walls.SrtSpec
	rawOC, err := os.ReadFile(ppOC.specFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawOC, &specOC); err != nil {
		t.Fatal(err)
	}
	if !specOC.GitHubPush {
		t.Errorf("Standard opencode pane should enable masked GitHubPush")
	}
	if !slices.Contains(specOC.AllowWrite, repo) || !slices.Contains(specOC.AllowWrite, filepath.Join(ppOC.ownDir, "xdg-data")) {
		t.Errorf("opencode AllowWrite unexpected: %v", specOC.AllowWrite)
	}
	if !slices.Contains(specOC.DenyRead, filepath.Join(sb.home, ".config", "gh")) || !slices.Contains(specOC.DenyRead, ppOC.stateDir) || !slices.Contains(specOC.DenyRead, ppOC.ctlSock) {
		t.Errorf("opencode DenyRead missing required entries: %v", specOC.DenyRead)
	}
	if !slices.Contains(specOC.AllowRead, ppOC.ownDir) {
		t.Errorf("opencode AllowRead missing ownDir: %v", specOC.AllowRead)
	}
	if !slices.Equal(specOC.AllowedLoopbackPorts, []int{7900, 7901, 9222}) {
		t.Errorf("Standard opencode loopback ports = %v, want [7900 7901 9222]", specOC.AllowedLoopbackPorts)
	}

	// 2. Codex in Standard mode: seeds ~/.codex into ownDir/codex (0600), hides host ~/.codex,
	// redirects CODEX_HOME, preserves $ANTHROPIC_BASE_URL, and fails closed on symlinked codex dir.
	hostCodex := filepath.Join(sb.home, ".codex")
	if err := os.MkdirAll(hostCodex, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"auth.json":         `{"token":"pane-t1"}`,
		"config.toml":       `model = "gpt-6-astra"`,
		"models_cache.json": `{"models":[]}`,
	} {
		if err := os.WriteFile(filepath.Join(hostCodex, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pCodex := &model.Pane{ID: "pane-codex", WorkspaceID: ws.ID, CWD: repo, Harness: "codex"}
	rawCodexCmd := `codex -c "model_providers.ccmux.base_url=$ANTHROPIC_BASE_URL"`
	cmdCodex, err := sb.paneSrtCommand(ws, pCodex, rawCodexCmd)
	if err != nil {
		t.Fatalf("paneSrtCommand codex: %v", err)
	}
	ppCodex := sb.panePaths(pCodex.ID)
	if !strings.Contains(cmdCodex, "CODEX_HOME="+filepath.Join(ppCodex.ownDir, "codex")) {
		t.Errorf("codex cmd missing CODEX_HOME: %s", cmdCodex)
	}
	if !strings.Contains(cmdCodex, `-- sh -c '`+rawCodexCmd+`'`) {
		t.Errorf("codex cmd did not preserve shell command: %s", cmdCodex)
	}
	for _, name := range []string{"auth.json", "config.toml", "models_cache.json"} {
		fi, err := os.Stat(filepath.Join(ppCodex.ownDir, "codex", name))
		if err != nil {
			t.Errorf("codex pane seeded %s missing: %v", name, err)
			continue
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("codex pane seeded %s mode = %o, want 0600", name, fi.Mode().Perm())
		}
	}
	var specCodex walls.SrtSpec
	specCodexRaw, err := os.ReadFile(ppCodex.specFile)
	if err != nil {
		t.Fatalf("read codex pane spec: %v", err)
	}
	if err := json.Unmarshal(specCodexRaw, &specCodex); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(specCodex.DenyRead, hostCodex) {
		t.Errorf("codex pane DenyRead missing ~/.codex: %v", specCodex.DenyRead)
	}
	if !slices.Contains(specCodex.CheckHiddenPaths, hostCodex) {
		t.Errorf("codex pane CheckHiddenPaths missing ~/.codex: %v", specCodex.CheckHiddenPaths)
	}
	for _, hiddenDir := range []string{sb.sessions, sb.sockets} {
		if fi, err := os.Stat(hiddenDir); err != nil || !fi.IsDir() {
			t.Errorf("paneSrtCommand must pre-create %s so denyRead mounts it: fi=%v err=%v", hiddenDir, fi, err)
		}
	}
	// Symlinked ownDir/codex on a Codex pane must fail closed instead of launching.
	pCodexBad := &model.Pane{ID: "pane-codex-bad", WorkspaceID: ws.ID, CWD: repo, Harness: "codex"}
	ppCodexBad := sb.panePaths(pCodexBad.ID)
	if err := os.MkdirAll(ppCodexBad.ownDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(ppCodexBad.ownDir, "codex")); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.paneSrtCommand(ws, pCodexBad, rawCodexCmd); err == nil {
		t.Fatal("codex pane with symlinked ownDir/codex must fail closed")
	}

	// 3. Cleanup removes spec, control socket, and violations files; non-permanent
	// keeps ownDir (dropping only ownDir/tmp), permanent removes ownDir too.
	if err := os.WriteFile(ppOC.ctlSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ppOC.violFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ownKeep := filepath.Join(ppOC.ownDir, "state.txt")
	if err := os.WriteFile(ownKeep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	ownTmp := filepath.Join(ppOC.ownDir, "tmp", "scratch.txt")
	if err := os.WriteFile(ownTmp, []byte("tmp"), 0o600); err != nil {
		t.Fatal(err)
	}
	sb.cleanupPaneSandbox(pOC.ID, false)
	for _, gone := range []string{ppOC.specFile, ppOC.ctlSock, ppOC.violFile, ownTmp} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("non-permanent cleanupPaneSandbox left %s behind (err=%v)", gone, err)
		}
	}
	if _, err := os.Stat(ownKeep); err != nil {
		t.Errorf("non-permanent cleanupPaneSandbox removed ownDir state: %v", err)
	}
	sb.cleanupPaneSandbox(pOC.ID, true)
	if _, err := os.Stat(ppOC.ownDir); !os.IsNotExist(err) {
		t.Errorf("permanent cleanupPaneSandbox left ownDir %s behind (err=%v)", ppOC.ownDir, err)
	}

	// 4. Strict repo mode: repo read-only, no GitHubPush, Strict loopback ports only.
	if err := st.SetRepoSandbox(repo, walls.RepoPolicy{Mode: walls.RepoModeStrict}); err != nil {
		t.Fatal(err)
	}
	pStrict := &model.Pane{ID: "pane-strict", WorkspaceID: ws.ID, CWD: repo, Harness: "opencode"}
	if _, err := sb.paneSrtCommand(ws, pStrict, "opencode"); err != nil {
		t.Fatalf("strict opencode: %v", err)
	}
	var specStrict walls.SrtSpec
	rawStrict, _ := os.ReadFile(sb.panePaths(pStrict.ID).specFile)
	if err := json.Unmarshal(rawStrict, &specStrict); err != nil {
		t.Fatal(err)
	}
	if specStrict.GitHubPush || slices.Contains(specStrict.AllowWrite, repo) || !slices.Equal(specStrict.AllowedLoopbackPorts, []int{7900, 7901}) {
		t.Errorf("strict pane spec leaked Standard access: push=%v allow=%v ports=%v", specStrict.GitHubPush, specStrict.AllowWrite, specStrict.AllowedLoopbackPorts)
	}

	// 5. Off repo mode and role agents stay open (no spec file written).
	if err := st.SetRepoSandbox(repo, walls.RepoPolicy{Mode: walls.RepoModeOff}); err != nil {
		t.Fatal(err)
	}
	pOff := &model.Pane{ID: "pane-off", WorkspaceID: ws.ID, CWD: repo, Harness: "opencode"}
	if got, err := sb.paneSrtCommand(ws, pOff, "opencode"); err != nil || got != "opencode" {
		t.Fatalf("off mode got (%q, %v), want unwrapped", got, err)
	}
	if _, err := os.Stat(sb.panePaths(pOff.ID).specFile); !os.IsNotExist(err) {
		t.Errorf("off mode must not write spec file")
	}
	if got, err := sb.paneSrtCommand(&model.Workspace{ID: "ws-ag", Agent: "radar", RepoPath: repo}, pOff, "opencode"); err != nil || got != "opencode" {
		t.Fatalf("agent workspace got (%q, %v), want unwrapped", got, err)
	}

	// 6. Global Sandbox on + host lacks srt -> fail closed rather than launching open.
	if err := st.SetRepoSandbox(repo, walls.RepoPolicy{Mode: walls.RepoModeStandard}); err != nil {
		t.Fatal(err)
	}
	srtOK = false
	sb.host.Probe()
	if got, err := sb.paneSrtCommand(ws, pCodex, "codex"); err == nil || got != "" {
		t.Fatalf("unready host must fail closed: got=(%q, %v)", got, err)
	}
}

type fakeTunnelLister struct {
	list []tunnels.ActiveTunnel
	err  error
}

func (f *fakeTunnelLister) AllowedFor(repoKey, windowID string) ([]tunnels.ActiveTunnel, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []tunnels.ActiveTunnel
	for _, item := range f.list {
		if item.Tunnel.Matches(repoKey, windowID) {
			out = append(out, item)
		}
	}
	return out, nil
}

func TestSessionSrtSpecBridgesAuthorizedTunnels(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	repo, wt := gitRepo(t, dir)
	otherRepo := filepath.Join(dir, "other")
	if err := os.MkdirAll(otherRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateWindow("win-1", "Main"); err != nil {
		t.Fatal(err)
	}
	wsApp := &model.Workspace{ID: "ws-app", Name: "app", RepoPath: repo, Status: model.StatusLive}
	wsOther := &model.Workspace{ID: "ws-other", Name: "other", RepoPath: otherRepo, Status: model.StatusLive}
	for _, ws := range []*model.Workspace{wsApp, wsOther} {
		if err := st.SaveWorkspace(ws); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetWindowMember("ws-app", "win-1"); err != nil {
		t.Fatal(err)
	}
	mgr := manager.New(t.Context(), &tmux.Server{Socket: "unused"}, st)
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}

	set, srtOK := on(), true
	sb := testSrtSandbox(t, &set, &srtOK)
	sb.mgr = mgr
	sb.repoSandbox = st.RepoSandbox
	sb.localURL = "http://127.0.0.1:7900"
	sb.llmProxyURL = "http://127.0.0.1:7901"
	sb.host.Probe()
	if !sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}

	fl := &fakeTunnelLister{
		list: []tunnels.ActiveTunnel{
			{
				Tunnel: store.Tunnel{
					ID: "tun-repo", Name: "repo-db", SSHTarget: "host", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: 15432,
					Scopes: []store.TunnelScope{{Kind: store.TunnelScopeRepo, Value: repo}},
				},
				Status: tunnels.Status{State: tunnels.StateConnected},
			},
			{
				Tunnel: store.Tunnel{
					ID: "tun-win", Name: "win-cache", SSHTarget: "host", RemoteHost: "127.0.0.1", RemotePort: 6379, LocalPort: 16379,
					Scopes: []store.TunnelScope{{Kind: store.TunnelScopeWindow, Value: "win-1"}},
				},
				Status: tunnels.Status{State: tunnels.StateOff},
			},
		},
	}
	sb.tunnels = fl

	paths := runner.Paths{State: filepath.Join(dir, "state"), Runtime: filepath.Join(dir, "run")}
	sshDir := filepath.Join(sb.home, ".ssh")

	// 1. Standard repo session gets both repo-scoped and window-scoped tunnel ports, never ~/.ssh.
	stdSess := store.RunnerSession{ID: "s-std", WorkspaceID: "ws-app", Repo: repo, Cwd: repo}
	specStd, err := sb.sessionSrtSpec(stdSess, paths)
	if err != nil || specStd == nil {
		t.Fatalf("standard sessionSrtSpec: spec=%v err=%v", specStd, err)
	}
	if !slices.Contains(specStd.AllowedLoopbackPorts, 15432) || !slices.Contains(specStd.AllowedLoopbackPorts, 16379) {
		t.Fatalf("standard session missing tunnel ports: %v", specStd.AllowedLoopbackPorts)
	}
	if !slices.Contains(specStd.DenyRead, sshDir) {
		t.Fatalf("~/.ssh must stay in DenyRead: %v", specStd.DenyRead)
	}

	// 2. Strict task builder in a worktree gets repo-scoped and window-scoped tunnel ports, never ~/.ssh.
	strictSess := store.RunnerSession{ID: "s-bld", WorkspaceID: "ws-app", Role: store.RoleBuilder, Repo: repo, Worktree: wt, Cwd: wt}
	specStrict, err := sb.sessionSrtSpec(strictSess, paths)
	if err != nil || specStrict == nil {
		t.Fatalf("strict sessionSrtSpec: spec=%v err=%v", specStrict, err)
	}
	if !slices.Contains(specStrict.AllowedLoopbackPorts, 15432) || !slices.Contains(specStrict.AllowedLoopbackPorts, 16379) {
		t.Fatalf("strict builder missing tunnel ports: %v", specStrict.AllowedLoopbackPorts)
	}
	if !slices.Contains(specStrict.DenyRead, sshDir) {
		t.Fatalf("strict builder must keep ~/.ssh in DenyRead: %v", specStrict.DenyRead)
	}

	// 3. Unrelated repo outside win-1 gets neither tunnel port.
	otherSess := store.RunnerSession{ID: "s-other", WorkspaceID: "ws-other", Repo: otherRepo, Cwd: otherRepo}
	specOther, err := sb.sessionSrtSpec(otherSess, paths)
	if err != nil || specOther == nil {
		t.Fatalf("other sessionSrtSpec: spec=%v err=%v", specOther, err)
	}
	if slices.Contains(specOther.AllowedLoopbackPorts, 15432) || slices.Contains(specOther.AllowedLoopbackPorts, 16379) {
		t.Fatalf("unrelated session leaked tunnel ports: %v", specOther.AllowedLoopbackPorts)
	}

	// 4. Sandbox signature changes when authorized tunnels change.
	_, sigBefore, _, err := sb.SessionSandboxMeta(stdSess)
	if err != nil {
		t.Fatal(err)
	}
	fl.list = fl.list[:1]
	_, sigAfter, _, err := sb.SessionSandboxMeta(stdSess)
	if err != nil {
		t.Fatal(err)
	}
	if sigBefore == sigAfter {
		t.Fatalf("sandbox signature did not change when authorized tunnels changed: %s", sigBefore)
	}

	// 5. Tunnel store read errors fail closed on both spec build and metadata signature.
	fl.err = errors.New("tunnel db locked")
	if _, err := sb.sessionSrtSpec(stdSess, paths); err == nil {
		t.Fatal("sessionSrtSpec should fail closed when tunnels.AllowedFor errors")
	}
	if _, _, _, err := sb.SessionSandboxMeta(stdSess); err == nil {
		t.Fatal("SessionSandboxMeta should fail closed when tunnels.AllowedFor errors")
	}
}

func TestSessionSrtSSHOptIn(t *testing.T) {
	set, srtOK := on(), true
	sb := testSrtSandbox(t, &set, &srtOK)
	root := t.TempDir()
	repo, wt := gitRepo(t, root)

	sshDir := filepath.Join(sb.home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config", "known_hosts", "id_ed25519", "sand_key"} {
		if err := os.WriteFile(filepath.Join(sshDir, name), []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sockPath := filepath.Join(t.TempDir(), "ssh-agent.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	sb.sshAuthSock = func() string { return sockPath }

	st, err := store.Open(filepath.Join(root, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sb.repoSandbox = st.RepoSandbox

	paths := runner.Paths{State: "/state/sessions", Runtime: "/run/ccmuxd/s"}
	stdSess := store.RunnerSession{ID: "s-std", Kind: store.SessionCoworker, Repo: repo, Cwd: repo}
	builder := store.RunnerSession{ID: "s-bld", Role: store.RoleBuilder, Repo: repo, Worktree: wt, Cwd: wt}
	helper := store.RunnerSession{ID: "s-hlp", Role: store.RoleHelper, Repo: repo, Worktree: wt, Cwd: wt}

	// 1. Default ("") denies all of ~/.ssh and checks ~/.ssh hidden.
	pol := walls.DefaultRepoPolicy()
	if err := st.SetRepoSandbox(repo, pol); err != nil {
		t.Fatal(err)
	}
	specOff, err := sb.sessionSrtSpec(stdSess, paths)
	if err != nil || specOff == nil {
		t.Fatalf("off spec: %+v %v", specOff, err)
	}
	if !slices.Contains(specOff.DenyRead, sshDir) || !slices.Contains(specOff.CheckHiddenPaths, sshDir) {
		t.Fatalf("default must deny and check ~/.ssh: deny=%v check=%v", specOff.DenyRead, specOff.CheckHiddenPaths)
	}
	if slices.Contains(specOff.AllowUnixSockets, sockPath) {
		t.Fatalf("default must not forward SSH_AUTH_SOCK: %v", specOff.AllowUnixSockets)
	}
	if !slices.Contains(specOff.DenyWrite, sshDir) || slices.Contains(specOff.AllowWrite, sshDir) {
		t.Fatalf("~/.ssh must never be writable: allow=%v deny=%v", specOff.AllowWrite, specOff.DenyWrite)
	}
	_, sigOff, _, _ := sb.SessionSandboxMeta(stdSess)

	// 2. "agent": hides private keys in ~/.ssh while leaving config/known_hosts
	// readable, forwards SSH_AUTH_SOCK, and verifies private keys stay hidden.
	pol.SSHOptIn = walls.SSHOptInAgent
	if err := st.SetRepoSandbox(repo, pol); err != nil {
		t.Fatal(err)
	}
	specAgent, err := sb.sessionSrtSpec(stdSess, paths)
	if err != nil || specAgent == nil {
		t.Fatalf("agent spec: %+v %v", specAgent, err)
	}
	if slices.Contains(specAgent.DenyRead, sshDir) || slices.Contains(specAgent.CheckHiddenPaths, sshDir) {
		t.Fatalf("agent must not hide whole ~/.ssh dir: deny=%v check=%v", specAgent.DenyRead, specAgent.CheckHiddenPaths)
	}
	for _, key := range []string{filepath.Join(sshDir, "id_ed25519"), filepath.Join(sshDir, "sand_key"), filepath.Join(sshDir, "id_rsa")} {
		if !slices.Contains(specAgent.DenyRead, key) || !slices.Contains(specAgent.CheckHiddenPaths, key) {
			t.Errorf("agent must deny and check private key %s: deny=%v check=%v", key, specAgent.DenyRead, specAgent.CheckHiddenPaths)
		}
	}
	for _, pub := range []string{filepath.Join(sshDir, "config"), filepath.Join(sshDir, "known_hosts")} {
		if slices.Contains(specAgent.DenyRead, pub) || slices.Contains(specAgent.CheckHiddenPaths, pub) {
			t.Errorf("agent must leave %s readable: deny=%v check=%v", pub, specAgent.DenyRead, specAgent.CheckHiddenPaths)
		}
	}
	if !slices.Contains(specAgent.AllowUnixSockets, sockPath) {
		t.Fatalf("agent must forward SSH_AUTH_SOCK: %v", specAgent.AllowUnixSockets)
	}
	if !slices.Contains(specAgent.DenyWrite, sshDir) || slices.Contains(specAgent.AllowWrite, sshDir) {
		t.Fatalf("agent must never expose ~/.ssh writable: allow=%v deny=%v", specAgent.AllowWrite, specAgent.DenyWrite)
	}
	_, sigAgent, _, _ := sb.SessionSandboxMeta(stdSess)
	if sigAgent == sigOff {
		t.Fatalf("changing SSHOptIn to agent must change sandbox signature: %q", sigAgent)
	}

	// 3. "readonly": excludes ~/.ssh from DenyRead and CheckHiddenPaths on
	// Standard sessions only, never writable, never forwards SSH_AUTH_SOCK.
	pol.SSHOptIn = walls.SSHOptInReadOnly
	if err := st.SetRepoSandbox(repo, pol); err != nil {
		t.Fatal(err)
	}
	specRO, err := sb.sessionSrtSpec(stdSess, paths)
	if err != nil || specRO == nil {
		t.Fatalf("readonly spec: %+v %v", specRO, err)
	}
	if slices.Contains(specRO.DenyRead, sshDir) || slices.Contains(specRO.CheckHiddenPaths, sshDir) {
		t.Fatalf("readonly must allow reading ~/.ssh: deny=%v check=%v", specRO.DenyRead, specRO.CheckHiddenPaths)
	}
	if slices.Contains(specRO.AllowUnixSockets, sockPath) {
		t.Fatalf("readonly must not forward SSH_AUTH_SOCK: %v", specRO.AllowUnixSockets)
	}
	if !slices.Contains(specRO.DenyWrite, sshDir) || slices.Contains(specRO.AllowWrite, sshDir) {
		t.Fatalf("readonly must never expose ~/.ssh writable: allow=%v deny=%v", specRO.AllowWrite, specRO.DenyWrite)
	}

	// 4. Strict task builders, helpers, and Strict repo mode ALWAYS ignore
	// SSHOptIn (both "agent" and "readonly") and deny all of ~/.ssh.
	for _, opt := range []string{walls.SSHOptInAgent, walls.SSHOptInReadOnly} {
		pol.Mode = walls.RepoModeStandard
		pol.SSHOptIn = opt
		if err := st.SetRepoSandbox(repo, pol); err != nil {
			t.Fatal(err)
		}
		for _, roleSess := range []store.RunnerSession{builder, helper} {
			sp, err := sb.sessionSrtSpec(roleSess, paths)
			if err != nil || sp == nil {
				t.Fatalf("role %s spec (%s): %+v %v", roleSess.Role, opt, sp, err)
			}
			if !slices.Contains(sp.DenyRead, sshDir) || !slices.Contains(sp.CheckHiddenPaths, sshDir) {
				t.Errorf("role %s must ignore sshOptIn=%q and deny ~/.ssh: deny=%v check=%v", roleSess.Role, opt, sp.DenyRead, sp.CheckHiddenPaths)
			}
			if slices.Contains(sp.AllowUnixSockets, sockPath) {
				t.Errorf("role %s must never forward SSH_AUTH_SOCK: %v", roleSess.Role, sp.AllowUnixSockets)
			}
		}

		pol.Mode = walls.RepoModeStrict
		if err := st.SetRepoSandbox(repo, pol); err != nil {
			t.Fatal(err)
		}
		spStrict, err := sb.sessionSrtSpec(stdSess, paths)
		if err != nil || spStrict == nil {
			t.Fatalf("strict repo spec (%s): %+v %v", opt, spStrict, err)
		}
		if !slices.Contains(spStrict.DenyRead, sshDir) || !slices.Contains(spStrict.CheckHiddenPaths, sshDir) {
			t.Errorf("strict repo mode must ignore sshOptIn=%q and deny ~/.ssh: deny=%v check=%v", opt, spStrict.DenyRead, spStrict.CheckHiddenPaths)
		}
		if slices.Contains(spStrict.AllowUnixSockets, sockPath) {
			t.Errorf("strict repo mode must never forward SSH_AUTH_SOCK: %v", spStrict.AllowUnixSockets)
		}
	}

	// 5. SSH_AUTH_SOCK inside a subdirectory of ~/.ssh (e.g. ~/.ssh/agent/s.sock)
	// must NOT leave ~/.ssh/agent in CheckHiddenPaths under sshOptIn="agent"
	// (which would fail selfcheck exit 97), while private keys stay checked.
	nestedDir := filepath.Join(sshDir, "agent")
	if err := os.MkdirAll(nestedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	nestedSock := filepath.Join(nestedDir, "s.sock")
	nestedLn, err := net.Listen("unix", nestedSock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { nestedLn.Close() })
	sb.sshAuthSock = func() string { return nestedSock }
	pol.Mode = walls.RepoModeStandard
	pol.SSHOptIn = walls.SSHOptInAgent
	if err := st.SetRepoSandbox(repo, pol); err != nil {
		t.Fatal(err)
	}
	spNested, err := sb.sessionSrtSpec(stdSess, paths)
	if err != nil || spNested == nil {
		t.Fatalf("nested agent spec: %+v %v", spNested, err)
	}
	if !slices.Contains(spNested.AllowRead, nestedSock) || !slices.Contains(spNested.DenyRead, nestedDir) {
		t.Fatalf("nested agent must keep %s in denyRead and re-allow %s: allowRead=%v denyRead=%v", nestedDir, nestedSock, spNested.AllowRead, spNested.DenyRead)
	}
	if slices.Contains(spNested.CheckHiddenPaths, nestedDir) {
		t.Fatalf("nested agent must not fail selfcheck on %s: checkHidden=%v", nestedDir, spNested.CheckHiddenPaths)
	}
	if !slices.Contains(spNested.CheckHiddenPaths, filepath.Join(sshDir, "id_ed25519")) {
		t.Fatalf("nested agent must still check private keys: checkHidden=%v", spNested.CheckHiddenPaths)
	}
}

func TestSessionSrtSpecOpenCode(t *testing.T) {
	set, srtOK := on(), true
	sb := testSrtSandbox(t, &set, &srtOK)
	sb.host.Probe()
	if !sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}
	root := t.TempDir()
	repo, _ := gitRepo(t, root)
	paths := runner.Paths{State: filepath.Join(root, "state"), Runtime: filepath.Join(root, "run")}
	sess := store.RunnerSession{ID: "oc1", Kind: store.SessionCoworker, SDK: store.SDKOpenCode, Repo: repo, Cwd: repo}

	spec, err := sb.sessionSrtSpec(sess, paths)
	if err != nil || spec == nil {
		t.Fatalf("opencode srt spec: %+v %v", spec, err)
	}
	ownDir := paths.OwnDir(sess.ID)
	for _, want := range []string{
		ownDir,
		filepath.Join(ownDir, "xdg-data"),
		filepath.Join(ownDir, "xdg-state"),
		filepath.Join(ownDir, "xdg-cache"),
	} {
		if !slices.Contains(spec.AllowWrite, want) {
			t.Errorf("opencode AllowWrite missing %s: %v", want, spec.AllowWrite)
		}
		fi, err := os.Stat(want)
		if err != nil || !fi.IsDir() {
			t.Errorf("opencode xdg dir not created at %s: %v", want, err)
		}
	}
	if !slices.Contains(spec.DenyWrite, filepath.Join(sb.home, ".config", "opencode")) {
		t.Errorf("opencode DenyWrite missing ~/.config/opencode: %v", spec.DenyWrite)
	}
	if slices.Contains(spec.AllowWrite, filepath.Join(sb.home, ".claude", "projects")) {
		t.Errorf("opencode must not open ~/.claude/projects: %v", spec.AllowWrite)
	}

	env := sb.sessionSrtEnv(sess, paths)
	if env[walls.EnvXDGDataHome] != filepath.Join(ownDir, "xdg-data") ||
		env[walls.EnvXDGStateHome] != filepath.Join(ownDir, "xdg-state") ||
		env[walls.EnvXDGCacheHome] != filepath.Join(ownDir, "xdg-cache") {
		t.Fatalf("unexpected OpenCode XDG env: %+v", env)
	}
	if env[walls.EnvGoCache] == "" {
		t.Errorf("OpenCode SrtEnv must preserve SrtCacheEnv entries: %+v", env)
	}

	// Non-OpenCode sessions keep shared cache XDG_CACHE_HOME and no XDG_DATA_HOME override.
	claudeEnv := sb.sessionSrtEnv(store.RunnerSession{ID: "c1", SDK: store.SDKClaude}, paths)
	if claudeEnv[walls.EnvXDGDataHome] != "" || claudeEnv[walls.EnvXDGCacheHome] != filepath.Join(sb.caches, "xdg-cache") {
		t.Fatalf("unexpected Claude SrtEnv: %+v", claudeEnv)
	}
}

func TestSessionSrtSpecCodex(t *testing.T) {
	set := walls.Settings{On: true}
	srtOK := true
	sb := testSrtSandbox(t, &set, &srtOK)
	sb.host.Probe()
	if !sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}
	hostCodex := filepath.Join(sb.home, ".codex")
	if err := os.MkdirAll(hostCodex, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"auth.json":         `{"token":"t1"}`,
		"config.toml":       `model = "gpt-6-astra"`,
		"models_cache.json": `{"models":[]}`,
	} {
		if err := os.WriteFile(filepath.Join(hostCodex, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	root := t.TempDir()
	repo, _ := gitRepo(t, root)
	paths := runner.Paths{State: filepath.Join(root, "state"), Runtime: filepath.Join(root, "run")}
	sess := store.RunnerSession{ID: "cx1", Kind: store.SessionCoworker, SDK: store.SDKCodex, Repo: repo, Cwd: repo}

	spec, err := sb.sessionSrtSpec(sess, paths)
	if err != nil || spec == nil {
		t.Fatalf("codex srt spec: %+v %v", spec, err)
	}
	ownDir := paths.OwnDir(sess.ID)
	codexDir := filepath.Join(ownDir, "codex")
	for _, want := range []string{ownDir, codexDir} {
		if !slices.Contains(spec.AllowWrite, want) {
			t.Errorf("codex AllowWrite missing %s: %v", want, spec.AllowWrite)
		}
	}
	for _, name := range []string{"auth.json", "config.toml", "models_cache.json"} {
		fi, err := os.Stat(filepath.Join(codexDir, name))
		if err != nil {
			t.Errorf("codex seeded file %s missing: %v", name, err)
			continue
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("codex seeded file %s mode = %o, want 0600", name, fi.Mode().Perm())
		}
	}
	if !slices.Contains(spec.DenyWrite, hostCodex) {
		t.Errorf("codex DenyWrite missing ~/.codex: %v", spec.DenyWrite)
	}
	if !slices.Contains(spec.DenyRead, hostCodex) {
		t.Errorf("codex DenyRead missing ~/.codex: %v", spec.DenyRead)
	}
	for _, paneDir := range []string{sb.paneStateDir(), sb.paneRunDir()} {
		if !slices.Contains(spec.DenyRead, paneDir) {
			t.Errorf("runner DenyRead missing pane sandbox dir %s: %v", paneDir, spec.DenyRead)
		}
		if fi, err := os.Stat(paneDir); err != nil || !fi.IsDir() {
			t.Errorf("sessionSrtSpec must pre-create %s so srt mounts denyRead over it: fi=%v err=%v", paneDir, fi, err)
		}
	}
	if !slices.Contains(spec.CheckHiddenPaths, hostCodex) {
		t.Errorf("codex CheckHiddenPaths missing ~/.codex: %v", spec.CheckHiddenPaths)
	}
	if slices.Contains(spec.AllowWrite, hostCodex) || slices.Contains(spec.AllowWrite, filepath.Join(sb.home, ".claude", "projects")) {
		t.Errorf("codex must not open ~/.codex or ~/.claude/projects: %v", spec.AllowWrite)
	}

	env := sb.sessionSrtEnv(sess, paths)
	if env[walls.EnvCodexHome] != codexDir || env["CODEX_ACP_EXTERNAL_SANDBOX"] != "true" {
		t.Fatalf("unexpected Codex SrtEnv: %+v", env)
	}
	if env[walls.EnvGoCache] == "" {
		t.Errorf("Codex SrtEnv must preserve SrtCacheEnv entries: %+v", env)
	}

	// Pinned Codex session behind srt skips host auth.json seeding (and removes stale auth.json)
	// while still bridging llmProxyURL's port.
	sb.llmProxyURL = "http://127.0.0.1:7901"
	pinnedSess := store.RunnerSession{ID: "cx-pin", Kind: store.SessionCoworker, SDK: store.SDKCodex, LLMAccount: "openrouter", Repo: repo, Cwd: repo}
	pinnedCodexDir := filepath.Join(paths.OwnDir(pinnedSess.ID), "codex")
	if err := os.MkdirAll(pinnedCodexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pinnedCodexDir, "auth.json"), []byte(`{"stale":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pinnedSpec, err := sb.sessionSrtSpec(pinnedSess, paths)
	if err != nil || pinnedSpec == nil {
		t.Fatalf("pinned codex srt spec: %+v %v", pinnedSpec, err)
	}
	if !slices.Contains(pinnedSpec.AllowedLoopbackPorts, 7901) {
		t.Errorf("pinned codex AllowedLoopbackPorts missing llmProxyURL port 7901: %v", pinnedSpec.AllowedLoopbackPorts)
	}
	if _, err := os.Stat(filepath.Join(pinnedCodexDir, "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pinned codex must not keep/seed host auth.json: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(pinnedCodexDir, "config.toml")); err != nil {
		t.Errorf("pinned codex should still seed config.toml: %v", err)
	}

	// Tampered symlink inside ownDir/codex fails sessionSrtSpec closed.
	_ = os.Remove(filepath.Join(codexDir, "auth.json"))
	if err := os.Symlink(filepath.Join(hostCodex, "auth.json"), filepath.Join(codexDir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if badSpec, err := sb.sessionSrtSpec(sess, paths); err == nil || badSpec != nil {
		t.Fatalf("sessionSrtSpec with symlinked codex auth.json = (%+v, %v), want (nil, err)", badSpec, err)
	}
}

func TestEnsureCodexHomeDirSeedingAndSymlinkDefense(t *testing.T) {
	home := t.TempDir()
	ownDir := filepath.Join(t.TempDir(), "s1.own")
	hostCodex := filepath.Join(home, ".codex")
	if err := os.MkdirAll(hostCodex, 0o700); err != nil {
		t.Fatal(err)
	}
	authSrc := filepath.Join(hostCodex, "auth.json")
	if err := os.WriteFile(authSrc, []byte(`{"token":"v1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Missing config.toml and models_cache.json are optional; initial seed copies auth.json.
	if err := ensureCodexHomeDir(home, ownDir, true); err != nil {
		t.Fatalf("initial seed: %v", err)
	}
	authDst := filepath.Join(ownDir, "codex", "auth.json")
	got, err := os.ReadFile(authDst)
	if err != nil || string(got) != `{"token":"v1"}` {
		t.Fatalf("initial auth.json = %q %v", got, err)
	}

	// Newer sandbox copy is preserved against older host copy.
	if err := os.WriteFile(authDst, []byte(`{"token":"sandbox-newer"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(authSrc, old, old)
	if err := ensureCodexHomeDir(home, ownDir, true); err != nil {
		t.Fatalf("preserve newer: %v", err)
	}
	if got, _ := os.ReadFile(authDst); string(got) != `{"token":"sandbox-newer"}` {
		t.Fatalf("newer sandbox copy overwritten: %q", got)
	}

	// Newer host copy refreshes sandbox copy atomically.
	if err := os.WriteFile(authSrc, []byte(`{"token":"v2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	_ = os.Chtimes(authSrc, future, future)
	if err := ensureCodexHomeDir(home, ownDir, true); err != nil {
		t.Fatalf("refresh from newer host: %v", err)
	}
	if got, _ := os.ReadFile(authDst); string(got) != `{"token":"v2"}` {
		t.Fatalf("refreshed auth.json = %q, want v2", got)
	}

	// Symlinked seed file inside ownDir/codex fails closed without touching victim file.
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("untouched"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(authDst)
	if err := os.Symlink(victim, authDst); err != nil {
		t.Fatal(err)
	}
	if err := ensureCodexHomeDir(home, ownDir, true); err == nil {
		t.Fatal("symlinked auth.json must fail closed")
	}
	if got, _ := os.ReadFile(victim); string(got) != "untouched" {
		t.Fatalf("victim file was modified through symlink: %q", got)
	}

	// Symlinked <ownDir>/codex directory fails closed without writing outside sandbox.
	escapeDir := t.TempDir()
	ownDir2 := filepath.Join(t.TempDir(), "s2.own")
	if err := os.MkdirAll(ownDir2, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(escapeDir, filepath.Join(ownDir2, "codex")); err != nil {
		t.Fatal(err)
	}
	if err := ensureCodexHomeDir(home, ownDir2, true); err == nil {
		t.Fatal("symlinked codex dir must fail closed")
	}
	if _, err := os.Stat(filepath.Join(escapeDir, "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("escaped write into symlink target dir: %v", err)
	}

	// Unreadable host seed file fails closed instead of silently skipping seeding.
	if os.Geteuid() != 0 {
		ownDir3 := filepath.Join(t.TempDir(), "s3.own")
		if err := os.Chmod(authSrc, 0o000); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(authSrc, 0o600) }()
		if err := ensureCodexHomeDir(home, ownDir3, true); err == nil {
			t.Fatal("unreadable host auth.json must fail closed")
		}
	}
}

func TestAgentSrtSpecStrictWriteRootsAndFailClosed(t *testing.T) {
	set, srtOK := walls.Defaults(), true // agent Walls works even when global Sandbox is off
	set.ExtraWrite = []string{"/opt/global-extra"}
	sb := testSrtSandbox(t, &set, &srtOK)
	sb.chromePoolURL = "http://127.0.0.1:8930"
	sb.host.Probe()
	if !sb.host.Last().SrtReady() {
		t.Skip("host lacks bwrap or socat")
	}

	root := t.TempDir()
	agentHome := filepath.Join(root, "windows", "w1", "agents", "radar")
	ownShared := filepath.Join(root, "windows", "w1", "shared", "radar")
	otherShared := filepath.Join(root, "windows", "w1", "shared", "x-post")
	repoDir := filepath.Join(root, "repos", "app")
	for _, d := range []string{agentHome, ownShared, otherShared, repoDir} {
		os.MkdirAll(d, 0o755)
	}
	paths := runner.Paths{State: filepath.Join(root, "state"), Runtime: filepath.Join(root, "run")}
	writeRoots := []string{agentHome, ownShared}

	for _, tc := range []struct {
		sdk         string
		account     string
		wantProxy   bool
		wantStateOf func(ownDir string) string
	}{
		{
			sdk:       store.SDKAntigravity,
			account:   "",
			wantProxy: false,
			wantStateOf: func(ownDir string) string {
				return filepath.Join(sb.home, ".gemini", "antigravity-cli", "conversations")
			},
		},
		{
			sdk:       store.SDKOpenCode,
			account:   "openrouter",
			wantProxy: true,
			wantStateOf: func(ownDir string) string {
				return filepath.Join(ownDir, "xdg-data")
			},
		},
		{
			sdk:       store.SDKCodex,
			account:   "openai-key",
			wantProxy: true,
			wantStateOf: func(ownDir string) string {
				return filepath.Join(ownDir, "codex")
			},
		},
	} {
		t.Run(tc.sdk, func(t *testing.T) {
			sess := store.RunnerSession{
				ID:         "ag-" + tc.sdk,
				Name:       "radar",
				Cwd:        agentHome,
				Kind:       store.SessionAgent,
				SDK:        tc.sdk,
				LLMAccount: tc.account,
			}
			spec, err := sb.agentSrtSpec(sess, paths, writeRoots)
			if err != nil || spec == nil {
				t.Fatalf("agentSrtSpec(%s) = (%+v, %v)", tc.sdk, spec, err)
			}
			if err := spec.Validate(); err != nil {
				t.Fatalf("invalid spec: %v", err)
			}
			for _, wantW := range []string{agentHome, ownShared, "/tmp", tc.wantStateOf(paths.OwnDir(sess.ID))} {
				if !slices.Contains(spec.AllowWrite, wantW) {
					t.Errorf("AllowWrite missing %q: %v", wantW, spec.AllowWrite)
				}
			}
			for _, forbidW := range []string{repoDir, otherShared, "/opt/global-extra", sb.home} {
				if slices.Contains(spec.AllowWrite, forbidW) {
					t.Errorf("AllowWrite must not include %q: %v", forbidW, spec.AllowWrite)
				}
			}
			if !slices.Contains(spec.AllowedLoopbackPorts, 7900) {
				t.Errorf("must bridge ccmux localURL 7900: %v", spec.AllowedLoopbackPorts)
			}
			if slices.Contains(spec.AllowedLoopbackPorts, 7901) != tc.wantProxy {
				t.Errorf("llmProxyURL 7901 bridged=%v, want %v (ports=%v)", slices.Contains(spec.AllowedLoopbackPorts, 7901), tc.wantProxy, spec.AllowedLoopbackPorts)
			}
			if slices.Contains(spec.AllowedLoopbackPorts, 8930) {
				t.Errorf("direct chrome-pool 8930 must never be bridged into walled role agent: %v", spec.AllowedLoopbackPorts)
			}
			if spec.GitHubPush || spec.AllowSSHAgent {
				t.Errorf("role agent must not enable GitHubPush or AllowSSHAgent: %+v", spec)
			}
			if spec.CheckWriteDir != agentHome {
				t.Errorf("CheckWriteDir = %q, want %q", spec.CheckWriteDir, agentHome)
			}
		})
	}

	// Fail closed when srt is unavailable on the host.
	srtOK = false
	sb.host.Probe()
	if spec, err := sb.agentSrtSpec(store.RunnerSession{ID: "ag-fail", Name: "radar", Cwd: agentHome, Kind: store.SessionAgent, SDK: store.SDKAntigravity}, paths, writeRoots); err == nil || spec != nil {
		t.Fatalf("must fail closed when srt is unavailable: spec=%+v err=%v", spec, err)
	}
	srtOK = true
	sb.host.Probe()

	// Fail closed on empty writeRoots, claude SDK, or non-agent session.
	if _, err := sb.agentSrtSpec(store.RunnerSession{ID: "ag-empty", Kind: store.SessionAgent, SDK: store.SDKOpenCode}, paths, nil); err == nil {
		t.Error("empty writeRoots must fail closed")
	}
	if _, err := sb.agentSrtSpec(store.RunnerSession{ID: "ag-claude", Kind: store.SessionAgent, SDK: store.SDKClaude}, paths, writeRoots); err == nil {
		t.Error("claude SDK must be rejected by agentSrtSpec")
	}
	if _, err := sb.agentSrtSpec(store.RunnerSession{ID: "lead", Kind: store.SessionLead, SDK: store.SDKOpenCode}, paths, writeRoots); err == nil {
		t.Error("non-agent session must be rejected by agentSrtSpec")
	}

	// SessionSandboxMeta reports strict for walled non-Claude role agents, off for unwalled or Claude agents.
	sb.agents = agent.NewStore(filepath.Join(root, "agents"))
	sb.agents.Save(agent.Definition{Name: "radar", Description: "Reads.", Harness: "antigravity", Walls: true})
	sb.agents.Save(agent.Definition{Name: "open-bot", Description: "Open.", Harness: "opencode", Walls: false})
	sb.agents.Save(agent.Definition{Name: "claude-bot", Description: "Claude.", Harness: "claude", Walls: true})

	mode, _, _, err := sb.SessionSandboxMeta(store.RunnerSession{ID: "a1", Name: "radar", Kind: store.SessionAgent, SDK: store.SDKAntigravity})
	if err != nil || mode != string(walls.RepoModeStrict) {
		t.Fatalf("walled non-claude agent meta = (%q, %v), want strict", mode, err)
	}
	for _, name := range []string{"open-bot", "claude-bot"} {
		m, _, _, err := sb.SessionSandboxMeta(store.RunnerSession{ID: "a2", Name: name, Kind: store.SessionAgent})
		if err != nil || m != string(walls.RepoModeOff) {
			t.Fatalf("%s meta = (%q, %v), want off", name, m, err)
		}
	}
	// Corrupt base agent.json fails closed instead of guessing off.
	os.MkdirAll(sb.agents.Dir("broken"), 0o755)
	os.WriteFile(filepath.Join(sb.agents.Dir("broken"), "agent.json"), []byte("{bad"), 0o644)
	if _, _, _, err := sb.SessionSandboxMeta(store.RunnerSession{ID: "a3", Name: "broken", Kind: store.SessionAgent}); err == nil {
		t.Fatal("corrupt agent base must return error from SessionSandboxMeta, never guess off")
	}
}
