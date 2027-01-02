package devserver

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

// startGrace is how long a unit that runs with no port seen reads
// "starting". After it the unit reads running, with no port: a server
// whose port ccmux cannot see is still a running server.
const startGrace = 90 * time.Second

// portSettle is how long after a unit's start the ports filed under it may
// still be its last run's: the listener scan reads them every two seconds.
// Until then the unit reads starting, whatever ports are listed.
const portSettle = 3 * time.Second

// tailLines is how much of the log a failed server's state carries.
const tailLines = 15

// Status reads a repo's dev server now: the unit from systemd, the ports
// from the host, the record from the daemon's own store.
func (s *Service) Status(id string) (Status, error) {
	repo, err := s.repo(id)
	if err != nil {
		return Status{}, err
	}
	return s.status(repo, true), nil
}

// status never fails: what could not be read is in Why, and a unit that
// could not be read is Unknown. held says to look who else holds the
// repo's ports when its own unit is dead, which the watch's passes skip:
// it can mean a connection to every session of the repo.
func (s *Service) status(repo Repo, held bool) (st Status) {
	st = Status{State: Stopped}
	var cmdErr error
	st.Command, st.Source, cmdErr = s.host.Command(repo.ID)
	rec, recErr := s.store.Load(repo.ID)
	st.Wanted, st.Last = rec.Wanted, rec.Last
	defer func() {
		// The last word: a record that could not be read is never "off".
		if recErr != nil {
			st.unread, st.Why = true, "whether it should run, and who changed it last, could not be read: "+recErr.Error()
		}
	}()
	if s.units == nil {
		st.Why = "this daemon runs no dev servers: " + s.paths.Off
		return st
	}
	unit, err := s.units.State(s.paths.Unit(repo.ID))
	if err != nil {
		st.State, st.Why = Unknown, "systemd did not say whether it runs: "+err.Error()
		return st
	}
	if unit.Dead() {
		s.deadStatus(repo, unit, held, &st)
		if cmdErr != nil {
			st.Why = "its dev command could not be read: " + cmdErr.Error()
		}
		return st
	}
	s.liveStatus(repo, unit, &st)
	return st
}

// liveStatus fills in a unit that runs, or is on its way up or down.
func (s *Service) liveStatus(repo Repo, unit UnitState, st *Status) {
	spec, err := loadSpec(s.paths.Spec(repo.ID))
	st.Walls = spec.Walls
	if err != nil {
		// A unit that runs has a spec. One that cannot be read (garbled, or
		// of another format after a deploy) leaves it unknown whether the
		// server runs behind walls, which is never "open": it is listed as
		// it runs, with its walls marked unknown, so its routes are still
		// tried through its sandbox first.
		st.Walls = WallsUnknown
		st.Why = "Its spec could not be read, so whether it runs behind walls is not known: " + err.Error()
		s.logOnce(repo, "it runs, and its spec could not be read: "+err.Error())
	}
	if !unit.Since.IsZero() {
		st.Since = unit.Since.UnixMilli()
	}
	st.Ports = s.ownPorts(repo.ID, st.Walls)
	st.State = stateOf(unit, st.Ports, s.now())
	_, sig, modeErr := s.host.Mode(repo)
	switch {
	case err != nil: // its spec was not read: Why says so already
	case modeErr != nil:
		st.Why = "The repo's sandbox setting could not be read, so whether this server must run behind walls is not known: " + modeErr.Error()
	case sig != spec.WallsSig:
		st.Stale = true
	}
}

// ownPorts is the ports a running unit holds, seen the way its walls call
// for. With its walls unknown it is asked both ways: an open server's ports
// are in the listener scan and a walled one's behind its sandbox, and which
// of the two it is could not be read.
func (s *Service) ownPorts(id, walls string) []int {
	if walls != WallsUnknown {
		return s.host.Own(id, walls != "")
	}
	if ports := s.host.Own(id, true); len(ports) > 0 {
		return ports
	}
	return s.host.Own(id, false)
}

