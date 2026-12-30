package main

import (
	"log"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
	"ccmux.dev/ccmuxd/internal/taskq"
	"ccmux.dev/ccmuxd/internal/walls"
)

// What a task builder or a thread helper gets of this host's loopback in a
// repo that is standard (walls.RepoModeBuilder): the repo's allowed ports,
// its window's dev servers, and the test servers of the other parts of its
// task. Two things it never gets, whoever listed them:
//
//   - chrome-pool's port. Whoever can call chrome-pool's /blank/mcp runs
//     Node code on this host, outside every wall (confirmed by the
//     chrome-pool session, 2026-12-30). A repo's own sessions are trusted
//     with that; a builder that nobody watches is not.
//   - its own part's ports. They are its own servers': srtwrap's socat
//     would hold the port inside the sandbox, so its server could not bind,
//     and what the socat reaches on the host is the daemon's relay back into
//     this same sandbox (taskrelay.go), a loop.

// teamPorts is a builder's place among its task's test servers.
type teamPorts struct {
	// own is every port of its own part's block, mapped to a name or not.
	own []int
	// mates is the ports its teammates' servers answer on, on this host.
	mates []int
}

// teamStore is the slice of the registry a builder's team is read from.
type teamStore interface {
	Thread(id int64) (*store.Thread, error)
	Task(id int64) (*store.Task, error)
	TaskParts(taskID int64) ([]store.Part, error)
}

// taskTeam is sandbox.team over the registry: session -> its thread -> the
// thread's task -> the task's parts, read at every spec build, never kept:
// specs are built again at every restart, by a daemon that remembers
// nothing. The part's own row is found by its repo, not by its pane or
// worktree: the queue writes those only after the session's first start.
//
// A session in no task's thread (a helper) has no team. A registry that
// cannot be read is an error, and the start fails on it. A teammate whose
// hostnames cannot be read is left out and logged, as in the brief.
func taskTeam(st teamStore, hostnames func(repo, windowID string) ([]model.Hostname, error)) func(store.RunnerSession) (teamPorts, error) {
	return func(sess store.RunnerSession) (teamPorts, error) {
		task, parts, err := taskOf(st, sess)
		if err != nil || task == nil {
			return teamPorts{}, err
		}
		var team teamPorts
		for _, p := range parts {
			if p.RepoPath == sess.Repo {
				team.own = append(team.own, taskq.PartPorts(p.ID)...)
				continue
			}
			hs, err := hostnames(p.RepoPath, task.WindowID)
			if err != nil {
				log.Printf("sandbox: task #%d: %s's test servers are not bridged into session %s, its hostnames were not read: %v", task.ID, p.RepoPath, sess.ID, err)
				continue
			}
			for _, rt := range taskq.PartRoutes(task.ID, p.ID, hs) {
				team.mates = append(team.mates, rt.Port)
			}
		}
		return team, nil
	}
}

// taskOf is the task sess builds a part of, with all its parts; nil for a
// session that builds none.
func taskOf(st teamStore, sess store.RunnerSession) (*store.Task, []store.Part, error) {
	if sess.Role != store.RoleBuilder || sess.ThreadID == 0 {
		return nil, nil, nil
	}
	th, err := st.Thread(sess.ThreadID)
	if err != nil || th == nil || th.TaskID == 0 {
		return nil, nil, err
	}
	task, err := st.Task(th.TaskID)
	if err != nil || task == nil {
		return nil, nil, err
	}
	parts, err := st.TaskParts(task.ID)
	return task, parts, err
}

// memberNever is the loopback ports a member's sandbox never bridges: the
// shared browser's and its own part's.
func (s *sandbox) memberNever(team teamPorts) map[int]bool {
	never := make(map[int]bool, len(team.own)+1)
	for _, p := range team.own {
		never[p] = true
	}
	if p, ok := walls.LoopbackPort(s.chromePoolURL); ok {
		never[p] = true
	}
	return never
}

// withoutPorts is ports less the ones in never, in order.
func withoutPorts(ports []int, never map[int]bool) []int {
	return slices.DeleteFunc(slices.Clone(ports), func(p int) bool { return never[p] })
}

// withoutSiblings is siblings less the ones on a port in never.
func withoutSiblings(siblings []siblingPort, never map[int]bool) []siblingPort {
	return slices.DeleteFunc(slices.Clone(siblings), func(sp siblingPort) bool { return never[sp.port] })
}

// memberHosts is a repo's allowed hosts as a member gets them: less every
// rule through which srt's proxy would reach a port in never on this host.
// A rule that names this host with no port ("localhost") opens every port
// here, so it goes too. The repo's own sessions keep the whole list.
func memberHosts(hosts []string, never map[int]bool) []string {
	var out []string
	for _, rule := range hosts {
		host, port := splitHostRule(rule)
		if isThisHost(host) && (port == 0 || never[port]) {
			continue
		}
		out = append(out, rule)
	}
	return out
}

// splitHostRule reads an allowed-hosts rule as srtwrap's config.mjs does
// (splitRuleHostPort): a host, and a port or 0 for every port.
func splitHostRule(rule string) (host string, port int) {
	rule = strings.ToLower(strings.TrimSpace(rule))
	if h, p, err := net.SplitHostPort(rule); err == nil {
		n, _ := strconv.Atoi(p)
		return h, n
	}
	return strings.TrimSuffix(strings.TrimPrefix(rule, "["), "]"), 0
}

// isThisHost reports whether host names this machine from inside it: its
// loopback, by name or address, the address that means every interface, its
// own name, or an address of one of its interfaces (chrome-pool may listen
// on more than loopback, and the daemon's tailnet listener serves the lens
// and the API). Any other name is taken as another machine's.
func isThisHost(host string) bool {
	host = strings.TrimSuffix(host, ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if name, err := os.Hostname(); err == nil && host == strings.ToLower(name) {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsUnspecified() || isOwnAddress(ip)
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
