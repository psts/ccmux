package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// A walled session. Its walls are a drop-in file for its own unit, written
// at every start from what the Sandbox setting says then (Config.Walls),
// and its spec says what its runner must find when it checks them
// (Spec.Walls, Exec). A session that runs open has neither, and a drop-in
// from an earlier start is removed.

// plan is the walls a session starts behind, with the runner's own
// folders added. Nil for a session that runs open.
//
// The two folders every session shares are not opened: the session sees
// its own part of each and nothing else (walls.Own). Of State that is its
// own folder (its state file, and the folders that stand in for what
// Claude Code shares between sessions), its images' folder, and to read,
// its spec, its brief and its loadout. Of Runtime it is the folder its
// socket is made in. The rest is other sessions': their specs carry the
// token each acts on the bus with, and their sockets take a prompt from
// whoever connects.
func (c Config) plan(sess store.RunnerSession, paths Paths) (*walls.Plan, error) {
	if c.Walls == nil {
		return nil, nil
	}
	plan, err := c.Walls(sess)
	if err != nil || plan == nil {
		return nil, err
	}
	id := sess.ID
	plan.Own = append(plan.Own,
		walls.Own{Dir: paths.State, Write: []string{paths.OwnDir(id), paths.MediaDir(id)}, Read: []string{paths.SpecFile(id), paths.BriefFile(id), paths.LoadoutFile(id)}},
		walls.Own{Dir: paths.Runtime, Write: []string{paths.SocketDir(id)}})
	plan.PrivateRoot = paths.OwnDir(id)
	return plan, nil
}

// applyWalls attaches either srtwrap (preferred when Config.SrtSpec returns a
// spec) or legacy systemd drop-in walls (Config.Walls) to sp.
func (c Config) applyWalls(sp *Spec, sess store.RunnerSession, paths Paths) error {
	srtSpec, err := c.srtSpec(sess, paths, *sp)
	if err != nil {
		return err
	}
	if c.SandboxMeta != nil {
		mode, sig, err := c.SandboxMeta(sess)
		if err != nil {
			return err
		}
		sp.SandboxMode = mode
		sp.SandboxSig = sig
	}
	if srtSpec != nil {
		return c.attachSrt(sp, sess, paths, srtSpec)
	}
	plan, err := c.plan(sess, paths)
	if err != nil || plan == nil {
		return err
	}
	sp.Plan = plan
	sp.Args = walledArgs(sp.Args, sess, paths, *plan)
	return nil
}

// SandboxApplied returns the sandbox mode and signature recorded in the
// session's last written spec, or ok=false when no spec exists yet.
func (s *Supervisor) SandboxApplied(sessionID string) (mode, sig string, ok bool) {
	sp, err := ReadSpec(s.paths.SpecFile(sessionID))
	if err != nil {
		return "", "", false
	}
	if sp.SandboxMode != "" {
		return sp.SandboxMode, sp.SandboxSig, true
	}
	if sp.Srt != nil || sp.Walls != nil {
		return string(walls.RepoModeStrict), "", true
	}
	return string(walls.RepoModeOff), "", true
}

func (c Config) srtSpec(sess store.RunnerSession, paths Paths, sp Spec) (*walls.SrtSpec, error) {
	if c.SrtSpec == nil {
		return nil, nil
	}
	spec, err := c.SrtSpec(sess, paths)
	if err != nil || spec == nil {
		return nil, err
	}
	id := sess.ID
	spec.AllowWrite = append(spec.AllowWrite, paths.OwnDir(id), paths.MediaDir(id), paths.SocketDir(id))
	if sp.Brief != "" {
		spec.AllowRead = append(spec.AllowRead, paths.BriefFile(id))
	}
	if sp.Loadout != nil {
		spec.AllowRead = append(spec.AllowRead, paths.LoadoutFile(id))
	}
	if spec.ControlSocket == "" {
		spec.ControlSocket = paths.ControlSocket(id)
	}
	if spec.DevMuxSocket == "" {
		spec.DevMuxSocket = paths.DevMuxSocket(id)
	}
	if spec.ViolationLog == "" {
		spec.ViolationLog = paths.ViolationsFile(id)
	}
	spec.AllowUnixSockets = append(spec.AllowUnixSockets, spec.DevMuxSocket)
	// Host-side control socket must never be reachable inside the sandbox.
	spec.DenyRead = append(spec.DenyRead, spec.ControlSocket)
	spec.Normalize()
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("session runner: invalid srt sandbox spec: %w", err)
	}
	return spec, nil
}

