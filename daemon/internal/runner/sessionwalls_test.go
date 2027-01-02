package runner

import (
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

// walledRig is a rig whose sessions start behind srtwrap by default, until the
// test says otherwise.
type walledRig struct {
	*rig
	unitDir  string
	worktree string
	srt      func(store.RunnerSession, Paths) (*walls.SrtSpec, error)
}

func newWalledRig(t *testing.T) *walledRig {
	t.Helper()
	w := &walledRig{rig: newRig(t), unitDir: t.TempDir(), worktree: t.TempDir()}
	w.srt = func(s store.RunnerSession, p Paths) (*walls.SrtSpec, error) {
		return &walls.SrtSpec{
			AllowWrite:           []string{w.worktree},
			AllowPublicInternet:  true,
			AllowedLoopbackPorts: []int{7900, 7901},
			AllowUnixSockets:     []string{p.WalledSocket(s.ID)},
			CheckWriteDir:        w.worktree,
			CheckReadOnlyDir:     "/home/u",
		}, nil
	}
	w.sup.paths.UnitDir, w.paths.UnitDir = w.unitDir, w.unitDir
	w.sup.cfg.SrtWrap = func() (string, string, error) { return "/agents/.ccmux/srt-wrap/wrap.mjs", "/usr/bin/node", nil }
	w.sup.cfg.SrtSpec = func(sess store.RunnerSession, paths Paths) (*walls.SrtSpec, error) { return w.srt(sess, paths) }
	return w
}

func (w *walledRig) dropIn(id string) string {
	b, err := os.ReadFile(filepath.Join(walls.DropInDir(w.unitDir, w.paths.Unit(id)), "50-ccmux-walls.conf"))
	if err != nil {
		return ""
	}
	return string(b)
}

func (w *walledRig) spec(id string) Spec {
	w.t.Helper()
	sp, err := ReadSpec(w.paths.SpecFile(id))
	if err != nil {
		w.t.Fatal(err)
	}
	return sp
}

func TestTheTemplateCapsEverySessionAndNeverRestartsARefusal(t *testing.T) {
	text := templateText("/bin/ccmuxd", "/st", walls.Settings{MemoryPercent: 60, CPUCores: 2, TasksMax: 4096, JobHours: 3}.Caps())
	for _, want := range []string{"MemoryMax=60%\n", "CPUQuota=200%\n", "TasksMax=4096\n", "NoNewPrivileges=yes\n", "RestartPreventExitStatus=97\n", "Restart=on-failure\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("template misses %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "RuntimeMaxSec") {
		t.Errorf("a session has no time limit, only a job has:\n%s", text)
	}
	if strings.Contains(text, "ProtectSystem") {
		t.Errorf("walls are one unit's drop-in, never the template every session shares:\n%s", text)
	}
}

func TestASessionThatRunsOpenHasNoDropInAndNoSrt(t *testing.T) {
	w := newWalledRig(t)
	w.srt = func(store.RunnerSession, Paths) (*walls.SrtSpec, error) { return nil, nil }
	sess, _ := w.sup.Create(NewSession{Cwd: "/r/app"})
	if w.dropIn(sess.ID) != "" {
		t.Fatal("an open session has no walls file")
	}
	sp := w.spec(sess.ID)
	if sp.Srt != nil || stateArg(sp) != w.paths.StateFile(sess.ID) {
		t.Fatalf("an open session's spec is what it was before walls: %+v %s", sp.Srt, stateArg(sp))
	}
}

func TestTheStateFileFollowsASessionInAndOutOfItsWalls(t *testing.T) {
	w := newWalledRig(t)
	on := false
	w.srt = func(s store.RunnerSession, p Paths) (*walls.SrtSpec, error) {
		if !on {
			return nil, nil
		}
		return &walls.SrtSpec{AllowWrite: []string{w.worktree}, AllowPublicInternet: true}, nil
	}
	sess, _ := w.sup.Create(NewSession{Cwd: "/r/app"})
	open, walled := w.paths.StateFile(sess.ID), w.paths.WalledStateFile(sess.ID)
	if err := os.WriteFile(open, []byte(`{"delivered":["p1"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The Sandbox setting is switched on; the session's next start is walled.
	on = true
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()
	if b, _ := os.ReadFile(walled); string(b) != `{"delivered":["p1"]}` {
		t.Fatalf("the state file went with it, or the prompts it names would be sent again: %q", b)
	}
	if _, err := os.Stat(open); !os.IsNotExist(err) {
		t.Fatalf("and is not left behind: %v", err)
	}
	if w.dropIn(sess.ID) != srtTmpDropIn {
		t.Fatalf("walled now: dropIn=%q", w.dropIn(sess.ID))
	}
	// Switched off again.
	on = false
	reloads := w.units.reloaded
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()
	if b, _ := os.ReadFile(open); string(b) != `{"delivered":["p1"]}` {
		t.Fatalf("and back: %q", b)
	}
	if w.dropIn(sess.ID) != "" || w.units.reloaded != reloads+1 {
		t.Fatalf("an open session's old walls are removed, and systemd told: dropIn=%q reloads=%d", w.dropIn(sess.ID), w.units.reloaded-reloads)
	}
}

// A last spec nobody can read must not block the start that rewrites it:
// the state file stays where it was, and the session's note says so.
func TestAGarbledLastSpecDoesNotBlockTheStart(t *testing.T) {
	w := newWalledRig(t)
	w.srt = func(store.RunnerSession, Paths) (*walls.SrtSpec, error) { return nil, nil }
	sess, _ := w.sup.Create(NewSession{Cwd: "/r/app"})
	unit := w.paths.Unit(sess.ID)
	if err := os.WriteFile(w.paths.SpecFile(sess.ID), []byte("{half a spec"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.units.set(unit, false)
	w.reconcile()
	if w.units.count("start "+unit) != 2 {
		t.Fatalf("started again, on a spec written fresh: %v", w.units.calls)
	}
	if sp := w.spec(sess.ID); sp.Node == "" {
		t.Fatalf("the spec is whole again: %+v", sp)
	}
}

func TestAHostThatCannotWallStartsNothing(t *testing.T) {
	w := newWalledRig(t)
	w.srt = func(store.RunnerSession, Paths) (*walls.SrtSpec, error) {
		return nil, errors.New("the sandbox is on, and this host does not wall a unit: systemd built no walls")
	}
	sess, _ := w.sup.Create(NewSession{Cwd: "/r/app"})
	if w.units.count("start "+w.paths.Unit(sess.ID)) != 0 {
		t.Fatalf("a session that was to be walled never starts open: %v", w.units.calls)
	}
	if note := w.note(sess.ID); !strings.Contains(note, "this host does not wall a unit") {
		t.Fatalf("its note says why: %q", note)
	}
}

func TestASessionWhoseRunnerRefusedIsPutToSleepAndSaysWhatToDo(t *testing.T) {
	w := newWalledRig(t)
	sess, _ := w.sup.Create(NewSession{Cwd: "/r/app"})
	unit := w.paths.Unit(sess.ID)
	// Its runner found no walls and left with the walls' own exit status.
	w.units.set(unit, false)
	w.units.result[unit] = wallsRefused
	w.reconcile()
	got, _ := w.st.RunnerSession(sess.ID)
	if got.Wanted != store.SessionAsleep {
		t.Fatalf("not started again and again on a host that will refuse it again: %+v", got)
	}
	for _, want := range []string{"its walls were not up", "journalctl --user -u " + unit, "Settings > Sandbox"} {
		if !strings.Contains(got.Note, want) {
			t.Errorf("the note misses %q: %s", want, got.Note)
		}
	}
	if w.units.count("start "+unit) != 1 {
		t.Fatalf("no second start: %v", w.units.calls)
	}
	// A person fixed the host and wakes it.
	if _, err := w.sup.Send(sess.ID, "try again", "you"); err != nil {
		t.Fatal(err)
	}
	w.reconcile()
	if w.units.count("reset-failed "+unit) != 1 || w.units.count("start "+unit) != 2 {
		t.Fatalf("a wake clears the refusal and starts it: %v", w.units.calls)
	}
}

func TestAnEndedSessionLeavesNoWallsFile(t *testing.T) {
	w := newWalledRig(t)
	sess, _ := w.sup.Create(NewSession{Cwd: "/r/app"})
	if w.dropIn(sess.ID) == "" {
		t.Fatal("walled")
	}
	if err := w.sup.SetWanted(sess.ID, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(walls.DropInDir(w.unitDir, w.paths.Unit(sess.ID))); !os.IsNotExist(err) {
		t.Fatalf("its drop-in folder is gone with it: %v", err)
	}
}

func TestSystemdsAnswerIsReadAsARefusalOnlyOnTheWallsOwnStatus(t *testing.T) {
	for out, want := range map[string]string{
		"Result=exit-code\nExecMainStatus=97\n": wallsRefused,
		"ExecMainStatus=97\nResult=exit-code\n": wallsRefused,
		"Result=exit-code\nExecMainStatus=1\n":  "exit-code",
		// After reset-failed the last run's status is still there; the result is not.
		"Result=success\nExecMainStatus=97\n":         "success",
		"Result=start-limit-hit\nExecMainStatus=97\n": startLimitHit,
		"": "",
	} {
		if got := unitResult(out); got != want {
			t.Errorf("%q: got %q, want %q", out, got, want)
		}
	}
}

func socketArg(sp Spec) string {
	for i := 0; i+1 < len(sp.Args); i += 2 {
		if sp.Args[i] == "--socket" {
			return sp.Args[i+1]
		}
	}
	return ""
}

// A walled session listens in a folder of its own, and the daemon dials it
// there; started open again, it is back beside the others; ended, the
// folder is gone.
func TestAWalledSessionsSocketIsInItsOwnFolder(t *testing.T) {
	w := newWalledRig(t)
	walled := true
	w.srt = func(s store.RunnerSession, p Paths) (*walls.SrtSpec, error) {
		if !walled {
			return nil, nil
		}
		return &walls.SrtSpec{AllowWrite: []string{w.worktree}, AllowPublicInternet: true}, nil
	}
	sess, err := w.sup.Create(NewSession{Cwd: "/r/app"})
	if err != nil {
		t.Fatal(err)
	}
	id := sess.ID
	own := filepath.Join(w.paths.Runtime, id+".d", "sock")
	if got := socketArg(w.spec(id)); got != own {
		t.Fatalf("its runner listens in its own folder: %s", got)
	}
	if w.paths.Socket(id) != own {
		t.Fatalf("and the daemon dials it there: %s", w.paths.Socket(id))
	}
	if fi, err := os.Stat(filepath.Dir(own)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the folder is made before the start, and is this user's alone: %v %v", fi, err)
	}
	// The sandbox is switched off: at its next start it runs open.
	walled = false
	w.units.set(w.paths.Unit(id), false)
	w.reconcile()
	open := filepath.Join(w.paths.Runtime, id+".sock")
	if got := socketArg(w.spec(id)); got != open || w.paths.Socket(id) != open {
		t.Fatalf("an open session's socket is beside the others': %s, dialled at %s", got, w.paths.Socket(id))
	}
	// Walled again, then ended: nothing of it is left in the shared folder.
	walled = true
	w.units.set(w.paths.Unit(id), false)
	w.reconcile()
	if w.paths.Socket(id) != own {
		t.Fatalf("walled again: %s", w.paths.Socket(id))
	}
	if err := w.sup.SetWanted(id, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(own)); !os.IsNotExist(err) {
		t.Fatalf("an ended session's socket folder is removed: %v", err)
	}
}

func TestSrtSessionWritesSandboxSpecReplacesLegacyDropInAndDisablesInnerShellBox(t *testing.T) {
	w := newWalledRig(t)
	w.sup.cfg.SrtCode = "srt123"
	w.sup.cfg.SrtEnv = func(store.RunnerSession, Paths) map[string]string {
		return map[string]string{"GOCACHE": "/walled/go-build"}
	}
	sess, err := w.sup.Create(NewSession{Cwd: w.worktree})
	if err != nil {
		t.Fatal(err)
	}
	// Plant a legacy filesystem drop-in on disk and verify srt replaces it with
	// minimal PrivateTmp=yes on the next start.
	if _, err := walls.SetDropIn(w.unitDir, w.paths.Unit(sess.ID), "[Service]\nProtectSystem=strict\n"); err != nil {
		t.Fatal(err)
	}
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()

	if w.dropIn(sess.ID) != srtTmpDropIn {
		t.Fatalf("srt session must keep minimal PrivateTmp=yes drop-in, got:\n%s", w.dropIn(sess.ID))
	}
	if strings.HasPrefix(w.paths.ViolationsFile(sess.ID), w.paths.OwnDir(sess.ID)) {
		t.Fatalf("ViolationsFile must live outside sandbox-writable OwnDir: %s", w.paths.ViolationsFile(sess.ID))
	}
	if strings.HasPrefix(w.paths.ControlSocket(sess.ID), w.paths.SocketDir(sess.ID)) {
		t.Fatalf("ControlSocket must live outside sandbox-writable SocketDir: %s", w.paths.ControlSocket(sess.ID))
	}
	sbPath := w.paths.SandboxFile(sess.ID)
	fi, err := os.Stat(sbPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("sandbox spec must exist with mode 0600: %v %v", fi, err)
	}
	sp := w.spec(sess.ID)
	if sp.Srt == nil || sp.Srt.Node != "/usr/bin/node" || sp.Srt.Script != "/agents/.ccmux/srt-wrap/wrap.mjs" || sp.Srt.SpecFile != sbPath {
		t.Fatalf("unexpected sp.Srt: %+v", sp.Srt)
	}
	if slices.Contains(sp.Args, "--shell-box-write") || slices.Contains(sp.Args, "--sandbox") {
		t.Fatalf("inner shellBox must be disabled under srt: %v", sp.Args)
	}
	if !strings.Contains(sp.Runs, "srt=srt123") {
		t.Fatalf("RunsMark must include srt code hash: %q", sp.Runs)
	}
	if !slices.Contains(sp.Env, "GOCACHE=/walled/go-build") {
		t.Fatalf("SrtEnv not merged: %v", sp.Env)
	}
	if got := socketArg(sp); got != w.paths.WalledSocket(sess.ID) {
		t.Fatalf("socket arg = %q, want walled socket", got)
	}
	if got := stateArg(sp); got != w.paths.WalledStateFile(sess.ID) {
		t.Fatalf("state arg = %q, want walled state file", got)
	}
	bin, argv, err := execCommand(sp)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := []string{"/usr/bin/node", "/agents/.ccmux/srt-wrap/wrap.mjs", "--spec", sbPath, "--", sp.Node, sp.Script, "serve"}
	if bin != "/usr/bin/node" || !slices.Equal(argv[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("execCommand = (%q, %v), want prefix %v", bin, argv, wantPrefix)
	}

	// Switching to open removes SandboxFile and SocketDir.
	w.sup.cfg.SrtSpec = nil
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()
	if _, err := os.Stat(sbPath); !os.IsNotExist(err) {
		t.Fatalf("open session must remove sandbox spec: %v", err)
	}
	if w.paths.Socket(sess.ID) != w.paths.OpenSocket(sess.ID) {
		t.Fatalf("open session socket = %q", w.paths.Socket(sess.ID))
	}
}

func TestExecRefusesSrtSpecWithMissingSandboxFile(t *testing.T) {
	dir := t.TempDir()
	specPath := filepath.Join(dir, "s1.json")
	sp := Spec{
		Node: "/usr/bin/node", Script: "/serve.mjs", Dir: dir,
		Srt: &SrtExec{Node: "/usr/bin/node", Script: "/wrap.mjs", SpecFile: filepath.Join(dir, "missing.sandbox.json")},
	}
	if err := WriteSpec(specPath, sp); err != nil {
		t.Fatal(err)
	}
	if err := Exec(specPath); !errors.Is(err, walls.ErrNoWalls) {
		t.Fatalf("missing sandbox file must fail with ErrNoWalls (exit 97): %v", err)
	}
}

func TestSrtCodeChangeRefreshesWalledSessionWithoutSpuriousRefresh(t *testing.T) {
	r := refreshRig(t)
	r.sup.paths.UnitDir = t.TempDir()
	r.paths.UnitDir = r.sup.paths.UnitDir
	r.sup.cfg.RefreshNightly = false
	r.sup.cfg.RunnerCode = "rc1"
	r.sup.cfg.SrtCode = "srt1"
	r.sup.cfg.RunsNow = func() string { return RunsMark("/bin/claude", "/sc/serve.mjs", "rc1") }
	r.sup.cfg.SrtWrap = func() (string, string, error) { return "/wrap.mjs", "/usr/bin/node", nil }
	r.sup.cfg.SrtSpec = func(s store.RunnerSession, p Paths) (*walls.SrtSpec, error) {
		return &walls.SrtSpec{AllowWrite: []string{s.Cwd}, AllowPublicInternet: true}, nil
	}
	sess, err := r.sup.Create(NewSession{Cwd: r.t.TempDir(), Role: store.RoleHelper})
	if err != nil {
		t.Fatal(err)
	}
	r.reconcile()
	r.age(sess.ID, 10*time.Minute)
	r.reconcile()
	if r.restarts(sess.ID) != 0 {
		t.Fatalf("matching SrtCode must not trigger spurious refresh: %v", r.units.calls)
	}
	r.sup.cfg.SrtCode = "srt2"
	r.reconcile()
	if r.restarts(sess.ID) != 1 {
		t.Fatalf("updated SrtCode must trigger refresh: %v", r.units.calls)
	}
}

func TestSrtWallRequiresUnitDirAndCleansUpControlSocketAndViolations(t *testing.T) {
	// 1. wallSrt fails closed when UnitDir is empty.
	noUnit := newWalledRig(t)
	noUnit.sup.paths.UnitDir, noUnit.paths.UnitDir = "", ""
	noUnit.sup.cfg.SrtWrap = func() (string, string, error) { return "/wrap.mjs", "/usr/bin/node", nil }
	noUnit.sup.cfg.SrtSpec = func(s store.RunnerSession, p Paths) (*walls.SrtSpec, error) {
		return &walls.SrtSpec{AllowWrite: []string{noUnit.worktree}, AllowPublicInternet: true}, nil
	}
	sessNoUnit, err := noUnit.sup.Create(NewSession{Cwd: noUnit.worktree})
	if err != nil {
		t.Fatal(err)
	}
	if noUnit.units.count("start "+noUnit.paths.Unit(sessNoUnit.ID)) != 0 {
		t.Fatalf("srt session must not start without UnitDir for PrivateTmp=yes: %v", noUnit.units.calls)
	}
	if note := noUnit.note(sessNoUnit.ID); !strings.Contains(note, "no folder for its walls") {
		t.Fatalf("expected missing UnitDir error in note, got %q", note)
	}

	// 2. Switching from srt to open removes stale ControlSocket; unwall removes both ControlSocket and ViolationsFile.
	w := newWalledRig(t)
	useSrt := true
	w.sup.cfg.SrtWrap = func() (string, string, error) { return "/wrap.mjs", "/usr/bin/node", nil }
	w.sup.cfg.SrtSpec = func(s store.RunnerSession, p Paths) (*walls.SrtSpec, error) {
		if !useSrt {
			return nil, nil
		}
		return &walls.SrtSpec{AllowWrite: []string{w.worktree}, AllowPublicInternet: true}, nil
	}
	sess, err := w.sup.Create(NewSession{Cwd: w.worktree})
	if err != nil {
		t.Fatal(err)
	}
	ctlSock := w.paths.ControlSocket(sess.ID)
	violFile := w.paths.ViolationsFile(sess.ID)
	if err := os.WriteFile(ctlSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Switch from srt back to open: stale control socket must be removed.
	useSrt = false
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()
	if _, err := os.Stat(ctlSock); !os.IsNotExist(err) {
		t.Fatalf("switching from srt to open must remove stale ControlSocket: %v", err)
	}

	// Switch back to srt, create ViolationsFile and ControlSocket, then end session: unwall cleans both.
	useSrt = true
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()
	if err := os.WriteFile(ctlSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(violFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.sup.SetWanted(sess.ID, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"ControlSocket": ctlSock, "ViolationsFile": violFile} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("unwall must remove %s (%s): %v", name, p, err)
		}
	}
}

func TestSupervisorSandboxAppliedTracksModeAndSig(t *testing.T) {
	w := newWalledRig(t)
	mode, sig := "standard", "sig-1"
	w.sup.cfg.SrtWrap = func() (string, string, error) { return "/wrap.mjs", "/usr/bin/node", nil }
	w.sup.cfg.SrtSpec = func(s store.RunnerSession, p Paths) (*walls.SrtSpec, error) {
		if mode == "off" {
			return nil, nil
		}
		return &walls.SrtSpec{AllowWrite: []string{w.worktree}, AllowPublicInternet: true}, nil
	}
	w.sup.cfg.SandboxMeta = func(store.RunnerSession) (string, string, error) {
		return mode, sig, nil
	}
	sess, err := w.sup.Create(NewSession{Cwd: w.worktree})
	if err != nil {
		t.Fatal(err)
	}
	gotMode, gotSig, ok, err := w.sup.SandboxApplied(sess.ID)
	if err != nil || !ok || gotMode != "standard" || gotSig != "sig-1" {
		t.Fatalf("SandboxApplied = (%q, %q, %v, %v), want (standard, sig-1, true, nil)", gotMode, gotSig, ok, err)
	}
	// Switching to mode=off still stamps SandboxMode/SandboxSig on Spec.
	mode, sig = "off", "sig-2"
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()
	gotMode, gotSig, ok, err = w.sup.SandboxApplied(sess.ID)
	if err != nil || !ok || gotMode != "off" || gotSig != "sig-2" {
		t.Fatalf("after mode=off, SandboxApplied = (%q, %q, %v, %v), want (off, sig-2, true, nil)", gotMode, gotSig, ok, err)
	}
	// Corrupt spec must return an error rather than pretending no spec exists.
	if err := os.WriteFile(w.paths.SpecFile(sess.ID), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := w.sup.SandboxApplied(sess.ID); err == nil {
		t.Fatal("SandboxApplied on corrupt spec returned nil error, want error")
	}
}

func TestSupervisorDevMuxSocketLifecycleAndOrdering(t *testing.T) {
	w := newWalledRig(t)
	useSrt := true
	w.sup.cfg.SrtWrap = func() (string, string, error) { return "/wrap.mjs", "/usr/bin/node", nil }
	w.sup.cfg.SrtSpec = func(s store.RunnerSession, p Paths) (*walls.SrtSpec, error) {
		if !useSrt {
			return nil, nil
		}
		return &walls.SrtSpec{AllowWrite: []string{w.worktree}, AllowPublicInternet: true}, nil
	}
	changed := make(chan string, 10)
	w.sup.SandboxChanged = func(id string) { changed <- id }

	// Create coworker first, then lead, plus a Strict builder and an agent in the same workspace.
	cw, err := w.sup.Create(NewSession{Cwd: w.worktree, WorkspaceID: "ws-1", Kind: store.SessionCoworker})
	if err != nil {
		t.Fatal(err)
	}
	lead, err := w.sup.Create(NewSession{Cwd: w.worktree, WorkspaceID: "ws-1", Kind: store.SessionLead})
	if err != nil {
		t.Fatal(err)
	}
	builder, err := w.sup.Create(NewSession{Cwd: w.worktree, WorkspaceID: "ws-1", Role: store.RoleBuilder})
	if err != nil {
		t.Fatal(err)
	}

	// Verify sandbox spec populated DevMuxSocket inside SocketDir.
	raw, err := os.ReadFile(w.paths.SandboxFile(lead.ID))
	if err != nil {
		t.Fatal(err)
	}
	var spec walls.SrtSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.DevMuxSocket != w.paths.DevMuxSocket(lead.ID) {
		t.Fatalf("DevMuxSocket = %q, want %q", spec.DevMuxSocket, w.paths.DevMuxSocket(lead.ID))
	}
	if !slices.Contains(spec.AllowUnixSockets, spec.DevMuxSocket) {
		t.Fatalf("AllowUnixSockets missing DevMuxSocket: %v", spec.AllowUnixSockets)
	}

	// WorkspaceDevMuxSockets returns lead before coworker, excluding Strict builder.
	socks := w.sup.WorkspaceDevMuxSockets("ws-1")
	want := []string{w.paths.DevMuxSocket(lead.ID), w.paths.DevMuxSocket(cw.ID)}
	if !slices.Equal(socks, want) {
		t.Fatalf("WorkspaceDevMuxSockets = %v, want %v (builder %s must be excluded)", socks, want, builder.ID)
	}

	// DevMux, which a walled builder's port relay asks: every session here
	// runs walled, the builder too, each with its own socket.
	for _, sess := range []store.RunnerSession{lead, cw, builder} {
		sock, walled, err := w.sup.DevMux(sess.ID)
		if err != nil || !walled || sock != w.paths.DevMuxSocket(sess.ID) {
			t.Fatalf("DevMux(%s) = (%q, %v, %v), want its own socket, walled", sess.ID, sock, walled, err)
		}
	}
	if sock, walled, err := w.sup.DevMux("no-such-session"); err != nil || walled || sock != "" {
		t.Fatalf("DevMux of a session that never started = (%q, %v, %v), want open", sock, walled, err)
	}

	// Create a fake dev-mux.sock file and verify open transition cleans it up.
	dmSock := w.paths.DevMuxSocket(lead.ID)
	if err := os.WriteFile(dmSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	useSrt = false
	w.units.set(w.paths.Unit(lead.ID), false)
	w.reconcile()
	if _, err := os.Stat(dmSock); !os.IsNotExist(err) {
		t.Fatalf("srt->open transition must remove DevMuxSocket: %v", err)
	}
	// Now only coworker remains srt-walled.
	if got := w.sup.WorkspaceDevMuxSockets("ws-1"); !slices.Equal(got, []string{w.paths.DevMuxSocket(cw.ID)}) {
		t.Fatalf("after lead opened, WorkspaceDevMuxSockets = %v", got)
	}
	// The session that started open reads open (its own server needs its
	// ports), the one that did not restart still walled.
	if sock, walled, err := w.sup.DevMux(lead.ID); err != nil || walled || sock != "" {
		t.Fatalf("DevMux of a session that now runs open = (%q, %v, %v), want open", sock, walled, err)
	}
	if _, walled, err := w.sup.DevMux(cw.ID); err != nil || !walled {
		t.Fatalf("DevMux of the session still walled = (%v, %v)", walled, err)
	}

	// Ending coworker unwalls it and removes its dev-mux.sock.
	cwSock := w.paths.DevMuxSocket(cw.ID)
	if err := os.WriteFile(cwSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.sup.SetWanted(cw.ID, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cwSock); !os.IsNotExist(err) {
		t.Fatalf("unwall must remove DevMuxSocket: %v", err)
	}
	if got := w.sup.WorkspaceDevMuxSockets("ws-1"); len(got) != 0 {
		t.Fatalf("after coworker done, WorkspaceDevMuxSockets = %v, want empty", got)
	}
	// Verify SandboxChanged fired.
	select {
	case <-changed:
	case <-time.After(time.Second):
		t.Fatal("expected SandboxChanged to fire on start/stop/unwall")
	}
}

func TestSrtDropInTextOnlyBindsSafeTmpSSHAgentSockets(t *testing.T) {
	spec := &walls.SrtSpec{
		AllowSSHAgent: true,
		AllowUnixSockets: []string{
			"/tmp/ccmuxd-1000/s/s1.d/runner.sock",
			"/tmp/ccmuxd-1000/s/s1.d/dev-mux.sock",
			"/tmp/ssh-abc/agent.1",
		},
		SSHAgentSockets: []string{
			"/tmp/ssh-abc/agent.1",
			"/run/user/1000/openssh_agent",
			"/tmp",
			"/tmp/sub/..",
			"/tmp/../etc/passwd",
			"/tmp/evil\nProtectSystem=no",
			"/tmp/bad:colon",
			"/tmp/has space",
			"/tmp/single'quote",
			"/tmp/pct%h",
		},
	}
	got := srtDropInText(spec)
	if !strings.Contains(got, "PrivateTmp=yes\n") {
		t.Fatalf("missing PrivateTmp=yes: %q", got)
	}
	if !strings.Contains(got, "BindReadOnlyPaths=/tmp/ssh-abc/agent.1\n") {
		t.Fatalf("missing safe /tmp ssh agent bind: %q", got)
	}
	for _, forbidden := range []string{"runner.sock", "dev-mux.sock", "openssh_agent", "etc/passwd", "ProtectSystem=no", "bad:colon", "has space", "single'quote", "pct%h", "BindReadOnlyPaths=/tmp\n"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("drop-in unexpectedly contained %q: %q", forbidden, got)
		}
	}
	// When AllowSSHAgent is false, no BindReadOnlyPaths are emitted.
	spec.AllowSSHAgent = false
	if got := srtDropInText(spec); got != srtTmpDropIn {
		t.Fatalf("AllowSSHAgent=false drop-in = %q, want %q", got, srtTmpDropIn)
	}
}

// A session that runs open is to be walled, and its spec cannot be built:
// the running process stays, so it must stay reachable where it listens. The
// socket folder is what says which socket that is (Paths.Socket).
func TestARestartIntoWallsThatFailsLeavesTheOpenSessionReachable(t *testing.T) {
	w := newWalledRig(t)
	walled, wrap := w.srt, w.sup.cfg.SrtWrap
	w.srt = func(store.RunnerSession, Paths) (*walls.SrtSpec, error) { return nil, nil }
	sess, err := w.sup.Create(NewSession{Cwd: "/r/app"})
	if err != nil {
		t.Fatal(err)
	}
	w.srt = walled
	w.sup.cfg.SrtWrap = func() (string, string, error) { return "", "", errors.New("npm ci failed") }
	if err := w.sup.Restart(sess.ID); err == nil || !strings.Contains(err.Error(), "npm ci failed") {
		t.Fatalf("restart = %v", err)
	}
	if got := w.paths.Socket(sess.ID); got != w.paths.OpenSocket(sess.ID) {
		t.Fatalf("the daemon looks for the running session at %s", got)
	}
	// Once the spec can be built, the same restart does wall it.
	w.sup.cfg.SrtWrap = wrap
	if err := w.sup.Restart(sess.ID); err != nil {
		t.Fatal(err)
	}
	if got := w.paths.Socket(sess.ID); got != w.paths.WalledSocket(sess.ID) {
		t.Fatalf("walled now, and looked for at %s", got)
	}
}

// A sandbox spec that cannot be looked at is neither "walled" nor "open":
// the relay must change nothing on it, so DevMux says it could not tell.
func TestDevMuxCannotTellWhenTheSpecCannotBeLookedAt(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(notADir, []byte("a file where the state folder should be"), 0o600); err != nil {
		t.Fatal(err)
	}
	sup := &Supervisor{paths: Paths{State: notADir, Runtime: t.TempDir()}}
	sock, walled, err := sup.DevMux("s1")
	if err == nil || walled || sock != "" {
		t.Fatalf("DevMux with an unreadable state folder = (%q, %v, %v), want an error", sock, walled, err)
	}
}

func newAgyWalledRig(t *testing.T, walled *bool) *walledRig {
	t.Helper()
	w := newWalledRig(t)
	w.sup.cfg.AgySidecar = func() (string, string, error) { return "/bin/agy-serve.mjs", "/usr/bin/node", nil }
	w.sup.cfg.Agy = "/usr/bin/agy"
	w.sup.cfg.OpenCode = "/usr/bin/opencode"
	w.sup.cfg.CodexAcp = "/usr/bin/codex-acp"
	w.srt = func(s store.RunnerSession, p Paths) (*walls.SrtSpec, error) {
		if !*walled {
			return nil, nil
		}
		return &walls.SrtSpec{AllowWrite: []string{w.worktree}, AllowPublicInternet: true}, nil
	}
	return w
}

func mustMkdirFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAgyWallCrossingMovesTranscriptAndPrunesOppositeLoadout(t *testing.T) {
	walled := true
	w := newAgyWalledRig(t, &walled)
	sess, err := w.sup.Create(NewSession{Cwd: "/r/app", SDK: store.SDKAntigravity})
	if err != nil {
		t.Fatal(err)
	}
	conv := sess.ConversationID()
	ownDir := w.paths.OwnDir(sess.ID)
	walledState := w.paths.WalledStateFile(sess.ID)
	openState := w.paths.StateFile(conv)

	mustMkdirFile(t, walledState, `{"delivered":["p1"]}`)
	mustMkdirFile(t, walledState+".transcript.json", `{"entries":[{"id":"e1"}]}`)
	ownLoadout := filepath.Join(ownDir, conv+".agy-loadout")
	ownExtraLoadout := filepath.Join(ownDir, "old-conv.agy-loadout")
	ownKeep := filepath.Join(ownDir, "keep.txt")
	mustMkdirFile(t, filepath.Join(ownLoadout, ".agents", "ccmux-fence-hook.mjs"), "stale")
	mustMkdirFile(t, filepath.Join(ownExtraLoadout, ".agents", "ccmux-fence-hook.mjs"), "stale2")
	mustMkdirFile(t, ownKeep, "keep")

	// Walled -> Unwalled.
	walled = false
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()

	if b, err := os.ReadFile(openState); err != nil || string(b) != `{"delivered":["p1"]}` {
		t.Fatalf("open state = (%q, %v)", b, err)
	}
	if b, err := os.ReadFile(openState + ".transcript.json"); err != nil || string(b) != `{"entries":[{"id":"e1"}]}` {
		t.Fatalf("open transcript cache = (%q, %v)", b, err)
	}
	for _, gone := range []string{walledState, walledState + ".transcript.json", ownLoadout, ownExtraLoadout} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, stat err=%v", gone, err)
		}
	}
	if b, err := os.ReadFile(ownKeep); err != nil || string(b) != "keep" {
		t.Fatalf("unrelated own file must be preserved: (%q, %v)", b, err)
	}

	// Unwalled -> Walled with a rotated active conversation ID (activeConv != sess.ID)
	// plus a Left conversation: both open-side loadouts are pruned, other sessions kept.
	activeConv := "rotated-conv-active"
	leftConv := "left-conv-1"
	if err := w.st.SwitchConversationSDK(sess.ID, store.LeftConversation{ID: leftConv, At: 1, Key: "k1"}, activeConv, store.SDKAntigravity, "", 1); err != nil {
		t.Fatal(err)
	}
	rotatedOpenState := w.paths.StateFile(activeConv)
	if err := os.Rename(openState, rotatedOpenState); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(openState+".transcript.json", rotatedOpenState+".transcript.json"); err != nil {
		t.Fatal(err)
	}
	// Ensure the prior spec records the rotated open state file so moveState sees the crossing.
	prevSpec, err := ReadSpec(w.paths.SpecFile(sess.ID))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(prevSpec.Args)-1; i++ {
		if prevSpec.Args[i] == "--state" {
			prevSpec.Args[i+1] = rotatedOpenState
		}
	}
	if err := WriteSpec(w.paths.SpecFile(sess.ID), prevSpec); err != nil {
		t.Fatal(err)
	}
	stateLoadout := filepath.Join(w.paths.State, activeConv+".agy-loadout")
	leftLoadout := filepath.Join(w.paths.State, leftConv+".agy-loadout")
	otherLoadout := filepath.Join(w.paths.State, "other-session.agy-loadout")
	mustMkdirFile(t, filepath.Join(stateLoadout, ".agents", "ccmux-fence-hook.mjs"), "open-hook")
	mustMkdirFile(t, filepath.Join(leftLoadout, ".agents", "ccmux-fence-hook.mjs"), "left-hook")
	mustMkdirFile(t, filepath.Join(otherLoadout, ".agents", "ccmux-fence-hook.mjs"), "other-hook")

	walled = true
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()

	if b, err := os.ReadFile(walledState); err != nil || string(b) != `{"delivered":["p1"]}` {
		t.Fatalf("walled state = (%q, %v)", b, err)
	}
	if b, err := os.ReadFile(walledState + ".transcript.json"); err != nil || string(b) != `{"entries":[{"id":"e1"}]}` {
		t.Fatalf("walled transcript cache = (%q, %v)", b, err)
	}
	for _, gone := range []string{rotatedOpenState, rotatedOpenState + ".transcript.json", stateLoadout, leftLoadout} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be removed, stat err=%v", gone, err)
		}
	}
	if _, err := os.Stat(otherLoadout); err != nil {
		t.Fatalf("other session's .agy-loadout must be preserved: %v", err)
	}

	// Ending the walled session via unwall also cleans any .own/*.agy-loadout.
	mustMkdirFile(t, filepath.Join(ownLoadout, ".agents", "ccmux-fence-hook.mjs"), "ended-hook")
	if err := w.sup.SetWanted(sess.ID, store.SessionDone); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ownLoadout); !os.IsNotExist(err) {
		t.Fatalf("unwall must remove %s, stat err=%v", ownLoadout, err)
	}
	if _, err := os.Stat(ownKeep); err != nil {
		t.Fatalf("unwall must preserve unrelated file %s: %v", ownKeep, err)
	}
}

func TestAgyOppositeLoadoutSelfHealsWithoutPreviousSpec(t *testing.T) {
	// 1. Unwalled start self-heals a leftover .own/*.agy-loadout with no prior spec or garbled spec.
	walled := false
	w := newAgyWalledRig(t, &walled)
	sess, err := w.sup.Create(NewSession{Cwd: "/r/app", SDK: store.SDKAntigravity})
	if err != nil {
		t.Fatal(err)
	}
	ownLoadout := filepath.Join(w.paths.OwnDir(sess.ID), sess.ConversationID()+".agy-loadout")
	mustMkdirFile(t, filepath.Join(ownLoadout, ".agents", "ccmux-fence-hook.mjs"), "stale")
	if err := os.Remove(w.paths.SpecFile(sess.ID)); err != nil {
		t.Fatal(err)
	}
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()
	if _, err := os.Stat(ownLoadout); !os.IsNotExist(err) {
		t.Fatalf("unwalled start with no prior spec must prune %s, err=%v", ownLoadout, err)
	}

	// Same-side unwalled restart with garbled spec also self-heals.
	mustMkdirFile(t, filepath.Join(ownLoadout, ".agents", "ccmux-fence-hook.mjs"), "stale2")
	if err := os.WriteFile(w.paths.SpecFile(sess.ID), []byte("{garbled"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.units.set(w.paths.Unit(sess.ID), false)
	w.reconcile()
	if _, err := os.Stat(ownLoadout); !os.IsNotExist(err) {
		t.Fatalf("unwalled start with garbled spec must prune %s, err=%v", ownLoadout, err)
	}

	// 2. Walled start self-heals a leftover <State>/<conv>.agy-loadout with no prior spec.
	walled = true
	w2 := newAgyWalledRig(t, &walled)
	sess2, err := w2.sup.Create(NewSession{Cwd: "/r/app", SDK: store.SDKAntigravity})
	if err != nil {
		t.Fatal(err)
	}
	stateLoadout := filepath.Join(w2.paths.State, sess2.ConversationID()+".agy-loadout")
	mustMkdirFile(t, filepath.Join(stateLoadout, ".agents", "ccmux-fence-hook.mjs"), "stale-open")
	if err := os.Remove(w2.paths.SpecFile(sess2.ID)); err != nil {
		t.Fatal(err)
	}
	w2.units.set(w2.paths.Unit(sess2.ID), false)
	w2.reconcile()
	if _, err := os.Stat(stateLoadout); !os.IsNotExist(err) {
		t.Fatalf("walled start with no prior spec must prune %s, err=%v", stateLoadout, err)
	}
}

func TestNonAgyWallCrossingMovesTranscriptAndLeavesUnrelatedDirs(t *testing.T) {
	for _, sdk := range []string{store.SDKClaude, store.SDKOpenCode, store.SDKCodex} {
		t.Run(sdk, func(t *testing.T) {
			walled := false
			w := newAgyWalledRig(t, &walled)
			sess, err := w.sup.Create(NewSession{Cwd: "/r/app", SDK: sdk})
			if err != nil {
				t.Fatal(err)
			}
			openState := w.paths.StateFile(sess.ConversationID())
			walledState := w.paths.WalledStateFile(sess.ID)
			mustMkdirFile(t, openState, `{"delivered":["p1"]}`)
			mustMkdirFile(t, openState+".transcript.json", `{"entries":["t1"]}`)
			stateDir := filepath.Join(w.paths.State, sess.ConversationID()+".agy-loadout")
			mustMkdirFile(t, filepath.Join(stateDir, "keep"), "keep")

			// Unwalled -> Walled.
			walled = true
			w.units.set(w.paths.Unit(sess.ID), false)
			w.reconcile()
			if b, err := os.ReadFile(walledState); err != nil || string(b) != `{"delivered":["p1"]}` {
				t.Fatalf("walled state = (%q, %v)", b, err)
			}
			if b, err := os.ReadFile(walledState + ".transcript.json"); err != nil || string(b) != `{"entries":["t1"]}` {
				t.Fatalf("walled transcript cache = (%q, %v)", b, err)
			}
			if _, err := os.Stat(stateDir); err != nil {
				t.Fatalf("non-agy session must not touch %s: %v", stateDir, err)
			}

			// Walled -> Unwalled.
			ownDir := filepath.Join(w.paths.OwnDir(sess.ID), sess.ConversationID()+".agy-loadout")
			mustMkdirFile(t, filepath.Join(ownDir, "keep"), "keep")
			walled = false
			w.units.set(w.paths.Unit(sess.ID), false)
			w.reconcile()
			if b, err := os.ReadFile(openState); err != nil || string(b) != `{"delivered":["p1"]}` {
				t.Fatalf("open state = (%q, %v)", b, err)
			}
			if b, err := os.ReadFile(openState + ".transcript.json"); err != nil || string(b) != `{"entries":["t1"]}` {
				t.Fatalf("open transcript cache = (%q, %v)", b, err)
			}
			if _, err := os.Stat(ownDir); err != nil {
				t.Fatalf("non-agy session must not touch %s: %v", ownDir, err)
			}
		})
	}
}

func TestAgyWallCrossingRestartStopsBeforePruningLiveLoadout(t *testing.T) {
	walled := false
	w := newAgyWalledRig(t, &walled)
	sess, err := w.sup.Create(NewSession{Cwd: "/r/app", SDK: store.SDKAntigravity})
	if err != nil {
		t.Fatal(err)
	}
	stateLoadout := filepath.Join(w.paths.State, sess.ConversationID()+".agy-loadout")
	mustMkdirFile(t, filepath.Join(stateLoadout, ".agents", "ccmux-fence-hook.mjs"), "live-open-hook")

	// 1. Failing commitSpec (missing UnitDir) must NOT delete the live fence hook or stop the unit.
	walled = true
	savedUnitDir := w.sup.paths.UnitDir
	w.sup.paths.UnitDir = ""
	w.units.calls = nil
	if err := w.sup.Restart(sess.ID); err == nil {
		t.Fatal("expected Restart to fail when UnitDir is empty")
	}
	if _, err := os.Stat(stateLoadout); err != nil {
		t.Fatalf("failed commitSpec must keep live %s intact: %v", stateLoadout, err)
	}
	if w.units.count("stop "+w.paths.Unit(sess.ID)) != 0 {
		t.Fatalf("failed commitSpec must not stop running unit: %v", w.units.calls)
	}
	w.sup.paths.UnitDir = savedUnitDir

	// 2. Failing Stop must NOT delete the live fence hook.
	w.units.stopErr = errors.New("stop failed")
	if err := w.sup.Restart(sess.ID); err == nil || !strings.Contains(err.Error(), "stop failed") {
		t.Fatalf("expected stop error, got %v", err)
	}
	if _, err := os.Stat(stateLoadout); err != nil {
		t.Fatalf("failed Stop must keep live %s intact: %v", stateLoadout, err)
	}
	w.units.stopErr = nil

	// 3. Successful Unwalled -> Walled Restart must Stop while live hook still exists, then prune, then Start.
	var sawHookAtStop, hookGoneAtStart bool
	w.units.onStop = func(string) {
		_, err := os.Stat(stateLoadout)
		sawHookAtStop = err == nil
	}
	w.units.onStart = func(string) {
		_, err := os.Stat(stateLoadout)
		hookGoneAtStart = os.IsNotExist(err)
	}
	if err := w.sup.Restart(sess.ID); err != nil {
		t.Fatalf("Unwalled -> Walled Restart failed: %v", err)
	}
	if !sawHookAtStop {
		t.Fatal("live open .agy-loadout was deleted before Stop ran")
	}
	if !hookGoneAtStart {
		t.Fatal("stale open .agy-loadout still existed when walled Start ran")
	}

	// 4. Successful Walled -> Unwalled Restart follows the same Stop -> prune -> Start order.
	ownLoadout := filepath.Join(w.paths.OwnDir(sess.ID), sess.ConversationID()+".agy-loadout")
	mustMkdirFile(t, filepath.Join(ownLoadout, ".agents", "ccmux-fence-hook.mjs"), "live-walled-hook")
	walled = false
	sawHookAtStop, hookGoneAtStart = false, false
	w.units.onStop = func(string) {
		_, err := os.Stat(ownLoadout)
		sawHookAtStop = err == nil
	}
	w.units.onStart = func(string) {
		_, err := os.Stat(ownLoadout)
		hookGoneAtStart = os.IsNotExist(err)
	}
	if err := w.sup.Restart(sess.ID); err != nil {
		t.Fatalf("Walled -> Unwalled Restart failed: %v", err)
	}
	if !sawHookAtStop {
		t.Fatal("live walled .agy-loadout was deleted before Stop ran")
	}
	if !hookGoneAtStart {
		t.Fatal("stale walled .agy-loadout still existed when unwalled Start ran")
	}
}

func TestAgyLoadoutPruneErrorFailsStartAndNotesUnwall(t *testing.T) {
	walled := false
	w := newAgyWalledRig(t, &walled)
	sess, err := w.sup.Create(NewSession{Cwd: "/r/app", SDK: store.SDKAntigravity})
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt OwnDir into a regular file so os.ReadDir fails with ENOTDIR.
	ownDir := w.paths.OwnDir(sess.ID)
	if err := os.RemoveAll(ownDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownDir, []byte("not-a-dir"), 0o600); err != nil {
		t.Fatal(err)
	}

	w.units.calls = nil
	if err := w.sup.Restart(sess.ID); err == nil || !strings.Contains(err.Error(), "stale agy-loadout was not removed") {
		t.Fatalf("expected prune error on Restart, got %v", err)
	}
	if w.units.count("start "+w.paths.Unit(sess.ID)) != 0 || w.units.count("restart "+w.paths.Unit(sess.ID)) != 0 {
		t.Fatalf("must not start/restart unit after prune error: %v", w.units.calls)
	}

	// unwall records the prune failure on the session note rather than silently logging.
	w.sup.unwall(sess.ID)
	row, err := w.st.RunnerSession(sess.ID)
	if err != nil || row == nil {
		t.Fatalf("RunnerSession = (%v, %v)", row, err)
	}
	if !strings.Contains(row.Note, "stale agy-loadout was not removed") {
		t.Fatalf("unwall note = %q, want prune failure mention", row.Note)
	}
}
