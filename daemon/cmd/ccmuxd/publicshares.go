package main

import (
	"context"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"ccmux.dev/ccmuxd/internal/api"
	"ccmux.dev/ccmuxd/internal/manager"
	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/publicshare"
	"tailscale.com/tsnet"
)

// shareHost is the daemon as a public share sees it.
type shareHost struct{ *manager.Manager }

// DevHost is the full name a hostname has on the tailnet: the one its dev
// server already takes requests for.
func (h shareHost) DevHost(hn model.Hostname) string {
	if u, err := url.Parse(hn.URL); err == nil && u.Host != "" {
		return u.Host
	}
	if domain := h.DevDomain(); domain != "" {
		return hn.Name + "." + domain
	}
	return hn.Name
}

// tailnetOf is the tailnet's domain, from the names the daemon's own node may
// serve https under ("" when it may serve none).
func tailnetOf(names []string) string {
	if len(names) == 0 {
		return ""
	}
	_, domain, _ := strings.Cut(names[0], ".")
	return domain
}

// startPublicShares wires the shares and brings the open ones back up. The
// answer waits, for a few seconds at most, until their nodes have stopped:
// call it when the daemon ends.
func startPublicShares(ctx context.Context, st publicshare.Store, mgr *manager.Manager, apiSrv *api.Server, ts *tsnet.Server) (wait func()) {
	nodes := &publicshare.Tailnet{Dir: filepath.Join(devhostDir(), "public"), Domain: func() string {
		if ts == nil {
			return ""
		}
		return tailnetOf(ts.CertDomains())
	}}
	desk := publicshare.New(ctx, st, shareHost{mgr}, nodes)
	apiSrv.SetPublicShares(desk)
	if ts != nil {
		go desk.Run()
	}
	return func() {
		done := make(chan struct{})
		go func() { desk.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
}