func (c Config) attachSrt(sp *Spec, sess store.RunnerSession, paths Paths, srtSpec *walls.SrtSpec) error {
	if c.SrtWrap == nil {
		return errors.New("session runner: srt sandbox requested without Config.SrtWrap")
	}
	script, node, err := c.SrtWrap()
	if err != nil {
		return fmt.Errorf("session runner: srt sandbox wrapper: %w", err)
	}
	sp.SrtSpec = srtSpec
	sp.Srt = &SrtExec{Node: node, Script: script, SpecFile: paths.SandboxFile(sess.ID)}
	sp.Runs = WithSrtMark(sp.Runs, c.SrtCode)
	if c.SrtEnv != nil {
		sp.Env = withEnv(sp.Env, c.SrtEnv(sess, paths))
	}
	// Disable inner shellBox (--shell-box-write / --sandbox 1) under srt so
	// harnesses do not attempt nested bubblewrap inside srt.
	sp.Args = walledPaths(sp.Args, sess, paths)
	return nil
}

// walledPaths redirects --state and --socket to the session's walled folders.
func walledPaths(args []string, sess store.RunnerSession, paths Paths) []string {
	out := append([]string(nil), args...)
	for i := 0; i+1 < len(out); i += 2 {
		switch out[i] {
		case "--state":
			out[i+1] = paths.WalledStateFile(sess.ID)
		case "--socket":
			out[i+1] = paths.WalledSocket(sess.ID)
		}
	}
	return out
}

// walledArgs are a walled session's flags: its runner keeps its state file
// in the session's own folder and listens in its own socket folder, and,
// when the plan asks for it, runs its shell commands in Claude Code's own
// sandbox, opened onto the same folders as the walls
// (claudeserve/shellbox.mjs).
func walledArgs(args []string, sess store.RunnerSession, paths Paths, plan walls.Plan) []string {
	out := walledPaths(args, sess, paths)
	if !plan.ShellBox {
		return out
	}
	if sess.SDKName() == store.SDKAntigravity {
		return append(out, "--sandbox", "1")
	}
	for _, dir := range plan.Open() {
		out = append(out, "--shell-box-write", dir)
	}
	return out
}

// stateArg is the state file a spec's runner keeps, "" for none.
func stateArg(sp Spec) string {
	for i := 0; i+1 < len(sp.Args); i += 2 {
		if sp.Args[i] == "--state" {
			return sp.Args[i+1]
		}
	}
	return ""
}

// wall makes a session's unit what its new spec says: behind sp.Plan's
// walls, or open. It runs before the spec is written, so the spec on disk
// is still the last start's.
//
// The state file follows the session across its walls: the last start's
// spec says where the runner kept it, and when the session is walled now
// and was not (or the other way round) it is moved to where the new runner
// keeps it (moveState). What it holds is which prompts reached Claude;
// left behind, the newest ones would be sent again.
func (s *Supervisor) wall(sess store.RunnerSession, sp *Spec) error {
	if sp.Srt != nil {
		return s.wallSrt(sess, sp)
	}
	if err := writeSandboxFile(s.paths.SandboxFile(sess.ID), nil); err != nil {
		return fmt.Errorf("session runner: old sandbox spec was not removed: %w", err)
	}
	for _, path := range []string{s.paths.ControlSocket(sess.ID), s.paths.DevMuxSocket(sess.ID)} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("session runner: old sandbox socket was not removed: %w", err)
		}
	}
	text, err := s.wallText(sess, sp)
	if err != nil {
		return err
	}
	if err := s.moveState(sess, *sp); err != nil {
		return err
	}
	if sp.Plan == nil {
		// It starts open: its socket is beside the others' again.
		s.dropSocketDir(sess.ID)
	}
	return s.setDropIn(sess.ID, text, sp.Plan != nil)
}

