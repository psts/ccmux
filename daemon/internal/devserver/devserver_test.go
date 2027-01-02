package devserver

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeUnits is systemd as the tests need it: each unit has a state, a
// start makes it active, a stop inactive, and every call is counted.
type fakeUnits struct {
	mu      sync.Mutex
	state   map[string]UnitState
	starts  map[string]int
	stops   map[string]int
	reloads int
	// unreadable makes State fail, as a systemctl that gives no answer.
	unreadable bool
	// slow holds a Start open, so a second call can arrive meanwhile.
	slow chan struct{}
	// killedOnStop makes a stop end as systemd ends one that ran into the
	// unit's stop timeout: the unit reads failed, and the stop succeeded.
	killedOnStop bool
	// startErr, stopErr and reloadErrs fail a start, a stop, and the next
	// reloads.
	startErr, stopErr error
	reloadErrs        int
}

func newFakeUnits() *fakeUnits {
	return &fakeUnits{state: map[string]UnitState{}, starts: map[string]int{}, stops: map[string]int{}}
}

func (f *fakeUnits) Start(unit string) error {
	if f.slow != nil {
		<-f.slow
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return f.startErr
	}
	f.starts[unit]++
	f.state[unit] = UnitState{Active: "active", Since: time.Unix(1990, 0)}
	return nil
}

func (f *fakeUnits) Stop(unit string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopErr != nil {
		return f.stopErr
	}
	f.stops[unit]++
	f.state[unit] = UnitState{Active: "inactive", Result: "success"}
	if f.killedOnStop {
		f.state[unit] = UnitState{Active: "failed", Result: "timeout"}
	}
	return nil
}

func (f *fakeUnits) State(unit string) (UnitState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unreadable {
		return UnitState{}, errors.New("systemctl show: exit status 1")
	}
	if st, ok := f.state[unit]; ok {
		return st, nil
	}
	return UnitState{Active: "inactive"}, nil
}

func (f *fakeUnits) ResetFailed(unit string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state[unit].Active == "failed" {
		f.state[unit] = UnitState{Active: "inactive"}
	}
	return nil
}

func (f *fakeUnits) Reload() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reloads++
	if f.reloadErrs > 0 {
		f.reloadErrs--
		return errors.New("Failed to reload daemon")
	}
	return nil
}

func (f *fakeUnits) set(unit string, st UnitState) {
	f.mu.Lock()
	f.state[unit] = st
	f.mu.Unlock()
}

func (f *fakeUnits) count(m map[string]int, unit string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return m[unit]
}

// fakePorts is what a test says of a repo's ports: the unit's own, and a
// mapped port somebody else holds.
type fakePorts struct {
	Own  []int
	Held *Holder
	// OnlyOpen says Own is what the listener scan sees: asked as a walled
	// unit's, there is none.
	OnlyOpen bool
}

// fakeHost is the daemon around the service.
type fakeHost struct {
	mu         sync.Mutex
	repos      map[string]Repo
	command    string
	commandErr error
	ports      fakePorts
	portsErr   error
	// ownAsked and heldAsked count the reads of the ports.
	ownAsked, heldAsked int
	mode                string
	sig                 string
	wallsErr            error
	changed             map[string][]*Status
	told                []string
	gone                []string
}

func (h *fakeHost) Repo(id string) (Repo, bool) { r, ok := h.repos[id]; return r, ok }
func (h *fakeHost) Repos() []Repo {
	var out []Repo
	for _, r := range h.repos {
		out = append(out, r)
	}
	return out
}
func (h *fakeHost) Command(string) (string, string, error) {
	if h.commandErr != nil {
		return "", "", h.commandErr
	}
	return h.command, "package.json", nil
}
func (h *fakeHost) Own(_ string, walled bool) []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ownAsked++
	if h.ports.OnlyOpen && walled {
		return nil // an open server: nothing answers behind a sandbox
	}
	return h.ports.Own
}
func (h *fakeHost) Held(string) (*Holder, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.heldAsked++
	return h.ports.Held, h.portsErr
}
func (h *fakeHost) Mode(Repo) (string, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.mode, h.sig, h.wallsErr
}
func (h *fakeHost) Walls(Repo) (Walls, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.wallsErr != nil {
		return Walls{}, h.wallsErr
	}
	if h.mode == "" {
		return Walls{}, nil
	}
	return Walls{Mode: h.mode, Sig: h.sig, Argv: []string{"node", "wrap.mjs", "--spec", "/x.json", "--"}, Env: map[string]string{"TMPDIR": "/own/tmp"}}, nil
}
func (h *fakeHost) Env(Repo) map[string]string { return map[string]string{"PATH": "/login/bin"} }
func (h *fakeHost) Changed(id string, st *Status) {
	h.mu.Lock()
	h.changed[id] = append(h.changed[id], st)
	h.mu.Unlock()
}
func (h *fakeHost) Gone(id string)      { h.mu.Lock(); h.gone = append(h.gone, id); h.mu.Unlock() }
func (h *fakeHost) Tell(_, text string) { h.mu.Lock(); h.told = append(h.told, text); h.mu.Unlock() }

