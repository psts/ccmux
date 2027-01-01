package devserver

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultPrefix names the systemd template every repo's dev server runs
// under, one instance per repo: ccmux-dev@<repo id>.service.
const DefaultPrefix = "ccmux-dev"

// Paths is where the dev servers' files and units are.
type Paths struct {
	Prefix string // the unit template's name before "@"
	// State holds one folder per repo: its spec and its log.
	State string
	// UnitDir is the user's systemd folder.
	UnitDir string
	// Off says why this daemon runs no dev servers, when it runs none.
	Off string
}

func (p Paths) Template() string      { return p.Prefix + "@.service" }
func (p Paths) Unit(id string) string { return p.Prefix + "@" + id + ".service" }
func (p Paths) Dir(id string) string  { return filepath.Join(p.State, id) }
func (p Paths) Spec(id string) string { return filepath.Join(p.Dir(id), "spec.json") }
func (p Paths) Log(id string) string  { return filepath.Join(p.Dir(id), "log") }

// ownerMark is the line of the template that says whose it is: the folder
// its servers' files live in. A daemon that finds another folder there
// leaves the template alone (see jobs.ownerMark).
const ownerMark = "# ccmux-dev-state="

// templateText is the unit template. Each instance runs the server whose
// folder is named after it, through the daemon binary's dev-exec verb.
//
// Type=exec: a start of a running unit does nothing, so a repo never has
// two. No Restart=: a server that crashed reads failed until somebody
// starts it again. No RuntimeMaxSec: a dev server runs for days.
// KillMode=control-group stops everything the command started. Nothing
// enables the instances: after a reboot the daemon starts the ones its
// records say should run. The unit is started by systemd, so it has the
// user manager's environment and nothing of the daemon's.
func templateText(execPath string, p Paths, caps string) string {
	return fmt.Sprintf(`%s%s
[Unit]
Description=ccmux dev server %%i

[Service]
Type=exec
ExecStart=%s dev-exec %s/%%i/spec.json
KillMode=control-group
TimeoutStopSec=15
%sStandardInput=null
`, ownerMark, p.State, unitWord(execPath), unitWord(p.State), caps)
}

// unitWord quotes a path for a unit file's command line.
func unitWord(s string) string {
	if !strings.ContainsAny(s, " \t\"'\\%$") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`)
	return `"` + r.Replace(s) + `"`
}

// Units is what the service asks of systemd.
type Units interface {
	Start(unit string) error
	// Stop stops the unit and returns when it has stopped.
	Stop(unit string) error
	State(unit string) (UnitState, error)
	ResetFailed(unit string) error
	Reload() error
}

// UnitState is what systemd says of a unit: ActiveState, Result (its word
// for how the unit last ended), the main process's exit status, and when
// the current run began.
type UnitState struct {
	Active, Result string
	ExitStatus     int
	Since          time.Time
}

// Dead reports whether systemd says, in so many words, that the unit is
// not running and not about to: inactive or failed. Everything else is
// not dead.
func (s UnitState) Dead() bool { return s.Active == "inactive" || s.Active == "failed" }

func (s UnitState) running() bool {
	return s.Active == "active" || s.Active == "activating" || s.Active == "reloading"
}

// ensureTemplate writes the unit template and reloads systemd, only when
// the file is missing or differs. A template that names another daemon's
// folder is left alone, with an error that says whose it is.
func (s *Service) ensureTemplate() error {
	p := s.paths
	want := []byte(templateText(s.exe, p, s.caps()))
	path := filepath.Join(p.UnitDir, p.Template())
	have, err := os.ReadFile(path)
	if err == nil && bytes.Equal(have, want) {
		return nil
	}
	if err == nil {
		if other := ownerOf(have); filepath.Clean(other) != filepath.Clean(p.State) {
			return fmt.Errorf("the unit template %s belongs to another daemon (its dev servers live in %s): pass -dev-unit-prefix to give this one its own, or if that template is a leftover, remove %s and restart ccmuxd", p.Template(), other, path)
		}
	}
	if err := os.MkdirAll(p.UnitDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, want, 0o644); err != nil {
		return err
	}
	if err := s.units.Reload(); err != nil {
		// systemd still runs the old text. Take the new one away again, so
		// the next call finds a difference and reloads, and does not take
		// the file for proof that systemd has read it.
		_ = os.Remove(path)
		return fmt.Errorf("systemd did not reload the unit template %s: %w", p.Template(), err)
	}
	return nil
}

// Ensure writes the template at daemon start, so a changed cap reaches the
// running servers with the reload. A daemon that runs none does nothing.
func (s *Service) Ensure() error {
	if s.units == nil {
		return nil
	}
	return s.ensureTemplate()
}

// ownerOf is the folder a template's text names, "(none named)" for a
// file without the mark.
func ownerOf(text []byte) string {
	for _, line := range strings.Split(string(text), "\n") {
		if owner, ok := strings.CutPrefix(line, ownerMark); ok {
			return strings.TrimSpace(owner)
		}
	}
	return "(none named)"
}

// Systemctl is Units through `systemctl --user`.
type Systemctl struct{}

func (Systemctl) run(args ...string) error {
	out, err := exec.Command("systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (s Systemctl) Start(unit string) error       { return s.run("start", unit) }
func (s Systemctl) Stop(unit string) error        { return s.run("stop", unit) }
func (s Systemctl) ResetFailed(unit string) error { return s.run("reset-failed", unit) }
func (s Systemctl) Reload() error                 { return s.run("daemon-reload") }

// State asks systemd for the unit's state. A systemctl that fails, or that
// answers without the state, is an error and never a state: "I could not
// ask" must not read as "it is stopped".
func (Systemctl) State(unit string) (UnitState, error) {
	out, err := exec.Command("systemctl", "--user", "show", "--timestamp=unix",
		"-p", "ActiveState", "-p", "Result", "-p", "ExecMainStatus", "-p", "ActiveEnterTimestamp", unit).Output()
	if err != nil {
		return UnitState{}, fmt.Errorf("systemctl show %s: %w", unit, err)
	}
	st := parseUnitState(string(out))
	if st.Active == "" {
		return UnitState{}, fmt.Errorf("systemctl show %s: no ActiveState in its answer", unit)
	}
	return st, nil
}

func parseUnitState(out string) UnitState {
	var st UnitState
	for _, line := range strings.Split(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "ActiveState":
			st.Active = value
		case "Result":
			st.Result = value
		case "ExecMainStatus":
			st.ExitStatus, _ = strconv.Atoi(value)
		case "ActiveEnterTimestamp":
			if secs, err := strconv.ParseInt(strings.TrimPrefix(value, "@"), 10, 64); err == nil && secs > 0 {
				st.Since = time.Unix(secs, 0)
			}
		}
	}
	return st
}

// bootID names this boot of the machine; "" where it cannot be read, which
// then never reads as "another boot".
func bootID() string {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
