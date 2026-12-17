package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"ccmux.dev/ccmuxd/internal/store"
)

// The folders a session's documents may be read from (sessiondoc.go). They
// come from the session's row and this host's own layout, never from what
// the page sends:
//
//   - the session's cwd and its worktree
//   - its repo's main folder, and that repo's other worktrees
//   - its own Antigravity brain folders, one per conversation it had
//   - the scratchpads of its own Claude conversations
//   - ~/.claude/plans
//   - its window's shared folder
//
// Never all of home, all of brain/ or all of /tmp: a root that is home, a
// folder above it or a temp folder is left out (a plain session may run
// in home).

// DocPlaces is where on this host the documents outside a repo are.
type DocPlaces struct {
	Home      string // the person's home
	ClaudeTmp string // Claude Code's /tmp/claude-<uid>
	// States are the runner's state files of a session, one per conversation
	// or one for all of them: they name its Antigravity conversations.
	States func(store.RunnerSession) []string
	// Walled says whether a session runs behind walls, with a /tmp of its own.
	Walled func(sessionID string) bool
}

// SetDocPlaces tells the document route where this host keeps documents.
// Without it only the session's folders, its repo and the window's shared
// folder open.
func (s *Server) SetDocPlaces(p DocPlaces) { s.docs = p }

// docRoot is one allowed folder: as it is spelled, and where it really is.
type docRoot struct {
	dir, real string
	brain     bool // an Antigravity brain folder, with metadata files in it
}

// convRE is a conversation's id. It becomes a folder's name here, and an
// Antigravity one is read from a file the session's own runner writes.
var convRE = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// absolute is a path as the page sends it, made absolute: ~ is home, and a
// relative one is from the session's folder.
func (p DocPlaces) absolute(asked, cwd string) string {
	if rest, ok := strings.CutPrefix(asked, "~/"); ok && p.Home != "" {
		return filepath.Join(p.Home, rest)
	}
	if !filepath.IsAbs(asked) {
		return filepath.Join(cwd, asked)
	}
	return filepath.Clean(asked)
}

// unseen is the answer for a path in none of the roots: refused, or, for
// the session's own folder or scratchpad, gone (the folder is not there, so
// it was no root: a task's worktree goes when the task has merged) or out of
// sight behind the walls.
func (p DocPlaces) unseen(sess store.RunnerSession, path string) error {
	for _, dir := range []string{sess.Cwd, sess.Worktree} {
		if !filepath.IsAbs(dir) || !within(filepath.Clean(dir), path) {
			continue
		}
		if _, err := filepath.EvalSymlinks(dir); err != nil {
			return goneOr(err)
		}
	}
	if !p.ownScratchpad(sess, path) {
		return errDocOutside
	}
	if p.Walled != nil && p.Walled(sess.ID) {
		return errDocWalled
	}
	return errDocGone
}

// ownScratchpad says, by its name alone, whether path is in a scratchpad of
// one of the session's conversations: <tmp>/<project>/<conversation>/scratchpad/...
func (p DocPlaces) ownScratchpad(sess store.RunnerSession, path string) bool {
	if p.ClaudeTmp == "" || !within(p.ClaudeTmp, path) {
		return false
	}
	seg := strings.Split(strings.TrimPrefix(path, p.ClaudeTmp+"/"), "/")
	if len(seg) < 4 || seg[2] != "scratchpad" {
		return false
	}
	for _, conv := range conversationsOf(sess) {
		if seg[1] == conv {
			return true
		}
	}
	return false
}

// conversationsOf is every Claude conversation the session had and still
// names: the one it runs, its first, and those its clean starts left.
func conversationsOf(sess store.RunnerSession) []string {
	out := []string{}
	for _, id := range append([]string{sess.ConversationID(), sess.ID}, leftIDs(sess)...) {
		if convRE.MatchString(id) {
			out = append(out, id)
		}
	}
	return out
}

func leftIDs(sess store.RunnerSession) []string {
	out := make([]string, 0, len(sess.Left))
	for _, l := range sess.Left {
		out = append(out, l.ID)
	}
	return out
}

// docRoots is the folders sess's documents may be read from, those that are
// there.
func (s *Server) docRoots(sess store.RunnerSession) []docRoot {
	dirs := []string{sess.Cwd, sess.Worktree}
	dirs = append(dirs, s.repoFolders(sess)...)
	dirs = append(dirs, s.sharedOf(sess.WorkspaceID))
	if s.docs.Home != "" {
		dirs = append(dirs, filepath.Join(s.docs.Home, ".claude", "plans"))
	}
	var out []docRoot
	for _, dir := range dirs {
		if r, ok := s.docs.root(dir); ok {
			out = append(out, r)
		}
	}
	return append(out, s.docs.ownFolders(sess)...)
}

