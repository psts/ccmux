package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ccmux.dev/ccmuxd/internal/agent"
	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/runner"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/tmux"
	"ccmux.dev/ccmuxd/internal/tunnels"
	"ccmux.dev/ccmuxd/internal/walls"
)

// poolPort stands for chrome-pool's port in these tests.
const poolPort = 8930

// memberRig is a window with three repos (app, back and chrome-pool, each
// with a dev server), a sandbox over it, and a builder and a helper of app.
type memberRig struct {
	sb                *sandbox
	st                *store.SQLite
	mgr               *manager.Manager
	repo, worktree    string
	shared            string
	paths             runner.Paths
	builder, helper   store.RunnerSession
	teamCalls         int
	team              teamPorts
	teamErr           error
	policy            walls.RepoPolicy
	ownPort, matePort int
}

func newMemberRig(t *testing.T) *memberRig {
	t.Helper()
	set, srtOK := on(), true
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
	st, err := store.Open(filepath.Join(root, "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.CreateWindow("win-1", "ChartLabs"); err != nil {
		t.Fatal(err)
	}
	for _, ws := range []*model.Workspace{
		{ID: "ws-app", Name: "app", RepoPath: repo, Hostnames: []model.Hostname{{Name: "app", Port: 4000}}},
		{ID: "ws-back", Name: "back", RepoPath: filepath.Join(root, "back"), Hostnames: []model.Hostname{{Name: "back", Port: 8008}}},
		{ID: "ws-pool", Name: "chrome-pool", RepoPath: filepath.Join(root, "chrome-pool"), Hostnames: []model.Hostname{{Name: "pool", Port: poolPort}}},
	} {
		ws.Status = model.StatusCold
		if err := st.SaveWorkspace(ws); err != nil {
			t.Fatal(err)
		}
		if err := st.SetWorkspaceHostnames(ws.ID, model.MarshalHostnames(ws.Hostnames)); err != nil {
			t.Fatal(err)
		}
		if err := st.SetWindowMember(ws.ID, "win-1"); err != nil {
			t.Fatal(err)
		}
	}
	mgr := manager.New(context.Background(), &tmux.Server{Socket: "unused"}, st)
	if err := mgr.Start(); err != nil {
		t.Fatal(err)
	}
	agents := agent.NewStore(filepath.Join(root, "agents"))
	r := &memberRig{
		sb: sb, st: st, mgr: mgr, repo: repo, worktree: worktree,
		shared:  filepath.Join(agents.SharedDir("win-1", "ChartLabs"), filepath.Base(repo)),
		paths:   runner.Paths{State: "/state/sessions", Runtime: "/run/ccmuxd/s"},
		ownPort: 22031, matePort: 22040,
	}
	r.team = teamPorts{own: taskq.PartPorts(3), mates: []int{r.matePort}}
	sb.mgr, sb.agents, sb.repoSandbox = mgr, agents, st.RepoSandbox
	sb.chromePoolURL = "http://127.0.0.1:8930"
	sb.team = func(sess store.RunnerSession) (teamPorts, error) {
		r.teamCalls++
		if sess.Role != store.RoleBuilder {
			return teamPorts{}, r.teamErr // a helper is in no task
		}
		return r.team, r.teamErr
	}
	r.builder = store.RunnerSession{ID: "b1", WorkspaceID: "ws-app", ThreadID: 7, Role: store.RoleBuilder, Repo: repo, Worktree: worktree, Cwd: worktree}
	r.helper = store.RunnerSession{ID: "h1", WorkspaceID: "ws-app", ThreadID: 8, Role: store.RoleHelper, Repo: repo, Worktree: worktree, Cwd: worktree}
	// Everything a person could list that a member must still not get: the
	// shared browser's port as a port and as a host, a rule for every port of
	// this host, the builder's own port, a folder, and the SSH keys.
	r.policy = walls.RepoPolicy{
		Mode:         walls.RepoModeStandard,
		ExtraWrite:   []string{"/opt/repo-extra"},
		AllowedPorts: []int{5432, poolPort, r.ownPort},
		AllowedHosts: []string{"db.internal:5432", "localhost", "127.0.0.1:8930", "[::1]:8930", "localhost:5432", "0.0.0.0"},
		DenyRepoEnv:  true,
		SSHOptIn:     walls.SSHOptInReadOnly,
	}
	r.save(t)
	return r
}

func (r *memberRig) save(t *testing.T) {
	t.Helper()
	if err := r.st.SetRepoSandbox(r.repo, r.policy); err != nil {
		t.Fatal(err)
	}
}

func (r *memberRig) spec(t *testing.T, sess store.RunnerSession) *walls.SrtSpec {
	t.Helper()
	spec, err := r.sb.sessionSrtSpec(sess, r.paths)
	if err != nil || spec == nil {
		t.Fatalf("%s spec: %+v %v", sess.ID, spec, err)
	}
	return spec
}

func (r *memberRig) sig(t *testing.T, sess store.RunnerSession) string {
	t.Helper()
	_, sig, _, err := r.sb.SessionSandboxMeta(sess)
	if err != nil || sig == "" {
		t.Fatalf("%s signature: %q %v", sess.ID, sig, err)
	}
	return sig
}

// A repo's mode and a session's role decide how it runs: a builder or a
// helper is open in a repo that is off, in the middle level in one that is
// standard, and Strict in every other.
func TestARepoModeAndARoleGiveTheEffectiveMode(t *testing.T) {
	r := newMemberRig(t)
	own := store.RunnerSession{ID: "s1", WorkspaceID: "ws-app", Kind: store.SessionCoworker, Repo: r.repo, Cwd: r.repo}
	for _, tc := range []struct {
		repo                 walls.RepoMode
		own, builder, helper string
	}{
		{walls.RepoModeStandard, "standard", "builder", "builder"},
		{walls.RepoModeStrict, "strict", "strict", "strict"},
		{walls.RepoModeOff, "off", "off", "off"},
	} {
		r.policy.Mode = tc.repo
		r.save(t)
		for sess, want := range map[*store.RunnerSession]string{&own: tc.own, &r.builder: tc.builder, &r.helper: tc.helper} {
			mode, _, _, err := r.sb.SessionSandboxMeta(*sess)
			if err != nil || mode != want {
				t.Errorf("repo %s, session %s (role %q): mode %q %v, want %q", tc.repo, sess.ID, sess.Role, mode, err, want)
			}
		}
	}
	if got := memberMode("something-new"); got != walls.RepoModeStrict {
		t.Errorf("a mode this daemon does not know makes a member %q, want strict", got)
	}
}

// The middle level: files and secrets as Strict, whatever the repo's policy
// opens for its own sessions.
func TestAMemberInAStandardRepoKeepsStrictFilesAndSecrets(t *testing.T) {
	r := newMemberRig(t)
	for _, sess := range []store.RunnerSession{r.builder, r.helper} {
		spec := r.spec(t, sess)
		if !slices.Contains(spec.AllowWrite, r.worktree) {
			t.Errorf("%s: its own worktree is not writable: %v", sess.ID, spec.AllowWrite)
		}
		for _, never := range []string{r.repo, filepath.Join(r.repo, ".git"), "/opt/repo-extra", r.shared} {
			if slices.Contains(spec.AllowWrite, never) {
				t.Errorf("%s: AllowWrite must not hold %s: %v", sess.ID, never, spec.AllowWrite)
			}
		}
		if spec.CheckWriteDir != r.worktree {
			t.Errorf("%s: CheckWriteDir = %q, want its worktree", sess.ID, spec.CheckWriteDir)
		}
		if spec.GitHubPush || spec.AllowSSHAgent || len(spec.SSHAgentSockets) > 0 {
			t.Errorf("%s: no GitHub push and no SSH agent for a member: push=%v agent=%v", sess.ID, spec.GitHubPush, spec.AllowSSHAgent)
		}
		for _, hidden := range []string{filepath.Join(r.sb.home, ".ssh"), filepath.Join(r.sb.home, ".config", "gh"), privateDir()} {
			if !slices.Contains(spec.DenyRead, hidden) {
				t.Errorf("%s: DenyRead lacks %s though the repo opted into SSH: %v", sess.ID, hidden, spec.DenyRead)
			}
		}
		if !slices.Contains(spec.CheckHiddenPaths, filepath.Join(r.sb.home, ".ssh")) {
			t.Errorf("%s: the self-check must still prove ~/.ssh hidden: %v", sess.ID, spec.CheckHiddenPaths)
		}
		if !slices.Contains(spec.DenyRead, filepath.Join(r.repo, ".env")) {
			t.Errorf("%s: denyRepoEnv must hide the repo's .env: %v", sess.ID, spec.DenyRead)
		}
	}
	r.policy.DenyRepoEnv = false
	r.save(t)
	if spec := r.spec(t, r.builder); slices.Contains(spec.DenyRead, filepath.Join(r.repo, ".env")) {
		t.Errorf("with denyRepoEnv off the repo's .env stays readable: %v", spec.DenyRead)
	}
}

// The middle level's network: the repo's allowed ports and hosts, the
// window's dev servers and the teammates' test servers. Never chrome-pool,
// whoever listed it, and never the builder's own ports.
func TestAMemberInAStandardRepoGetsTheReposNetworkButNeverTheBrowser(t *testing.T) {
	r := newMemberRig(t)
	spec := r.spec(t, r.builder)
	if want := []int{5432, 7900, 7901, 8008, r.matePort}; !slices.Equal(spec.AllowedLoopbackPorts, want) {
		t.Errorf("builder ports = %v, want %v (no %d chrome-pool, no own %d, no own repo's 4000)", spec.AllowedLoopbackPorts, want, poolPort, r.ownPort)
	}
	if len(spec.LoopbackPortMaps) != 0 {
		t.Errorf("with no forwarder nothing is mapped: %v", spec.LoopbackPortMaps)
	}
	if want := []string{"db.internal:5432", "localhost:5432"}; !slices.Equal(spec.AllowedHosts, want) {
		t.Errorf("builder hosts = %v, want %v (no rule that reaches chrome-pool on this host)", spec.AllowedHosts, want)
	}
	// A helper is in no task: the same, with no teammates and no part of its
	// own, so the port the repo listed is just the repo's.
	if got, want := r.spec(t, r.helper).AllowedLoopbackPorts, []int{5432, 7900, 7901, 8008, r.ownPort}; !slices.Equal(got, want) {
		t.Errorf("helper ports = %v, want %v", got, want)
	}
	// Through the forwarder the window's servers are mapped, chrome-pool's
	// still left out.
	r.sb.siblingBridge = devhost.NewForwarder(func(string, int) devhost.Target { return devhost.Target{} })
	defer r.sb.siblingBridge.Close()
	bridged := r.spec(t, r.builder)
	if want := []int{5432, 7900, 7901, r.matePort}; !slices.Equal(bridged.AllowedLoopbackPorts, want) {
		t.Errorf("bridged builder ports = %v, want %v", bridged.AllowedLoopbackPorts, want)
	}
	if len(bridged.LoopbackPortMaps) != 1 || bridged.LoopbackPortMaps[0].LocalPort != 8008 {
		t.Errorf("bridged builder maps = %+v, want only 8008", bridged.LoopbackPortMaps)
	}
	if _, ok := r.sb.siblingBridge.Lookup("ws-pool", poolPort); ok {
		t.Error("no forwarder listener may be opened towards chrome-pool for a member")
	}
	if err := bridged.Validate(); err != nil {
		t.Errorf("builder spec invalid: %v", err)
	}
	// The repo's own session keeps the browser and the whole host list.
	own := r.spec(t, store.RunnerSession{ID: "s1", WorkspaceID: "ws-app", Kind: store.SessionCoworker, Repo: r.repo, Cwd: r.repo})
	if !slices.Contains(own.AllowedLoopbackPorts, poolPort) || !slices.Contains(own.AllowedHosts, "localhost") {
		t.Errorf("the repo's own session lost what it had: ports=%v hosts=%v", own.AllowedLoopbackPorts, own.AllowedHosts)
	}
}

// A tunnel is one more way a port could be named. An authorized tunnel is
// bridged into a member as before, but not on the shared browser's port or
// on one of the builder's own.
func TestATunnelCannotBridgeAForbiddenPortIntoAMember(t *testing.T) {
	r := newMemberRig(t)
	tunnel := func(name string, port int) tunnels.ActiveTunnel {
		return tunnels.ActiveTunnel{Tunnel: store.Tunnel{
			ID: name, Name: name, SSHTarget: "host", RemoteHost: "127.0.0.1", RemotePort: 5432, LocalPort: port,
			Scopes: []store.TunnelScope{{Kind: store.TunnelScopeRepo, Value: r.repo}},
		}}
	}
	r.sb.tunnels = &fakeTunnelLister{list: []tunnels.ActiveTunnel{tunnel("db", 15432), tunnel("pool", poolPort), tunnel("own", r.ownPort)}}
	spec := r.spec(t, r.builder)
	if !slices.Contains(spec.AllowedLoopbackPorts, 15432) {
		t.Errorf("an authorized tunnel is not bridged into the builder: %v", spec.AllowedLoopbackPorts)
	}
	for _, never := range []int{poolPort, r.ownPort} {
		if slices.Contains(spec.AllowedLoopbackPorts, never) {
			t.Errorf("a tunnel bridged port %d into the builder: %v", never, spec.AllowedLoopbackPorts)
		}
	}
	// The repo's own session gets every tunnel it is authorized for.
	own := r.spec(t, store.RunnerSession{ID: "s1", WorkspaceID: "ws-app", Kind: store.SessionCoworker, Repo: r.repo, Cwd: r.repo})
	for _, want := range []int{15432, r.ownPort} {
		if !slices.Contains(own.AllowedLoopbackPorts, want) {
			t.Errorf("the repo's own session lost tunnel port %d: %v", want, own.AllowedLoopbackPorts)
		}
	}
}

// A builder in a Strict repo is what it was: two ports, no hosts, and
// nothing of the repo's policy, its teammates not even read.
func TestABuilderInAStrictRepoIsUnchanged(t *testing.T) {
	r := newMemberRig(t)
	r.policy.Mode = walls.RepoModeStrict
	r.save(t)
	spec := r.spec(t, r.builder)
	if !slices.Equal(spec.AllowedLoopbackPorts, []int{7900, 7901}) || len(spec.LoopbackPortMaps) != 0 || len(spec.AllowedHosts) != 0 {
		t.Errorf("strict builder: ports=%v maps=%v hosts=%v", spec.AllowedLoopbackPorts, spec.LoopbackPortMaps, spec.AllowedHosts)
	}
	if slices.Contains(spec.AllowWrite, r.repo) || spec.GitHubPush || !slices.Contains(spec.DenyRead, filepath.Join(r.sb.home, ".ssh")) {
		t.Errorf("strict builder: write=%v push=%v", spec.AllowWrite, spec.GitHubPush)
	}
	if slices.Contains(spec.DenyRead, filepath.Join(r.repo, ".env")) {
		t.Errorf("a Strict member reads nothing of the repo's policy, denyRepoEnv included: %v", spec.DenyRead)
	}
	if r.teamCalls != 0 {
		t.Errorf("a Strict builder's teammates were read %d times", r.teamCalls)
	}
}

// The signature follows what the mode uses: the repo's ports and hosts and
// the teammates' servers mark a builder stale, a folder or an SSH choice it
// never gets does not.
func TestAMembersSignatureFollowsWhatItsModeUses(t *testing.T) {
	r := newMemberRig(t)
	base := r.sig(t, r.builder)
	change := func(name string, stale bool, edit func()) {
		t.Helper()
		edit()
		r.save(t)
		got := r.sig(t, r.builder)
		if (got != base) != stale {
			t.Errorf("%s: signature changed = %v, want %v", name, got != base, stale)
		}
		base = got
	}
	change("a repo folder it does not get", false, func() { r.policy.ExtraWrite = []string{"/opt/other"} })
	change("the repo's SSH choice", false, func() { r.policy.SSHOptIn = walls.SSHOptInOff })
	change("a host rule it is not given", false, func() { r.policy.AllowedHosts = append(r.policy.AllowedHosts, "127.0.0.1") })
	change("an allowed port", true, func() { r.policy.AllowedPorts = append(r.policy.AllowedPorts, 6379) })
	change("an allowed host", true, func() { r.policy.AllowedHosts = append(r.policy.AllowedHosts, "api.internal") })
	change("the .env switch", true, func() { r.policy.DenyRepoEnv = false })
	change("a new teammate's server", true, func() { r.team.mates = append(r.team.mates, 22050) })
	change("a new dev server in the window", true, func() {
		if _, err := r.mgr.SetHostnames("ws-back", []model.Hostname{{Name: "back", Port: 8008}, {Name: "back-admin", Port: 8009}}); err != nil {
			t.Fatal(err)
		}
	})
}

// A registry that cannot be read fails the start: a builder's teammates are
// never guessed.
func TestAnUnreadableTeamFailsTheStart(t *testing.T) {
	r := newMemberRig(t)
	r.teamErr = errors.New("database is locked")
	if _, err := r.sb.sessionSrtSpec(r.builder, r.paths); err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("spec with an unreadable team: %v", err)
	}
	if _, _, _, err := r.sb.SessionSandboxMeta(r.builder); err == nil {
		t.Fatal("and its signature is not made up either")
	}
	r.teamErr = nil
	r.sb.repoSandbox = func(string) (walls.RepoPolicy, bool, error) {
		return walls.RepoPolicy{}, false, errors.New("sqlite busy")
	}
	if _, err := r.sb.sessionSrtSpec(r.builder, r.paths); err == nil || !strings.Contains(err.Error(), "sqlite busy") {
		t.Fatalf("a policy that cannot be read still fails a member's start: %v", err)
	}
}

