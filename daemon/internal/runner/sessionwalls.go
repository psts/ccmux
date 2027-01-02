package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/walls"
)

// A walled session runs behind srtwrap (Config.SrtSpec) with a minimal
// PrivateTmp=yes systemd drop-in while keeping resource caps in the unit
// template. A session that runs open has neither, and any drop-in or sandbox
// spec from an earlier start is removed.

// applyWalls attaches srtwrap (when Config.SrtSpec returns a spec) and records
// effective sandbox metadata on sp. With both known, a session of the middle
// level is given its browser (browser.go).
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
		if err := c.attachSrt(sp, sess, paths, srtSpec); err != nil {
			return err
		}
	}
	return c.addBrowser(sp, sess, paths)
}

// SandboxApplied returns the sandbox mode and signature recorded in the
// session's last written spec. haveSpec is false with err == nil only when no
// spec file exists yet; corrupt or unreadable spec files return an error so
// callers never guess sandbox state.
func (s *Supervisor) SandboxApplied(sessionID string) (mode, sig string, haveSpec bool, err error) {
	sp, err := ReadSpec(s.paths.SpecFile(sessionID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	if sp.SandboxMode != "" {
		return sp.SandboxMode, sp.SandboxSig, true, nil
	}
	if sp.Srt != nil {
		return string(walls.RepoModeStrict), "", true, nil
	}
	return string(walls.RepoModeOff), "", true, nil
}

func (c Config) srtSpec(sess store.RunnerSession, paths Paths, sp Spec) (*walls.SrtSpec, error) {
	if c.SrtSpec == nil {
		return nil, nil
	}
	spec, err := c.SrtSpec(sess, paths)
	if err != nil || spec == nil {
		return nil, err
	}
	return finalizeSrtSpec(spec, paths, sess.ID, sp)
}

// applyAgentWalls wraps a walled non-Claude role agent in srt via
// Config.AgentSrtSpec, failing closed if srt is unconfigured or unavailable.
func (c Config) applyAgentWalls(sp *Spec, sess store.RunnerSession, paths Paths, writeRoots []string) error {
	if c.AgentSrtSpec == nil {
		return fmt.Errorf("session runner: agent %s has walls enabled, but srt sandbox is not available on this daemon", sessionLabel(sess))
	}
	raw, err := c.AgentSrtSpec(sess, paths, writeRoots)
	if err != nil {
		return err
	}
	if raw == nil {
		return fmt.Errorf("session runner: agent %s has walls enabled, but no srt sandbox spec was built", sessionLabel(sess))
	}
	spec, err := finalizeSrtSpec(raw, paths, sess.ID, *sp)
	if err != nil {
		return err
	}
	sp.SandboxMode = string(walls.RepoModeStrict)
	return c.attachSrt(sp, sess, paths, spec)
}

func finalizeSrtSpec(spec *walls.SrtSpec, paths Paths, id string, sp Spec) (*walls.SrtSpec, error) {
	if err := openOwnDirs(spec, paths, id); err != nil {
		return nil, err
	}
	if sp.Brief != "" {
		spec.AllowRead = append(spec.AllowRead, paths.BriefFile(id))
	}
	if sp.Loadout != nil {
		spec.AllowRead = append(spec.AllowRead, paths.LoadoutFile(id))
	}
	fillSrtPaths(spec, paths, id)
	spec.AllowUnixSockets = append(spec.AllowUnixSockets, spec.DevMuxSocket)
	// Host-side control socket must never be reachable inside the sandbox.
	spec.DenyRead = append(spec.DenyRead, spec.ControlSocket)
	spec.Normalize()
	if err := spec.Validate(); err != nil {
		return nil, fmt.Errorf("session runner: invalid srt sandbox spec: %w", err)
	}
	return spec, nil
}

// fillSrtPaths names the session's own sockets and block log where its spec
// left them out.
func fillSrtPaths(spec *walls.SrtSpec, paths Paths, id string) {
	if spec.ControlSocket == "" {
		spec.ControlSocket = paths.ControlSocket(id)
	}
	if spec.DevMuxSocket == "" {
		spec.DevMuxSocket = paths.DevMuxSocket(id)
	}
	if spec.ViolationLog == "" {
		spec.ViolationLog = paths.ViolationsFile(id)
	}
}

// openOwnDirs opens the session's own folders in its spec. It names them and
// does not make them: wallSrt does, once the whole spec is built. A socket
// folder left by a start that failed would have the daemon look for a
// session that still runs open behind walls (Paths.Socket). The two folders
// they are all in are made, for a daemon's first session ever.
func openOwnDirs(spec *walls.SrtSpec, paths Paths, id string) error {
	for _, dir := range []string{paths.State, paths.Runtime} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("session runner: a folder of its walls: %w", err)
		}
	}
	return spec.OpenDaemonDirs(paths.OwnDir(id), paths.MediaDir(id), paths.SocketDir(id))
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

// stateArg is the state file a spec's runner keeps, "" for none.
func stateArg(sp Spec) string {
	for i := 0; i+1 < len(sp.Args); i += 2 {
		if sp.Args[i] == "--state" {
			return sp.Args[i+1]
		}
	}
	return ""
}

// wall makes a session's unit what its new spec says: behind srtwrap (with a
// minimal PrivateTmp=yes drop-in), or open. It runs before the spec is
// written, so the spec on disk is still the last start's.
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
	if err := s.moveState(sess, *sp); err != nil {
		return err
	}
	// It starts open: its socket is beside the others' again.
	s.dropSocketDir(sess.ID)
	return s.setDropIn(sess.ID, "", false)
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
	// template). When sshOptIn="agent" forwards a host SSH_AUTH_SOCK under
	// /tmp, bind-mount only that single socket into the unit's private /tmp.
	return s.setDropIn(sess.ID, srtDropInText(sp.SrtSpec), true)
}

