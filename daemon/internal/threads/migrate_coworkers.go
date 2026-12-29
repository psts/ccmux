package threads

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
)

// MigrateHooks wires daemon services into the startup thread-to-coworker
// migration. Nil callbacks are skipped cleanly.
type MigrateHooks struct {
	// AddTodoOnce files a medium-urgency to-do on a repo when a dirty or
	// ahead-of-trunk worktree is preserved untouched on disk.
	AddTodoOnce func(repo, prefix, text, urgency, by string) (bool, error)
	// SyncSession updates the manager's pane projection and notifies lenses
	// after a session row is converted in place.
	SyncSession func(store.RunnerSession)
	// RepoNamed reports whether name matches any repo's plain folder name on
	// this daemon, so a co-worker bus name never collides with one.
	RepoNamed func(name string) bool
	// WallsMayBeOn reports whether the sandbox's walls are on, or their
	// setting could not be read. A co-worker runs unwalled in the repo's
	// main folder, so turning a walled thread lead into one would carry
	// its conversation out of the walls; while this says yes, no thread
	// is converted. Nil means walls are off.
	WallsMayBeOn func() bool
}

const coworkerMigrationDoneKey = "coworker_migration_v1_done"

// MigrateThreadsToCoworkers runs once at daemon startup to upgrade open user
// threads (not side threads, not task threads) into peer co-worker sessions in
// each repo's main folder. It records a one-time done-mark once every open
// user thread is handled (so threads created later are never silently
// converted on restart) and NEVER deletes a worktree that holds uncommitted
// changes or commits ahead of trunk.
func (s *Service) MigrateThreadsToCoworkers(hooks MigrateHooks) {
	if s.migrationDone() {
		return
	}
	open, err := s.St.OpenUserThreads()
	if err != nil {
		log.Printf("threads: coworker migration skipped, open threads unreadable: %v", err)
		return
	}
	if len(open) > 0 && hooks.WallsMayBeOn != nil && hooks.WallsMayBeOn() {
		log.Printf("threads: coworker migration skipped: the sandbox's walls are on (or unreadable), and a co-worker would run outside them; %d open thread(s) left as they are", len(open))
		return
	}
	if s.migrateOpenThreads(open, hooks) {
		s.markMigrationDone()
	}
}

func (s *Service) migrationDone() bool {
	done, err := s.St.GetSetting(coworkerMigrationDoneKey)
	if err != nil {
		log.Printf("threads: coworker migration skipped, done-mark unreadable: %v", err)
		return true
	}
	return done != ""
}

func (s *Service) markMigrationDone() {
	if err := s.St.SetSetting(coworkerMigrationDoneKey, "1"); err != nil {
		log.Printf("threads: coworker migration done-mark not saved: %v", err)
	}
}

func (s *Service) migrateOpenThreads(open []store.Thread, hooks MigrateHooks) bool {
	if len(open) == 0 {
		return true
	}
	taken, err := s.takenSessionNames()
	if err != nil {
		log.Printf("threads: coworker migration deferred, active sessions unreadable: %v", err)
		return false
	}
	allOK := true
	for _, th := range open {
		if !s.migrateOneThread(th, hooks, taken) {
			allOK = false
		}
	}
	s.reindex()
	return allOK
}

func (s *Service) takenSessionNames() (map[string]string, error) {
	rows, err := s.St.RunnerSessions()
	if err != nil {
		return nil, err
	}
	taken := make(map[string]string, len(rows))
	for _, r := range rows {
		if r.Name != "" {
			taken[r.Name] = r.ID
		}
	}
	return taken, nil
}

func (s *Service) migrateOneThread(th store.Thread, hooks MigrateHooks, taken map[string]string) bool {
	lead, ws, ok, err := s.migratableLead(th)
	if err != nil {
		return false
	}
	if !ok {
		return true
	}
	if !s.migrateStopHelpers(th, ws.RepoPath, hooks) {
		return false
	}
	busName := s.pickMigratedName(ws.RepoPath, lead, taken, hooks.RepoNamed)
	repo := firstNonEmpty(lead.Repo, ws.RepoPath)
	exists, keepReason := s.inspectWorktree(repo, lead)
	if err := s.St.ConvertThreadToCoworker(lead.ID, busName, ws.RepoPath, s.millis()); err != nil {
		log.Printf("threads: migrate #%d: session %s not updated: %v", th.ID, lead.ID, err)
		return false
	}
	preserved := s.finalizeLeadWorktree(th.ID, repo, lead, busName, exists, keepReason, hooks)
	recordTakenName(taken, lead, busName)
	closed := s.closeMigratedThread(th, busName, lead.Worktree, preserved)
	s.finishMigratedSession(lead, busName, hooks)
	return closed
}

