// Package devserver runs a repo's dev server: one systemd user unit per
// repo (ccmux-dev@<repo id>), started, stopped and restarted by one set of
// actions that both doors use, the person's page and a session's dev_server
// tool. There is one server and one way to run it.
//
// The unit outlives the daemon and every session. systemd says whether it
// runs; the daemon's record says whether it should (so it comes back after
// a reboot) and who changed it last; the log is a file. Nothing here knows
// the manager, the API or the walls: what a repo is, who holds its ports
// and how it must be walled come in through Host.
package devserver

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The states a repo's dev server can be in.
const (
	Stopped  = "stopped"
	Starting = "starting"
	Running  = "running"
	Stopping = "stopping"
	Failed   = "failed"
	// Unknown is "systemd did not answer": never read as stopped.
	Unknown = "unknown"
	// External is a server somebody started by hand in one of the repo's
	// sessions: it holds a port of the repo, and ccmux runs no second one.
	External = "external"
)

// The kinds of caller.
const (
	Person  = "person"
	Session = "session"
)

// Who is the caller of an action: a person on the page, or a session by
// its name on the bus.
type Who struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
}

// Change is the last thing somebody did to a repo's dev server.
type Change struct {
	Action string `json:"action"`
	By     string `json:"by"`
	Kind   string `json:"kind"`
	At     int64  `json:"at"` // unix milliseconds
}

// Record is what the daemon keeps of a repo's dev server: whether it
// should run, the boot it was last started in, and the last change.
type Record struct {
	Wanted bool    `json:"wanted"`
	Boot   string  `json:"boot,omitempty"`
	Last   *Change `json:"last,omitempty"`
}

// Store keeps the records. The daemon is its only writer.
type Store interface {
	Load(repo string) (Record, error)
	Save(repo string, rec Record) error
	Delete(repo string) error
}

// Repo is a repo as the service needs it.
type Repo struct {
	ID, Name, Dir string
}

// Holder is who holds one of a repo's mapped ports: one of its sessions
// (By Session), or another repo (By "repo").
type Holder struct {
	By   string `json:"by"`
	Name string `json:"name"`
	Port int    `json:"port"`
}

// Ports is what is known of a repo's ports right now.
type Ports struct {
	// Own are the ports the repo's dev server unit holds.
	Own []int
	// Held is a mapped port that is not the unit's to take: a session of
	// the repo serves it, or another repo does. Nil when none is.
	Held *Holder
}

// Walls is how a repo's dev server must run. Mode "" is open; any other
// mode runs the command through Argv (the sandbox launcher and its spec)
// with Env added. Sig changes when the walls a start would build change.
type Walls struct {
	Mode string
	Sig  string
	Argv []string
	Env  map[string]string
}

// Host is the daemon around the service.
type Host interface {
	// Repo is the repo with this id; false for none, and for a role agent,
	// which has no repo of its own.
	Repo(id string) (Repo, bool)
	// Command is what starts the repo's dev server: the saved command, else
	// the one found in the repo's files; "" when there is none.
	Command(id string) (command, source string, err error)
	// Ports reads who holds the repo's ports. walled says the unit runs
	// behind walls, where its ports are seen another way.
	Ports(id string, walled bool) (Ports, error)
	// Mode reads how the repo's server must run now, and changes nothing:
	// its sandbox mode ("" is open) and a mark of what its walls would be
	// built from. An error is "could not tell", which is never "open".
	Mode(repo Repo) (mode, sig string, err error)
	// Walls makes the walls of the repo's next start (their files too). An
	// error refuses the start.
	Walls(repo Repo) (Walls, error)
	// Repos is every repo that can have a dev server.
	Repos() []Repo
	// Env is the environment a server starts with besides the walls' own:
	// a login PATH and nothing of the daemon's.
	Env(repo Repo) map[string]string
	// Changed is told a repo's state as the lists carry it (nil: nothing
	// to show), whenever it may have changed.
	Changed(id string, st *Status)
	// Tell gives the repo's sessions a quiet notice.
	Tell(id, text string)
}

