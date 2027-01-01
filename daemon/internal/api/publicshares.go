package api

// Public shares: a saved dev hostname on the open internet for 24 hours
// (internal/publicshare has the rules, docs/public-shares.md the why).
//
//	POST   /v1/workspaces/{id}/hostnames/{name}/public  -> the share, starting
//	GET    /v1/public-shares/{id}/link                  -> {link}: the one answer with a share's secret
//	GET    /v1/public-shares                            -> {shares, origins}
//	DELETE /v1/public-shares/{id}                       ends one
//
// The first two are for a person on another device at one of the page's own
// addresses (sharer): what they do puts an app on the internet, so a session
// with the API token may not. Seeing the list and ending a share are gated
// by the API token like any route: closing one is always allowed.

import (
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"ccmux.dev/ccmuxd/internal/publicshare"
	"ccmux.dev/ccmuxd/internal/store"
)

// SetPublicShares turns public shares on.
func (s *Server) SetPublicShares(d *publicshare.Desk) { s.publicShares = d }

// shareOrigins are the addresses of the page where a share is made and its
// link read: the lens under its dev name first, as people use that one, then
// the daemon's own on the tailnet. The dev name can be trusted because only
// a person on another device moves it (mayMoveLens).
func (s *Server) shareOrigins() ([]string, error) {
	all := []string{}
	name, domain, err := s.mgr.LensAddress()
	if err != nil {
		return nil, err
	}
	if name != "" && domain != "" {
		all = append(all, "https://"+name+"."+domain)
	}
	if s.passkeys != nil && s.passkeys.Site().ID != "" {
		all = append(all, s.passkeys.Site().Origin)
	}
	return all, nil
}

// mayMoveLens refuses a save that changes where the lens is served, unless a
// person on another device sends it: a session could otherwise put its own
// app's page at the lens's address. The page's origin is not asked for here,
// as crossOrigin has refused every other page by now.
func (s *Server) mayMoveLens(w http.ResponseWriter, r *http.Request, req settingsRequest) bool {
	if req.LensHostname == nil && req.DevDomain == nil {
		return true
	}
	name, domain, err := s.mgr.LensAddress()
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	moves := func(to *string, from string) bool {
		return to != nil && strings.ToLower(strings.TrimSpace(*to)) != from
	}
	if !moves(req.LensHostname, name) && !moves(req.DevDomain, domain) {
		return true
	}
	if _, err := s.away(r); err != nil {
		writeShareError(w, err)
		return false
	}
	return true
}

// sharer is the login of a person on another device, at one of
// shareOrigins. Keys and passkeys are stricter (personOf): a passkey belongs
// to one name. A browser names no origin on a read, so there the address
// asked is what counts: another site cannot read the answer.
func (s *Server) sharer(r *http.Request) (string, error) {
	login, err := s.away(r)
	if err != nil {
		return "", err
	}
	from := r.Header.Get("Origin")
	if r.Method == http.MethodGet {
		from = "https://" + strings.ToLower(r.Host)
	}
	all, err := s.shareOrigins()
	if err != nil {
		return "", err
	}
	if len(all) == 0 {
		return "", publicshare.ErrNoTailnet
	}
	if !slices.Contains(all, from) {
		return "", &refused{http.StatusForbidden, codeWrongAddress, "this works only on the page at " + strings.Join(all, " or ")}
	}
	return login, nil
}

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

// byPerson lets only a sharer through.
func (s *Server) byPerson(do func(*http.Request, string) (any, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		login, err := s.sharer(r)
		if err != nil {
			return nil, err
		}
		return do(r, login)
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

// listShares also says where Make public works.
func (s *Server) listShares(*http.Request) (any, error) {
	list, err := s.publicShares.List()
	if err != nil {
		return nil, err
	}
	origins, err := s.shareOrigins()
	return map[string]any{"shares": list, "origins": origins}, err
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
