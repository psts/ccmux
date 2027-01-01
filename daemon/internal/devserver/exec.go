package devserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Version is the format of a spec. A dev-exec that reads another one says
// so and runs nothing.
const Version = 1

// LogMax is how large a server's log may grow before its older half is
// dropped.
const LogMax = 2 << 20

// Spec is what one start of a repo's dev server runs: written by the
// daemon (0600), read by `ccmuxd dev-exec`. It holds no secret: the
// command, where it runs, its few variables, and the walls' launcher.
type Spec struct {
	Version int    `json:"version"`
	Repo    string `json:"repo"`
	Name    string `json:"name"`
	Command string `json:"command"`
	Dir     string `json:"dir"`
	// Env is added to the short list of variables a server keeps from the
	// user manager's environment (keptEnv).
	Env map[string]string `json:"env,omitempty"`
	Log string            `json:"log"`
	// Wrap goes before the command when the repo's sessions run behind
	// walls: the sandbox launcher and its spec. Walls is the mode, WallsSig
	// what the walls were built from.
	Wrap     []string `json:"wrap,omitempty"`
	Walls    string   `json:"walls,omitempty"`
	WallsSig string   `json:"wallsSig,omitempty"`
}

// writeSpec writes the spec of a repo's next start, by rename: a unit
// reads either the old one whole or the new one whole.
func (s *Service) writeSpec(repo Repo, command string, walls Walls) error {
	env := map[string]string{}
	for k, v := range s.host.Env(repo) {
		env[k] = v
	}
	for k, v := range walls.Env {
		env[k] = v
	}
	spec := Spec{
		Version: Version, Repo: repo.ID, Name: repo.Name, Command: command, Dir: repo.Dir, Env: env,
		Log: s.paths.Log(repo.ID), Wrap: walls.Argv, Walls: walls.Mode, WallsSig: walls.Sig,
	}
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.paths.Dir(repo.ID), 0o700); err != nil {
		return err
	}
	tmp := s.paths.Spec(repo.ID) + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.paths.Spec(repo.ID))
}

// readSpec reads a repo's last written spec; ok is false when there is
// none.
func (s *Service) readSpec(id string) (Spec, bool) {
	spec, err := loadSpec(s.paths.Spec(id))
	return spec, err == nil
}

func loadSpec(path string) (Spec, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Spec{}, err
	}
	var spec Spec
	if err := json.Unmarshal(data, &spec); err != nil {
		return Spec{}, fmt.Errorf("spec %s: %w", path, err)
	}
	if spec.Version != Version {
		return Spec{}, fmt.Errorf("spec %s has format %d, this ccmuxd reads %d", path, spec.Version, Version)
	}
	return spec, nil
}

// runningWalls is the mode the repo's server was last started under.
func (s *Service) runningWalls(id string) string {
	spec, _ := s.readSpec(id)
	return spec.Walls
}

// keptEnv is what a server keeps of the environment systemd starts the
// unit with. Everything else is dropped: what a person's profile exports
// comes back through the login shell the command runs in, and nothing a
// service manager was handed by the way reaches a dev server.
var keptEnv = []string{"HOME", "USER", "LOGNAME", "SHELL", "LANG", "LANGUAGE", "LC_ALL", "TZ", "PATH", "XDG_RUNTIME_DIR"}

func childEnv(spec Spec, environ func(string) string) []string {
	env := map[string]string{}
	for _, k := range keptEnv {
		if v := environ(k); v != "" {
			env[k] = v
		}
	}
	for k, v := range spec.Env {
		env[k] = v
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// Exec is `ccmuxd dev-exec <spec>`: the unit's main process. It runs the
// command in a login shell in the repo's folder (behind the walls' launcher
// when the spec names one), writes what it prints to the capped log, and
// ends with the command's exit status. A stop asked of the unit (SIGTERM)
// is passed on and ends it with 0: a stopped server is not a failed one.
func Exec(specPath string) int {
	spec, err := loadSpec(specPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dev-exec:", err)
		return 2
	}
	log, err := openLog(spec.Log, LogMax)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dev-exec:", err)
		return 2
	}
	defer log.Close()
	log.header(fmt.Sprintf("--- %s: %s ---\n", time.Now().Format("2006-01-02 15:04:05"), spec.Command))
	argv := append(append([]string{}, spec.Wrap...), "bash", "-lc", spec.Command)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = spec.Dir, childEnv(spec, os.Getenv)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(log, "ccmux: the command did not start: %v\n", err)
		return 127
	}
	stopped := passSignals(cmd.Process)
	err = cmd.Wait()
	if stopped() {
		fmt.Fprintln(log, "ccmux: stopped")
		return 0
	}
	code := exitCode(err)
	fmt.Fprintf(log, "ccmux: the command ended with status %d\n", code)
	return code
}

// passSignals hands a stop to the command, and reports whether one came.
func passSignals(p *os.Process) func() bool {
	var mu sync.Mutex
	got := false
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		for sig := range ch {
			mu.Lock()
			got = true
			mu.Unlock()
			_ = p.Signal(sig)
		}
	}()
	return func() bool {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	return 1
}

// cappedLog is a log file that never grows past max: when a write would,
// the older half is dropped at a line's start and the file goes on.
type cappedLog struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
	// failed says a write error was reported already.
	failed bool
}

func openLog(path string, max int64) (*cappedLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &cappedLog{path: path, max: max, f: f, size: info.Size()}, nil
}

// Write never fails: the command's output comes through a pipe, and a
// write error here would close it and kill the server at its next print.
// What could not be written is dropped, and said once where the unit's own
// output goes (the journal).
func (l *cappedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.write(p); err != nil && !l.failed {
		l.failed = true
		fmt.Fprintf(os.Stderr, "dev-exec: the log %s could not be written, output is dropped: %v\n", l.path, err)
	}
	return len(p), nil
}

func (l *cappedLog) write(p []byte) error {
	if l.size+int64(len(p)) > l.max {
		if err := l.halve(); err != nil {
			return err
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return err
}

// header writes the line that opens a run, set off from the run before it
// by an empty line.
func (l *cappedLog) header(line string) {
	l.mu.Lock()
	first := l.size == 0
	l.mu.Unlock()
	if !first {
		line = "\n" + line
	}
	_, _ = l.Write([]byte(line))
}

// halve keeps the newer half of the log, from the start of a line.
func (l *cappedLog) halve() error {
	data, err := os.ReadFile(l.path)
	if err != nil {
		return err
	}
	keep := data
	if half := int(l.max / 2); len(keep) > half {
		keep = keep[len(keep)-half:]
	}
	if i := strings.IndexByte(string(keep), '\n'); i >= 0 && len(keep) != len(data) {
		keep = keep[i+1:]
	}
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	// O_APPEND writes at the end, which is the start of the emptied file.
	n, err := l.f.Write(keep)
	l.size = int64(n)
	return err
}

func (l *cappedLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

var _ io.Writer = (*cappedLog)(nil)
