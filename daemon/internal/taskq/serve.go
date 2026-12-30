package taskq

import (
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"ccmux.dev/ccmuxd/internal/model"
	"ccmux.dev/ccmuxd/internal/store"
)

// A task worker that tests its work in a browser needs its own dev servers:
// the repo's normal ports belong to the person's servers, and three workers
// cannot share one port anyway. Each part gets a block of ports of its own,
// one per hostname the repo's session maps, and a name under the dev domain
// for each: "chartlabs-app" (port 4000) becomes "chartlabs-app-t12" on a
// port of the part's block. The person's names never point at a worker.

// Ports for task servers sit between the old hostname allocations
// (21000-21999, see model.IsLegacyAllocatedPort) and the kernel's range for
// outgoing connections (32768 up), so neither can be holding one. Other
// software still may (MongoDB's 27017 falls in block 501): the worker's
// server then fails with "address in use", which it reports.
const (
	portBase   = 22000
	portStride = 10   // ports per part: a repo maps at most this many names
	portSlots  = 1076 // 22000 + 1076*10 = 32760
)

// Route is one dev server a task part may run: its own name and port, and
// the person's name and port it stands in for.
type Route struct {
	Name     string
	Port     int
	Main     string
	MainPort int
}

// PartRoutes gives part partID of task taskID one route per hostname the
// repo's session maps, in the session's order. Ports depend only on the part
// and the row, so the brief written at the start and the routing table built
// after a daemon restart agree. Parts this far apart in number never run at
// once: a window runs three at a time.
func PartRoutes(taskID, partID int64, hostnames []model.Hostname) []Route {
	block := portBase + int(partID%portSlots)*portStride
	out := []Route{}
	for i, h := range hostnames {
		if i == portStride {
			break
		}
		out = append(out, Route{Name: TaskHostname(h.Name, taskID), Port: block + i, Main: h.Name, MainPort: h.Port})
	}
	return out
}

// PartPorts is every port of part partID's block, mapped to a name or not. A
// walled builder's sandbox bridges none of them from the host: they are its
// own servers' (cmd/ccmuxd/sandboxteam.go).
func PartPorts(partID int64) []int {
	block := portBase + int(partID%portSlots)*portStride
	out := make([]int, portStride)
	for i := range out {
		out[i] = block + i
	}
	return out
}

// TaskHostname is the name task taskID's copy of a server goes by: the
// person's name with "-t<id>" on the end, cut so the whole stays one DNS
// label (63 characters) and never ends in a dash before the suffix.
func TaskHostname(name string, taskID int64) string {
	suffix := fmt.Sprintf("-t%d", taskID)
	if keep := 63 - len(suffix); len(name) > keep {
		name = strings.TrimRight(name[:keep], "-")
	}
	return name + suffix
}

// publishRoutes hands the devhost server the routes of every part whose
// worker pane is still open, so a worker's names come and go with it, and
// tells the host whose server each of those ports is, so that a walled
// builder's answer on this host too (Host.SetTaskServers). Sent on every
// pass: after a daemon restart the first pass puts them back. A pass that
// cannot read a session's names sends nothing, so what the last good pass
// sent stays up.
func (r *Runner) publishRoutes(tasks []store.Task, parts []store.Part) {
	window := map[int64]string{}
	for _, t := range tasks {
		window[t.ID] = t.WindowID
	}
	routes := map[string]int{}
	servers := map[int]string{}
	for _, p := range parts {
		if p.PaneID == "" {
			continue
		}
		if _, open := r.Host.TaskPane(p.PaneID); !open {
			continue
		}
		hs, err := r.Host.TaskHostnames(p.RepoPath, window[p.TaskID])
		if err != nil {
			log.Printf("tasks: #%d: hostnames of %s unreadable, routes not updated this pass: %v", p.TaskID, p.RepoPath, err)
			return
		}
		for _, rt := range PartRoutes(p.TaskID, p.ID, hs) {
			routes[rt.Name] = rt.Port
			servers[rt.Port] = p.PaneID
		}
	}
	r.Host.SetTaskRoutes(routes)
	r.Host.SetTaskServers(servers)
}

// serversBrief is the brief's section on dev servers: the worker's own
// ports and names, its teammates' names, and the rules that keep the
// person's servers and the shared database safe. Its own names unreadable
// fails the start rather than tell the worker it has no ports; a teammate's
// are left out, and the bus is there to ask.
func (r *Runner) serversBrief(j job) (string, error) {
	domain := r.Host.DevDomain()
	own, err := r.Host.TaskHostnames(j.part.RepoPath, j.task.WindowID)
	if err != nil {
		return "", fmt.Errorf("reading the repo's dev hostnames: %w", err)
	}
	var b strings.Builder
	b.WriteString("## Dev servers\n\n")
	b.WriteString(ownServers(PartRoutes(j.task.ID, j.part.ID, own), domain))
	for _, m := range j.mates {
		hs, err := r.Host.TaskHostnames(m.RepoPath, j.task.WindowID)
		if err != nil {
			log.Printf("tasks: #%d: %s's hostnames left out of a teammate's brief: %v", j.task.ID, m.RepoPath, err)
			continue
		}
		rs := PartRoutes(j.task.ID, m.ID, hs)
		if len(rs) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\nThe %s part's servers, while its Claude runs them:\n", filepath.Base(m.RepoPath))
		for _, rt := range rs {
			fmt.Fprintf(&b, "- %s (instead of %s): %s\n", rt.Name, rt.Main, mateAddress(rt, domain))
		}
	}
	b.WriteString(fmt.Sprintf(serverRules, j.part.RepoPath))
	return b.String(), nil
}