// srtTmpDropIn gives each srt-walled systemd unit its own private /tmp so
// host sockets in /tmp (such as /tmp/tmux-<uid>/ccmux) are never visible
// inside bwrap even when AllowAllUnixSockets is enabled on Linux.
const srtTmpDropIn = "[Service]\nPrivateTmp=yes\n"

func (s *Supervisor) wallSrt(sess store.RunnerSession, sp *Spec) error {
	if sp.SrtSpec == nil {
		return errors.New("session runner: srt launcher set with no sandbox spec")
	}
	if err := s.ensureWalledDirs(sess.ID); err != nil {
		return err
	}
	if err := writeSandboxFile(s.paths.SandboxFile(sess.ID), sp.SrtSpec); err != nil {
		return fmt.Errorf("session runner: its sandbox spec was not written: %w", err)
	}
	if err := s.moveState(sess, *sp); err != nil {
		return err
	}
	// Isolate /tmp via a minimal PrivateTmp=yes drop-in while leaving all
	// other filesystem and network walls to srtwrap (caps stay in the unit
	// template).
	return s.setDropIn(sess.ID, srtTmpDropIn, true)
}

func (s *Supervisor) ensureWalledDirs(sessionID string) error {
	for _, dir := range []string{s.paths.OwnDir(sessionID), s.paths.MediaDir(sessionID), s.paths.SocketDir(sessionID)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("session runner: a folder of its walls: %w", err)
		}
	}
	return nil
}

func (s *Supervisor) setDropIn(sessionID, text string, required bool) error {
	if s.paths.UnitDir == "" {
		if required {
			return errors.New("session runner: it is to be walled, and this daemon was given no folder for its walls")
		}
		return nil
	}
	changed, err := walls.SetDropIn(s.paths.UnitDir, s.paths.Unit(sessionID), text)
	if err != nil {
		return fmt.Errorf("session runner: its walls were not written: %w", err)
	}
	if !changed {
		return nil
	}
	// systemd reads a unit's files when it loads it, and a unit that ran
	// before is loaded: without this the start is on the old walls.
	if err := s.units.Reload(); err != nil {
		return fmt.Errorf("session runner: its walls were written and systemd did not read them: %w", err)
	}
	return nil
}

// writeSandboxFile writes a session's srt sandbox spec atomically with mode
// 0600, or removes it when spec is nil.
func writeSandboxFile(path string, spec *walls.SrtSpec) error {
	if spec == nil {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	b, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// wallText is the drop-in text of a session's plan, "" for one that runs
// open. For a walled one it makes the runner's own folders (systemd wants
// every folder the walls open to be there) and writes into sp what the
// runner must find when it checks.
func (s *Supervisor) wallText(sess store.RunnerSession, sp *Spec) (string, error) {
	if sp.Plan == nil {
		return "", nil
	}
	if err := s.ensureWalledDirs(sess.ID); err != nil {
		return "", err
	}
	if err := sp.Plan.MakePrivate(); err != nil {
		return "", fmt.Errorf("session runner: %w", err)
	}
	if err := sp.Plan.Validate(); err != nil {
		return "", fmt.Errorf("session runner: it cannot be walled: %w", err)
	}
	ns, err := walls.MountNS()
	if err != nil {
		return "", fmt.Errorf("session runner: the daemon's mount namespace was not read: %w", err)
	}
	sp.Walls = sp.Plan.Expect(ns)
	return sp.Plan.DropIn(), nil
}

// moveState moves the state file from where the last start's runner kept
// it to where the new spec's runner will, when the session crossed its
// walls between the two starts, and only then. A role agent that wakes in
// a fresh conversation changes its state file too (it is named after the
// conversation), and that one must start empty: carried across, the old
// file would tell the new conversation to carry on with a turn the old one
// was stopped in.
//
// A last spec or a state file that cannot be read is logged and the start
// goes on: the spec is rewritten right after this, and a start blocked on
// an old file nobody reads would be blocked for good.
func (s *Supervisor) moveState(sess store.RunnerSession, sp Spec) error {
	last, err := ReadSpec(s.paths.SpecFile(sess.ID))
	if errors.Is(err, os.ErrNotExist) {
		return nil // a first start
	}
	if err != nil {
		s.note(sess.ID, "its last spec was not read, so its state file stays where it was: "+err.Error())
		return nil
	}
	from, to := stateArg(last), stateArg(sp)
	walled := s.paths.WalledStateFile(sess.ID)
	if from == "" || to == "" || (from == walled) == (to == walled) {
		return nil // the same side of the walls
	}
	if _, err := os.Stat(from); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.note(sess.ID, "its state file was not read, so it stays where it was: "+err.Error())
		}
		return nil
	}
	if err := os.Rename(from, to); err != nil {
		return fmt.Errorf("session runner: its state file did not follow it to %s: %w", to, err)
	}
	return nil
}

