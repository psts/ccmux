package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func attach(s *Server, session, name string, body []byte) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/v1/sessions/"+session+"/attachments?name="+name, bytes.NewReader(body)))
	return w
}

func TestAnAttachedFileIsStoredInTheMediaFolderAndNotServed(t *testing.T) {
	s, f := mediaServer(t)
	pdf := []byte("%PDF-1.4 not really")
	w := attach(s, "s1", "Report%20Q3.PDF", pdf)
	var out struct{ Name, Path string }
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusCreated || !strings.HasSuffix(out.Name, ".pdf") || out.Path != filepath.Join(f.mediaDir, out.Name) {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	if got, _ := os.ReadFile(out.Path); !bytes.Equal(got, pdf) {
		t.Fatalf("stored bytes: %q", got)
	}
	// A session writes its own media folder: a file in it must never be
	// served from the daemon's origin, where an .html would run as a page.
	if got := callSessions(t, s, "GET", "/v1/sessions/s1/media/"+out.Name, ""); got.Code != http.StatusNotFound {
		t.Fatalf("an attached file was served: %d", got.Code)
	}
}

func TestAnAttachedFileKeepsOnlyASafeExtension(t *testing.T) {
	for name, want := range map[string]string{
		"notes.md": ".md", "a.tar.gz": ".gz", "page.HTML": ".html", "noext": ".bin",
		"x.../../etc": ".bin", "x.has space": ".bin", "x.waytoolongextension": ".bin", "": ".bin",
	} {
		if got := fileExt(name); got != want {
			t.Errorf("fileExt(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestAnEmptyOrTooLargeFileIsRefused(t *testing.T) {
	s, _ := mediaServer(t)
	if w := attach(s, "s1", "a.md", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("empty: %d %s", w.Code, w.Body)
	}
	if w := attach(s, "s1", "a.pdf", make([]byte, maxSessionFileBytes+1)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large: %d %s", w.Code, w.Body)
	}
}
