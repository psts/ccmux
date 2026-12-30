package publicshare

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/tsnet"
)

// Tag is what every public node carries. The tailnet's policy gives it
// Funnel and no access to anything. Never the daemon's own tag: the hub
// takes every node with that one for a ccmux host.
const Tag = "tag:ccmux-public"

// noKey is for a node that is in the tailnet already and must not join. It
// has to be empty: tsnet sends the key it was started with along with every
// request, a logout too, and Tailscale has refused a logout over it. With an
// empty key tsnet looks in the daemon's environment (TS_AUTHKEY), so a node
// the tailnet had dropped could come back as something else: listen checks
// for that before it serves, and Remove logs it out like any other.
const noKey = ""

const upFor = 90 * time.Second

// errOut is a node the tailnet does not know (any more).
var errOut = errors.New("the node is not logged in")

// Tailnet makes the real nodes, each on its own folder under Dir.
type Tailnet struct {
	Dir    string
	Domain func() string
}

// Suffix is the tailnet's domain.
func (t *Tailnet) Suffix() string { return t.Domain() }

func (t *Tailnet) folder(name string) string { return filepath.Join(t.Dir, name) }

// joined reports whether a node's folder holds an identity.
func (t *Tailnet) joined(name string) bool {
	_, err := os.Stat(filepath.Join(t.folder(name), "tailscaled.state"))
	return err == nil
}

// server is a node's tsnet server. Ephemeral stays false on it although the
// nodes are ephemeral: Tailscale gets that from the key (joinKey), and
// removes a node that was away for long. Set here it would also log the node
// out at every Close, so at every restart of the daemon.
func (t *Tailnet) server(name, key string) *tsnet.Server {
	quiet := func(string, ...any) {}
	return &tsnet.Server{Hostname: name, Dir: t.folder(name), AuthKey: key, AdvertiseTags: []string{Tag}, UserLogf: quiet, Logf: quiet}
}

// joinKey is the OAuth client secret with what the key made from it is for.
func joinKey(secret string) string {
	secret, _, _ = strings.Cut(secret, "?")
	return secret + "?ephemeral=true&preauthorized=true"
}

// Open brings a node up. A saved identity is used without the secret; one
// the tailnet has dropped is thrown away and the node joins again.
func (t *Tailnet) Open(ctx context.Context, name, secret string) (Node, error) {
	if t.joined(name) {
		n, err := t.up(ctx, name, noKey)
		if !errors.Is(err, errOut) {
			return n, err
		}
		if err := os.RemoveAll(t.folder(name)); err != nil {
			return nil, err
		}
	}
	if !ValidSecret(secret) {
		return nil, ErrNotSetUp
	}
	if err := os.MkdirAll(t.folder(name), 0o700); err != nil {
		return nil, err
	}
	return t.up(ctx, name, joinKey(secret))
}

// ValidSecret reports whether v is a Tailscale OAuth client secret. A plain
// auth key is refused: it could carry another tag, and it runs out.
func ValidSecret(v string) bool { return strings.HasPrefix(v, "tskey-client-") }

func (t *Tailnet) up(ctx context.Context, name, key string) (Node, error) {
	n := &tsNode{srv: t.server(name, key), dir: t.folder(name), name: name + "." + t.Suffix()}
	ctx, cancel := context.WithTimeout(ctx, upFor)
	defer cancel()
	err := n.settled(ctx)
	if err == nil {
		err = n.listen(ctx)
	}
	if err == nil {
		return n, nil
	}
	if errors.Is(err, errWrongNode) {
		out, cancel := context.WithTimeout(context.WithoutCancel(ctx), partFor)
		defer cancel()
		return nil, errors.Join(err, n.Leave(out))
	}
	_ = n.Close()
	return nil, err
}

// errWrongNode is a node that came up as something else than it should be.
var errWrongNode = errors.New("the node came up under another name or tag")

type tsNode struct {
	srv  *tsnet.Server
	lc   *local.Client
	ln   net.Listener
	dir  string
	name string
}

// settled starts the node and waits until the tailnet has taken it, or has
// not (errOut).
func (n *tsNode) settled(ctx context.Context) error {
	lc, err := n.srv.LocalClient()
	if err != nil {
		return err
	}
	n.lc = lc
	last := "no answer yet"
	for out := 0; ; {
		if st, err := lc.StatusWithoutPeers(ctx); err == nil {
			last = st.BackendState
		}
		switch last {
		case ipn.Running.String():
			return nil
		case ipn.NeedsMachineAuth.String():
			return errors.New("the tailnet wants its admin to approve the node")
		case ipn.NeedsLogin.String():
			out++
		}
		if out > n.patience() {
			return errOut
		}
		if !pause(ctx, lookAgain) {
			return fmt.Errorf("the tailnet did not take the node in time (%s)", last)
		}
	}
}

// lookAgain is how often a node that comes up is asked how far it is.
const lookAgain = 250 * time.Millisecond

// patience is how many looks a node may be found not logged in. One that is
// joining is so for a moment too; one with no key stays so.
func (n *tsNode) patience() int {
	if n.srv.AuthKey == noKey {
		return int(3 * time.Second / lookAgain)
	}
	return int(20 * time.Second / lookAgain)
}

// listen opens the Funnel, on a node that is the one it should be.
func (n *tsNode) listen(ctx context.Context) error {
	st, err := n.lc.StatusWithoutPeers(ctx)
	if err != nil {
		return err
	}
	if st.Self == nil || st.Self.Tags == nil || strings.TrimSuffix(st.Self.DNSName, ".") != n.name || !slices.Equal(st.Self.Tags.AsSlice(), []string{Tag}) {
		return errWrongNode
	}
	n.ln, err = n.srv.ListenFunnel("tcp", ":443", tsnet.FunnelOnly())
	return err
}

func (n *tsNode) Listener() net.Listener { return n.ln }

func (n *tsNode) Warm(ctx context.Context) error {
	_, _, err := n.lc.CertPair(ctx, n.name)
	return err
}

func (n *tsNode) Leave(ctx context.Context) error {
	if err := n.lc.Logout(ctx); err != nil {
		_ = n.Close()
		return fmt.Errorf("logging out: %w", err)
	}
	_ = n.Close()
	return os.RemoveAll(n.dir)
}

func (n *tsNode) Close() error { return n.srv.Close() }

// Remove logs out a node that is not running here. It comes up on its folder
// for that, with no key to join with: one the tailnet does not know any more
// is gone already.
func (t *Tailnet) Remove(ctx context.Context, name string) error {
	if t.joined(name) {
		n := &tsNode{srv: t.server(name, noKey), dir: t.folder(name)}
		err := n.settled(ctx)
		if err == nil {
			return n.Leave(ctx)
		}
		_ = n.Close()
		if !errors.Is(err, errOut) {
			return err
		}
	}
	return os.RemoveAll(t.folder(name))
}
