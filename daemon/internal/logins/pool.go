package logins

// The client for chrome-pool's login doors. chrome-pool keeps the browsers:
// one Chrome profile per login, signed in by a person, and an MCP door on
// each that gives every session a tab of its own. ccmux tells it which
// logins exist and asks it whether one is still signed in, to open the
// site's page for a person, and to log in again with a password.
//
// chrome-pool listens on this machine only and asks for ccmux's key, which
// the daemon reads from a file in its own config folder (the one the
// sandbox's walls hide), at each call: a key installed later works without
// a restart. No file means logins are off, and that is said, not guessed
// around. No call carries an Origin (chrome-pool refuses one), and nothing
// here ever logs a body: one of them holds a password.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/store"
)

// PoolURL is where chrome-pool listens.
const PoolURL = "http://127.0.0.1:8930"

// How long each kind of call may take. A status check opens a page, maybe
// in a Chrome that has to start first; logging in again fills and sends a
// form.
const (
	statusWithin  = 60 * time.Second
	reloginWithin = 90 * time.Second
	openWithin    = 60 * time.Second // a cold door may take 30 s to start, then the page loads
	plainWithin   = 15 * time.Second
)

// doorHeaders are the request headers the MCP door is passed, the ones
// chrome-pool's own router passes on, and answerHeaders what comes back.
var (
	doorHeaders   = []string{"Accept", "Content-Type", "Mcp-Session-Id", "Mcp-Protocol-Version", "Last-Event-Id"}
	answerHeaders = []string{"Content-Type", "Mcp-Session-Id", "Mcp-Protocol-Version", "Cache-Control"}
)

// SessionHeader names the MCP session of a call: chrome-pool keeps a tab
// per session.
const SessionHeader = "Mcp-Session-Id"

// Off is why logins do not work on this daemon.
type Off struct{ Why string }

func (o *Off) Error() string { return o.Why }

// PoolError is chrome-pool's no, in its words. Status is its HTTP status,
// 0 when it did not answer at all.
type PoolError struct {
	Status int
	Msg    string
}

func (e *PoolError) Error() string { return e.Msg }

// NotFound says whether chrome-pool does not know the login.
func NotFound(err error) bool {
	var p *PoolError
	return errors.As(err, &p) && p.Status == http.StatusNotFound
}

// Status is what chrome-pool says of a login. CheckedAt is unix
// milliseconds.
type Status struct {
	State         string `json:"state"`
	LastingCookie bool   `json:"lasting_cookie"`
	CheckedAt     int64  `json:"checked_at"`
	// Detail is why chrome-pool could not tell, in its words, when it says.
	Detail string `json:"detail,omitempty"`
}

// SignedIn says whether someone is signed in. Unknown is not.
func (s Status) SignedIn() bool { return s.State == store.LoginSignedIn }

// Pool is chrome-pool as ccmux calls it.
type Pool struct {
	// URL is chrome-pool's address; "" is PoolURL.
	URL string
	// KeyFile holds ccmux's key for chrome-pool.
	KeyFile string
	// HTTP makes the calls; nil is a client of its own, with no timeout
	// (each call has its own, and a door's event stream has none).
	HTTP *http.Client
}

func (p *Pool) base() string {
	if p.URL != "" {
		return strings.TrimRight(p.URL, "/")
	}
	return PoolURL
}

func (p *Pool) client() *http.Client {
	if p.HTTP != nil {
		return p.HTTP
	}
	return noRedirect
}

// noRedirect follows no redirect: the key must not go where chrome-pool
// points.
var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Ready is nil when logins can work, and the *Off that says why not.
func (p *Pool) Ready() error {
	_, err := p.key()
	return err
}

// key reads ccmux's key for chrome-pool. A file other users of this
// machine can read is refused: the key is as good as every login.
func (p *Pool) key() (string, error) {
	if p == nil || p.KeyFile == "" {
		return "", &Off{"logins are off on this daemon: it was given no file for chrome-pool's key"}
	}
	info, err := os.Stat(p.KeyFile)
	if errors.Is(err, fs.ErrNotExist) {
		return "", &Off{"logins are off: " + p.KeyFile + " is not there. Put chrome-pool's key for ccmux in it (chmod 600) once chrome-pool's login doors are installed"}
	}
	if err != nil {
		return "", &Off{"logins are off: chrome-pool's key could not be read: " + err.Error()}
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", &Off{"logins are off: " + p.KeyFile + " can be read by other users of this machine. Run chmod 600 on it"}
	}
	raw, err := os.ReadFile(p.KeyFile)
	if err != nil {
		return "", &Off{"logins are off: chrome-pool's key could not be read: " + err.Error()}
	}
	key := strings.TrimSpace(string(raw))
	if key == "" || strings.ContainsAny(key, "\r\n") {
		return "", &Off{"logins are off: " + p.KeyFile + " must hold chrome-pool's key for ccmux on one line, and nothing else"}
	}
	return key, nil
}

