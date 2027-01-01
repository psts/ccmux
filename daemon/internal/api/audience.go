package api

import (
	"log"
	"net/http"
	"time"
)

// Notification routing: an attention event belongs to the people working in
// that repo, not to everyone at a screen. Before this, alertsFor asked only
// "is this reader present anywhere", which was invisible with one person and
// wrong with two — every repo's notification landed on every Mac.

// alertAudience returns the logins a workspace's attention should reach, and
// whether that set is BOUNDED. The ladder: the last person who typed there →
// theirs alone, for as long as nobody else types (remembered after their lens
// is gone and across restarts: manager.LastDriver); else everyone with the
// workspace's window open. Only the terminal page, deleted in task #403, ever
// opened one, so that rung is empty once its last rows run out. A workspace in
// no window, a window nobody has open, or unknowable window state is
// UNBOUNDED — everyone, the pre-multi-user behavior — because a mis-route that
// silences a needs-input is worse than a spare notification.
//
// There used to be a 30-minute recency on the driver rung, after which routing
// widened to the window holders. Combined with drivers being forgotten the
// moment their lens disconnected, that sent a repo Dasha was working in to
// Patric's phone because he had opened her window from the web lens once.
// The person who last typed in a repo is its person until someone else types;
// wanting its alerts is a matter of typing there, not of having peeked.
func (s *Server) alertAudience(wsID string) (map[string]bool, bool) {
	if login, _, ok := s.focus.DriverLogin(wsID); ok {
		return map[string]bool{login: true}, true
	}
	logins, grouped := s.mgr.WindowOpenLogins(wsID)
	if !grouped || len(logins) == 0 {
		return nil, false
	}
	return logins, true
}

// personDrove records that the caller worked in a session's repo from the
// page (a prompt, an answered card): they are the repo's driver from now on,
// as typing in its terminal made them (presenceHub.Input). Only a caller
// known by their own login counts. One without changes nothing, unlike in a
// terminal: it can be a script on this machine, and no person took the repo
// over. That holds with a host owner set too: the owner tier names every
// local caller, scripts included.
func (s *Server) personDrove(r *http.Request, sessionID string) {
	if s.mgr == nil {
		return
	}
	id := s.resolveIdentity(r)
	if !id.Vouched || id.Source == sourceOwner {
		return
	}
	sess, err := s.runnerRows.RunnerSession(sessionID)
	if err != nil {
		log.Printf("audience: %s: not recorded as driven by %s: %v (its alerts go where they went before)", sessionID, id.Login, err)
		return
	}
	if sess != nil && sess.WorkspaceID != "" {
		s.mgr.RecordDriver(sess.WorkspaceID, id.Login, time.Now().UnixMilli())
	}
}