// dropSocketDir removes a session's own socket folder, so that its socket
// reads as the open one again (Paths.Socket).
func (s *Supervisor) dropSocketDir(sessionID string) {
	if err := os.RemoveAll(s.paths.SocketDir(sessionID)); err != nil {
		s.note(sessionID, "its own socket folder was not removed: "+err.Error())
	}
}

// unwall removes an ended session's sandbox spec, violation log, control
// socket, dev-mux socket, drop-in file, and socket folder.
func (s *Supervisor) unwall(sessionID string) {
	if err := writeSandboxFile(s.paths.SandboxFile(sessionID), nil); err != nil {
		s.note(sessionID, "its sandbox spec was not removed: "+err.Error())
	}
	for _, path := range []string{s.paths.ViolationsFile(sessionID), s.paths.ControlSocket(sessionID), s.paths.DevMuxSocket(sessionID)} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			s.note(sessionID, "its sandbox file was not removed: "+err.Error())
		}
	}
	s.dropSocketDir(sessionID)
	s.notifySandboxChanged(sessionID)
	if s.paths.UnitDir == "" {
		return
	}
	if _, err := walls.SetDropIn(s.paths.UnitDir, s.paths.Unit(sessionID), ""); err != nil {
		s.note(sessionID, "its walls file was not removed: "+err.Error())
	}
}

// WorkspaceDevMuxSockets returns the dev-mux.sock paths of active srt-walled
// interactive sessions belonging to wsID, ordered with the workspace's lead
// session first, then co-workers, then other threads. Strict role sessions
// (task builders/helpers) and role agents are excluded.
func (s *Supervisor) WorkspaceDevMuxSockets(wsID string) []string {
	if wsID == "" {
		return nil
	}
	rows, err := s.st.RunnerSessions()
	if err != nil {
		return nil
	}
	var matched []store.RunnerSession
	for _, sess := range rows {
		if !isWorkspaceDevMuxSession(sess, wsID, s.paths) {
			continue
		}
		matched = append(matched, sess)
	}
	sort.Slice(matched, func(i, j int) bool {
		ri, rj := devMuxSessionRank(matched[i].Kind), devMuxSessionRank(matched[j].Kind)
		if ri != rj {
			return ri < rj
		}
		return matched[i].CreatedAt < matched[j].CreatedAt
	})
	out := make([]string, 0, len(matched))
	for _, sess := range matched {
		out = append(out, s.paths.DevMuxSocket(sess.ID))
	}
	return out
}

func isWorkspaceDevMuxSession(sess store.RunnerSession, wsID string, paths Paths) bool {
	if sess.WorkspaceID != wsID || sess.Wanted != store.SessionRunning {
		return false
	}
	if sess.Role != "" || sess.Kind == store.SessionAgent {
		return false
	}
	_, err := os.Stat(paths.SandboxFile(sess.ID))
	return err == nil
}

func devMuxSessionRank(kind string) int {
	switch kind {
	case store.SessionLead:
		return 0
	case store.SessionCoworker:
		return 1
	default:
		return 2
	}
}

// refusedNote is the note of a session whose runner refused to run open.
func refusedNote(unit string) string {
	return "put to sleep: the sandbox is on, and its walls were not up when it started, so it did not run (journalctl --user -u " + unit + " says what it found). " + walls.Fix
}