// request makes a call to chrome-pool with ccmux's key on it.
func (p *Pool) request(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	key, err := p.key()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base()+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	return req, nil
}

// call makes one JSON call within a time and reads the answer into out
// when that is not nil. hide is a text that must be in no error (a
// password); chrome-pool promises to echo none, and this does not rely on
// it.
func (p *Pool) call(ctx context.Context, within time.Duration, method, path string, in, out any, hide string) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := p.request(ctx, method, path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := p.client().Do(req)
	if err != nil {
		return &PoolError{Msg: "chrome-pool did not answer: " + scrub(unwrapURL(err), hide)}
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return poolSaid(res, hide)
	}
	return readAnswer(res, out)
}

// readAnswer reads a 2xx answer into out when that is not nil. A 204 has
// no body: out keeps its zero parts.
func readAnswer(res *http.Response, out any) error {
	if out == nil || res.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out); err != nil {
		return &PoolError{Status: res.StatusCode, Msg: "chrome-pool's answer was not the JSON it promised"}
	}
	return nil
}

// unwrapURL is a failed call's reason without the address it went to.
func unwrapURL(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err.Error()
	}
	return err.Error()
}

// scrub takes a text that must not be written down out of another.
func scrub(text, hide string) string {
	if hide == "" {
		return text
	}
	return strings.ReplaceAll(text, hide, "[hidden]")
}

// poolSaid is chrome-pool's refusal: its {"error": ...} when it sent one.
func poolSaid(res *http.Response, hide string) error {
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	var said struct{ Error string }
	msg := fmt.Sprintf("chrome-pool answered HTTP %d", res.StatusCode)
	if json.Unmarshal(raw, &said) == nil && said.Error != "" {
		msg += ": " + scrub(said.Error, hide)
	}
	if res.StatusCode == http.StatusForbidden {
		msg += " (it refused ccmux's key: is the line named ccmux in /etc/chrome-pool.keys the key in ccmux's file?)"
	}
	return &PoolError{Status: res.StatusCode, Msg: msg}
}

// poolLogin is a login as chrome-pool takes it.
type poolLogin struct {
	Address string     `json:"address"`
	Check   *poolCheck `json:"check,omitempty"`
	// Form is left out for a login with no form: chrome-pool refuses one
	// that is there in part.
	Form *poolForm `json:"form,omitempty"`
}

type poolCheck struct {
	URL              string `json:"url"`
	SignedInSelector string `json:"signed_in_selector"`
}

type poolForm struct {
	UsernameSelector string `json:"username_selector"`
	PasswordSelector string `json:"password_selector"`
	SubmitSelector   string `json:"submit_selector"`
}

func doorPath(id, rest string) string { return "/login/" + url.PathEscape(id) + rest }

// Put tells chrome-pool of a login, or of what it is now. It can be sent
// any number of times.
func (p *Pool) Put(ctx context.Context, l store.Login) error {
	in := poolLogin{Address: l.Address}
	if l.Check.SignedInSelector != "" || l.Check.URL != "" {
		checkURL := l.Check.URL
		if checkURL == "" {
			checkURL = l.Address // the site's own page is where it shows
		}
		in.Check = &poolCheck{URL: checkURL, SignedInSelector: l.Check.SignedInSelector}
	}
	if l.Form != (store.LoginForm{}) {
		in.Form = &poolForm{l.Form.UsernameSelector, l.Form.PasswordSelector, l.Form.SubmitSelector}
	}
	return p.call(ctx, plainWithin, http.MethodPut, doorPath(l.ID, ""), in, nil, "")
}

// Delete stops a login's door and removes its profile. A login chrome-pool
// does not know is gone already.
func (p *Pool) Delete(ctx context.Context, id string) error {
	err := p.call(ctx, plainWithin, http.MethodDelete, doorPath(id, ""), nil, nil, "")
	if NotFound(err) {
		return nil
	}
	return err
}

// Door is a login as chrome-pool lists it.
type Door struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// List is every login chrome-pool knows.
func (p *Pool) List(ctx context.Context) ([]Door, error) {
	var out []Door
	return out, p.call(ctx, plainWithin, http.MethodGet, "/login", nil, &out, "")
}

// known is a status in the three words this daemon keeps: anything else is
// unknown.
func known(st Status) Status {
	if st.State != store.LoginSignedIn && st.State != store.LoginSignedOut {
		st.State = store.LoginUnknown
	}
	return st
}

// Status asks whether someone is still signed in.
func (p *Pool) Status(ctx context.Context, id string) (Status, error) {
	var st Status
	err := p.call(ctx, statusWithin, http.MethodGet, doorPath(id, "/status"), nil, &st, "")
	return known(st), err
}

