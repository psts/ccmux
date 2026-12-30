package walls

import (
	"net"
	"os"
	"strconv"
	"strings"
)

// Which allowed-hosts rules lead back to this machine. A repo's own sessions
// may be given one. A task builder or a thread helper never is by a rule:
// its ports of this machine are the ones bridged for it (the repo's allowed
// ports and its teammates' servers), and a host rule would open through
// srt's proxy what that list leaves out, the shared browser first of all.

// SplitHostRule reads an allowed-hosts rule as srtwrap's config.mjs does
// (splitRuleHostPort): a host, and a port or 0 for every port.
func SplitHostRule(rule string) (host string, port int) {
	rule = strings.ToLower(strings.TrimSpace(rule))
	if h, p, err := net.SplitHostPort(rule); err == nil {
		n, _ := strconv.Atoi(p)
		return h, n
	}
	return strings.TrimSuffix(strings.TrimPrefix(rule, "["), "]"), 0
}

// IsThisHost reports whether host names this machine from inside it: its
// loopback, by name or address, the address that means every interface, its
// own name, or an address of one of its interfaces (chrome-pool may listen
// on more than loopback, and the daemon's tailnet listener serves the lens
// and the API), and any old spelling of an IPv4 address (endsInNumber). Any
// other name is taken as another machine's.
func IsThisHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if name, err := os.Hostname(); err == nil && host == strings.ToLower(name) {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return endsInNumber(host)
	}
	return ip.IsLoopback() || ip.IsUnspecified() || isOwnAddress(ip)
}

// endsInNumber reports whether host is one the sandbox's proxy reads as an
// IPv4 address though Go does not: srtwrap takes a host through the URL
// parser, for which a host whose last label is a number, decimal or 0x hex,
// is an address in one of the old spellings ("127.1", "0177.0.0.1",
// "0x7f000001", "2130706433" are all 127.0.0.1). Which address is not worked
// out here: such a host counts as this machine, so a rule that spells this
// machine in a way nobody types by accident is dropped rather than kept.
func endsInNumber(host string) bool {
	last := host[strings.LastIndexByte(host, '.')+1:]
	if hex, ok := strings.CutPrefix(last, "0x"); ok {
		return onlyOf(hex, "0123456789abcdef")
	}
	return last != "" && onlyOf(last, "0123456789")
}

// onlyOf reports whether every byte of s is one of set.
func onlyOf(s, set string) bool {
	for i := 0; i < len(s); i++ {
		if !strings.Contains(set, s[i:i+1]) {
			return false
		}
	}
	return true
}

// isOwnAddress reports whether ip is on one of this machine's interfaces.
// Interfaces that cannot be listed count as a yes: a rule is dropped rather
// than kept on a guess.
func isOwnAddress(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}
