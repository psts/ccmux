package publicshare

import (
	"context"
	"crypto/subtle"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/store"
)

const (
	// keyParam carries the share's secret in the link.
	keyParam = "ccmux_key"
	// shareCookie holds it afterwards. "__Host-" keeps it to this very name
	// over https.
	shareCookie = "__Host-ccmux_share"
)

// visitor answers every request to one share's public name, and knows no
// other app. It never looks at the Host header to choose where a request
// goes: anybody can send any Host to a public listener.
type visitor struct {
	share  store.PublicShare
	public string          // the public name visitors use
	open   context.Context // done once the share ends, for whatever reason
	host   Host
	now    func() time.Time
	proxy  *httputil.ReverseProxy
	failed atomic.Int64 // when the app last gave no answer and the log said so
}

// trip is where one request goes, settled once before it leaves.
type trip struct {
	target  devhost.Target
	devHost string
}

type tripKey struct{}

func tripOf(ctx context.Context) trip {
	t, _ := ctx.Value(tripKey{}).(trip)
	return t
}

func newVisitor(open context.Context, sh store.PublicShare, public string, host Host, now func() time.Time) *visitor {
	v := &visitor{share: sh, public: public, open: open, host: host, now: now}
	v.proxy = &httputil.ReverseProxy{
		Transport:      devhost.NewTargetTransport(),
		Rewrite:        v.rewrite,
		ModifyResponse: v.answered,
		ErrorHandler:   v.noAnswer,
		ErrorLog:       silent,
	}
	return v
}

// noAnswer tells a visitor that the app gave nothing, and the daemon's log
// why: at most once a minute, for a page that keeps asking. A visitor who
// left, or a share that ended, is no failure of the app.
func (v *visitor) noAnswer(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() == nil {
		now, last := v.now().UnixMilli(), v.failed.Load()
		if now-last >= time.Minute.Milliseconds() && v.failed.CompareAndSwap(last, now) {
			log.Printf("publicshare: %s: the app behind the public link did not answer: %v", v.share.Name, err)
		}
	}
	http.Error(w, "The app behind this link did not answer.", http.StatusBadGateway)
}

// over reports whether the share has ended. It is asked at every visit, so
// a sweep that is late never leaves a share open.
func (v *visitor) over() bool {
	return v.open.Err() != nil || v.now().UnixMilli() >= v.share.ExpiresAt
}

func (v *visitor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", "noindex")
	switch {
	case v.over():
		notFound(w)
	case v.rightKey(r.URL.Query().Get(keyParam)):
		v.letIn(w, r)
	case !v.holdsCookie(r):
		notFound(w)
	default:
		v.pass(w, r)
	}
}

// notFound is what anyone without the link sees: the same words for a share
// that ended and one they may not see, and nothing of what is behind it.
func notFound(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "404 page not found", http.StatusNotFound)
}

func (v *visitor) rightKey(got string) bool {
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(v.share.Secret)) == 1
}

func (v *visitor) holdsCookie(r *http.Request) bool {
	for _, c := range r.CookiesNamed(shareCookie) {
		if v.rightKey(c.Value) {
			return true
		}
	}
	return false
}

// letIn turns the key of a link into the cookie and sends the visitor to the
// same address without it. The address is written out whole: a path that
// starts with two slashes would otherwise lead to another site.
func (v *visitor) letIn(w http.ResponseWriter, r *http.Request) {
	ends := time.UnixMilli(v.share.ExpiresAt)
	http.SetCookie(w, &http.Cookie{
		Name: shareCookie, Value: string(v.share.Secret), Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Expires: ends, MaxAge: max(1, int(ends.Sub(v.now()).Seconds())),
	})
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	to := "https://" + v.public + r.URL.EscapedPath()
	if q := withoutKey(r.URL.RawQuery); q != "" {
		to += "?" + q
	}
	status := http.StatusSeeOther
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		status = http.StatusTemporaryRedirect // keeps the method and the body
	}
	w.Header().Set("Location", to)
	w.WriteHeader(status)
}

// withoutKey is a query without the link's key, the rest as it was sent.
func withoutKey(raw string) string {
	kept := []string{}
	for _, part := range strings.Split(raw, "&") {
		name, _, _ := strings.Cut(part, "=")
		if plain, err := url.QueryUnescape(name); err == nil && plain == keyParam {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, "&")
}

// pass sends a request to the app. The target is asked for each time: the
// port may have gone to another repo since the last one.
func (v *visitor) pass(w http.ResponseWriter, r *http.Request) {
	h, ok := v.host.HostnameOf(v.share.WorkspaceID, v.share.Name)
	if !ok || h.Port != v.share.Port {
		notFound(w) // renamed, deleted or moved: the sweep ends the share
		return
	}
	target := v.host.ResolveWorkspaceTarget(v.share.WorkspaceID, v.share.Port)
	if target.IsHeld() {
		http.Error(w, "The app behind this link is not available right now.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(v.open, cancel)() // the share's end cuts what is under way, websockets too
	ctx = context.WithValue(ctx, tripKey{}, trip{target: target, devHost: v.host.DevHost(h)})
	v.proxy.ServeHTTP(w, r.WithContext(devhost.WithTarget(ctx, target)))
}

// rewrite makes the request the app gets: under its dev hostname, which its
// dev server accepts already, and without the share's cookie.
func (v *visitor) rewrite(pr *httputil.ProxyRequest) {
	t := tripOf(pr.In.Context())
	pr.SetURL(devhost.TargetURL(t.target))
	pr.SetXForwarded()
	pr.Out.Header.Set("X-Forwarded-Host", v.public)
	pr.Out.Header.Set("X-Forwarded-Proto", "https")
	pr.Out.Host = t.devHost
	dropShareCookie(pr.Out.Header)
	for name := range pr.Out.Header {
		// Who the tailnet says a caller is. Nobody vouches for a visitor here.
		if strings.HasPrefix(name, "Tailscale-") {
			pr.Out.Header.Del(name)
		}
	}
}

// dropShareCookie takes the share's cookie out and leaves the app's own as
// they were sent.
func dropShareCookie(h http.Header) {
	lines := h.Values("Cookie")
	h.Del("Cookie")
	for _, line := range lines {
		kept := []string{}
		for _, part := range strings.Split(line, ";") {
			name, _, _ := strings.Cut(strings.TrimSpace(part), "=")
			if strings.TrimSpace(name) != shareCookie {
				kept = append(kept, strings.TrimSpace(part))
			}
		}
		if len(kept) > 0 {
			h.Add("Cookie", strings.Join(kept, "; "))
		}
	}
}

// answered keeps a redirect to the dev hostname on the public name, and
// keeps the app out of search engines.
func (v *visitor) answered(res *http.Response) error {
	res.Header.Del("X-Robots-Tag") // set once already, on the way in
	to, err := url.Parse(res.Header.Get("Location"))
	if err == nil && to.Host != "" && strings.EqualFold(to.Hostname(), tripOf(res.Request.Context()).devHost) {
		to.Scheme, to.Host = "https", v.public
		res.Header.Set("Location", to.String())
	}
	return nil
}