// taskTeam reads a builder's team from the registry: session -> thread ->
// task -> parts. Its own part is found by repo, since the queue writes the
// part's pane and worktree only after the session's first start.
func TestTaskTeamIsReadFromTheRegistryAtEveryCall(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	taskID, err := st.AddTaskWithParts(store.Task{Title: "feature", Status: taskq.Running, WindowID: "win-1"}, []store.Part{
		{RepoPath: "/repos/app", Status: taskq.Running}, {RepoPath: "/repos/back", Status: taskq.Running}, {RepoPath: "/repos/lost", Status: taskq.Running},
	})
	if err != nil {
		t.Fatal(err)
	}
	parts, err := st.TaskParts(taskID)
	if err != nil || len(parts) != 3 {
		t.Fatalf("parts: %v %v", parts, err)
	}
	th, err := st.AddThread(store.Thread{Group: "win-1", Title: "feature", State: store.ThreadOpen, TaskID: taskID})
	if err != nil {
		t.Fatal(err)
	}
	plain, err := st.AddThread(store.Thread{Group: "win-1", Title: "a led thread", State: store.ThreadOpen})
	if err != nil {
		t.Fatal(err)
	}
	hostnames := func(repo, windowID string) ([]model.Hostname, error) {
		if windowID != "win-1" {
			t.Errorf("hostnames asked for window %q", windowID)
		}
		switch repo {
		case "/repos/back":
			return []model.Hostname{{Name: "back", Port: 8008}, {Name: "back-admin", Port: 8009}}, nil
		case "/repos/lost":
			return nil, errors.New("no session for it")
		}
		return []model.Hostname{{Name: "app", Port: 4000}}, nil
	}
	team := taskTeam(st, hostnames)

	// The part's row holds no pane and no worktree yet, as at a first start.
	got, err := team(store.RunnerSession{ID: "b1", ThreadID: th.ID, Role: store.RoleBuilder, Repo: "/repos/app"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.own, taskq.PartPorts(parts[0].ID)) {
		t.Errorf("own = %v, want its whole block %v", got.own, taskq.PartPorts(parts[0].ID))
	}
	back := taskq.PartRoutes(taskID, parts[1].ID, []model.Hostname{{Name: "back", Port: 8008}, {Name: "back-admin", Port: 8009}})
	if want := []int{back[0].Port, back[1].Port}; !slices.Equal(got.mates, want) {
		t.Errorf("mates = %v, want %v (the part whose hostnames cannot be read is left out)", got.mates, want)
	}
	for _, p := range got.mates {
		if slices.Contains(got.own, p) {
			t.Errorf("a teammate's port %d is among its own", p)
		}
	}
	// A helper, a member of a led thread and a session in none have no team.
	for _, sess := range []store.RunnerSession{
		{ID: "h1", ThreadID: plain.ID, Role: store.RoleHelper, Repo: "/repos/app"},
		{ID: "b2", ThreadID: plain.ID, Role: store.RoleBuilder, Repo: "/repos/app"},
		{ID: "b3", Role: store.RoleBuilder, Repo: "/repos/app"},
		{ID: "b4", ThreadID: 9999, Role: store.RoleBuilder, Repo: "/repos/app"},
	} {
		if got, err := team(sess); err != nil || len(got.own)+len(got.mates) != 0 {
			t.Errorf("%s has a team: %+v %v", sess.ID, got, err)
		}
	}
	// A part added later is read at the next call.
	if _, err := st.AddPart(store.Part{TaskID: taskID, RepoPath: "/repos/admin", Status: taskq.Pending}); err != nil {
		t.Fatal(err)
	}
	later, err := team(store.RunnerSession{ID: "b1", ThreadID: th.ID, Role: store.RoleBuilder, Repo: "/repos/app"})
	if err != nil || len(later.mates) != 3 {
		t.Errorf("after add_part: mates = %v %v, want three", later.mates, err)
	}
	st.Close()
	if _, err := team(store.RunnerSession{ID: "b1", ThreadID: th.ID, Role: store.RoleBuilder, Repo: "/repos/app"}); err == nil {
		t.Error("a registry that cannot be read is an error, never an empty team")
	}
}

func TestMemberHostsDropsEveryRuleThatReachesThisHostsForbiddenPorts(t *testing.T) {
	never := map[int]bool{poolPort: true}
	host, _ := os.Hostname()
	in := []string{
		"api.example.com", "db.internal:5432", "10.0.0.5", "10.0.0.5:8930",
		"localhost", "LOCALHOST:8930", "app.localhost", "127.0.0.1", "127.0.0.1:8930", "127.5.5.5:8930",
		"[::1]", "[::1]:8930", "0.0.0.0:8930", strings.ToLower(host) + ":8930",
		"127.1:8930", "0177.0.0.1:8930", "0x7f.0.0.1", "2130706433:8930",
		"8.8.8.8", "8.8.8.8:8930",
		"localhost:5432", "127.0.0.1:5432", "[::1]:5432",
	}
	want := []string{"api.example.com", "db.internal:5432", "10.0.0.5", "10.0.0.5:8930", "8.8.8.8", "8.8.8.8:8930", "localhost:5432", "127.0.0.1:5432", "[::1]:5432"}
	if got := memberHosts(in, never); !slices.Equal(got, want) {
		t.Errorf("memberHosts = %v\nwant %v", got, want)
	}
}
