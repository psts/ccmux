package api

// What the daemon does for saved logins by itself, on a timer.
//
// Every minute: a session that ended holds nothing any more, and its cards
// end with it.
//
// Twice a day: chrome-pool is asked whether each login a session used in
// the last 30 days is still signed in, and the answer is kept, so the page
// shows a login that ran out. Nobody is asked to log in then: the card
// comes when a session next wants the login, not at night.

import (
	"context"
	"log"
	"time"
)

const (
	loginPassEvery  = time.Minute
	loginCheckEvery = 12 * time.Hour
	// loginCheckSoon is how long after its start a daemon first asks: not at
	// once, since a deploy restarts it, and not half a day later either.
	loginCheckSoon = 10 * time.Minute
	// loginsInUse is how far back a login must have been used to be asked
	// about.
	loginsInUse = 30 * 24 * time.Hour
)

// StartLoginChecks runs the logins' own passes until ctx ends. SetLogins
// comes first; a daemon without logins runs none.
func (s *Server) StartLoginChecks(ctx context.Context) {
	if s.logins == nil {
		return
	}
	s.logins.mu.Lock()
	s.logins.checked = time.Now().Add(loginCheckSoon - loginCheckEvery)
	s.logins.mu.Unlock()
	go func() {
		t := time.NewTicker(loginPassEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				s.LoginPass(ctx, now)
			}
		}
	}()
}

// LoginPass is one pass of the above.
func (s *Server) LoginPass(ctx context.Context, now time.Time) {
	s.endGoneLogins(ctx)
	s.logins.mu.Lock()
	due := now.Sub(s.logins.checked) >= loginCheckEvery
	if due {
		s.logins.checked = now
	}
	s.logins.mu.Unlock()
	if due {
		s.checkLoginsInUse(ctx, now)
	}
}

// endGoneLogins takes from every session that has ended what it held and
// the cards it had open, and has chrome-pool close its tabs. Only a session
// that has ended: one that sleeps keeps its logins for when it wakes. A
// daemon with no session runners knows no sessions, and ends nothing.
func (s *Server) endGoneLogins(ctx context.Context) {
	if s.runners == nil {
		return
	}
	holds, err := s.logins.book.Store.LoginHolds("")
	asks, _, askErr := s.logins.book.Asks()
	if err != nil || askErr != nil {
		log.Printf("logins: who holds a login could not be read: %v %v", err, askErr)
		return
	}
	gone := map[string]bool{}
	ended := func(pane string) bool {
		_, there := s.mgr.RunnerPane(pane)
		return !there
	}
	for _, h := range holds {
		if ended(h.PaneID) {
			gone[h.PaneID] = true
			s.closeTabs(ctx, tabOwner{h.PaneID, h.LoginID})
		}
	}
	for _, a := range asks {
		if ended(a.PaneID) {
			gone[a.PaneID] = true
		}
	}
	if s.giveBack(gone) {
		s.loginAsksChanged()
	}
}

// giveBack ends the holds and the cards of the sessions in some panes, and
// says whether a card ended.
func (s *Server) giveBack(panes map[string]bool) (changed bool) {
	for pane := range panes {
		ended, err := s.logins.book.Gone(pane)
		if err != nil {
			log.Printf("logins: an ended session's logins were not given back: %v", err)
		}
		changed = changed || ended
	}
	return changed
}

// checkLoginsInUse asks chrome-pool for the state of every login a session
// used lately, one after the other: each may start a browser. A daemon
// whose logins are off asks nothing.
func (s *Server) checkLoginsInUse(ctx context.Context, now time.Time) {
	if s.logins.pool.Ready() != nil {
		return
	}
	list, err := s.logins.book.Store.LoginsUsedSince(now.Add(-loginsInUse).UnixMilli())
	if err != nil {
		log.Printf("logins: the logins in use could not be read, so none was checked: %v", err)
		return
	}
	for _, l := range list {
		if ctx.Err() != nil {
			return
		}
		if l.Check.SignedInSelector == "" {
			continue // not set up: its state is unknown already (LoginChange.Unsets)
		}
		st, err := s.loginStatus(ctx, &l)
		if err != nil {
			log.Printf("logins: %s was not checked: %v", l.Name, err)
			continue
		}
		if st.State != l.State {
			log.Printf("logins: %s is %s now (was %s)", l.Name, st.State, l.State)
		}
	}
}
