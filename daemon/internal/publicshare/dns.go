package publicshare

import (
	"context"
	"net"
	"strings"
	"time"
)

// publicResolver is one the open internet uses, not the tailnet's own, which
// answers for a node at once.
const publicResolver = "1.1.1.1:53"

// SeenPublicly reports whether the public can find a name yet. The domain's
// own servers are asked first and the resolver only once they answer: a
// resolver asked too early keeps the "no such name" for minutes, and gives
// it to every visitor who uses it.
func SeenPublicly(ctx context.Context, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	servers, err := resolverAt(publicResolver).LookupNS(ctx, zoneOf(name))
	if err != nil {
		return false
	}
	for _, s := range servers {
		if answers(ctx, net.JoinHostPort(strings.TrimSuffix(s.Host, "."), "53"), name) {
			return answers(ctx, publicResolver, name)
		}
	}
	return false
}

// zoneOf is the last two labels: ts.net for every tailnet name.
func zoneOf(name string) string {
	labels := strings.Split(name, ".")
	return strings.Join(labels[max(0, len(labels)-2):], ".")
}

func answers(ctx context.Context, server, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ips, err := resolverAt(server).LookupIP(ctx, "ip4", name+".")
	return err == nil && len(ips) > 0
}

func resolverAt(server string) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, server)
	}}
}