func srtDropInText(spec *walls.SrtSpec) string {
	if spec == nil || !spec.AllowSSHAgent || len(spec.SSHAgentSockets) == 0 {
		return srtTmpDropIn
	}
	var b strings.Builder
	b.WriteString(srtTmpDropIn)
	for _, sock := range spec.SSHAgentSockets {
		clean := filepath.Clean(sock)
		if !isSafeTmpBindPath(clean) {
			continue
		}
		fmt.Fprintf(&b, "BindReadOnlyPaths=%s\n", clean)
	}
	return b.String()
}

func isSafeTmpBindPath(clean string) bool {
	if !strings.HasPrefix(clean, "/tmp/") {
		return false
	}
	for _, r := range clean {
		if r <= 0x20 || r == 0x7f || r == ':' || r == '"' || r == '\\' || r == '\'' || r == '%' {
			return false
		}
	}
	return true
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
	if _, err := os.Stat(from); err == nil {
		if err := os.Rename(from, to); err != nil {
			return fmt.Errorf("session runner: its state file did not follow it to %s: %w", to, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		s.note(sess.ID, "its state file was not read, so it stays where it was: "+err.Error())
	}
	s.moveTranscriptCache(sess.ID, from+".transcript.json", to+".transcript.json")
	return nil
}

func (s *Supervisor) moveTranscriptCache(sessionID, from, to string) {
	if _, err := os.Stat(from); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.note(sessionID, "its transcript cache was not read, so it stays where it was: "+err.Error())
		}
		return
	}
	if err := os.Rename(from, to); err != nil {
		s.note(sessionID, "its transcript cache did not follow it to "+to+": "+err.Error())
	}
}

// oppositeAgyLoadouts lists stale .agy-loadout directories on the opposite
// side of the sandbox walls for an Antigravity session. Antigravity remembers
// prior --add-dir workspaces per conversation, so a leftover fence hook from
// the other side of the walls would run against a dead FenceServer port and
// fail-closed deny every tool call. Callers prune them only after the old
// unit is stopped so a running process never loses its live PreToolUse hook.
func (s *Supervisor) oppositeAgyLoadouts(sess store.RunnerSession, sp Spec) ([]string, error) {
	if s.paths.State == "" || stateArg(sp) == "" {
		return nil, nil
	}
	if store.NormalizeSDK(sp.SDK) != store.SDKAntigravity && sess.SDKName() != store.SDKAntigravity {
		return nil, nil
	}
	if stateArg(sp) == s.paths.WalledStateFile(sess.ID) {
		return s.stateAgyLoadouts(sess)
	}
	return s.ownAgyLoadouts(sess.ID)
}

func (s *Supervisor) ownAgyLoadouts(sessionID string) ([]string, error) {
	if s.paths.State == "" {
		return nil, nil
	}
	ownDir := s.paths.OwnDir(sessionID)
	entries, err := os.ReadDir(ownDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read own dir %s for agy-loadout cleanup: %w", ownDir, err)
	}
	var dirs []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".agy-loadout") {
			dirs = append(dirs, filepath.Join(ownDir, entry.Name()))
		}
	}
	return dirs, nil
}

func (s *Supervisor) stateAgyLoadouts(sess store.RunnerSession) ([]string, error) {
	ids := sessionConvIDs(sess)
	var dirs []string
	for _, id := range ids {
		dir := filepath.Join(s.paths.State, id+".agy-loadout")
		if _, err := os.Lstat(dir); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("stat stale agy-loadout %s: %w", dir, err)
		}
		dirs = append(dirs, dir)
	}
	return dirs, nil
}

func sessionConvIDs(sess store.RunnerSession) []string {
	ids := make([]string, 0, 1+len(sess.Left))
	add := func(id string) {
		if id != "" && filepath.Base(id) == id && id != "." && id != ".." {
			ids = append(ids, id)
		}
	}
	add(sess.ConversationID())
	for _, left := range sess.Left {
		add(left.ID)
	}
	return ids
}

func removeAgyLoadoutDirs(dirs []string) error {
	var errs []error
	for _, dir := range dirs {
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, fmt.Errorf("remove stale agy-loadout %s: %w", dir, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Supervisor) pruneOwnAgyLoadouts(sessionID string) error {
	dirs, err := s.ownAgyLoadouts(sessionID)
	if err != nil {
		return err
	}
	return removeAgyLoadoutDirs(dirs)
}

func (s *Supervisor) pruneOppositeAgyLoadout(sess store.RunnerSession, sp Spec) error {
	dirs, err := s.oppositeAgyLoadouts(sess, sp)
	if err != nil {
		return fmt.Errorf("session runner: stale agy-loadout was not removed: %w", err)
	}
	if err := removeAgyLoadoutDirs(dirs); err != nil {
		return fmt.Errorf("session runner: stale agy-loadout was not removed: %w", err)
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
	if err := s.pruneOwnAgyLoadouts(sessionID); err != nil {
		s.note(sessionID, "its stale agy-loadout was not removed: "+err.Error())
	}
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
		log.Printf("runner: dev-mux sockets for workspace %s not read: %v", wsID, err)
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

// DevMux is where a session's sandbox takes connections for its own
// loopback (its dev-mux.sock), and whether it runs behind walls at all: a
// walled session is one whose sandbox spec this supervisor wrote at its
// last start, and an open one has none. An error is "could not tell", which
// is neither.
func (s *Supervisor) DevMux(sessionID string) (socket string, walled bool, err error) {
	_, err = os.Stat(s.paths.SandboxFile(sessionID))
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return s.paths.DevMuxSocket(sessionID), true, nil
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