// deadStatus fills in a unit that does not run: how it ended, who holds
// its ports instead, and what stands in the way of a start. What could not
// be read is said in Why.
func (s *Service) deadStatus(repo Repo, unit UnitState, full bool, st *Status) {
	if unit.Active == "failed" {
		st.State, st.Result, st.ExitCode = Failed, unit.Result, unit.ExitStatus
		st.Tail, _ = tail(s.paths.Log(repo.ID), tailLines)
	}
	if !full {
		return
	}
	held, err := s.host.Held(repo.ID)
	if err != nil {
		// The unit is off, which systemd says. Whether a session serves the
		// port by hand is not known, and that is said, not passed over.
		st.Why = "Its own unit is not running. Whether one of the repo's sessions runs a dev server by hand could not be read: " + err.Error()
		return
	}
	if held != nil {
		st.Held = held
		if held.By == Session {
			st.State = External
		}
	}
	switch {
	case st.Command == "":
		st.Why = "No dev command: none is saved and none was found in the repo's files."
	case st.Held != nil:
	default:
		if _, _, err := s.host.Mode(repo); err != nil {
			st.Why = err.Error()
		}
	}
}

// stateOf is the state of a unit that is not dead.
func stateOf(unit UnitState, ports []int, now time.Time) string {
	switch {
	case unit.Active == "deactivating":
		return Stopping
	case unit.Active == "activating" || unit.Active == "reloading":
		return Starting
	case !unit.Since.IsZero() && now.Sub(unit.Since) < portSettle:
		return Starting
	case len(ports) > 0:
		return Running
	case !unit.Since.IsZero() && now.Sub(unit.Since) < startGrace:
		return Starting
	}
	return Running
}

// listed is the part of a state the lists carry for every repo: enough for
// a dot and a menu entry. Nil for a repo whose server is off and meant to
// be: the watch then stops asking systemd about it. A server a session
// runs by hand reads stopped here, since only a full read finds it.
func listed(st Status) *Status {
	state := st.State
	if state == External {
		state = Stopped
	}
	if state == Stopped && !st.Wanted {
		return nil
	}
	return &Status{State: state, Ports: st.Ports, Wanted: st.Wanted, Last: st.Last, ExitCode: st.ExitCode, Walls: st.Walls, Stale: st.Stale}
}

// publish reads a repo's state and hands it to the lists when it differs
// from what they were last given.
func (s *Service) publish(repo Repo, held bool) Status {
	st := s.status(repo, held)
	if st.unread {
		return st // the lists keep what they have: nothing is built from a failed read
	}
	short := listed(st)
	sig, _ := json.Marshal(short)
	s.mu.Lock()
	changed := s.seen[repo.ID] != string(sig)
	s.seen[repo.ID] = string(sig)
	s.mu.Unlock()
	if changed {
		s.host.Changed(repo.ID, short)
	}
	return st
}

// Log is the end of a repo's dev server log, at most lines lines.
func (s *Service) Log(id string, lines int) ([]string, error) {
	repo, err := s.repo(id)
	if err != nil {
		return nil, err
	}
	if lines <= 0 || lines > 1000 {
		lines = 200
	}
	out, err := tail(s.paths.Log(repo.ID), lines)
	if os.IsNotExist(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s's dev server log could not be read: %w", repo.Name, err)
	}
	return out, nil
}

// tailBytes is how far back from the end of a log a tail reads.
const tailBytes = 256 << 10

// ansi matches the colour and cursor codes a server prints for a terminal.
var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07|\x1b[@-Z\\-_]`)

// tail reads the last lines of a log, without its terminal codes.
func tail(path string, lines int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	from := info.Size() - tailBytes
	if from < 0 {
		from = 0
	}
	data, err := io.ReadAll(io.NewSectionReader(f, from, info.Size()-from))
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(ansi.ReplaceAllString(string(data), ""), "\r", "")
	all := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if from > 0 && len(all) > 1 {
		all = all[1:] // the first line is cut somewhere in its middle
	}
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	if len(all) == 1 && all[0] == "" {
		return []string{}, nil
	}
	return all, nil
}
