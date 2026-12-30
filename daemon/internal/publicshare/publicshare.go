// Package publicshare makes one saved dev hostname answer on the open
// internet for 24 hours, under a random name nobody else has and behind a
// link with a secret in it. How and why: docs/public-shares.md.
//
// Each share is its own tailnet node with Funnel on, and its listener serves
// a visitor (visit.go), which knows this one share and nothing else. NEVER
// put devhost.Server.Handler or the API behind it: that handler picks by the
// Host header and falls through to the ccmux API, which asks a caller from
// another machine for no token.
package publicshare

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"ccmux.dev/ccmuxd/internal/devhost"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// openFor is how long a share lasts. No request can ask for another length.
const openFor = 24 * time.Hour

const (
	sweepEvery = time.Minute
	lookEvery  = 5 * time.Second  // how often public DNS is asked while a share waits for it
	tryEvery   = 30 * time.Second // how soon a node that would not come up is tried again
	partFor    = time.Minute      // how long logging a node out may take
)

// The states of a share. One that failed says "error: " and why.
const (
	Starting = "starting"
	Waiting  = "waiting for DNS"
	Live     = "live"
)

var (
	// ErrNotSetUp is a daemon with no Tailscale client secret for shares.
	ErrNotSetUp = errors.New("public links are not set up: add the Tailscale client secret under Settings, Public links (docs/public-shares.md says how to make one)")
	// ErrNoHostname is a share of a name that is not saved.
	ErrNoHostname = errors.New("this repo has no saved hostname of that name: save it first")
	// ErrNoShare is a share that is not there, or has ended.
	ErrNoShare = errors.New("that public link has ended")
	// ErrNoTailnet is a daemon that is not on a tailnet.
	ErrNoTailnet = errors.New("this daemon is not on a tailnet, which a public link needs")
)

// silent drops what the http server and the proxy would log: on a public
// address that is every scanner's failed handshake.
var silent = log.New(io.Discard, "", 0)

// Store keeps the rows (store/publicshares.go).
type Store interface {
	AddPublicShare(store.PublicShare) (store.PublicShare, error)
	PublicShares() ([]store.PublicShare, error)
	EndPublicShare(id, at int64) error
	DeletePublicShare(id int64) error
}

// Host is what a share asks of the daemon.
type Host interface {
	HostnameOf(wsID, name string) (model.Hostname, bool)
	ResolveWorkspaceTarget(wsID string, port int) devhost.Target
	DevHost(h model.Hostname) string // the full name its dev server knows it by
	PublicShareSecret() (string, error)
	PublicSharesChanged()
}

// Nodes makes and removes the shares' tailnet nodes (node.go; tests fake it).
type Nodes interface {
	// Suffix is the tailnet's own domain, "" when there is none.
	Suffix() string
	// Open brings a node up on its saved folder, joining if it never did.
	Open(ctx context.Context, name, secret string) (Node, error)
	// Remove logs a node that is not running out and deletes its folder. One
	// that is gone already is no error.
	Remove(ctx context.Context, name string) error
}

// Node is one that is up. Only its Funnel is served, never the tailnet.
type Node interface {
	Listener() net.Listener
	// Warm fetches the certificate, so that the first visitor need not wait.
	Warm(ctx context.Context) error
	// Leave logs the node out for good and deletes its folder.
	Leave(ctx context.Context) error
	// Close stops it here and leaves it in the tailnet.
	Close() error
}

// Desk runs the shares.
type Desk struct {
	Store Store
	Host  Host
	Nodes Nodes
	// Seen reports whether public DNS answers for a name yet.
	Seen func(ctx context.Context, name string) bool
	Now  func() time.Time

	ctx context.Context // the daemon's: when it ends the nodes stop but stay

	mu      sync.Mutex
	running map[int64]*running
	// clearing are the ended shares whose node is being removed right now.
	clearing map[int64]bool
	// stopped are shares someone stopped whose row could not be marked: they
	// must not come up again.
	stopped map[int64]bool
	wg      sync.WaitGroup
}

