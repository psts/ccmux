package api

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/repodocs"
	"ccmux.dev/ccmuxd/internal/store"
)

const (
	recentDocsLimit   = 10
	recentHeadBytes   = 2048
	plansRecentWindow = 14 * 24 * time.Hour
)

// recentDocView is one unsaved markdown document found in a workspace
// session's private brain, scratchpad, or plans folder.
type recentDocView struct {
	SessionID  string `json:"sessionId"`
	Path       string `json:"path"`
	Name       string `json:"name"`
	Title      string `json:"title"`
	Source     string `json:"source"`
	ModifiedAt int64  `json:"modifiedAt"`
	Size       int64  `json:"size"`
}

func (s *Server) recentSessionDocs(ws *model.Workspace, repoDocsDir string) []recentDocView {
	sessions := s.activeWorkspaceSessions(ws.ID)
	if len(sessions) == 0 {
		return []recentDocView{}
	}
	docsReal := realOr(repoDocsDir)
	seen := map[string]bool{}
	var out []recentDocView
	for _, sess := range sessions {
		for _, r := range s.docs.ownFolders(sess) {
			source := "scratchpad"
			if r.brain {
				source = "brain"
			}
			out = append(out, scanRecentRoot(r, sess.ID, source, docsReal, time.Time{}, seen)...)
		}
	}
	if s.docs.Home != "" {
		plansDir := filepath.Join(s.docs.Home, ".claude", "plans")
		if r, ok := s.docs.root(plansDir); ok {
			cutoff := time.Now().Add(-plansRecentWindow)
			owner := leadOrFirstSessionID(sessions)
			out = append(out, scanRecentRoot(r, owner, "plans", docsReal, cutoff, seen)...)
		}
	}
	sortRecentDocs(out)
	if len(out) > recentDocsLimit {
		out = out[:recentDocsLimit]
	}
	if out == nil {
		return []recentDocView{}
	}
	return out
}

func (s *Server) activeWorkspaceSessions(wsID string) []store.RunnerSession {
	if s.runnerRows == nil {
		return nil
	}
	rows, err := s.runnerRows.RunnerSessions()
	if err != nil {
		return nil
	}
	var out []store.RunnerSession
	for _, row := range rows {
		if row.WorkspaceID != wsID || row.Wanted == store.SessionDone {
			continue
		}
		if row.Kind == store.SessionLead || row.Kind == store.SessionCoworker || row.Kind == store.SessionPlanner {
			out = append(out, row)
		}
	}
	return out
}

func leadOrFirstSessionID(sessions []store.RunnerSession) string {
	for _, s := range sessions {
		if s.Kind == store.SessionLead {
			return s.ID
		}
	}
	return sessions[0].ID
}

func scanRecentRoot(r docRoot, sessionID, source, excludeDir string, cutoff time.Time, seen map[string]bool) []recentDocView {
	root, err := os.OpenRoot(r.real)
	if err != nil {
		return nil
	}
	defer root.Close()
	var out []recentDocView
	walkRecentDir(root, r, ".", sessionID, source, excludeDir, cutoff, seen, &out)
	return out
}

func walkRecentDir(root *os.Root, r docRoot, rel, sessionID, source, excludeDir string, cutoff time.Time, seen map[string]bool, out *[]recentDocView) {
	f, err := root.Open(rel)
	if err != nil {
		return
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		childRel := name
		if rel != "." {
			childRel = filepath.Join(rel, name)
		}
		if e.Type().IsDir() {
			if r.brain && name == "scratch" {
				continue
			}
			walkRecentDir(root, r, childRel, sessionID, source, excludeDir, cutoff, seen, out)
			continue
		}
		if doc, ok := recentFileItem(root, r, childRel, sessionID, source, excludeDir, cutoff, seen); ok {
			*out = append(*out, doc)
		}
	}
}

func recentFileItem(root *os.Root, r docRoot, rel, sessionID, source, excludeDir string, cutoff time.Time, seen map[string]bool) (recentDocView, bool) {
	if !isMarkdown(rel) {
		return recentDocView{}, false
	}
	realPath := filepath.Join(r.real, rel)
	if seen[realPath] || within(excludeDir, realPath) {
		return recentDocView{}, false
	}
	if r.brain {
		if uf := userFacing(r.real, rel); uf != nil && !*uf {
			return recentDocView{}, false
		}
	}
	head, fi, ok := readRecentHead(root, rel)
	if !ok {
		return recentDocView{}, false
	}
	if !cutoff.IsZero() && fi.ModTime().Before(cutoff) {
		return recentDocView{}, false
	}
	seen[realPath] = true
	meta := repodocs.ParseFrontmatter(head, filepath.Base(rel), fi.ModTime())
	return recentDocView{
		SessionID:  sessionID,
		Path:       filepath.Join(r.dir, rel),
		Name:       filepath.Base(rel),
		Title:      meta.Title,
		Source:     source,
		ModifiedAt: fi.ModTime().UnixMilli(),
		Size:       fi.Size(),
	}, true
}

func readRecentHead(root *os.Root, rel string) ([]byte, fs.FileInfo, bool) {
	at, err := root.Lstat(rel)
	if err != nil || !at.Mode().IsRegular() {
		return nil, nil, false
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, at) {
		return nil, nil, false
	}
	head, err := io.ReadAll(io.LimitReader(f, recentHeadBytes))
	if err != nil {
		return nil, nil, false
	}
	return head, fi, true
}

func sortRecentDocs(list []recentDocView) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].ModifiedAt != list[j].ModifiedAt {
			return list[i].ModifiedAt > list[j].ModifiedAt
		}
		return list[i].Path < list[j].Path
	})
}
