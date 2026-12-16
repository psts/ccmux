package api

// Copy and Show on the Keys page: a person gets a stored key's value after
// a touch on one of their passkeys (internal/passkeys has the rules).
//
//	GET    /v1/passkeys                  {login, origin, device, devices, msLeft}: the caller's own
//	POST   /v1/passkeys/register/start   {publicKey}: what the browser makes a passkey from
//	POST   /v1/passkeys/register/finish  {label, response} -> {device}
//	POST   /v1/passkeys/unlock/start     {publicKey}: what the browser asks for a touch with
//	POST   /v1/passkeys/unlock/finish    {response} -> {msLeft}, and the cookie that is the unlock
//	POST   /v1/passkeys/lock             ends this browser's unlock
//	DELETE /v1/passkeys/{id}             removes one of the caller's own
//	POST   /v1/keys/{id}/reveal          {for: "copy" | "show"} -> {value}
//	POST   /v1/passkeys/reset            {login} -> {removed}: for a lost device, on the server
//
// All but the last are for a key person: a login the tailnet vouches for,
// on another device than this machine. Both are asked. A session holds the
// API token while the sandbox is off, and the tailnet vouches for this
// host's own address, so neither of those alone may open any of this.
// canRevealSecrets (llmkey.go) is too weak here for the same reason: it
// takes the owner over loopback.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/passkeys"
)

// SetPasskeys turns passkeys on. site is the daemon's https address on the
// tailnet, asked at each use.
func (s *Server) SetPasskeys(st passkeys.Store, site func() passkeys.Site) {
	s.passkeys = &passkeys.Desk{Store: st, Site: site}
}

func (s *Server) passkeyRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/passkeys", s.personRoute(s.myPasskeys))
	mux.HandleFunc("POST /v1/passkeys/register/start", s.personRoute(s.startPasskey))
	mux.HandleFunc("POST /v1/passkeys/register/finish", s.personRoute(s.finishPasskey))
	mux.HandleFunc("POST /v1/passkeys/unlock/start", s.personRoute(s.startUnlock))
	mux.HandleFunc("POST /v1/passkeys/unlock/finish", s.personRoute(s.finishUnlock))
	mux.HandleFunc("POST /v1/passkeys/lock", s.personRoute(s.lockKeys))
	mux.HandleFunc("DELETE /v1/passkeys/{id}", s.personRoute(s.removePasskey))
	mux.HandleFunc("POST /v1/keys/{id}/reveal", s.personRoute(s.revealKey))
	mux.HandleFunc("POST /v1/passkeys/reset", s.resetPasskeys)
}

// The codes of a refusal that is not the passkeys' own: the page says each
// in a line of its own.
const (
	codeThisMachine  = "this-machine"
	codeUnknown      = "not-vouched"
	codeWrongAddress = "wrong-address"
)

// personCall is a request of a key person: who, the unlock their browser
// holds ("" for none), and the kind of device it runs on.
type personCall struct{ login, grant, device string }

// grantCookie holds an unlock. "__Host-" makes a browser keep it to this
// very host name over https, so no other name of the tailnet can set it.
const grantCookie = "__Host-ccmux_unlock"

// personRoute lets a key person through to do, and answers what do returns.
// No answer may be kept by a browser: one of them is a value.
func (s *Server) personRoute(do func(http.ResponseWriter, *http.Request, personCall) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !s.keysReady(w) || !s.passkeysReady(w) {
			return
		}
		login, ok := s.away(w, r)
		if !ok || !s.fromThePage(w, r) {
			return
		}
		c := personCall{login: login, device: deviceKind(r.UserAgent())}
		if k, err := r.Cookie(grantCookie); err == nil {
			c.grant = k.Value
		}
		body, err := do(w, r, c)
		if err != nil {
			writePasskeyError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, body)
	}
}

func (s *Server) passkeysReady(w http.ResponseWriter) bool {
	if s.passkeys == nil {
		writeError(w, http.StatusServiceUnavailable, "passkeys are not available on this daemon")
	}
	return s.passkeys != nil
}