// memStore keeps the records in memory.
type memStore struct {
	mu   sync.Mutex
	rows map[string]Record
	err  error
}

func (m *memStore) Load(id string) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rows[id], m.err
}
func (m *memStore) Save(id string, r Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[id] = r
	return m.err
}
func (m *memStore) Delete(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rows, id)
	return nil
}

type rig struct {
	svc   *Service
	units *fakeUnits
	host  *fakeHost
	store *memStore
	unit  string
	boot  string
}

const repoA = "aaaa-1111"

var (
	pat  = Who{Name: "Pat", Kind: Person}
	lead = Who{Name: "app", Kind: Session}
)

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{
		units: newFakeUnits(),
		host: &fakeHost{
			repos:   map[string]Repo{repoA: {ID: repoA, Name: "app", Dir: dir}},
			command: "npm run dev", changed: map[string][]*Status{},
		},
		store: &memStore{rows: map[string]Record{}},
		boot:  "boot-1",
	}
	paths := Paths{Prefix: "ccmux-dev-test", State: filepath.Join(dir, "state"), UnitDir: filepath.Join(dir, "units")}
	r.svc = New(Config{
		Paths: paths, Units: r.units, Host: r.host, Store: r.store, Exe: "/bin/ccmuxd", Caps: func() string { return "TasksMax=10\n" },
		Now: func() time.Time { return time.Unix(2000, 0) }, Boot: func() string { return r.boot },
	})
	r.unit = paths.Unit(repoA)
	return r
}

func (r *rig) do(t *testing.T, action string, who Who) (string, Status) {
	t.Helper()
	msg, st, err := r.svc.Do(repoA, action, who)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return msg, st
}

func refusalCode(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

func TestStartWritesSpecAndStartsTheUnit(t *testing.T) {
	r := newRig(t)
	msg, st := r.do(t, "start", pat)
	if !strings.Contains(msg, "Started app's dev server (npm run dev)") {
		t.Errorf("message = %q", msg)
	}
	if st.State != Starting || !st.Wanted || st.Last == nil || st.Last.By != "Pat" || st.Last.Kind != Person {
		t.Errorf("state after start = %+v (last %+v)", st, st.Last)
	}
	spec, ok := r.svc.readSpec(repoA)
	if !ok || spec.Command != "npm run dev" || spec.Env["PATH"] != "/login/bin" || len(spec.Wrap) != 0 {
		t.Errorf("spec = %+v", spec)
	}
	info, err := os.Stat(r.svc.paths.Spec(repoA))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("spec file mode = %v, %v", info, err)
	}
	tmpl, err := os.ReadFile(filepath.Join(r.svc.paths.UnitDir, "ccmux-dev-test@.service"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"KillMode=control-group", "dev-exec", "TasksMax=10", ownerMark + r.svc.paths.State} {
		if !strings.Contains(string(tmpl), want) {
			t.Errorf("template lacks %q:\n%s", want, tmpl)
		}
	}
	for _, never := range []string{"Restart=", "RuntimeMaxSec"} {
		if strings.Contains(string(tmpl), never) {
			t.Errorf("template has %q", never)
		}
	}
}

func TestRunningShowsItsPorts(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.host.ports = fakePorts{Own: []int{3000}}
	st, err := r.svc.Status(repoA)
	if err != nil || st.State != Running || len(st.Ports) != 1 || st.Ports[0] != 3000 {
		t.Errorf("status = %+v, %v", st, err)
	}
}

func TestDoubleStartStartsOnce(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	msg, _ := r.do(t, "start", lead)
	if !strings.Contains(msg, "already") {
		t.Errorf("second start said %q", msg)
	}
	if n := r.units.count(r.units.starts, r.unit); n != 1 {
		t.Errorf("unit started %d times", n)
	}
	if rec := r.store.rows[repoA]; rec.Last == nil || rec.Last.By != "Pat" {
		t.Errorf("a start that changed nothing took the credit: %+v", rec.Last)
	}
}

func TestTwoStartsAtOnceStartOneServer(t *testing.T) {
	r := newRig(t)
	r.units.slow = make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := r.svc.Do(repoA, "start", lead); err != nil {
				t.Error(err)
			}
		}()
	}
	time.Sleep(20 * time.Millisecond)
	close(r.units.slow)
	wg.Wait()
	if n := r.units.count(r.units.starts, r.unit); n != 1 {
		t.Errorf("unit started %d times", n)
	}
}

