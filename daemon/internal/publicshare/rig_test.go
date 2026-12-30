package publicshare

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

const clientSecret = "tskey-client-MARKER-secret"

// rig is a desk on a real store, with fake nodes and a fake daemon behind it.
type rig struct {
	*Desk
	t    *testing.T
	st   *flakyStore
	host *fakeHost
	net  *fakeNet
	stop context.CancelFunc // ends the daemon
	logs *syncBuffer

	mu  sync.Mutex
	now time.Time
}

func (r *rig) clock() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
func (r *rig) forward(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type flakyStore struct {
	*store.SQLite
	mu               sync.Mutex
	noRead, noWrites bool
}

func (f *flakyStore) fail(read, writes bool) {
	f.mu.Lock()
	f.noRead, f.noWrites = read, writes
	f.mu.Unlock()
}
func (f *flakyStore) PublicShares() ([]store.PublicShare, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noRead {
		return nil, errors.New("disk on fire")
	}
	return f.SQLite.PublicShares()
}
func (f *flakyStore) EndPublicShare(id, at int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.noWrites {
		return errors.New("disk is full")
	}
	return f.SQLite.EndPublicShare(id, at)
}

type fakeHost struct {
	mu      sync.Mutex
	names   map[string]model.Hostname // "ws/name"
	targets map[string]devhost.Target // "ws:port"
	key     string
}

func (h *fakeHost) HostnameOf(ws, name string) (model.Hostname, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	hn, ok := h.names[ws+"/"+name]
	return hn, ok
}
func (h *fakeHost) ResolveWorkspaceTarget(ws string, port int) devhost.Target {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.targets[ws+":"+strconv.Itoa(port)]
}
func (h *fakeHost) DevHost(hn model.Hostname) string { return hn.Name + ".dev.example.com" }
func (h *fakeHost) PublicShareSecret() (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.key, nil
}
func (h *fakeHost) PublicSharesChanged()      {}
func (h *fakeHost) change(do func(*fakeHost)) { h.mu.Lock(); do(h); h.mu.Unlock() }

// fakeNet is a tailnet: which nodes are in it, and what was asked of it.
type fakeNet struct {
	mu        sync.Mutex
	in        map[string]bool
	listeners map[string]net.Listener
	opened    []string
	openErr   error
	leaveErr  error
	seen      bool
}

func (f *fakeNet) set(do func(*fakeNet)) { f.mu.Lock(); do(f); f.mu.Unlock() }
func (f *fakeNet) has(name string) bool  { f.mu.Lock(); defer f.mu.Unlock(); return f.in[name] }
func (f *fakeNet) opens() int            { f.mu.Lock(); defer f.mu.Unlock(); return len(f.opened) }
func (f *fakeNet) Suffix() string        { return "tail0.ts.net" }
func (f *fakeNet) Open(_ context.Context, name, _ string) (Node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, name)
	if f.openErr != nil {
		return nil, f.openErr
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	f.in[name], f.listeners[name] = true, ln
	return &fakeNode{net: f, name: name, ln: ln}, nil
}
func (f *fakeNet) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.leaveErr != nil {
		return f.leaveErr
	}
	delete(f.in, name)
	return nil
}

type fakeNode struct {
	net  *fakeNet
	name string
	ln   net.Listener
}

func (n *fakeNode) Listener() net.Listener          { return n.ln }
func (n *fakeNode) Warm(context.Context) error      { return nil }
func (n *fakeNode) Close() error                    { return n.ln.Close() }
func (n *fakeNode) Leave(ctx context.Context) error { n.ln.Close(); return n.net.Remove(ctx, n.name) }

// logs is what every test's desk logged: the tests run side by side, and the
// daemon has one log.
var logs = &syncBuffer{}

func TestMain(m *testing.M) {
	log.SetOutput(logs)
	os.Exit(m.Run())
}

func newRig(t *testing.T) *rig {
	t.Helper()
	t.Parallel()
	st, err := store.Open(filepath.Join(t.TempDir(), "reg.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	r := &rig{t: t, st: &flakyStore{SQLite: st}, now: time.Now(), logs: logs,
		host: &fakeHost{key: clientSecret, names: map[string]model.Hostname{"ws/app": {Name: "app", Port: 3000}}, targets: map[string]devhost.Target{}},
		net:  &fakeNet{in: map[string]bool{}, listeners: map[string]net.Listener{}, seen: true}}
	r.boot()
	return r
}

// boot starts the daemon (again), on the rows and the tailnet as they are.
func (r *rig) boot() {
	ctx, stop := context.WithCancel(context.Background())
	r.Desk = New(ctx, r.st, r.host, r.net)
	r.Desk.Now = r.clock
	r.Desk.Seen = func(context.Context, string) bool { r.net.mu.Lock(); defer r.net.mu.Unlock(); return r.net.seen }
	r.stop = stop
	d := r.Desk
	r.t.Cleanup(func() { stop(); d.Wait() })
}

func (r *rig) shutdown() { r.stop(); r.Wait() }

func (r *rig) row(id int64) *store.PublicShare {
	rows, err := r.st.SQLite.PublicShares()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, s := range rows {
		if s.ID == id {
			return &s
		}
	}
	return nil
}

func (r *rig) until(what string, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("never happened: %s\n%s", what, r.logs)
		}
	}
}

func (r *rig) state(id int64) string {
	list, err := r.List()
	if err != nil {
		return "unreadable"
	}
	for _, v := range list {
		if v.ID == id {
			return v.State
		}
	}
	return "gone"
}

// live makes app public and waits until it is.
func (r *rig) live() *store.PublicShare {
	r.t.Helper()
	v, err := r.Start("ws", "app", "pat@example.com")
	if err != nil {
		r.t.Fatal(err)
	}
	r.until("live", func() bool { return r.state(v.ID) == Live })
	return r.row(v.ID)
}

// app puts a server behind a repo's port and says what reached it.
func (r *rig) app(ws string, port int, h http.HandlerFunc) {
	srv := httptest.NewServer(h)
	r.t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	at, _ := strconv.Atoi(u.Port())
	r.host.change(func(f *fakeHost) { f.targets[ws+":"+strconv.Itoa(port)] = devhost.Target{Port: at} })
}

func (r *rig) addr(node string) string {
	r.net.mu.Lock()
	defer r.net.mu.Unlock()
	if ln := r.net.listeners[node]; ln != nil {
		return ln.Addr().String()
	}
	return ""
}

func (r *rig) visit(sh *store.PublicShare, path string, edit func(*http.Request)) (*http.Response, string) {
	r.t.Helper()
	req, err := http.NewRequest("GET", "http://"+r.addr(sh.Node)+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Host = sh.Node + ".tail0.ts.net"
	if edit != nil {
		edit(req)
	}
	res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(req)
	if err != nil {
		return nil, err.Error()
	}
	defer res.Body.Close()
	var b strings.Builder
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(res.Body)
	b.Write(buf.Bytes())
	return res, b.String()
}

func withCookie(sh *store.PublicShare, more string) func(*http.Request) {
	return func(q *http.Request) { q.Header.Set("Cookie", more+shareCookie+"="+string(sh.Secret)) }
}