// finalizeLeadWorktree removes a clean lead worktree AFTER the DB row has been
// converted, or preserves it and files a to-do when it had changes or removal
// failed.
func (s *Service) finalizeLeadWorktree(threadID int64, repo string, lead store.RunnerSession, busName string, exists bool, keepReason string, hooks MigrateHooks) bool {
	if !exists {
		return false
	}
	reason := keepReason
	if reason == "" {
		reason = s.removeMigratedWorktree(repo, lead)
	}
	if reason == "" {
		return false
	}
	s.notePreservedWorktree(threadID, repo, lead.Worktree, lead.Branch, reason, busName, hooks)
	return true
}

func (s *Service) migratableLead(th store.Thread) (store.RunnerSession, *model.Workspace, bool, error) {
	lead, err := s.St.RunnerSession(th.LeadSession)
	if err != nil {
		log.Printf("threads: migrate #%d: lead %s unreadable: %v", th.ID, th.LeadSession, err)
		return store.RunnerSession{}, nil, false, err
	}
	if lead == nil || lead.Wanted == store.SessionDone {
		return store.RunnerSession{}, nil, false, nil
	}
	ws := s.Host.Workspace(lead.WorkspaceID)
	if ws == nil || ws.Agent != "" || ws.RepoPath == "" {
		log.Printf("threads: migrate #%d: workspace %s unavailable; skipping", th.ID, lead.WorkspaceID)
		return store.RunnerSession{}, nil, false, nil
	}
	return *lead, ws, true, nil
}

func recordTakenName(taken map[string]string, lead store.RunnerSession, busName string) {
	if taken[lead.Name] == lead.ID {
		delete(taken, lead.Name)
	}
	taken[busName] = lead.ID
}

func (s *Service) pickMigratedName(repoPath string, lead store.RunnerSession, taken map[string]string, repoNamed func(string) bool) string {
	peers := s.Host.WindowPeers(lead.PaneID)
	return CoworkerBusName(repoPath, "", lead.SDK, func(name string) bool {
		if owner, ok := taken[name]; ok && owner != lead.ID {
			return true
		}
		if repoNamed != nil && repoNamed(name) {
			return true
		}
		return repoNamedInList(peers, name)
	})
}

func repoNamedInList(list []*model.Workspace, name string) bool {
	for _, ws := range list {
		if ws.Agent == "" && (filepath.Base(ws.RepoPath) == name || ws.Name == name) {
			return true
		}
	}
	return false
}

// migrateStopHelpers ends every open helper on th, preserving any helper
// worktree that holds uncommitted files or commits ahead of trunk.
func (s *Service) migrateStopHelpers(th store.Thread, fallbackRepo string, hooks MigrateHooks) bool {
	helpers, err := s.helpers(th.ID)
	if err != nil {
		log.Printf("threads: migrate #%d: helpers unreadable: %v", th.ID, err)
		return false
	}
	for _, h := range helpers {
		if err := s.Sessions.SetWanted(h.ID, store.SessionDone); err != nil && !gone(err) {
			log.Printf("threads: migrate #%d: helper %s did not stop: %v", th.ID, h.Name, err)
			return false
		}
		repo := firstNonEmpty(h.Repo, fallbackRepo)
		if preserved, reason := s.cleanOrPreserveWorktree(repo, h); preserved {
			s.notePreservedWorktree(th.ID, repo, h.Worktree, h.Branch, reason, h.Name, hooks)
		}
	}
	return true
}

// inspectWorktree checks m.Worktree read-only before any DB or disk change.
// exists is false when no worktree is present on disk; keepReason is non-empty
// when the worktree holds uncommitted files, commits ahead of trunk, or could
// not be inspected.
func (s *Service) inspectWorktree(repo string, m store.RunnerSession) (exists bool, keepReason string) {
	if m.Worktree == "" {
		return false, ""
	}
	if _, err := os.Stat(m.Worktree); os.IsNotExist(err) {
		return false, ""
	} else if err != nil {
		return true, "worktree unreadable: " + firstLine(err.Error())
	}
	return true, s.worktreeKeepReason(repo, m.Worktree)
}