// Status is a repo's dev server as both doors read it.
type Status struct {
	State    string   `json:"state"`
	Command  string   `json:"command,omitempty"`
	Source   string   `json:"source,omitempty"`
	Ports    []int    `json:"ports,omitempty"`
	ExitCode int      `json:"exitCode,omitempty"`
	Result   string   `json:"result,omitempty"`
	Tail     []string `json:"tail,omitempty"`
	Since    int64    `json:"since,omitempty"`
	Wanted   bool     `json:"wanted"`
	Last     *Change  `json:"last,omitempty"`
	Held     *Holder  `json:"held,omitempty"`
	// Walls is the sandbox mode the running server was started under ("" is
	// open); Stale says the repo's sandbox changed since.
	Walls string `json:"walls,omitempty"`
	Stale bool   `json:"stale,omitempty"`
	// Why says what stands in the way: why the state is unknown, why a
	// start would be refused.
	Why string `json:"why,omitempty"`
}

// Refusal is an action that was not done, with a sentence for the caller.
type Refusal struct {
	Code string
	Msg  string
}

func (r *Refusal) Error() string { return r.Msg }

func refuse(code, format string, args ...any) *Refusal {
	return &Refusal{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// The refusals' codes.
const (
	NoRepo    = "no-repo"
	NoCommand = "no-command"
	PortHeld  = "port-held"
	Walled    = "walls"
	NotRead   = "unknown-state"
	Off       = "off"
	BadAction = "bad-action"
)

// Service is the one place a repo's dev server is started and stopped.
type Service struct {
	paths Paths
	units Units
	host  Host
	store Store
	exe   string // the daemon binary the unit runs (dev-exec)
	caps  string // the caps' lines of the unit template
	now   func() time.Time
	boot  func() string

	mu    sync.Mutex
	locks map[string]*sync.Mutex
	// seen is each repo's last state as the lists carry it, by id: what
	// the watch compares against, and who it keeps an eye on.
	seen map[string]string
}

// Config is what New needs.
type Config struct {
	Paths Paths
	Units Units
	Host  Host
	Store Store
	// Exe is the daemon binary, and Caps the unit's cap lines
	// (walls.Caps.Lines).
	Exe, Caps string
	Now       func() time.Time
	Boot      func() string
}

// New makes the service. It writes nothing: Ensure writes the template.
func New(c Config) *Service {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Boot == nil {
		c.Boot = bootID
	}
	return &Service{
		paths: c.Paths, units: c.Units, host: c.Host, store: c.Store, exe: c.Exe, caps: c.Caps,
		now: c.Now, boot: c.Boot, locks: map[string]*sync.Mutex{}, seen: map[string]string{},
	}
}

// repoID is what a repo's id must look like to name a unit and a folder.
var repoID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

// lock is the repo's own lock: two calls at once never start two servers.
func (s *Service) lock(id string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		s.locks[id] = l
	}
	return l
}

func (s *Service) repo(id string) (Repo, error) {
	if !repoID.MatchString(id) {
		return Repo{}, refuse(NoRepo, "unknown repo")
	}
	repo, ok := s.host.Repo(id)
	if !ok {
		return Repo{}, refuse(NoRepo, "unknown repo, or one with no dev server (a role agent has no repo of its own)")
	}
	return repo, nil
}

// actions is what Do can do, by name.
var actions = map[string]func(*Service, Repo, Who) (string, error){
	"start":   (*Service).start,
	"stop":    (*Service).stop,
	"restart": (*Service).restart,
}

// Do runs one action on a repo's dev server and answers with a sentence
// and the state after it. Every action can be asked twice.
func (s *Service) Do(id, action string, who Who) (string, Status, error) {
	act, ok := actions[action]
	if !ok {
		return "", Status{}, refuse(BadAction, "action must be one of start, stop, restart")
	}
	repo, err := s.repo(id)
	if err != nil {
		return "", Status{}, err
	}
	l := s.lock(id)
	l.Lock()
	msg, err := act(s, repo, who)
	l.Unlock()
	if err != nil {
		return "", Status{}, err
	}
	st := s.publish(repo)
	if who.Kind == Person {
		s.host.Tell(id, fmt.Sprintf("%s: %s did this on the page. Nothing for you to do; dev_server status shows it.", msg, who.Name))
	}
	return msg, st, nil
}

// start starts the repo's server, unless one runs already: the unit's own,
// or one a session or another repo holds the port with.
func (s *Service) start(repo Repo, who Who) (string, error) {
	unit, err := s.unitState(repo)
	if err != nil {
		return "", err
	}
	switch {
	case unit.running():
		return s.alreadyRunning(repo, unit), s.saveWanted(repo.ID, true, "start", who, false)
	case unit.Active == "deactivating":
		return "", refuse(NotRead, "%s's dev server is stopping; try again in a moment", repo.Name)
	}
	if err := s.launch(repo); err != nil {
		return "", err
	}
	if err := s.saveWanted(repo.ID, true, "start", who, true); err != nil {
		return "", err
	}
	command, _, _ := s.host.Command(repo.ID)
	return fmt.Sprintf("Started %s's dev server (%s)", repo.Name, command), nil
}

func (s *Service) alreadyRunning(repo Repo, unit UnitState) string {
	ports, _ := s.host.Ports(repo.ID, s.runningWalls(repo.ID) != "")
	if len(ports.Own) == 0 {
		return fmt.Sprintf("%s's dev server is already %s", repo.Name, stateOf(unit, nil, s.now()))
	}
	return fmt.Sprintf("%s's dev server is already running (%s)", repo.Name, portsText(ports.Own))
}

// launch is the start itself: the command, the ports, the walls, the spec
// and the unit, in that order. Nothing is started when one of them says no.
func (s *Service) launch(repo Repo) error {
	command, _, err := s.host.Command(repo.ID)
	if err != nil {
		return refuse(NotRead, "%s's dev command could not be read: %v", repo.Name, err)
	}
	if command == "" {
		return refuse(NoCommand, "%s has no dev command: none is saved and none was found in the repo's files. A person sets one in the repo's Hostnames… dialog.", repo.Name)
	}
	walls, err := s.host.Walls(repo)
	if err != nil {
		return refuse(Walled, "%s's dev server was not started: %v", repo.Name, err)
	}
	ports, err := s.host.Ports(repo.ID, walls.Mode != "")
	if err != nil {
		return refuse(NotRead, "who holds %s's ports could not be read, so no second server is risked: %v", repo.Name, err)
	}
	if ports.Held != nil {
		return heldRefusal(repo, *ports.Held, "start")
	}
	if err := s.writeSpec(repo, command, walls); err != nil {
		return err
	}
	if err := s.ensureTemplate(); err != nil {
		return err
	}
	unit := s.paths.Unit(repo.ID)
	_ = s.units.ResetFailed(unit) // a failed run's mark; a unit with none says so, which is fine
	if err := s.units.Start(unit); err != nil {
		return fmt.Errorf("%s's dev server did not start: %w", repo.Name, err)
	}
	return nil
}

// heldRefusal says who holds the port, and what to do about it.
func heldRefusal(repo Repo, h Holder, action string) *Refusal {
	if h.By == Session {
		tail := "ccmux starts no second one."
		if action == "restart" {
			tail = "It cannot be restarted from here: stop it there first, then start it with ccmux."
		}
		return refuse(PortHeld, "%s's dev server is already running in %s (port %d). %s", repo.Name, h.Name, h.Port, tail)
	}
	return refuse(PortHeld, "port %d, which %s's dev server needs, is held by %s. Stop that one first.", h.Port, repo.Name, h.Name)
}

// stop stops the repo's server. A server that runs in a session is not
// ccmux's to stop.
func (s *Service) stop(repo Repo, who Who) (string, error) {
	unit, err := s.unitState(repo)
	if err != nil {
		return "", err
	}
	if unit.Dead() {
		if held := s.heldBySession(repo); held != nil {
			return "", refuse(PortHeld, "%s's dev server runs in %s (port %d), not under ccmux: stop it there.", repo.Name, held.Name, held.Port)
		}
		return fmt.Sprintf("%s's dev server was not running", repo.Name), s.saveWanted(repo.ID, false, "stop", who, false)
	}
	if err := s.units.Stop(s.paths.Unit(repo.ID)); err != nil {
		return "", fmt.Errorf("%s's dev server did not stop: %w", repo.Name, err)
	}
	return fmt.Sprintf("Stopped %s's dev server", repo.Name), s.saveWanted(repo.ID, false, "stop", who, true)
}

func (s *Service) heldBySession(repo Repo) *Holder {
	ports, err := s.host.Ports(repo.ID, false)
	if err != nil || ports.Held == nil || ports.Held.By != Session {
		return nil
	}
	return ports.Held
}

// restart stops the unit's server and starts it again. A server a session
// runs cannot be restarted from here.
func (s *Service) restart(repo Repo, who Who) (string, error) {
	unit, err := s.unitState(repo)
	if err != nil {
		return "", err
	}
	if unit.Dead() {
		if held := s.heldBySession(repo); held != nil {
			return "", heldRefusal(repo, *held, "restart")
		}
	} else if err := s.units.Stop(s.paths.Unit(repo.ID)); err != nil {
		return "", fmt.Errorf("%s's dev server did not stop: %w", repo.Name, err)
	}
	if err := s.launch(repo); err != nil {
		// What was running is stopped now and nothing took its place.
		_ = s.saveWanted(repo.ID, false, "stop", who, !unit.Dead())
		return "", err
	}
	if err := s.saveWanted(repo.ID, true, "restart", who, true); err != nil {
		return "", err
	}
	command, _, _ := s.host.Command(repo.ID)
	return fmt.Sprintf("Restarted %s's dev server (%s)", repo.Name, command), nil
}

// unitState asks systemd. No answer refuses the action: "I could not ask"
// is neither running nor stopped.
func (s *Service) unitState(repo Repo) (UnitState, error) {
	if s.units == nil {
		return UnitState{}, refuse(Off, "this daemon runs no dev servers: %s", s.paths.Off)
	}
	unit, err := s.units.State(s.paths.Unit(repo.ID))
	if err != nil {
		return UnitState{}, refuse(NotRead, "%s's dev server could not be read (%v), so nothing was changed", repo.Name, err)
	}
	return unit, nil
}

// saveWanted keeps whether the server should run, and, when the action
// changed something, who did it.
func (s *Service) saveWanted(id string, wanted bool, action string, who Who, changed bool) error {
	rec, err := s.store.Load(id)
	if err != nil {
		return fmt.Errorf("the dev server's record could not be read: %w", err)
	}
	if !changed && rec.Wanted == wanted {
		return nil
	}
	rec.Wanted = wanted
	if wanted {
		rec.Boot = s.boot()
	}
	if changed && who.Name != "" {
		rec.Last = &Change{Action: action, By: who.Name, Kind: who.Kind, At: s.now().UnixMilli()}
	}
	if err := s.store.Save(id, rec); err != nil {
		return fmt.Errorf("the dev server's record could not be saved: %w", err)
	}
	return nil
}

func portsText(ports []int) string {
	sorted := append([]int(nil), ports...)
	sort.Ints(sorted)
	parts := make([]string, len(sorted))
	for i, p := range sorted {
		parts[i] = fmt.Sprint(p)
	}
	word := "port "
	if len(parts) > 1 {
		word = "ports "
	}
	return word + strings.Join(parts, ", ")
}
