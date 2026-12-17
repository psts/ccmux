package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"ccmux.dev/ccmuxd/internal/store"
)

// The thread page's reader: one markdown file a session wrote or linked,
// read only. The person sits at another computer, so a file:// link is
// nothing to their browser; this is how it opens.
//
// What may be read is a short list of folders (sessiondocroots.go) the
// daemon works out from the session's own row. The asked path chooses a
// file in them and nothing else. Links are followed first and the answer
// checked after, both its folder and its .md ending: a walled session can
// plant a link in its worktree that points at a secret, and the daemon
// reads from outside the walls.

var (
	errDocGone    = errors.New("This file is gone")
	errDocWalled  = errors.New("This file is in the session's own /tmp. The session runs behind walls, so ccmux cannot see that folder")
	errDocOutside = errors.New("This file is outside the folders this session's documents are in, so it is not opened")
	errDocKind    = errors.New("Only markdown files (.md) open here")
	errDocLarge   = errors.New("This file is too large to show (over 5 MB)")
	errDocText    = errors.New("This file is not UTF-8 text")
)

var docStatus = map[error]int{
	errDocGone: http.StatusNotFound, errDocWalled: http.StatusNotFound,
	errDocOutside: http.StatusForbidden, errDocKind: http.StatusUnsupportedMediaType,
	errDocLarge: http.StatusRequestEntityTooLarge, errDocText: http.StatusUnsupportedMediaType,
}

// sessionDocView is one document. UserFacing is what Antigravity wrote of
// it in the metadata file beside it, absent where there is none.
type sessionDocView struct {
	Path       string `json:"path"` // as it was asked for, made absolute
	Name       string `json:"name"`
	Content    string `json:"content"`
	Size       int64  `json:"size"`
	ModifiedAt int64  `json:"modifiedAt"` // unix ms
	UserFacing *bool  `json:"userFacing,omitempty"`
}

// sessionDocument: GET /v1/sessions/{id}/document?path=...
func (s *Server) sessionDocument(w http.ResponseWriter, r *http.Request) {
	sess := s.sessionFolder(w, r, "document")
	if sess == nil {
		return
	}
	asked := r.URL.Query().Get("path")
	if asked == "" || strings.ContainsRune(asked, 0) {
		writeError(w, http.StatusBadRequest, "name a file: ?path=")
		return
	}
	view, err := s.readDocument(*sess, asked)
	if status, known := docStatus[err]; known {
		writeError(w, status, err.Error())
		return
	}
	if err != nil {
		log.Printf("sessions: a document of %s not read: %v", sess.ID, err)
		writeError(w, http.StatusInternalServerError, "The file could not be read")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) readDocument(sess store.RunnerSession, asked string) (sessionDocView, error) {
	path := s.docs.absolute(asked, sess.Cwd)
	if !isMarkdown(path) {
		return sessionDocView{}, errDocKind
	}
	roots := s.docRoots(sess)
	if !spelledIn(roots, path) {
		return sessionDocView{}, s.docs.unseen(sess, path)
	}
	root, rel, err := locate(roots, path)
	if err != nil {
		return sessionDocView{}, err
	}
	view := sessionDocView{Path: path, Name: filepath.Base(path)}
	b, fi, err := readIn(root.real, rel, maxFileBytes)
	if err != nil {
		return sessionDocView{}, err
	}
	if !utf8.Valid(b) {
		return sessionDocView{}, errDocText
	}
	view.Content, view.Size, view.ModifiedAt = string(b), int64(len(b)), fi.ModTime().UnixMilli()
	if root.brain {
		view.UserFacing = userFacing(root.real, rel)
	}
	return view, nil
}

func isMarkdown(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".md" || ext == ".markdown"
}

// within says whether path is dir or something in it, by name alone.
func within(dir, path string) bool {
	return dir != "" && (path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/"))
}

// spelledIn says whether path is spelled as something in one of the roots. A
// path that is not is refused on its name: nothing on the disk is asked, so
// the answer does not say whether it is there.
func spelledIn(roots []docRoot, path string) bool {
	for _, r := range roots {
		if within(r.dir, path) || within(r.real, path) {
			return true
		}
	}
	return false
}

// locate follows path's links and finds the root the real file is in. The
// folder and the ending are judged on the real file. Of nested roots the
// innermost counts.
func locate(roots []docRoot, path string) (docRoot, string, error) {
	real, err := realDoc(path)
	var best docRoot
	for _, r := range roots {
		if within(r.real, real) && len(r.real) > len(best.real) {
			best = r
		}
	}
	switch {
	case best.real == "":
		return docRoot{}, "", errDocOutside // also when it could not be followed: a link leads out
	case err != nil:
		return docRoot{}, "", err
	case !isMarkdown(real):
		return docRoot{}, "", errDocKind
	}
	rel, err := filepath.Rel(best.real, real)
	return best, rel, err
}

// realDoc is path with every link followed. For one that cannot be followed
// to its end it is where its nearest folder that can really is, with why:
// errDocGone when it is not there, the disk's own error otherwise (a folder
// the daemon may not enter is not a missing file). A link that leads
// nowhere is outside: where it points is not said to be missing.
func realDoc(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err == nil {
		return real, nil
	}
	for dir := path; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if fi, lerr := os.Lstat(dir); lerr == nil && fi.Mode()&fs.ModeSymlink != 0 {
			if _, serr := os.Stat(dir); serr != nil {
				return "", errDocOutside
			}
		}
		if real, rerr := filepath.EvalSymlinks(dir); rerr == nil {
			return real, goneOr(err)
		}
	}
	return "", goneOr(err)
}

// readIn reads the regular file rel of the folder dir, at most max bytes of
// it. It is opened through an os.Root, so a folder swapped for a link after
// the check cannot lead out of dir, and without waiting (a pipe called x.md
// would hold the request). The name must still be that same regular file
// once it is open: a link put in its place would open another file of dir,
// one that is not markdown.
func readIn(dir, rel string, max int64) ([]byte, fs.FileInfo, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, goneOr(err)
	}
	defer root.Close()
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, goneOr(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	at, err := root.Lstat(rel)
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(fi, at) {
		return nil, nil, errDocGone
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) > max {
		return nil, nil, errDocLarge
	}
	return b, fi, nil
}

func goneOr(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return errDocGone
	}
	return err
}

// userFacing is what Antigravity's <file>.metadata.json says: whether the
// document was written for the person. nil without a file that says.
func userFacing(dir, rel string) *bool {
	b, _, err := readIn(dir, rel+".metadata.json", 64<<10)
	if err != nil {
		return nil
	}
	var meta struct {
		UserFacing *bool `json:"userFacing"`
	}
	if json.Unmarshal(b, &meta) != nil {
		return nil
	}
	return meta.UserFacing
}