// ownServers lists the worker's own routes, or says it has none.
func ownServers(rs []Route, domain string) string {
	if len(rs) == 0 {
		return "This repo's ccmux session maps no dev servers, so you have no ports of\n" +
			"your own. If you must run a server, use a free port, never the repo's usual one.\n"
	}
	var b strings.Builder
	b.WriteString("The repo's usual dev servers belong to the person: do not stop, restart or\n" +
		"reuse them, and do not use their ports. To try your work, run your own\n" +
		"copies from your worktree, on these ports only:\n\n")
	for _, rt := range rs {
		fmt.Fprintf(&b, "- %s (usually port %d): yours is port %d, at %s\n", rt.Main, rt.MainPort, rt.Port, routeAddress(rt, domain))
	}
	return b.String()
}

// routeAddress is where a route answers: its name under the dev domain, or
// the bare port where this host serves no dev domain.
func routeAddress(rt Route, domain string) string {
	if domain == "" {
		return loopbackAddress(rt)
	}
	return "https://" + rt.Name + "." + domain
}

// loopbackAddress is where a route answers on this host itself. It works
// from inside a sandbox and from outside: a walled builder's port is relayed
// in by the daemon (devhost.Relay), and a teammate's sandbox bridges it.
func loopbackAddress(rt Route) string {
	return fmt.Sprintf("http://127.0.0.1:%d", rt.Port)
}

// mateAddress is how a worker reaches a teammate's server: the loopback
// address for its own servers and commands, and the name under the dev
// domain for a person's browser. The name is not for the worker itself: it
// leads to the daemon's tailnet listener, which nothing behind a sandbox's
// walls reaches, and which is not opened to one (it also serves the lens and
// the API).
func mateAddress(rt Route, domain string) string {
	if domain == "" {
		return loopbackAddress(rt)
	}
	return fmt.Sprintf("%s from your servers and commands, %s in a person's browser", loopbackAddress(rt), routeAddress(rt, domain))
}

// BrowserBrief is what a builder or a helper reads about the browser in its
// sandbox. Only a session of the middle level gets it, and which of the two
// texts is settled at each of its starts (runner.Config.BrowserBrief), not
// when its brief is written: the brief of a builder is written once, and the
// browser may be installed, or its repo's sandbox changed, after that.
func BrowserBrief(has bool) string {
	if has {
		return browserHere
	}
	return browserMissing
}

const browserHere = `## Your browser

This session runs in a sandbox with a browser of its own inside: the tools of
the MCP server ccmux-browser (browser_navigate, browser_snapshot,
browser_take_screenshot and the rest). Use them for every browser check. The
chrome-pool tools do not work here, whatever a skill or a CLAUDE.md says.

- Your own server is at http://localhost:PORT, a teammate's at
  http://127.0.0.1:PORT, with the ports your instructions name. Names under
  the dev domain do not answer in here.
- It reaches what this session reaches: its own servers, the ports bridged to
  it and the public internet. A page that says "Connection blocked by network
  allowlist" is the sandbox's answer, not the site's.
- Name no file for a screenshot or a snapshot: it is then kept outside your
  worktree. A named one lands in the worktree, where a file left behind stops
  the merge.
`

const browserMissing = `## No browser in this session

This session runs in a sandbox, and the browser ccmux gives such a session is
not installed on this host yet. The chrome-pool tools do not work here either,
whatever a skill or a CLAUDE.md says. Check your work with the repo's tests and
with curl, and say in your report what you could not check in a browser.
`

// serverRules is the rest of the section; %s is the repo's main checkout.
const serverRules = `
- Start servers in the background and give the port on the command line
  (next dev -p PORT, uvicorn ... --port PORT and so on). The repo's own dev
  script usually fixes the usual port, so do not run it as it is.
- Make your own tool folders in your worktree, never a link or copy of the
  main checkout's: git ignores a real .venv/ folder but not a link, and the
  merge refuses a stray file. For Python: uv venv, then uv pip install the
  repo's requirements (uv shares files with its cache, so it costs little
  disk; plain pip copies everything). For JS: the repo's own install.
- Calls from one server to another, and your own commands (curl, tests), use
  the http://127.0.0.1 address with the server's port: it answers inside a
  sandbox and outside. Where a server has an https name, the https name is for
  a person's browser only, and may not answer from where you run. (In a repo
  whose sandbox is set to Strict you reach no teammate's server at all: if
  you needed one, say so in your report.)
- Your worktree has none of the repo's untracked files. Copy the env files you
  need (.env.local and the like) from %s, and point every address of a server
  in this feature at its own address above, by that rule. Leave other
  addresses as they are.
- Where the repo's CLAUDE.md or skills name a usual address (to log in, to
  check a server is up), use your own instead. Their rules against starting
  servers protect the person's servers; yours are fine to start. If one will
  not start under you, say so in your report.
- The database is shared with the person's servers. Do not run migrations or
  anything else that changes its tables. If your part needs a migration, write
  it and test it with the repo's test suite, but do not apply it, and say so in
  your report.
- A scratch ccmuxd (CCMUXD_ROOT) gets its own -runner-unit-prefix,
  -job-unit-prefix and -llm-proxy-unit (or none), never the defaults: those
  are the person's live services. Remove its unit files afterwards.
- Stop every server you started before you report.
`
