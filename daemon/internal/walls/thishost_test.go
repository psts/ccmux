package walls

import (
	"net"
	"os"
	"testing"
)

func TestSplitHostRuleReadsARuleAsSrtwrapDoes(t *testing.T) {
	for rule, want := range map[string]struct {
		host string
		port int
	}{
		"example.com":       {"example.com", 0},
		"Example.com:8443":  {"example.com", 8443},
		" localhost ":       {"localhost", 0},
		"127.0.0.1:8930":    {"127.0.0.1", 8930},
		"[::1]":             {"::1", 0},
		"[::1]:8930":        {"::1", 8930},
		"*.internal.test":   {"*.internal.test", 0},
		"db.internal:5432":  {"db.internal", 5432},
		"[fd00::1]:5432":    {"fd00::1", 5432},
		"100.64.0.1":        {"100.64.0.1", 0},
		"*.example.com:443": {"*.example.com", 443},
	} {
		if host, port := SplitHostRule(rule); host != want.host || port != want.port {
			t.Errorf("SplitHostRule(%q) = (%q, %d), want (%q, %d)", rule, host, port, want.host, want.port)
		}
	}
}

func TestIsThisHostKnowsEveryNameOfThisMachine(t *testing.T) {
	yes := []string{"localhost", "LOCALHOST", "localhost.", "app.localhost", "127.0.0.1", "127.9.9.9", "::1", "0.0.0.0", "::"}
	// Spellings srt's proxy reads as an address though Go does not: short,
	// octal, hex and one-number forms of 127.0.0.1. Which address one means
	// is not worked out here, so each counts as this machine.
	yes = append(yes, "127.1", "127.0.1", "0177.0.0.1", "0x7f.0.0.1", "0x7f000001", "2130706433", "017700000001", "127.1.", "0X7F.1")
	if name, err := os.Hostname(); err == nil && name != "" {
		yes = append(yes, name)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				yes = append(yes, n.IP.String())
			}
		}
	}
	for _, host := range yes {
		if !IsThisHost(host) {
			t.Errorf("IsThisHost(%q) = false", host)
		}
	}
	// Another machine's name or address is not this one, and neither is a
	// name that merely holds the word.
	for _, host := range []string{
		"example.com", "db.internal", "localhost.example.com", "notlocalhost", "192.0.2.7", "8.8.8.8", "2001:db8::7", "*.internal.test", "",
		// A name whose last label only starts like a number is a name.
		"api.v2", "node1.cluster7x", "db.0xyz", "1.example.com",
	} {
		if IsThisHost(host) {
			t.Errorf("IsThisHost(%q) = true", host)
		}
	}
}
