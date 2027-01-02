package devserver

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"
)

// allEvery is how many passes go by between two looks at every repo. The
// passes between look only at the repos that have something to show.
const allEvery = 20

// Watch keeps the lists' states true: it reads the repos' units every
// interval and tells the host what changed. Its first pass also starts
// what should run and does not (Restore). It ends with ctx.
func (s *Service) Watch(ctx context.Context, every time.Duration) {
	if s.units == nil {
		return
	}
	s.Restore()
	t := time.NewTicker(every)
	defer t.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.pass(n%allEvery == 0)
		}
	}
}

// pass reads the repos that have something to show, or every repo. A
// pass over every repo also tries again what a reboot's restore could not
// do: systemd may not answer yet just after a boot.
func (s *Service) pass(all bool) {
	if all {
		s.Restore()
		return
	}
	for _, repo := range s.host.Repos() {
		if !s.shown(repo.ID) {
			continue
		}
		s.holdToWalls(repo)
		s.publish(repo, false)
	}
}

// shown reports whether the lists were last given a state for the repo.
func (s *Service) shown(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sig, ok := s.seen[id]
	return ok && sig != "null"
}

// holdToWalls stops a server that runs open in a repo whose sessions now
// run behind walls: the walls are a state, not a check at the start. Walls
// that cannot be read stop nothing, and start nothing either.
func (s *Service) holdToWalls(repo Repo) {
	mode, _, err := s.host.Mode(repo)
	if err != nil {
		s.logOnce(repo, "whether it must run behind walls could not be read, so it was not checked: "+err.Error())
		return
	}
	if mode == "" {
		return
	}
	l := s.lock(repo.ID)
	l.Lock()
	defer l.Unlock()
	unit, err := s.units.State(s.paths.Unit(repo.ID))
	if err != nil || unit.Dead() {
		return
	}
	if spec, ok := s.readSpec(repo.ID); !ok || spec.Walls != "" {
		return
	}
	log.Printf("dev server: %s runs open and its repo's sandbox is now %s: stopping it", repo.Name, mode)
	if err := s.halt(repo); err != nil {
		log.Printf("dev server: %v", err)
		return
	}
	who := Who{Name: "ccmux (the repo's sandbox was switched on; start it again)", Kind: "ccmux"}
	if err := s.saveWanted(repo.ID, false, "stop", who, true); err != nil {
		log.Printf("dev server: %v", err)
	}
}

// Restore reads every repo, and starts the servers that should run and do
// not, after a reboot: a record that says on, a unit systemd calls
// inactive, and a boot other than the one it was started in. A server that
// ended by itself in this boot stays as it is, and so does one that
// failed: no restart loop. Each start goes through the same gate as a
// person's. What could not be done is tried again at the next call, and
// said in the log once.
func (s *Service) Restore() {
	if s.units == nil {
		return
	}
	boot := s.boot()
	for _, repo := range s.host.Repos() {
		rec, err := s.store.Load(repo.ID)
		if err != nil {
			s.logOnce(repo, "its record was not read, it is left as it is: "+err.Error())
			continue
		}
		if rec.Wanted && boot != "" && rec.Boot != boot {
			s.restore(repo)
		}
		s.holdToWalls(repo)
		s.publish(repo, false)
	}
}

func (s *Service) restore(repo Repo) {
	l := s.lock(repo.ID)
	l.Lock()
	defer l.Unlock()
	unit, err := s.units.State(s.paths.Unit(repo.ID))
	if err != nil {
		s.logOnce(repo, "it was on before the reboot, and systemd does not say whether it runs: "+err.Error())
		return
	}
	if unit.Active != "inactive" {
		return
	}
	next, err := s.gate(repo, "start")
	if err == nil {
		err = s.run(repo, next)
	}
	if err == nil {
		err = s.saveWanted(repo.ID, true, "start", Who{}, true)
	}
	if err != nil {
		s.logOnce(repo, "it was on before the reboot and was not started again: "+err.Error())
		return
	}
	s.logOnce(repo, "it was on before the reboot: started again")
}

// logOnce writes a line about a repo to the daemon's log, unless it is the
// line last written about it: a pass that fails the same way every minute
// says so once.
func (s *Service) logOnce(repo Repo, text string) {
	s.mu.Lock()
	same := s.logged[repo.ID] == text
	s.logged[repo.ID] = text
	s.mu.Unlock()
	if !same {
		log.Printf("dev server: %s: %s", repo.Name, text)
	}
}

// Forget ends a repo's dev server for good, when the repo is removed or
// archived: the unit is stopped, its files and its record deleted. It can
// be called twice, and for a repo the host no longer knows.
func (s *Service) Forget(id string) error {
	if !repoID.MatchString(id) {
		return nil
	}
	l := s.lock(id)
	l.Lock()
	defer l.Unlock()
	if s.units != nil {
		unit := s.paths.Unit(id)
		if st, err := s.units.State(unit); err != nil || !st.Dead() {
			if err := s.units.Stop(unit); err != nil {
				// It may still run: its spec and its walls' files stay, so
				// what runs can still be read, reached and stopped.
				return fmt.Errorf("it did not stop, and its files are kept: %w", err)
			}
		}
		_ = s.units.ResetFailed(unit)
	}
	var left error
	if err := os.RemoveAll(s.paths.Dir(id)); err != nil {
		left = err
	}
	if err := s.store.Delete(id); err != nil && left == nil {
		left = err
	}
	s.mu.Lock()
	delete(s.seen, id)
	delete(s.logged, id)
	s.mu.Unlock()
	s.host.Changed(id, nil)
	s.host.Gone(id)
	return left
}