// running is a share with its node up, or on its way up.
type running struct {
	share store.PublicShare
	state string // under Desk.mu
	open  context.Context
	end   context.CancelFunc
}

// View is a share as anyone who may see the list sees it: no secret.
type View struct {
	ID          int64  `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Name        string `json:"name"`
	Port        int    `json:"port"`
	State       string `json:"state"`
	CreatedBy   string `json:"createdBy"`
	CreatedAt   int64  `json:"createdAt"`
	ExpiresAt   int64  `json:"expiresAt"`
}

// New makes a desk that stops with ctx.
func New(ctx context.Context, st Store, host Host, nodes Nodes) *Desk {
	return &Desk{Store: st, Host: host, Nodes: nodes, Seen: SeenPublicly, Now: time.Now, ctx: ctx,
		running: map[int64]*running{}, clearing: map[int64]bool{}, stopped: map[int64]bool{}}
}

// Run sweeps now and every minute until the daemon ends.
func (d *Desk) Run() {
	t := time.NewTicker(sweepEvery)
	defer t.Stop()
	for {
		d.Sweep()
		select {
		case <-d.ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Wait returns when every node has stopped, after the desk's context ended.
func (d *Desk) Wait() { d.wg.Wait() }

// Start makes a saved hostname public. It returns at once; the node comes up
// behind it.
func (d *Desk) Start(wsID, name, login string) (View, error) {
	h, ok := d.Host.HostnameOf(wsID, name)
	if !ok {
		return View{}, ErrNoHostname
	}
	if d.Nodes.Suffix() == "" {
		return View{}, ErrNoTailnet
	}
	key, err := d.Host.PublicShareSecret()
	if err != nil {
		return View{}, err
	}
	if key == "" {
		return View{}, ErrNotSetUp
	}
	now := d.Now()
	sh := store.PublicShare{WorkspaceID: wsID, Name: h.Name, Port: h.Port, Node: newLabel(), Secret: newSecret(), CreatedBy: login,
		CreatedAt: now.UnixMilli(), ExpiresAt: now.Add(openFor).UnixMilli()}
	d.mu.Lock()
	sh, err = d.Store.AddPublicShare(sh)
	var v View
	if err == nil {
		v = view(sh, d.launchLocked(sh).state)
	}
	d.mu.Unlock()
	if err != nil {
		return View{}, err
	}
	log.Printf("publicshare: %s made %s public until %s", login, sh.Name, time.UnixMilli(sh.ExpiresAt).Format(time.DateTime))
	d.Host.PublicSharesChanged()
	return v, nil
}

// newLabel is a share's public name: 50 random bits, never used before.
func newLabel() string {
	b := make([]byte, 7)
	_, _ = rand.Read(b) // never fails: crypto/rand ends the program instead
	return "p-" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))[:10]
}

func newSecret() store.Secret {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return store.Secret(hex.EncodeToString(b))
}

func view(sh store.PublicShare, state string) View {
	return View{ID: sh.ID, WorkspaceID: sh.WorkspaceID, Name: sh.Name, Port: sh.Port, State: state, CreatedBy: sh.CreatedBy, CreatedAt: sh.CreatedAt, ExpiresAt: sh.ExpiresAt}
}

// openNow reports whether a row is a share people may still visit.
func (d *Desk) openNow(sh store.PublicShare) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return sh.EndedAt == 0 && !d.stopped[sh.ID] && d.Now().UnixMilli() < sh.ExpiresAt
}

// List is the open shares, oldest first.
func (d *Desk) List() ([]View, error) {
	rows, err := d.Store.PublicShares()
	if err != nil {
		return nil, err
	}
	out := []View{}
	for _, sh := range rows {
		if !d.openNow(sh) {
			continue
		}
		state := Starting
		d.mu.Lock()
		if r := d.running[sh.ID]; r != nil {
			state = r.state
		}
		d.mu.Unlock()
		out = append(out, view(sh, state))
	}
	return out, nil
}

func (d *Desk) find(id int64) (store.PublicShare, error) {
	rows, err := d.Store.PublicShares()
	if err != nil {
		return store.PublicShare{}, err
	}
	for _, sh := range rows {
		if sh.ID == id && d.openNow(sh) {
			return sh, nil
		}
	}
	return store.PublicShare{}, ErrNoShare
}

// Link is a share's address with its secret: only for a person who asks.
func (d *Desk) Link(id int64) (string, error) {
	sh, err := d.find(id)
	if err != nil {
		return "", err
	}
	suffix := d.Nodes.Suffix()
	if suffix == "" {
		return "", ErrNoTailnet
	}
	to := url.URL{Scheme: "https", Host: sh.Node + "." + suffix, Path: "/", RawQuery: url.Values{keyParam: {string(sh.Secret)}}.Encode()}
	return to.String(), nil
}

// Stop ends a share. Nobody gets in from here on, also when the row could
// not be marked: that is the error, and the sweep marks it later. The node
// is removed behind it.
func (d *Desk) Stop(id int64) error {
	sh, err := d.find(id)
	if errors.Is(err, ErrNoShare) {
		return err
	}
	if err != nil {
		sh = store.PublicShare{ID: id} // the list is unreadable: still shut the door
	}
	return errors.Join(err, d.finish(sh, "stopped"))
}

// finish ends one share: the door first, then the row, then the node.
func (d *Desk) finish(sh store.PublicShare, why string) error {
	d.mu.Lock()
	d.stopped[sh.ID] = true
	r := d.running[sh.ID]
	d.mu.Unlock()
	if r != nil {
		sh = r.share
	}
	err := d.Store.EndPublicShare(sh.ID, d.Now().UnixMilli())
	if r != nil {
		r.end() // serve sees it and removes the node
	} else if err == nil && sh.Node != "" {
		d.clear(sh)
	}
	log.Printf("publicshare: %s is no longer public (%s)", sh.Name, why)
	d.Host.PublicSharesChanged()
	return err
}

// Sweep makes what runs match the rows. Rows that cannot be read start
// nothing; what runs already still ends on its own clock.
func (d *Desk) Sweep() {
	rows, err := d.Store.PublicShares()
	if err != nil {
		log.Printf("publicshare: the shares could not be read, so none was started: %v", err)
		return
	}
	for _, sh := range rows {
		d.settle(sh)
	}
}

func (d *Desk) settle(sh store.PublicShare) {
	switch {
	case sh.EndedAt != 0:
		d.clear(sh)
	case !d.openNow(sh):
		d.finishLogged(sh, "its time is up")
	case !d.stands(sh):
		d.finishLogged(sh, "its hostname was changed or deleted")
	default:
		d.mu.Lock()
		if d.running[sh.ID] == nil && !d.stopped[sh.ID] {
			d.launchLocked(sh)
		}
		d.mu.Unlock()
	}
}

func (d *Desk) finishLogged(sh store.PublicShare, why string) {
	if err := d.finish(sh, why); err != nil {
		log.Printf("publicshare: the end of %s could not be saved, trying again in a minute: %v", sh.Name, err)
	}
}

// stands reports whether a share's hostname is still what was shared.
func (d *Desk) stands(sh store.PublicShare) bool {
	h, ok := d.Host.HostnameOf(sh.WorkspaceID, sh.Name)
	return ok && h.Port == sh.Port
}

// launchLocked starts a share's node. d.mu is held.
func (d *Desk) launchLocked(sh store.PublicShare) *running {
	r := &running{share: sh, state: Starting}
	left := time.UnixMilli(sh.ExpiresAt).Sub(d.Now())
	r.open, r.end = context.WithTimeout(d.ctx, left)
	d.running[sh.ID] = r
	d.wg.Go(func() { d.serve(r) })
	return r
}

func (d *Desk) setState(r *running, state string) {
	d.mu.Lock()
	changed := r.state != state
	r.state = state
	d.mu.Unlock()
	if changed {
		d.Host.PublicSharesChanged()
	}
}

// serve is a share's life: up, serving, and gone. It is the only one that
// touches the node while the share runs.
func (d *Desk) serve(r *running) {
	defer r.end()
	node := d.bringUp(r)
	if node != nil {
		srv := &http.Server{
			Handler:           newVisitor(r.open, r.share, r.share.Node+"."+d.Nodes.Suffix(), d.Host, d.Now),
			ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute, ErrorLog: silent,
		}
		go func() { _ = srv.Serve(node.Listener()) }()
		d.watchDNS(r, node)
		<-r.open.Done()
		_ = srv.Close()
	}
	if d.ctx.Err() != nil && d.openNow(r.share) {
		// The daemon stops, the share does not: the next start finds the node
		// on its folder.
		if node != nil {
			_ = node.Close()
		}
		return
	}
	d.retire(r, node)
}

// bringUp tries until the node is up or the share is over (nil).
func (d *Desk) bringUp(r *running) Node {
	for {
		key, err := d.Host.PublicShareSecret()
		var node Node
		if err == nil {
			node, err = d.Nodes.Open(r.open, r.share.Node, key)
		}
		if err == nil {
			return node
		}
		if r.open.Err() != nil {
			return nil
		}
		why := err.Error()
		if key != "" {
			why = strings.ReplaceAll(why, key, "[hidden]")
		}
		log.Printf("publicshare: %s did not come up, trying again: %s", r.share.Name, why)
		d.setState(r, "error: "+why)
		if !pause(r.open, tryEvery) {
			return nil
		}
	}
}

func pause(ctx context.Context, wait time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(wait):
		return true
	}
}

// watchDNS holds a share at "waiting for DNS" until the public finds it.
func (d *Desk) watchDNS(r *running, node Node) {
	d.setState(r, Waiting)
	go func() {
		if err := node.Warm(r.open); err != nil && r.open.Err() == nil {
			log.Printf("publicshare: %s: the certificate is not there yet, the first visit fetches it: %v", r.share.Name, err)
		}
	}()
	for !d.Seen(r.open, r.share.Node+"."+d.Nodes.Suffix()) {
		if !pause(r.open, lookEvery) {
			return
		}
	}
	if r.open.Err() == nil {
		d.setState(r, Live)
	}
}

// retire ends the row if its time ran out, logs the node out, and drops the
// row once the node is gone. What fails is left for the sweep.
func (d *Desk) retire(r *running, node Node) {
	err := d.Store.EndPublicShare(r.share.ID, d.Now().UnixMilli())
	if node != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(d.ctx), partFor)
		if left := node.Leave(ctx); left != nil {
			err = errors.Join(err, left)
		}
		cancel()
	}
	d.mu.Lock()
	d.stopped[r.share.ID] = true
	delete(d.running, r.share.ID)
	d.mu.Unlock()
	d.Host.PublicSharesChanged()
	switch {
	case err != nil:
		log.Printf("publicshare: %s: its node is not confirmed gone, trying again in a minute: %v", r.share.Name, err)
	case node == nil:
		d.clear(r.share) // it may have joined before the share ended
	default:
		d.drop(r.share)
	}
}

// clear removes the node of a share that ended and does not run, once at a
// time, and then its row.
func (d *Desk) clear(sh store.PublicShare) {
	d.mu.Lock()
	busy := d.clearing[sh.ID] || d.running[sh.ID] != nil || d.ctx.Err() != nil
	if !busy {
		d.clearing[sh.ID] = true
		d.wg.Go(func() {
			ctx, cancel := context.WithTimeout(d.ctx, partFor)
			defer cancel()
			err := d.Nodes.Remove(ctx, sh.Node)
			if err != nil {
				log.Printf("publicshare: %s: its node is not confirmed gone, trying again in a minute: %v", sh.Name, err)
			} else {
				d.drop(sh)
			}
			d.mu.Lock()
			delete(d.clearing, sh.ID)
			d.mu.Unlock()
		})
	}
	d.mu.Unlock()
}

func (d *Desk) drop(sh store.PublicShare) {
	if err := d.Store.DeletePublicShare(sh.ID); err != nil {
		log.Printf("publicshare: %s: its row stays until the next look: %v", sh.Name, err)
	}
}