// root is dir as a root, unless it is not there or too wide to be one.
func (p DocPlaces) root(dir string) (docRoot, bool) {
	if !filepath.IsAbs(dir) {
		return docRoot{}, false
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil && goneOr(err) != errDocGone {
		log.Printf("sessions: %s not followed, so documents in it are not opened: %v", dir, err)
	}
	if err != nil || p.tooWide(real) {
		return docRoot{}, false
	}
	return docRoot{dir: filepath.Clean(dir), real: real}, true
}

// tooWide says dir holds far more than a session's documents: it is, or is
// above, the person's home, the folder of every brain, or a temp folder.
func (p DocPlaces) tooWide(dir string) bool {
	wide := []string{os.TempDir(), "/tmp", p.ClaudeTmp}
	if p.Home != "" {
		wide = append(wide, p.Home, p.brains())
	}
	for _, w := range wide {
		if w == "" {
			continue
		}
		if real, err := filepath.EvalSymlinks(w); err == nil {
			w = real
		}
		if within(dir, w) {
			return true
		}
	}
	return dir == "/"
}

func (p DocPlaces) brains() string {
	return filepath.Join(p.Home, ".gemini", "antigravity-cli", "brain")
}

// ownFolders is the session's brain folders and scratchpads. A session can
// write near both, so a folder that is a link, or under one, is no root:
// it would make a root of whatever it points at.
func (p DocPlaces) ownFolders(sess store.RunnerSession) []docRoot {
	var out []docRoot
	if p.Home != "" {
		for _, id := range p.brainIDs(sess) {
			if r, ok := plainFolder(p.brains(), id); ok {
				r.brain = true
				out = append(out, r)
			}
		}
	}
	if p.ClaudeTmp == "" {
		return out
	}
	for _, conv := range conversationsOf(sess) {
		found, _ := filepath.Glob(filepath.Join(p.ClaudeTmp, "*", conv, "scratchpad"))
		for _, dir := range found {
			if r, ok := plainFolder(p.ClaudeTmp, strings.TrimPrefix(dir, p.ClaudeTmp+"/")); ok {
				out = append(out, r)
			}
		}
	}
	return out
}

// plainFolder is base/rel as a root when no part of rel is a link.
func plainFolder(base, rel string) (docRoot, bool) {
	dir := filepath.Join(base, rel)
	top, err := filepath.EvalSymlinks(base)
	if err != nil {
		return docRoot{}, false
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != filepath.Join(top, rel) {
		return docRoot{}, false
	}
	return docRoot{dir: dir, real: real}, true
}

// brainIDs is the session's Antigravity conversations, from its runner's
// state files (runnerstate.mjs acpSessions). The folder brain/<id> carries
// that same id. A file that cannot be read names none.
func (p DocPlaces) brainIDs(sess store.RunnerSession) []string {
	if p.States == nil {
		return nil
	}
	var out []string
	for _, file := range p.States(sess) {
		b, _, err := readIn(filepath.Dir(file), filepath.Base(file), maxFileBytes)
		if err != nil {
			if !errors.Is(err, errDocGone) {
				log.Printf("sessions: %s: its Antigravity folders are not known: %v", sess.ID, err)
			}
			continue
		}
		var state struct {
			ACPSessions map[string]string `json:"acpSessions"`
		}
		if json.Unmarshal(b, &state) != nil {
			continue
		}
		for _, id := range state.ACPSessions {
			if convRE.MatchString(id) {
				out = append(out, id)
			}
		}
	}
	return out
}

// sharedOf is the shared folder of the workspace's window, "" for none.
func (s *Server) sharedOf(wsID string) string {
	win, ok, err := s.windowOfWorkspace(wsID)
	if err != nil {
		log.Printf("sessions: the window of workspace %s not read, so documents in its shared folder are refused: %v", wsID, err)
		return ""
	}
	if !ok {
		return ""
	}
	return s.sharedDirOf(win)
}

// repoFolders is the main folder of the session's repo and the repo's
// worktrees. The repo is the workspace's and the row's, never the one git
// names from inside the session's folder: a session can rewrite its own
// worktree's .git file to name another.
func (s *Server) repoFolders(sess store.RunnerSession) []string {
	repo := sess.Repo
	if ws := s.mgr.Workspace(sess.WorkspaceID); ws != nil {
		repo = ws.RepoPath
	}
	if repo == "" {
		return nil
	}
	main, err := s.todoKeys.Of(repo)
	if err != nil {
		log.Printf("sessions: the repo of %s not read, only its own folder is searched for documents: %v", sess.ID, err)
		return []string{repo}
	}
	return append([]string{repo, main}, worktreesOf(main)...)
}

// worktreesOf is the worktrees of the repo in main. A listed folder counts
// only when its own .git file points back into this repo: where a worktree
// is, git reads from a file in the repo's .git that the session working in
// that worktree can write.
func worktreesOf(main string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), commitsWait)
	defer cancel()
	out, err := git(ctx, main, "worktree", "list", "--porcelain")
	if err != nil {
		if !errors.Is(err, errNotRepo) {
			log.Printf("sessions: the worktrees of %s not listed, so documents in them are refused: %v", main, err)
		}
		return nil // the main folder is still there
	}
	entries := filepath.Join(realOr(main), ".git", "worktrees")
	var dirs []string
	for _, line := range strings.Split(string(out), "\n") {
		dir, ok := strings.CutPrefix(line, "worktree ")
		if ok && pointsInto(dir, entries) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

func realOr(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

// pointsInto says whether dir's .git file names an entry of entries.
func pointsInto(dir, entries string) bool {
	b, _, err := readIn(dir, ".git", 4<<10)
	if err != nil {
		return false
	}
	to, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
	return ok && filepath.Dir(realOr(to)) == entries
}