// Opened is chrome-pool's answer to an open: the window the page is in,
// and Screen, the address of the server's screen a person sees it on
// (VNC), "" when chrome-pool does not say.
type Opened struct {
	Window string `json:"window"`
	Screen string `json:"screen"`
}

// maxScreen is the longest screen address that is passed on.
const maxScreen = 200

// Open shows the site's page in the login's Chrome on the server's screen,
// for a person to log in on.
func (p *Pool) Open(ctx context.Context, id string) (Opened, error) {
	var o Opened
	if err := p.call(ctx, openWithin, http.MethodPost, doorPath(id, "/open"), struct{}{}, &o, ""); err != nil {
		return Opened{}, err
	}
	if o.Screen = strings.TrimSpace(o.Screen); len(o.Screen) > maxScreen || !oneLine(o.Screen) {
		o.Screen = "" // not an address a person can be shown
	}
	return o, nil
}

// InspectCookie is one cookie chrome-pool saw on the page.
type InspectCookie struct {
	Name    string `json:"name"`
	Domain  string `json:"domain"`
	Lasting bool   `json:"lasting"`
}

// InspectForm is a candidate login form chrome-pool found on the page.
type InspectForm struct {
	UsernameSelector string `json:"username_selector"`
	PasswordSelector string `json:"password_selector"`
	SubmitSelector   string `json:"submit_selector"`
	TwoStep          bool   `json:"two_step"`
}

// InspectLandmark is a candidate signed-in indicator chrome-pool found on
// the page.
type InspectLandmark struct {
	Selector   string `json:"selector"`
	Tag        string `json:"tag"`
	Role       string `json:"role"`
	AriaLabel  string `json:"aria_label"`
	ID         string `json:"id"`
	DataTestID string `json:"data_testid"`
	Href       string `json:"href"`
	Text       string `json:"text"`
	Score      int    `json:"score"`
}

// InspectResult is chrome-pool's answer to POST /login/{id}/inspect.
type InspectResult struct {
	URL              string            `json:"url"`
	Title            string            `json:"title"`
	HasPasswordInput bool              `json:"has_password_input"`
	Cookies          []InspectCookie   `json:"cookies"`
	Forms            []InspectForm     `json:"forms"`
	Landmarks        []InspectLandmark `json:"landmarks"`
}

// Inspect asks chrome-pool to inspect a login's page in mode ("form" or
// "signed_in") and return candidate selectors.
func (p *Pool) Inspect(ctx context.Context, id, mode string) (InspectResult, error) {
	var out InspectResult
	err := p.call(ctx, openWithin, http.MethodPost, doorPath(id, "/inspect"), map[string]string{"mode": mode}, &out, "")
	return out, err
}

// Relogin has chrome-pool fill the login's form and send it, and answers
// what the site says then. An error means it could not try. The password
// is in the call's body and nowhere else.
func (p *Pool) Relogin(ctx context.Context, id, username string, password store.Secret) (Status, error) {
	var st Status
	in := map[string]string{"username": username, "password": string(password)}
	err := p.call(ctx, reloginWithin, http.MethodPost, doorPath(id, "/relogin"), in, &st, string(password))
	return known(st), err
}

// Pass sends one request of a session's browser on to a login's MCP door,
// and answers chrome-pool's response as it comes, its body unread: the
// caller streams it and closes it. Only the door's own headers are passed,
// with ccmux's key and the session's pane, which chrome-pool logs.
func (p *Pool) Pass(ctx context.Context, id, pane, method string, header http.Header, body io.Reader) (*http.Response, error) {
	req, err := p.request(ctx, method, doorPath(id, "/mcp"), body)
	if err != nil {
		return nil, err
	}
	for _, name := range doorHeaders {
		if v := header.Get(name); v != "" {
			req.Header.Set(name, v)
		}
	}
	req.Header.Set("X-Ccmux-Client", pane)
	res, err := p.client().Do(req)
	if err != nil {
		return nil, &PoolError{Msg: "chrome-pool did not answer: " + unwrapURL(err)}
	}
	return res, nil
}

// AnswerHeaders copies what a door's answer may carry back to a session.
func AnswerHeaders(to, from http.Header) {
	for _, name := range answerHeaders {
		if v := from.Get(name); v != "" {
			to.Set(name, v)
		}
	}
}

// EndSession tells a login's door that an MCP session is over, so its tab
// is closed. Claude Code sends no such call when a server is taken from a
// session. A session or a login chrome-pool no longer knows is over
// already; any other refusal is an error, since the tab is then still open.
func (p *Pool) EndSession(ctx context.Context, id, pane, session string) error {
	ctx, cancel := context.WithTimeout(ctx, plainWithin)
	defer cancel()
	res, err := p.Pass(ctx, id, pane, http.MethodDelete, http.Header{SessionHeader: {session}}, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound || (res.StatusCode >= 200 && res.StatusCode <= 299) {
		return nil
	}
	return poolSaid(res, "")
}
