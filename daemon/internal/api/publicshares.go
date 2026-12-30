package api

// Public shares: a saved dev hostname on the open internet for 24 hours
// (internal/publicshare has the rules, docs/public-shares.md the why).
//
//	POST   /v1/workspaces/{id}/hostnames/{name}/public  -> the share, starting
//	GET    /v1/public-shares/{id}/link                  -> {link}: the one answer with a share's secret
//	GET    /v1/public-shares                            -> {shares, origin}
//	DELETE /v1/public-shares/{id}                       ends one
//
// The first two are for a person on another device at the page's own
// address (personOf): what they do puts an app on the internet, so a session
// with the API token may not. Seeing the list and ending a share are gated
// by the API token like any route: closing one is always allowed.

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"ccmux.dev/ccmuxd/internal/publicshare"
	"ccmux.dev/ccmuxd/internal/store"
)

// SetPublicShares turns public shares on.
func (s *Server) SetPublicShares(d *publicshare.Desk) { s.publicShares = d }

func (s *Server) publicShareRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/workspaces/{id}/hostnames/{name}/public", s.shareRoute(s.byPerson(s.startShare)))
	mux.HandleFunc("GET /v1/public-shares/{id}/link", s.shareRoute(s.byPerson(s.shareLink)))
	mux.HandleFunc("GET /v1/public-shares", s.shareRoute(s.listShares))
	mux.HandleFunc("DELETE /v1/public-shares/{id}", s.shareRoute(s.stopShare))
}

// shareRoute answers what do returns, and lets no browser keep it.
func (s *Server) shareRoute(do func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.publicShares == nil {
			writeError(w, http.StatusServiceUnavailable, "public links are not available on this daemon")
			return
		}
		body, err := do(r)
		if err != nil {
			writeShareError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, body)
	}
}

// byPerson lets only a person through who is on another device, at the page.
func (s *Server) byPerson(do func(*http.Request, string) (any, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		if s.passkeys == nil {
			return nil, publicshare.ErrNoTailnet
		}
		c, err := s.personOf(r)
		if err != nil {
			return nil, err
		}
		return do(r, c.login)
	}
}

func writeShareError(w http.ResponseWriter, err error) {
	var no *refused
	if errors.As(err, &no) {
		refuse(w, no.status, no.code, no.msg)
		return
	}
	for known, status := range map[error]int{
		publicshare.ErrNotSetUp: http.StatusConflict, publicshare.ErrNoHostname: http.StatusNotFound, publicshare.ErrNoShare: http.StatusNotFound,
		publicshare.ErrNoTailnet: http.StatusServiceUnavailable, store.ErrShareOpen: http.StatusConflict,
	} {
		if errors.Is(err, known) {
			writeError(w, status, known.Error())
			return
		}
	}
	log.Printf("publicshare: %v", err)
	writeError(w, http.StatusInternalServerError, "the public links could not be read or saved: "+err.Error())
}

func (s *Server) startShare(r *http.Request, login string) (any, error) {
	return s.publicShares.Start(r.PathValue("id"), strings.ToLower(r.PathValue("name")), login)
}

func shareID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, publicshare.ErrNoShare
	}
	return id, nil
}

func (s *Server) shareLink(r *http.Request, _ string) (any, error) {
	id, err := shareID(r)
	if err != nil {
		return nil, err
	}
	link, err := s.publicShares.Link(id)
	return map[string]string{"link": link}, err
}

// listShares also says where Make public works: the page's own address.
func (s *Server) listShares(*http.Request) (any, error) {
	list, err := s.publicShares.List()
	if err != nil {
		return nil, err
	}
	origin := ""
	if s.passkeys != nil {
		origin = s.passkeys.Site().Origin
	}
	return map[string]any{"shares": list, "origin": origin}, nil
}

func (s *Server) stopShare(r *http.Request) (any, error) {
	id, err := shareID(r)
	if err != nil {
		return nil, err
	}
	return map[string]bool{"ok": true}, s.publicShares.Stop(id)
}

// hostnamesSaved ends the share of a name that was just changed or deleted,
// without waiting for the next sweep.
func (s *Server) hostnamesSaved() {
	if s.publicShares != nil {
		go s.publicShares.Sweep()
	}
}

// rejectShareSecret says why a request's client secret for public shares
// cannot be one ("" when it can, or is not in the request). It sits outside
// rejectSettings, which is frozen over the complexity cap.
func rejectShareSecret(req settingsRequest) string {
	if req.PublicShareClientSecret == nil {
		return ""
	}
	if v := strings.TrimSpace(*req.PublicShareClientSecret); v != "" && !publicshare.ValidSecret(v) {
		return "that is not a Tailscale OAuth client secret: it starts with tskey-client-"
	}
	return ""
}