func TestStartWhileStartingIsNotASecondStart(t *testing.T) {
	r := newRig(t)
	r.units.set(r.unit, UnitState{Active: "activating"})
	msg, st := r.do(t, "start", pat)
	if !strings.Contains(msg, "already starting") || st.State != Starting {
		t.Errorf("msg %q state %s", msg, st.State)
	}
	if n := r.units.count(r.units.starts, r.unit); n != 0 {
		t.Errorf("unit started %d times", n)
	}
}

func TestStopTwice(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	if msg, st := r.do(t, "stop", lead); !strings.Contains(msg, "Stopped") || st.State != Stopped || st.Wanted {
		t.Errorf("first stop: %q %+v", msg, st)
	}
	msg, st := r.do(t, "stop", pat)
	if !strings.Contains(msg, "was not running") || st.State != Stopped {
		t.Errorf("second stop: %q %+v", msg, st)
	}
	if n := r.units.count(r.units.stops, r.unit); n != 1 {
		t.Errorf("unit stopped %d times", n)
	}
	if st.Last == nil || st.Last.By != "app" || st.Last.Kind != Session {
		t.Errorf("last change = %+v, want the session's stop", st.Last)
	}
}

func TestCrashReadsFailedAndIsNotStartedAgain(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	if err := os.WriteFile(r.svc.paths.Log(repoA), []byte("compiling\n\x1b[31mError: boom\x1b[0m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.units.set(r.unit, UnitState{Active: "failed", Result: "exit-code", ExitStatus: 3})
	r.svc.pass(true)
	r.svc.Restore()
	st, _ := r.svc.Status(repoA)
	if st.State != Failed || st.ExitCode != 3 || len(st.Tail) != 2 || st.Tail[1] != "Error: boom" {
		t.Errorf("status = %+v", st)
	}
	if n := r.units.count(r.units.starts, r.unit); n != 1 {
		t.Errorf("a crashed server was started again: %d starts", n)
	}
}

func TestUnreadableSystemctlIsUnknownAndChangesNothing(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.units.unreadable = true
	st, err := r.svc.Status(repoA)
	if err != nil || st.State != Unknown || st.Why == "" {
		t.Errorf("status = %+v, %v", st, err)
	}
	for _, action := range []string{"start", "stop", "restart"} {
		if _, _, err := r.svc.Do(repoA, action, pat); refusalCode(err) != NotRead {
			t.Errorf("%s with systemd unreadable: %v", action, err)
		}
	}
	if !r.store.rows[repoA].Wanted {
		t.Error("an unreadable unit was recorded as stopped")
	}
	if r.units.count(r.units.stops, r.unit) != 0 || r.units.count(r.units.starts, r.unit) != 1 {
		t.Error("an action ran against a unit that could not be read")
	}
}

func TestDaemonRestartLeavesALiveUnitAlone(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.host.ports = fakePorts{Own: []int{3000}}
	// A new daemon: a new service over the same store, units and files.
	again := New(Config{
		Paths: r.svc.paths, Units: r.units, Host: r.host, Store: r.store, Exe: "/bin/ccmuxd",
		Now: func() time.Time { return time.Unix(3000, 0) }, Boot: func() string { return "boot-1" },
	})
	again.Restore()
	if n := r.units.count(r.units.starts, r.unit); n != 1 {
		t.Errorf("unit started %d times across a daemon restart", n)
	}
	st, _ := again.Status(repoA)
	if st.State != Running || st.Last == nil || st.Last.By != "Pat" {
		t.Errorf("status after the restart = %+v", st)
	}
	if got := r.host.changed[repoA]; len(got) == 0 || got[len(got)-1] == nil || got[len(got)-1].State != Running {
		t.Errorf("the new daemon did not give the lists the running server: %+v", got)
	}
}

func TestRebootBringsBackWhatWasOn(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.units.set(r.unit, UnitState{Active: "inactive"})
	r.svc.Restore()
	if n := r.units.count(r.units.starts, r.unit); n != 1 {
		t.Errorf("a server that ended in this boot was started again (%d starts)", n)
	}
	r.boot = "boot-2"
	r.svc.Restore()
	if n := r.units.count(r.units.starts, r.unit); n != 2 {
		t.Errorf("after a reboot the unit was started %d times, want 2", n)
	}
	r.do(t, "stop", pat)
	r.boot = "boot-3"
	r.svc.Restore()
	if n := r.units.count(r.units.starts, r.unit); n != 2 {
		t.Errorf("a server that was off came back after a reboot (%d starts)", n)
	}
}

func TestPortHeldByASessionStartsNoSecondServer(t *testing.T) {
	r := newRig(t)
	r.host.ports = fakePorts{Held: &Holder{By: Session, Name: "app-s-1", Port: 3000}}
	_, _, err := r.svc.Do(repoA, "start", pat)
	if refusalCode(err) != PortHeld || !strings.Contains(err.Error(), "already running in app-s-1 (port 3000)") {
		t.Errorf("start = %v", err)
	}
	_, _, err = r.svc.Do(repoA, "restart", lead)
	if refusalCode(err) != PortHeld || !strings.Contains(err.Error(), "stop it there first") {
		t.Errorf("restart = %v", err)
	}
	if _, _, err = r.svc.Do(repoA, "stop", pat); refusalCode(err) != PortHeld {
		t.Errorf("stop = %v", err)
	}
	st, _ := r.svc.Status(repoA)
	if st.State != External || st.Held == nil || st.Held.Name != "app-s-1" {
		t.Errorf("status = %+v", st)
	}
	if n := r.units.count(r.units.starts, r.unit); n != 0 {
		t.Errorf("unit started %d times", n)
	}
}

func TestPortHeldByAnotherRepoIsNamed(t *testing.T) {
	r := newRig(t)
	r.host.ports = fakePorts{Held: &Holder{By: "repo", Name: "backend", Port: 8000}}
	_, _, err := r.svc.Do(repoA, "start", pat)
	if refusalCode(err) != PortHeld || !strings.Contains(err.Error(), "port 8000") || !strings.Contains(err.Error(), "held by backend") {
		t.Errorf("start = %v", err)
	}
	st, _ := r.svc.Status(repoA)
	if st.State != Stopped || st.Held == nil {
		t.Errorf("status = %+v", st)
	}
}

func TestPortsThatCannotBeReadStartNothing(t *testing.T) {
	r := newRig(t)
	r.host.portsErr = errors.New("no proc")
	if _, _, err := r.svc.Do(repoA, "start", pat); refusalCode(err) != NotRead {
		t.Errorf("start = %v", err)
	}
	if n := r.units.count(r.units.starts, r.unit); n != 0 {
		t.Errorf("unit started %d times", n)
	}
}

func TestWalledRepoRunsBehindItsWalls(t *testing.T) {
	r := newRig(t)
	r.host.mode, r.host.sig = "standard", "sig-1"
	_, st := r.do(t, "start", pat)
	spec, _ := r.svc.readSpec(repoA)
	if len(spec.Wrap) == 0 || spec.Wrap[0] != "node" || spec.Walls != "standard" || spec.Env["TMPDIR"] != "/own/tmp" {
		t.Errorf("spec = %+v", spec)
	}
	if st.Walls != "standard" || st.Stale {
		t.Errorf("status = %+v", st)
	}
	r.host.sig = "sig-2"
	if st, _ := r.svc.Status(repoA); !st.Stale {
		t.Error("changed walls did not read stale")
	}
}

func TestUnreadableSandboxSettingsRefuse(t *testing.T) {
	r := newRig(t)
	r.host.wallsErr = errors.New("the sandbox settings could not be read")
	_, _, err := r.svc.Do(repoA, "start", pat)
	if refusalCode(err) != Walled {
		t.Fatalf("start = %v", err)
	}
	if n := r.units.count(r.units.starts, r.unit); n != 0 {
		t.Errorf("unit started %d times", n)
	}
	if st, _ := r.svc.Status(repoA); st.State != Stopped || !strings.Contains(st.Why, "could not be read") {
		t.Errorf("status = %+v", st)
	}
}

func TestOpenServerIsStoppedWhenItsRepoGetsWalls(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.host.mode, r.host.sig = "standard", "sig-1"
	r.svc.pass(false)
	if n := r.units.count(r.units.stops, r.unit); n != 1 {
		t.Fatalf("an open server in a walled repo was stopped %d times", n)
	}
	st, _ := r.svc.Status(repoA)
	if st.State != Stopped || st.Wanted || st.Last == nil || st.Last.Kind != "ccmux" {
		t.Errorf("status = %+v (last %+v)", st, st.Last)
	}
	// Walls that cannot be read stop nothing.
	r.host.mode, r.host.sig = "", ""
	r.do(t, "start", pat)
	r.host.wallsErr = errors.New("db locked")
	r.svc.pass(false)
	if n := r.units.count(r.units.stops, r.unit); n != 1 {
		t.Errorf("unreadable walls stopped a server (%d stops)", n)
	}
	if st, _ := r.svc.Status(repoA); st.State == Stopped || !strings.Contains(st.Why, "sandbox setting could not be read") {
		t.Errorf("it runs unchecked and the page is not told: %+v", st)
	}
}

func TestRestartStopsThenStarts(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	msg, st := r.do(t, "restart", lead)
	if !strings.Contains(msg, "Restarted") || st.Last.Action != "restart" || st.Last.By != "app" {
		t.Errorf("restart: %q %+v", msg, st.Last)
	}
	if r.units.count(r.units.stops, r.unit) != 1 || r.units.count(r.units.starts, r.unit) != 2 {
		t.Error("restart did not stop once and start again")
	}
	// A restart of a stopped server is a start.
	r.do(t, "stop", pat)
	r.do(t, "restart", pat)
	if r.units.count(r.units.starts, r.unit) != 3 {
		t.Error("restart of a stopped server did not start it")
	}
}

func TestNoCommandSaysSo(t *testing.T) {
	r := newRig(t)
	r.host.command = ""
	_, _, err := r.svc.Do(repoA, "start", pat)
	if refusalCode(err) != NoCommand || !strings.Contains(err.Error(), "Hostnames") {
		t.Errorf("start = %v", err)
	}
	if st, _ := r.svc.Status(repoA); !strings.Contains(st.Why, "No dev command") {
		t.Errorf("status = %+v", st)
	}
}

func TestAPersonsChangeTellsTheSessionsAndASessionsDoesNot(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	if len(r.host.told) != 1 || !strings.Contains(r.host.told[0], "Pat") {
		t.Errorf("told = %q", r.host.told)
	}
	r.do(t, "restart", lead)
	if len(r.host.told) != 1 {
		t.Errorf("a session's own restart sent a notice: %q", r.host.told)
	}
}

func TestUnknownRepoAndBadAction(t *testing.T) {
	r := newRig(t)
	if _, _, err := r.svc.Do("nope", "start", pat); refusalCode(err) != NoRepo {
		t.Errorf("unknown repo = %v", err)
	}
	if _, _, err := r.svc.Do("../x", "start", pat); refusalCode(err) != NoRepo {
		t.Errorf("a path as a repo id = %v", err)
	}
	if _, _, err := r.svc.Do(repoA, "run", pat); refusalCode(err) != BadAction {
		t.Errorf("bad action = %v", err)
	}
}

func TestADaemonWithoutUnitsRunsNone(t *testing.T) {
	r := newRig(t)
	off := New(Config{Paths: Paths{Off: "no -dev-unit-prefix was given"}, Host: r.host, Store: r.store})
	if _, _, err := off.Do(repoA, "start", pat); refusalCode(err) != Off {
		t.Errorf("start = %v", err)
	}
	st, err := off.Status(repoA)
	if err != nil || st.State != Stopped || !strings.Contains(st.Why, "no -dev-unit-prefix") {
		t.Errorf("status = %+v, %v", st, err)
	}
}

func TestForgetStopsAndDeletes(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	for i := 0; i < 2; i++ {
		if err := r.svc.Forget(repoA); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.units.count(r.units.stops, r.unit); n != 1 {
		t.Errorf("unit stopped %d times", n)
	}
	if _, err := os.Stat(r.svc.paths.Dir(repoA)); !os.IsNotExist(err) {
		t.Errorf("the repo's files are still there: %v", err)
	}
	if _, ok := r.store.rows[repoA]; ok {
		t.Error("the record is still there")
	}
}

func TestAnotherDaemonsTemplateIsLeftAlone(t *testing.T) {
	r := newRig(t)
	path := filepath.Join(r.svc.paths.UnitDir, r.svc.paths.Template())
	if err := os.MkdirAll(r.svc.paths.UnitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	theirs := ownerMark + "/somewhere/else\n[Service]\nExecStart=/live/ccmuxd dev-exec x\n"
	if err := os.WriteFile(path, []byte(theirs), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.svc.Do(repoA, "start", pat); err == nil || !strings.Contains(err.Error(), "belongs to another daemon") {
		t.Errorf("start = %v", err)
	}
	if have, _ := os.ReadFile(path); string(have) != theirs {
		t.Error("another daemon's template was rewritten")
	}
}

func TestASlowStopIsStoppedNotFailed(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.units.killedOnStop = true
	if _, st := r.do(t, "stop", pat); st.State != Stopped {
		t.Errorf("a server killed at the stop timeout reads %s, want stopped", st.State)
	}
	// A crash nobody asked for still reads failed: the mark is only
	// cleared by a stop.
	r.units.set(r.unit, UnitState{Active: "failed", Result: "exit-code", ExitStatus: 1})
	r.svc.pass(false)
	if st, _ := r.svc.Status(repoA); st.State != Failed {
		t.Errorf("a crashed server reads %s, want failed", st.State)
	}
}

func TestARefusedRestartLeavesTheServerRunning(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.host.command = ""
	if _, _, err := r.svc.Do(repoA, "restart", lead); refusalCode(err) != NoCommand {
		t.Fatalf("restart = %v", err)
	}
	r.host.command, r.host.wallsErr = "npm run dev", errors.New("the sandbox settings could not be read")
	if _, _, err := r.svc.Do(repoA, "restart", lead); refusalCode(err) != Walled {
		t.Fatalf("restart = %v", err)
	}
	if n := r.units.count(r.units.stops, r.unit); n != 0 {
		t.Errorf("a refused restart stopped the running server (%d stops)", n)
	}
	if st, _ := r.svc.Status(repoA); st.State == Stopped || !st.Wanted {
		t.Errorf("status after refused restarts = %+v", st)
	}
}

func TestARestartThatStopsAndCannotStartSaysSo(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.units.startErr = errors.New("unit masked")
	_, st, err := r.svc.Do(repoA, "restart", lead)
	if err == nil || !strings.Contains(err.Error(), "was stopped and did not start again") {
		t.Fatalf("restart = %v", err)
	}
	if st.State != Stopped || st.Wanted {
		t.Errorf("state handed back = %+v", st)
	}
	if rec := r.store.rows[repoA]; rec.Wanted || rec.Last == nil || rec.Last.By != "app" || rec.Last.Action != "stop" {
		t.Errorf("record = %+v (last %+v)", rec, rec.Last)
	}
	got := r.host.changed[repoA]
	if len(got) < 2 || got[len(got)-1] != nil {
		t.Errorf("the lists were not told the server is down: %+v", got)
	}
	if len(r.host.told) != 1 {
		t.Errorf("a failed action sent a notice: %q", r.host.told)
	}
}

func TestAnUnreadableRecordIsNeverOff(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	before := len(r.host.changed[repoA])
	r.units.set(r.unit, UnitState{Active: "inactive"})
	r.store.err = errors.New("database is locked")
	st, err := r.svc.Status(repoA)
	if err != nil || !strings.Contains(st.Why, "could not be read") {
		t.Errorf("status = %+v, %v", st, err)
	}
	r.svc.pass(true)
	r.svc.pass(false)
	if got := r.host.changed[repoA]; len(got) != before {
		t.Errorf("a state built from a failed read reached the lists: %+v", got[before:])
	}
	// Once it reads again, the lists learn the truth: stopped, still wanted.
	r.store.err = nil
	r.svc.pass(false)
	got := r.host.changed[repoA]
	if len(got) != before+1 || got[len(got)-1] == nil || got[len(got)-1].State != Stopped || !got[len(got)-1].Wanted {
		t.Errorf("after the record read again the lists got %+v", got[before:])
	}
}

func TestAFailedReloadIsTriedAgain(t *testing.T) {
	r := newRig(t)
	r.units.reloadErrs = 1
	if err := r.svc.Ensure(); err == nil {
		t.Fatal("a failed daemon-reload was not reported")
	}
	if err := r.svc.Ensure(); err != nil {
		t.Fatal(err)
	}
	if r.units.reloads != 2 {
		t.Errorf("systemd was reloaded %d times, want 2", r.units.reloads)
	}
	// An unchanged template reloads nothing.
	if err := r.svc.Ensure(); err != nil || r.units.reloads != 2 {
		t.Errorf("an unchanged template reloaded systemd: %d reloads, %v", r.units.reloads, err)
	}
}

func TestRestoreTriesAgainWhenSystemdDidNotAnswer(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.units.set(r.unit, UnitState{Active: "inactive"})
	r.boot = "boot-2"
	r.units.unreadable = true
	r.svc.Restore()
	if n := r.units.count(r.units.starts, r.unit); n != 1 {
		t.Fatalf("started %d times while systemd could not be read", n)
	}
	r.units.unreadable = false
	r.svc.pass(true)
	if n := r.units.count(r.units.starts, r.unit); n != 2 {
		t.Errorf("the restore was not tried again: %d starts", n)
	}
	r.svc.pass(true)
	if n := r.units.count(r.units.starts, r.unit); n != 2 {
		t.Errorf("a restored server was started again: %d starts", n)
	}
}

// Right after a restart the ports filed under the unit may still be the
// ones its last run held: until the scan has looked again the unit reads
// starting, not running on a port nothing serves yet.
func TestPortsSeenAtTheStartAreNotTrustedYet(t *testing.T) {
	now := time.Unix(2000, 0)
	fresh := UnitState{Active: "active", Since: now.Add(-1 * time.Second)}
	if got := stateOf(fresh, []int{3000}, now); got != Starting {
		t.Errorf("one second after its start, with its last run's port still listed: %s", got)
	}
	settled := UnitState{Active: "active", Since: now.Add(-5 * time.Second)}
	if got := stateOf(settled, []int{3000}, now); got != Running {
		t.Errorf("five seconds in, with a port: %s", got)
	}
	if got := stateOf(settled, nil, now); got != Starting {
		t.Errorf("five seconds in, no port yet: %s", got)
	}
	if got := stateOf(UnitState{Active: "active", Since: now.Add(-2 * startGrace)}, nil, now); got != Running {
		t.Errorf("long up with no port seen: %s", got)
	}
	if got := stateOf(UnitState{Active: "deactivating", Since: now.Add(-time.Hour)}, []int{3000}, now); got != Stopping {
		t.Errorf("on its way down: %s", got)
	}
}

// While a server runs its state is read every few seconds: that asks the
// unit for its ports and nobody else. Who else holds a port is a question
// for a start, and for a full read of a server that is off.
func TestARunningServersStateAsksOnlyTheUnit(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.host.ports = fakePorts{Own: []int{3000}}
	r.host.heldAsked, r.host.ownAsked = 0, 0
	for i := 0; i < 3; i++ {
		r.svc.pass(false)
	}
	if st, _ := r.svc.Status(repoA); st.State != Running {
		t.Fatalf("state = %s", st.State)
	}
	if r.host.heldAsked != 0 || r.host.ownAsked == 0 {
		t.Errorf("reading a running server asked who else holds its ports %d times (its own: %d)", r.host.heldAsked, r.host.ownAsked)
	}
	// Off: the passes still ask nobody, a full read does.
	r.do(t, "stop", pat)
	r.host.heldAsked = 0
	r.svc.pass(true)
	if r.host.heldAsked != 0 {
		t.Errorf("a pass over a stopped server asked the sessions %d times", r.host.heldAsked)
	}
	if _, err := r.svc.Status(repoA); err != nil || r.host.heldAsked != 1 {
		t.Errorf("a full read of a stopped server asked %d times, want 1 (%v)", r.host.heldAsked, err)
	}
}

// Who else holds the repo's ports cannot always be read (a session's
// sandbox spec that is broken). A stopped server then says so: it is not
// shown as plainly stopped, a stop does not answer "was not running", and
// nothing is recorded. With the read working again the same calls go back
// to their plain answers.
func TestHoldersThatCannotBeReadAreNotNobody(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.do(t, "stop", pat)
	r.do(t, "start", lead) // wanted again, by the session
	r.units.set(r.unit, UnitState{Active: "inactive"})
	r.host.portsErr = errors.New("session s-1's sandbox spec: unexpected end of JSON input")

	st, err := r.svc.Status(repoA)
	if err != nil || st.State != Stopped || !strings.Contains(st.Why, "could not be read") || !strings.Contains(st.Why, "unexpected end of JSON") {
		t.Errorf("status = %+v, %v", st, err)
	}
	if _, _, err := r.svc.Do(repoA, "stop", pat); refusalCode(err) != NotRead || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("stop = %v", err)
	}
	if rec := r.store.rows[repoA]; !rec.Wanted || rec.Last == nil || rec.Last.By != "app" {
		t.Errorf("a stop that could not tell changed the record: %+v (last %+v)", rec, rec.Last)
	}
	if _, _, err := r.svc.Do(repoA, "start", pat); refusalCode(err) != NotRead {
		t.Errorf("start = %v", err)
	}
	// A failed unit keeps its own word, with the reason beside it.
	r.units.set(r.unit, UnitState{Active: "failed", Result: "exit-code", ExitStatus: 2})
	if st, _ := r.svc.Status(repoA); st.State != Failed || st.ExitCode != 2 || !strings.Contains(st.Why, "could not be read") {
		t.Errorf("failed with unreadable holders = %+v", st)
	}

	r.host.portsErr = nil
	r.units.set(r.unit, UnitState{Active: "inactive"})
	if st, _ := r.svc.Status(repoA); st.State != Stopped || strings.Contains(st.Why, "could not be read") {
		t.Errorf("once it reads again: %+v", st)
	}
	if msg, _, err := r.svc.Do(repoA, "stop", pat); err != nil || !strings.Contains(msg, "was not running") {
		t.Errorf("stop once it reads again = %q, %v", msg, err)
	}
	if r.store.rows[repoA].Wanted {
		t.Error("the stop that could tell did not record it")
	}
}

// A running server whose spec cannot be read (garbled, or written by a
// daemon with another format) is not taken for an open one, and not for
// one that is off: it is listed as it runs, with its walls marked unknown.
// That holds for a daemon that has just started and has told the lists
// nothing yet.
func TestARunningServerWithNoReadableSpecIsNotTakenForOpen(t *testing.T) {
	r := newRig(t)
	r.host.mode, r.host.sig = "standard", "sig-1"
	r.do(t, "start", pat)
	r.host.ports = fakePorts{Own: []int{3000}}
	r.svc.pass(false)
	last := func() *Status { got := r.host.changed[repoA]; return got[len(got)-1] }
	if last() == nil || last().State != Running || last().Walls != "standard" {
		t.Fatalf("the lists have %+v", last())
	}
	if err := os.WriteFile(r.svc.paths.Spec(repoA), []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A new daemon: nothing told to the lists yet.
	again := New(Config{
		Paths: r.svc.paths, Units: r.units, Host: r.host, Store: r.store, Exe: "/bin/ccmuxd",
		Now: func() time.Time { return time.Unix(3000, 0) }, Boot: func() string { return "boot-1" },
	})
	r.host.changed[repoA] = nil
	again.Restore()
	got := r.host.changed[repoA]
	if len(got) != 1 || got[0] == nil || got[0].State != Running || got[0].Walls != WallsUnknown {
		t.Fatalf("the new daemon told the lists %+v", got)
	}
	st, _ := again.Status(repoA)
	if !strings.Contains(st.Why, "spec could not be read") || !strings.Contains(st.Why, "format 99") || st.Stale {
		t.Errorf("status = %+v", st)
	}
	again.pass(false)
	if n := r.units.count(r.units.stops, r.unit); n != 0 {
		t.Errorf("a server whose spec could not be read was stopped %d times", n)
	}
	// A server with a spec that reads is untouched by all this: open stays open.
	r.host.mode, r.host.sig = "", ""
	r.do(t, "restart", pat)
	if st, _ := again.Status(repoA); st.Walls != "" || strings.Contains(st.Why, "spec") {
		t.Errorf("an open server with a good spec = %+v", st)
	}
}

// A repo whose server will not stop keeps its files: a unit that may still
// run can then still be read and stopped. One that stopped loses them.
func TestForgetKeepsTheFilesOfAUnitThatWouldNotStop(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.units.stopErr = errors.New("systemctl stop: timed out")
	if err := r.svc.Forget(repoA); err == nil || !strings.Contains(err.Error(), "files are kept") {
		t.Fatalf("forget = %v", err)
	}
	if _, ok := r.svc.readSpec(repoA); !ok {
		t.Error("the spec of a unit that still runs was deleted")
	}
	if !r.store.rows[repoA].Wanted || len(r.host.gone) != 0 {
		t.Errorf("record %+v, walls' files gone for %v", r.store.rows[repoA], r.host.gone)
	}
	r.units.stopErr = nil
	if err := r.svc.Forget(repoA); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.svc.readSpec(repoA); ok || len(r.host.gone) != 1 {
		t.Errorf("after a stop that worked: spec still there, or walls' files kept (%v)", r.host.gone)
	}
}

// An open server whose spec cannot be read still shows its port: with its
// walls unknown the unit is asked both ways. A server whose spec reads is
// asked one way only, the way its walls call for.
func TestAnOpenServerWithNoReadableSpecKeepsItsPort(t *testing.T) {
	r := newRig(t)
	r.do(t, "start", pat)
	r.host.ports = fakePorts{Own: []int{3000}, OnlyOpen: true}
	if st, _ := r.svc.Status(repoA); st.State != Running || len(st.Ports) != 1 || st.Walls != "" {
		t.Fatalf("an open server with a good spec = %+v", st)
	}
	r.host.ownAsked = 0
	r.svc.Status(repoA)
	if r.host.ownAsked != 1 {
		t.Errorf("a server whose walls are known was asked for its ports %d ways", r.host.ownAsked)
	}
	if err := os.WriteFile(r.svc.paths.Spec(repoA), []byte(`{"version":99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ := r.svc.Status(repoA)
	if st.State != Running || len(st.Ports) != 1 || st.Ports[0] != 3000 || st.Walls != WallsUnknown {
		t.Errorf("with its spec unreadable = %+v", st)
	}
}

// When Host.Command fails (e.g. an invalid .ccmux/dev-command), Start refuses
// with NotRead instead of NoCommand, starts no unit, and Status reports the
// read error rather than "No dev command".
func TestCommandReadErrorRefusesWithNotReadAndSurfacesInStatus(t *testing.T) {
	r := newRig(t)
	r.host.command = ""
	r.host.commandErr = errors.New(".ccmux/dev-command contains control characters")

	_, _, err := r.svc.Do(repoA, "start", pat)
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Code != NotRead {
		t.Fatalf("start on command read error = %v, want Refusal{Code: NotRead}", err)
	}
	if len(r.units.starts) != 0 {
		t.Fatalf("start on command read error started a unit: %+v", r.units.starts)
	}
	st, err := r.svc.Status(repoA)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != Stopped || !strings.Contains(st.Why, "its dev command could not be read") || strings.HasPrefix(st.Why, "No dev command") {
		t.Fatalf("status on command read error = %+v", st)
	}
}