func (s *Service) removeMigratedWorktree(repo string, m store.RunnerSession) string {
	w := taskq.Work{RepoPath: repo, Worktree: m.Worktree, Branch: m.Branch, Label: fmt.Sprintf("#%d", m.ThreadID)}
	return s.Lander.Remove(w, taskq.RebaseMark(m.Worktree))
}

// cleanOrPreserveWorktree inspects m.Worktree before touching disk. Any
// uncommitted file, commit ahead of trunk, or git inspection error leaves the
// worktree untouched and returns preserved=true with the reason.
func (s *Service) cleanOrPreserveWorktree(repo string, m store.RunnerSession) (preserved bool, reason string) {
	exists, why := s.inspectWorktree(repo, m)
	if !exists {
		return false, ""
	}
	if why != "" {
		return true, why
	}
	if why := s.removeMigratedWorktree(repo, m); why != "" {
		return true, why
	}
	return false, ""
}

func (s *Service) worktreeKeepReason(repo, worktree string) string {
	trunk, err := s.Lander.Git.Trunk(repo)
	if err != nil {
		return "trunk unreadable: " + firstLine(err.Error())
	}
	dirty, err := s.Lander.MergeGit.Uncommitted(worktree)
	if err != nil {
		return "git status failed: " + firstLine(err.Error())
	}
	ahead, err := s.Lander.MergeGit.Ahead(worktree, trunk, "HEAD")
	if err != nil {
		return "commits ahead unreadable: " + firstLine(err.Error())
	}
	var parts []string
	if ahead > 0 {
		parts = append(parts, fmt.Sprintf("%s ahead of %s", plural(ahead, "commit"), trunk))
	}
	if dirty != "" {
		parts = append(parts, "uncommitted changes")
	}
	return strings.Join(parts, ", ")
}

func (s *Service) notePreservedWorktree(threadID int64, repo, worktree, branch, reason, who string, hooks MigrateHooks) {
	log.Printf("threads: migrate #%d: preserved worktree %s (branch %s, %s): %s", threadID, worktree, branch, who, reason)
	if hooks.AddTodoOnce == nil {
		return
	}
	prefix := fmt.Sprintf("Preserved thread #%d worktree %s (", threadID, worktree)
	text := fmt.Sprintf("%sbranch %s: %s) after upgrading to co-worker %s; review, merge, or remove it",
		prefix, firstNonEmpty(branch, "detached"), cutReason(reason, 180), who)
	if _, err := hooks.AddTodoOnce(repo, prefix, text, "medium", "ccmux"); err != nil {
		log.Printf("threads: migrate #%d: preserved worktree to-do not filed on %s: %v", threadID, repo, err)
	}
}

func (s *Service) closeMigratedThread(th store.Thread, busName, worktree string, preserved bool) bool {
	note := "upgraded to co-worker " + busName
	if preserved {
		note += " (preserved worktree: " + worktree + ")"
	}
	th.State, th.Note, th.UpdatedAt = store.ThreadEnded, note, s.millis()
	if err := s.St.SaveThread(th); err != nil {
		log.Printf("threads: migrate #%d: thread row not marked ended: %v", th.ID, err)
		return false
	}
	return true
}

func (s *Service) finishMigratedSession(lead store.RunnerSession, busName string, hooks MigrateHooks) {
	if hooks.SyncSession != nil {
		updated, err := s.St.RunnerSession(lead.ID)
		if err != nil {
			log.Printf("threads: migrate #%d: session %s unreadable for sync: %v", lead.ThreadID, lead.ID, err)
		} else if updated != nil {
			hooks.SyncSession(*updated)
		}
	}
	if lead.Wanted == store.SessionRunning {
		if err := s.Sessions.RestartBetweenTurns(lead.ID); err != nil {
			log.Printf("threads: migrate: %s (%s) not queued for restart between turns: %v", lead.ID, busName, err)
		}
	}
	log.Printf("threads: migrate #%d: session %s upgraded to co-worker %s", lead.ThreadID, lead.ID, busName)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func cutReason(s string, max int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= max {
		return string(r)
	}
	return string(r[:max-1]) + "…"
}