func refuse(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// away is the login of a key person, and refuses everyone else. A host that
// cannot read its own addresses cannot tell its own callers, so then
// nobody passes.
func (s *Server) away(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.own.local(r.RemoteAddr) || !s.own.known() {
		refuse(w, http.StatusForbidden, codeThisMachine, "not from the daemon's own machine: open ccmux on another device to copy or show a key")
		return "", false
	}
	id := s.resolveIdentity(r)
	if !id.Verified {
		refuse(w, http.StatusForbidden, codeUnknown, "only someone the tailnet knows may copy or show a key")
		return "", false
	}
	return id.Login, true
}

// fromThePage refuses a request that changes or reveals something unless it
// comes from the page at the daemon's own https address: another name on
// the tailnet may count as the same site to a browser, which then sends the
// cookie along. A read is let through: it holds nothing of worth, and a
// browser names no origin on one.
func (s *Server) fromThePage(w http.ResponseWriter, r *http.Request) bool {
	site := s.passkeys.Site()
	if site.ID == "" {
		refuse(w, http.StatusServiceUnavailable, passkeys.NoSite, "this daemon has no https address on the tailnet, which passkeys need")
		return false
	}
	if r.Method == http.MethodGet || r.Header.Get("Origin") == site.Origin {
		return true
	}
	refuse(w, http.StatusForbidden, codeWrongAddress, "this works only on the page at "+site.Origin)
	return false
}

func writePasskeyError(w http.ResponseWriter, err error) {
	var p *passkeys.Problem
	if !errors.As(err, &p) {
		writeKeyError(w, err)
		return
	}
	status, ok := map[string]int{
		passkeys.Locked: http.StatusUnauthorized, passkeys.None: http.StatusConflict, passkeys.Taken: http.StatusConflict,
		passkeys.Missing: http.StatusNotFound, passkeys.NoSite: http.StatusServiceUnavailable,
	}[p.Code]
	if !ok {
		status = http.StatusBadRequest
	}
	refuse(w, status, p.Code, p.Msg)
}

// deviceKind is what a browser says it runs on. It is for the use log and
// as a first guess at a device's name, never for a decision.
func deviceKind(agent string) string {
	for _, k := range [][2]string{{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Macintosh", "Mac"}, {"Windows", "Windows PC"}, {"CrOS", "Chromebook"}, {"Linux", "Linux PC"}} {
		if strings.Contains(agent, k[0]) {
			return k[1]
		}
	}
	return "Device"
}

func msLeft(until time.Time) int64 { return max(0, time.Until(until).Milliseconds()) }

func (s *Server) myPasskeys(_ http.ResponseWriter, _ *http.Request, c personCall) (any, error) {
	list, err := s.passkeys.List(c.login)
	if err != nil {
		return nil, err
	}
	var left int64
	if g, ok := s.passkeys.Unlocked(c.login, c.grant); ok {
		left = msLeft(g.Until)
	}
	return map[string]any{"login": c.login, "origin": s.passkeys.Site().Origin, "device": c.device, "devices": list, "msLeft": left}, nil
}

func (s *Server) startPasskey(_ http.ResponseWriter, _ *http.Request, c personCall) (any, error) {
	return s.passkeys.StartRegister(c.login, c.grant)
}

func (s *Server) finishPasskey(_ http.ResponseWriter, r *http.Request, c personCall) (any, error) {
	var in struct {
		Label    string
		Response json.RawMessage
	}
	if err := readKeyBody(r, &in); err != nil {
		return nil, err
	}
	p, err := s.passkeys.FinishRegister(c.login, c.grant, in.Label, in.Response)
	if err != nil {
		return nil, err
	}
	s.tellOfPasskeys(fmt.Sprintf("%s added a passkey: %s. It can copy and show the keys in ccmux.", c.login, p.Label))
	return map[string]any{"device": p}, nil
}

func (s *Server) startUnlock(_ http.ResponseWriter, _ *http.Request, c personCall) (any, error) {
	return s.passkeys.StartUnlock(c.login)
}

func (s *Server) finishUnlock(w http.ResponseWriter, r *http.Request, c personCall) (any, error) {
	var in struct{ Response json.RawMessage }
	if err := readKeyBody(r, &in); err != nil {
		return nil, err
	}
	g, err := s.passkeys.FinishUnlock(c.login, c.grant, in.Response)
	if err != nil {
		return nil, err
	}
	setGrantCookie(w, g.Value, int(passkeys.UnlockedFor.Seconds()))
	return map[string]any{"msLeft": msLeft(g.Until)}, nil
}

// setGrantCookie gives a browser its unlock; a maxAge below 0 takes it back.
func setGrantCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: grantCookie, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
}

func (s *Server) lockKeys(w http.ResponseWriter, _ *http.Request, c personCall) (any, error) {
	s.passkeys.Lock(c.grant)
	setGrantCookie(w, "", -1)
	return map[string]any{"msLeft": 0}, nil
}

func (s *Server) removePasskey(_ http.ResponseWriter, r *http.Request, c personCall) (any, error) {
	p, err := s.passkeys.Remove(c.login, c.grant, r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	s.tellOfPasskeys(fmt.Sprintf("%s removed a passkey: %s.", c.login, p.Label))
	return map[string]any{"removed": p.ID}, nil
}

// revealKey is the one answer to a page that holds a value.
func (s *Server) revealKey(_ http.ResponseWriter, r *http.Request, c personCall) (any, error) {
	g, ok := s.passkeys.Unlocked(c.login, c.grant)
	if !ok {
		return nil, &passkeys.Problem{Code: passkeys.Locked, Msg: "use your passkey first"}
	}
	id, err := keyID(r)
	if err != nil {
		return nil, err
	}
	var in struct{ For string }
	if err := readKeyBody(r, &in); err != nil {
		return nil, err
	}
	value, err := s.keys.book.Reveal(id, in.For, c.login, revealedOn(c.device, g.Label))
	if err != nil {
		return nil, err
	}
	return map[string]string{"value": string(value)}, nil
}

// revealedOn names a device for the use log. One passkey may be on several
// devices (iCloud Keychain shares it), so the log has both: what the browser
// says it runs on, and the passkey's name where that is another.
func revealedOn(device, label string) string {
	if strings.EqualFold(device, label) {
		return label
	}
	return device + ", passkey " + label
}

// resetPasskeys is `ccmuxd passkeys reset LOGIN`, run on the server for a
// lost device. It wants the API token as a bearer token, which no page can
// be made to send; a session outside the sandbox's walls can read it.
func (s *Server) resetPasskeys(w http.ResponseWriter, r *http.Request) {
	if !s.passkeysReady(w) {
		return
	}
	if !s.own.local(r.RemoteAddr) || !s.isKey(bearerToken(r)) {
		writeError(w, http.StatusForbidden, "run `ccmuxd passkeys reset LOGIN` on the daemon's own machine")
		return
	}
	var in struct{ Login string }
	if err := readKeyBody(r, &in); err != nil {
		writePasskeyError(w, err)
		return
	}
	n, err := s.passkeys.Reset(in.Login)
	if err != nil {
		writePasskeyError(w, err)
		return
	}
	if n > 0 {
		s.tellOfPasskeys(fmt.Sprintf("All passkeys of %s (%d) were removed on the server. Their next one needs no touch.", in.Login, n))
	}
	writeJSON(w, http.StatusOK, map[string]int64{"removed": n})
}

// passkeyPushFor is how long the push about a passkey may take.
const passkeyPushFor = 30 * time.Second

// tellOfPasskeys logs a change of somebody's passkeys and pushes it to
// every device that is subscribed, whoever's: a passkey nobody asked for is
// how someone else would get at the keys. It goes out on its own, so the
// caller cannot stop it by hanging up.
func (s *Server) tellOfPasskeys(what string) {
	log.Printf("passkeys: %s", what)
	if s.sender == nil || s.pushStore == nil {
		log.Printf("passkeys: nobody was told by push: it is not set up on this daemon")
		return
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d", what, time.Now().UnixNano()))
	id := "pk" + hex.EncodeToString(sum[:15]) // its own, so it replaces no other alert
	body, _ := json.Marshal(pushPayload{Title: "ccmux passkeys", Body: what + " Not expected? Look at Settings, Keys.", Tag: id, URL: "/threads.html", State: "page"})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), passkeyPushFor)
		defer cancel()
		if sent := s.pushToAll(ctx, "", body, id, "passkeys", nil); sent == 0 {
			log.Printf("passkeys: no device took the push about it")
		}
	}()
}
