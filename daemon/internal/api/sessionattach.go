package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
)

// A runner session's attached files: anything that is not a picture (a
// PDF, a markdown file, a spreadsheet). A picture goes to Claude inside the
// prompt (sessionmedia.go); a file is too varied for that, so it is stored
// in the session's media folder and the page tells Claude its name and
// where it is. Claude opens it with its Read tool, which reads PDFs, text
// and notebooks, a page range at a time when a PDF is long, and the runner
// lets Read into that folder without a card (claudeserve/media.mjs
// inMedia). A walled session writes its media folder (runner/sessionwalls.go),
// so the path is there behind walls too.
//
// These files are never served back. A session can write its own media
// folder, and a stored .html or .svg served from the daemon's origin would
// run as a page with the lens's cookie; the page shows a file's name only.

// maxSessionFileBytes is the most one attached file may be. Read takes a
// long PDF a range of pages at a time, so size is not Claude's limit; this
// one keeps a mistaken upload from filling the disk.
const maxSessionFileBytes = 50 << 20

// fileExtRE is the shape a stored file's extension must have; anything else
// is stored as .bin. The extension stays because Read decides how to read
// a file (as a PDF, a notebook, text) by it.
var fileExtRE = regexp.MustCompile(`^[a-z0-9]{1,10}$`)

// fileExt is the extension a file called name is stored with, dot included.
func fileExt(name string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	if !fileExtRE.MatchString(ext) {
		return ".bin"
	}
	return "." + ext
}

// uploadRunnerFile: POST /v1/sessions/{id}/attachments?name=<file's own name>,
// the body the file's bytes. 201 {name, path}: path is where Claude reads
// it, which the page puts in the prompt.
func (s *Server) uploadRunnerFile(w http.ResponseWriter, r *http.Request) {
	if !s.runnersReady(w) {
		return
	}
	id := r.PathValue("id")
	if sess, err := s.runnerRows.RunnerSession(id); sess == nil {
		writeRunnerError(w, orNoRunner(err))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSessionFileBytes)
	b, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the file is over %d MB, the most that is attached", maxSessionFileBytes>>20))
			return
		}
		writeError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	if len(b) == 0 {
		writeError(w, http.StatusBadRequest, "the file is empty")
		return
	}
	dir := s.runners.MediaDir(id)
	name, err := storeSessionImage(dir, b, fileExt(r.URL.Query().Get("name")))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the file was not stored: "+err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"name": name, "path": filepath.Join(dir, name)})
}
