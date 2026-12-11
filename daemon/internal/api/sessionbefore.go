package api

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// maxTail caps a part budget a page asks for: past it a cut saves nothing.
const maxTail = 100000

// tailOf is a ?tail= or ?parts= value as a part budget: 0 for none or
// nonsense.
func tailOf(v string) int {
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	return min(n, maxTail)
}

// runnerSessionBefore: GET /v1/sessions/{id}/messages/before?turn=<id>&parts=<n>
// is the turns just above the turn called id, as the thread page reads them
// when the reader scrolls up: the newest n parts of them, to a safe cut
// (sessioncut.go), with earlier for what is still above, and the boot and
// seq of the snapshot they were read from. The page takes them only from
// the runner process it is reading. A turn the conversation does not hold
// is 409: the page reads it again from a fresh snapshot.
func (s *Server) runnerSessionBefore(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	turn, parts := q.Get("turn"), tailOf(q.Get("parts"))
	if turn == "" || parts == 0 {
		writeError(w, http.StatusBadRequest, "want turn=<turn id> and parts=<how many parts>")
		return
	}
	f, ok := s.readSnapshot(w, r)
	if !ok {
		return
	}
	body, err := cutBefore(f.Data, turn, parts)
	if errors.Is(err, errNoSuchTurn) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "the conversation could not be read: "+err.Error())
		return
	}
	f.T, f.Data = "before", body
	writeJSONZipped(w, r, f)
}

// writeJSONZipped is writeJSON gzipped for a client that takes it: a read
// of earlier turns is hundreds of kilobytes of JSON, a fifth of that zipped.
func writeJSONZipped(w http.ResponseWriter, r *http.Request, v any) {
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		writeJSON(w, http.StatusOK, v)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Add("Vary", "Accept-Encoding")
	w.WriteHeader(http.StatusOK)
	zw := gzip.NewWriter(w)
	_ = json.NewEncoder(zw).Encode(v)
	_ = zw.Close()
}
